import type { Expiry } from './api.ts';
import { h, select } from './dom.ts';
import { checkObject, pretty } from './json.ts';
import { isPositiveInteger } from './format.ts';

const tokens = /("(?:\\.|[^"\\])*")(\s*:)?|-?\d[\d.eE+-]*|\b(?:true|false|null)\b/g;

function highlightLine(line: string): HTMLElement {
  const el = h('span', { className: 'line' });
  let last = 0;
  for (const match of line.matchAll(tokens)) {
    el.append(line.slice(last, match.index));
    const text = match[1] ?? match[0];
    el.append(h('span', { className: match[2] ? 'k' : match[1] ? 's' : 'n' }, text), match[2] ?? '');
    last = match.index + match[0].length;
  }
  el.append(line.slice(last));
  return el;
}

// highlighting bigger values makes typing slow
const maxHighlight = 100_000;

export function highlight(el: HTMLElement, text: string): void {
  if (text.length > maxHighlight) {
    el.textContent = text;
    return;
  }
  el.replaceChildren(...text.split('\n').map(highlightLine));
}

// editor edits a raw JSON object
export function editor(raw: string) {
  const back = h('pre', { 'aria-hidden': 'true' });
  const area = h('textarea', { spellcheck: false, 'aria-label': 'Value', autocapitalize: 'off' });
  const box = h('div', { className: 'editor' }, back, area);
  let original = '';
  const render = () => {
    const plain = area.value.length > maxHighlight;
    box.classList.toggle('plain', plain);
    if (plain) back.replaceChildren();
    else highlight(back, area.value);
    sync();
  };
  const sync = () => {
    back.scrollTop = area.scrollTop;
    back.scrollLeft = area.scrollLeft;
  };
  area.addEventListener('scroll', sync);
  area.addEventListener('input', render);
  const el = Object.assign(box, {
    set(next: string) {
      original = pretty(next);
      area.value = original;
      render();
    },
    dirty: () => area.value !== original,
    raw: () => checkObject(area.value),
  });
  el.set(raw);
  return el;
}

// expiry edits when a key expires, with a precision of seconds
export function expiry(current?: string) {
  const at = h('input', { type: 'datetime-local', step: 1, className: 'expiry-at', 'aria-label': 'Expires at (UTC)' });
  const ttl = h('input', { type: 'number', min: 1, step: 1, className: 'expiry-ttl', placeholder: '3600', 'aria-label': 'Seconds until expiry' });
  const atBox = h('span', { className: 'row' }, at, h('span', { className: 'muted small' }, 'UTC'));
  const ttlBox = h('span', { className: 'row' }, ttl, h('span', { className: 'muted small' }, 'seconds'));
  const mode = select('Expiry', [['never', 'Never expires'], ['at', 'Expires at'], ['ttl', 'Expires after']]);
  const show = () => {
    atBox.hidden = mode.value !== 'at';
    ttlBox.hidden = mode.value !== 'ttl';
  };
  mode.addEventListener('change', show);
  let initialText = '';
  const state = () => `${mode.value}|${at.value}|${ttl.value}`;
  const el = Object.assign(h('span', { className: 'row' }, mode, atBox, ttlBox), {
    set(value?: string) {
      mode.value = value ? 'at' : 'never';
      at.value = value ? new Date(value).toISOString().slice(0, 19) : '';
      ttl.value = '';
      initialText = state();
      show();
    },
    dirty: () => state() !== initialText,
    value(): Expiry | undefined {
      if (mode.value === 'never') return undefined;
      if (mode.value === 'ttl') {
        if (!isPositiveInteger(ttl.value)) throw new Error('Enter the expiry as a whole number of seconds above 0.');
        return { ttl: Number(ttl.value) };
      }
      if (!at.value) throw new Error('Enter the time when the key expires.');
      return { time: new Date(`${at.value}Z`).toISOString() };
    },
  });
  el.set(current);
  return el;
}
