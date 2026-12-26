// A hub's page that shows an agent of an instance on another site, in
// Playwright's Chromium (TestFramesInChromium runs it; test support only, not
// embedded). Both pages are lever's own, served by real gates with their real
// policies; the instance's ticket, socket and details are its real routes, the
// hub page's API is scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node farview.browser.mjs <hub URL> <chrome binary> <instance URL> [screenshot dir]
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
const ROOM = `11111111-2222-4333-8444-555555555555.r${'0'.repeat(31)}1`;
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, terminal: false, agents: [], peers: [{ instance: LAB, name: 'lab', url: far, frames: true }] };
const rooms = { rooms: [{ id: ROOM, name: 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef', shape: 'group', source: 'hub', shared: true, label: 'Joint', canPost: true,
  members: [{ kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }, { kind: 'agent', name: 'w1', instance: LAB, instanceName: 'Lab' }] }] };

const browser = await chromium.launch({ executablePath: chrome, headless: true, args: ['--host-resolver-rules=MAP far.test 127.0.0.1, MAP evil.test 127.0.0.1'] });
const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1200, height: 800 } });
await ctx.addInitScript(() => {
  window.__violations = [];
  document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(`${e.effectiveDirective} ${e.blockedURI}`));
});
const farRequests = [];
ctx.on('request', (r) => {
  if (r.url().startsWith(far)) farRequests.push(r.url());
});
await ctx.route(`${hub}/lever/api/**`, (route) => {
  const path = new URL(route.request().url()).pathname;
  const json = (body) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  if (path === '/lever/api/agents') return json(agents);
  if (path === '/lever/api/rooms') return json(rooms);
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
await page.click('#direct button');
await until(() => page.isVisible('#tabterm'));
check('nothing is asked of the instance before the click', farRequests.length === 0, farRequests);
await page.click('#tabterm');
const term = await until(async () => frameAt('terminal'));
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
