// A small client for the two Graftdeck surfaces the provider uses (docs/API.md, docs/AGENTS.md):
//
// - the panel's JSON API for the session lifecycle: POST /api/sessions (202 + job),
//   GET /api/sessions/{id}, POST /api/sessions/{id}/down, GET /api/me, POST/PUT /api/uploads;
// - the MCP server at /mcp (Streamable HTTP) for what only it offers: the device tools
//   (`device_snapshot`, `device_tap`, ...), `session_screenshot`, `session_app` and `session_run`.
//
// Both take `Authorization: Bearer <token>`. The token is never put in a URL, an error or a result.

import { GRAFTDECK_REASONS, GraftdeckError, shortText } from './errors.ts';

export type GraftdeckClientOptions = Readonly<{
  url: string;
  token: string;
  clientVersion: string;
  /** Bounds one HTTP request; a device tool waits for the screen to settle, so this is generous. */
  requestTimeoutMs?: number;
}>;

/** The session record fields the provider reads (internal/store/store.go `Session`). */
export type GraftdeckSession = Readonly<{
  id: string;
  state: GraftdeckSessionState;
  backend: string;
  device: string;
  runtime?: string;
  reason?: string;
}>;

/** internal/store/store.go: preparing, ready, release_pending, closing, lost, closed, failed. */
export type GraftdeckSessionState =
  | 'preparing'
  | 'ready'
  | 'release_pending'
  | 'closing'
  | 'lost'
  | 'closed'
  | 'failed';

/** A panel job (internal/panel/jobs.go): what POST /api/sessions and /down answer with 202. */
export type GraftdeckJob = Readonly<{
  id: string;
  kind: string;
  session_id?: string;
  state: string;
  error?: string;
}>;

export type GraftdeckMe = Readonly<{
  role?: string;
  perms?: readonly string[];
  org?: Readonly<{ id?: string; name?: string }>;
}>;

export type OpenSessionRequest = Readonly<{
  backend: string;
  device?: string;
  runtime?: string;
}>;

/** One MCP tool answer: its content, structured content and whether it is an error. */
export type ToolResult = Readonly<{
  isError: boolean;
  content: readonly Readonly<{ type: string; text?: string; data?: string; mimeType?: string }>[];
  structuredContent?: unknown;
  /** Every text part joined, for messages and the Android snapshot. */
  text: string;
}>;

const DEFAULT_REQUEST_TIMEOUT_MS = 120_000;
const MCP_PROTOCOL_VERSION = '2025-06-18';

export class GraftdeckClient {
  private readonly url: string;
  private readonly token: string;
  private readonly clientVersion: string;
  private readonly requestTimeoutMs: number;
  private mcpSession: string | undefined;
  private mcpReady: Promise<void> | undefined;
  private nextId = 1;

  constructor(options: GraftdeckClientOptions) {
    this.url = options.url;
    this.token = options.token;
    this.clientVersion = options.clientVersion;
    this.requestTimeoutMs = options.requestTimeoutMs ?? DEFAULT_REQUEST_TIMEOUT_MS;
  }

  async me(signal?: AbortSignal): Promise<GraftdeckMe> {
    return asObject(await this.json('GET', '/api/me', undefined, signal), '/api/me') as GraftdeckMe;
  }

  /** POST /api/sessions: records the session and starts the device; answers with the `up` job. */
  async openSession(request: OpenSessionRequest, signal?: AbortSignal): Promise<GraftdeckJob> {
    const job = asObject(await this.json('POST', '/api/sessions', request, signal), 'session open');
    if (typeof job.id !== 'string' || typeof job.session_id !== 'string' || !job.session_id) {
      throw invalidResponse('POST /api/sessions answered without a session id.');
    }
    return job as GraftdeckJob;
  }

  /** The session, or `undefined` when Graftdeck has no such session (404). */
  async getSession(id: string, signal?: AbortSignal): Promise<GraftdeckSession | undefined> {
    const answer = await this.json('GET', `/api/sessions/${sessionPath(id)}`, undefined, signal, {
      notFound: true,
    });
    if (answer === NOT_FOUND) return undefined;
    const session = asObject(asObject(answer, 'session').session, 'session');
    if (typeof session.id !== 'string' || typeof session.state !== 'string') {
      throw invalidResponse('GET /api/sessions/{id} answered without an id and a state.');
    }
    return session as GraftdeckSession;
  }

  /** POST /api/sessions/{id}/down: starts the close; `false` when the session is already gone. */
  async closeSession(id: string, signal?: AbortSignal): Promise<boolean> {
    const answer = await this.json('POST', `/api/sessions/${sessionPath(id)}/down`, {}, signal, {
      notFound: true,
    });
    return answer !== NOT_FOUND;
  }

  /** POST /api/uploads, then the bytes in chunks with `Upload-Offset` (docs/API.md "uploads"). */
  async upload(name: string, bytes: Uint8Array, signal?: AbortSignal): Promise<string> {
    const started = asObject(
      await this.json('POST', '/api/uploads', { name, size: bytes.byteLength }, signal),
      'upload',
    );
    const upload = asObject(started.upload, 'upload');
    const chunk = typeof started.chunk === 'number' && started.chunk > 0 ? started.chunk : 0;
    if (typeof upload.id !== 'string' || chunk === 0) {
      throw invalidResponse('POST /api/uploads answered without an upload id or chunk size.');
    }
    // The answer's `url` is `/api/uploads/{upload.id}` (docs/API.md); it is built here from the id
    // instead, so a panel served under a path prefix keeps that prefix and no host can be named.
    const target = `/api/uploads/${sessionPath(upload.id)}`;
    for (let offset = 0; offset < bytes.byteLength; offset += chunk) {
      const part = bytes.subarray(offset, Math.min(bytes.byteLength, offset + chunk));
      const response = await this.request('PUT', target, part, signal, {
        'Content-Type': 'application/octet-stream',
        'Upload-Offset': String(offset),
      });
      await response.body?.cancel();
    }
    return upload.id;
  }

  /**
   * One MCP `tools/call`; an `isError` answer is returned, not thrown, so callers can word it.
   * `long` gives the call its own deadline and a progress token: Graftdeck then sends progress every
   * 15 s as an event stream (docs/AGENTS.md "Long calls"), so the answer's headers arrive long before
   * Node's fetch would give up waiting for them (undici's 300 s headers timeout).
   */
  async callTool(
    name: string,
    args: Readonly<Record<string, unknown>>,
    signal?: AbortSignal,
    long?: Readonly<{ timeoutMs: number }>,
  ): Promise<ToolResult> {
    await this.initializeMcp(signal);
    const params = {
      name,
      arguments: args,
      ...(long === undefined ? {} : { _meta: { progressToken: `agent-device-${this.nextId}` } }),
    };
    const result = asObject(await this.mcp('tools/call', params, signal, long?.timeoutMs), name);
    const content = Array.isArray(result.content) ? (result.content as ToolResult['content']) : [];
    return {
      isError: result.isError === true,
      content,
      ...(result.structuredContent === undefined
        ? {}
        : { structuredContent: result.structuredContent }),
      text: content
        .filter((part) => part.type === 'text' && typeof part.text === 'string')
        .map((part) => part.text)
        .join('\n'),
    };
  }

  /** The tool's answer, or a typed failure naming the tool and Graftdeck's own words. */
  async requireTool(
    name: string,
    args: Readonly<Record<string, unknown>>,
    signal?: AbortSignal,
    long?: Readonly<{ timeoutMs: number }>,
  ): Promise<ToolResult> {
    const result = await this.callTool(name, args, signal, long);
    if (!result.isError) return result;
    throw new GraftdeckError(
      'COMMAND_FAILED',
      `Graftdeck ${name} failed: ${shortText(result.text) || 'no message'}`,
      { reason: GRAFTDECK_REASONS.toolFailed, tool: name },
    );
  }

  /**
   * MCP asks a client to initialize first. Graftdeck answers without it (internal/mcp/mcp.go keeps a
   * caller per Mcp-Session-Id and makes one for a request without), but the initialize names this
   * client in the session's timeline, so it is sent once.
   */
  private initializeMcp(signal?: AbortSignal): Promise<void> {
    this.mcpReady ??= (async () => {
      await this.mcp(
        'initialize',
        {
          protocolVersion: MCP_PROTOCOL_VERSION,
          capabilities: {},
          clientInfo: { name: 'agent-device-graftdeck', version: this.clientVersion },
        },
        signal,
      );
      await this.mcpNotify('notifications/initialized', signal);
    })().catch((error: unknown) => {
      this.mcpReady = undefined;
      throw error;
    });
    return this.mcpReady;
  }

  private async mcp(
    method: string,
    params: unknown,
    signal?: AbortSignal,
    timeoutMs?: number,
  ): Promise<unknown> {
    const id = this.nextId++;
    const response = await this.request(
      'POST',
      '/mcp',
      JSON.stringify({ jsonrpc: '2.0', id, method, params }),
      signal,
      this.mcpHeaders(),
      timeoutMs === undefined ? {} : { timeoutMs },
    );
    const session = response.headers.get('mcp-session-id');
    if (session) this.mcpSession = session;
    const message = await readRpcAnswer(response, id);
    if (message.error !== undefined) {
      const error = asObject(message.error, method);
      throw new GraftdeckError(
        'COMMAND_FAILED',
        `Graftdeck MCP ${method} failed: ${shortText(String(error.message ?? 'no message'))}`,
        { reason: GRAFTDECK_REASONS.responseInvalid },
      );
    }
    return message.result;
  }

  private async mcpNotify(method: string, signal?: AbortSignal): Promise<void> {
    const response = await this.request(
      'POST',
      '/mcp',
      JSON.stringify({ jsonrpc: '2.0', method }),
      signal,
      this.mcpHeaders(),
    );
    await response.body?.cancel();
  }

  private mcpHeaders(): Record<string, string> {
    return {
      'Content-Type': 'application/json',
      Accept: 'application/json, text/event-stream',
      'MCP-Protocol-Version': MCP_PROTOCOL_VERSION,
      ...(this.mcpSession === undefined ? {} : { 'Mcp-Session-Id': this.mcpSession }),
    };
  }

  private async json(
    method: string,
    path: string,
    body: unknown,
    signal: AbortSignal | undefined,
    options: { notFound?: boolean } = {},
  ): Promise<unknown> {
    const response = await this.request(
      method,
      path,
      body === undefined ? undefined : JSON.stringify(body),
      signal,
      body === undefined ? {} : { 'Content-Type': 'application/json' },
      options,
    );
    if (response.status === 404 && options.notFound) {
      await response.body?.cancel();
      return NOT_FOUND;
    }
    const text = await response.text();
    try {
      return text ? JSON.parse(text) : {};
    } catch {
      throw invalidResponse(`${method} ${path} answered with something that is not JSON.`);
    }
  }

  /** One HTTP request with the token, a deadline, the caller's signal and typed HTTP failures. */
  private async request(
    method: string,
    path: string,
    body: string | Uint8Array | undefined,
    signal: AbortSignal | undefined,
    headers: Record<string, string>,
    options: { notFound?: boolean; timeoutMs?: number } = {},
  ): Promise<Response> {
    signal?.throwIfAborted();
    const deadline = AbortSignal.timeout(options.timeoutMs ?? this.requestTimeoutMs);
    let response: Response;
    try {
      response = await fetch(`${this.url}${path}`, {
        method,
        headers: {
          Authorization: `Bearer ${this.token}`,
          'User-Agent': `agent-device-graftdeck/${this.clientVersion}`,
          ...headers,
        },
        ...(body === undefined ? {} : { body }),
        redirect: 'error',
        signal: signal === undefined ? deadline : AbortSignal.any([signal, deadline]),
      });
    } catch (error) {
      if (signal?.aborted) throw signal.reason ?? error;
      throw new GraftdeckError(
        'COMMAND_FAILED',
        `Graftdeck at ${this.url} did not answer ${method} ${routeName(path)}.`,
        {
          reason: GRAFTDECK_REASONS.unreachable,
          hint: 'Check GRAFTDECK_URL and that the panel is reachable from this machine.',
        },
        error,
      );
    }
    if (response.ok || (response.status === 404 && options.notFound)) return response;
    throw await httpFailure(response, method, path);
  }
}

const NOT_FOUND = Symbol('not found');

async function httpFailure(response: Response, method: string, path: string): Promise<GraftdeckError> {
  let message = '';
  try {
    const parsed = JSON.parse(await response.text()) as { error?: unknown };
    if (typeof parsed.error === 'string') message = shortText(parsed.error);
  } catch {
    // The body is not Graftdeck's {"error"} shape: the status alone says what happened.
  }
  const route = `${method} ${routeName(path)}`;
  const said = message ? `: ${message}` : '';
  switch (response.status) {
    case 401:
      return new GraftdeckError('UNAUTHORIZED', `Graftdeck refused the token (${route})${said}`, {
        reason: GRAFTDECK_REASONS.unauthorized,
        status: 401,
        hint: 'Make a new agent or personal token on the panel’s Agents page and set GRAFTDECK_TOKEN. A token from the MCP browser sign-in works only at /mcp.',
      });
    case 403:
      return new GraftdeckError('UNAUTHORIZED', `Graftdeck’s role check refused ${route}${said}`, {
        reason: GRAFTDECK_REASONS.forbidden,
        status: 403,
        hint: 'Opening and driving sessions needs a token with the developer role or higher.',
      });
    case 409:
      return new GraftdeckError('DEVICE_IN_USE', `Graftdeck is busy or at a limit (${route})${said}`, {
        reason: GRAFTDECK_REASONS.busy,
        status: 409,
        retriable: true,
      });
    case 501:
      return new GraftdeckError('UNSUPPORTED_OPERATION', `Graftdeck’s engine cannot do ${route}${said}`, {
        reason: GRAFTDECK_REASONS.notSupported,
        status: 501,
      });
    case 400:
      return new GraftdeckError('INVALID_ARGS', `Graftdeck refused ${route}${said}`, {
        reason: GRAFTDECK_REASONS.responseInvalid,
        status: 400,
      });
    default:
      return new GraftdeckError('COMMAND_FAILED', `Graftdeck answered ${response.status} to ${route}${said}`, {
        reason: GRAFTDECK_REASONS.unreachable,
        status: response.status,
      });
  }
}

/**
 * The JSON-RPC answer to request `id`: plain JSON, or the `message` event that carries it when the
 * server switched the answer to an event stream (it does once it sends progress, mcp.go).
 */
async function readRpcAnswer(response: Response, id: number): Promise<Record<string, unknown>> {
  const text = await response.text();
  const candidates = (response.headers.get('content-type') ?? '').includes('text/event-stream')
    ? text
        .split(/\r?\n\r?\n/)
        .map((event) =>
          event
            .split(/\r?\n/)
            .filter((line) => line.startsWith('data:'))
            .map((line) => line.slice(5).replace(/^ /, ''))
            .join('\n'),
        )
        .filter(Boolean)
    : [text];
  for (const candidate of candidates) {
    let message: unknown;
    try {
      message = JSON.parse(candidate);
    } catch {
      continue;
    }
    if (isRecord(message) && message.id === id) return message;
  }
  throw invalidResponse('The MCP answer carried no reply to the request.');
}

/** A session id goes into a path, so it must be what Graftdeck issues (store.go idRe). */
function sessionPath(id: string): string {
  if (!/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(id)) {
    throw invalidResponse('A Graftdeck session id has an unexpected shape.');
  }
  return id;
}

/** The route without ids, so an error names what was called but not which session. */
function routeName(path: string): string {
  return path.replace(/^\/api\/(sessions|uploads)\/[^/]+/, '/api/$1/{id}');
}

function asObject(value: unknown, what: string): Record<string, unknown> {
  if (isRecord(value)) return value;
  throw invalidResponse(`Graftdeck answered ${what} with something that is not an object.`);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function invalidResponse(message: string): GraftdeckError {
  return new GraftdeckError('COMMAND_FAILED', message, { reason: GRAFTDECK_REASONS.responseInvalid });
}
