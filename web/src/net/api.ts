// REST and WebSocket access. A token (needed when the server was started
// with --auth-token) is passed in the URL fragment, #token=…, kept in
// sessionStorage and removed from the address bar; it is sent as a bearer
// header on REST calls and as ?access_token= on the WebSocket.
import { parseEvent, type GEvent } from '../state/events';

const TOKEN_KEY = 'gauntlet.token';

function readToken(): string {
  const m = /(?:^|[#&])token=([^&]+)/.exec(location.hash);
  if (m?.[1]) {
    const t = decodeURIComponent(m[1]);
    sessionStorage.setItem(TOKEN_KEY, t);
    history.replaceState(null, '', location.pathname + location.search);
    return t;
  }
  return sessionStorage.getItem(TOKEN_KEY) ?? '';
}

const token = readToken();

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

async function request<T>(method: 'GET' | 'POST', path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' };
  if (token) headers.Authorization = `Bearer ${token}`;
  if (method === 'POST') headers['Content-Type'] = 'application/json';
  const resp = await fetch(path, { method, headers, body: body === undefined ? (method === 'POST' ? '{}' : undefined) : JSON.stringify(body) });
  const text = await resp.text();
  let data: unknown = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    /* not JSON */
  }
  if (!resp.ok) {
    const msg = typeof data === 'object' && data !== null && 'error' in data ? String((data as { error: unknown }).error) : resp.statusText;
    throw new ApiError(resp.status, msg);
  }
  return data as T;
}

export const getJSON = <T>(path: string): Promise<T> => request<T>('GET', path);
export const postJSON = <T>(path: string, body?: unknown): Promise<T> => request<T>('POST', path, body);

export interface ServerState {
  status: 'idle' | 'running' | 'paused' | 'stopping' | 'ended' | 'replay';
  mode: string;
  run_id?: string;
  arm?: string;
  season: { last_seq: number; ended: boolean } | null;
  cap_usd: number;
  model_families: Record<string, string>;
  family_colors: Record<string, string>;
  banner?: string;
}

export interface DiffResponse { attempt_id: string; base_commit?: string; head_commit?: string; live: boolean; diff: string }

/** download fetches a file with the auth header and saves it. */
export async function download(path: string, fallbackName: string): Promise<void> {
  const headers: Record<string, string> = {};
  if (token) headers.Authorization = `Bearer ${token}`;
  const resp = await fetch(path, { headers });
  if (!resp.ok) {
    let msg = resp.statusText;
    try {
      msg = ((await resp.json()) as { error?: string }).error ?? msg;
    } catch {
      /* keep the status text */
    }
    throw new ApiError(resp.status, msg);
  }
  const name = /filename="([^"]+)"/.exec(resp.headers.get('Content-Disposition') ?? '')?.[1] ?? fallbackName;
  const url = URL.createObjectURL(await resp.blob());
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export type StreamStatus = 'connecting' | 'open' | 'closed';

/**
 * EventStream follows /ws/events. After a disconnect it reconnects with
 * exponential backoff from the sequence after the last one it delivered,
 * so no event is lost or repeated.
 */
export class EventStream {
  private ws: WebSocket | null = null;
  private stopped = false;
  private backoff = 500;
  private timer = 0;

  constructor(
    private nextSeq: () => number,
    private onEvent: (e: GEvent) => void,
    private onStatus: (s: StreamStatus) => void,
  ) {}

  start(): void {
    this.stopped = false;
    this.connect();
  }

  stop(): void {
    this.stopped = true;
    clearTimeout(this.timer);
    this.ws?.close();
    this.ws = null;
  }

  private connect(): void {
    if (this.stopped) return;
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const q = new URLSearchParams({ from: String(this.nextSeq()) });
    if (token) q.set('access_token', token);
    this.onStatus('connecting');
    const ws = new WebSocket(`${proto}//${location.host}/ws/events?${q}`);
    this.ws = ws;
    ws.onopen = () => {
      this.backoff = 500;
      this.onStatus('open');
    };
    ws.onmessage = (m) => {
      if (typeof m.data !== 'string') return;
      const e = parseEvent(m.data);
      if (e && e.seq === this.nextSeq()) this.onEvent(e);
    };
    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.onStatus('closed');
      if (this.stopped) return;
      this.timer = window.setTimeout(() => this.connect(), this.backoff);
      this.backoff = Math.min(this.backoff * 2, 10_000);
    };
  }
}
