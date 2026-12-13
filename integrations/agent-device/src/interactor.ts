// agent-device's Interactor on one Graftdeck session, through Graftdeck's MCP tools.
//
// Device input goes to the engine's own device tools, which Graftdeck binds to the session
// (`device_<tool>` with `session` in place of the engine's `phone`, docs/AGENTS.md "Tools"):
//   iOS (x86sim, points): tap, long_press, type, scroll, swipe, press, open_url, app_launch, snapshot
//     (x86sim tools/launcher/core/src/bin/mcp_parts/mod.rs input schemas)
//   Android (pixels): tap {x,y}, swipe {x1,y1,x2,y2,duration_ms}, key, type, open_url, snapshot
//     (internal/backend/android_input.go `DeviceTools`)
// Screenshots and app launch/terminate use Graftdeck's own `session_screenshot` and `session_app`,
// which both engines serve.

import { mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import type { GraftdeckClient, ToolResult } from './client.ts';
import type { GraftdeckPlatform } from './device.ts';
import { GRAFTDECK_REASONS, GraftdeckError, unsupported } from './errors.ts';
import {
  androidExtent,
  iosSnapshotTree,
  parseAndroidSnapshot,
  type AndroidSnapshotNode,
  type IosSnapshotTree,
  type ViewportSize,
} from './snapshot.ts';

export type GraftdeckInteractorSession = Readonly<{
  client: GraftdeckClient;
  sessionId: string;
  platform: GraftdeckPlatform;
}>;

export type ScrollDirection = 'up' | 'down' | 'left' | 'right';

/** What a snapshot read gives the glue, before agent-device's own readers interpret it. */
export type GraftdeckSnapshot =
  | Readonly<{ platform: 'ios'; ios: IosSnapshotTree }>
  | Readonly<{ platform: 'android'; android: readonly AndroidSnapshotNode[]; viewport: ViewportSize | undefined }>;

/** Android's `adb shell input text` limit in Graftdeck (android_input.go: 1–256 printable ASCII). */
const ANDROID_TEXT_CHUNK = 256;
const DEFAULT_LONG_PRESS_MS = 800;

/**
 * The provider-side half of agent-device's `Interactor` (packages/contracts/src/interactor-types.ts at
 * 496995bc). Members Graftdeck has no tool for are left out or refuse with `UNSUPPORTED_OPERATION`;
 * the glue's facts refuse them before they are reached.
 */
export class GraftdeckInteractor {
  private readonly session: GraftdeckInteractorSession;
  private readonly signal: AbortSignal | undefined;
  private androidScreen: ViewportSize | undefined;

  constructor(session: GraftdeckInteractorSession, signal?: AbortSignal) {
    this.session = session;
    this.signal = signal;
  }

  private get ios(): boolean {
    return this.session.platform === 'ios';
  }

  async open(app: string, options?: { url?: string; launchArgs?: string[] }): Promise<void> {
    if (isDeepLink(app)) {
      await this.device('open_url', { url: app });
      return;
    }
    const launchArgs = options?.launchArgs ?? [];
    if (launchArgs.length > 0) {
      if (!this.ios) {
        throw unsupported('open', 'Graftdeck launches an Android app without launch arguments.');
      }
      await this.device('app_launch', { bundle_id: app, args: launchArgs, after: 'none' });
    } else {
      await this.tool('session_app', { action: 'launch', bundle_id: app });
    }
    if (options?.url) await this.device('open_url', { url: options.url });
  }

  async openDevice(): Promise<void> {}

  async close(app: string): Promise<void> {
    if (app) await this.tool('session_app', { action: 'terminate', bundle_id: app });
  }

  async tap(x: number, y: number): Promise<void> {
    await this.device('tap', this.point(x, y));
  }

  /**
   * iOS: x86sim's `long_press`. Android: a swipe that starts and ends on the point over the hold
   * time, which is how `adb shell input swipe x y x y ms` holds a touch; Graftdeck bounds a swipe to
   * 1–5000 ms (android_input.go).
   */
  async longPress(x: number, y: number, durationMs = DEFAULT_LONG_PRESS_MS): Promise<void> {
    if (this.ios) {
      await this.device('long_press', { ...this.point(x, y), ms: Math.round(durationMs) });
      return;
    }
    const at = this.point(x, y);
    await this.device('swipe', {
      x1: at.x,
      y1: at.y,
      x2: at.x,
      y2: at.y,
      duration_ms: Math.min(5000, Math.max(1, Math.round(durationMs))),
    });
  }

  async focus(x: number, y: number): Promise<void> {
    await this.tap(x, y);
  }

  /** Types into whatever has the focus. A delay types one character per call. */
  async type(text: string, delayMs?: number): Promise<void> {
    if (delayMs && delayMs > 0) {
      for (const char of Array.from(text)) {
        await this.typeText(char);
        await sleep(delayMs, undefined, this.signal === undefined ? {} : { signal: this.signal });
      }
      return;
    }
    await this.typeText(text);
  }

  /**
   * iOS: taps the field, then x86sim's `type` with `clear` empties it and types, answering with the
   * field that got the text. Android has no clear in Graftdeck's tools, so fill is refused there
   * rather than appended to what the field holds.
   */
  async fill(x: number, y: number, text: string, delayMs?: number): Promise<Record<string, unknown>> {
    if (!this.ios) {
      throw unsupported(
        'fill',
        'Graftdeck’s Android tools cannot empty a field, so fill would append.',
        'Tap the field (press), then type.',
      );
    }
    if (text === '') {
      throw unsupported('fill', 'Graftdeck’s type needs text; an empty fill is not sent.');
    }
    if (delayMs && delayMs > 0) {
      throw unsupported('fill', 'Graftdeck fills a field at once.', 'Drop --delay-ms, or press the field and type with a delay.');
    }
    await this.tap(x, y);
    await this.device('type', { text, clear: true, after: 'none' });
    return { textEntryReadiness: 'focused-element' };
  }

  /**
   * iOS: x86sim's `scroll` (direction is where more content comes from, as agent-device's).
   * Android: one swipe across the middle 40 % of the screen, the finger moving against the direction.
   */
  async scroll(
    direction: ScrollDirection,
    options?: { amount?: number; pixels?: number; durationMs?: number },
  ): Promise<void> {
    if (options?.amount !== undefined || options?.pixels !== undefined || options?.durationMs !== undefined) {
      throw unsupported('scroll', 'Graftdeck scrolls a fixed distance per call.', 'Drop the amount, --pixels and --duration-ms.');
    }
    if (this.ios) {
      await this.device('scroll', { direction, after: 'none' });
      return;
    }
    const { width, height } = await this.screen();
    const cx = Math.round(width / 2);
    const cy = Math.round(height / 2);
    const dx = Math.round(width * 0.2);
    const dy = Math.round(height * 0.2);
    const [x1, y1, x2, y2] = {
      down: [cx, cy + dy, cx, cy - dy],
      up: [cx, cy - dy, cx, cy + dy],
      right: [cx + dx, cy, cx - dx, cy],
      left: [cx - dx, cy, cx + dx, cy],
    }[direction];
    await this.device('swipe', { x1, y1, x2, y2, duration_ms: 300 });
  }

  /** Graftdeck's `session_screenshot`: a PNG on both engines (iOS one pixel per point). */
  async screenshot(outPath: string, options?: { pixelDensity?: number }): Promise<void> {
    if (options?.pixelDensity !== undefined && options.pixelDensity !== 1) {
      throw unsupported('screenshot', 'Graftdeck’s screenshot has one fixed scale.', 'Drop --pixel-density.');
    }
    const png = await this.png();
    await mkdir(path.dirname(outPath), { recursive: true });
    await writeFile(outPath, png);
  }

  /**
   * agent-device's snapshot result. The reading is Graftdeck's; the interpretation is agent-device's
   * own (capture-kit for iOS, the WebDriver Android parser), loaded on first use.
   */
  async snapshot(): Promise<unknown> {
    const { toAgentDeviceSnapshot } = await import('./agent-device-snapshot.ts');
    return await toAgentDeviceSnapshot(await this.readSnapshot(), this.session.sessionId);
  }

  /** Graftdeck's snapshot, read into the shapes agent-device's readers take. */
  async readSnapshot(): Promise<GraftdeckSnapshot> {
    if (this.ios) {
      const result = await this.device('snapshot', { json: true });
      return { platform: 'ios', ios: iosSnapshotTree(structured(result)) };
    }
    const result = await this.device('snapshot', {});
    const nodes = parseAndroidSnapshot(result.text);
    return { platform: 'android', android: nodes, viewport: this.androidScreen ?? androidExtent(nodes) };
  }

  async back(): Promise<void> {
    if (this.ios) await this.device('swipe', { direction: 'back', after: 'none' });
    else await this.device('key', { key: 'Back' });
  }

  async home(): Promise<void> {
    if (this.ios) await this.device('press', { button: 'home', after: 'none' });
    else await this.device('key', { key: 'Home' });
  }

  async setOrientation(): Promise<never> {
    throw unsupported('orientation', 'The Graftdeck provider does not rotate devices yet.');
  }

  async setSetting(): Promise<never> {
    throw unsupported('settings', 'The Graftdeck provider does not change device settings yet.');
  }

  private async typeText(text: string): Promise<void> {
    if (this.ios) {
      await this.device('type', { text, after: 'none' });
      return;
    }
    // Graftdeck's Android type is `adb shell input text`: printable ASCII, 1–256 characters, no "%s".
    if (!/^[\x20-\x7e]+$/.test(text) || text.includes('%s')) {
      throw unsupported(
        'type',
        'Graftdeck types printable ASCII on Android (adb input text).',
        'Type ASCII text, or open a deep link that carries the value.',
      );
    }
    for (let at = 0; at < text.length; at += ANDROID_TEXT_CHUNK) {
      await this.device('type', { text: text.slice(at, at + ANDROID_TEXT_CHUNK) });
    }
  }

  /** Points on iOS (x86sim) and whole pixels on Android (adb), each the unit its snapshot uses. */
  private point(x: number, y: number): { x: number; y: number } {
    if (!Number.isFinite(x) || !Number.isFinite(y) || x < 0 || y < 0) {
      throw new GraftdeckError('INVALID_ARGS', 'A point needs two non-negative numbers.', {
        reason: GRAFTDECK_REASONS.unsupported,
      });
    }
    return this.ios ? { x, y } : { x: Math.round(x), y: Math.round(y) };
  }

  /** The Android screen's size in pixels, read once from a screenshot's PNG header. */
  private async screen(): Promise<ViewportSize> {
    if (this.androidScreen) return this.androidScreen;
    this.androidScreen = pngSize(await this.png());
    return this.androidScreen;
  }

  private async png(): Promise<Buffer> {
    const result = await this.tool('session_screenshot', {});
    const image = result.content.find((part) => part.type === 'image' && typeof part.data === 'string');
    if (!image?.data) {
      throw new GraftdeckError('COMMAND_FAILED', 'Graftdeck’s screenshot carried no image.', {
        reason: GRAFTDECK_REASONS.responseInvalid,
      });
    }
    return Buffer.from(image.data, 'base64');
  }

  private async device(tool: string, args: Record<string, unknown>): Promise<ToolResult> {
    return await this.tool(`device_${tool}`, args);
  }

  private async tool(name: string, args: Record<string, unknown>): Promise<ToolResult> {
    return await this.session.client.requireTool(
      name,
      { session: this.session.sessionId, ...args },
      this.signal,
    );
  }
}

/** The structured result, or the JSON text an engine answered with when it carries none. */
function structured(result: ToolResult): unknown {
  if (result.structuredContent !== undefined) return result.structuredContent;
  try {
    return JSON.parse(result.text);
  } catch {
    return undefined;
  }
}

/** A deep link or web address rather than an app id: it has a URI scheme. */
export function isDeepLink(target: string): boolean {
  return /^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(target);
}

/** Width and height from a PNG's IHDR chunk (bytes 16–23). */
export function pngSize(png: Uint8Array): ViewportSize {
  const signature = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];
  const view = Buffer.from(png.buffer, png.byteOffset, png.byteLength);
  if (view.length < 24 || !signature.every((b, i) => view[i] === b) || view.toString('latin1', 12, 16) !== 'IHDR') {
    throw new GraftdeckError('COMMAND_FAILED', 'Graftdeck’s screenshot is not a PNG.', {
      reason: GRAFTDECK_REASONS.responseInvalid,
    });
  }
  return { width: view.readUInt32BE(16), height: view.readUInt32BE(20) };
}
