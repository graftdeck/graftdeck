// Glue: a Graftdeck snapshot through agent-device's own snapshot readers, as the Revyl provider does
// (packages/provider-revyl/src/snapshot.ts at 496995bc). This module imports agent-device at run
// time, so it runs only inside a build bundled with agent-device's packages (scripts/build.sh); the
// `node --test` suite covers the readings it consumes (snapshot.ts), not this module.

import type { SnapshotRuntimeResult } from '@agent-device/contracts/interactor-types';
import type { ThirdPartySnapshotProducer } from '@agent-device/contracts/snapshot-producers';
import { acquireProviderKeyboard } from '@agent-device/contracts/tap-keyboard-occlusion';
import type { GraftdeckSnapshot } from './interactor.ts';
import { androidUiautomatorXml } from './snapshot.ts';

/** Third-party producer identities: snapshot-producers.ts accepts them on every channel. */
const IOS_PRODUCER = 'graftdeck-ios-tree' as ThirdPartySnapshotProducer;
const ANDROID_PRODUCER = 'graftdeck-android-tree' as ThirdPartySnapshotProducer;

export async function toAgentDeviceSnapshot(
  snapshot: GraftdeckSnapshot,
  sessionId: string,
): Promise<SnapshotRuntimeResult> {
  if (snapshot.platform === 'ios') {
    const [{ flattenIosTree, resolveIosAxTreeViewport }, { interpretIosNode }, acquisition] =
      await Promise.all([
        import('@agent-device/capture-kit/ios-ax-tree'),
        import('@agent-device/capture-kit/ios-node-interpretation'),
        import('@agent-device/capture-kit/ios-snapshot-acquisition'),
      ]);
    const { tree, viewport: screen } = snapshot.ios;
    const viewport = resolveIosAxTreeViewport(tree, screen);
    return acquisition.createIosSnapshotAcquisition({
      producer: IOS_PRODUCER,
      ...acquireProviderKeyboard({
        nodes: flattenIosTree(tree).map((node) => interpretIosNode(node)),
        viewport: viewport.kind === 'missing' ? null : viewport.rect,
      }),
      viewport,
      lineage: { targetId: sessionId },
    });
  }
  const [{ parseWebDriverAndroidSnapshotNodes }, { stampSnapshotIdentity }] = await Promise.all([
    import('@agent-device/provider-webdriver/android-snapshot'),
    import('@agent-device/contracts/snapshot-producers'),
  ]);
  const viewport = snapshot.viewport;
  const { nodes, keyboard } = acquireProviderKeyboard({
    nodes: parseWebDriverAndroidSnapshotNodes(androidUiautomatorXml(snapshot.android)),
    viewport: viewport === undefined ? null : { x: 0, y: 0, ...viewport },
  });
  return stampSnapshotIdentity(
    { nodes, keyboard, ...(viewport === undefined ? {} : { viewport }) },
    { backend: 'android', producer: ANDROID_PRODUCER },
  ) satisfies SnapshotRuntimeResult;
}
