import { test, expect } from '@playwright/test';
import { newSession, pair, startCore, stopCore } from './harness';

/**
 * Browser keystroke round trip over the loopback WebSocket: from the input
 * frame leaving the page to the echoed output frame arriving, measured with
 * the page's own clock. Excludes the tunnel (none is used) and xterm.js
 * rendering (usually one animation frame). Run with TERMVIM_BENCH=1.
 */
test.skip(!process.env.TERMVIM_BENCH, 'benchmark: set TERMVIM_BENCH=1');

test.beforeEach(async () => {
  await startCore();
});
test.afterEach(() => stopCore());

test('keystroke round trip over WebSocket', async ({ page }, info) => {
  test.skip(info.project.name !== 'desktop', 'one browser is enough');
  newSession('bench');
  await page.addInitScript(() => {
    const samples: number[] = [];
    (window as unknown as { __rtt: number[] }).__rtt = samples;
    let pending = 0;
    const Native = window.WebSocket;
    class Timed extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        this.addEventListener('message', (ev) => {
          // Output frames are binary with opcode 0x01.
          if (pending && ev.data instanceof ArrayBuffer && new Uint8Array(ev.data)[0] === 0x01) {
            samples.push(performance.now() - pending);
            pending = 0;
          }
        });
      }
      send(data: string | ArrayBufferLike | Blob | ArrayBufferView) {
        const bytes = data instanceof ArrayBuffer ? new Uint8Array(data) : ArrayBuffer.isView(data) ? new Uint8Array(data.buffer, data.byteOffset, 1) : null;
        if (bytes && bytes[0] === 0x02) pending = performance.now(); // input frame
        super.send(data);
      }
    }
    window.WebSocket = Timed as typeof WebSocket;
  });
  await pair(page, 'interactive');
  await page.locator('.session-name', { hasText: 'bench' }).first().click();
  await page.locator('.xterm').click();
  await page.keyboard.type('stty raw -echo; exec cat\n');
  await page.waitForTimeout(500);
  await page.evaluate(() => ((window as unknown as { __rtt: number[] }).__rtt.length = 0));
  // One key at a time: wait for each echo so frames never coalesce.
  for (let i = 0; i < 300; i++) {
    await page.keyboard.press(String.fromCharCode(97 + (i % 26)));
    await page.waitForFunction((n) => (window as unknown as { __rtt: number[] }).__rtt.length > n, i, { polling: 1 });
  }
  const s = (await page.evaluate(() => (window as unknown as { __rtt: number[] }).__rtt)).sort((a, b) => a - b);
  expect(s.length).toBeGreaterThan(250);
  const p = (q: number) => s[Math.floor((s.length - 1) * q)].toFixed(2);
  console.log(`browser keystroke round trip over loopback WebSocket: n=${s.length} p50=${p(0.5)} ms p95=${p(0.95)} ms p99=${p(0.99)} ms`);
});
