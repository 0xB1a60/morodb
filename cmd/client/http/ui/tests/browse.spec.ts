import { button, editor, expect, openKey, openKeyspace, row, test, vector } from './fixtures.ts';

test('lists the keys of a keyspace', async ({ page, store }) => {
  const version = await store.set({ a: { n: 1 }, b: { n: 2 } });
  await openKeyspace(page, store.keyspace);

  await expect(row(page, '{"n":1}')).toContainText('a');
  await expect(row(page, '{"n":2}')).toContainText(`b{"n":2}${version}Never`);
  await expect(page.getByText('2 keys loaded, end of list')).toBeVisible();
});

test('finds a keyspace by a part of its name', async ({ page, store }) => {
  await store.set({ a: {} });
  await page.goto('/ui/');
  const search = page.getByRole('textbox', { name: 'Find keyspace' });
  await search.fill(store.keyspace.slice(5));
  await expect(button(page, store.keyspace)).toBeVisible();
  await search.fill('no such keyspace');
  await expect(page.getByText('No keyspace matches.')).toBeVisible();
});

test('filters by value', async ({ page, store }) => {
  await store.set({ cat: { hours: 1, v: vector(1, 0) }, dog: { hours: 9, v: vector(0, 1) } });
  await openKeyspace(page, store.keyspace);
  const filter = page.getByRole('textbox', { name: 'Filter' });

  for (const expression of ['hours > 8', 'v cosine(< 0.3) [0.1, 0.9]']) {
    await filter.fill(expression);
    await filter.press('Enter');
    await expect(page.getByText('1 key loaded, end of list')).toBeVisible();
    await expect(button(page, 'dog')).toBeVisible();
    await filter.fill('');
    await button(page, 'Run').click();
    await expect(page.getByText('2 keys loaded, end of list')).toBeVisible();
  }

  await filter.fill('hours = 5');
  await button(page, 'Run').click();
  await expect(page.getByText('No keys match.')).toBeVisible();
  await filter.fill('hours >');
  await button(page, 'Run').click();
  await expect(page.getByText('expected value')).toBeVisible();
});

const manyKeys = Object.fromEntries(Array.from({ length: 150 }, (_, i) => [`key-${String(i).padStart(3, '0')}`, { i }]));

test('loads the next page from the same snapshot', async ({ page, store }) => {
  await store.set(manyKeys);
  await openKeyspace(page, store.keyspace);
  await button(page, 'Snapshot').click();
  await expect(page.getByText('100 keys loaded', { exact: true })).toBeVisible();

  await store.set({ 'key-999': {} });
  await button(page, 'Load more').click();
  await expect(page.getByText('150 keys loaded, end of list')).toBeVisible();
  await expect(button(page, 'key-149')).toBeVisible();

  await button(page, 'Latest').click();
  await button(page, 'Load more').click();
  await expect(page.getByText('151 keys loaded, end of list')).toBeVisible();
});

test('releases a freeze that is not read to the end', async ({ page, store }) => {
  await store.set(manyKeys);
  await openKeyspace(page, store.keyspace);
  await button(page, 'Freeze').click();
  await expect(page.getByText('100 keys loaded', { exact: true })).toBeVisible();

  const released = page.waitForResponse((response) => response.request().method() === 'DELETE' && response.url().includes('/snapshot/'));
  await button(page, 'Latest').click();
  expect((await released).ok()).toBe(true);
});

test('adds a key', async ({ page, store }) => {
  await store.set({ first: {} });
  await openKeyspace(page, store.keyspace);
  await button(page, 'Add key').click();
  await button(page, 'Save').click();
  await expect(page.getByText('Enter a keyspace and a key.')).toBeVisible();

  await page.getByRole('textbox', { name: 'Key', exact: true }).fill('second');
  await editor(page).fill('{"n": 1');
  await button(page, 'Save').click();
  await expect(page.getByText('Saved as version')).toBeHidden();
  await editor(page).fill('{"n": 1}');
  await button(page, 'Save').click();

  await expect(page.getByText('Saved as version')).toBeVisible();
  await expect(row(page, 'second')).toContainText('{"n":1}');
  expect(await store.get('second')).toEqual({ n: 1 });
});

test('saves only the changed field, so a vector stays one', async ({ page, store }) => {
  await store.set({ a: { n: 1, v: vector(1, 0) } });
  const detail = await openKey(page, store.keyspace, 'a');

  await button(detail, 'Save changes').click();
  await expect(page.getByText('No field was changed.')).toBeVisible();

  await editor(detail).fill((await editor(detail).inputValue()).replace('"n": 1', '"n": 2'));
  await button(detail, 'Save changes').click();
  await expect(page.getByText('Saved as version')).toBeVisible();
  expect(await store.get('a')).toEqual({ n: 2, v: [1, 0] });
  expect(await store.find('v cosine(< 0.1) [1, 0]')).toEqual(['a']);
});

test('asks before a vector is saved as plain numbers', async ({ page, store }) => {
  await store.set({ a: { n: 1, v: vector(1, 0) } });
  const detail = await openKey(page, store.keyspace, 'a');
  const dialog = page.getByRole('dialog');

  await button(detail, 'Replace document').click();
  await expect(dialog).toContainText('Is this a vector?');
  await button(dialog, 'Cancel').click();
  await expect(dialog).toBeHidden();
  expect(await store.find('v cosine(< 0.1) [1, 0]')).toEqual(['a']);

  await button(detail, 'Replace document').click();
  await button(dialog, 'Save as plain numbers').click();
  await expect(page.getByText('Saved as version')).toBeVisible();
  expect(await store.find('v cosine(< 0.1) [1, 0]')).toEqual([]);
});

test("doesn't overwrite a change of someone else", async ({ page, store }) => {
  await store.set({ a: { n: 1 } });
  const detail = await openKey(page, store.keyspace, 'a');
  await store.set({ a: { n: 5 } });

  await editor(detail).fill('{"n": 2}');
  await button(detail, 'Save changes').click();
  await expect(detail.getByRole('status')).toContainText('version');
  expect(await store.get('a')).toEqual({ n: 5 });

  await detail.getByRole('checkbox', { name: 'Only save if still at version' }).uncheck();
  await button(detail, 'Save changes').click();
  await expect(page.getByText('Saved as version')).toBeVisible();
  expect(await store.get('a')).toEqual({ n: 2 });
});

test('asks before changes are discarded', async ({ page, store }) => {
  await store.set({ a: { n: 1 }, b: { n: 2 } });
  const detail = await openKey(page, store.keyspace, 'a');
  const dialog = page.getByRole('dialog');

  await editor(detail).fill('{"n": 7}');
  await button(page, 'b').click();
  await button(dialog, 'Cancel').click();
  await expect(editor(detail)).toHaveValue('{"n": 7}');

  await button(page, 'b').click();
  await button(dialog, 'Discard changes').click();
  await expect(detail.getByRole('heading', { name: `${store.keyspace}/b` })).toBeVisible();
  expect(await store.get('a')).toEqual({ n: 1 });
});

test('sets when a key expires', async ({ page, store }) => {
  await store.set({ a: { n: 1 } });
  const detail = await openKey(page, store.keyspace, 'a');
  await expect(detail.getByText('Never expires').first()).toBeVisible();

  await detail.getByRole('combobox', { name: 'Expiry' }).selectOption('Expires after');
  await detail.getByRole('spinbutton', { name: 'Seconds until expiry' }).fill('7300');
  await button(detail, 'Save changes').click();
  await expect(page.getByText('can only be changed with "Replace document"')).toBeVisible();
  await button(detail, 'Replace document').click();
  await expect(detail.getByText('Expires in 2 hours')).toBeVisible();
  await expect(row(page, '{"n":1}')).toContainText('2 hours');
});

test('deletes the open key', async ({ page, store }) => {
  await store.set({ a: {}, b: {} });
  const detail = await openKey(page, store.keyspace, 'a');
  const dialog = page.getByRole('dialog');

  await button(detail, 'Delete key').click();
  await button(dialog, 'Cancel').click();
  expect(await store.get('a')).toEqual({});

  await button(detail, 'Delete key').click();
  await button(dialog, 'Delete key').click();
  await expect(page.getByText('Deleted a as version')).toBeVisible();
  await expect(detail).toBeHidden();
  await expect(button(page, 'a')).toBeHidden();
  expect(await store.get('a')).toBeNull();
});

test('deletes the selected keys, unless one of them changed', async ({ page, store }) => {
  await store.set({ a: {}, b: {}, c: {} });
  await openKeyspace(page, store.keyspace);
  const deleteSelected = async () => {
    await button(page, 'Delete').click();
    await button(page.getByRole('dialog'), 'Delete 2 keys').click();
  };

  await page.getByRole('checkbox', { name: 'Select a' }).check();
  await page.getByRole('checkbox', { name: 'Select b' }).check();
  await expect(page.getByText('2 selected')).toBeVisible();
  await store.set({ b: { n: 1 } });
  await deleteSelected();
  await expect(page.locator('#toast')).toContainText('version');
  expect(await store.get('a')).toEqual({});

  await button(page, 'Run').click();
  await expect(row(page, '{"n":1}')).toBeVisible();
  await page.getByRole('checkbox', { name: 'Select a' }).check();
  await page.getByRole('checkbox', { name: 'Select b' }).check();
  await deleteSelected();
  await expect(page.getByText('Deleted 2 keys as version')).toBeVisible();
  await expect(page.getByText('1 key loaded, end of list')).toBeVisible();
  expect([await store.get('a'), await store.get('b'), await store.get('c')]).toEqual([null, null, {}]);
});
