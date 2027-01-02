import { button, expect, openKeyspace, openView, row, test, vector } from './fixtures.ts';

test('shows why a key does not match', async ({ page, store }) => {
  await store.set({ cat: { n: 1, v: vector(1, 0) }, dog: { n: 1, v: vector(0, 1) } });
  await page.goto('/ui/');
  await openView(page, 'Explain filter');
  await button(page, 'Explain').click();
  await expect(page.getByText('Enter a filter.')).toBeVisible();

  await page.getByRole('textbox', { name: 'Filter' }).fill('n = 1 AND v cosine(< 0.3) [0.1, 0.9]');
  await page.getByRole('textbox', { name: 'Keys, one per line' }).fill(['cat', 'dog', 'cow'].map((key) => `${store.keyspace}/${key}`).join('\n'));
  await button(page, 'Explain').click();
  await expect(page.getByRole('heading', { name: '1 of 3 match' })).toBeVisible();
  await expect(row(page, '/cat')).toContainText('Fail');
  await expect(row(page, '/dog')).toContainText('Pass');
  await expect(row(page, '/cow')).toContainText('Missing');

  // the failing one is shown first
  await expect(page.getByRole('heading', { name: `${store.keyspace}/cat` })).toBeVisible();
  await expect(page.getByRole('listitem').filter({ hasText: 'cosine' }).last()).toContainText('Fail');

  await button(page, `${store.keyspace}/dog`).click();
  await expect(page.getByRole('heading', { name: `${store.keyspace}/dog` })).toBeVisible();
  await button(page, 'Show value').click();
  await expect(page.getByText('"n": 1')).toBeVisible();
});

test('explains the keys that are selected in Browse', async ({ page, store }) => {
  await store.set({ a: { n: 1 }, b: { n: 2 } });
  await openKeyspace(page, store.keyspace);
  await page.getByRole('textbox', { name: 'Filter' }).fill('n = 1');
  await page.getByRole('checkbox', { name: 'Select a' }).check();
  await page.getByRole('checkbox', { name: 'Select b' }).check();
  await button(page, 'Explain filter').click();
  await expect(page.getByRole('heading', { name: '1 of 2 match' })).toBeVisible();
});
