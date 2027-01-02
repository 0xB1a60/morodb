import { getKVs, listKeyspaces, listKVs, patchKV, releaseFreeze, setKVs } from './api.ts';
import { button, checkbox, confirm, copyText, field, h, message, type Message, segmented, select, spacer, tag, toast, view } from './dom.ts';
import { editor, expiry } from './widgets.ts';
import { errorText, expiresIn, expiryText, plural, preview } from './format.ts';
import { changes, compact, type KV, plainNumbers } from './json.ts';
import { type KeyRef, sameKey } from './keys.ts';
import { go, register } from './router.ts';

let keyspaces: string[] = [];
let keyspace: string | undefined;
let rows: KV[] = [];
let token: string | undefined;
let query: { filter: string; limit: string; snapshot: string } | undefined;
let heldFreeze: string | undefined; // released by the server with the last page, or by us when we stop earlier
let listRun = 0; // bumped by every new listing, so that the pages of an older one are dropped

// the inputs of the detail panel
interface Fields {
  value: ReturnType<typeof editor>;
  expires: ReturnType<typeof expiry>;
  guard: ReturnType<typeof checkbox>;
  error: Message;
}

// the key shown in the detail panel: a stored one, or the inputs for the name of a new one
type Opened = { fields: Fields } & ({ kv: KV } | { kv?: undefined; space: HTMLInputElement; name: HTMLInputElement });
let opened: Opened | undefined;
const selected = new Set<KV>();

// keyspaces
const names = h('div', { className: 'names' });
const keyspaceSearch = h('input', { placeholder: 'Find keyspace', 'aria-label': 'Find keyspace', oninput: renderKeyspaces });
const verify = checkbox('Re-verify latest');
verify.title = 'Check after reading that the list is the latest state. Slower while there are many writes.';

async function loadKeyspaces() {
  keyspaces = await listKeyspaces(verify.input.checked);
  renderKeyspaces();
}

function renderKeyspaces(): void {
  const visible = keyspaces.filter((name) => name.includes(keyspaceSearch.value));
  names.replaceChildren(...visible.map((name) => h('button', {
    type: 'button', title: name, 'aria-current': name === keyspace ? 'true' : null, onclick: () => openKeyspace(name),
  }, name)));
  if (!visible.length) {
    names.append(h('p', { className: 'muted small pad' }, keyspaces.length ? 'No keyspace matches.' : 'No keyspaces yet. Add a key to create one.'));
  }
}

async function openKeyspace(name: string): Promise<void> {
  if (!await leaveKey()) return;
  closeKey();
  keyspace = name;
  filter.value = '';
  renderKeyspaces();
  await list();
}

// listing
const filter = h('input', { className: 'mono grow', placeholder: 'status = "paid" AND total > 100', 'aria-label': 'Filter', spellcheck: false });
const readFrom = segmented('Read from', [['', 'Latest'], ['read', 'Snapshot'], ['freeze', 'Freeze']], '', () => list());
readFrom.title = 'Snapshot keeps all pages consistent. Freeze also stops compaction from invalidating it until the last page is read.';
const limit = select('Keys per page', [['100', '100'], ['500', '500'], ['1000', '1000']], { className: 'limit', onchange: () => list() });
const listError = message();
const body = h('tbody');
const table = h('table', null,
  h('colgroup', null, ['c-check', 'c-l', '', 'c-s', 'c-m'].map((className) => h('col', { className }))),
  h('thead', null, h('tr', null, h('th'), ['Key', 'Value', 'Version', 'Expires'].map((name) => h('th', null, name)))),
  body);
const empty = h('p', { className: 'empty' }, 'Pick a keyspace to see its keys.');
const status = h('span', { className: 'muted small' });
const more = button('Load more', () => loadPage(), 'small');
const selection = h('span', { className: 'row', hidden: true });

function releaseHeld(options?: { keepalive: boolean }): void {
  if (!heldFreeze) return;
  const id = heldFreeze;
  heldFreeze = undefined;
  releaseFreeze(id, options).catch(() => { /* it expires by itself */ });
}
window.addEventListener('pagehide', () => releaseHeld({ keepalive: true }));
window.addEventListener('beforeunload', (event) => { if (isDirty()) event.preventDefault(); });

async function list(): Promise<void> {
  if (keyspace === undefined) return;
  listRun++;
  releaseHeld();
  rows = [];
  token = undefined;
  selected.clear();
  query = { filter: filter.value.trim(), limit: limit.value, snapshot: readFrom.value };
  await loadPage();
}

async function loadPage(): Promise<void> {
  if (keyspace === undefined) return;
  const id = listRun;
  listError.clear();
  status.textContent = 'Loading';
  more.hidden = true;
  try {
    const page = await listKVs(keyspace, { ...query, 'continuation-token': token });
    if (id !== listRun) {
      if (page.freezeId && page.freezeId !== heldFreeze) releaseFreeze(page.freezeId).catch(() => {});
      return;
    }
    heldFreeze = page.freezeId;
    token = page.token;
    rows.push(...page.values);
  } catch (err) {
    if (id !== listRun) return;
    listError.show(errorText(err));
  }
  renderRows();
}

function renderRows(): void {
  title.textContent = keyspace ?? '';
  watchButton.hidden = keyspace === undefined;
  const shown = opened?.kv;
  body.replaceChildren(...rows.map((kv) => {
    const check = h('input', {
      type: 'checkbox', checked: selected.has(kv), 'aria-label': `Select ${kv.key}`,
      onclick: (event) => event.stopPropagation(),
      onchange: () => { if (check.checked) selected.add(kv); else selected.delete(kv); renderSelection(); },
    });
    return h('tr', { className: shown && sameKey(shown, kv) ? 'pick on' : 'pick', onclick: () => openKey(kv) },
      h('td', { className: 'check' }, check),
      h('td', { title: kv.key }, h('button', { type: 'button', className: 'link mono' }, kv.key)),
      h('td', { className: 'mono muted' }, preview(kv.value)),
      h('td', { className: 'mono' }, kv.version),
      h('td', { className: kv.expires_at ? '' : 'muted', title: kv.expires_at ?? '' }, expiresIn(kv.expires_at)));
  }));
  empty.hidden = rows.length > 0 || !listError.hidden;
  empty.textContent = query?.filter ? 'No keys match.' : 'This keyspace has no keys.';
  table.hidden = rows.length === 0;
  status.textContent = !rows.length && !listError.hidden ? '' : `${plural(rows.length, 'key')} loaded${token ? '' : ', end of list'}`;
  more.hidden = !token;
  renderSelection();
}

function renderSelection() {
  selection.hidden = selected.size === 0;
  const keys = [...selected];
  selection.replaceChildren(
    h('span', null, `${keys.length} selected`),
    button('Explain filter', () => go('explain', { keys, filter: filter.value }), 'small'),
    button('Delete', deleteSelected, 'small danger'));
}

async function deleteSelected() {
  const keys = [...selected];
  const count = plural(keys.length, 'key');
  if (!await confirm(`Delete ${count}?`, `This removes them from ${keyspace} for everyone. If any of them changed since you loaded the list, nothing is deleted.`, `Delete ${count}`)) return;
  const version = await setKVs(keys.map((kv) => ({ keyspace: kv.keyspace, key: kv.key, is_deleted: true, expected_version: kv.version })));
  toast(`Deleted ${count} as version ${version}.`);
  const shown = opened?.kv;
  if (shown && keys.some((kv) => sameKey(kv, shown))) closeKey();
  removeRows(keys);
}

function removeRows(keys: KeyRef[]): void {
  rows = rows.filter((row) => !keys.some((kv) => sameKey(kv, row)));
  for (const kv of [...selected]) if (!rows.includes(kv)) selected.delete(kv);
  renderRows();
}

// open key
const detail = h('aside', { className: 'detail', hidden: true, 'aria-label': 'Key' });

const isDirty = () => opened !== undefined
  && (opened.fields.value.dirty() || opened.fields.expires.dirty() || (!opened.kv && Boolean(opened.name.value)));
const leaveKey = async (): Promise<boolean> => !isDirty() || confirm('Discard your changes?', "The changes to this key haven't been saved.", 'Discard changes');

async function openKey(kv: KV): Promise<void> {
  if (opened?.kv === kv || !await leaveKey()) return;
  showKey(kv);
  renderRows();
}

function closeKey() {
  opened = undefined;
  detail.hidden = true;
  layout.classList.remove('open');
}

function showKey(kv?: KV): void {
  const error = message();
  const value = editor(kv?.value ?? '{}');
  const expires = expiry(kv?.expires_at);
  const guard = checkbox(kv ? `Only save if still at version ${kv.version}` : "Only save if the key doesn't exist", true);
  const fields: Fields = { value, expires, guard, error };

  const close = button('Close', async () => {
    if (!await leaveKey()) return;
    closeKey();
    renderRows();
  }, 'small');

  let head: HTMLElement[];
  if (kv) {
    opened = { kv, fields };
    head = [
      h('div', { className: 'row' }, h('h2', { className: 'mono grow' }, `${kv.keyspace}/${kv.key}`),
        button('Watch', () => go('watch', { keys: [kv] }), 'small'), close),
      h('div', { className: 'row' }, tag(`Version ${kv.version}`),
        tag(expiryText(kv.expires_at), kv.expires_at ? 'warn' : '')),
    ];
  } else {
    const space = h('input', { className: 'mono', value: keyspace ?? '', placeholder: 'orders' });
    const name = h('input', { className: 'mono', placeholder: 'ord_10427' });
    opened = { fields, space, name };
    head = [
      h('div', { className: 'row' }, h('h2', { className: 'grow' }, 'New key'), close),
      field('Keyspace', space),
      field('Key', name),
    ];
  }

  detail.replaceChildren(...head, value,
    h('div', { className: 'row' }, expires), guard, error,
    h('div', { className: 'row' },
      kv ? button('Save changes', () => saveKey(kv, fields, () => patch(kv, fields)), 'primary')
        : button('Save', () => saveKey(undefined, fields, (id) => replace(id, fields)), 'primary'),
      kv && Object.assign(button('Replace document', () => saveKey(kv, fields, async () => await confirmPlain(plainNumbers(value.raw())) && replace(kv, fields))),
        { title: 'Write the whole document, also the fields that were not changed. Needed to change when it expires.' }),
      kv && button('Discard changes', () => { value.set(kv.value); expires.set(kv.expires_at); error.clear(); }),
      spacer(),
      kv && button('Delete key', () => deleteKey(kv, fields), 'danger')));
  detail.hidden = false;
  layout.classList.add('open');
  if (!opened.kv) opened.name.focus();
}

const marker = '{"morodb_internal": true, "type": "vector", "value": []}';

// confirmPlain asks about arrays of numbers, as the server doesn't tell which of them are vectors
async function confirmPlain(fields: string[][]): Promise<boolean> {
  if (!fields.length) return true;
  const shown = fields.slice(0, 5).map((names) => names.join('.')).join(', ') + (fields.length > 5 ? ` and ${fields.length - 5} more` : '');
  return confirm('Is this a vector?', [
    `${shown} will be saved as plain numbers, which a vector search doesn't find. To save a vector, put its numbers in the value of this:`,
    h('pre', { className: 'note mono' }, marker),
    h('div', null, button('Copy', async () => { await copyText(marker); }, 'small')),
  ], 'Save as plain numbers', 'primary');
}

// expectedVersion is what the key must still be at, 0 for a new one
const expectedVersion = (kv: KeyRef & { version?: number }, guard: Fields['guard']) => (guard.input.checked ? kv.version ?? 0 : undefined);

// replace writes the whole document
const replace = (id: KeyRef, { value, expires, guard }: Fields) => setKVs([{
  keyspace: id.keyspace, key: id.key, value: value.raw(), expires_at: expires.value(), expected_version: expectedVersion(id, guard),
}]);

// patch writes only the changed fields, so the vectors in the other ones stay vectors
async function patch(kv: KV, { value, expires, guard }: Fields): Promise<number | false> {
  if (expires.dirty()) throw new Error('When the key expires can only be changed with "Replace document".');
  const changed = changes(compact(kv.value), value.raw());
  if (!changed.length) throw new Error('No field was changed.');
  const plain = changed.flatMap((change) => (change.value === undefined ? [] : plainNumbers(change.value, change.names)));
  return await confirmPlain(plain) && patchKV({ keyspace: kv.keyspace, key: kv.key, expected_version: expectedVersion(kv, guard) }, changed);
}

// saveKey writes the open key, a new one when kv is undefined, and shows it as stored.
// write returns the version, or false when it was cancelled
async function saveKey(kv: KV | undefined, { error }: Fields, write: (id: KeyRef) => Promise<number | false>): Promise<void> {
  error.clear();
  const id: KeyRef | undefined = kv ?? (opened && !opened.kv ? { keyspace: opened.space.value, key: opened.name.value } : undefined);
  if (!id) return;
  try {
    if (!id.keyspace || !id.key) throw new Error('Enter a keyspace and a key.');
    const version = await write(id);
    if (version === false) return;
    toast(`Saved as version ${version}.`);
  } catch (err) {
    error.show(errorText(err));
    return;
  }
  const [fresh] = await getKVs([id]);
  if (!keyspaces.includes(id.keyspace)) await loadKeyspaces();
  if (!fresh) { // can expire right away
    closeKey();
    removeRows([id]);
    return;
  }
  const index = rows.findIndex((row) => sameKey(row, fresh));
  const old = rows[index];
  if (old) {
    selected.delete(old);
    rows[index] = fresh;
  }
  showKey(fresh);
  if (keyspace !== fresh.keyspace) {
    keyspace = fresh.keyspace;
    renderKeyspaces();
    await list();
  } else if (index === -1) await list();
  else renderRows();
}

async function deleteKey(kv: KV, { guard, error }: Fields): Promise<void> {
  if (!await confirm(`Delete ${kv.key}?`, `This removes it from ${kv.keyspace} for everyone.`, 'Delete key')) return;
  error.clear();
  try {
    const version = await setKVs([{ keyspace: kv.keyspace, key: kv.key, is_deleted: true, expected_version: guard.input.checked ? kv.version : undefined }]);
    toast(`Deleted ${kv.key} as version ${version}.`);
  } catch (err) {
    error.show(errorText(err));
    return;
  }
  closeKey();
  removeRows([kv]);
}

const title = h('span', { className: 'muted' });
const watchButton = button('Watch keyspace', () => go('watch', { keyspace, filter: filter.value }));
watchButton.hidden = true;

const layout = h('div', { className: 'browse' },
  h('div', { className: 'keyspaces' },
    h('div', { className: 'row' }, h('h2', { className: 'grow' }, 'Keyspaces'), button('Refresh', loadKeyspaces, 'small')),
    keyspaceSearch, names, verify),
  h('div', { className: 'listing' },
    h('form', { className: 'pad stack top', onsubmit: (event) => { event.preventDefault(); list(); } },
      h('div', { className: 'row' }, filter, h('button', { className: 'primary' }, 'Run')),
      h('div', { className: 'row' }, h('span', { className: 'muted small' }, 'Read from'), readFrom, spacer(),
        h('span', { className: 'row' }, h('span', { className: 'muted small' }, 'Per page'), limit)),
      listError),
    h('div', { className: 'scroll' }, table, empty),
    h('div', { className: 'row bar' }, selection, spacer(), status, more)),
  detail);
table.hidden = true;
more.hidden = true;

let loaded = false;
register('browse', {
  title: 'Browse',
  el: view('Browse', [title, spacer(), watchButton, button('Add key', async () => {
    if (!await leaveKey()) return;
    showKey();
    renderRows();
  }, 'primary')], layout),
  async show() {
    if (loaded) return;
    loaded = true;
    try {
      await loadKeyspaces();
      if (keyspace === undefined && keyspaces[0] !== undefined) await openKeyspace(keyspaces[0]);
    } catch (err) {
      loaded = false;
      empty.textContent = errorText(err);
    }
  },
  async open({ kv }) {
    if (!await leaveKey()) return;
    filter.value = '';
    const [fresh] = await getKVs([kv]);
    closeKey();
    keyspace = kv.keyspace;
    renderKeyspaces();
    if (fresh) showKey(fresh);
    else toast(`${kv.key} doesn't exist anymore.`);
    await list();
  },
});
