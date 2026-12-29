// A hostile HTML file in lever's page of one file, in Playwright's Chromium
// (TestFilePageIsLockedInChromium runs it and counts the requests; test
// support only, not embedded). Everything served is lever's own.
//
//   NODE_PATH=<dir holding playwright-core> node fileframe.browser.mjs <lever URL> <chrome binary> <the file page's path> <the frame's path> <another site's URL>
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const [lever, chrome, filePath, framePath, evil] = process.argv.slice(2);
const checks = {};
const check = (name, ok, detail) => {
  checks[name] = { ok: !!ok, detail };
};

const browser = await chromium.launch({ executablePath: chrome, headless: true, args: ['--host-resolver-rules=MAP evil.test 127.0.0.1'] });
const ctx = await browser.newContext({ ignoreHTTPSErrors: true });
await ctx.addCookies([{ name: 'session', value: 'secret', url: lever }]);
await ctx.addInitScript(() => {
  window.__got = new Promise((r) => window.addEventListener('message', (e) => r(e.data)));
});
const page = await ctx.newPage();
await page.goto(lever + filePath);
const notice = page.getByText('This page was made by w1');
await notice.waitFor({ timeout: 8000 });
check('nothing is loaded before the notice is accepted', page.frames().length === 1, page.frames().map((f) => f.url()));
await page.getByRole('button', { name: 'Open' }).click();
const got = await Promise.race([page.evaluate(() => window.__got), new Promise((r) => setTimeout(() => r(null), 15000))]);
check('the script ran', got && got.origin === 'null', got);
for (const [name, v] of Object.entries(got || {})) {
  if (name === 'origin' || /beacon|socket|form/.test(name)) continue; // these report nothing: the requests are counted
  check(`${name} gets nothing`, v === 'refused', v);
}
await page.waitForTimeout(1500); // its two navigations
check('the page around it stayed', page.url().startsWith(lever + filePath) && await notice.isVisible(), page.url());
check('no window was opened', ctx.pages().length === 1, ctx.pages().map((p) => p.url()));

// The document's own address, opened as a tab, is refused.
const tab = await ctx.newPage();
const answer = await tab.goto(lever + framePath);
check('the document is no page of its own', answer.status() === 403 && !(await tab.content()).includes('Report'), answer.status());
await tab.goto(`${evil}/control`).catch(() => {});
await browser.close();

const failed = Object.values(checks).some((c) => !c.ok);
console.log(JSON.stringify(checks, null, 1));
process.exit(failed ? 1 : 0);
