import { expect, openView, test } from './fixtures.ts';

test('opens every view', async ({ page }) => {
  await page.goto('/ui/');
  for (const name of ['Look up keys', 'Write', 'Watch', 'Explain filter', 'Snapshots', 'Settings', 'Browse']) {
    await openView(page, name);
    await expect(page).toHaveTitle(`${name} – MoroDB`);
    await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
  }
});

test('opens the view of the address', async ({ page }) => {
  await page.goto('/ui/#settings');
  await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible();
  await page.goto('/ui/#unknown');
  await expect(page.getByRole('heading', { level: 1, name: 'Browse' })).toBeVisible();
});

test('shows whether the server can be reached', async ({ page }) => {
  await page.goto('/ui/');
  await expect(page.getByText('Server is up')).toBeVisible();
  await page.route('**/readyz', (route) => route.abort());
  await page.reload();
  await expect(page.getByText("Can't reach the server", { exact: true })).toBeVisible();
});
