import { test, expect, type Page } from '@playwright/test';
import { mkdtempSync, writeFileSync, rmSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { ctl, enableScreenReader, expectTerminal, newSession, pair, startCore, stopCore } from './harness';

/**
 * The assistant in the browser against a real core and shell, with the
 * scripted mock provider (no network, no paid requests).
 */
let scriptDir = '';
let sessionName = '';

const script = {
  turns: [
    {
      calls: [
        {
          name: 'ask_user',
          input: {
            question: 'Which greeting?', mode: 'single', recommended: 'b',
            options: [{ id: 'a', label: 'hello' }, { id: 'b', label: 'salaam' }],
          },
        },
      ],
    },
    { text: 'Writing the **greeting** now.\n\n- one file\n- no network\n\n```sh\ncat ai-e2e.txt\n```', delayMs: 5, calls: [{ name: 'execute_command', input: { command: 'echo salaam > ai-e2e.txt', purpose: 'Write the greeting', phase: 'change' } }] },
    { calls: [{ name: 'execute_command', input: { command: 'cat ai-e2e.txt', purpose: 'Check the file', phase: 'verify' } }] },
    { calls: [{ name: 'report_result', input: { outcome: 'success', summary: 'Wrote ai-e2e.txt with the greeting.' } }] },
  ],
};

test.beforeEach(async ({}, info) => {
  scriptDir = mkdtempSync(join(tmpdir().length < 40 ? tmpdir() : '/tmp', 'tvai-'));
  const path = join(scriptDir, 'script.json');
  writeFileSync(path, JSON.stringify(script));
  await startCore({ TERMVIM_AI_MOCK_SCRIPT: path });
  sessionName = `ai-${info.project.name}`;
  newSession(sessionName, scriptDir); // the assistant writes ai-e2e.txt here, not in $HOME
});

test.afterEach(() => {
  stopCore();
  rmSync(scriptDir, { recursive: true, force: true });
});

async function openSession(page: Page, name: string) {
  await page.locator('.session-name', { hasText: name }).first().click();
  await expect(page.locator('.xterm')).toBeVisible();
}

test('a device without AI access sees no assistant', async ({ page }) => {
  await pair(page, 'interactive');
  await openSession(page, sessionName);
  await expect(page.locator('.xterm')).toBeVisible();
  await expect(page.getByTestId('ai-toggle')).toHaveCount(0);
});

test('the assistant asks, waits for approval, runs in the terminal and reports', async ({ page }) => {
  await enableScreenReader(page);
  await pair(page, 'interactive', ['--ai', 'approve']);
  await openSession(page, sessionName);
  // The shell must be at a prompt before the assistant can run anything.
  ctl('send', sessionName, 'echo ready-$((2+2))\r');
  await expectTerminal(page, /ready-4/);

  await page.getByTestId('ai-toggle').click();
  const panel = page.getByRole('region', { name: 'Assistant for this terminal' });
  await expect(panel).toBeVisible();
  // Docked under the terminal, inside its column: the terminal shrinks, nothing is covered.
  const pane = await page.locator('.main-col > .pane').boundingBox();
  const dock = await panel.boundingBox();
  expect(pane && dock && pane.y + pane.height <= dock.y + 1 && Math.abs(pane.x - dock.x) < 1 && Math.abs(pane.width - dock.width) < 1).toBe(true);
  // Before anything is said the dock is small, and a suggestion fills the message box.
  expect(dock!.height).toBeLessThan(pane!.height);
  await panel.getByRole('button', { name: 'Why did the last command fail?' }).click();
  await expect(panel.getByLabel('Message to the assistant')).toHaveValue('Why did the last command fail?');
  await panel.getByLabel('Message to the assistant').fill('write a greeting to a file');
  await panel.getByRole('button', { name: 'Send' }).click();

  // A clarification question with the recommended option preselected.
  await expect(panel.getByText('Which greeting?')).toBeVisible();
  await expect(panel.getByRole('radio', { name: /salaam/ })).toBeChecked();
  await panel.getByRole('button', { name: 'Answer' }).click();

  // Writing a file needs approval in Smart mode; this device may approve it.
  await expect(panel.getByText('Run this command?')).toBeVisible();
  await expect(panel.locator('.ai-cmd')).toHaveText('echo salaam > ai-e2e.txt');
  // The command is shown once, by its approval, and the reply is laid out, not raw Markdown.
  await expect(panel.locator('.ai-card.cmd')).toHaveCount(0);
  await expect(panel.locator('.ai-text strong')).toHaveText('greeting');
  await expect(panel.locator('.md-li')).toHaveCount(2);
  await expect(panel.locator('.md-code pre')).toHaveText('cat ai-e2e.txt');
  await expect(panel.getByText('**')).toHaveCount(0);
  await panel.getByRole('button', { name: 'Run once' }).click();

  // The command ran in the terminal, visibly, and the result came back.
  await expectTerminal(page, /echo salaam > ai-e2e\.txt/);
  await expect(panel.getByText('Wrote ai-e2e.txt with the greeting.')).toBeVisible({ timeout: 15_000 });
  await expect(panel.locator('.ai-card.cmd').first()).toContainText('ok');
  await expect(panel.locator('.ai-card.cmd').first()).toContainText('approved');
  await expect(panel.getByText('Run this command?')).toHaveCount(0);
  await expect(panel.locator('.ai-card.cmd')).toHaveCount(2);
  // The reader command needed no approval and its output is in the card.
  await panel.getByRole('button', { name: /^Show output/ }).last().click();
  await expect(panel.locator('.ai-out').last()).toContainText('salaam');
  // Another client (the Mac, here termvimctl) sees the same conversation.
  expect(ctl('send', sessionName, 'cat ai-e2e.txt\r')).toBe('');
  await expectTerminal(page, /^salaam$/m);
});

test('a device allowed to prompt cannot approve', async ({ page }) => {
  await pair(page, 'interactive', ['--ai', 'prompt']);
  await openSession(page, sessionName);
  await page.getByTestId('ai-toggle').click();
  const panel = page.getByRole('region', { name: 'Assistant for this terminal' });
  await panel.getByLabel('Message to the assistant').fill('go');
  await panel.getByRole('button', { name: 'Send' }).click();
  await expect(panel.getByText('Which greeting?')).toBeVisible();

  // Collapsed to one line, it gives the terminal its height back and shows a short status.
  const before = (await page.locator('.main-col > .pane').boundingBox())!.height;
  await panel.getByRole('button', { name: 'Collapse assistant' }).click();
  await expect(panel.getByText('Which greeting?')).toHaveCount(0);
  await expect(panel.getByLabel('Message to the assistant')).toBeVisible();
  await expect.poll(async () => (await page.locator('.main-col > .pane').boundingBox())!.height).toBeGreaterThan(before + 50);
  const chip = panel.getByRole('button', { name: 'Waiting for you' });
  await expect(chip).toHaveText('Answer');
  await chip.click();
  await expect(panel.getByText('Which greeting?')).toBeVisible();

  await panel.getByRole('button', { name: 'Answer', exact: true }).click();
  await expect(panel.getByText('Run this command?')).toBeVisible();
  await expect(panel.getByRole('button', { name: 'Run once' })).toHaveCount(0);
  await expect(panel.getByText('Waiting for approval on the Mac.')).toBeVisible();
  await panel.getByRole('button', { name: 'Deny' }).click();
  // The denied command stays in the conversation, marked as such (the assistant moves on).
  await expect(panel.locator('.ai-card.cmd').first()).toContainText('denied');
});
