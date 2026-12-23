// The terminal document in Playwright's Chromium (TestTerminalPageInChromium
// runs it; test support only, not embedded). The page is lever's own, served
// by the real gate with its real policy; the ticket route and the WebSocket
// are scripted here (package 9's server is not built yet).
//
//   NODE_PATH=<dir holding playwright-core> node terminal.browser.mjs <base URL> <chrome binary> [screenshot dir]
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const [base, chrome, shots] = process.argv.slice(2);
const origin = new URL(base).origin;
const host = new URL(base).host;
const ticket = 'tKt_' + 'a'.repeat(39);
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

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const requests = [];
const popups = [];
const errors = [];

// open loads the terminal for w1 in a new context and scripts its server.
// The fake server answers take with the keyboard and release with Watch.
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
  page.on('popup', (p) => popups.push(p.url()));
  page.on('pageerror', (e) => errors.push(e.message));
  const srv = { tickets: 0, sockets: [], fromPage: [] };
  await page.route(`${origin}/lever/api/agents/w1/terminal`, async (route) => {
    const req = route.request();
    srv.tickets++;
    srv.lastTicketRequest = { method: req.method(), body: req.postData(), headers: await req.allHeaders() };
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ ticket, cols: 100, rows: 30 }) });
  });
  await page.routeWebSocket(`wss://${host}/lever/api/agents/w1/terminal/ws`, (ws) => {
    const s = { ws, msgs: [] };
    srv.sockets.push(s);
    ws.onMessage((m) => {
      s.msgs.push(m);
      srv.fromPage.push(m);
      if (typeof m === 'string') {
        const c = JSON.parse(m);
        if (c.type === 'take') ws.send(JSON.stringify({ type: 'state', cols: 100, rows: 30, you: true, typist: 'op@x', watchers: ['op@x'] }));
        if (c.type === 'release') ws.send(JSON.stringify({ type: 'state', cols: 100, rows: 30, you: false, typist: '', watchers: ['op@x'] }));
      }
    });
    ws.send(JSON.stringify({ type: 'state', cols: 100, rows: 30, you: false, typist: '', watchers: ['op@x'] }));
    ws.send(Buffer.from('\x1b[31mRED\x1b[0m \x1b[38;2;10;200;30mGREEN\x1b[0m hello from the pane\r\n'));
    ws.send(Buffer.from('\x1b]8;;https://example.com/evil\x07CLICKME\x1b]8;;\x07\r\n\x1b]0;PWNED\x07'));
  });
  const resp = await page.goto(`${base}/lever/terminal/w1`);
  return { ctx, page, srv, resp };
}

const status = (page) => page.textContent('#status');
const bytesFrom = (srv) => srv.fromPage.filter((m) => typeof m !== 'string').map((m) => Buffer.from(m).toString('latin1'));
const controlsFrom = (srv) => srv.fromPage.filter((m) => typeof m === 'string').map((m) => JSON.parse(m).type);

// ---- desktop ----
{
  const { ctx, page, srv, resp } = await open({ viewport: { width: 1280, height: 800 } });
  const csp = resp.headers()['content-security-policy'] || '';
  check('the document is served with the terminal policy', csp.includes("style-src " + host + "/lever/ 'unsafe-inline'") && csp.includes('connect-src \'self\' wss://' + host) && csp.includes("script-src " + host + "/lever/base.js " + host + "/lever/terminal.js " + host + "/lever/vendor/xterm/xterm.js;"), csp);
  check('Watch, live after the socket opens', await until(async () => (await status(page)) === 'Watching, live'), await status(page));
  check('the ticket POST is a same-origin JSON write', srv.lastTicketRequest && srv.lastTicketRequest.method === 'POST' && srv.lastTicketRequest.body === '{}' &&
    srv.lastTicketRequest.headers.origin === origin, srv.lastTicketRequest && { method: srv.lastTicketRequest.method, origin: srv.lastTicketRequest.headers.origin });
  const screen = () => page.evaluate(() => document.querySelector('.xterm-rows').textContent);
  check('the pane draws', await until(async () => (await screen()).includes('hello from the pane')), (await screen()).slice(0, 80));
  const red = await page.evaluate(() => {
    const s = [...document.querySelectorAll('.xterm-rows span')].find((x) => x.textContent === 'RED');
    return s ? getComputedStyle(s).color : '';
  });
  check('colour draws (style-src unsafe-inline)', red !== '' && red !== 'rgb(255, 255, 255)', red);
  check('the title change is ignored', (await page.title()) === 'w1 · terminal', await page.title());
  check('the size is the pane\'s', (await page.textContent('#s-size')) === '100 × 30', await page.textContent('#s-size'));
  // Click the printed link: nothing opens.
  const link = await page.evaluate(() => {
    const s = [...document.querySelectorAll('.xterm-rows span, .xterm-rows div')].find((x) => x.textContent.startsWith('CLICKME'));
    if (!s) return null;
    const r = s.getBoundingClientRect();
    return { x: r.left + 5, y: r.top + r.height / 2 };
  });
  if (link) await page.mouse.click(link.x, link.y);
  await sleep(200);
  check('a printed link opens nothing', link && popups.length === 0 && page.url() === `${base}/lever/terminal/w1`, { link, popups });
  // In Watch, typing sends nothing.
  await page.click('#term');
  await page.keyboard.type('ls');
  await sleep(100);
  check('Watch sends no key', bytesFrom(srv).length === 0, bytesFrom(srv));
  // Start typing (past the guard after the page loads), then type.
  await sleep(800);
  await page.click('#type');
  check('Start typing takes the keyboard', await until(async () => (await status(page)) === 'Typing'), controlsFrom(srv));
  await page.keyboard.type('hi');
  await page.keyboard.press('Enter');
  await page.keyboard.press('ArrowUp');
  await until(() => bytesFrom(srv).join('').includes('\x1b[A'), 2000);
  const typed = bytesFrom(srv).join('').replace(/\x1b\[\?1;2c|\x1b\[\d+;\d+R|\x1b\]1[01];[^\x1b]*\x1b\\/g, '');
  check('typing sends the keys', typed === 'hi\r\x1b[A', JSON.stringify(bytesFrom(srv)));
  check('no key bar on a desktop', await page.isHidden('#keys'));
  check('real keys send one active, xterm.js\'s answers none', controlsFrom(srv).filter((c) => c === 'active').length === 1, controlsFrom(srv));
  // A paste in bracketed mode: its ESC goes, so it cannot end the bracket.
  srv.sockets[0].ws.send(Buffer.from('\x1b[?2004h'));
  await sleep(100);
  const pasteFrom = bytesFrom(srv).length;
  const handled = await page.evaluate(() => {
    const dt = new DataTransfer();
    dt.setData('text/plain', 'ls\x1b[201~\x03echo pwned\r');
    const e = new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true });
    document.querySelector('#term textarea').dispatchEvent(e);
    return e.defaultPrevented;
  });
  await until(() => bytesFrom(srv).slice(pasteFrom).join('').includes('\x1b[201~'), 2000);
  const pasted = bytesFrom(srv).slice(pasteFrom).join('');
  check('a paste is cleaned and bracketed by xterm.js', handled && pasted === '\x1b[200~ls[201~echo pwned\r\x1b[201~', JSON.stringify(pasted));
  srv.sockets[0].ws.send(Buffer.from('\x1b[?2004l'));
  // While typing, window reports and the clipboard query get no answer, and
  // OSC 52 set reaches no clipboard (xterm.js has none without its addon).
  const before = bytesFrom(srv).length;
  srv.sockets[0].ws.send(Buffer.from('\x1b[14t\x1b[16t\x1b[18t\x1b[19t\x1b[20t\x1b[21t\x1b[13t\x1b[11t\x1b]52;c;SGVsbG8=\x07\x1b]52;c;?\x07'));
  await sleep(300);
  check('window reports and OSC 52 get no answer while typing', bytesFrom(srv).length === before, JSON.stringify(bytesFrom(srv).slice(before)));
  await page.click('#type');
  check('Watch gives the keyboard back', await until(async () => (await status(page)) === 'Watching, live') && controlsFrom(srv).includes('release'),
    await page.textContent('#note'));
  // A resized close opens a new session, in Watch.
  srv.sockets[0].ws.close({ code: 1000, reason: 'resized' });
  check('a resized session reopens in Watch', await until(() => srv.sockets.length === 2 && srv.tickets === 2) &&
    (await until(async () => (await status(page)) === 'Watching, live')), { sockets: srv.sockets.length, tickets: srv.tickets });
  check('the new session asked for nothing', srv.sockets[1] && srv.sockets[1].msgs.length === 0, srv.sockets[1] && srv.sockets[1].msgs);
  const v = await page.evaluate(() => window.__violations);
  check('no policy violation on the desktop', v.length === 0, v);
  if (shots) await page.screenshot({ path: shots + '/desktop.png' });
  // The control: the detector sees a request the policy refuses.
  await page.evaluate(() => fetch('https://example.invalid/x').catch(() => {}));
  check('the policy is live (a request to another host is refused)', await until(() => page.evaluate(() => window.__violations.some((x) => x.startsWith('connect-src')))),
    await page.evaluate(() => window.__violations));
  await ctx.close();
}

// ---- phone ----
{
  const { ctx, page, srv } = await open({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 3 });
  check('phone: Watch, live', await until(async () => (await status(page)) === 'Watching, live'), await status(page));
  check('phone: no key bar in Watch', await page.isHidden('#keys'));
  await sleep(800);
  await page.tap('#type');
  check('phone: typing', await until(async () => (await status(page)) === 'Typing'));
  check('phone: the key bar shows', await page.isVisible('#keys'));
  await page.tap('[data-key="ctrl"]');
  await page.keyboard.insertText('c');
  await page.tap('[data-key="up"]');
  await page.tap('[data-key="stab"]');
  await page.tap('[data-key="esc"]');
  await page.tap('[data-key="cc"]');
  await page.tap('[data-key="enter"]');
  await page.keyboard.insertText('ok');
  await until(() => bytesFrom(srv).join('').endsWith('ok'), 2000);
  const sent = bytesFrom(srv).join('').replace(/\x1b\[\?1;2c|\x1b\[\d+;\d+R|\x1b\]1[01];[^\x1b]*\x1b\\/g, '');
  check('phone: sticky Ctrl, the bar and the soft keyboard type', sent === '\x03\x1b[A\x1b[Z\x1b\x03\rok', JSON.stringify(sent));
  await page.tap('[data-key="tmux"]');
  await until(() => srv.fromPage.some((m) => typeof m === 'string' && m === '{"type":"tmux-keys","on":true}'), 2000);
  check('phone: the key bar passes tmux keys', srv.fromPage.includes('{"type":"tmux-keys","on":true}') &&
    (await page.getAttribute('[data-key="tmux"]', 'aria-pressed')) === 'true', controlsFrom(srv));
  const fit = await page.evaluate(() => {
    const s = document.querySelector('.xterm-screen').getBoundingClientRect();
    const t = document.getElementById('term').getBoundingClientRect();
    return { screen: [s.width, s.height], term: [t.width, t.height], doc: document.documentElement.scrollWidth };
  });
  check('phone: the whole pane fits the screen', fit.screen[0] <= fit.term[0] && fit.screen[1] <= fit.term[1] && fit.doc <= 390, fit);
  const v = await page.evaluate(() => window.__violations);
  check('no policy violation on the phone', v.length === 0, v);
  if (shots) await page.screenshot({ path: shots + '/phone.png' });
  await ctx.close();
}

await browser.close();
// The control's refused request is the only one to another host.
const outside = requests.filter((u) => u !== 'https://example.invalid/x').filter((u) => !u.startsWith(origin + '/') && !u.startsWith(`wss://${host}/`));
check('nothing left the page', outside.length === 0, outside);
check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
