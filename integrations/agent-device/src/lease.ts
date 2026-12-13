// agent-device's lease lifecycle on Graftdeck sessions.
//
//   allocate  -> POST /api/sessions {backend, device, runtime}, then GET /api/sessions/{id} until `ready`
//   heartbeat -> GET /api/sessions/{id}: a session that closed, failed or is gone ends the lease
//   release   -> POST /api/sessions/{id}/down, then GET until it no longer holds a device
//   recover   -> the same close for a session id the daemon journaled through `rental.rented`
//
// Graftdeck has no client-renewed lease: a ready session stays until it is closed (housekeeping only
// closes sessions stuck preparing or closing, internal/store/store.go `Stale`, and lost ones after
// `session.lost_close`). So the heartbeat is a liveness read, and a daemon that dies without
// releasing leaves its session open until `recoverRental` or a person closes it (NOTES.md: gaps).

import { setTimeout as sleep } from 'node:timers/promises';
import type {
  DeviceLease,
  LeaseLifecycleContext,
  ProviderDeviceInventoryRequest,
  ProviderLeaseRelease,
  ProviderRentalIdentity,
} from '@agent-device/contracts/device';
import type { DeviceInfo } from '@agent-device/kernel/device';
import type { GraftdeckClient, GraftdeckSession, OpenSessionRequest } from './client.ts';
import {
  buildGraftdeckDevice,
  GRAFTDECK_PROVIDER,
  GRAFTDECK_SERVICE,
  graftdeckBackendFor,
  matchesPlatform,
  parseGraftdeckDeviceId,
  platformForLeaseBackend,
  type GraftdeckPlatform,
} from './device.ts';
import { GRAFTDECK_REASONS, GraftdeckError, shortText } from './errors.ts';

export type GraftdeckLeaseOptions = Readonly<{
  client: GraftdeckClient;
  iosBackend: string;
  /** How often a session is read while it starts or closes. */
  pollMs?: number;
  /**
   * The plugin's own bound on one allocation when the caller sets no deadline. A cold device can take
   * several minutes (docs/AGENTS.md "The loop"), so it is generous.
   */
  allocationTimeoutMs?: number;
  /** How long a release waits for Graftdeck to report the session closed. */
  releaseTimeoutMs?: number;
}>;

/** A leased Graftdeck session the interactor drives. */
export type GraftdeckLeasedSession = Readonly<{
  leaseId: string;
  sessionId: string;
  platform: GraftdeckPlatform;
  device: DeviceInfo;
}>;

type Selection = Readonly<OpenSessionRequest>;

type Entry = {
  readonly lease: DeviceLease;
  readonly platform: GraftdeckPlatform;
  readonly selection: Selection;
  readonly abort: AbortController;
  state: 'allocating' | 'ready' | 'releasing';
  /** Set once POST /api/sessions answered; the session the lease holds from then on. */
  sessionId?: string;
  /** Whether an open that never answered may still have made a session (a dropped connection). */
  openUnconfirmed?: boolean;
  session?: GraftdeckLeasedSession;
  allocation?: Promise<GraftdeckLeasedSession>;
};

const DEFAULT_POLL_MS = 2_000;
const DEFAULT_ALLOCATION_TIMEOUT_MS = 15 * 60_000;
const DEFAULT_RELEASE_TIMEOUT_MS = 2 * 60_000;

export class GraftdeckLeases {
  readonly provider = GRAFTDECK_PROVIDER;
  private readonly client: GraftdeckClient;
  private readonly iosBackend: string;
  private readonly pollMs: number;
  private readonly allocationTimeoutMs: number;
  private readonly releaseTimeoutMs: number;
  private readonly entries = new Map<string, Entry>();
  private shuttingDown = false;

  constructor(options: GraftdeckLeaseOptions) {
    this.client = options.client;
    this.iosBackend = options.iosBackend;
    this.pollMs = options.pollMs ?? DEFAULT_POLL_MS;
    this.allocationTimeoutMs = options.allocationTimeoutMs ?? DEFAULT_ALLOCATION_TIMEOUT_MS;
    this.releaseTimeoutMs = options.releaseTimeoutMs ?? DEFAULT_RELEASE_TIMEOUT_MS;
  }

  /** `undefined` for a lease that is not Graftdeck's, so another provider can take it. */
  async allocate(
    lease: DeviceLease,
    context?: LeaseLifecycleContext,
  ): Promise<Record<string, unknown> | undefined> {
    if (lease.leaseProvider !== this.provider) return undefined;
    const platform = platformForLeaseBackend(lease.backend);
    if (platform === undefined) return undefined;
    if (this.shuttingDown) throw ending(lease.leaseId, 'The Graftdeck runtime is shutting down.');
    const selection = readSelection(platform, this.iosBackend, context?.flags);
    let entry = this.entries.get(lease.leaseId);
    if (entry !== undefined) {
      if (entry.state === 'releasing') {
        throw ending(lease.leaseId, `Graftdeck lease ${lease.leaseId} is being released.`);
      }
      if (!sameSelection(entry.selection, selection)) {
        throw new GraftdeckError(
          'INVALID_ARGS',
          `Graftdeck lease ${lease.leaseId} already holds another device selection.`,
          { reason: GRAFTDECK_REASONS.refusedProfileField, leaseId: lease.leaseId },
        );
      }
    } else {
      entry = { lease, platform, selection, abort: new AbortController(), state: 'allocating' };
      this.entries.set(lease.leaseId, entry);
      const started = entry;
      started.allocation = this.start(started, context).then(
        (session) => {
          started.session = session;
          if (started.state === 'allocating') started.state = 'ready';
          return session;
        },
        (error: unknown) => {
          // Forgotten only when it holds nothing: its session's close was confirmed, or no session
          // was made. An unconfirmed one stays `releasing` for the daemon's release to finish.
          const holdsNothing = started.sessionId === undefined && !started.openUnconfirmed;
          if (this.entries.get(lease.leaseId) === started && holdsNothing) {
            this.entries.delete(lease.leaseId);
          } else if (!holdsNothing) {
            started.state = 'releasing';
          }
          throw error;
        },
      );
    }
    const session = await waitFor(entry.allocation!, context?.signal);
    return allocationResult(session, selection.backend);
  }

  /**
   * A liveness read. A session Graftdeck closed, failed or no longer has is forgotten (it holds no
   * device) and reported with `provider-instance-ended`, the one reason on which the daemon ends the
   * lease. A `lost` session (its device stopped) is reported but kept: Graftdeck returns a recovered
   * device to `ready`, and closes the session after `session.lost_close` otherwise.
   */
  async heartbeat(lease: DeviceLease): Promise<Record<string, unknown> | undefined> {
    const entry = this.entries.get(lease.leaseId);
    if (lease.leaseProvider !== this.provider || entry?.state !== 'ready' || !entry.sessionId) {
      return undefined;
    }
    const session = await this.client.getSession(entry.sessionId);
    if (session === undefined || session.state === 'closed' || session.state === 'failed') {
      if (this.entries.get(lease.leaseId) === entry) this.entries.delete(lease.leaseId);
      const ended = sessionEnded(entry.sessionId, session);
      throw new GraftdeckError('COMMAND_FAILED', ended.message, {
        ...ended.details,
        reason: GRAFTDECK_REASONS.instanceEnded,
      });
    }
    return { providerSessionId: entry.sessionId, graftdeckState: session.state };
  }

  /**
   * Closes the lease's session. `confirmed` only when Graftdeck reports the session closed, failed
   * or gone; anything else is `unknown` with the error, and the lease keeps its session id so the
   * daemon's retry closes the same session.
   */
  async release(lease: DeviceLease): Promise<ProviderLeaseRelease | undefined> {
    if (lease.leaseProvider !== this.provider) return undefined;
    const entry = this.entries.get(lease.leaseId);
    if (entry === undefined) return undefined;
    entry.state = 'releasing';
    entry.abort.abort(ending(lease.leaseId, `Graftdeck lease ${lease.leaseId} is being released.`));
    await entry.allocation?.catch(() => undefined);
    try {
      if (entry.sessionId !== undefined) await this.closeAndConfirm(entry.sessionId);
      else if (entry.openUnconfirmed) {
        throw new GraftdeckError(
          'COMMAND_FAILED',
          'Graftdeck did not answer the session open, so whether it made a session is unknown.',
          {
            reason: GRAFTDECK_REASONS.unreachable,
            hint: 'Check the panel’s Sessions page and close a session this lease left open.',
          },
        );
      }
    } catch (error) {
      return { release: 'unknown', error };
    }
    this.entries.delete(lease.leaseId);
    return {
      release: 'confirmed',
      provider: entry.sessionId === undefined ? {} : { providerSessionId: entry.sessionId },
    };
  }

  /**
   * Closes a session a previous daemon journaled (`rental.rented` names the Graftdeck session id).
   * True only when the close is confirmed or Graftdeck has no such session. Without an id nothing
   * can be confirmed: Graftdeck takes no client key at open, so a session whose open never answered
   * cannot be found again (NOTES.md: gaps).
   */
  async recoverRental(
    lease: DeviceLease,
    identity: ProviderRentalIdentity,
  ): Promise<boolean> {
    requireGraftdeckLease(lease);
    const sessionId = identity.instanceId ?? identity.reconciliationKey;
    if (!sessionId) return false;
    try {
      await this.closeAndConfirm(sessionId);
      return true;
    } catch {
      return false;
    }
  }

  /** An expired lease's session is closed; an unconfirmed close is thrown so the daemon retries. */
  async recoverExpiredLease(lease: DeviceLease): Promise<void> {
    requireGraftdeckLease(lease);
    const released = await this.release(lease);
    if (released?.release === 'unknown') throw released.error;
  }

  /** Only the device of the lease the request names; another provider's request is not ours. */
  inventory(request: Readonly<ProviderDeviceInventoryRequest>): DeviceInfo[] | null {
    if (request.leaseProvider !== this.provider || !request.leaseId) return null;
    const session = this.live(request.leaseId);
    if (!session) return null;
    return matchesPlatform(session.device, request.platform) ? [session.device] : [];
  }

  live(leaseId: string): GraftdeckLeasedSession | undefined {
    const entry = this.entries.get(leaseId);
    return entry?.state === 'ready' ? entry.session : undefined;
  }

  sessionForDevice(device: DeviceInfo): GraftdeckLeasedSession | undefined {
    const parsed = parseGraftdeckDeviceId(device.id);
    if (!parsed) return undefined;
    const session = this.live(parsed.leaseId);
    return session?.platform === parsed.platform ? session : undefined;
  }

  /** Refuses new leases and closes every session this runtime holds. */
  async shutdown(): Promise<void> {
    this.shuttingDown = true;
    await Promise.allSettled([...this.entries.values()].map((entry) => this.release(entry.lease)));
  }

  private async start(entry: Entry, context?: LeaseLifecycleContext): Promise<GraftdeckLeasedSession> {
    const { lease } = entry;
    const deadline = Math.min(context?.deadline ?? Infinity, Date.now() + this.allocationTimeoutMs);
    const signal =
      context?.signal === undefined
        ? entry.abort.signal
        : AbortSignal.any([context.signal, entry.abort.signal]);
    entry.openUnconfirmed = true;
    let job;
    try {
      job = await this.client.openSession(entry.selection, signal);
    } catch (error) {
      // A typed HTTP answer (400, 401, 403, 409, 501) means Graftdeck made nothing.
      if (error instanceof GraftdeckError && typeof error.details?.status === 'number') {
        entry.openUnconfirmed = false;
      }
      throw error;
    }
    entry.openUnconfirmed = false;
    const sessionId = job.session_id!;
    entry.sessionId = sessionId;
    context?.rental?.rented(sessionId);
    try {
      const session = await this.waitUntilReady(sessionId, deadline, signal);
      return {
        leaseId: lease.leaseId,
        sessionId,
        platform: entry.platform,
        device: buildGraftdeckDevice(entry.platform, lease, session.device),
      };
    } catch (error) {
      // ADR 0007: a device that comes up after its caller gave up is released by the adapter, and
      // forgotten only once the stop is confirmed; an unconfirmed close keeps the session id.
      if (entry.state !== 'releasing') {
        const closed = await this.closeAndConfirm(sessionId).then(
          () => true,
          () => false,
        );
        if (closed) entry.sessionId = undefined;
      }
      throw error;
    }
  }

  private async waitUntilReady(
    sessionId: string,
    deadline: number,
    signal: AbortSignal,
  ): Promise<GraftdeckSession> {
    for (;;) {
      const session = await this.client.getSession(sessionId, signal);
      if (session?.state === 'ready') return session;
      if (session === undefined || ['failed', 'closed', 'closing'].includes(session.state)) {
        throw sessionEnded(sessionId, session);
      }
      const left = deadline - Date.now();
      if (left <= 0) {
        throw new GraftdeckError(
          'COMMAND_FAILED',
          `The ${GRAFTDECK_SERVICE} device was not ready in time (still ${session.state}).`,
          {
            reason: GRAFTDECK_REASONS.allocationTimeout,
            providerSessionId: sessionId,
            retriable: true,
            hint: 'A cold device can take minutes; retry, or ask the panel’s admin to keep a warm pool.',
          },
        );
      }
      await sleep(Math.min(this.pollMs, left), undefined, { signal }).catch(() => {
        throw signal.reason instanceof GraftdeckError
          ? signal.reason
          : new GraftdeckError('COMMAND_FAILED', 'The Graftdeck allocation was cancelled.', {
              reason: GRAFTDECK_REASONS.allocationCancelled,
              providerSessionId: sessionId,
            });
      });
    }
  }

  private async closeAndConfirm(sessionId: string): Promise<void> {
    if (!(await this.client.closeSession(sessionId))) return;
    const deadline = Date.now() + this.releaseTimeoutMs;
    for (;;) {
      const session = await this.client.getSession(sessionId);
      // store.go: a session holds a device until it is closed or failed (`State.Live`).
      if (session === undefined || session.state === 'closed' || session.state === 'failed') return;
      if (Date.now() >= deadline) {
        throw new GraftdeckError(
          'COMMAND_FAILED',
          `Graftdeck did not close the session in time (still ${session.state}).`,
          { reason: GRAFTDECK_REASONS.unreachable, providerSessionId: sessionId, retriable: true },
        );
      }
      await sleep(this.pollMs);
    }
  }
}

/**
 * What a lease may ask Graftdeck for: `--device` names the model (Graftdeck's names, such as
 * "iPhone 17 Pro" or "Phone"), `--provider-os-version` the runtime (an x86sim runtime build or
 * version). Every other provider profile field is refused rather than silently dropped, as NoMac and
 * Revyl do.
 */
export function readSelection(
  platform: GraftdeckPlatform,
  iosBackend: string,
  flags: Readonly<Record<string, unknown>> | undefined,
): Selection {
  const refused = Object.keys(flags ?? {}).filter(
    (key) =>
      /^(provider|aws)[A-Z]/.test(key) && key !== 'providerOsVersion' && isSet(flags![key]),
  );
  if (refused.length > 0) {
    throw new GraftdeckError(
      'INVALID_ARGS',
      `${GRAFTDECK_SERVICE} does not read ${refused.join(', ')}.`,
      {
        reason: GRAFTDECK_REASONS.refusedProfileField,
        fields: refused,
        hint: 'Pick the model with --device and the runtime with --provider-os-version; install apps with `agent-device install`.',
      },
    );
  }
  const device = text(flags?.device);
  const runtime = text(flags?.providerOsVersion);
  return {
    backend: graftdeckBackendFor(platform, iosBackend),
    ...(device === undefined ? {} : { device }),
    ...(runtime === undefined ? {} : { runtime }),
  };
}

function allocationResult(session: GraftdeckLeasedSession, backend: string): Record<string, unknown> {
  return { providerSessionId: session.sessionId, graftdeckBackend: backend, device: session.device };
}

function sameSelection(a: Selection, b: Selection): boolean {
  return a.backend === b.backend && a.device === b.device && a.runtime === b.runtime;
}

function sessionEnded(sessionId: string, session: GraftdeckSession | undefined): GraftdeckError {
  const why = session === undefined ? 'is gone' : `is ${session.state}`;
  const reason = session?.reason ? `: ${shortText(session.reason)}` : '';
  return new GraftdeckError('COMMAND_FAILED', `The Graftdeck session ${why}${reason}`, {
    reason: GRAFTDECK_REASONS.sessionEnded,
    providerSessionId: sessionId,
    ...(session === undefined ? {} : { graftdeckState: session.state }),
  });
}

function ending(leaseId: string, message: string): GraftdeckError {
  return new GraftdeckError('COMMAND_FAILED', message, {
    reason: GRAFTDECK_REASONS.leaseEnding,
    leaseId,
    hint: 'Run the command again; it allocates a new lease.',
  });
}

function requireGraftdeckLease(lease: DeviceLease): void {
  if (lease.leaseProvider === GRAFTDECK_PROVIDER && platformForLeaseBackend(lease.backend)) return;
  throw new GraftdeckError('UNSUPPORTED_OPERATION', 'Graftdeck cannot recover this lease.', {
    reason: GRAFTDECK_REASONS.unsupported,
    leaseId: lease.leaseId,
  });
}

/**
 * The caller stops waiting on its own signal. A second caller of the same lease joins the first
 * caller's allocation, which that first caller's signal and deadline bound.
 */
async function waitFor<T>(promise: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (signal === undefined) return await promise;
  signal.throwIfAborted();
  let onAbort: (() => void) | undefined;
  const aborted = new Promise<never>((_, reject) => {
    onAbort = () => reject(signal.reason);
    signal.addEventListener('abort', onAbort, { once: true });
  });
  try {
    return await Promise.race([promise, aborted]);
  } finally {
    signal.removeEventListener('abort', onAbort!);
  }
}

function text(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() ? value.trim() : undefined;
}

function isSet(value: unknown): boolean {
  if (value === undefined || value === null || value === false) return false;
  if (typeof value === 'string') return value.trim() !== '';
  if (Array.isArray(value)) return value.length > 0;
  return true;
}
