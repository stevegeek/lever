// A message with characters nobody sees, on the chat page in Playwright's
// Chromium (TestHiddenCharactersInChromium runs it; test support only, not
// embedded): the question before it is sent, both answers, and a message
// that has none.
//
//   NODE_PATH=<dir holding playwright-core> node hidden.browser.mjs <base URL> <chrome binary> [screenshot dir]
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

const ROOM = `11111111-2222-4333-8444-555555555555.r${'0'.repeat(31)}1`;
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, agents: [{ name: 'w1', role: 'worker', label: '', access: 'message', state: 'running', activity: 'idle' }] };
const rooms = { rooms: [{ id: ROOM, name: 'direct', shape: 'direct', canPost: true, members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }] }] };
const posts = [];
const stored = [];
const browser = await chromium.launch({ executablePath: chrome, headless: true });
const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 390, height: 760 } });
const page = await ctx.newPage();
const errors = [];
page.on('pageerror', (e) => errors.push(e.message));
await page.route(`${origin}/lever/api/**`, (route) => {
  const req = route.request();
  const path = new URL(req.url()).pathname;
  const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  if (req.method() === 'POST' && path.endsWith('/messages')) {
    const { text, key } = req.postDataJSON();
    posts.push(text);
    const m = { id: `s${posts.length}`, seq: posts.length, kind: 'msg', fromKind: 'user', from: 'op', tier: 'operator', mine: true, text, key, time: new Date().toISOString() };
    stored.push(m);
    return json({ message: m }, 201);
  }
  if (path === '/lever/api/agents') return json(agents);
  if (path === '/lever/api/rooms') return json(rooms);
  if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
  if (path.endsWith('/messages')) return json({ messages: stored });
  if (path.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
  return json({ error: 'unexpected' }, 404);
});
await page.goto(`${base}/lever/chat#room=${ROOM}`);
await until(() => page.isEnabled('#text'));

const CLEAN = 'Ciao! Il totale è €1.250,00. Può confermare entro venerdì?';
const DIRTY = '\u200eCiao! Il totale è \u202a€1.250,00\u202c. Può confermare entro venerdì?';
const asked = () => page.evaluate(() => document.getElementById('hiddenask').open);
await page.fill('#text', DIRTY);
await page.click('#send');
check('it asks before it sends', (await until(asked)) && posts.length === 0, posts);
check('it says how many', (await page.textContent('#hiddentitle')) === 'This message has 3 hidden characters', await page.textContent('#hiddentitle'));
check('it shows what goes', (await page.textContent('#hiddentext')) === CLEAN, await page.textContent('#hiddentext'));
await page.check('#hiddenshow');
check('it shows where they were', (await page.locator('#hiddentext .hiddenmark').count()) === 3);
check('the dialog fits a phone', await page.evaluate(() => {
  const r = document.getElementById('hiddenask').getBoundingClientRect();
  return r.left >= 0 && r.right <= window.innerWidth && r.bottom <= window.innerHeight;
}));
if (shots) await page.screenshot({ path: `${shots}/hidden.png` });
await page.click('#hiddencancel');
check('Go back sends nothing and keeps the text', !(await asked()) && posts.length === 0 && (await page.inputValue('#text')) === DIRTY);
await page.focus('#text');
await page.keyboard.down('Enter');
await until(asked);
for (let i = 0; i < 3; i++) await page.keyboard.down('Enter');
await page.keyboard.up('Enter');
check('Enter held down sends nothing unread', posts.length === 0 && (await page.inputValue('#text')) === DIRTY, posts);
if (!(await asked())) await page.click('#send');
await until(asked);
await page.click('#hiddensend');
check('Remove and send sends the clean text, once', (await until(() => posts.length)) && posts.length === 1 && posts[0] === CLEAN, posts);
check('and the box is empty', await until(async () => (await page.inputValue('#text')) === ''));
await page.fill('#text', 'è €5 👩‍👧');
await page.click('#send');
check('a message with none goes at once', (await until(() => posts.length === 2)) && !(await asked()) && posts[1] === 'è €5 👩‍👧', posts);
await browser.close();

check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
