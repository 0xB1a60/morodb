import { explain } from './api.ts';
import { button, checkbox, field, h, message, tag, view } from './dom.ts';
import { highlight } from './widgets.ts';
import { formatKey, type KeyRef, parseKeys, sameKey } from './keys.ts';
import { errorText } from './format.ts';
import { register } from './router.ts';
import { type KV, pretty, type Trace } from './json.ts';

const filter = h('input', { className: 'mono wide', spellcheck: false, placeholder: '(status = "paid" OR status = "allocated") AND total > 100' });
const keysInput = h('textarea', { className: 'wide', rows: 3, spellcheck: false, placeholder: 'orders/ord_10427\norders/ord_10431' });
const verify = checkbox('Re-verify latest');
const error = message();
const list = h('tbody');
const summary = h('h2', { className: 'pad' });
const detail = h('div', { className: 'card pad stack' });
const results = h('div', { className: 'side', hidden: true }, h('div', { className: 'card' }, summary, h('table', null, h('colgroup', null, h('col'), h('col', { className: 'c-s' })), list)), detail);

const badge = (pass: boolean) => (pass ? tag('Pass', 'ok') : tag('Fail', 'bad'));

type Explained = KV & { trace: Trace };

function renderTrace(trace: Trace): HTMLElement {
  return h('li', null,
    h('div', { className: 'row' }, badge(trace.pass), h('span', { className: 'mono' }, trace.label.replace(/^Filter: /, '')),
      // the first one repeats pass or fail
      trace.props.slice(1).map((prop) => h('span', { className: 'muted small' }, prop))),
    trace.children?.length ? h('ul', { className: 'trace' }, trace.children.map(renderTrace)) : null);
}

function showResult(kv: Explained, row: Element | undefined): void {
  for (const other of list.children) other.classList.toggle('on', other === row);
  const value = h('pre', { className: 'value', hidden: true, tabIndex: 0 });
  highlight(value, pretty(kv.value));
  const toggle = button('Show value', () => {
    value.hidden = !value.hidden;
    toggle.textContent = value.hidden ? 'Show value' : 'Hide value';
  }, 'small');
  detail.replaceChildren(
    h('div', { className: 'row' }, h('h2', { className: 'mono' }, formatKey(kv)), tag(`Version ${kv.version}`), toggle),
    value, h('ul', { className: 'trace' }, renderTrace(kv.trace)));
  detail.hidden = false;
}

async function run() {
  error.clear();
  let keys: KeyRef[];
  let found: Explained[];
  try {
    if (!filter.value.trim()) throw new Error('Enter a filter.');
    keys = parseKeys(keysInput.value);
    found = await explain(filter.value.trim(), keys, verify.input.checked) as Explained[];
  } catch (err) {
    error.show(errorText(err));
    return;
  }
  summary.textContent = `${found.filter((kv) => kv.trace.pass).length} of ${keys.length} match`;
  detail.hidden = true;
  list.replaceChildren(...keys.map((key) => {
    const kv = found.find((item) => sameKey(item, key));
    if (!kv) return h('tr', null, h('td', { className: 'mono', title: formatKey(key) }, formatKey(key)), h('td', null, tag('Missing')));
    const row: HTMLTableRowElement = h('tr', { className: 'pick', onclick: () => showResult(kv, row) },
      h('td', { title: formatKey(key) }, h('button', { type: 'button', className: 'link mono' }, formatKey(key))), h('td', null, badge(kv.trace.pass)));
    return row;
  }));
  results.hidden = false;
  // a failing key is the most useful one to look at first
  const first = found.find((kv) => !kv.trace.pass) ?? found[0];
  if (first) showResult(first, list.children[keys.findIndex((key) => sameKey(key, first))]);
}

register('explain', {
  title: 'Explain filter',
  el: view('Explain filter', null, h('div', { className: 'body stack' },
    h('div', { className: 'card pad col' },
      h('div', { className: 'wide' }, field('Filter', filter)),
      h('div', { className: 'wide' }, field('Keys, one per line as keyspace/key', keysInput)),
      verify, error, button('Explain', run, 'primary')),
    results)),
  open({ keys, filter: expression }) {
    keysInput.value = keys.map(formatKey).join('\n');
    if (expression) filter.value = expression;
    if (filter.value.trim()) return run();
    results.hidden = true;
    filter.focus();
    return undefined;
  },
});
