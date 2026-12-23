import { request } from './api.js';
import { h } from './dom.js';
import { allViews } from './router.js';
import './browse.js';
import './lookup.js';
import './write.js';
import './watch.js';
import './explain.js';
import './snapshots.js';
import './settings.js';

const links = {};
for (const [name, view] of Object.entries(allViews)) {
  links[name] = h('a', { href: `#${name}` }, view.title, view.badge);
  document.getElementById('links').append(links[name]);
  document.getElementById('main').append(view.el);
}

function route() {
  const name = allViews[location.hash.slice(1)] ? location.hash.slice(1) : 'browse';
  for (const [other, view] of Object.entries(allViews)) {
    view.el.hidden = other !== name;
    if (other === name) links[other].setAttribute('aria-current', 'page');
    else links[other].removeAttribute('aria-current');
  }
  document.title = `${allViews[name].title} – MoroDB`;
  allViews[name].show?.();
}
window.addEventListener('hashchange', route);
route();

document.getElementById('host').textContent = location.host;
async function checkHealth() {
  const el = document.getElementById('health');
  let healthy = true;
  try {
    await request('GET', 'readyz');
  } catch {
    healthy = false;
  }
  el.textContent = healthy ? 'Server is up' : "Can't reach the server";
  el.parentElement.classList.toggle('down', !healthy);
}
checkHealth();
setInterval(checkHealth, 15_000);
