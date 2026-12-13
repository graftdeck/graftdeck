// Graftdeck's `device_snapshot` answers, read into shapes agent-device's own snapshot readers take.
//
// iOS (x86sim): the MCP snapshot's structured result is x86sim's `snapshot` JSON (schema 1): every
// element with `ref`, `role`, `label`, `value`, `id`, states and `frame` [x, y, width, height] in
// points, plus `screen` [width, height] (x86sim docs/JSON.md "snapshot"). It becomes an AX node tree
// in the shape capture-kit's `flattenIosTree` reads (`IosTreeNode`, packages/capture-kit/src/
// ios-ax-tree.ts at 496995bc), the same reader Revyl's iOS hierarchy goes through.
//
// Android: Graftdeck answers text, one line per meaningful node: `e<N> <class> text="…"
// content-desc="…" resource-id="…" <flags> bounds=[x1,y1][x2,y2]` (internal/backend/android_ui.go
// `androidNodeLine`), values quoted by Go's strconv.Quote. It becomes a uiautomator dump, the input
// of the WebDriver Android parser Revyl's Android hierarchy goes through. Graftdeck's text is flat
// and keeps only a class's last name, so the tree has no nesting (NOTES.md: gaps).

import type { IosTreeNode } from '@agent-device/capture-kit/ios-ax-tree';
import { GRAFTDECK_REASONS, GraftdeckError } from './errors.ts';

export type ViewportSize = Readonly<{ width: number; height: number }>;

export type IosSnapshotTree = Readonly<{ tree: IosTreeNode[]; viewport: ViewportSize | undefined }>;

type X86SimElement = Readonly<{
  ref?: unknown;
  role?: unknown;
  label?: unknown;
  value?: unknown;
  id?: unknown;
  frame?: unknown;
  enabled?: unknown;
  selected?: unknown;
  focused?: unknown;
  covered?: unknown;
  offscreen?: unknown;
  pid?: unknown;
}>;

/**
 * x86sim role -> the XCUIElement type name agent-device's iOS snapshots publish (every value here is a
 * `name` in agent-device's contracts/fixtures/ios-element-type-names.json at 496995bc). A heading is
 * StaticText with the `Header` trait, which capture-kit reads as `heading` (ios-ax-tree.ts `mapIosNode`).
 */
const IOS_ROLE_TYPES: Readonly<Record<string, string>> = {
  adjustable: 'Slider',
  button: 'Button',
  cell: 'Cell',
  checkbox: 'CheckBox',
  heading: 'StaticText',
  icon: 'Icon',
  image: 'Image',
  key: 'Key',
  link: 'Link',
  list: 'Table',
  menu: 'Menu',
  pageindicator: 'PageIndicator',
  picker: 'Picker',
  progress: 'ProgressIndicator',
  searchfield: 'SearchField',
  securefield: 'SecureTextField',
  slider: 'Slider',
  stepper: 'Stepper',
  switch: 'Switch',
  tab: 'Button',
  tabbar: 'TabBar',
  text: 'StaticText',
  textfield: 'TextField',
  textview: 'TextView',
  toggle: 'Switch',
  webview: 'WebView',
};

/**
 * The x86sim snapshot as one application root whose children are the elements on screen. Elements
 * x86sim reports scrolled out of view are left out: agent-device's snapshot is what is on screen.
 */
export function iosSnapshotTree(structured: unknown): IosSnapshotTree {
  if (!isRecord(structured) || structured.schema !== 1 || !Array.isArray(structured.elements)) {
    throw invalidSnapshot('iOS', 'it is not x86sim snapshot JSON (schema 1)');
  }
  const viewport = readSize(structured.screen);
  const children: IosTreeNode[] = [];
  for (const raw of structured.elements as X86SimElement[]) {
    if (!isRecord(raw) || raw.offscreen === true) continue;
    const frame = readFrame(raw.frame);
    if (frame === undefined) continue;
    const role = typeof raw.role === 'string' ? raw.role : 'element';
    children.push({
      type: IOS_ROLE_TYPES[role] ?? 'Other',
      ...textField('label', raw.label),
      ...textField('identifier', raw.id),
      ...textField('value', raw.value),
      frame,
      enabled: raw.enabled !== false,
      ...(raw.selected === true ? { selected: true } : {}),
      ...(role === 'heading' ? { traits: ['Header'] } : {}),
      hittable: raw.covered !== true && raw.enabled !== false,
      ...(typeof raw.pid === 'number' ? { pid: raw.pid } : {}),
    });
  }
  const root: IosTreeNode = {
    type: 'Application',
    frame: { x: 0, y: 0, width: viewport?.width ?? 0, height: viewport?.height ?? 0 },
    children,
  };
  return { tree: [root], viewport };
}

/** One Android node as Graftdeck's snapshot line states it. */
export type AndroidSnapshotNode = Readonly<{
  ref: string;
  className: string;
  text?: string;
  contentDesc?: string;
  resourceId?: string;
  bounds?: Readonly<{ x1: number; y1: number; x2: number; y2: number }>;
  clickable: boolean;
  checkable: boolean;
  checked: boolean;
  focused: boolean;
  enabled: boolean;
  editable: boolean;
  scrollable: boolean;
}>;

const ANDROID_FLAGS = ['clickable', 'checkable', 'checked', 'focused', 'editable', 'scrollable'] as const;

/** Parses Graftdeck's Android snapshot text; a line it cannot read fails the whole snapshot. */
export function parseAndroidSnapshot(text: string): AndroidSnapshotNode[] {
  const nodes: AndroidSnapshotNode[] = [];
  for (const line of text.split('\n')) {
    if (!line.trim() || line === 'No meaningful Android UI nodes') continue;
    if (/^\[Snapshot limited to \d+ elements\]$/.test(line)) continue;
    nodes.push(parseAndroidLine(line));
  }
  return nodes;
}

function parseAndroidLine(line: string): AndroidSnapshotNode {
  const match = /^(e\d+) (.+)$/.exec(line);
  if (!match) throw invalidSnapshot('Android', 'a line has no element reference');
  const reader = new LineReader(match[2]!);
  const className = reader.peek() === '"' ? reader.quoted() : reader.word();
  const fields: Record<string, string> = {};
  const flags = new Set<string>();
  let bounds: AndroidSnapshotNode['bounds'];
  while (!reader.done()) {
    reader.expect(' ');
    const key = /^(text|content-desc|resource-id)=/.exec(reader.rest());
    if (key) {
      reader.skip(key[0].length);
      fields[key[1]!] = reader.quoted();
      continue;
    }
    const word = reader.word();
    if (word.startsWith('bounds=')) {
      const b = /^bounds=\[(\d+),(\d+)\]\[(\d+),(\d+)\]$/.exec(word);
      bounds = b ? { x1: +b[1]!, y1: +b[2]!, x2: +b[3]!, y2: +b[4]! } : undefined;
    } else {
      flags.add(word);
    }
  }
  return {
    ref: match[1]!,
    className,
    ...(fields.text === undefined ? {} : { text: fields.text }),
    ...(fields['content-desc'] === undefined ? {} : { contentDesc: fields['content-desc'] }),
    ...(fields['resource-id'] === undefined ? {} : { resourceId: fields['resource-id'] }),
    ...(bounds === undefined ? {} : { bounds }),
    ...Object.fromEntries(ANDROID_FLAGS.map((flag) => [flag, flags.has(flag)])),
    enabled: !flags.has('enabled=false'),
  } as AndroidSnapshotNode;
}

/** android_ui.go keeps a class's last name only; the widget package is put back for known ones. */
const ANDROID_VIEW_CLASSES = new Set(['View', 'ViewGroup', 'SurfaceView', 'TextureView']);

/**
 * The nodes as a uiautomator dump (flat: every node a child of the root), the format the WebDriver
 * Android parser reads. A node without usable bounds is left out: it cannot be touched.
 */
export function androidUiautomatorXml(nodes: readonly AndroidSnapshotNode[]): string {
  const lines = nodes
    .filter((node) => node.bounds !== undefined)
    .map((node, index) => {
      const b = node.bounds!;
      const attrs: [string, string][] = [
        ['index', String(index)],
        ['text', node.text ?? ''],
        ['resource-id', node.resourceId ?? ''],
        ['class', androidClass(node.className)],
        ['content-desc', node.contentDesc ?? ''],
        ['checkable', String(node.checkable)],
        ['checked', String(node.checked)],
        ['clickable', String(node.clickable)],
        ['enabled', String(node.enabled)],
        ['focusable', String(node.clickable || node.editable)],
        ['focused', String(node.focused)],
        ['scrollable', String(node.scrollable)],
        ['editable', String(node.editable)],
        ['bounds', `[${b.x1},${b.y1}][${b.x2},${b.y2}]`],
      ];
      return `<node ${attrs.map(([k, v]) => `${k}="${xmlEscape(v)}"`).join(' ')} />`;
    });
  return `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?><hierarchy rotation="0">${lines.join('')}</hierarchy>`;
}

/** The box the nodes cover: the screen when the snapshot has a full-screen node. */
export function androidExtent(nodes: readonly AndroidSnapshotNode[]): ViewportSize | undefined {
  let width = 0;
  let height = 0;
  for (const node of nodes) {
    if (!node.bounds) continue;
    width = Math.max(width, node.bounds.x2);
    height = Math.max(height, node.bounds.y2);
  }
  return width > 0 && height > 0 ? { width, height } : undefined;
}

function androidClass(name: string): string {
  if (name.includes('.') || name === 'node') return name;
  return ANDROID_VIEW_CLASSES.has(name) ? `android.view.${name}` : `android.widget.${name}`;
}

/** Reads one snapshot line: words, and strings quoted the way Go's strconv.Quote writes them. */
class LineReader {
  private readonly line: string;
  private at = 0;

  constructor(line: string) {
    this.line = line;
  }

  done(): boolean {
    return this.at >= this.line.length;
  }

  peek(): string {
    return this.line[this.at] ?? '';
  }

  rest(): string {
    return this.line.slice(this.at);
  }

  skip(count: number): void {
    this.at += count;
  }

  expect(char: string): void {
    if (this.line[this.at] !== char) throw invalidSnapshot('Android', `expected "${char}"`);
    this.at += 1;
  }

  word(): string {
    const end = this.line.indexOf(' ', this.at);
    const word = this.line.slice(this.at, end === -1 ? undefined : end);
    if (!word) throw invalidSnapshot('Android', 'an empty field');
    this.at += word.length;
    return word;
  }

  quoted(): string {
    this.expect('"');
    let out = '';
    const bytes: number[] = [];
    const flush = () => {
      if (bytes.length) out += Buffer.from(bytes.splice(0)).toString('utf8');
    };
    for (;;) {
      const char = this.line[this.at];
      if (char === undefined) throw invalidSnapshot('Android', 'an unterminated string');
      this.at += 1;
      if (char === '"') break;
      if (char !== '\\') {
        flush();
        out += char;
        continue;
      }
      const escape = this.line[this.at];
      this.at += 1;
      const simple: Record<string, string> = {
        a: '\x07', b: '\b', f: '\f', n: '\n', r: '\r', t: '\t', v: '\v', '\\': '\\', '"': '"',
      };
      if (escape !== undefined && escape in simple) {
        flush();
        out += simple[escape];
      } else if (escape === 'x') {
        bytes.push(this.hex(2));
      } else if (escape === 'u' || escape === 'U') {
        flush();
        out += String.fromCodePoint(this.hex(escape === 'u' ? 4 : 8));
      } else {
        throw invalidSnapshot('Android', 'an unknown escape');
      }
    }
    flush();
    return out;
  }

  private hex(digits: number): number {
    const text = this.line.slice(this.at, this.at + digits);
    if (!new RegExp(`^[0-9a-fA-F]{${digits}}$`).test(text)) throw invalidSnapshot('Android', 'a bad escape');
    this.at += digits;
    return Number.parseInt(text, 16);
  }
}

function readFrame(value: unknown): IosTreeNode['frame'] | undefined {
  if (!Array.isArray(value) || value.length !== 4 || !value.every(Number.isFinite)) return undefined;
  const [x, y, width, height] = value as number[];
  return { x, y, width, height };
}

function readSize(value: unknown): ViewportSize | undefined {
  if (!Array.isArray(value) || value.length !== 2 || !value.every(Number.isFinite)) return undefined;
  const [width, height] = value as number[];
  return width! > 0 && height! > 0 ? { width: width!, height: height! } : undefined;
}

function textField(key: 'label' | 'identifier' | 'value', value: unknown): Partial<IosTreeNode> {
  return typeof value === 'string' && value !== '' ? { [key]: value } : {};
}

function xmlEscape(value: string): string {
  return value
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    // A parser normalises a raw newline or tab in an attribute to a space (XML 1.0 §3.3.3).
    .replace(/\n/g, '&#10;')
    .replace(/\r/g, '&#13;')
    .replace(/\t/g, '&#9;')
    // XML 1.0 has no way to write the other C0 controls.
    .replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f]/g, '');
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function invalidSnapshot(platform: string, why: string): GraftdeckError {
  return new GraftdeckError('COMMAND_FAILED', `Graftdeck's ${platform} snapshot is not readable: ${why}.`, {
    reason: GRAFTDECK_REASONS.responseInvalid,
  });
}
