import assert from 'node:assert/strict';
import { afterEach, test } from 'node:test';
import type { DeviceLease } from '@agent-device/contracts/device';
import { GraftdeckClient } from '../src/client.ts';
import { GRAFTDECK_REASONS, GraftdeckError } from '../src/errors.ts';
import { GraftdeckLeases } from '../src/lease.ts';
import { startGraftdeckMock, TOKEN, type GraftdeckMock } from './graftdeck-mock.ts';

const mocks: GraftdeckMock[] = [];
afterEach(async () => {
  await Promise.all(mocks.splice(0).map((mock) => mock.close()));
});

async function setup(options: { allocationTimeoutMs?: number; releaseTimeoutMs?: number } = {}) {
  const mock = await startGraftdeckMock();
  mocks.push(mock);
  const client = new GraftdeckClient({ url: mock.url, token: TOKEN, clientVersion: 't' });
  const leases = new GraftdeckLeases({ client, iosBackend: 'x86sim', pollMs: 5, ...options });
  return { mock, leases };
}

function lease(backend = 'ios-instance', leaseId = 'lease-1', leaseProvider = 'graftdeck'): DeviceLease {
  return { leaseId, tenantId: 't', runId: 'r', backend, leaseProvider, createdAt: 0, heartbeatAt: 0, expiresAt: 0 } as DeviceLease;
}

const opens = (mock: GraftdeckMock) => mock.requests.filter((r) => r.method === 'POST' && r.path === '/api/sessions');
const downs = (mock: GraftdeckMock) => mock.requests.filter((r) => r.path.endsWith('/down'));

/** Waits for `done`, failing after `ms` instead of holding the test file until its timeout. */
async function until(done: () => boolean, ms = 5_000): Promise<void> {
  const end = Date.now() + ms;
  while (!done()) {
    if (Date.now() > end) throw new Error(`condition not met within ${ms} ms`);
    await new Promise((r) => setTimeout(r, 2));
  }
}

test('allocate opens a Graftdeck session with the lease’s device and runtime and waits for ready', async () => {
  const { mock, leases } = await setup();
  mock.open.readyAfter = 2;
  const rented: string[] = [];
  const result = await leases.allocate(lease(), {
    flags: { device: ' iPhone 17 Pro ', providerOsVersion: '27.2' },
    rental: { beforeCreate: () => {}, rented: (id) => rented.push(id) },
  });
  assert.deepEqual(opens(mock)[0]!.body, { backend: 'x86sim', device: 'iPhone 17 Pro', runtime: '27.2' });
  const [sessionId] = [...mock.sessions.keys()];
  assert.deepEqual(rented, [sessionId]);
  assert.equal(mock.sessions.get(sessionId!)!.state, 'ready');
  assert.deepEqual(result, {
    providerSessionId: sessionId,
    graftdeckBackend: 'x86sim',
    device: {
      platform: 'apple',
      appleOs: 'ios',
      id: 'graftdeck:ios:lease-1',
      name: 'iPhone 17 Pro',
      kind: 'simulator',
      target: 'mobile',
      booted: true,
    },
  });
});

test('an Android lease opens on the android engine as an emulator device', async () => {
  const { mock, leases } = await setup();
  const result = await leases.allocate(lease('android-instance'), { flags: { device: 'Tablet' } });
  assert.deepEqual(opens(mock)[0]!.body, { backend: 'android', device: 'Tablet' });
  assert.equal((result!.device as { kind: string }).kind, 'emulator');
  assert.equal((result!.device as { id: string }).id, 'graftdeck:android:lease-1');
});

test('a lease of another provider or backend is left alone', async () => {
  const { mock, leases } = await setup();
  assert.equal(await leases.allocate(lease('ios-instance', 'l', 'revyl')), undefined);
  assert.equal(await leases.allocate(lease('web-instance')), undefined);
  assert.equal(mock.requests.length, 0);
});

test('provider profile fields Graftdeck does not read are refused before anything opens', async () => {
  const { mock, leases } = await setup();
  const error = await leases
    .allocate(lease(), { flags: { providerApp: 'https://x/app.zip', providerNetworkLogs: false } })
    .catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.code, 'INVALID_ARGS');
  assert.equal(error.details?.reason, GRAFTDECK_REASONS.refusedProfileField);
  assert.deepEqual(error.details?.fields, ['providerApp']);
  assert.equal(mock.requests.length, 0);
});

test('two allocations of one lease share one session', async () => {
  const { mock, leases } = await setup();
  mock.open.readyAfter = 3;
  const [a, b] = await Promise.all([leases.allocate(lease()), leases.allocate(lease())]);
  assert.equal(opens(mock).length, 1);
  assert.deepEqual(a, b);
});

test('a session that fails to start fails the allocation with Graftdeck’s reason', async () => {
  const { mock, leases } = await setup();
  mock.open.failWith = 'x86sim could not boot: out of memory';
  const error = await leases.allocate(lease()).catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.details?.reason, GRAFTDECK_REASONS.sessionEnded);
  assert.match(error.message, /failed: x86sim could not boot: out of memory/);
  assert.equal(leases.live('lease-1'), undefined);
});

test('a device not ready by the deadline fails typed and its session is closed', async () => {
  const { mock, leases } = await setup();
  mock.open.readyAfter = 1_000_000;
  const error = await leases.allocate(lease(), { deadline: Date.now() + 60 }).catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.details?.reason, GRAFTDECK_REASONS.allocationTimeout);
  assert.equal(downs(mock).length, 1);
  assert.equal([...mock.sessions.values()][0]!.state, 'closed');
});

test('a caller that cancels stops the wait and the session it opened is closed (ADR 0007)', async () => {
  const { mock, leases } = await setup();
  mock.open.readyAfter = 1_000_000;
  mock.open.answerDelayMs = 30;
  const controller = new AbortController();
  const pending = leases.allocate(lease(), { signal: controller.signal });
  // Cancel once the adapter waits for the device: its first read of the session comes after the open's answer.
  // The mock holds the session from the request on, so waiting for that alone could cancel the open itself, a
  // different case (an open Graftdeck may have made, kept as unconfirmed for the release).
  await until(() => mock.requests.some((r) => r.method === 'GET' && r.path.startsWith('/api/sessions/')));
  controller.abort(new Error('client went away'));
  await assert.rejects(pending, /client went away/);
  await until(() => downs(mock).length > 0);
  assert.equal([...mock.sessions.values()][0]!.state, 'closed');
});

test('inventory answers only for the lease that holds the device', async () => {
  const { leases } = await setup();
  await leases.allocate(lease());
  const devices = leases.inventory({ leaseProvider: 'graftdeck', leaseId: 'lease-1', platform: 'ios' } as never);
  assert.equal(devices?.[0]?.id, 'graftdeck:ios:lease-1');
  assert.deepEqual(leases.inventory({ leaseProvider: 'graftdeck', leaseId: 'lease-1', platform: 'android' } as never), []);
  assert.equal(leases.inventory({ leaseProvider: 'graftdeck', leaseId: 'other' } as never), null);
  assert.equal(leases.inventory({ leaseProvider: 'revyl', leaseId: 'lease-1' } as never), null);
});

test('release closes the session and is confirmed once Graftdeck reports it closed', async () => {
  const { mock, leases } = await setup();
  mock.open.closeAfter = 2;
  await leases.allocate(lease());
  const [sessionId] = [...mock.sessions.keys()];
  const released = await leases.release(lease());
  assert.deepEqual(released, { release: 'confirmed', provider: { providerSessionId: sessionId } });
  assert.equal(mock.sessions.get(sessionId!)!.state, 'closed');
  assert.equal(leases.live('lease-1'), undefined);
  assert.equal(await leases.release(lease()), undefined);
});

test('a close Graftdeck never confirms is released as unknown and kept for the retry', async () => {
  const { mock, leases } = await setup({ releaseTimeoutMs: 30 });
  mock.open.closeAfter = -1;
  await leases.allocate(lease());
  const released = await leases.release(lease());
  assert.equal(released?.release, 'unknown');
  assert.ok((released as { error: unknown }).error instanceof GraftdeckError);
  // The retry closes the same session, not a new one.
  const [sessionId] = [...mock.sessions.keys()];
  mock.sessions.get(sessionId!)!.state = 'closed';
  assert.equal((await leases.release(lease()))?.release, 'confirmed');
  assert.ok(downs(mock).every((r) => r.path.includes(sessionId!)));
});

test('heartbeat reads the session; a closed one is reported with the reason the daemon ends a lease on', async () => {
  const { mock, leases } = await setup();
  await leases.allocate(lease());
  assert.deepEqual(await leases.heartbeat(lease()), {
    providerSessionId: [...mock.sessions.keys()][0],
    graftdeckState: 'ready',
  });
  [...mock.sessions.values()][0]!.state = 'lost';
  assert.equal((await leases.heartbeat(lease()))?.graftdeckState, 'lost');
  [...mock.sessions.values()][0]!.state = 'closed';
  const error = await leases.heartbeat(lease()).catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  // contracts/src/lease-scope.ts `isProviderInstanceEndedError`: COMMAND_FAILED + this reason.
  assert.equal(error.code, 'COMMAND_FAILED');
  assert.equal(error.details?.reason, 'provider-instance-ended');
  // The session holds no device any more, so the lease's device is no longer live.
  assert.equal(leases.live('lease-1'), undefined);
  assert.equal(await leases.heartbeat(lease()), undefined);
});

test('a failed start whose close is not confirmed keeps the session for the release to close', async () => {
  const { mock, leases } = await setup({ releaseTimeoutMs: 30 });
  mock.open.failWith = 'boot failed';
  mock.failDown = 1;
  await assert.rejects(leases.allocate(lease()), GraftdeckError);
  const [sessionId] = [...mock.sessions.keys()];
  mock.sessions.get(sessionId!)!.state = 'ready';
  const released = await leases.release(lease());
  assert.deepEqual(released, { release: 'confirmed', provider: { providerSessionId: sessionId } });
  assert.equal(mock.sessions.get(sessionId!)!.state, 'closed');
  assert.equal(downs(mock).length, 2);
});

test('recoverRental closes a journaled session and is true only when that is confirmed', async () => {
  const { mock, leases } = await setup();
  await leases.allocate(lease());
  const [sessionId] = [...mock.sessions.keys()];
  const fresh = await setup();
  // A new runtime (a restarted daemon) with only the journaled id.
  fresh.mock.sessions.set(sessionId!, { ...mock.sessions.get(sessionId!)!, state: 'ready' });
  assert.equal(await fresh.leases.recoverRental(lease(), { instanceId: sessionId }), true);
  assert.equal(fresh.mock.sessions.get(sessionId!)!.state, 'closed');
  // Graftdeck has no such session: absence is confirmed.
  assert.equal(await fresh.leases.recoverRental(lease(), { instanceId: '20261214-000000-gone' }), true);
  // No id was journaled: nothing can be confirmed.
  assert.equal(await fresh.leases.recoverRental(lease(), {}), false);
});

test('shutdown closes every session and refuses new leases', async () => {
  const { mock, leases } = await setup();
  await leases.allocate(lease('ios-instance', 'a'));
  await leases.allocate(lease('android-instance', 'b'));
  await leases.shutdown();
  assert.ok([...mock.sessions.values()].every((s) => s.state === 'closed'));
  const error = await leases.allocate(lease('ios-instance', 'c')).catch((e: unknown) => e);
  assert.equal((error as GraftdeckError).details?.reason, GRAFTDECK_REASONS.leaseEnding);
});
