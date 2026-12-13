// Inputs for agent-device's packed-install smoke (`pnpm check:provider-plugin packages/provider-graftdeck`),
// in the shape packages/provider-revyl/test/package-smoke.mjs gives it at 496995bc.
export const provider = 'graftdeck';
export const args = ['--platform', 'ios', '--device', 'iPhone 17 Pro'];
export function environment(endpoint) {
  return { GRAFTDECK_URL: endpoint, GRAFTDECK_TOKEN: 'token' };
}
/** The one endpoint `connect graftdeck`'s verification calls; anything else means a request it must not make. */
const VERIFICATION_PATH = '/api/me';

export function respond(url, rejectCredentials) {
  if (new URL(url, 'http://fixture').pathname !== VERIFICATION_PATH) {
    return { status: 404, body: { error: `no route for ${url}` } };
  }
  if (rejectCredentials) return { status: 401, body: { error: 'sign in first' } };
  return { body: { kind: 'token', role: 'developer', perms: ['view', 'use'], org: { id: 'org-1', name: 'Acme' } } };
}

// No default address: GRAFTDECK_URL is always the operator's own panel.
export const fetchRedirects = [];
