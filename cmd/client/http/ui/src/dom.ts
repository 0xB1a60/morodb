import { errorText } from './format.ts';

// Props are properties of an element, or attributes when it has no such property
type Props<E> = {
  [P in keyof E]?: (E[P] extends string ? string | number : E[P]) | null | undefined;
} & { [attribute: `aria-${string}`]: string | boolean | null | undefined };
type Child = Node | string | number | false | null | undefined;
export type Children = Child | Child[];

export function h<K extends keyof HTMLElementTagNameMap>(tag: K, props?: Props<HTMLElementTagNameMap[K]> | null, ...children: Children[]): HTMLElementTagNameMap[K] {
  const el = document.createElement(tag);
  const properties = el as unknown as Record<string, unknown>;
  for (const [name, value] of Object.entries(props ?? {})) {
    if (value === undefined || value === null) continue;
    // a property that is true unless it is set, such as spellcheck, can be turned off
    if (value === false && typeof properties[name] !== 'boolean') continue;
    if (name.startsWith('on')) el.addEventListener(name.slice(2), value as EventListener);
    else if (name in el && name !== 'list') properties[name] = value;
    else el.setAttribute(name, value === true ? '' : String(value));
  }
  el.append(...children.flat().filter((child) => child !== null && child !== undefined && child !== false).map((child) => (typeof child === 'number' ? String(child) : child)));
  return el;
}

// button disables itself while the (async) handler runs and reports its errors
export function button(label: string, handler: () => unknown, className = ''): HTMLButtonElement {
  const el = h('button', {
    type: 'button',
    className,
    onclick: async () => {
      el.disabled = true;
      try {
        await handler();
      } catch (err) {
        toast(errorText(err));
      } finally {
        el.disabled = false;
      }
    },
  }, label);
  return el;
}

export function segmented<const T extends string>(label: string, options: readonly (readonly [T, string])[], value: NoInfer<T>, onChange?: (value: T) => unknown) {
  const buttons = options.map(([id, text]) => ({
    id, el: h('button', { type: 'button', onclick: () => { el.set(id); onChange?.(id); } }, text),
  }));
  const el = Object.assign(h('div', { className: 'seg', role: 'group', 'aria-label': label }, buttons.map((b) => b.el)), {
    value,
    set(next: T) {
      el.value = next;
      for (const b of buttons) b.el.setAttribute('aria-pressed', String(b.id === next));
    },
  });
  el.set(value);
  return el;
}

export function checkbox(label: string, checked = false) {
  const input = h('input', { type: 'checkbox', checked });
  const text = h('span', null, label);
  const el = h('label', { className: 'check' }, input, text);
  return Object.assign(el, { input, text });
}

export const field = (label: string, control: HTMLElement) => h('label', { className: 'field' }, label, control);
export const select = (label: string, options: readonly (readonly [string, string])[], props?: Props<HTMLSelectElement>) =>
  h('select', { 'aria-label': label, ...props }, options.map(([value, text]) => h('option', { value }, text)));
export const tag = (text: string, kind = '') => h('span', { className: `tag ${kind}` }, text);

export type Message = ReturnType<typeof message>;

// message shows a result next to the control it belongs to
export function message() {
  const el = h('div', { className: 'note', role: 'status', hidden: true });
  return Object.assign(el, {
    show(text: string, kind = 'bad') {
      // filter errors point at a column
      el.className = `note ${kind} ${/\n\s*\^/.test(text) ? 'mono' : ''}`;
      el.textContent = text;
      el.hidden = false;
    },
    clear() { el.hidden = true; },
  });
}

// byId returns an element of index.html
export function byId(id: string): HTMLElement {
  const el = document.getElementById(id);
  if (!el) throw new Error(`The page has no element ${id}.`);
  return el;
}

let toastTimer: number | undefined;
export function toast(text: string): void {
  const el = byId('toast');
  el.textContent = text;
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => { el.hidden = true; }, 6000);
}

// navigator.clipboard exists only on HTTPS and localhost
export async function copyText(text: string): Promise<void> {
  if (navigator.clipboard) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const area = h('textarea', { value: text, readOnly: true, className: 'offscreen' });
  document.body.append(area);
  area.select();
  const copied = document.execCommand('copy');
  area.remove();
  if (!copied) throw new Error("The browser didn't allow copying.");
}

// confirm resolves to whether the action was chosen. The text can have elements too
export function confirm(title: string, text: string | (string | HTMLElement)[], action: string, kind = 'danger'): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const dialog = h('dialog', { onclose: () => { dialog.remove(); resolve(dialog.returnValue === 'yes'); } },
    h('div', { className: 'col' },
      h('h2', null, title),
      [text].flat().map((part) => (typeof part === 'string' ? h('p', null, part) : part)),
      h('div', { className: 'row' },
        h('button', { type: 'button', onclick: () => dialog.close() }, 'Cancel'),
        h('button', { type: 'button', className: kind, onclick: () => dialog.close('yes') }, action))));
  document.body.append(dialog);
  dialog.showModal();
  return promise;
}

export const view = (title: string, extras: Child[] | null, ...content: Child[]) =>
  h('section', { className: 'view', hidden: true }, h('header', { className: 'head' }, h('h1', null, title), extras), content);
export const spacer = () => h('span', { className: 'grow' });
