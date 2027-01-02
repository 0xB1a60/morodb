export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  for (const [name, value] of Object.entries(props ?? {})) {
    if (value === undefined || value === null) continue;
    // a property that is true unless it is set, such as spellcheck, can be turned off
    if (value === false && typeof el[name] !== 'boolean') continue;
    if (name.startsWith('on')) el.addEventListener(name.slice(2), value);
    else if (name in el && name !== 'list') el[name] = value;
    else el.setAttribute(name, value === true ? '' : value);
  }
  el.append(...children.flat().filter((child) => child !== null && child !== undefined && child !== false));
  return el;
}

// button disables itself while the (async) handler runs and reports its errors
export function button(label, handler, className = '') {
  const el = h('button', {
    type: 'button',
    className,
    onclick: async () => {
      el.disabled = true;
      try {
        await handler();
      } catch (err) {
        toast(err.message);
      } finally {
        el.disabled = false;
      }
    },
  }, label);
  return el;
}

export function segmented(label, options, value, onChange) {
  const buttons = options.map(([id, text]) => h('button', { type: 'button', onclick: () => { el.set(id); onChange?.(id); } }, text));
  const el = h('div', { className: 'seg', role: 'group', 'aria-label': label }, buttons);
  el.set = (next) => {
    el.value = next;
    buttons.forEach((b, i) => b.setAttribute('aria-pressed', options[i][0] === next));
  };
  el.set(value);
  return el;
}

export function checkbox(label, checked = false) {
  const input = h('input', { type: 'checkbox', checked });
  const text = h('span', null, label);
  const el = h('label', { className: 'check' }, input, text);
  return Object.assign(el, { input, text });
}

export const field = (label, control) => h('label', { className: 'field' }, label, control);
export const select = (label, options, props) =>
  h('select', { 'aria-label': label, ...props }, options.map(([value, text]) => h('option', { value }, text)));
export const tag = (text, kind = '') => h('span', { className: `tag ${kind}` }, text);

// message shows a result next to the control it belongs to
export function message() {
  const el = h('div', { className: 'note', role: 'status', hidden: true });
  el.show = (text, kind = 'bad') => {
    // filter errors point at a column
    el.className = `note ${kind} ${/\n\s*\^/.test(text) ? 'mono' : ''}`;
    el.textContent = text;
    el.hidden = false;
  };
  el.clear = () => { el.hidden = true; };
  return el;
}

let toastTimer;
export function toast(text) {
  const el = document.getElementById('toast');
  el.textContent = text;
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.hidden = true; }, 6000);
}

// navigator.clipboard exists only on HTTPS and localhost
export async function copyText(text) {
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
export function confirm(title, text, action, kind = 'danger') {
  return new Promise((resolve) => {
    const dialog = h('dialog', { onclose: () => { dialog.remove(); resolve(dialog.returnValue === 'yes'); } },
      h('div', { className: 'col' },
        h('h2', null, title),
        [text].flat().map((part) => (typeof part === 'string' ? h('p', null, part) : part)),
        h('div', { className: 'row' },
          h('button', { type: 'button', onclick: () => dialog.close() }, 'Cancel'),
          h('button', { type: 'button', className: kind, onclick: () => dialog.close('yes') }, action))));
    document.body.append(dialog);
    dialog.showModal();
  });
}

export const view = (title, extras, ...content) =>
  h('section', { className: 'view', hidden: true }, h('header', { className: 'head' }, h('h1', null, title), extras), content);
export const spacer = () => h('span', { className: 'grow' });
