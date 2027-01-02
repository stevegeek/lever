// A hub's page that shows an agent of an instance on another site, in
// Playwright's Chromium (TestFramesInChromium runs it; test support only, not
// embedded). Both pages are lever's own, served by real gates with their real
// policies; the instance's ticket, socket and details are its real routes, the
// hub page's API is scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node farview.browser.mjs <hub URL> <chrome binary> <instance URL> <screenshot dir or ''> <URL of the same instance with typing allowed>
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const [hub, chrome, far, shots] = process.argv.slice(2);
const checks = {};
const check = (name, ok, detail) => {
  checks[name] = { ok: !!ok, detail };
};
async function until(f, ms = 8000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await f().catch(() => false);
    if (v || Date.now() > end) return v;
    await new Promise((r) => setTimeout(r, 25));
  }
}

const LAB = '22222222-2222-4222-8222-222222222222';
const ROOM = `${LAB}.r${'0'.repeat(31)}1`;
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, terminal: true, agents: [{ name: 'w2', role: 'worker', label: '', access: 'message', state: 'running', activity: 'idle' }], peers: [{ instance: LAB, name: 'lab', url: far, frames: true }] };
const rooms = { rooms: [{ id: ROOM, name: 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef', shape: 'group', source: 'hub', shared: true, label: 'Joint', canPost: true,
  members: [{ kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }, { kind: 'agent', name: 'w1', instance: LAB, instanceName: 'Lab' }] },
{ id: `11111111-2222-4333-8444-555555555555.r${'0'.repeat(31)}2`, name: 'direct', shape: 'direct', canPost: true, members: [{ kind: 'agent', name: 'w2', state: 'running' }, { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }] }] };
const own = [];

const browser = await chromium.launch({ executablePath: chrome, headless: true, args: ['--host-resolver-rules=MAP far.test 127.0.0.1, MAP evil.test 127.0.0.1'] });
const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1500, height: 800 } });
await ctx.addInitScript(() => {
  window.__violations = [];
  document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(`${e.effectiveDirective} ${e.blockedURI}`));
});
const farRequests = [];
ctx.on('request', (r) => {
  if (r.url().startsWith(far)) farRequests.push(r.url());
});
// The hub's page has an agent of its own here too, whose ticket and history
// are scripted; its socket is below.
await ctx.routeWebSocket(`${hub.replace('https', 'wss')}/lever/api/agents/w2/terminal/ws`, (ws) => {
  ws.onMessage((m) => {
    own.push(typeof m === 'string' ? m : Buffer.from(m).toString());
    if (typeof m === 'string' && JSON.parse(m).type === 'take') ws.send(JSON.stringify({ type: 'state', cols: 100, rows: 30, you: true, typist: 'op' }));
  });
  ws.send('{"type":"state","cols":100,"rows":30,"you":false,"typist":""}');
  ws.send(Buffer.from('hello from w2'));
});
await ctx.route(`${hub}/lever/api/**`, (route) => {
  const path = new URL(route.request().url()).pathname;
  const json = (body) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  if (path === '/lever/api/agents') return json(agents);
  if (path === '/lever/api/rooms') return json(rooms);
  if (path === '/lever/api/agents/w2/terminal') return json({ ticket: 't'.repeat(43), cols: 100, rows: 30, typing: true });
  if (path === '/lever/api/agents/w2/terminal/history') return route.fulfill({ status: 200, contentType: 'text/plain', body: Array.from({ length: 300 }, (_, i) => `\x1b[32mrow ${i}\x1b[0m`).join('\n') });
  if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
  return json({ messages: [], more: false });
});
const errors = [];
const page = await ctx.newPage();
page.on('pageerror', (e) => errors.push(e.message));
const violations = (f) => f.evaluate(() => window.__violations);
const frameAt = (what) => page.frames().find((f) => f.url() === `${far}/lever/embed/${what}/w1`);

await page.goto(`${hub}/lever/chat`);
await until(async () => (await page.textContent('#direct')).includes('w1'));
check('nothing is asked of the instance before its chat opens', farRequests.length === 0, farRequests);

// ---- beside the chat ----
const box = (sel) => page.evaluate((s) => {
  const r = document.querySelector(s).getBoundingClientRect();
  return { x: r.x, y: r.y, w: r.width, h: r.height, right: r.right };
}, sel);
await page.click('#direct button:has-text("w2")');
const side = await until(async () => page.frames().find((f) => f.url() === `${hub}/lever/own/terminal/w2`));
check('an own agent\'s terminal shows beside the chat', side && await until(async () => (await side.textContent('#term')).includes('hello from w2')));
const [chatBox, sideBox] = [await box('#scroll'), await box('#termside')];
check('in a column on the right', sideBox.x >= chatBox.right - 1 && sideBox.h > 700 && chatBox.w >= 420, { chatBox, sideBox });
check('its button is ready', await until(() => side.isEnabled('#type')));
await page.waitForTimeout(800);
await side.click('#type');
check('one click takes the keyboard', await until(async () => (await side.textContent('#status')) === 'Typing'), await side.textContent('#note'));
await page.keyboard.type('hi');
check('the keys go to the agent', await until(async () => own.join('').includes('hi')), own);
if (shots) await page.screenshot({ path: `${shots}/beside-own.png` });
await side.hover('#term');
await page.mouse.wheel(0, -200);
check('the wheel shows the history', await until(async () => (await side.isVisible('#past')) && (await side.textContent('#pastterm')).includes('row 2')), await side.textContent('#note'));
await until(async () => !(await side.textContent('#pastterm')).includes('row 299'));
const topRow = () => side.evaluate(() => document.querySelector('#pastterm .xterm-rows').textContent);
const was = await topRow();
await page.mouse.wheel(0, -900);
check('and scrolls in it', await until(async () => (await topRow()) !== was), was.slice(0, 40));
if (shots) await page.screenshot({ path: `${shots}/history.png` });
await side.click('#live');
check('Back to live closes it', await side.isHidden('#past'));
check('nothing of it reached the agent', !own.some((m) => m.includes('\x1b[<') || m.includes('\x1b[M')), own);
const grip = await box('#termgrip');
await page.mouse.move(grip.x + 4, 400);
await page.mouse.down();
await page.mouse.move(grip.x + 104, 400, { steps: 4 });
await page.mouse.move(grip.x - 96, 400, { steps: 4 });
await page.mouse.up();
const wider = await box('#termside');
check('the grip drags its width', Math.abs(wider.w - sideBox.w - 100) < 4, { was: sideBox.w, now: wider.w });
await page.click('#termside-hide');
check('hidden, the chat has its place and the session ends', (await box('#scroll')).w > chatBox.w && page.frames().length === 1);
if (shots) await page.screenshot({ path: `${shots}/beside-hidden.png` });
await page.reload();
await until(() => page.isVisible('#tabterm'));
await page.waitForTimeout(700);
check('and stays so after a reload', (await page.isVisible('#termstrip')) && page.frames().length === 1);
await page.click('#termstrip');
await until(async () => page.frames().length === 2);
check('shown again at its width', Math.abs((await box('#termside')).w - wider.w) < 2, await box('#termside'));

await page.click('#direct button:has-text("w1")');
const beside = await until(async () => frameAt('terminal'));
check('another instance\'s terminal shows beside the chat too', beside && await until(async () => (await beside.textContent('#term')).includes('hello from w1')));
check('and that instance lets nobody type there', (await beside.isHidden('#type')) && /does not allow typing/.test(await beside.textContent('#banner')));
if (shots) await page.screenshot({ path: `${shots}/beside-far.png` });
await page.click('#tabterm');
check('the tab takes it over', await page.isHidden('#termside'));
// Not the one beside the chat, which may be closing still.
const term = await until(async () => page.frames().length === 2 && frameAt('terminal') !== beside && frameAt('terminal'));
check('the terminal\'s frame loads', term);
check('it shows the screen', await until(async () => (await term.textContent('#term')).includes('hello from w1')), await term.textContent('body').catch(String));
check('it says it only watches', (await term.textContent('#status')) === 'Watching, live');
check('both its stylesheets apply', await term.evaluate(() => [...document.styleSheets].filter((s) => s.href && s.cssRules.length > 5).length === 2));
check('its link is the instance\'s own terminal', (await term.evaluate(() => document.querySelector('#open').href)) === `${far}/lever/go/w1/terminal`);
await term.click('#term');
await page.keyboard.type('whoami');
await page.keyboard.press('Enter');
check('the link stays beside it', await page.isVisible('#termaway-open'));
await page.click('#fardetails');
const panel = await until(async () => frameAt('panel'));
check('the details show', await until(async () => /running, idle[\s\S]*model-x/.test(await panel.textContent('#facts'))), panel && await panel.textContent('body'));
for (const [name, f] of [['page', page], ['terminal', term], ['details', panel]]) check(`no policy violation: ${name}`, (await violations(f)).length === 0, await violations(f));
if (shots) await page.screenshot({ path: `${shots}/farview.png` });
const [tab] = await Promise.all([ctx.waitForEvent('page'), term.click('#open')]);
await tab.waitForURL(/lever[/]terminal[/]w1/).catch(() => {});
check('the link opens the instance\'s page in a tab', tab.url() === `${far}/lever/terminal/w1`, tab.url());
await tab.close();
await page.setViewportSize({ width: 390, height: 780 });
// The layout settles after the resize.
const boxes = () => page.evaluate(() => [...document.querySelectorAll('#termaway iframe, #termaway-open')].map((n) => {
  const r = n.getBoundingClientRect();
  return { ok: r.width > 100 && r.height > 30 && r.left >= 0 && r.right <= innerWidth && r.bottom <= innerHeight, at: [r.left, r.top, r.right, r.bottom].map(Math.round) };
}));
check('a phone shows it all', await until(async () => {
  const b = await boxes();
  return b.length === 3 && b.every((x) => x.ok);
}), await boxes());
if (shots) await page.screenshot({ path: `${shots}/farview-phone.png` });
await page.click('#tabchat');
check('the chat closes the frames', await until(async () => page.frames().length === 1));

// ---- an instance that allows typing from this page ----
await page.setViewportSize({ width: 1400, height: 800 });
agents.peers[0].url = process.argv[6];
const typingFar = process.argv[6];
await page.reload();
const far2 = await until(async () => page.frames().find((f) => f.url() === `${typingFar}/lever/embed/terminal/w1`));
check('its button shows', await until(async () => far2.isEnabled('#type')));
await page.waitForTimeout(800);
await page.click('#text');
await far2.click('#type');
check('the first click does not take the keyboard', /once more/.test(await far2.textContent('#note')), await far2.textContent('#note'));
await page.waitForTimeout(800);
await far2.click('#type');
check('the second does', await until(async () => (await far2.textContent('#status')) === 'Typing'), await far2.textContent('#note'));
await page.keyboard.type('typed-by-hub-page');
if (shots) await page.screenshot({ path: `${shots}/beside-far-typing.png` });
await page.waitForTimeout(200);
await page.click('#text');
check('leaving it gives the keyboard back', await until(async () => (await far2.textContent('#status')) === 'Watching, live'));

// ---- a page the instance does not list ----
await ctx.route('https://evil.test/**', (route) => route.fulfill({ status: 200, contentType: 'text/html', body: `<iframe src="${far}/lever/embed/terminal/w1"></iframe>` }));
// ---- and pages that may never be framed, by the hub's origin ----
await ctx.route(`${hub}/framer`, (route) => route.fulfill({ status: 200, contentType: 'text/html', body: `<iframe src="${far}/lever/terminal/w1"></iframe><iframe src="${far}/lever/chat"></iframe>` }));
for (const [name, url, n] of [['another site cannot frame it', 'https://evil.test/', 1], ['the hub cannot frame the instance\'s other pages', `${hub}/framer`, 2]]) {
  const other = await ctx.newPage();
  await other.goto(url);
  await other.waitForTimeout(500);
  const inner = other.frames().slice(1);
  const seen = await Promise.all(inner.map((f) => f.evaluate(() => !!document.querySelector('#term, #composer, #direct')).catch(() => false)));
  check(name, inner.length === n && seen.every((s) => !s), inner.map((f) => f.url()));
  await other.close();
}
check('no script error', errors.length === 0, errors);
await browser.close();
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify(failed.length ? Object.fromEntries(failed) : { ok: Object.keys(checks).length }, null, 1));
process.exit(failed.length ? 1 : 0);
