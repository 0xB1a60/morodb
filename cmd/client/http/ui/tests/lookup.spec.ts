import { button, expect, openView, row, test } from './fixtures.ts';

test.beforeEach(async ({ page }) => {
  await page.goto('/ui/');
  await openView(page, 'Look up keys');
});

test('shows which keys exist', async ({ page, context, store }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  await store.set({ here: { n: 12345678901234567890n.toString() } });
  await page.getByRole('textbox', { name: 'Keys, one per line' }).fill(`${store.keyspace}/here\n${store.keyspace}/gone`);

  await button(page, 'Look up').click();
  await expect(page.getByRole('heading', { name: '1 found, 1 missing' })).toBeVisible();
  await expect(row(page, 'here')).toContainText('12345678901234567890');
  await expect(row(page, 'gone')).toContainText('Missing');

  await button(page, 'Copy JSON').click();
  await expect(page.getByText('Copied.')).toBeVisible();
  const copied = JSON.parse(await page.evaluate(() => navigator.clipboard.readText()));
  expect(copied).toMatchObject([{ keyspace: store.keyspace, key: 'here', value: { n: '12345678901234567890' } }]);

  await button(page, 'Existence only').click();
  await button(page, 'Look up').click();
  await expect(page.getByRole('columnheader', { name: 'Value' })).toBeHidden();
  await expect(row(page, 'here')).toContainText('Found');

  await button(page, 'here').click();
  await expect(page.getByRole('heading', { name: `${store.keyspace}/here` })).toBeVisible();
});

test('reports a line that is not a key', async ({ page }) => {
  await page.getByRole('textbox', { name: 'Keys, one per line' }).fill('nothing');
  await button(page, 'Look up').click();
  await expect(page.getByText('"nothing" isn\'t a key. Write it as keyspace/key.')).toBeVisible();
});
