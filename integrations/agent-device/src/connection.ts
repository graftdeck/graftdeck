// `agent-device connect graftdeck`: what a Graftdeck profile carries, and the check that proves the
// panel address and token before any device is opened. Verification reads GET /api/me only, so a
// mistyped token costs one request and no session.

import { GraftdeckClient } from './client.ts';
import { requireGraftdeckConfig, type GraftdeckPluginOptions } from './config.ts';
import { GRAFTDECK_PROVIDER, GRAFTDECK_SERVICE, type GraftdeckPlatform } from './device.ts';
import { GRAFTDECK_REASONS, GraftdeckError } from './errors.ts';
import { readSelection } from './lease.ts';

type Env = Readonly<Record<string, string | undefined>>;
type Flags = Readonly<Record<string, unknown>>;

export type GraftdeckProfile = Readonly<{
  profile: Readonly<Record<string, string>>;
}>;

export function resolveGraftdeckConnection(
  flags: Flags,
  env: Env,
  options: Pick<GraftdeckPluginOptions, 'iosBackend'> = {},
): GraftdeckProfile {
  const config = requireGraftdeckConfig(env, `connect ${GRAFTDECK_PROVIDER}`, options);
  const platform = requirePlatform(flags.platform);
  // The same reading a lease makes, so a profile cannot carry what allocation would refuse.
  const selection = readSelection(platform, config.iosBackend, flags);
  return {
    profile: {
      leaseProvider: GRAFTDECK_PROVIDER,
      platform,
      ...(selection.device === undefined ? {} : { device: selection.device }),
      ...(selection.runtime === undefined ? {} : { providerOsVersion: selection.runtime }),
    },
  };
}

export async function verifyGraftdeckConnection(
  flags: Flags,
  env: Env,
  clientVersion: string,
  options: Pick<GraftdeckPluginOptions, 'iosBackend'> = {},
): Promise<Record<string, unknown>> {
  const config = requireGraftdeckConfig(env, `connect ${GRAFTDECK_PROVIDER}`, options);
  const platform = requirePlatform(flags.platform);
  const selection = readSelection(platform, config.iosBackend, flags);
  const client = new GraftdeckClient({ url: config.url, token: config.token, clientVersion });
  const me = await client.me();
  const org = me.org ?? {};
  if (config.organization !== undefined && config.organization !== org.id && config.organization !== org.name) {
    throw new GraftdeckError(
      'UNAUTHORIZED',
      `The Graftdeck token belongs to organization "${org.name ?? org.id ?? 'unknown'}", not "${config.organization}".`,
      {
        reason: GRAFTDECK_REASONS.organizationMismatch,
        hint: 'A token works in the one organization it was made in; make one there, or unset GRAFTDECK_ORG.',
      },
    );
  }
  // Opening a session needs the `use` permission (developer role and up, docs/API.md).
  if (!me.perms?.includes('use')) {
    throw new GraftdeckError(
      'UNAUTHORIZED',
      `The Graftdeck token's role (${me.role || 'none'}) may not open sessions.`,
      {
        reason: GRAFTDECK_REASONS.forbidden,
        hint: 'Make a token with the developer role or higher on the panel’s Agents page.',
      },
    );
  }
  return {
    provider: GRAFTDECK_PROVIDER,
    service: GRAFTDECK_SERVICE,
    verificationMessage: `Token verified for organization "${org.name ?? org.id ?? 'unknown'}" (role ${me.role}); ${GRAFTDECK_SERVICE} opens the device when the session starts.`,
    device: {
      status: 'deferred',
      ...(selection.device === undefined ? {} : { name: selection.device }),
      platform,
      ...(selection.runtime === undefined ? {} : { osVersion: selection.runtime }),
      message: `${GRAFTDECK_SERVICE} opens a ${platform === 'ios' ? selection.backend : 'Android'} device when the session starts; an unknown model or runtime is reported then.`,
    },
    app: {
      status: 'missing',
      message: 'The device starts without your app. Install a build, then open it.',
    },
  };
}

function requirePlatform(value: unknown): GraftdeckPlatform {
  if (value === 'ios' || value === 'android') return value;
  throw new GraftdeckError('INVALID_ARGS', `connect ${GRAFTDECK_PROVIDER} requires --platform ios|android.`, {
    reason: GRAFTDECK_REASONS.unsupported,
  });
}
