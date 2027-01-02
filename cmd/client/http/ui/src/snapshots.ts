import { releaseFreeze } from './api.ts';
import { button, field, h, message, view } from './dom.ts';
import { errorText } from './format.ts';
import { register } from './router.ts';

const id = h('input', { className: 'mono', placeholder: 'X-SNAPSHOT-FROZEN-ID of a list response' });
const result = message();

async function release() {
  result.clear();
  try {
    if (!id.value.trim()) throw new Error('Enter the freeze ID.');
    await releaseFreeze(id.value.trim());
    result.show('Freeze released.', 'ok');
  } catch (err) {
    result.show(errorText(err));
  }
}

register('snapshots', {
  title: 'Snapshots',
  el: view('Snapshots', null, h('div', { className: 'body stack narrow' },
    h('div', { className: 'note' }, 'To read from a snapshot or a freeze, choose it under "Read from" in Browse. Freezes made there are released for you.'),
    h('div', { className: 'card pad stack' }, h('h2', null, 'Release a freeze'),
      h('p', { className: 'muted small' }, 'For a freeze held by another client. Its ID is in the X-SNAPSHOT-FROZEN-ID header of the list response. Compaction can then move past it, and its readers may fail.'),
      field('Freeze ID', id), result, h('div', null, button('Release freeze', release, 'danger'))))),
});
