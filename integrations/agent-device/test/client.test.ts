import assert from 'node:assert/strict';
import { afterEach, test } from 'node:test';
import { GraftdeckClient } from '../src/client.ts';
import { GRAFTDECK_REASONS, GraftdeckError } from '../src/errors.ts';
import { ok, startGraftdeckMock, TOKEN, type GraftdeckMock } from './graftdeck-mock.ts';

const mocks: GraftdeckMock[] = [];
afterEach(async () => {
  await Promise.all(mocks.splice(0).map((mock) => mock.close()));
});

async function setup(token = TOKEN) {
  const mock = await startGraftdeckMock();
  mocks.push(mock);
  return { mock, client: new GraftdeckClient({ url: mock.url, token, clientVersion: '0.0.0-test' }) };
}

test('every call carries the token as a bearer header and never in the URL', async () => {
  const { mock, client } = await setup();
  await client.me();
  await client.callTool('status', {});
  assert.ok(mock.requests.length >= 3);
  for (const request of mock.requests) {
    assert.equal(request.headers.authorization, `Bearer ${TOKEN}`);
    assert.ok(!request.path.includes(TOKEN));
  }
});

test('a refused token is UNAUTHORIZED with a typed reason, and the error never repeats the token', async () => {
  const { client } = await setup('wrong-token-value');
  const error = await client.me().catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.code, 'UNAUTHORIZED');
  assert.equal(error.details?.reason, GRAFTDECK_REASONS.unauthorized);
  assert.ok(!JSON.stringify({ m: error.message, d: error.details }).includes('wrong-token-value'));
});

test('errors carry agent-device’s AppError brand so the daemon keeps their code and reason', async () => {
  const error = new GraftdeckError('COMMAND_FAILED', 'x', { reason: 'r' });
  // packages/kernel/src/errors.ts: AppError[Symbol.hasInstance] reads this global brand.
  assert.equal((error as unknown as Record<symbol, unknown>)[Symbol.for('agent-device.AppError')], true);
});

test('MCP: initialize once, then calls on the session id Graftdeck handed out', async () => {
  const { mock, client } = await setup();
  mock.tools.device_tap = () => ok('tapped');
  await client.callTool('device_tap', { session: 's', x: 1, y: 2 });
  await client.callTool('device_tap', { session: 's', x: 3, y: 4 });
  const mcpBodies = mock.requests.filter((r) => r.path === '/mcp').map((r) => (r.body as { method: string }).method);
  assert.deepEqual(mcpBodies, ['initialize', 'notifications/initialized', 'tools/call', 'tools/call']);
  assert.equal(mock.toolCalls.length, 2);
  assert.ok(mock.toolCalls[0]!.mcpSession, 'the calls carry the Mcp-Session-Id initialize got');
  assert.equal(mock.toolCalls[0]!.mcpSession, mock.toolCalls[1]!.mcpSession);
  assert.deepEqual(mock.toolCalls[1]!.args, { session: 's', x: 3, y: 4 });
});

test('MCP: an answer sent as an event stream after a progress event is read', async () => {
  const { mock, client } = await setup();
  mock.sse = true;
  mock.tools.session_run = () => ok('{"running": "com.example.app"}');
  const result = await client.callTool('session_run', { session: 's' });
  assert.equal(result.isError, false);
  assert.equal(result.text, '{"running": "com.example.app"}');
});

test('requireTool turns an isError answer into COMMAND_FAILED naming the tool and Graftdeck’s words', async () => {
  const { mock, client } = await setup();
  mock.tools.device_tap = () => ({ isError: true, content: [{ type: 'text', text: 'no element @e9' }] });
  const error = await client.requireTool('device_tap', { session: 's', target: '@e9' }).catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.code, 'COMMAND_FAILED');
  assert.equal(error.details?.reason, GRAFTDECK_REASONS.toolFailed);
  assert.match(error.message, /device_tap failed: no element @e9/);
});

test('HTTP statuses map to typed agent-device codes', async () => {
  const { mock, client } = await setup();
  mock.open.status = 409;
  const busy = await client.openSession({ backend: 'x86sim' }).catch((e: unknown) => e);
  assert.ok(busy instanceof GraftdeckError);
  assert.equal(busy.code, 'DEVICE_IN_USE');
  assert.equal(busy.details?.reason, GRAFTDECK_REASONS.busy);
  assert.match(busy.message, /live session limit reached/);
  mock.open.status = 501;
  const unsupported = await client.openSession({ backend: 'x86sim' }).catch((e: unknown) => e);
  assert.equal((unsupported as GraftdeckError).code, 'UNSUPPORTED_OPERATION');
});

test('an unreachable panel is a typed failure', async () => {
  const client = new GraftdeckClient({ url: 'http://127.0.0.1:9', token: TOKEN, clientVersion: 't', requestTimeoutMs: 2000 });
  const error = await client.me().catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.details?.reason, GRAFTDECK_REASONS.unreachable);
});

test('a missing session reads as undefined; a session id of another shape is never put in a path', async () => {
  const { mock, client } = await setup();
  assert.equal(await client.getSession('20261214-000000-unknown'), undefined);
  const before = mock.requests.length;
  await assert.rejects(client.getSession('../uploads/x'), GraftdeckError);
  assert.equal(mock.requests.length, before);
});

test('upload sends the bytes in chunks with Upload-Offset and returns the upload id', async () => {
  const { mock, client } = await setup();
  mock.uploadChunk = 4;
  const id = await client.upload('App.apk', Buffer.from('0123456789'));
  assert.equal(id, 'up_0a1b');
  assert.equal(mock.uploads.get('up_0a1b')?.toString(), '0123456789');
  const puts = mock.requests.filter((r) => r.method === 'PUT');
  assert.deepEqual(puts.map((r) => r.headers['upload-offset']), ['0', '4', '8']);
  assert.ok(puts.every((r) => r.path === '/api/uploads/up_0a1b'));
});

test('a long call has its own deadline and asks for progress; a normal call keeps the short one', async () => {
  const mock = await startGraftdeckMock();
  mocks.push(mock);
  const client = new GraftdeckClient({ url: mock.url, token: TOKEN, clientVersion: 't', requestTimeoutMs: 100 });
  mock.toolDelayMs.session_run = 300;
  mock.tools.session_run = () => ok('{"running": "com.example.app"}');
  const result = await client.requireTool('session_run', { session: 's' }, undefined, { timeoutMs: 5_000 });
  assert.equal(result.text, '{"running": "com.example.app"}');
  const call = mock.requests.find((r) => (r.body as { method?: string }).method === 'tools/call');
  assert.match(String((call!.body as { params: { _meta?: { progressToken?: unknown } } }).params._meta?.progressToken), /^agent-device-\d+$/);
  const short = await client.requireTool('session_run', { session: 's' }).catch((e: unknown) => e);
  assert.ok(short instanceof GraftdeckError);
  assert.equal(short.details?.reason, GRAFTDECK_REASONS.unreachable);
});
