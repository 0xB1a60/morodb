import { getSettings, setSettings } from './api.js';
import { button, h, message, tag, view } from './dom.js';
import { register } from './router.js';

const settings = [
  ['compression', 'next_compression', 'Compression'],
  ['block_index', 'next_block_index', 'Block index'],
];
const onOff = (value) => (value ? 'on' : 'off');
const list = h('div');
const result = message();
let current;
let inputs = {};

function changes() {
  const changed = {};
  for (const [name, next] of settings) {
    if (inputs[name].checked !== (current[next] ?? current[name])) changed[name] = inputs[name].checked;
  }
  return changed;
}

async function load() {
  current = await getSettings();
  inputs = {};
  list.replaceChildren(...settings.map(([name, next, label]) => {
    const pending = current[next] !== undefined;
    inputs[name] = h('input', { type: 'checkbox', className: 'switch', role: 'switch', 'aria-label': label, checked: current[next] ?? current[name] });
    return h('div', { className: 'row pad setting' },
      h('div', { className: 'grow' },
        h('div', { className: 'row' }, h('h2', null, label), pending ? tag('Change pending', 'warn') : null),
        h('p', { className: 'muted' }, pending
          ? `Currently ${onOff(current[name])}. Turns ${onOff(current[next])} with the next compaction. Switch it back ${onOff(current[name])} to cancel.`
          : `Currently ${onOff(current[name])}.`)),
      inputs[name]);
  }));
}

async function save() {
  result.clear();
  try {
    if (!current) await load(); // it failed when the view was opened
    const changed = changes();
    if (!Object.keys(changed).length) throw new Error('Nothing to save. Switch a setting first.');
    const { version } = await setSettings(changed);
    await load();
    const pending = settings.some(([, next]) => current[next] !== undefined);
    result.show(`Saved as version ${version}. ${pending ? 'Pending changes apply with the next compaction.' : 'No changes are pending.'}`, 'ok');
  } catch (err) {
    result.show(err.message);
  }
}

register('settings', {
  title: 'Settings',
  el: view('Settings', null, h('div', { className: 'body stack' },
    h('div', { className: 'card narrow' }, list, h('div', { className: 'row pad setting' }, button('Save changes', save, 'primary'))),
    h('div', { className: 'narrow' }, result))),
  async show() {
    result.clear();
    try {
      await load();
    } catch (err) {
      result.show(err.message);
    }
  },
});
