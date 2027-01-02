import { elements, members, parseKV, parseKVs, patchPath, withRawValue } from './json.js';

// the UI is served from /ui/, the API from its parent
const root = new URL('../', document.baseURI);

export class ApiError extends Error {
  constructor(status, message, body) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

export async function request(method, path, { body, headers = {}, query = {}, ...rest } = {}) {
  const url = new URL(path, root);
  for (const [name, value] of Object.entries(query)) {
    if (value !== undefined && value !== null && value !== '') url.searchParams.set(name, value);
  }

  let response;
  try {
    response = await fetch(url, {
      method,
      body,
      headers: body === undefined ? headers : { 'Content-Type': 'application/json', ...headers },
      ...rest,
    });
  } catch (err) {
    if (err.name === 'AbortError') throw err;
    throw new ApiError(0, "Can't reach the server. Check that it's running and try again.");
  }
  if (!response.ok) {
    let parsed;
    try {
      parsed = JSON.parse(await response.text());
    } catch { /* not JSON */ }
    const message = parsed?.error ?? parsed?.message ?? `The server answered with status ${response.status}.`;
    throw new ApiError(response.status, message, parsed);
  }
  return response;
}

// The server unescapes path parameters, a slash included (%2F). Only a whole "." or ".." segment
// can't be sent, as the URL resolves it even when it is escaped.
function pathParam(value, name) {
  if (value === '.' || value === '..') {
    throw new ApiError(400, `The HTTP API can't use "${value}" as a ${name} here.`);
  }
  return encodeURIComponent(value);
}

const verify = (on) => (on ? { 'X-RE-VERIFY-LATEST': 'true' } : {});
const keysBody = (keys) => JSON.stringify(keys.map(({ keyspace, key }) => ({ keyspace, key })));

export async function listKeyspaces(reVerify) {
  const response = await request('GET', 'keyspaces', { headers: verify(reVerify) });
  return (await response.json()).map((item) => item.name);
}

export async function getKVs(keys, reVerify) {
  const response = await request('POST', 'kvs/get', { body: keysBody(keys), headers: verify(reVerify) });
  return parseKVs(await response.text());
}

export async function existKVs(keys, reVerify) {
  const response = await request('POST', 'kvs/exist', { body: keysBody(keys), headers: verify(reVerify) });
  return response.json();
}

export async function listKVs(keyspace, query) {
  const response = await request('GET', `kvs/list/${pathParam(keyspace, 'keyspace')}`, { query });
  const result = members(await response.text());
  return {
    values: elements(result.values).map((raw) => ({ keyspace, ...parseKV(raw) })),
    token: result.continuation_token && JSON.parse(result.continuation_token),
    freezeId: response.headers.get('X-Snapshot-Frozen-Id'),
  };
}

// values: {keyspace, key, value (raw), is_deleted, expected_version, expires_at}
export async function setKVs(values, batch) {
  const items = values.map(({ value, ...rest }) => (value === undefined ? JSON.stringify(rest) : withRawValue(rest, value)));
  const response = await request('POST', 'kvs/set', {
    body: `[${items.join(',')}]`,
    headers: batch ? { 'X-BATCH': 'true' } : {},
  });
  return (await response.json()).version;
}

// changes: {names, value (raw), undefined to remove the field}
export async function patchKV({ keyspace, key, expected_version }, changes) {
  const ops = changes.map(({ names, value }) => {
    const path = patchPath(names);
    return value === undefined ? JSON.stringify({ op: 'remove', path }) : withRawValue({ op: 'set', path }, value);
  });
  const item = JSON.stringify({ keyspace, key, expected_version });
  const response = await request('PATCH', 'kvs/patch', { body: `[${item.slice(0, -1)},"ops":[${ops.join(',')}]}]` });
  return members(await response.text()).version;
}

export async function explain(filter, keys, reVerify) {
  const response = await request('POST', `kvs/explain/${pathParam(filter, 'filter')}`, {
    body: keysBody(keys), headers: verify(reVerify),
  });
  return parseKVs(await response.text());
}

export const releaseFreeze = (id, options) => request('DELETE', `snapshot/${encodeURIComponent(id)}`, options);

export const getSettings = async () => (await request('GET', 'database/settings')).json();
export const setSettings = async (changes) =>
  (await request('PATCH', 'database/settings', { body: JSON.stringify(changes) })).json();

// watch calls onOpen once the watch is active.
// onSnapshot gets what to resume the watch from, after the changes it includes, only when keys are watched
export async function watch({ keyspace, keys, filter, includeInitial, snapshot }, { signal, onOpen, onChange, onSnapshot, onError }) {
  const url = new URL(keyspace === undefined ? 'kvs/watch' : `kvs/watch/${pathParam(keyspace, 'keyspace')}`, root);
  if (filter) url.searchParams.set('filter', filter);
  for (const item of keys ?? []) url.searchParams.append(item.keyspace, item.key);

  // these are headers, which only this SSE stream read with fetch can send:
  // the browser WebSocket API cannot set request headers, so a WebSocket watch cannot use them
  const headers = {};
  if (snapshot) headers['X-SNAPSHOT'] = snapshot;
  else if (includeInitial) headers['X-INCLUDE-INITIAL'] = 'true';
  const response = await request('GET', url, { signal, headers });
  onOpen();

  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
  let buffer = '';
  let searchFrom = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    buffer += value;

    let end;
    while ((end = buffer.indexOf('\n\n', searchFrom)) !== -1) {
      const [name, ...lines] = buffer.slice(0, end).split('\n');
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
