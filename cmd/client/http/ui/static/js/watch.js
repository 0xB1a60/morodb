import { watch } from './api.js';
import { button, checkbox, h, message, segmented, spacer, tag, view } from './dom.js';
import { highlight } from './widgets.js';
import { expiryText, preview } from './format.js';
import { formatKey, parseKeys } from './keys.js';
import { go, register } from './router.js';
import { pretty } from './json.js';

const maxRows = 1000;

const state = h('span');
const badge = h('span');
const keyspace = h('input', { placeholder: 'keyspace', 'aria-label': 'Keyspace' });
const filter = h('input', { className: 'mono grow', spellcheck: false, 'aria-label': 'Filter', placeholder: 'Filter by value. Deletions are hidden while a filter is set.' });
const keysInput = h('textarea', { className: 'grow', rows: 3, spellcheck: false, 'aria-label': 'Keys', placeholder: 'orders/ord_10427, one per line' });
const includeInitial = checkbox('Show current values first');
const error = message();
const body = h('tbody');
const detail = h('aside', { className: 'detail', 'aria-label': 'Change' });
const empty = h('p', { className: 'empty' });
const target = segmented('Watch', [['all', 'Everything'], ['keyspace', 'Keyspace'], ['keys', 'Specific keys']], 'keyspace', showTarget);

let controller;
let paused = false;
let held = []; // rows that arrived while paused, newest first
let chosen;

function showTarget() {
  keyspace.hidden = target.value !== 'keyspace';
  filter.hidden = target.value !== 'keyspace';
  keysInput.hidden = target.value !== 'keys';
  includeInitial.hidden = target.value !== 'keys';
}

function setState(text, kind) {
  state.replaceChildren(tag(text, kind));
  badge.replaceChildren(...(kind === 'ok' ? [tag('Live', 'ok')] : []));
  stopButton.hidden = !controller;
  startButton.textContent = controller ? 'Restart watch' : 'Start watch';
  empty.hidden = body.children.length > 0;
  empty.textContent = controller ? 'Waiting for changes.' : 'Start a watch to see changes as they happen.';
}

function add(row) {
  if (paused) {
    held.unshift(row);
    held.length = Math.min(held.length, maxRows);
    pauseButton.textContent = `Resume (${held.length} new)`;
    return;
  }
  body.prepend(row);
  while (body.children.length > maxRows) body.lastChild.remove();
  empty.hidden = true;
}

const time = () => new Date().toLocaleTimeString('en-GB');

function addGap(text) {
  add(h('tr', { className: 'gap' }, h('td', { className: 'mono' }, time()), h('td', { colSpan: 5 }, text)));
}

function addChange(kv) {
  const row = h('tr', { className: 'pick', onclick: () => showChange(kv, row) },
    h('td', { className: 'mono muted' }, time()),
    h('td', null, kv.is_deleted ? tag('Deleted', 'bad') : tag('Set')),
    h('td', { title: kv.keyspace }, kv.keyspace),
    h('td', { title: kv.key }, h('button', { type: 'button', className: 'link mono' }, kv.key)),
    h('td', { className: 'mono muted' }, kv.is_deleted ? '' : preview(kv.value)),
    h('td', { className: 'mono' }, kv.version));
  add(row);
}

function showChange(kv, row) {
  chosen?.classList.remove('on');
  chosen = row;
  row.classList.add('on');
  const value = h('pre', { className: 'value', tabIndex: 0 });
  if (!kv.is_deleted) highlight(value, pretty(kv.value));
  detail.replaceChildren(
    h('h2', { className: 'mono' }, `${kv.keyspace}/${kv.key}`),
    h('div', { className: 'row' }, tag(`Version ${kv.version}`),
      kv.is_deleted ? tag('Deleted', 'bad') : tag(expiryText(kv.expires_at))),
    ...(kv.is_deleted ? [] : [value, h('div', null, button('Open current value', () => go('browse', { kv })))]));
}

function hint() {
  chosen = undefined;
  detail.replaceChildren(h('p', { className: 'muted' }, 'Pick a change to see its full value.'),
    h('div', { className: 'note' }, 'If the connection drops, a watch of specific keys continues where it stopped. Other watches may miss changes, the list marks where that happened.'),
    h('div', { className: 'note' }, 'A key that expires is shown as deleted only when specific keys are watched.'));
}

const wait = (ms, signal) => new Promise((resolve) => {
  const timer = setTimeout(resolve, ms);
  signal.addEventListener('abort', () => { clearTimeout(timer); resolve(); }, { once: true });
});

async function start() {
  error.clear();
  const options = {};
  try {
    if (target.value === 'keyspace') {
      if (!keyspace.value) throw new Error('Enter the keyspace to watch.');
      options.keyspace = keyspace.value;
      options.filter = filter.value.trim();
    }
    if (target.value === 'keys') {
      options.keys = parseKeys(keysInput.value);
      options.includeInitial = includeInitial.input.checked;
    }
  } catch (err) {
    error.show(err.message);
    return;
  }

  controller?.abort();
  const mine = controller = new AbortController();
  const { signal } = mine;
  setState('Connecting');

  let delay = 1000;
  let lost = false;
  let resync = false; // the current values are sent again, as the missed changes are gone
  while (!signal.aborted) {
    // a server that can't be reached fails sooner than this
    const pending = setTimeout(() => setState('Waiting for first change'), 2000);
    signal.addEventListener('abort', () => clearTimeout(pending), { once: true });
    try {
      await watch(options, {
        signal,
        onOpen: () => {
          clearTimeout(pending);
          if (signal.aborted) return;
          if (resync) addGap('Reconnected. The missed changes are no longer available, so the current values follow. A watched key that is not among them was deleted.');
          else if (lost && options.snapshot) addGap('Reconnected. The changes made in the meantime follow.');
          else if (lost) addGap('Reconnected. Changes since the connection was lost may be missing, so check the current values.');
          lost = false;
          resync = false;
          delay = 1000;
          setState('Live', 'ok');
        },
        onChange: (kv) => { if (!signal.aborted) addChange(kv); },
        onSnapshot: (snapshot) => { options.snapshot = snapshot; },
        onError: (text) => { if (!signal.aborted) addGap(`The server couldn't deliver a change: ${text}`); },
      });
    } catch (err) {
      clearTimeout(pending);
      if (signal.aborted) return;
      if (err.status === 410 && options.snapshot) {
        options.snapshot = undefined;
        options.includeInitial = true;
        resync = true;
        continue;
      }
      if (err.status >= 400 && err.status < 500) {
        controller = undefined;
        setState('Stopped');
        error.show(err.message);
        return;
      }
    }
    if (signal.aborted) return;
    if (!lost) addGap(options.snapshot ? 'Not connected to the server.' : 'Not connected to the server. Changes made now are missed.');
    lost = true;
    setState('Reconnecting', 'warn');
    await wait(delay, signal);
    delay = Math.min(delay * 2, 30_000);
  }
}

const startButton = button('Start watch', () => { start(); }, 'primary');
const stopButton = button('Stop', () => {
  controller?.abort();
  controller = undefined;
  setState('Stopped');
}, 'danger');
const pauseButton = button('Pause view', () => {
  paused = !paused;
  pauseButton.textContent = paused ? 'Resume' : 'Pause view';
  if (!paused) {
    for (const row of held.reverse()) add(row);
    held = [];
  }
});

const columns = [['Received', 'c-s'], ['Change', 'c-s'], ['Keyspace', 'c-m'], ['Key', 'c-l'], ['Value', ''], ['Version', 'c-s']];
register('watch', {
  title: 'Watch',
  badge,
  el: view('Watch', [state, spacer(), pauseButton,
    button('Clear', () => { body.replaceChildren(); held = []; hint(); empty.hidden = false; if (paused) pauseButton.textContent = 'Resume'; }), stopButton],
  h('div', { className: 'card pad stack' }, h('div', { className: 'row' }, target, keyspace, filter, keysInput, includeInitial, startButton), error),
  h('div', { className: 'watch' },
    h('div', { className: 'scroll' }, h('table', null,
      h('colgroup', null, columns.map(([, className]) => h('col', { className }))),
      h('thead', null, h('tr', null, columns.map(([name]) => h('th', null, name)))), body), empty),
    detail)),
  open({ keyspace: name, filter: expression, keys }) {
    target.set(keys ? 'keys' : 'keyspace');
    showTarget();
    if (keys) keysInput.value = keys.map(formatKey).join('\n');
    else {
      keyspace.value = name;
      filter.value = expression ?? '';
    }
    start();
  },
});
showTarget();
hint();
setState('Stopped');
