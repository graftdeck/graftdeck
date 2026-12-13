import { GRAFTDECK_REASONS, GraftdeckError } from './errors.ts';

/** The panel's address, e.g. https://graftdeck.example.com (the address you open the panel at). */
export const GRAFTDECK_URL_VARIABLE = 'GRAFTDECK_URL';
/**
 * An agent token or a personal token from the panel's Agents page. A token from the MCP browser
 * sign-in does not work: Graftdeck accepts those only at /mcp and /api/uploads (docs/API.md), and
 * the lease calls /api/sessions.
 */
export const GRAFTDECK_TOKEN_VARIABLE = 'GRAFTDECK_TOKEN';
/** Optional: the organization (id or name) the token must belong to. A token is bound to one. */
export const GRAFTDECK_ORG_VARIABLE = 'GRAFTDECK_ORG';

export type GraftdeckPluginOptions = {
  /** Used instead of `GRAFTDECK_URL` when set. */
  url?: string;
  /** Used instead of `GRAFTDECK_TOKEN` when set. */
  token?: string;
  /** Used instead of `GRAFTDECK_ORG` when set. */
  organization?: string;
  /** The Graftdeck engine an iOS lease opens on: `x86sim` (default) or `xnulinux`. */
  iosBackend?: string;
};

export type GraftdeckConfig = Readonly<{
  url: string;
  token: string;
  organization: string | undefined;
  iosBackend: string;
}>;

export type GraftdeckConfigResult =
  | Readonly<{ kind: 'ready'; config: GraftdeckConfig }>
  | Readonly<{ kind: 'missing'; variables: readonly string[] }>;

type Env = Readonly<Record<string, string | undefined>>;

/**
 * Each option replaces its own variable and nothing else, as the Revyl plugin does
 * (packages/provider-revyl/src/index.ts at 496995bc): a host that passes `token` still reads the
 * URL from the environment.
 */
export function environmentWithOptions(env: Env, options: GraftdeckPluginOptions): Env {
  const overridden: Record<string, string> = {};
  if (options.url !== undefined) overridden[GRAFTDECK_URL_VARIABLE] = options.url;
  if (options.token !== undefined) overridden[GRAFTDECK_TOKEN_VARIABLE] = options.token;
  if (options.organization !== undefined) overridden[GRAFTDECK_ORG_VARIABLE] = options.organization;
  return Object.keys(overridden).length === 0 ? env : { ...env, ...overridden };
}

/** Only a variable this plugin still reads from the environment is part of the daemon's fingerprint. */
export function environmentVariables(options: GraftdeckPluginOptions): string[] {
  return [
    ...(options.url === undefined ? [GRAFTDECK_URL_VARIABLE] : []),
    ...(options.token === undefined ? [GRAFTDECK_TOKEN_VARIABLE] : []),
    ...(options.organization === undefined ? [GRAFTDECK_ORG_VARIABLE] : []),
  ];
}

export function readGraftdeckConfig(
  env: Env,
  options: Pick<GraftdeckPluginOptions, 'iosBackend'> = {},
): GraftdeckConfigResult {
  const rawUrl = env[GRAFTDECK_URL_VARIABLE]?.trim();
  const token = env[GRAFTDECK_TOKEN_VARIABLE]?.trim();
  const missing = [
    ...(rawUrl ? [] : [GRAFTDECK_URL_VARIABLE]),
    ...(token ? [] : [GRAFTDECK_TOKEN_VARIABLE]),
  ];
  if (!rawUrl || !token) return { kind: 'missing', variables: missing };
  const iosBackend = options.iosBackend?.trim() || 'x86sim';
  if (iosBackend !== 'x86sim' && iosBackend !== 'xnulinux') {
    throw new GraftdeckError('INVALID_ARGS', `Graftdeck has no iOS engine "${iosBackend}".`, {
      reason: GRAFTDECK_REASONS.unsupported,
      hint: 'Pass iosBackend "x86sim" (default) or "xnulinux".',
    });
  }
  return {
    kind: 'ready',
    config: {
      url: normalizePanelUrl(rawUrl),
      token,
      organization: env[GRAFTDECK_ORG_VARIABLE]?.trim() || undefined,
      iosBackend,
    },
  };
}

/** Throws the typed missing-credentials refusal that `connect graftdeck` answers with. */
export function requireGraftdeckConfig(
  env: Env,
  command: string,
  options: Pick<GraftdeckPluginOptions, 'iosBackend'> = {},
): GraftdeckConfig {
  const result = readGraftdeckConfig(env, options);
  if (result.kind === 'ready') return result.config;
  throw new GraftdeckError('INVALID_ARGS', `${command} needs ${result.variables.join(' and ')}.`, {
    reason: GRAFTDECK_REASONS.missingCredentials,
    variables: [...result.variables],
    hint: missingHint(),
  });
}

export function missingHint(): string {
  return `Set ${GRAFTDECK_URL_VARIABLE} to your Graftdeck panel's address and ${GRAFTDECK_TOKEN_VARIABLE} to an agent or personal token (developer role) from the panel's Agents page.`;
}

/**
 * The panel's origin plus an optional path prefix (a panel behind a reverse proxy under /graftdeck).
 * Credentials, a query or a fragment in the address are refused: the token travels in a header only,
 * and an address with `user:pass@` would leak a second secret into logs that print the URL.
 */
export function normalizePanelUrl(value: string): string {
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    throw invalidUrl('it is not a URL');
  }
  if (url.protocol !== 'https:' && url.protocol !== 'http:') throw invalidUrl('use http or https');
  if (url.username || url.password) throw invalidUrl('remove the user name and password');
  if (url.search || url.hash) throw invalidUrl('remove the query and fragment');
  return `${url.origin}${url.pathname.replace(/\/+$/, '')}`;
}

function invalidUrl(why: string): GraftdeckError {
  return new GraftdeckError('INVALID_ARGS', `${GRAFTDECK_URL_VARIABLE} is not usable: ${why}.`, {
    reason: GRAFTDECK_REASONS.invalidUrl,
    hint: `Set ${GRAFTDECK_URL_VARIABLE} to the panel's address, such as https://graftdeck.example.com.`,
  });
}
