// The links a chat hook adds, in Playwright's Chromium (TestChatNotesInChromium
// runs it; test support only, not embedded): they come after the messages,
// on whole words of plain text, open at once in a new tab with no opener, and
// follow a new title; a failed answer leaves the messages as they are; a
// room no hook reads is not asked about. The page is lever's own, served by
// the real gate with its real policy; the API is scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node notes.browser.mjs <base URL> <chrome binary> [screenshot dir]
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
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(f, ms = 5000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await f();
    if (v || Date.now() > end) return v;
    await sleep(25);
  }
}

const id = (n) => `11111111-2222-4333-8444-555555555555.r${String(n).padStart(32, '0')}`;
const people = [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }];
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, agents: [
  { name: 'w1', role: 'worker', label: '', access: 'message', state: 'running', activity: 'idle' }] };
const rooms = { rooms: [
  { id: id(1), name: 'core', shape: 'group', source: 'config', canPost: true, notes: true, members: people },
  { id: id(2), name: 'other', shape: 'group', source: 'config', canPost: true, members: people }] };
const msg = (n, from, text) => ({ id: `m${n}`, seq: n, kind: 'msg', fromKind: from, from: from === 'agent' ? 'w1' : 'op', mine: from === 'user', text, time: new Date().toISOString() });
const msgs = [msg(1, 'agent', 'T12 is done, `T12` is not a link, T123 is another. See https://example.com/T12 <b>T12</b>'), msg(2, 'user', 'and T12?')];
const note = (title) => [{ match: 'T12', href: 'https://work.example/t/12', title }];
let answer = { notes: { m1: note('Fix the pump'), m2: note('Fix the pump') }, next: 5 };
let hold = null;
const asked = [];

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const errors = [];
const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1200, height: 800 } });
await ctx.route((url) => url.origin !== origin, (route) => route.fulfill({ status: 200, contentType: 'text/plain', body: 'external' }));
await ctx.addInitScript(() => {
  window.__violations = [];
  document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(e.effectiveDirective + ' ' + e.blockedURI));
});
const page = await ctx.newPage();
page.on('pageerror', (e) => errors.push(e.message));
await page.route(`${origin}/lever/api/**`, async (route) => {
  const path = new URL(route.request().url()).pathname;
  const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  if (path === '/lever/api/agents') return json(agents);
  if (path === '/lever/api/rooms') return json(rooms);
  if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
  if (path.endsWith('/messages')) return json({ messages: msgs });
  if (path.endsWith('/notes')) {
    asked.push(path);
    if (hold) await hold;
    return answer ? json(answer) : json({ error: 'unavailable' }, 503);
  }
  if (path.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
  return json({ error: 'unexpected' }, 404);
});

let release;
hold = new Promise((r) => { release = r; });
await page.goto(`${base}/lever/chat#room=${id(1)}`);
const links = () => page.$$eval('#list a.notelink', (as) => as.map((a) => ({ text: a.textContent, href: a.getAttribute('href'), title: a.title, rel: a.rel, target: a.target })));
await page.waitForSelector('#list .body');
check('the messages do not wait for the links', (await page.$$('#list .body')).length === 2 && (await links()).length === 0);
release();
hold = null;
const got = await until(async () => ((await links()).length ? links() : null));
check('three places are links', got && got.length === 3 && got.every((l) => l.text === 'T12' && l.href === 'https://work.example/t/12' && l.title === 'Fix the pump'), got);
check('with no opener, in a new tab', got && got.every((l) => l.rel === 'noopener noreferrer' && l.target === '_blank'));
check('code, a longer word and an address stay', await page.$eval('#list .body', (b) => b.querySelector('code').textContent === 'T12' && b.textContent.includes('T123 is another') && b.querySelector('a.extlink').textContent === 'https://example.com/T12'));
check('the text is never markup', (await page.$$('#list .body b')).length === 0);
if (shots) await page.screenshot({ path: shots + '/notes.png' });
const [popup] = await Promise.all([page.waitForEvent('popup'), page.click('#list a.notelink >> nth=0')]);
await popup.waitForLoadState().catch(() => {});
check('a click opens it at once', popup.url() === 'https://work.example/t/12' && (await popup.evaluate(() => window.opener)) === null && !(await page.evaluate(() => document.getElementById('extlink').open)), popup.url());
await popup.close();

// Due again: a new title is taken; then a failed answer changes nothing.
const seen = asked.length;
answer = { notes: { m1: note('Fixed'), m2: [] }, next: 5 };
await page.bringToFront();
check('a later answer changes the title and takes a link away', await until(async () => {
  const l = await links();
  return l.length === 2 && l.every((x) => x.title === 'Fixed');
}, 25000), await links());
check('it asked no more than it had to', asked.length - seen <= 2, asked.length - seen);
answer = null;
msgs.push(msg(3, 'agent', 'T12 again'));
check('a message shows though the hook fails', await until(async () => (await page.$$('#list .body')).length === 3, 25000));
check('and the links it had stay', (await links()).length === 2, await links());

const before = asked.length;
await page.goto(`${base}/lever/chat#room=${id(2)}`);
await page.reload();
await page.waitForSelector('#list .body');
await sleep(300);
check('a room no hook reads is not asked about', asked.length === before && (await links()).length === 0, asked.slice(before));
check('no error and no policy violation', errors.length === 0 && (await page.evaluate(() => window.__violations)).length === 0, { errors, violations: await page.evaluate(() => window.__violations) });

await browser.close();
const ok = Object.values(checks).every((c) => c.ok);
console.log(JSON.stringify({ ok, checks }, null, 1));
process.exit(ok ? 0 : 1);
