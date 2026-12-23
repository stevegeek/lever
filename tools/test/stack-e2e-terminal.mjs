// The web terminal on a live stack (tools/test/lima-stack-e2e.sh runs it):
// Playwright's Chromium against the real remote proxy, broker and agent
// container. The agent's pane runs a stand-in that prints a coloured marker
// and echoes every byte it reads visibly (a control byte as ^X, a CR as
// <CR>), so what reached the pane can be read off the screen.
//
//   NODE_PATH=<dir holding playwright-core> node stack-e2e-terminal.mjs <config.json>
//
// The config names the proxy's port, the Chromium binary, the agent, the
// marker the stand-in printed, two operator logins (a: the typist, b: the
// second browser), the TLS key and certificate for the serve host, the
// operator room a delivery is posted to, and SIZE_CMD (env): a shell
// command that prints the pane's size. Each browser reaches the serve host
// through a CONNECT proxy of this script that ends TLS and adds the front's
// identity header, as Tailscale serve does, so the page's origin is the
// serve origin. Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';
import fs from 'node:fs';
import http from 'node:http';
import https from 'node:https';
import net from 'node:net';
import { execFileSync } from 'node:child_process';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const cfg = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const serveHost = cfg.serveHost;
const origin = 'https://' + serveHost;
const checks = {};
const check = (name, ok, detail) => {
  checks[name] = { ok: !!ok, detail };
};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(f, ms = 10000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await f();
    if (v || Date.now() > end) return v;
    await sleep(100);
  }
}

// front starts a TLS server for login that forwards to the proxy with the
// identity header, and a CONNECT proxy in front of it; it answers the
// CONNECT proxy's port.
async function front(login) {
  const key = fs.readFileSync(cfg.keyFile);
  const cert = fs.readFileSync(cfg.certFile);
  const tls = https.createServer({ key, cert }, (req, res) => {
    const headers = {};
    for (let i = 0; i < req.rawHeaders.length; i += 2) {
      const k = req.rawHeaders[i];
      if (k.toLowerCase() === 'tailscale-user-login') continue;
      headers[k] = req.rawHeaders[i + 1];
    }
    headers['Tailscale-User-Login'] = login;
    const up = http.request({ host: '127.0.0.1', port: cfg.port, method: req.method, path: req.url, headers }, (ur) => {
      res.writeHead(ur.statusCode, ur.headers);
      ur.pipe(res);
    });
    up.on('error', () => {
      if (!res.headersSent) res.writeHead(502);
      res.end();
    });
    req.pipe(up);
  });
  tls.on('upgrade', (req, sock, head) => {
    const up = net.connect(cfg.port, '127.0.0.1', () => {
      let s = `${req.method} ${req.url} HTTP/1.1\r\n`;
      for (let i = 0; i < req.rawHeaders.length; i += 2) {
        if (req.rawHeaders[i].toLowerCase() === 'tailscale-user-login') continue;
        s += `${req.rawHeaders[i]}: ${req.rawHeaders[i + 1]}\r\n`;
      }
      s += `Tailscale-User-Login: ${login}\r\n\r\n`;
      up.write(s);
      if (head && head.length) up.write(head);
      up.pipe(sock);
      sock.pipe(up);
    });
    up.on('error', () => sock.destroy());
    sock.on('error', () => up.destroy());
  });
  tls.on('clientError', (_, sock) => sock.destroy());
  await new Promise((r) => tls.listen(0, '127.0.0.1', r));
  const connect = http.createServer((_, res) => {
    res.writeHead(405);
    res.end();
  });
  connect.on('connect', (req, sock, head) => {
    const up = net.connect(tls.address().port, '127.0.0.1', () => {
      sock.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      if (head && head.length) up.write(head);
      up.pipe(sock);
      sock.pipe(up);
    });
    up.on('error', () => sock.destroy());
    sock.on('error', () => up.destroy());
  });
  await new Promise((r) => connect.listen(0, '127.0.0.1', r));
  return { port: connect.address().port, close: () => { tls.close(); connect.close(); } };
}

// post posts text in room as login, straight to the proxy.
function post(login, room, text) {
  return new Promise((resolve) => {
    const body = JSON.stringify({ text, key: 'term-' + Date.now() + '-' + Math.random().toString(36).slice(2) });
    const req = http.request({
      host: '127.0.0.1', port: cfg.port, method: 'POST', path: `/lever/api/rooms/${room}/messages`,
      headers: { Host: `127.0.0.1:${cfg.port}`, 'Tailscale-User-Login': login, Origin: origin, 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(body) },
    }, (res) => {
      let b = '';
      res.on('data', (c) => (b += c));
      res.on('end', () => resolve({ status: res.statusCode, body: b }));
    });
    req.on('error', (e) => resolve({ status: 0, body: String(e) }));
    req.end(body);
  });
}

const paneSize = () => {
  try {
    return execFileSync('bash', ['-c', process.env.SIZE_CMD], { encoding: 'utf8', timeout: 60000 }).trim();
  } catch (e) {
    return 'error';
  }
};

const errors = [];
const fronts = [];
const browsers = [];

async function open(login, ctxOpts, path = `/lever/terminal/${cfg.agent}`) {
  const f = await front(login);
  fronts.push(f);
  const browser = await chromium.launch({ executablePath: cfg.chrome, headless: true, proxy: { server: `http://127.0.0.1:${f.port}` } });
  browsers.push(browser);
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, ...ctxOpts });
  await ctx.addInitScript(() => {
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__violations.push(e.effectiveDirective + ' ' + e.blockedURI);
    });
  });
  const page = await ctx.newPage();
  page.on('pageerror', (e) => errors.push(login + ': ' + e.message));
  const resp = await page.goto(origin + path);
  return { browser, ctx, page, resp };
}

const status = (page) => page.textContent('#status');
const screen = (page) => page.evaluate(() => {
  const r = document.querySelector('.xterm-rows');
  return r ? [...r.children].map((x) => x.textContent).join('\n') : '';
});
const live = (page) => until(async () => (await status(page)) === 'Watching, live', 30000);
const typing = (page) => until(async () => (await status(page)) === 'Typing', 15000);
const shows = (page, s, ms = 15000) => until(async () => (await screen(page)).includes(s), ms);

const tag = cfg.tag;
try {
  // ---- the typist's browser (login a), a desktop ----
  const size0 = paneSize();
  const A = await open(cfg.logins.a, { viewport: { width: 1280, height: 800 } });
  const csp = A.resp.headers()['content-security-policy'] || '';
  check('the terminal document is served (200) with its own policy', A.resp.status() === 200 && csp.includes("default-src 'none'") &&
    csp.includes("style-src " + serveHost + "/lever/ 'unsafe-inline'") && csp.includes('wss://' + serveHost) && csp.includes('script-src ' + serveHost + '/lever/base.js ' + serveHost + '/lever/terminal.js ' + serveHost + '/lever/vendor/xterm/xterm.js;'),
  { status: A.resp.status(), csp });
  check('it opens in Watch (Watching, live)', await live(A.page), await status(A.page));
  check('Watch shows the pane (the stand-in\'s marker)', await shows(A.page, cfg.mark), (await screen(A.page)).slice(0, 300));
  const colours = await A.page.evaluate((mark) => {
    const spans = [...document.querySelectorAll('.xterm-rows span')];
    const m = spans.find((x) => x.textContent.includes(mark));
    const p = spans.find((x) => x.textContent.includes('plain-tail'));
    return { mark: m ? getComputedStyle(m).color : '', plain: p ? getComputedStyle(p).color : '' };
  }, cfg.mark);
  check('in colour (the marker is drawn in another colour than plain text)', colours.mark !== '' && colours.plain !== '' && colours.mark !== colours.plain, colours);
  // A key typed in Watch reaches nothing.
  await A.page.click('#term');
  await A.page.keyboard.type('w4tch' + tag);
  await sleep(2500);
  check('a key typed before Start typing changes nothing in the pane', !(await screen(A.page)).includes('w4tch' + tag), '');
  await sleep(800);
  await A.page.click('#type');
  check('Start typing takes the keyboard', await typing(A.page), await status(A.page));
  await A.page.keyboard.type('typed' + tag);
  await A.page.keyboard.press('Enter');
  check('a typed marker and an Enter are in the pane', await shows(A.page, 'typed' + tag + '<CR>'), (await screen(A.page)).slice(-400));
  // Ctrl-B with Pass tmux keys off is dropped; on, tmux reads it as its
  // prefix, and a second one (send-prefix) reaches the pane.
  await A.page.keyboard.press('Control+b');
  await A.page.keyboard.press('Control+b');
  await A.page.keyboard.type('ctlboff' + tag);
  const offOK = await shows(A.page, 'ctlboff' + tag);
  const sOff = await screen(A.page);
  check('Ctrl-B does nothing while Pass tmux keys is off', offOK && !sOff.includes('^Bctlboff' + tag) && !sOff.includes('^B^Bctlboff' + tag), sOff.slice(-300));
  await A.page.click('#tmuxkeys');
  await sleep(1000);
  await A.page.click('#term');
  await A.page.keyboard.press('Control+b');
  await A.page.keyboard.press('Control+b');
  await A.page.keyboard.type('ctlbon' + tag);
  check('with Pass tmux keys on, Ctrl-B reaches tmux and the pane', await shows(A.page, '^Bctlbon' + tag), (await screen(A.page)).slice(-300));
  await A.page.click('#tmuxkeys');
  await sleep(500);
  await A.page.click('#term');
  // Enter ~ . is no ssh escape: there is no terminal on the host.
  await A.page.keyboard.press('Enter');
  await A.page.keyboard.type('~.');
  await A.page.keyboard.type('tilde' + tag);
  await sleep(1500);
  check('Enter ~ . leaves the session up, and the text is in the pane', (await shows(A.page, '~.tilde' + tag)) && (await screen(A.page)).includes('<CR>\n~.tilde' + tag) && (await status(A.page)) === 'Typing', (await screen(A.page)).slice(-300));
  // A delivery sent while the keyboard is held waits for the release.
  const d = await post(cfg.logins.b, cfg.room, cfg.delivery);
  await sleep(10000);
  const held = await screen(A.page);
  check('a delivery sent during typing is posted (' + d.status + ') and does not reach the pane while the keyboard is held', d.status === 201 && !held.includes(cfg.delivery), held.slice(-300));
  // ---- a second browser (login b): its Start typing is refused ----
  const B = await open(cfg.logins.b, { viewport: { width: 1280, height: 800 } });
  check('second browser: Watching, live', await live(B.page), await status(B.page));
  await sleep(800);
  await B.page.click('#type');
  const refused = await until(async () => ((await B.page.textContent('#note')) || '').includes(cfg.holder), 10000);
  check('a second browser\'s Start typing is refused and names the holder (' + cfg.holder + ')', refused && (await status(B.page)) !== 'Typing',
    { note: await B.page.textContent('#note'), status: await status(B.page) });
  const vB = await B.page.evaluate(() => window.__violations);
  await B.browser.close();
  // Release: the delivery arrives.
  await A.page.click('#type');
  await until(async () => (await status(A.page)) === 'Watching, live', 10000);
  check('after the release the delivery arrives', await shows(A.page, cfg.delivery, 60000), (await screen(A.page)).slice(-300));
  const vA = await A.page.evaluate(() => window.__violations);
  await A.ctx.close();
  // ---- a phone (touch emulation), login a ----
  const P = await A.browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 3 });
  await P.addInitScript(() => {
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(e.effectiveDirective + ' ' + e.blockedURI));
  });
  const pp = await P.newPage();
  pp.on('pageerror', (e) => errors.push('phone: ' + e.message));
  await pp.goto(`${origin}/lever/terminal/${cfg.agent}`);
  check('phone: Watching, live', await live(pp), await status(pp));
  const size1 = paneSize();
  await sleep(800);
  await pp.tap('#type');
  check('phone: typing', await typing(pp), await status(pp));
  check('phone: the key bar shows', await pp.isVisible('#keys'));
  await pp.tap('[data-key="esc"]');
  await pp.tap('[data-key="cc"]');
  await pp.keyboard.insertText('keybar' + tag);
  check('phone: Esc and Ctrl-C from the key bar arrive', await shows(pp, '^[^Ckeybar' + tag), (await screen(pp)).slice(-300));
  const size2 = paneSize();
  check('the pane\'s size is the same before and after a phone-sized client attaches', size0 !== 'error' && size0 === size1 && size1 === size2, { size0, size1, size2 });
  await pp.tap('#type');
  await sleep(1000);
  const vP = await pp.evaluate(() => window.__violations);
  check('no policy violation (desktop, second browser, phone)', vA.length === 0 && vB.length === 0 && vP.length === 0, { vA, vB, vP });
  await P.close();
  // ---- the chat page: the Terminal tab's live panel, and Stop asks first ----
  const C = await open(cfg.logins.b, { viewport: { width: 1440, height: 900 } }, `/lever/chat#room=${cfg.workerRoom}`);
  check('chat page: the chat opens with no live panel', await until(() => C.page.isVisible('#tabterm'), 30000) && await C.page.isHidden('#live'));
  await C.page.click('#tabterm');
  check('chat page: the Terminal tab shows it in place of the chat', await until(() => C.page.isVisible('#livetext'), 15000) && await C.page.isHidden('#composer'));
  check('chat page: the live panel shows worker', await until(async () => (await C.page.inputValue('#liveagent').catch(() => '')) === 'worker', 30000),
    await C.page.inputValue('#liveagent').catch(() => ''));
  check('chat page: it shows the pane as text', await until(async () => ((await C.page.textContent('#livetext')) || '').trim() !== '', 30000));
  const asked = [];
  C.page.on('dialog', (d) => {
    asked.push(d.message());
    void d.dismiss();
  });
  await until(() => C.page.isVisible('#live-stop'), 15000);
  await C.page.click('#live-stop');
  check('chat page: Stop asks first, and says the conversation ends', await until(() => asked.length === 1) && asked[0].includes("Stop ends worker's conversation"), asked);
  const vC = await C.page.evaluate(() => window.__violations);
  check('chat page: no policy violation', vC.length === 0, vC);
  await C.browser.close();
} catch (e) {
  check('the run finished', false, String(e && e.stack || e));
}
for (const b of browsers) await b.close().catch(() => {});
for (const f of fronts) f.close();
check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
