// The provider runtime the plugin's `setup` returns: agent-device's `ProviderDeviceRuntime`
// (packages/contracts/src/provider-device-runtime.ts at 496995bc) plus the platform module whose
// owner the daemon binds commands through.
//
// Everything here runs without agent-device installed. Only `platform-runtime.ts` and
// `agent-device-snapshot.ts` import agent-device at run time, and they are loaded on first use, as
// the Revyl runtime loads its platform-runtime graph on first bind.

import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import { mkdtemp, readFile, rm, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';
import type {
  DeviceInventoryProvider,
  LeaseLifecycleProvider,
} from '@agent-device/contracts/device';
import type { DeviceInfo } from '@agent-device/kernel/device';
import { GraftdeckClient } from './client.ts';
import type { GraftdeckConfig } from './config.ts';
import { GRAFTDECK_PROVIDER, isGraftdeckDevice } from './device.ts';
import { GRAFTDECK_REASONS, GraftdeckError, unsupported } from './errors.ts';
import { GraftdeckInteractor } from './interactor.ts';
import { GraftdeckLeases, type GraftdeckLeasedSession } from './lease.ts';

export type GraftdeckRuntimeOptions = Readonly<{
  config: GraftdeckConfig;
  clientVersion: string;
  pollMs?: number;
  allocationTimeoutMs?: number;
  releaseTimeoutMs?: number;
  requestTimeoutMs?: number;
  /** How long `install` may take: an upload's install and first launch can take minutes on x86sim. */
  installTimeoutMs?: number;
}>;

/** `{ kind: 'provider-runtime', provider, instance }`, as upstream's `providerRuntimeOwner` builds it. */
export type GraftdeckRuntimeOwner = Readonly<{
  kind: 'provider-runtime';
  provider: string;
  instance: string;
}>;

export type GraftdeckRuntime = Readonly<{
  provider: string;
  rentalRecoveryPrincipal: string;
  leaseLifecycle: LeaseLifecycleProvider;
  deviceInventoryProvider: DeviceInventoryProvider;
  ownsDevice(device: DeviceInfo): boolean;
  hasLiveSession(device: DeviceInfo): boolean;
  getInteractor(device: DeviceInfo, runner?: { signal?: AbortSignal }): GraftdeckInteractor | undefined;
  /** Uploads a built app and installs it with `session_run` (which also launches it). */
  installApp(device: DeviceInfo, app: string, appPath: string): Promise<Record<string, unknown>>;
  recoverExpiredLease(lease: Parameters<GraftdeckLeases['recoverExpiredLease']>[0]): Promise<void>;
  shutdown(): Promise<void>;
}>;

export type GraftdeckRuntimeRegistration = Readonly<{
  runtime: GraftdeckRuntime;
  platformModule: Readonly<{
    owner: GraftdeckRuntimeOwner;
    loadRuntime(host: unknown): Promise<unknown>;
  }>;
}>;

/**
 * A first install and launch took 29-39 s and 16-22 s on the lab's x86sim (docs/ARCHITECTURE.md
 * "Measured costs"), and API.md shows an install still waiting at 100 s behind pre-translation, so the
 * call gets far more than one request's two minutes.
 */
const DEFAULT_INSTALL_TIMEOUT_MS = 30 * 60_000;

/** Built app formats Graftdeck installs without a build (docs/AGENTS.md "Sending your app"). */
const INSTALLABLE = /\.(apk|ipa|zip)$/i;

export function createGraftdeckRuntime(options: GraftdeckRuntimeOptions): GraftdeckRuntimeRegistration {
  const { config } = options;
  const client = new GraftdeckClient({
    url: config.url,
    token: config.token,
    clientVersion: options.clientVersion,
    ...(options.requestTimeoutMs === undefined ? {} : { requestTimeoutMs: options.requestTimeoutMs }),
  });
  const leases = new GraftdeckLeases({
    client,
    iosBackend: config.iosBackend,
    ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
    ...(options.allocationTimeoutMs === undefined ? {} : { allocationTimeoutMs: options.allocationTimeoutMs }),
    ...(options.releaseTimeoutMs === undefined ? {} : { releaseTimeoutMs: options.releaseTimeoutMs }),
  });
  const instance = graftdeckRuntimeInstance(config);
  const sessionFor = (device: DeviceInfo): GraftdeckLeasedSession | undefined =>
    isGraftdeckDevice(device) ? leases.sessionForDevice(device) : undefined;
  const runtime: GraftdeckRuntime = Object.freeze({
    provider: GRAFTDECK_PROVIDER,
    rentalRecoveryPrincipal: instance,
    leaseLifecycle: Object.freeze({
      allocate: (lease, context) => leases.allocate(lease, context),
      heartbeat: (lease) => leases.heartbeat(lease),
      release: (lease) => leases.release(lease),
      recoverRental: (lease, identity) => leases.recoverRental(lease, identity),
    } satisfies LeaseLifecycleProvider),
    deviceInventoryProvider: async (request) => leases.inventory(request),
    ownsDevice: (device) => isGraftdeckDevice(device),
    hasLiveSession: (device) => sessionFor(device) !== undefined,
    getInteractor: (device, runner) => {
      const session = sessionFor(device);
      return session
        ? new GraftdeckInteractor(
            { client, sessionId: session.sessionId, platform: session.platform },
            runner?.signal,
          )
        : undefined;
    },
    installApp: async (device, _app, appPath) => {
      const session = sessionFor(device);
      if (!session) throw sessionGone();
      return await installApp(client, session, appPath, options.installTimeoutMs ?? DEFAULT_INSTALL_TIMEOUT_MS);
    },
    recoverExpiredLease: (lease) => leases.recoverExpiredLease(lease),
    shutdown: () => leases.shutdown(),
  });
  const owner: GraftdeckRuntimeOwner = Object.freeze({
    kind: 'provider-runtime',
    provider: GRAFTDECK_PROVIDER,
    instance,
  });
  return Object.freeze({
    runtime,
    platformModule: Object.freeze({
      owner,
      loadRuntime: async (host: unknown) =>
        (await import('./platform-runtime.ts')).createGraftdeckPlatformRuntimeOwner({
          host,
          owner,
          runtime,
        }),
    }),
  });
}

/**
 * One runtime per panel and token, named without either: the instance travels into diagnostics, so
 * it is a digest (upstream's `providerRuntimeInstance` digests its principal for the same reason).
 */
export function graftdeckRuntimeInstance(config: Pick<GraftdeckConfig, 'url' | 'token'>): string {
  const digest = createHash('sha256')
    .update(`agent-device:graftdeck:runtime:v1\0${config.url}\0${config.token}`)
    .digest('hex');
  return `graftdeck-${digest.slice(0, 32)}`;
}

/**
 * Sends a built app (.apk, .ipa, a zipped .app, or a simulator .app folder) to Graftdeck and runs it
 * on the session: `session_run {session, upload}` installs it and launches it, with no build for a
 * built app (docs/AGENTS.md). Graftdeck has no install-only call, so the app is also launched.
 */
async function installApp(
  client: GraftdeckClient,
  session: GraftdeckLeasedSession,
  appPath: string,
  installTimeoutMs: number,
): Promise<Record<string, unknown>> {
  const { name, bytes } = await readInstallable(appPath, session.platform);
  const upload = await client.upload(name, bytes);
  const result = await client.requireTool(
    'session_run',
    { session: session.sessionId, upload },
    undefined,
    { timeoutMs: installTimeoutMs },
  );
  // session_run answers `{"running": <bundle id or package>, "app", "build_ms", ...}` as JSON text
  // (internal/mcp/tools.go `session_run`).
  let running: string | undefined;
  try {
    const answer = JSON.parse(result.text) as { running?: unknown };
    if (typeof answer.running === 'string' && answer.running) running = answer.running;
  } catch {
    // Installed, but the answer did not name the app: the caller passes its own app id to open.
  }
  return {
    providerSessionId: session.sessionId,
    ...(running === undefined
      ? {}
      : session.platform === 'ios'
        ? { bundleId: running }
        : { packageName: running }),
  };
}

/**
 * The bytes Graftdeck takes for an app. agent-device hands a simulator build over as its .app folder
 * (Revyl packs one the same way, packages/provider-revyl/src/deployment.ts); Graftdeck unpacks a
 * .tar.gz upload and recognises an X.app at its top as a built app, whatever the archive format
 * (internal/projects/projects.go `recognize`), so the folder goes up as a gzip tar made by `tar`.
 */
async function readInstallable(
  appPath: string,
  platform: GraftdeckLeasedSession['platform'],
): Promise<{ name: string; bytes: Buffer }> {
  const info = await stat(appPath).catch(() => undefined);
  if (platform === 'ios' && info?.isDirectory() && appPath.replace(/\/+$/, '').endsWith('.app')) {
    const dir = await mkdtemp(path.join(tmpdir(), 'graftdeck-app-'));
    try {
      const app = path.basename(appPath.replace(/\/+$/, ''));
      const archive = path.join(dir, `${app}.tar.gz`);
      await promisify(execFile)('tar', ['-czf', archive, '-C', path.dirname(path.resolve(appPath)), app]);
      return { name: `${app}.tar.gz`, bytes: await readFile(archive) };
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
  if (!info?.isFile() || !INSTALLABLE.test(appPath) || info.size === 0) {
    throw unsupported(
      'install',
      'Graftdeck installs an .apk, an .ipa, a simulator .app folder or a zip of one.',
      'Pass the built app itself, not a project folder.',
    );
  }
  return { name: path.basename(appPath), bytes: await readFile(appPath) };
}

function sessionGone(): GraftdeckError {
  return new GraftdeckError('COMMAND_FAILED', 'The Graftdeck session is no longer live.', {
    reason: GRAFTDECK_REASONS.sessionEnded,
  });
}
