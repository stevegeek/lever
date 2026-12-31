// The chat page losing its server in Playwright's Chromium
// (TestChatReconnectInChromium runs it; test support only, not embedded): a
// send that is lost says Reconnecting, takes more text meanwhile, and goes
// by itself under its key when the network is back; after 3 minutes the page
// offers Retry; a laptop that slept sends on waking,
// or asks first after more than 10 minutes; two tabs with one
// record store the message once; the state is one status line. The page is
// lever's own, served by the real gate with its real policy; the API is
// scripted here, and the page's clock is moved by the test.
//
//   NODE_PATH=<dir holding playwright-core> node reconnect.browser.mjs <base URL> <chrome binary> [screenshot dir]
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

const ROOM = '11111111-2222-4333-8444-555555555555.r' + '0'.repeat(31) + '1';
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, agents: [
  { name: 'w1', role: 'worker', label: '', access: 'message', state: 'running', activity: 'idle' },
] };
const rooms = { rooms: [{ id: ROOM, name: 'direct', shape: 'direct', canPost: true,
  members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }] }] };

// The server: it stores a post once by its key. away: nothing answers;
// loseAnswer: a post is stored and its answer lost.
const stored = [{ id: 'm1', seq: 1, kind: 'msg', fromKind: 'agent', from: 'w1', text: 'The draft is ready. Shall I send it to the client?', time: new Date(Date.now() - 60000).toISOString() }];
const posts = [];
let away = false;
let loseAnswer = false;
let lists = 0;
async function api(route) {
  const req = route.request();
  const path = new URL(req.url()).pathname;
  const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  if (req.method() === 'POST' && path.endsWith('/messages')) {
    const { text, key } = req.postDataJSON();
    posts.push({ text, key });
    if (away) return route.abort('connectionrefused');
    let m = stored.find((x) => x.key === key);
    const again = !!m;
    if (!m) stored.push(m = { id: `s${stored.length}`, seq: stored.length + 1, kind: 'msg', fromKind: 'user', from: 'op', tier: 'operator', mine: true, text, key, time: new Date().toISOString() });
    if (loseAnswer) return route.abort('connectionreset');
    return json({ message: m }, again ? 200 : 201);
  }
  if (away) return route.abort('connectionrefused');
  if (path === '/lever/api/agents') return json(agents);
  if (path === '/lever/api/rooms') {
    await json(rooms);
    lists++;
    return undefined;
  }
  if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
  if (path.endsWith('/messages')) return json({ messages: stored });
  if (path.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
  return json({ error: 'unexpected' }, 404);
}

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const errors = [];
async function open(viewport, storage) {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport });
  await ctx.addInitScript((kept) => {
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(e.effectiveDirective + ' ' + e.blockedURI));
    if (kept) for (const [k, v] of Object.entries(kept)) sessionStorage.setItem(k, v);
  }, storage);
  const page = await ctx.newPage();
  lists = 0;
  await page.clock.install();
  page.on('pageerror', (e) => errors.push(e.message));
  await page.route(`${origin}/lever/api/**`, api);
  await page.goto(`${base}/lever/chat#room=${ROOM}`);
  await until(() => page.isEnabled('#text'));
  // The scripted events stream ends at once, so the page reads its list again
  // a random moment later. Let it, or a network lost just then shows there first.
  if (!(await until(() => lists >= 2))) throw new Error('the page did not read its list again');
  // Every text the status line takes, in turn.
  await page.evaluate(() => {
    window.__says = [];
    new MutationObserver(() => window.__says.push(document.getElementById('conn').textContent)).observe(document.getElementById('conn'), { childList: true, characterData: true, subtree: true });
  });
  return page;
}
const line = (page) => page.textContent('#conn');
const box = (page) => page.inputValue('#text');
const says = (page) => page.evaluate(() => window.__says);
const WAITING = 'Reconnecting… Your message is kept and will be sent.';
const mine = (text) => stored.filter((m) => m.text === text).length;
async function send(page, text) {
  await page.fill('#text', text);
  await page.click('#send');
}
// pass moves the page's clock on in steps, as an open page sees time pass.
async function pass(page, ms, stop = () => false) {
  for (let t = 0; t < ms && !(await stop()); t += 2000) {
    await page.clock.runFor(2000);
    await sleep(5);
  }
}

for (const [name, viewport] of [['desktop', { width: 1200, height: 800 }], ['phone', { width: 390, height: 844 }]]) {
  const text = `Yes, send it (${name})`;
  const page = await open(viewport);
  const composer = () => page.evaluate(() => document.getElementById('composer').getBoundingClientRect().height);
  const high = await composer();
  away = true;
  await send(page, text);
  check(`${name}: a lost send says it is reconnecting`, await until(async () => (await line(page)) === WAITING), await line(page));
  check(`${name}: with no error and no Retry yet`, (await page.isHidden('#error')) && (await page.isHidden('#retry')));
  check(`${name}: the box still takes text, Send rests`, (await page.isEnabled('#text')) && (await page.isDisabled('#send')));
  check(`${name}: the page is no wider than the screen`, await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  check(`${name}: the composer keeps its size`, (await composer()) === high);
  if (shots) await page.screenshot({ path: `${shots}/${name}-reconnecting.png` });
  await pass(page, 240000, async () => (await line(page)) !== WAITING);
  const gaveUp = 'Couldn’t reach the session. Your message is kept.';
  check(`${name}: after 3 minutes it gives up and says so`, (await line(page)) === gaveUp && (await page.isVisible('#retry')), await line(page));
  check(`${name}: each state was said once`, JSON.stringify(await says(page)) === JSON.stringify([WAITING, gaveUp]), await says(page));
  check(`${name}: the text is still in the box`, (await box(page)) === text);
  check(`${name}: Retry fits the screen`, await page.evaluate(() => document.getElementById('retry').getBoundingClientRect().right <= window.innerWidth));
  if (shots) await page.screenshot({ path: `${shots}/${name}-failed.png` });
  const tries = posts.length;
  check(`${name}: with few attempts`, tries <= 20, tries);
  away = false;
  await page.click('#retry');
  check(`${name}: Retry sends it once`, (await until(async () => (await box(page)) === '')) && mine(text) === 1, stored);
  check(`${name}: and the line goes`, (await line(page)) === '' && (await page.isHidden('#retry')));
  posts.length = 0;
  await page.context().close();
}

// A network that goes and comes back: the browser's own online event, long
// before the next attempt is due. The first attempt arrived.
{
  const page = await open({ width: 1200, height: 800 });
  loseAnswer = true;
  await send(page, 'only once');
  await until(async () => (await line(page)) === WAITING);
  await pass(page, 20000);
  loseAnswer = false;
  away = true;
  await page.fill('#text', 'only once\nand this');
  await page.context().setOffline(true);
  await pass(page, 20000);
  await page.context().setOffline(false);
  away = false;
  await page.clock.runFor(1500);
  check('the online event sends at once', await until(async () => (await line(page)) === ''), await line(page));
  check('under one key, stored once', new Set(posts.map((p) => p.key)).size === 1 && mine('only once') === 1, posts);
  check('what was typed after it stays', (await box(page)) === 'and this', await box(page));
  await page.click('#send');
  check('and goes next', await until(() => mine('and this') === 1) && stored.at(-1).text === 'and this');
  // A key hit together with Enter: it is not in the message, and alone in the box.
  await page.fill('#text', 'sent with Enter');
  await page.focus('#text');
  await page.evaluate(() => {
    const t = document.getElementById('text');
    t.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    t.setRangeText(']', t.value.length, t.value.length, 'end');
    t.dispatchEvent(new Event('input', { bubbles: true }));
  });
  check('a key hit with Enter stays alone in the box', (await until(async () => (await box(page)) === ']')) && mine('sent with Enter') === 1, await box(page));
  await page.fill('#text', '');
  await page.context().close();
}

// The lid closed: the timers stood still, and fire once on waking. After a
// few minutes the message goes by itself; after hours it waits for Retry.
for (const [slept, text, goes] of [['00:08:00', 'back soon', true], ['08:00:00', 'good night', false]]) {
  const page = await open({ width: 1200, height: 800 });
  away = true;
  await send(page, text);
  await until(async () => (await line(page)) === WAITING);
  await page.clock.fastForward(slept);
  await sleep(100);
  const said = await line(page);
  check(`asleep ${slept}, no network yet: ${goes ? 'it goes on trying' : 'it asks first'}`, goes ? said === WAITING : said.startsWith('Not sent by itself after more than 10 minutes.'), said);
  away = false;
  if (goes) {
    await pass(page, 10000, async () => (await line(page)) === '');
  } else {
    await pass(page, 10000);
    check('after hours nothing goes by itself, and the text is kept', mine(text) === 0 && (await box(page)) === text, posts);
    await page.click('#retry');
  }
  check(`asleep ${slept}: ${goes ? 'it sends on waking' : 'Retry sends it'}, once`, (await until(async () => (await line(page)) === '')) && mine(text) === 1, await line(page));
  await page.context().close();
}

// A reload in the middle, in two tabs that hold the same record.
{
  const page = await open({ width: 1200, height: 800 });
  loseAnswer = true;
  await send(page, 'two tabs');
  await until(async () => (await line(page)) === WAITING);
  const kept = await page.evaluate(() => ({ ...sessionStorage }));
  await page.context().close();
  loseAnswer = false;
  const tabs = [await open({ width: 1200, height: 800 }, kept), await open({ width: 1200, height: 800 }, kept)];
  for (const p of tabs) await p.clock.runFor(1500);
  const clear = await until(async () => (await box(tabs[0])) === '' && (await box(tabs[1])) === '');
  check('after a reload each tab sends it under the kept key', clear && mine('two tabs') === 1, posts.filter((p) => p.text === 'two tabs'));
  const v = await tabs[0].evaluate(() => window.__violations);
  check('no policy violation', v.length === 0, v);
}

await browser.close();
check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
