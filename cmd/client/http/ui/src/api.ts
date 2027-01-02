import { type Change, elements, type KV, members, parseKV, parseKVs, patchPath, withRawValue } from './json.ts';
import type { KeyRef } from './keys.ts';

// the UI is served from /ui/, the API from its parent
const root = new URL('../', document.baseURI);

export type Expiry = { ttl: number } | { time: string };

export interface KVWrite extends KeyRef {
  value?: string; // raw
  is_deleted?: boolean;
  expected_version?: number | undefined;
  expires_at?: Expiry | undefined;
}

// the next ones are set while a change waits for a compaction
export interface Settings {
  compression: boolean;
  next_compression?: boolean;
  block_index: boolean;
  next_block_index?: boolean;
}

interface RequestOptions extends RequestInit {
  headers?: Record<string, string>;
  query?: Record<string, string | undefined>;
}

export class ApiError extends Error {
  readonly status: number; // 0 when the server could not be reached

  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

export async function request(method: string, path: string | URL, { body, headers = {}, query = {}, ...rest }: RequestOptions = {}): Promise<Response> {
  const url = new URL(path, root);
  for (const [name, value] of Object.entries(query)) {
    if (value) url.searchParams.set(name, value);
  }

  let response: Response;
  try {
    response = await fetch(url, {
      method,
      body: body ?? null,
      headers: body === undefined ? headers : { 'Content-Type': 'application/json', ...headers },
      ...rest,
    });
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') throw err;
    throw new ApiError(0, "Can't reach the server. Check that it's running and try again.");
  }
  if (!response.ok) {
    let parsed: { error?: string; message?: string } | undefined;
    try {
      parsed = JSON.parse(await response.text()) as typeof parsed;
    } catch { /* not JSON */ }
    const message = parsed?.error ?? parsed?.message ?? `The server answered with status ${response.status}.`;
    throw new ApiError(response.status, message);
  }
  return response;
}

// The server unescapes path parameters, a slash included (%2F). Only a whole "." or ".." segment
// can't be sent, as the URL resolves it even when it is escaped.
function pathParam(value: string, name: string): string {
  if (value === '.' || value === '..') {
    throw new ApiError(400, `The HTTP API can't use "${value}" as a ${name} here.`);
  }
  return encodeURIComponent(value);
}

const verify = (on: boolean): Record<string, string> => (on ? { 'X-RE-VERIFY-LATEST': 'true' } : {});
const keysBody = (keys: KeyRef[]): string => JSON.stringify(keys.map(({ keyspace, key }) => ({ keyspace, key })));

export async function listKeyspaces(reVerify: boolean): Promise<string[]> {
  const response = await request('GET', 'keyspaces', { headers: verify(reVerify) });
  return (await response.json() as { name: string }[]).map((item) => item.name);
}

export async function getKVs(keys: KeyRef[], reVerify = false): Promise<KV[]> {
  const response = await request('POST', 'kvs/get', { body: keysBody(keys), headers: verify(reVerify) });
  return parseKVs(await response.text());
}

export async function existKVs(keys: KeyRef[], reVerify: boolean): Promise<Omit<KV, 'value'>[]> {
  const response = await request('POST', 'kvs/exist', { body: keysBody(keys), headers: verify(reVerify) });
  return response.json();
}

export async function listKVs(keyspace: string, query: Record<string, string | undefined>): Promise<{ values: KV[]; token: string | undefined; freezeId: string | undefined }> {
  const response = await request('GET', `kvs/list/${pathParam(keyspace, 'keyspace')}`, { query });
  const { values = '[]', continuation_token: token } = members(await response.text());
  return {
    values: elements(values).map((raw) => ({ ...parseKV(raw), keyspace })),
    token: token && JSON.parse(token) as string,
    freezeId: response.headers.get('X-Snapshot-Frozen-Id') ?? undefined,
  };
}

export async function setKVs(values: KVWrite[], batch = false): Promise<number> {
  const items = values.map(({ value, ...rest }) => (value === undefined ? JSON.stringify(rest) : withRawValue(rest, value)));
  const response = await request('POST', 'kvs/set', {
    body: `[${items.join(',')}]`,
    headers: batch ? { 'X-BATCH': 'true' } : {},
  });
  return (await response.json() as { version: number }).version;
}

export async function patchKV({ keyspace, key, expected_version }: Omit<KVWrite, 'value'>, changes: Change[]): Promise<number> {
  const ops = changes.map(({ names, value }) => {
    const path = patchPath(names);
    return value === undefined ? JSON.stringify({ op: 'remove', path }) : withRawValue({ op: 'set', path }, value);
  });
  const item = JSON.stringify({ keyspace, key, expected_version });
  const response = await request('PATCH', 'kvs/patch', { body: `[${item.slice(0, -1)},"ops":[${ops.join(',')}]}]` });
  const { version } = members(await response.text());
  return Number(version);
}

export async function explain(filter: string, keys: KeyRef[], reVerify: boolean): Promise<KV[]> {
  const response = await request('POST', `kvs/explain/${pathParam(filter, 'filter')}`, {
    body: keysBody(keys), headers: verify(reVerify),
  });
  return parseKVs(await response.text());
}

export const releaseFreeze = (id: string, options?: RequestOptions) => request('DELETE', `snapshot/${encodeURIComponent(id)}`, options);

export const getSettings = async (): Promise<Settings> => (await request('GET', 'database/settings')).json();
export const setSettings = async (changes: Partial<Settings>): Promise<{ version: number }> =>
  (await request('PATCH', 'database/settings', { body: JSON.stringify(changes) })).json();

// everything is watched without a keyspace and keys
export interface WatchOptions {
  keyspace?: string;
  keys?: KeyRef[];
  filter?: string;
  includeInitial?: boolean;
  snapshot?: string | undefined;
}

interface WatchHandlers {
  signal: AbortSignal;
  onOpen: () => void;
  onChange: (kv: KV) => void;
  onSnapshot: (snapshot: string) => void;
  onError: (text: string) => void;
}

// watch calls onOpen once the watch is active.
// onSnapshot gets what to resume the watch from, after the changes it includes, only when keys are watched
export async function watch({ keyspace, keys, filter, includeInitial, snapshot }: WatchOptions, { signal, onOpen, onChange, onSnapshot, onError }: WatchHandlers): Promise<void> {
  const url = new URL(keyspace === undefined ? 'kvs/watch' : `kvs/watch/${pathParam(keyspace, 'keyspace')}`, root);
  if (filter) url.searchParams.set('filter', filter);
  for (const item of keys ?? []) url.searchParams.append(item.keyspace, item.key);

  // these are headers, which only this SSE stream read with fetch can send:
  // the browser WebSocket API cannot set request headers, so a WebSocket watch cannot use them
  const headers: Record<string, string> = {};
  if (snapshot) headers['X-SNAPSHOT'] = snapshot;
  else if (includeInitial) headers['X-INCLUDE-INITIAL'] = 'true';
  const response = await request('GET', url, { signal, headers });
  onOpen();

  const reader = response.body!.pipeThrough(new TextDecoderStream()).getReader();
  let buffer = '';
  let searchFrom = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    buffer += value;

    let end: number;
    while ((end = buffer.indexOf('\n\n', searchFrom)) !== -1) {
      const [name = '', ...lines] = buffer.slice(0, end).split('\n');
      const event = name.replace(/^event: /, '');
      // a value with line breaks has a data field for every line
      const data = lines.map((line) => line.replace(/^data: /, '')).join('\n');
      if (event === 'change') onChange(parseKV(data));
      else if (event === 'snapshot') onSnapshot(data);
      else onError(data);
      buffer = buffer.slice(end + 2);
      searchFrom = 0;
    }

    // the next chunk can start with the second half of the empty line that ends an event
    searchFrom = Math.max(0, buffer.length - 1);
  }
}
