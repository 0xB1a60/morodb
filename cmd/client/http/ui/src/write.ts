import { type KVWrite, setKVs } from './api.ts';
import { button, checkbox, confirm, h, message, segmented, select, spacer, view } from './dom.ts';
import { editor, expiry } from './widgets.ts';
import { errorText, isPositiveInteger, plural } from './format.ts';
import { register } from './router.ts';

const cards = h('div', { className: 'stack' });
// reads the change of every card
const readers = new Map<Element, () => KVWrite>();
const batch = checkbox('Batch with other writes');
const result = message();

function addCard() {
  const keyspace = h('input', { className: 'mono', placeholder: 'keyspace', 'aria-label': 'Keyspace' });
  const key = h('input', { className: 'mono', placeholder: 'key', 'aria-label': 'Key' });
  const value = editor('{}');
  const expires = expiry();
  const version = h('input', { className: 'version', type: 'number', min: 1, placeholder: 'version', 'aria-label': 'Expected version', hidden: true });
  const condition = select('Condition', [['any', 'Any version'], ['new', "Key doesn't exist"], ['exact', 'Exactly version']], {
    onchange: () => { version.hidden = condition.value !== 'exact'; },
  });
  const action = segmented('Action', [['set', 'Set'], ['delete', 'Delete']], 'set', (next) => {
    value.hidden = expires.hidden = next === 'delete';
  });
  const card: HTMLElement = h('div', { className: 'card pad stack' },
    h('div', { className: 'row' }, keyspace, key, action, spacer(), expires, condition, version,
      button('Remove', () => { card.remove(); readers.delete(card); if (!cards.children.length) addCard(); }, 'small')),
    value);
  readers.set(card, () => {
    if (!keyspace.value || !key.value) throw new Error('Enter a keyspace and a key for every change.');
    const item: KVWrite = { keyspace: keyspace.value, key: key.value };
    if (condition.value === 'new') item.expected_version = 0;
    if (condition.value === 'exact') {
      if (!isPositiveInteger(version.value)) throw new Error(`Enter the version that ${key.value} must have.`);
      item.expected_version = Number(version.value);
    }
    if (action.value === 'delete') {
      if (condition.value === 'new') throw new Error(`${key.value} can't be deleted on the condition that it doesn't exist.`);
      return { ...item, is_deleted: true };
    }
    try {
      return { ...item, value: value.raw(), expires_at: expires.value() };
    } catch (err) {
      throw new Error(`${key.value}: ${errorText(err)}`);
    }
  });
  cards.append(card);
}

async function writeAll() {
  result.clear();
  try {
    const values = readers.values().map((read) => read()).toArray();
    if (batch.input.checked && values.some((item) => item.expected_version !== undefined)) {
      throw new Error("Batching can't be combined with a version condition. Use any version, or turn off batching.");
    }
    const deleted = values.filter((item) => item.is_deleted).length;
    if (deleted) {
      const count = plural(deleted, 'key');
      if (!await confirm(`Delete ${count}?`, 'This removes them for everyone, together with the other changes on this page.', 'Write changes')) return;
    }
    const version = await setKVs(values, batch.input.checked);
    result.show(`Written ${plural(values.length, 'change')} as version ${version}.`, 'ok');
  } catch (err) {
    result.show(errorText(err));
  }
}

register('write', {
  title: 'Write',
  el: view('Write', [spacer(), h('span', { className: 'muted' }, 'All changes apply together, under one version')],
    h('div', { className: 'body stack' }, cards,
      h('div', null, button('Add another key', addCard)),
      h('div', { className: 'card pad row' }, button('Write changes', writeAll, 'primary'), batch,
        h('span', { className: 'muted small' }, "Higher throughput, but slower to finish. If others write the same key at the same time, only the last value is kept. Can't be combined with a version condition.")),
      result)),
});
addCard();
