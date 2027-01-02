import { randomUUID } from 'node:crypto';
import { type APIRequestContext, type APIResponse, test as base, expect, type Locator, type Page } from '@playwright/test';

export { expect };

// Store writes and reads the keyspace of a test over the HTTP API, as another client would
export class Store {
  readonly keyspace: string;
  readonly #request: APIRequestContext;

  constructor(request: APIRequestContext) {
    this.#request = request;
    this.keyspace = `ui-${randomUUID()}`;
  }

  // set returns the version
  async set(values: Record<string, unknown>): Promise<number> {
    const response = await this.#ok(this.#request.post('/kvs/set', {
      data: Object.entries(values).map(([key, value]) => ({ keyspace: this.keyspace, key, value })),
    }));
    return (await response.json()).version;
  }

  async delete(key: string): Promise<void> {
    await this.#ok(this.#request.post(`/kvs/set/${this.keyspace}/${key}?delete=true`));
  }

  // get returns null for a key that doesn't exist
  async get(key: string): Promise<unknown> {
    const response = await this.#request.get(`/kvs/get/${this.keyspace}/${key}`);
    return response.status() === 404 ? null : (await this.#ok(Promise.resolve(response))).json();
  }

  async find(filter: string): Promise<string[]> {
    const response = await this.#ok(this.#request.get(`/kvs/list/${this.keyspace}`, { params: { filter } }));
    return ((await response.json()).values ?? []).map((kv: { key: string }) => kv.key);
  }

  async #ok(pending: Promise<APIResponse>): Promise<APIResponse> {
    const response = await pending;
    expect(response.ok(), await response.text()).toBe(true);
    return response;
  }
}

export const vector = (...value: number[]) => ({ morodb_internal: true, type: 'vector', value });

export const button = (on: Page | Locator, name: string): Locator => on.getByRole('button', { name, exact: true });
export const editor = (on: Page | Locator): Locator => on.getByRole('textbox', { name: 'Value', exact: true });
// row returns the row of a table that has the text
export const row = (on: Page | Locator, text: string): Locator => on.getByRole('row').filter({ hasText: text });

export async function openView(page: Page, name: string): Promise<void> {
  await page.getByRole('navigation').getByRole('link', { name }).click();
  await expect(page.getByRole('heading', { level: 1, name })).toBeVisible();
}

// openKeyspace opens the UI with the keys of a keyspace
export async function openKeyspace(page: Page, keyspace: string): Promise<void> {
  await page.goto('/ui/');
  await button(page, keyspace).click();
  await expect(button(page, keyspace)).toHaveAttribute('aria-current', 'true');
  await expect(page.getByText('loaded')).toBeVisible();
}

export async function openKey(page: Page, keyspace: string, key: string): Promise<Locator> {
  await openKeyspace(page, keyspace);
  await button(page, key).click();
  const detail = page.getByRole('complementary', { name: 'Key' });
  await expect(detail.getByRole('heading', { name: `${keyspace}/${key}` })).toBeVisible();
  return detail;
}

export const test = base.extend<{ store: Store; noScriptErrors: void }>({
  store: async ({ request }, use) => use(new Store(request)),

  noScriptErrors: [async ({ page }, use) => {
    const errors: string[] = [];
    page.on('pageerror', (err) => errors.push(String(err)));
    page.on('console', (entry) => { if (entry.text().includes('Content Security Policy')) errors.push(entry.text()); });
    await use();
    expect(errors).toEqual([]);
  }, { auto: true }],
});
