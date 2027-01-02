import { button, expect, test } from './fixtures.ts';

// the settings are of the whole database, so there is only one test that changes them
test('changes a setting and cancels the change', async ({ page }) => {
  await page.goto('/ui/#settings');
  const compression = page.getByRole('switch', { name: 'Compression' });
  await expect(compression).toBeChecked();
  await button(page, 'Save changes').click();
  await expect(page.getByText('Nothing to save. Switch a setting first.')).toBeVisible();

  await compression.uncheck();
  await button(page, 'Save changes').click();
  await expect(page.getByText('Pending changes apply with the next compaction.')).toBeVisible();
  await page.reload();
  await expect(page.getByText('Change pending')).toBeVisible();
  await expect(compression).not.toBeChecked();

  await compression.check();
  await button(page, 'Save changes').click();
  await expect(page.getByText('No changes are pending.')).toBeVisible();
  await expect(page.getByText('Change pending')).toBeHidden();
});
