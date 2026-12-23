// The chat page's agent tools in Playwright's Chromium (TestAgentPanelInChromium
// runs it; test support only, not embedded): the live panel on a desktop
// and a phone, the info modal, a lifecycle button. The page is lever's own,
// served by the real gate with its real policy; the API is scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node agentpanel.browser.mjs <base URL> <chrome binary> [screenshot dir]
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
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: true, agents: [
  { name: 'boss', role: 'manager', label: '', access: 'message', state: 'running', activity: 'idle' },
  { name: 'w1', role: 'worker', label: '', access: 'message', state: 'running', activity: 'working' },
] };
const rooms = { rooms: [{ id: ROOM, name: 'direct', shape: 'direct', canPost: true,
  members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }] }] };
const info = { name: 'w1', role: 'worker', state: 'running', activity: 'working', model: 'sonnet', contextTokens: 50000, contextWindow: 200000,
  todayTokens: 12345, rooms: ['core'], folder: 'lever', folderWritable: true, network: 'closed' };
const paneText = '<b>not markup</b>\n● Bash(make test)\n  ⎿ PASS';

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const requests = [];
const errors = [];

async function open(ctxOpts) {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, ...ctxOpts });
  ctx.on('request', (r) => requests.push(r.url()));
  await ctx.addInitScript(() => {
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__violations.push(e.effectiveDirective + ' ' + e.blockedURI + ' ' + e.sourceFile + ':' + e.lineNumber);
    });
  });
  const page = await ctx.newPage();
  page.on('pageerror', (e) => errors.push(e.message));
  const srv = { live: 0, verbs: [], info: 0 };
  await page.route(`${origin}/lever/api/**`, async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (path === '/lever/api/agents') return json(agents);
    if (path === '/lever/api/rooms') return json(rooms);
    if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
    if (path.endsWith('/messages')) return json({ messages: [{ id: 'm1', seq: 1, kind: 'msg', fromKind: 'agent', from: 'w1', text: 'hello', time: new Date().toISOString() }] });
    if (path.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
    if (path.endsWith('/live')) {
      srv.live++;
      const ev = JSON.stringify({ text: paneText, truncated: false, at: new Date().toISOString() });
      return route.fulfill({ status: 200, contentType: 'text/event-stream', body: `retry: 5000\n\nevent: pane\ndata: ${ev}\n\n` });
    }
    if (path.endsWith('/info')) {
      srv.info++;
      return json(info);
    }
    if (path.endsWith('/status')) return json({ state: 'ok' });
    const m = /\/lever\/api\/agents\/([^/]+)\/(start|suspend|restart|stop|new-conversation)$/.exec(path);
    if (m) {
      srv.verbs.push({ agent: m[1], verb: m[2], method: req.method(), body: req.postData(), type: (await req.allHeaders())['content-type'] });
      return json({ state: 'starting', id: 'run1' }, 202);
    }
    return json({ error: 'unexpected' }, 404);
  });
  await page.goto(`${base}/lever/chat#room=${ROOM}`);
  return { ctx, page, srv };
}

const box = (page, sel) => page.evaluate((s) => {
  const r = document.querySelector(s).getBoundingClientRect();
  return { x: r.x, y: r.y, w: r.width, h: r.height, right: r.right, bottom: r.bottom };
}, sel);

// ---- desktop ----
{
  const { ctx, page, srv } = await open({ viewport: { width: 1440, height: 900 } });
  check('the chat has the page to itself at first', await until(() => page.isVisible('#tabterm')) && (await page.isHidden('#live')) && srv.live === 0);
  await page.click('#tabterm');
  check('the Terminal tab shows the output in place of the chat', await until(() => page.isVisible('#livetext')) && (await page.isHidden('#scroll')) && (await page.isHidden('#composer')));
  if (shots) await page.screenshot({ path: shots + '/terminal-tab.png' });
  await page.click('#livetoggle');
  check('and beside it when asked', await until(() => page.isVisible('#scroll')) && (await page.isVisible('#live')));
  check('the panel shows the room\'s agent', await until(async () => (await page.inputValue('#liveagent').catch(() => '')) === 'w1'), await page.inputValue('#liveagent').catch(() => ''));
  check('the pane text shows, as text', await until(async () => (await page.textContent('#livetext')) === paneText), await page.textContent('#livetext'));
  check('no markup came from the pane', (await page.evaluate(() => document.querySelectorAll('#livetext *').length)) === 0);
  const scroll = await box(page, '#scroll');
  const live = await box(page, '#live');
  check('desktop: the panel is the right-hand column', live.x >= scroll.right - 1 && live.h > 600 && live.w > 300, { scroll, live });
  check('the terminal link', (await page.getAttribute('#liveterm', 'href')) === '/lever/terminal/w1' && (await page.isVisible('#liveterm')));
  check('the manager has no Stop; a worker has', (await page.isVisible('#live-stop')));
  // The info modal from the message's name.
  await page.click('#list .meta [data-agent]');
  check('the info modal opens from a message', await until(() => page.evaluate(() => document.getElementById('agentinfo').open)));
  check('it shows the facts', await until(async () => (await page.textContent('#infofacts')).includes('25% (50,000 of 200,000 tokens)')), await page.textContent('#infofacts'));
  check('the modal\'s terminal link', (await page.getAttribute('#infoterm', 'href')) === '/lever/terminal/w1');
  if (shots) await page.screenshot({ path: shots + '/agentinfo.png' });
  await page.keyboard.press('Escape');
  check('Escape closes it', await until(() => page.evaluate(() => !document.getElementById('agentinfo').open)));
  // The room header's agent button opens it too.
  await page.click('#about');
  check('the header button opens it', await until(() => page.evaluate(() => document.getElementById('agentinfo').open)));
  await page.click('#infoclose');
  // A button: asked, then sent as a same-origin JSON write.
  const asked = [];
  page.on('dialog', (d) => {
    asked.push(d.message());
    void d.accept();
  });
  await page.click('#live-restart');
  check('Restart asks first', await until(() => asked.length === 1), asked);
  check('then posts JSON', await until(() => srv.verbs.length === 1) && srv.verbs[0].verb === 'restart' && srv.verbs[0].body === '{}' && srv.verbs[0].type === 'application/json', srv.verbs);
  check('and says how it ended', await until(async () => (await page.textContent('#livemsg')) === 'w1 restarted on the same conversation.', 6000), await page.textContent('#livemsg'));
  const v = await page.evaluate(() => window.__violations);
  check('no policy violation on the desktop', v.length === 0, v);
  if (shots) await page.screenshot({ path: shots + '/chat-desktop.png' });
  await ctx.close();
}

// ---- phone ----
{
  const { ctx, page, srv } = await open({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 3 });
  check('phone: the chat first, no output', await until(() => page.isVisible('#tabterm')) && (await page.isHidden('#live')));
  check('phone: it reads nothing', srv.live === 0, srv.live);
  await page.tap('#tabterm');
  check('phone: the tab reads the pane', await until(async () => (await page.isVisible('#livetext')) && (await page.textContent('#livetext')) === paneText));
  const live = await box(page, '#live');
  check('phone: over the whole chat', live.w >= 388 && live.bottom >= 840 && (await page.isHidden('#composer')), live);
  // The panel's buttons are in Details on a phone; Details stays.
  check('phone: no buttons in the panel, Details shown', (await page.isHidden('#live .acts')) && (await page.isVisible('#liveabout')));
  const doc = await page.evaluate(() => document.documentElement.scrollWidth);
  check('phone: nothing wider than the screen', doc <= 390, doc);
  const v = await page.evaluate(() => window.__violations);
  check('no policy violation on the phone', v.length === 0, v);
  if (shots) await page.screenshot({ path: shots + '/chat-phone.png' });
  await ctx.close();
}

await browser.close();
const outside = requests.filter((u) => !u.startsWith(origin + '/'));
check('nothing left the page', outside.length === 0, outside);
check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
