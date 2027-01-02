import { getSettings, setSettings, type Settings } from './api.ts';
import { button, h, message, tag, view } from './dom.ts';
import { errorText } from './format.ts';
import { register } from './router.ts';

const settings = [
  ['compression', 'next_compression', 'Compression'],
  ['block_index', 'next_block_index', 'Block index'],
] as const satisfies [keyof Settings, keyof Settings, string][];
const onOff = (value: boolean | undefined) => (value ? 'on' : 'off');
const list = h('div');
const result = message();
let current: Settings | undefined;
let inputs: { name: (typeof settings)[number][0]; stored: boolean; input: HTMLInputElement }[] = [];

function changes(): Partial<Settings> {
  const changed: Partial<Settings> = {};
  for (const { name, stored, input } of inputs) {
    if (input.checked !== stored) changed[name] = input.checked;
  }
  return changed;
}

async function load(): Promise<Settings> {
  const loaded = await getSettings();
  current = loaded;
  inputs = [];
  list.replaceChildren(...settings.map(([name, next, label]) => {
    const pending = loaded[next] !== undefined;
    const stored = loaded[next] ?? loaded[name];
    const input = h('input', { type: 'checkbox', className: 'switch', role: 'switch', 'aria-label': label, checked: stored });
    inputs.push({ name, stored, input });
    return h('div', { className: 'row pad setting' },
      h('div', { className: 'grow' },
        h('div', { className: 'row' }, h('h2', null, label), pending ? tag('Change pending', 'warn') : null),
        h('p', { className: 'muted' }, pending
          ? `Currently ${onOff(loaded[name])}. Turns ${onOff(loaded[next])} with the next compaction. Switch it back ${onOff(loaded[name])} to cancel.`
          : `Currently ${onOff(loaded[name])}.`)),
      input);
  }));
  return loaded;
}

async function save() {
  result.clear();
  try {
    if (!current) await load(); // it failed when the view was opened
    const changed = changes();
    if (!Object.keys(changed).length) throw new Error('Nothing to save. Switch a setting first.');
    const { version } = await setSettings(changed);
    const stored = await load();
    const pending = settings.some(([, next]) => stored[next] !== undefined);
    result.show(`Saved as version ${version}. ${pending ? 'Pending changes apply with the next compaction.' : 'No changes are pending.'}`, 'ok');
  } catch (err) {
    result.show(errorText(err));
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
      result.show(errorText(err));
    }
  },
});
