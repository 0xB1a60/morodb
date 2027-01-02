import type { Page } from '@playwright/test';
import { button, editor, expect, openView, test } from './fixtures.ts';

async function fillKey(page: Page, index: number, keyspace: string, key: string): Promise<void> {
  await page.getByRole('textbox', { name: 'Keyspace', exact: true }).nth(index).fill(keyspace);
  await page.getByRole('textbox', { name: 'Key', exact: true }).nth(index).fill(key);
}

test.beforeEach(async ({ page }) => {
  await page.goto('/ui/');
  await openView(page, 'Write');
});

test('writes and deletes under one version', async ({ page, store }) => {
  await store.set({ old: {} });
  await fillKey(page, 0, store.keyspace, 'new');
  await editor(page).fill('{"n": 1}');
  await button(page, 'Add another key').click();
  await fillKey(page, 1, store.keyspace, 'old');
  await button(page, 'Delete').nth(1).click();

  await button(page, 'Write changes').click();
  await button(page.getByRole('dialog'), 'Write changes').click();
  await expect(page.getByText('Written 2 changes as version')).toBeVisible();
  expect([await store.get('new'), await store.get('old')]).toEqual([{ n: 1 }, null]);
});

test('checks the conditions', async ({ page, store }) => {
  const version = await store.set({ a: { n: 1 } });
  await fillKey(page, 0, store.keyspace, 'a');
  await editor(page).fill('{"n": 2}');
  const condition = page.getByRole('combobox', { name: 'Condition' });
  const result = page.getByRole('main').getByRole('status');

  await condition.selectOption("Key doesn't exist");
  await button(page, 'Write changes').click();
  await expect(result).toBeVisible();
  expect(await store.get('a')).toEqual({ n: 1 });

  await condition.selectOption('Exactly version');
  await button(page, 'Write changes').click();
  await expect(result).toHaveText('Enter the version that a must have.');
  await page.getByRole('spinbutton', { name: 'Expected version' }).fill(String(version));
  await page.getByRole('checkbox', { name: 'Batch with other writes' }).check();
  await button(page, 'Write changes').click();
  await expect(result).toContainText("Batching can't be combined");

  await page.getByRole('checkbox', { name: 'Batch with other writes' }).uncheck();
  await button(page, 'Write changes').click();
  await expect(result).toContainText('Written 1 change as version');
  expect(await store.get('a')).toEqual({ n: 2 });
});

test('writes in a batch', async ({ page, store }) => {
  await fillKey(page, 0, store.keyspace, 'a');
  await page.getByRole('checkbox', { name: 'Batch with other writes' }).check();
  await button(page, 'Write changes').click();
  await expect(page.getByText('Written 1 change as version')).toBeVisible({ timeout: 15_000 });
  expect(await store.get('a')).toEqual({});
});

test('reports what is missing or invalid', async ({ page, store }) => {
  await button(page, 'Write changes').click();
  await expect(page.getByText('Enter a keyspace and a key for every change.')).toBeVisible();
  await fillKey(page, 0, store.keyspace, 'a');
  await editor(page).fill('[1]');
  await button(page, 'Write changes').click();
  await expect(page.getByRole('main').getByRole('status')).toContainText('a: ');
  expect(await store.get('a')).toBeNull();
});
