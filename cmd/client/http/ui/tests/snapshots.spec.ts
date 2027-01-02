import { button, expect, test } from './fixtures.ts';

test('releases a freeze of another client', async ({ page, request, store }) => {
  await store.set({ a: {}, b: {} });
  const listed = await request.get(`/kvs/list/${store.keyspace}`, { params: { snapshot: 'freeze', limit: 1 } });
  const id = listed.headers()['x-snapshot-frozen-id'];
  if (!id) throw new Error('The list has no freeze.');

  await page.goto('/ui/#snapshots');
  await button(page, 'Release freeze').click();
  await expect(page.getByText('Enter the freeze ID.')).toBeVisible();
  await page.getByRole('textbox', { name: 'Freeze ID' }).fill(id);
  await button(page, 'Release freeze').click();
  await expect(page.getByText('Freeze released.')).toBeVisible();
});
