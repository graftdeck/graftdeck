// A local stand-in for a Graftdeck panel: the routes the provider calls, with the shapes
// internal/panel and internal/mcp answer with (docs/API.md). No test reaches a real service.

import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import type { AddressInfo } from 'node:net';

export const TOKEN = 'test-token-not-a-secret';

export type MockSession = {
  id: string;
  state: string;
  backend: string;
  device: string;
  runtime?: string;
  reason?: string;
  /** GET reads left before a preparing session turns `ready` (or `failed` with `failWith`). */
  readyAfter: number;
  failWith?: string;
  /** GET reads left after /down before the session reads `closed`; -1 never closes. */
  closeAfter?: number;
};

export type ToolHandler = (args: Record<string, unknown>) => Record<string, unknown>;

export type Recorded = { method: string; path: string; body: unknown; headers: IncomingMessage['headers'] };

export type GraftdeckMock = {
  url: string;
  requests: Recorded[];
  toolCalls: { name: string; args: Record<string, unknown>; mcpSession: string | undefined }[];
  sessions: Map<string, MockSession>;
  uploads: Map<string, Buffer>;
  me: Record<string, unknown>;
  tools: Record<string, ToolHandler>;
  /** Next sessions: how many reads until ready, and whether they fail. */
  open: {
    readyAfter: number;
    failWith?: string;
    status?: number;
    closeAfter?: number;
    /** The session exists from the request on, but its 202 answer leaves this many ms later. */
    answerDelayMs?: number;
  };
  /** Answer MCP calls as an event stream with a progress event first, as mcp.go does once it sends progress. */
  sse: boolean;
  uploadChunk: number;
  /** How many /down calls answer 500 before one works. */
  failDown: number;
  /** A tool's answer comes this many ms after its call. */
  toolDelayMs: Record<string, number>;
  close(): Promise<void>;
};

export async function startGraftdeckMock(): Promise<GraftdeckMock> {
  let sessionCount = 0;
  const mock: GraftdeckMock = {
    url: '',
    requests: [],
    toolCalls: [],
    sessions: new Map(),
    uploads: new Map(),
    me: {
      kind: 'token',
      via: 'token',
      role: 'developer',
      perms: ['view', 'use'],
      org: { id: 'org-1', name: 'Acme' },
    },
    tools: {},
    open: { readyAfter: 1 },
    sse: false,
    uploadChunk: 4,
    failDown: 0,
    toolDelayMs: {},
    close: async () => {},
  };

  const server = createServer(async (req, res) => {
    const body = await readBody(req);
    const url = new URL(req.url ?? '/', 'http://mock');
    const parsed = body.length && req.headers['content-type']?.includes('json') ? JSON.parse(body.toString()) : body;
    mock.requests.push({ method: req.method ?? '', path: url.pathname, body: parsed, headers: req.headers });
    if (req.headers.authorization !== `Bearer ${TOKEN}`) return json(res, 401, { error: 'sign in first' });
    const route = `${req.method} ${url.pathname}`;
    let m: RegExpExecArray | null;
    if (route === 'GET /api/me') return json(res, 200, mock.me);
    if (route === 'POST /api/sessions') {
      if (mock.open.status) return json(res, mock.open.status, { error: 'live session limit reached' });
      const request = parsed as Record<string, string>;
      sessionCount += 1;
      const id = `20261214-000000-${String(sessionCount).padStart(24, '0')}`;
      mock.sessions.set(id, {
        id,
        state: 'preparing',
        backend: request.backend,
        device: request.device ?? (request.backend === 'android' ? 'Phone' : 'iPhone 17 Pro'),
        ...(request.runtime ? { runtime: request.runtime } : {}),
        readyAfter: mock.open.readyAfter,
        ...(mock.open.failWith ? { failWith: mock.open.failWith } : {}),
        ...(mock.open.closeAfter === undefined ? {} : { closeAfter: mock.open.closeAfter }),
      });
      const job = { id: `job-${sessionCount}`, kind: 'up', session_id: id, title: 'Open', state: 'running' };
      if (mock.open.answerDelayMs) await new Promise((r) => setTimeout(r, mock.open.answerDelayMs));
      return json(res, 202, job);
    }
    if ((m = /^GET \/api\/sessions\/([^/]+)$/.exec(route))) {
      const s = mock.sessions.get(m[1]!);
      if (!s) return json(res, 404, { error: `no session ${m[1]}` });
      if (s.state === 'preparing') {
        if (s.readyAfter <= 0) {
          s.state = s.failWith ? 'failed' : 'ready';
          if (s.failWith) s.reason = s.failWith;
        } else s.readyAfter -= 1;
      } else if (s.state === 'closing' && s.closeAfter !== undefined && s.closeAfter >= 0) {
        if (s.closeAfter === 0) s.state = 'closed';
        else s.closeAfter -= 1;
      }
      const { readyAfter: _r, failWith: _f, closeAfter: _c, ...record } = s;
      return json(res, 200, { session: { ...record, versions: {}, created: '2026-12-14T00:00:00Z' }, files: {}, jobs: [] });
    }
    if ((m = /^POST \/api\/sessions\/([^/]+)\/down$/.exec(route))) {
      const s = mock.sessions.get(m[1]!);
      if (!s) return json(res, 404, { error: `no session ${m[1]}` });
      if (mock.failDown > 0) {
        mock.failDown -= 1;
        return json(res, 500, { error: 'store is locked' });
      }
      if (s.state !== 'closed' && s.state !== 'failed') {
        s.state = s.closeAfter === undefined || s.closeAfter === 0 ? 'closed' : 'closing';
      }
      return json(res, 202, { id: 'job-down', kind: 'down', session_id: s.id, title: 'Close the session', state: 'running' });
    }
    if (route === 'POST /api/uploads') {
      const request = parsed as { name: string; size: number };
      mock.uploads.set('up_0a1b', Buffer.alloc(0));
      return json(res, 200, {
        upload: { id: 'up_0a1b', size: request.size, received: 0, done: false },
        url: '/api/uploads/up_0a1b',
        chunk: mock.uploadChunk,
      });
    }
    if ((m = /^PUT \/api\/uploads\/([^/]+)$/.exec(route))) {
      const have = mock.uploads.get(m[1]!);
      if (!have) return json(res, 404, { error: 'no upload' });
      if (Number(req.headers['upload-offset']) !== have.length) return json(res, 409, { error: 'offset', offset: have.length });
      mock.uploads.set(m[1]!, Buffer.concat([have, body]));
      return json(res, 200, { id: m[1], received: have.length + body.length });
    }
    if (route === 'POST /mcp') return mcp(mock, req, res, parsed as Record<string, unknown>);
    return json(res, 404, { error: 'no route' });
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  mock.url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  // close() alone waits for every open connection to end; a client's keep-alive or a held event stream kept a test
  // file running in CI (14 Dec 2026, Node 22: the run stopped after interactor.test.ts's last test until cancelled).
  mock.close = () =>
    new Promise((resolve) => {
      server.close(() => resolve());
      server.closeAllConnections();
    });
  return mock;
}

let mcpSessions = 0;

async function mcp(mock: GraftdeckMock, req: IncomingMessage, res: ServerResponse, message: Record<string, unknown>) {
  const sid = (req.headers['mcp-session-id'] as string | undefined) ?? `mcp-${++mcpSessions}`;
  res.setHeader('Mcp-Session-Id', sid);
  if (message.id === undefined) {
    res.writeHead(202).end();
    return;
  }
  let result: unknown;
  if (message.method === 'initialize') {
    result = { protocolVersion: '2025-06-18', capabilities: { tools: {} }, serverInfo: { name: 'graftdeck', version: 'test' } };
  } else if (message.method === 'tools/call') {
    const params = message.params as { name: string; arguments: Record<string, unknown> };
    mock.toolCalls.push({ name: params.name, args: params.arguments, mcpSession: req.headers['mcp-session-id'] as string | undefined });
    const delay = mock.toolDelayMs[params.name];
    if (delay) await new Promise((resolve) => setTimeout(resolve, delay));
    const handler = mock.tools[params.name];
    result = handler
      ? handler(params.arguments)
      : { content: [{ type: 'text', text: 'ok' }] };
  } else {
    result = undefined;
  }
  const answer = { jsonrpc: '2.0', id: message.id, result };
  if (mock.sse && req.headers.accept?.includes('text/event-stream')) {
    res.writeHead(200, { 'Content-Type': 'text/event-stream' });
    const progress = { jsonrpc: '2.0', method: 'notifications/progress', params: { progressToken: 1, progress: 1 } };
    res.end(`event: message\ndata: ${JSON.stringify(progress)}\n\nevent: message\ndata: ${JSON.stringify(answer)}\n\n`);
    return;
  }
  json(res, 200, answer);
}

function json(res: ServerResponse, status: number, value: unknown) {
  res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(value));
}

async function readBody(req: IncomingMessage): Promise<Buffer> {
  const chunks: Buffer[] = [];
  for await (const chunk of req) chunks.push(chunk as Buffer);
  return Buffer.concat(chunks);
}

/** A PNG header of the given size: enough for the interactor's IHDR read and a written file. */
export function png(width: number, height: number): Buffer {
  const head = Buffer.alloc(33);
  Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]).copy(head, 0);
  head.writeUInt32BE(13, 8);
  head.write('IHDR', 12, 'latin1');
  head.writeUInt32BE(width, 16);
  head.writeUInt32BE(height, 20);
  return head;
}

/** What a Graftdeck device tool answers when it worked. */
export const ok = (text = 'ok') => ({ content: [{ type: 'text', text }] });
