import { spawn, execFileSync, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync, existsSync, openSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, type Page } from '@playwright/test';

/**
 * Runs a real termvimd (no mocks) in a temporary data directory, with remote
 * access enabled on loopback only (no tunnel). Driven through termvimctl,
 * which speaks the same admin IPC protocol as the macOS app.
 */
const ROOT = resolve(fileURLToPath(new URL('.', import.meta.url)), '../../..');
const CORE = join(ROOT, 'build/termvimd');
const CTL = join(ROOT, 'build/termvimctl');
const WEB = join(ROOT, 'apps/web/dist');
export const PORT = 7795;
export const BASE = `http://127.0.0.1:${PORT}`;

let proc: ChildProcess | null = null;
let dataDir = '';

export async function startCore(env: Record<string, string> = {}): Promise<void> {
  for (const f of [CORE, CTL, join(WEB, 'index.html')]) {
    if (!existsSync(f)) throw new Error(`${f} missing: run scripts/build.sh (or go build + npm run build) first`);
  }
  // Short path: Unix socket paths are limited to 104 bytes.
  dataDir = mkdtempSync(join(tmpdir().length < 40 ? tmpdir() : '/tmp', 'tve2e-'));
  // TERMVIM_E2E_LOG=path keeps the core's log (metadata only) for debugging.
  const log = process.env.TERMVIM_E2E_LOG ? openSync(process.env.TERMVIM_E2E_LOG, 'a') : 'ignore';
  proc = spawn(CORE, ['--data-dir', dataDir, '--web-root', WEB], { stdio: ['pipe', 'pipe', log], env: { ...process.env, ...env } });
  await new Promise<void>((ok, fail) => {
    const t = setTimeout(() => fail(new Error('core did not start')), 10_000);
    proc!.stdout!.once('data', () => {
      clearTimeout(t);
      ok();
    });
    proc!.once('exit', (c) => fail(new Error(`core exited ${c}`)));
  });
  ctl('remote', 'enable', '--port', String(PORT), '--provider', 'none');
}

export function stopCore(): void {
  proc?.stdin?.end(); // the core exits when stdin closes
  proc = null;
  if (dataDir) rmSync(dataDir, { recursive: true, force: true });
}

export function scratchDir(): string {
  return dataDir;
}

export function ctl(...args: string[]): string {
  return execFileSync(CTL, ['--data-dir', dataDir, ...args], { encoding: 'utf8' });
}

/** Creates a saved session; `cwd` keeps files a test writes out of the user's home folder. */
export function newSession(name: string, cwd = ''): string {
  return ctl('new', '--name', name, '--saved', ...(cwd ? ['--cwd', cwd] : [])).trim();
}

export function devices(): { id: string; name: string; mode: string }[] {
  return JSON.parse(ctl('devices')) as { id: string; name: string; mode: string }[];
}

/** Starts a pairing that termvimctl approves with `mode`; resolves the local link and a promise of the code it saw. */
export async function startPairing(mode: 'interactive' | 'read', extra: string[] = []): Promise<{ url: string; approved: Promise<string> }> {
  const child = spawn(CTL, ['--data-dir', dataDir, 'pair', '--approve', mode, '--json', ...extra], { stdio: ['ignore', 'pipe', 'pipe'] });
  let out = '';
  let err = '';
  child.stderr!.on('data', (d) => (err += d));
  const approved = new Promise<string>((ok, fail) => {
    child.once('exit', (code) => {
      if (code !== 0) return fail(new Error(`pairing failed: ${err}`));
      const m = /code (\d{3} \d{3})/.exec(err);
      ok(m ? m[1] : '');
    });
  });
  approved.catch(() => {}); // a test that never requests access must not fail the run
  const url = await new Promise<string>((ok, fail) => {
    const t = setTimeout(() => fail(new Error('no pairing link')), 5000);
    child.stdout!.on('data', (d) => {
      out += d;
      try {
        ok((JSON.parse(out) as { localUrl: string }).localUrl);
        clearTimeout(t);
      } catch {
        /* partial JSON */
      }
    });
  });
  return { url, approved };
}

/** Pairs `page` and returns once the workspace is shown. Asserts the codes match. */
export async function pair(page: Page, mode: 'interactive' | 'read' = 'interactive', extra: string[] = []): Promise<void> {
  const { url, approved } = await startPairing(mode, extra);
  await page.goto(url);
  await expect(page).toHaveURL(/\/pair$/); // token removed from the address bar
  await page.getByLabel('Device name').fill(`e2e ${mode}`);
  await page.getByRole('button', { name: 'Request access' }).click();
  const shown = (await page.getByTestId('pair-code').textContent())?.trim();
  const seen = await approved;
  expect(shown).toBe(seen);
  await expect(page.getByTestId('conn-status')).toHaveText('Connected', { timeout: 10_000 });
}

/** Text of the terminal (requires screen reader mode, set via localStorage). */
export async function terminalText(page: Page): Promise<string> {
  return (await page.locator('.xterm-accessibility-tree').innerText()).replace(/ /g, ' ');
}

export async function expectTerminal(page: Page, re: RegExp, timeout = 10_000): Promise<void> {
  await expect.poll(() => terminalText(page), { timeout }).toMatch(re);
}

export async function enableScreenReader(page: Page): Promise<void> {
  await page.addInitScript(() => localStorage.setItem('tv.screenReader', 'true'));
}
