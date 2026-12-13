import assert from 'node:assert/strict';
import { afterEach, test } from 'node:test';
import { GraftdeckClient } from '../src/client.ts';
import { GraftdeckError } from '../src/errors.ts';
import { GraftdeckInteractor } from '../src/interactor.ts';
import { androidExtent, androidUiautomatorXml, iosSnapshotTree, parseAndroidSnapshot } from '../src/snapshot.ts';
import { startGraftdeckMock, TOKEN, type GraftdeckMock } from './graftdeck-mock.ts';

/** x86sim `snapshot` JSON, schema 1, with the fields docs/JSON.md lists (trimmed to what is read). */
const X86SIM_SNAPSHOT = {
  schema: 1,
  phone: 'pool-1',
  front: ['com.apple.Preferences'],
  screen: [402, 874],
  overlay: false,
  ms: 12,
  elements: [
    { ref: '@e17', role: 'button', label: 'General', id: 'com.apple.settings.general', frame: [0, 295, 402, 48], app: 'com.apple.Preferences', layer: 'app', window: 'UIWindow', pid: 41, oid: 'a' },
    { ref: '@e28', role: 'searchfield', label: 'Search', value: '', frame: [16, 805, 370, 36], app: 'com.apple.Preferences', layer: 'app', window: 'UIWindow', pid: 41, oid: 'b' },
    { ref: '@e30', role: 'switch', label: 'Wi-Fi', value: '1', selected: true, frame: [330, 400, 51, 31], app: 'com.apple.Preferences', layer: 'app', window: 'UIWindow', pid: 41, oid: 'c' },
    { ref: '@e31', role: 'button', label: 'Hidden', enabled: false, covered: true, frame: [0, 0, 10, 10], app: 'x', layer: 'app', window: 'W', pid: 41, oid: 'd' },
    { ref: '@e40', role: 'cell', label: 'Below', offscreen: true, frame: [0, 2000, 402, 44], app: 'x', layer: 'app', window: 'W', pid: 41, oid: 'e' },
    { ref: '@e42', role: 'heading', label: 'Settings', frame: [16, 60, 200, 40], app: 'x', layer: 'app', window: 'W', pid: 41, oid: 'g' },
    { ref: '@e41', role: 'mystery', label: 'Odd', frame: [1, 2, 3, 4], app: 'x', layer: 'app', window: 'W', pid: 41, oid: 'f' },
  ],
};

test('iOS: x86sim’s structured snapshot becomes one application root with typed elements', () => {
  const { tree, viewport } = iosSnapshotTree(X86SIM_SNAPSHOT);
  assert.deepEqual(viewport, { width: 402, height: 874 });
  assert.equal(tree.length, 1);
  const root = tree[0]!;
  assert.equal(root.type, 'Application');
  assert.deepEqual(root.frame, { x: 0, y: 0, width: 402, height: 874 });
  assert.deepEqual(root.children, [
    { type: 'Button', label: 'General', identifier: 'com.apple.settings.general', frame: { x: 0, y: 295, width: 402, height: 48 }, enabled: true, hittable: true, pid: 41 },
    { type: 'SearchField', label: 'Search', frame: { x: 16, y: 805, width: 370, height: 36 }, enabled: true, hittable: true, pid: 41 },
    { type: 'Switch', label: 'Wi-Fi', value: '1', frame: { x: 330, y: 400, width: 51, height: 31 }, enabled: true, selected: true, hittable: true, pid: 41 },
    { type: 'Button', label: 'Hidden', frame: { x: 0, y: 0, width: 10, height: 10 }, enabled: false, hittable: false, pid: 41 },
    { type: 'StaticText', label: 'Settings', frame: { x: 16, y: 60, width: 200, height: 40 }, enabled: true, traits: ['Header'], hittable: true, pid: 41 },
    { type: 'Other', label: 'Odd', frame: { x: 1, y: 2, width: 3, height: 4 }, enabled: true, hittable: true, pid: 41 },
  ]);
});

test('iOS: anything but x86sim snapshot JSON is refused', () => {
  for (const bad of [undefined, 'text', { schema: 2, elements: [] }, { schema: 1 }]) {
    assert.throws(() => iosSnapshotTree(bad), GraftdeckError);
  }
});

/**
 * Lines in the form android_ui.go writes (`androidNodeLine`), the quoted values copied from Go's
 * strconv.Quote output for the same strings (go run, 14 Dec 2026).
 */
const ANDROID_SNAPSHOT = [
  'e1000001 FrameLayout resource-id="android:id/content" bounds=[0,0][720,1348]',
  'e1000002 TextView text="Say \\"hi\\"\\\\now" bounds=[10,20][110,60]',
  'e1000003 Button text="héllo ✓ 😀" content-desc="tab\\there\\nnew" resource-id="com.example:id/ok" clickable focused bounds=[100,1200][620,1300]',
  'e1000004 EditText text="bell\\a\\x7f" clickable enabled=false editable bounds=[0,100][720,180]',
  'e1000005 "Weird Class" text="\\xffa" content-desc="\\u200b zero width" checkable checked scrollable bounds=invalid',
  '[Snapshot limited to 5 elements]',
].join('\n');

test('Android: Graftdeck’s snapshot lines are read back, Go quoting included', () => {
  const nodes = parseAndroidSnapshot(ANDROID_SNAPSHOT);
  assert.equal(nodes.length, 5);
  assert.deepEqual(nodes[1], {
    ref: 'e1000002', className: 'TextView', text: 'Say "hi"\\now',
    clickable: false, checkable: false, checked: false, focused: false, editable: false, scrollable: false, enabled: true,
    bounds: { x1: 10, y1: 20, x2: 110, y2: 60 },
  });
  assert.equal(nodes[2]!.text, 'héllo ✓ 😀');
  assert.equal(nodes[2]!.contentDesc, 'tab\there\nnew');
  assert.equal(nodes[2]!.resourceId, 'com.example:id/ok');
  assert.equal(nodes[2]!.clickable && nodes[2]!.focused, true);
  assert.equal(nodes[3]!.text, 'bell\x07\x7f');
  assert.equal(nodes[3]!.enabled, false);
  assert.equal(nodes[3]!.editable, true);
  assert.equal(nodes[4]!.className, 'Weird Class');
  assert.equal(nodes[4]!.text, '�a');
  assert.equal(nodes[4]!.contentDesc, '​ zero width');
  assert.equal(nodes[4]!.bounds, undefined);
  assert.deepEqual(androidExtent(nodes), { width: 720, height: 1348 });
  assert.deepEqual(parseAndroidSnapshot('No meaningful Android UI nodes'), []);
});

test('Android: a line that is not Graftdeck’s form fails the snapshot', () => {
  for (const bad of ['Button bounds=[0,0][1,1]', 'e1 Button text="open', 'e1 Button text="\\q"']) {
    assert.throws(() => parseAndroidSnapshot(bad), GraftdeckError);
  }
});

test('Android: the nodes become a flat, escaped uiautomator dump without untouchable nodes', () => {
  const xml = androidUiautomatorXml(parseAndroidSnapshot(ANDROID_SNAPSHOT));
  assert.match(xml, /^<\?xml version='1.0' encoding='UTF-8' standalone='yes' \?><hierarchy rotation="0">/);
  assert.equal((xml.match(/<node /g) ?? []).length, 4);
  assert.match(xml, /class="android.widget.TextView" content-desc="" /);
  assert.match(xml, /text="Say &quot;hi&quot;\\now"/);
  assert.match(xml, /class="android.widget.Button" content-desc="tab&#9;here&#10;new" checkable="false" checked="false" clickable="true" enabled="true" focusable="true" focused="true"/);
  assert.match(xml, /text="bell\x7f" resource-id="" class="android.widget.EditText".* enabled="false" .*editable="true" bounds="\[0,100\]\[720,180\]"/);
  assert.match(xml, /class="android.widget.FrameLayout"/);
  assert.doesNotMatch(xml, /Weird Class/);
});

const mocks: GraftdeckMock[] = [];
afterEach(async () => {
  await Promise.all(mocks.splice(0).map((mock) => mock.close()));
});

test('readSnapshot asks iOS for the structured snapshot and Android for its text', async () => {
  const mock = await startGraftdeckMock();
  mocks.push(mock);
  const client = new GraftdeckClient({ url: mock.url, token: TOKEN, clientVersion: 't' });
  mock.tools.device_snapshot = (args) =>
    args.json
      ? { content: [{ type: 'text', text: '@e17 button "General"' }], structuredContent: X86SIM_SNAPSHOT }
      : { content: [{ type: 'text', text: ANDROID_SNAPSHOT }] };
  const ios = await new GraftdeckInteractor({ client, sessionId: 's1', platform: 'ios' }).readSnapshot();
  assert.equal(ios.platform, 'ios');
  assert.equal(ios.platform === 'ios' && ios.ios.tree[0]!.children!.length, 6);
  const android = await new GraftdeckInteractor({ client, sessionId: 's1', platform: 'android' }).readSnapshot();
  assert.equal(android.platform === 'android' && android.android.length, 5);
  assert.deepEqual(android.platform === 'android' && android.viewport, { width: 720, height: 1348 });
  assert.deepEqual(mock.toolCalls.map((c) => c.args), [{ session: 's1', json: true }, { session: 's1' }]);
});
