import { execFileSync } from 'node:child_process';
import { join } from 'node:path';
import { setTimeout } from 'node:timers/promises';
import type { FullConfig } from '@playwright/test';

const compose = (...args: string[]) => execFileSync('docker', ['compose', '-f', join(import.meta.dirname, 'docker-compose.yaml'), ...args], { stdio: 'inherit' });
const stop = () => compose('down', '--volumes');

// starts an object storage and morodb, which is built from the Dockerfile. What it returns runs after the tests
export default async function setup(config: FullConfig): Promise<() => void> {
  stop(); // what a killed run left behind
  try {
    compose('up', '--build', '--detach');
    await waitUntilReady(`${config.projects[0]?.use.baseURL}/readyz`);
  } catch (err) {
    compose('logs');
    stop();
    throw err;
  }
  return stop;
}

async function waitUntilReady(url: string): Promise<void> {
  const deadline = Date.now() + 60_000;
  for (;;) {
    try {
      if ((await fetch(url)).ok) return;
    } catch { /* not listening yet */ }
    if (Date.now() > deadline) throw new Error(`morodb didn't answer on ${url}`);
    await setTimeout(200);
  }
}
