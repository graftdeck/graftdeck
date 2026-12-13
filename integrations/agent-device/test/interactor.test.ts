import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { afterEach, test } from 'node:test';
import { GraftdeckClient } from '../src/client.ts';
import { GRAFTDECK_REASONS, GraftdeckError } from '../src/errors.ts';
import { GraftdeckInteractor, isDeepLink } from '../src/interactor.ts';
import { ok, png, startGraftdeckMock, TOKEN, type GraftdeckMock } from './graftdeck-mock.ts';

const SESSION = '20261214-000000-000000000000000000000001';
const mocks: GraftdeckMock[] = [];
const dirs: string[] = [];
afterEach(async () => {
  await Promise.all(mocks.splice(0).map((mock) => mock.close()));
  await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
});

async function setup(platform: 'ios' | 'android') {
  const mock = await startGraftdeckMock();
  mocks.push(mock);
  const client = new GraftdeckClient({ url: mock.url, token: TOKEN, clientVersion: 't' });
  const interactor = new GraftdeckInteractor({ client, sessionId: SESSION, platform });
  const calls = () => mock.toolCalls.map(({ name, args }) => [name, args] as const);
  return { mock, interactor, calls };
}

const s = { session: SESSION };

test('iOS input goes to x86sim’s device tools in points, bound to the session', async () => {
  const { interactor, calls } = await setup('ios');
  await interactor.tap(201.5, 319);
  await interactor.longPress(10, 20, 1200);
  await interactor.type('hello wörld');
  await interactor.fill(5, 6, 'me@example.com');
  await interactor.scroll('down');
  await interactor.back();
  await interactor.home();
  assert.deepEqual(calls(), [
    ['device_tap', { ...s, x: 201.5, y: 319 }],
    ['device_long_press', { ...s, x: 10, y: 20, ms: 1200 }],
    ['device_type', { ...s, text: 'hello wörld', after: 'none' }],
    ['device_tap', { ...s, x: 5, y: 6 }],
    ['device_type', { ...s, text: 'me@example.com', clear: true, after: 'none' }],
    ['device_scroll', { ...s, direction: 'down', after: 'none' }],
    ['device_swipe', { ...s, direction: 'back', after: 'none' }],
    ['device_press', { ...s, button: 'home', after: 'none' }],
  ]);
});

test('apps open and close through Graftdeck’s session_app; links through open_url', async () => {
  const { interactor, calls } = await setup('ios');
  await interactor.open('com.example.app');
  await interactor.open('myapp://orders/42');
  await interactor.open('com.example.app', { launchArgs: ['-UITests', 'YES'], url: 'https://example.com' });
  await interactor.close('com.example.app');
  assert.deepEqual(calls(), [
    ['session_app', { ...s, action: 'launch', bundle_id: 'com.example.app' }],
    ['device_open_url', { ...s, url: 'myapp://orders/42' }],
    ['device_app_launch', { ...s, bundle_id: 'com.example.app', args: ['-UITests', 'YES'], after: 'none' }],
    ['device_open_url', { ...s, url: 'https://example.com' }],
    ['session_app', { ...s, action: 'terminate', bundle_id: 'com.example.app' }],
  ]);
  assert.equal(isDeepLink('com.example.app'), false);
  assert.equal(isDeepLink('https://example.com'), true);
});

test('Android input is in whole pixels; a long press is a held swipe on one point', async () => {
  const { interactor, calls } = await setup('android');
  await interactor.tap(100.4, 200.6);
  await interactor.longPress(50, 60, 900);
  await interactor.longPress(50, 60, 60_000);
  await interactor.back();
  await interactor.home();
  assert.deepEqual(calls(), [
    ['device_tap', { ...s, x: 100, y: 201 }],
    ['device_swipe', { ...s, x1: 50, y1: 60, x2: 50, y2: 60, duration_ms: 900 }],
    // Graftdeck bounds an Android swipe to 1–5000 ms (android_input.go).
    ['device_swipe', { ...s, x1: 50, y1: 60, x2: 50, y2: 60, duration_ms: 5000 }],
    ['device_key', { ...s, key: 'Back' }],
    ['device_key', { ...s, key: 'Home' }],
  ]);
});

test('Android typing: ASCII in chunks of 256, anything else refused before a call', async () => {
  const { interactor, calls } = await setup('android');
  const long = 'a'.repeat(300);
  await interactor.type(long);
  assert.deepEqual(calls(), [
    ['device_type', { ...s, text: 'a'.repeat(256) }],
    ['device_type', { ...s, text: 'a'.repeat(44) }],
  ]);
  for (const text of ['wörld', '100%s off', 'line\nbreak']) {
    const error = await interactor.type(text).catch((e: unknown) => e);
    assert.ok(error instanceof GraftdeckError);
    assert.equal(error.code, 'UNSUPPORTED_OPERATION');
  }
  assert.equal(calls().length, 2);
});

test('Android fill is refused rather than appended to the field', async () => {
  const { interactor, calls } = await setup('android');
  const error = await interactor.fill(1, 2, 'x').catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.details?.reason, GRAFTDECK_REASONS.unsupported);
  assert.equal(calls().length, 0);
});

test('Android scroll swipes across the screen size read once from a screenshot', async () => {
  const { mock, interactor, calls } = await setup('android');
  mock.tools.session_screenshot = () => ({
    content: [{ type: 'image', data: png(720, 1348).toString('base64'), mimeType: 'image/png' }],
  });
  await interactor.scroll('down');
  await interactor.scroll('left');
  assert.deepEqual(calls(), [
    ['session_screenshot', s],
    ['device_swipe', { ...s, x1: 360, y1: 674 + 270, x2: 360, y2: 674 - 270, duration_ms: 300 }],
    ['device_swipe', { ...s, x1: 360 - 144, y1: 674, x2: 360 + 144, y2: 674, duration_ms: 300 }],
  ]);
});

test('screenshot writes Graftdeck’s PNG to the path', async () => {
  const { mock, interactor } = await setup('ios');
  const image = png(402, 874);
  mock.tools.session_screenshot = () => ({
    content: [{ type: 'image', data: image.toString('base64'), mimeType: 'image/png' }, { type: 'text', text: 'saved: /x' }],
  });
  const dir = await mkdtemp(path.join(tmpdir(), 'gd-shot-'));
  dirs.push(dir);
  const out = path.join(dir, 'nested', 'shot.png');
  await interactor.screenshot(out);
  assert.deepEqual(await readFile(out), image);
  await assert.rejects(interactor.screenshot(out, { pixelDensity: 3 }), GraftdeckError);
});

test('options Graftdeck cannot honour are refused, not dropped', async () => {
  const ios = await setup('ios');
  await assert.rejects(ios.interactor.scroll('down', { pixels: 300 }), GraftdeckError);
  await assert.rejects(ios.interactor.fill(1, 2, ''), GraftdeckError);
  await assert.rejects(ios.interactor.setOrientation(), GraftdeckError);
  assert.equal(ios.calls().length, 0);
  const android = await setup('android');
  await assert.rejects(android.interactor.open('com.example.app', { launchArgs: ['-x'] }), GraftdeckError);
  assert.equal(android.calls().length, 0);
});

test('a tool Graftdeck answers with isError fails the command with its words', async () => {
  const { mock, interactor } = await setup('ios');
  mock.tools.device_tap = () => ({ isError: true, content: [{ type: 'text', text: 'device_tap is not available' }] });
  const error = await interactor.tap(1, 1).catch((e: unknown) => e);
  assert.ok(error instanceof GraftdeckError);
  assert.equal(error.code, 'COMMAND_FAILED');
  assert.match(error.message, /device_tap is not available/);
});

test('a delay types one character per call', async () => {
  const { interactor, calls } = await setup('ios');
  await interactor.type('ab', 1);
  assert.deepEqual(calls().map(([, args]) => args.text), ['a', 'b']);
});
