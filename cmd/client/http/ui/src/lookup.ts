import { existKVs, getKVs } from './api.ts';
import { button, checkbox, copyText, field, h, message, segmented, spacer, tag, toast, view } from './dom.ts';
import { errorText, expiresIn, preview } from './format.ts';
import { type KeyRef, parseKeys, sameKey } from './keys.ts';
import { go, register } from './router.ts';
import { type KV, withRawValue } from './json.ts';

const keysInput = h('textarea', { className: 'wide', rows: 10, spellcheck: false, placeholder: 'orders/ord_10427\ncustomers/cus_0093' });
const mode = segmented('Return', [['get', 'Values'], ['exist', 'Existence only']], 'get');
const verify = checkbox('Re-verify latest after reading');
const error = message();
const results = h('div', { className: 'card', hidden: true });

async function lookUp() {
  error.clear();
  let keys: KeyRef[];
  let found: (Omit<KV, 'value'> & { value?: string })[];
  const withValues = mode.value === 'get';
  try {
    keys = parseKeys(keysInput.value);
    found = await (withValues ? getKVs : existKVs)(keys, verify.input.checked);
  } catch (err) {
    error.show(errorText(err));
    return;
  }

  const columns: [string, string][] = [
    ['Result', 'c-s'],
    ['Keyspace', 'c-m'],
    ['Key', withValues ? 'c-l' : ''],
    ...(withValues ? [['Value', ''] as [string, string]] : []),
    ['Version', 'c-s'],
    ['Expires', 'c-m'],
  ];
  const copy = button('Copy JSON', async () => {
    await copyText(`[${found.map(({ value = '', ...rest }) => withRawValue(rest, value)).join(',\n')}]`);
    toast('Copied.');
  }, 'small');

  results.replaceChildren(
    h('div', { className: 'row pad' }, h('h2', null, `${found.length} found, ${keys.length - found.length} missing`), spacer(),
      withValues && found.length > 0 && copy),
    h('table', null,
      h('colgroup', null, columns.map(([, className]) => h('col', { className }))),
      h('thead', null, h('tr', null, columns.map(([name]) => h('th', null, name)))),
      h('tbody', null, keys.map((key) => {
        const kv = found.find((item) => sameKey(item, key));
        return h('tr', null,
          h('td', null, kv ? tag('Found', 'ok') : tag('Missing', 'bad')),
          h('td', { title: key.keyspace }, key.keyspace),
          h('td', { className: 'mono', title: key.key }, kv ? h('button', { type: 'button', className: 'link mono', onclick: () => go('browse', { kv }) }, key.key) : key.key),
          withValues && h('td', { className: 'mono muted' }, kv ? preview(kv.value ?? '') : ''),
          h('td', { className: 'mono' }, kv?.version ?? ''),
          h('td', { className: 'muted', title: kv?.expires_at ?? '' }, kv ? expiresIn(kv.expires_at) : ''));
      }))));
  results.hidden = false;
}

register('lookup', {
  title: 'Look up keys',
  el: view('Look up keys', null, h('div', { className: 'body' }, h('div', { className: 'side' },
    h('div', { className: 'card pad col' },
      h('div', { className: 'wide' }, field('Keys, one per line as keyspace/key (up to 10,240)', keysInput)),
      mode, verify, h('p', { className: 'muted small' }, 'Re-verifying is slower while there are many writes.'),
      error, button('Look up', lookUp, 'primary')),
    results))),
});
