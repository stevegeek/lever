// The chat page on a phone in Playwright's Chromium (TestChatOnAPhoneInChromium
// runs it; test support only, not embedded): a tap on a chat puts the cursor
// in its message box, and a long text with the keyboard up leaves the
// messages room. Chromium has no on-screen keyboard: the test shortens the
// window, as a browser whose window shrinks with the keyboard does.
//
//   NODE_PATH=<dir holding playwright-core> node phone.browser.mjs <base URL> <chrome binary> [screenshot dir]
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const [base, chrome, shots] = process.argv.slice(2);
const origin = new URL(base).origin;
const checks = {};
const check = (name, ok, detail) => {
  checks[name] = { ok: !!ok, detail };
};
async function until(f, ms = 5000) {
  for (const end = Date.now() + ms; ; ) {
    const v = await f();
    if (v || Date.now() > end) return v;
    await new Promise((r) => setTimeout(r, 25));
  }
}

const rid = (n) => `11111111-2222-4333-8444-555555555555.r${'0'.repeat(31)}${n}`;
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, agents: ['w1', 'w2'].map((name) => (
  { name, role: 'worker', label: '', access: 'message', state: 'running', activity: 'idle' })) };
const me = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
const agent = (name) => ({ kind: 'agent', name, state: 'running' });
const rooms = { rooms: [
  { id: rid(1), name: 'direct', shape: 'direct', canPost: true, members: [agent('w1'), me] },
  { id: rid(2), name: 'team', shape: 'group', canPost: true, members: [agent('w1'), agent('w2'), me] },
] };
const messages = Array.from({ length: 12 }, (_, i) => ({ id: `m${i}`, seq: i + 1, kind: 'msg', time: new Date(Date.now() - (12 - i) * 60000).toISOString(),
  ...(i % 2 ? { fromKind: 'user', from: 'op', tier: 'operator', mine: true, text: 'Please check the second part again.' } : { fromKind: 'agent', from: 'w1', text: 'The draft is ready. Shall I send it to the client?' }) }));
async function api(route) {
  const path = new URL(route.request().url()).pathname;
  const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  if (path === '/lever/api/agents') return json(agents);
  if (path === '/lever/api/rooms') return json(rooms);
  if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
  if (path.endsWith('/messages')) return json({ messages });
  if (path.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
  return json({ error: 'unexpected' }, 404);
}

const LONG = 'I still think that opening a chat should put the cursor in the message box. On a phone there is also a lot of empty space under the box, the line above it looks odd, and the whole thing is too tall and leaves no space for the messages.';
const browser = await chromium.launch({ executablePath: chrome, headless: true });
const errors = [];
const height = (page, sel) => page.evaluate((s) => document.querySelector(s).getBoundingClientRect().height, sel);
const focused = (page) => page.evaluate(() => document.activeElement.id);
const shot = (page, name) => (shots ? page.screenshot({ path: `${shots}/${name}.png` }) : undefined);

const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 402, height: 800 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true });
const page = await ctx.newPage();
page.on('pageerror', (e) => errors.push(e.message));
await page.route(`${origin}/lever/api/**`, api);
await page.goto(`${base}/lever/chat`);
await page.waitForSelector('#direct button');
for (const [name, list] of [['one agent', '#direct'], ['a group', '#rooms']]) {
  const file = name.replace(' ', '-');
  await page.tap(`${list} button`);
  check(`${name}: a tap puts the cursor in the message box`, await until(async () => (await focused(page)) === 'text'), await focused(page));
  check(`${name}: the tabs are ${list === '#direct' ? 'there' : 'not there'} with no keyboard`, (await page.isVisible('#tabs')) === (list === '#direct'));
  await shot(page, `phone-${file}`);
  await page.fill('#text', LONG);
  await page.setViewportSize({ width: 402, height: 440 });
  await until(() => page.evaluate(() => document.body.classList.contains('keyboard')), 1000);
  await shot(page, `phone-${file}-keyboard`);
  check(`${name}: the messages keep room over the keyboard`, (await height(page, '#scroll')) >= 200, await height(page, '#scroll'));
  check(`${name}: the tabs make way for the keyboard`, await page.isHidden('#tabs'));
  check(`${name}: the box draws no outline of its own`, (await page.evaluate(() => getComputedStyle(document.getElementById('text')).outlineStyle)) === 'none');
  check(`${name}: the line over the box shows in a group only`, ((await height(page, '#tohint')) > 5) === (list === '#rooms'));
  const gap = await page.evaluate(() => window.innerHeight - document.querySelector('.box').getBoundingClientRect().bottom);
  check(`${name}: no empty strip under the box`, gap >= 0 && gap <= 10, gap);
  check(`${name}: the page is no wider than the screen`, await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  await page.evaluate(() => document.activeElement.blur());
  check(`${name}: leaving the box ends it without a resize`, await until(() => page.evaluate(() => !document.body.classList.contains('keyboard'))));
  await page.fill('#text', '');
  await page.setViewportSize({ width: 402, height: 800 });
  check(`${name}: the page is as before without the keyboard`, await until(() => page.evaluate(() => !document.body.classList.contains('keyboard'))));
  await page.tap('#back');
}
await ctx.close();

// A computer: the page loaded on a chat has the cursor in its box.
const wide = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1200, height: 800 } });
const desk = await wide.newPage();
desk.on('pageerror', (e) => errors.push(e.message));
await desk.route(`${origin}/lever/api/**`, api);
await desk.goto(`${base}/lever/chat#room=${rid(1)}`);
check('computer: a page loaded on a chat has the cursor in its box', await until(async () => (await focused(desk)) === 'text'), await focused(desk));
check('computer: the line over the box shows', (await height(desk, '#tohint')) > 5);
await browser.close();

check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
