import { test, expect, type Page } from '@playwright/test';
import {
  BASE, ctl, devices, enableScreenReader, expectTerminal, newSession, pair, startCore, startPairing, stopCore, terminalText,
} from './harness';

let sessionName = '';

// A fresh core per test: pairing is rate limited per address (5/minute).
test.beforeEach(async ({}, info) => {
  await startCore();
  sessionName = `e2e-${info.project.name}`;
  newSession(sessionName);
});

test.afterEach(() => stopCore());

// The list is the home screen on a phone and a column beside the terminal on a
// computer, so a session is one tap away right after pairing.
async function openSession(page: Page, name: string) {
  await page.locator('.session-name', { hasText: name }).first().click();
  await expect(page.locator('.xterm')).toBeVisible();
}

async function typeLine(page: Page, text: string) {
  await page.locator('.xterm').click();
  await page.keyboard.type(text);
  await page.keyboard.press('Enter');
}

test('pairs with a matching code and runs commands in a shared session', async ({ page }) => {
  await enableScreenReader(page);
  await pair(page, 'interactive');
  await openSession(page, sessionName);
  await typeLine(page, 'echo e2e-$((6*7))');
  await expectTerminal(page, /e2e-42/);
});

test('a pairing link works once', async ({ browser }) => {
  const { url, approved } = await startPairing('interactive');
  const a = await browser.newPage();
  await a.goto(url);
  await a.getByRole('button', { name: 'Request access' }).click();
  await expect(a.getByTestId('pair-code')).toBeVisible();
  await approved;

  const b = await browser.newPage(); // e.g. someone who copied the link
  await b.goto(url);
  await b.getByRole('button', { name: 'Request access' }).click();
  await expect(b.locator('.error')).toBeVisible();
  await expect(b.getByTestId('pair-code')).toHaveCount(0);
  await a.close();
  await b.close();
});

test('read-only devices can watch but not type', async ({ page }) => {
  await enableScreenReader(page);
  await pair(page, 'read');
  await openSession(page, sessionName);
  await expect(page.getByTestId('readonly')).toBeVisible();
  await typeLine(page, 'echo must-not-run-$((1+1))');
  // Output produced by another client still streams in.
  ctl('send', sessionName, 'echo watched-$((3*3))\r');
  await expectTerminal(page, /watched-9/);
  expect(await terminalText(page)).not.toContain('must-not-run-2');
});

test('unpaired browsers get nothing', async ({ browser }) => {
  const ctx = await browser.newContext();
  const page = await ctx.newPage();
  await page.goto(BASE);
  await expect(page.getByText('This browser is not paired.')).toBeVisible();
  const me = await page.request.get(`${BASE}/api/me`);
  expect(await me.json()).toEqual({ authenticated: false });
  // A guessed or replayed pairing token is refused.
  const bogus = await page.request.post(`${BASE}/api/pair/start`, {
    data: { token: 'A'.repeat(43), name: 'x' },
    headers: { Origin: BASE },
  });
  expect(bogus.status()).toBeGreaterThanOrEqual(400);
  // Cross-origin writes are refused before anything else.
  const xo = await page.request.post(`${BASE}/api/pair/start`, {
    data: { token: 'A'.repeat(43), name: 'x' },
    headers: { Origin: 'https://evil.example' },
  });
  expect(xo.status()).toBe(403);
  const ws = await page.evaluate(
    (url) =>
      new Promise<string>((done) => {
        const s = new WebSocket(url);
        s.onopen = () => done('open');
        s.onerror = () => done('error');
      }),
    BASE.replace('http', 'ws') + '/ws',
  );
  expect(ws).toBe('error');
  await ctx.close();
});

test('revoking a device disconnects it immediately', async ({ page }) => {
  await pair(page, 'interactive');
  const dev = devices().find((d) => d.name === 'e2e interactive');
  expect(dev).toBeTruthy();
  ctl('revoke', dev!.id);
  await expect(page.getByText('This browser is not paired.')).toBeVisible({ timeout: 10_000 });
});

test('mobile key toolbar: Ctrl latch interrupts a running command', async ({ page }, info) => {
  test.skip(info.project.name !== 'mobile', 'touch toolbar test');
  await enableScreenReader(page);
  await pair(page, 'interactive');
  await openSession(page, sessionName);
  const toolbar = page.getByRole('toolbar', { name: 'Terminal keys' });
  await expect(toolbar).toBeVisible();
  await typeLine(page, 'sleep 30; echo slept');
  await toolbar.getByRole('button', { name: 'Control' }).click();
  await expect(toolbar.getByRole('button', { name: 'Control' })).toHaveAttribute('aria-pressed', 'true');
  await page.keyboard.type('c');
  // The latch is consumed by one key.
  await expect(toolbar.getByRole('button', { name: 'Control' })).toHaveAttribute('aria-pressed', 'false');
  await typeLine(page, 'echo interrupted-$((2+3))');
  await expectTerminal(page, /interrupted-5/, 8_000);
  expect(await terminalText(page)).not.toMatch(/^slept\s*$/m); // only the command line mentions it
});

test('mobile key toolbar: every key is on screen, the rest one tap away', async ({ page }, info) => {
  test.skip(info.project.name !== 'mobile', 'touch toolbar test');
  await pair(page, 'interactive');
  await openSession(page, sessionName);
  const toolbar = page.getByRole('toolbar', { name: 'Terminal keys' });
  const width = page.viewportSize()!.width;
  const onScreen = async () => {
    for (const key of await toolbar.getByRole('button').all()) {
      const box = (await key.boundingBox())!;
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(width);
      expect(box.height).toBeGreaterThanOrEqual(44);
    }
  };
  await onScreen();
  await expect(toolbar.getByRole('button', { name: 'Keyboard' })).toBeVisible();
  await toolbar.getByRole('button', { name: 'More keys' }).click();
  for (const name of ['Alt', 'Page Up', 'Pipe', 'Paste', 'Compose command']) {
    await expect(toolbar.getByRole('button', { name, exact: true })).toBeVisible();
  }
  await onScreen();
});

test('signing out asks first, then unpairs this browser', async ({ page }) => {
  await pair(page, 'interactive');
  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.getByRole('button', { name: 'Cancel' }).click();
  await expect(page.locator('.session-name', { hasText: sessionName })).toBeVisible();
  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.getByRole('button', { name: 'Sign Out', exact: true }).click();
  await expect(page.getByText('This browser is not paired.')).toBeVisible({ timeout: 10_000 });
  expect(await (await page.request.get(`${BASE}/api/me`)).json()).toEqual({ authenticated: false });
});

test('pairing attempts are rate limited per address', async ({ request }) => {
  const codes: number[] = [];
  for (let i = 0; i < 6; i++) {
    const r = await request.post(`${BASE}/api/pair/start`, { data: { token: 'B'.repeat(43), name: 'x' }, headers: { Origin: BASE } });
    codes.push(r.status());
  }
  expect(codes.slice(0, 5).every((c) => c !== 429)).toBe(true);
  expect(codes[5]).toBe(429);
});
