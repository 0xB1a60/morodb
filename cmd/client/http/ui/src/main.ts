import { request } from './api.ts';
import { byId, h } from './dom.ts';
import { allViews } from './router.ts';
import './browse.ts';
import './lookup.ts';
import './write.ts';
import './watch.ts';
import './explain.ts';
import './snapshots.ts';
import './settings.ts';

const views = allViews().map(([name, view]) => ({ name, view, link: h('a', { href: `#${name}` }, view.title, view.badge) }));
for (const { view, link } of views) {
  byId('links').append(link);
  byId('main').append(view.el);
}

function route() {
  const current = views.find(({ name }) => name === location.hash.slice(1)) ?? views.find(({ name }) => name === 'browse')!;
  for (const { view, link } of views) {
    view.el.hidden = view !== current.view;
    if (view === current.view) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  document.title = `${current.view.title} – MoroDB`;
  current.view.show?.();
}
window.addEventListener('hashchange', route);
route();

byId('host').textContent = location.host;
async function checkHealth() {
  const el = byId('health');
  let healthy = true;
  try {
    await request('GET', 'readyz');
  } catch {
    healthy = false;
  }
  el.textContent = healthy ? 'Server is up' : "Can't reach the server";
  el.parentElement?.classList.toggle('down', !healthy);
}
checkHealth();
setInterval(checkHealth, 15_000);
