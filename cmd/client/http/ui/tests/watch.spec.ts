import type { Page } from '@playwright/test';
import { button, expect, openKey, openKeyspace, openView, row, test } from './fixtures.ts';

// live is shown once the watch is active, changes made before that are missed
const live = (page: Page) => page.getByRole('navigation').getByText('Live');

test('shows the changes of a keyspace', async ({ page, store }) => {
  await store.set({ a: { n: 1 } });
  await openKeyspace(page, store.keyspace);
  await button(page, 'Watch keyspace').click();
  await expect(live(page)).toBeVisible();

  await store.set({ b: { n: 2 } });
  await expect(row(page, '{"n":2}')).toContainText('Set');
  await store.delete('a');
  await expect(row(page, 'Deleted')).toContainText('a');

  await button(page, 'b').click();
  await button(page, 'Open current value').click();
  await expect(page.getByRole('heading', { name: `${store.keyspace}/b` })).toBeVisible();

  await openView(page, 'Watch');
  await button(page, 'Stop').click();
  await expect(live(page)).toBeHidden();
});

test('shows only what matches the filter', async ({ page, store }) => {
  await page.goto('/ui/#watch');
  await button(page, 'Start watch').click();
  await expect(page.getByText('Enter the keyspace to watch.')).toBeVisible();

  await page.getByRole('textbox', { name: 'Keyspace' }).fill(store.keyspace);
  await page.getByRole('textbox', { name: 'Filter' }).fill('n > 5');
  await button(page, 'Start watch').click();
  await expect(live(page)).toBeVisible();
  await store.set({ small: { n: 1 } });
  await store.set({ large: { n: 9 } });
  await expect(button(page, 'large')).toBeVisible();
  await expect(button(page, 'small')).toBeHidden();
});

test('shows the current values of specific keys first', async ({ page, store }) => {
  await store.set({ a: { n: 1 }, b: { n: 2 } });
  await page.goto('/ui/#watch');
  await button(page, 'Specific keys').click();
  await page.getByRole('textbox', { name: 'Keys' }).fill(`${store.keyspace}/a`);
  await page.getByRole('checkbox', { name: 'Show current values first' }).check();
  await button(page, 'Start watch').click();
  await expect(row(page, '{"n":1}')).toBeVisible();

  await store.set({ b: { n: 3 } });
  await store.set({ a: { n: 4 } });
  await expect(row(page, '{"n":4}')).toBeVisible();
  await expect(button(page, 'b')).toBeHidden();
});

test('holds the changes back while paused', async ({ page, store }) => {
  await store.set({ a: { n: 1 } });
  const detail = await openKey(page, store.keyspace, 'a');
  await button(detail, 'Watch').click();
  await expect(live(page)).toBeVisible();

  await button(page, 'Pause view').click();
  await store.set({ a: { n: 2 } });
  await expect(button(page, 'Resume (1 new)')).toBeVisible();
  await expect(row(page, '{"n":2}')).toBeHidden();
  await button(page, 'Resume (1 new)').click();
  await expect(row(page, '{"n":2}')).toBeVisible();

  await button(page, 'Clear').click();
  await expect(row(page, '{"n":2}')).toBeHidden();
});

test('reconnects and says that changes may be missing', async ({ page, store }) => {
  await store.set({ a: {} });
  await openKeyspace(page, store.keyspace);
  await page.route('**/kvs/watch/**', (route) => route.abort());
  await button(page, 'Watch keyspace').click();
  await expect(page.getByText('Changes made now are missed.')).toBeVisible();
  await expect(page.getByText('Reconnecting')).toBeVisible();

  await page.unroute('**/kvs/watch/**');
  await expect(page.getByText('Changes since the connection was lost may be missing')).toBeVisible({ timeout: 15_000 });
  await store.set({ a: { n: 1 } });
  await expect(row(page, '{"n":1}')).toBeVisible();
});
