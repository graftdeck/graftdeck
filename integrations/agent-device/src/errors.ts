// Errors the plugin hands to agent-device.
//
// agent-device recognises its AppError by a global brand, not by class identity:
// `AppError[Symbol.hasInstance]` checks `value[Symbol.for('agent-device.AppError')] === true`
// (callstack/agent-device packages/kernel/src/errors.ts at 496995bc, lines 40-62). A plugin bundles
// its own copy of every module, so the brand is what makes an error from this package keep its
// code, details and hint in the daemon's answer. Setting it here keeps this module free of any
// agent-device import, so the tests run with plain `node --test`.

const APP_ERROR_BRAND = Symbol.for('agent-device.AppError');

/** The agent-device error codes this plugin uses (a subset of KNOWN_APP_ERROR_CODES). */
export type GraftdeckErrorCode =
  | 'INVALID_ARGS'
  | 'UNAUTHORIZED'
  | 'DEVICE_IN_USE'
  | 'UNSUPPORTED_OPERATION'
  | 'COMMAND_FAILED';

export type GraftdeckErrorDetails = Record<string, unknown> & { reason?: string; hint?: string };

export class GraftdeckError extends Error {
  readonly code: GraftdeckErrorCode;
  readonly details: GraftdeckErrorDetails | undefined;

  constructor(
    code: GraftdeckErrorCode,
    message: string,
    details?: GraftdeckErrorDetails,
    cause?: unknown,
  ) {
    super(message, cause === undefined ? undefined : { cause });
    Object.defineProperty(this, APP_ERROR_BRAND, { value: true });
    this.name = 'GraftdeckError';
    this.code = code;
    this.details = details;
  }
}

/**
 * Why the plugin refuses or fails. Behaviour keys on `details.reason`, never on the message
 * (ADR 0034: "Behavior keys on `error.reason`, never on the message").
 */
export const GRAFTDECK_REASONS = {
  // The URL or token is not set: the same spelling as PROVIDER_CREDENTIAL_REASONS.missing upstream.
  missingCredentials: 'missing_provider_credentials',
  // GRAFTDECK_URL is not an http(s) URL without credentials, query or fragment.
  invalidUrl: 'graftdeck-url-invalid',
  // The panel answered 401: the token is wrong, expired or revoked.
  unauthorized: 'graftdeck-unauthorized',
  // The panel answered 403: the token's role may not do this (opening sessions needs developer).
  forbidden: 'graftdeck-forbidden',
  // The panel answered 409: busy or at a limit (live sessions, devices).
  busy: 'graftdeck-busy',
  // The panel answered 501: the engine cannot do it.
  notSupported: 'graftdeck-not-supported',
  // The panel could not be reached or did not answer in time.
  unreachable: 'graftdeck-unreachable',
  // The panel answered with something this plugin cannot read.
  responseInvalid: 'graftdeck-response-invalid',
  // The token belongs to another organization than GRAFTDECK_ORG names.
  organizationMismatch: 'graftdeck-organization-mismatch',
  // The Graftdeck session ended in `failed`, `closed` or was removed before it was ready.
  sessionEnded: 'graftdeck-session-ended',
  // A leased session ended outside the daemon. The daemon ends a lease only on this exact reason with
  // COMMAND_FAILED (LEASE_REASONS.instanceEnded, packages/contracts/src/lease-scope.ts:610 and
  // `isProviderInstanceEndedError` :652-661, read by `heartbeatLease` in
  // packages/daemon/src/sessions/handlers/lease.ts:413-437, at 496995bc).
  instanceEnded: 'provider-instance-ended',
  // The device did not become ready before the caller's deadline or the plugin's own budget.
  allocationTimeout: 'graftdeck-allocation-timeout',
  // The caller cancelled the allocation.
  allocationCancelled: 'graftdeck-allocation-cancelled',
  // A device tool answered `isError`.
  toolFailed: 'graftdeck-tool-failed',
  // The lease is being released or the runtime is shutting down.
  leaseEnding: 'provider-lease-releasing',
  // A lease asks for something Graftdeck has no way to do (the same spelling as upstream's
  // PLATFORM_RUNTIME_REASONS.unsupportedProviderMode).
  unsupported: 'unsupported-provider-mode',
  // A provider profile field Graftdeck reads none of.
  refusedProfileField: 'provider-profile-field-refused',
} as const;

export function unsupported(command: string, message: string, hint?: string): GraftdeckError {
  return new GraftdeckError('UNSUPPORTED_OPERATION', message, {
    reason: GRAFTDECK_REASONS.unsupported,
    command,
    ...(hint === undefined ? {} : { hint }),
  });
}

/** Server text in an error stays short: it is for a person, and it may quote user input. */
export function shortText(text: string, limit = 300): string {
  const line = text.replace(/\s+/g, ' ').trim();
  return line.length > limit ? `${line.slice(0, limit)}…` : line;
}
