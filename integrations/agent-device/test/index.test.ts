import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { afterEach, test } from 'node:test';
import { promisify } from 'node:util';
import graftdeck from '../src/index.ts';
import { GRAFTDECK_REASONS, GraftdeckError } from '../src/errors.ts';
import { createGraftdeckRuntime } from '../src/runtime.ts';
import { ok, startGraftdeckMock, TOKEN, type GraftdeckMock } from './graftdeck-mock.ts';

const mocks: GraftdeckMock[] = [];
const dirs: string[] = [];
afterEach(async () => {
  await Promise.all(mocks.splice(0).map((mock) => mock.close()));
  await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
});

async function mockPanel() {
  const mock = await startGraftdeckMock();
  mocks.push(mock);
  return mock;
}

type Provider = {
  kind: string;
  provider: string;
  credentials: { variables: string[] };
  connection: {
    capabilities: Record<string, unknown>;
    resolve(context: unknown): Promise<{ profile: Record<string, string> }>;
    verify(context: unknown): Promise<Record<string, unknown>>;
  };
  setup(host: unknown): Promise<Record<string, unknown>>;
};

function providerOf(plugin: ReturnType<typeof graftdeck>): Provider {
  assert.equal(plugin.contributes.length, 1);
  const [contribution] = plugin.contributes;
  assert.equal(contribution.kind, 'provider');
  return contribution as unknown as Provider;
}

function host(env: Record<string, string | undefined>) {
  return { env, options: {}, clientVersion: '0.0.0-test', diagnostics: { emit: () => {} } };
}

test('the factory declares exactly the static claims in package.json (ADR 0034)', async () => {
  const pkg = JSON.parse(await readFile(new URL('../package.json', import.meta.url), 'utf8'));
  const plugin = graftdeck();
  assert.equal(plugin.apiVersion, pkg['agent-device'].apiVersion);
  assert.equal(providerOf(plugin).provider, pkg['agent-device'].provider);
  assert.deepEqual(Object.keys(pkg['agent-device']).sort(), ['apiVersion', 'provider']);
});

test('only the variables the plugin still reads from the environment are declared', () => {
  assert.deepEqual(providerOf(graftdeck()).credentials.variables, ['GRAFTDECK_URL', 'GRAFTDECK_TOKEN', 'GRAFTDECK_ORG']);
  assert.deepEqual(providerOf(graftdeck({ token: 't' })).credentials.variables, ['GRAFTDECK_URL', 'GRAFTDECK_ORG']);
  assert.deepEqual(
    providerOf(graftdeck({ url: 'https://gd.test', token: 't', organization: 'Acme' })).credentials.variables,
    [],
  );
});

test('the lease is a direct device provider that holds a device and needs no remote daemon', () => {
  assert.deepEqual(providerOf(graftdeck()).connection.capabilities, {
    leaseKind: 'direct-device-provider',
    requiresAppAttachment: false,
    requiresRemoteDaemon: false,
    supportsArtifacts: false,
    supportsDeferredAppSelection: false,
    supportsDirectPortReverse: false,
    usesCloudWebDriverLease: false,
    holdsCloudDevice: true,
  });
});

test('setup without a URL or token keeps the claim dormant and names what is missing', async () => {
  const setup = await providerOf(graftdeck()).setup(host({ GRAFTDECK_URL: 'https://gd.test' }));
  assert.deepEqual(Object.keys(setup), ['dormant']);
  const dormant = setup.dormant as { reason: string; message: string; hint: string };
  assert.equal(dormant.reason, 'missing_provider_credentials');
  assert.match(dormant.message, /GRAFTDECK_TOKEN/);
  assert.doesNotMatch(dormant.message, /GRAFTDECK_URL/);
});

test('setup builds the runtime without a request; options stand in for the environment', async () => {
  const mock = await mockPanel();
  const setup = await providerOf(graftdeck({ token: TOKEN })).setup(host({ GRAFTDECK_URL: `${mock.url}/` }));
  assert.equal(mock.requests.length, 0);
  const runtime = setup.runtime as Record<string, unknown>;
  assert.equal(runtime.provider, 'graftdeck');
  for (const member of ['allocate', 'heartbeat', 'release', 'recoverRental']) {
    assert.equal(typeof (runtime.leaseLifecycle as Record<string, unknown>)[member], 'function');
  }
  const module = setup.platformModule as { owner: Record<string, string>; loadRuntime: unknown };
  assert.equal(module.owner.kind, 'provider-runtime');
  assert.equal(module.owner.provider, 'graftdeck');
  assert.match(module.owner.instance, /^graftdeck-[0-9a-f]{32}$/);
  assert.ok(!module.owner.instance.includes(TOKEN));
  assert.equal(runtime.rentalRecoveryPrincipal, module.owner.instance);
  assert.equal(typeof module.loadRuntime, 'function');
});

test('a panel address with credentials or a query is refused', async () => {
  for (const url of ['https://user:pass@gd.test', 'https://gd.test/?token=x', 'ftp://gd.test']) {
    const error = await providerOf(graftdeck()).setup(host({ GRAFTDECK_URL: url, GRAFTDECK_TOKEN: 't' })).catch((e: unknown) => e);
    assert.ok(error instanceof GraftdeckError, url);
    assert.equal(error.details?.reason, GRAFTDECK_REASONS.invalidUrl);
  }
});

test('connect resolves a profile from the platform, device and runtime', async () => {
  const resolved = await providerOf(graftdeck()).connection.resolve({
    flags: { platform: 'android', device: 'Phone (Full HD)' },
    host: host({ GRAFTDECK_URL: 'https://gd.test', GRAFTDECK_TOKEN: 't' }),
  });
  assert.deepEqual(resolved, { profile: { leaseProvider: 'graftdeck', platform: 'android', device: 'Phone (Full HD)' } });
  await assert.rejects(
    providerOf(graftdeck()).connection.resolve({ flags: { platform: 'web' }, host: host({ GRAFTDECK_URL: 'https://gd.test', GRAFTDECK_TOKEN: 't' }) }),
    GraftdeckError,
  );
  const missing = await providerOf(graftdeck())
    .connection.resolve({ flags: { platform: 'ios' }, host: host({}) })
    .catch((e: unknown) => e);
  assert.equal((missing as GraftdeckError).details?.reason, 'missing_provider_credentials');
});

test('connect verifies the token with GET /api/me and nothing else', async () => {
  const mock = await mockPanel();
  const env = { GRAFTDECK_URL: mock.url, GRAFTDECK_TOKEN: TOKEN, GRAFTDECK_ORG: 'Acme' };
  const verified = await providerOf(graftdeck()).connection.verify({ flags: { platform: 'ios', device: 'iPhone 17 Pro' }, host: host(env) });
  assert.equal(verified.provider, 'graftdeck');
  assert.deepEqual((verified.device as Record<string, unknown>).status, 'deferred');
  assert.match(String(verified.verificationMessage), /organization "Acme" \(role developer\)/);
  assert.deepEqual(mock.requests.map((r) => `${r.method} ${r.path}`), ['GET /api/me']);
});

test('connect refuses a token of another organization or one that may not open sessions', async () => {
  const mock = await mockPanel();
  const verify = (env: Record<string, string>) =>
    providerOf(graftdeck()).connection.verify({ flags: { platform: 'ios' }, host: host({ GRAFTDECK_URL: mock.url, GRAFTDECK_TOKEN: TOKEN, ...env }) }).catch((e: unknown) => e);
  const other = await verify({ GRAFTDECK_ORG: 'Other' });
  assert.equal((other as GraftdeckError).details?.reason, GRAFTDECK_REASONS.organizationMismatch);
  assert.ok(!(await verify({ GRAFTDECK_ORG: 'org-1' }) instanceof Error), 'the organization id is accepted too');
  mock.me = { role: 'viewer', perms: ['view'], org: { id: 'org-1', name: 'Acme' } };
  const viewer = await verify({});
  assert.equal((viewer as GraftdeckError).details?.reason, GRAFTDECK_REASONS.forbidden);
  const wrong = await providerOf(graftdeck({ token: 'nope' }))
    .connection.verify({ flags: { platform: 'ios' }, host: host({ GRAFTDECK_URL: mock.url }) })
    .catch((e: unknown) => e);
  assert.equal((wrong as GraftdeckError).details?.reason, GRAFTDECK_REASONS.unauthorized);
});

test('the runtime owns the devices its leases hold and drives them through the session', async () => {
  const mock = await mockPanel();
  const { runtime } = createGraftdeckRuntime({
    config: { url: mock.url, token: TOKEN, organization: undefined, iosBackend: 'x86sim' },
    clientVersion: 't',
    pollMs: 5,
  });
  const lease = { leaseId: 'L1', tenantId: 't', runId: 'r', backend: 'ios-instance', leaseProvider: 'graftdeck', createdAt: 0, heartbeatAt: 0, expiresAt: 0 };
  const allocated = (await runtime.leaseLifecycle.allocate!(lease as never)) as { device: { id: string }; providerSessionId: string };
  const device = allocated.device as never;
  assert.equal(runtime.ownsDevice(device), true);
  assert.equal(runtime.ownsDevice({ ...(device as object), id: 'revyl:ios:L1' } as never), false);
  assert.equal(runtime.hasLiveSession(device), true);
  const listed = await runtime.deviceInventoryProvider({ leaseProvider: 'graftdeck', leaseId: 'L1' } as never);
  assert.deepEqual(listed, [device]);
  await runtime.getInteractor(device)!.tap(1, 2);
  assert.deepEqual(mock.toolCalls.at(-1), {
    name: 'device_tap',
    args: { session: allocated.providerSessionId, x: 1, y: 2 },
    mcpSession: mock.toolCalls.at(-1)!.mcpSession,
  });

  // install: the file goes up in chunks, then session_run installs (and launches) it.
  mock.tools.session_run = () => ok('{\n "running": "com.example.app",\n "build_ms": 0\n}');
  const dir = await mkdtemp(path.join(tmpdir(), 'gd-app-'));
  dirs.push(dir);
  const app = path.join(dir, 'App.zip');
  await writeFile(app, 'zipped app bytes');
  const installed = await runtime.installApp(device, 'com.example.app', app);
  assert.deepEqual(installed, { providerSessionId: allocated.providerSessionId, bundleId: 'com.example.app' });
  assert.equal(mock.uploads.get('up_0a1b')?.toString(), 'zipped app bytes');
  assert.deepEqual(mock.toolCalls.at(-1)!.args, { session: allocated.providerSessionId, upload: 'up_0a1b' });
  await assert.rejects(runtime.installApp(device, 'x', dir), GraftdeckError);

  // A simulator .app folder goes up as a gzip tar with the .app at its top.
  const bundle = path.join(dir, 'My App.app');
  await mkdir(bundle);
  await writeFile(path.join(bundle, 'Info.plist'), '<plist/>');
  mock.uploads.clear();
  await runtime.installApp(device, 'com.example.app', `${bundle}/`);
  const uploaded = mock.uploads.get('up_0a1b')!;
  assert.deepEqual([...uploaded.subarray(0, 2)], [0x1f, 0x8b]);
  const listing = path.join(dir, 'up.tar.gz');
  await writeFile(listing, uploaded);
  const { stdout } = await promisify(execFile)('tar', ['-tzf', listing]);
  assert.deepEqual(stdout.trim().split('\n').sort(), ['My App.app/', 'My App.app/Info.plist']);
  assert.equal((mock.requests.findLast((r) => r.path === '/api/uploads')!.body as { name: string }).name, 'My App.app.tar.gz');

  await runtime.shutdown();
  assert.equal(runtime.hasLiveSession(device), false);
  assert.equal(runtime.getInteractor(device), undefined);
  assert.ok([...mock.sessions.values()].every((s) => s.state === 'closed'));
});
