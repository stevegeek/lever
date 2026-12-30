// The chat and terminal pages under a front's path prefix, in Playwright's
// Chromium (TestPagesUnderAPrefixInChromium runs it; test support only, not
// embedded). The pages are lever's own, served by the real gate with its
// real policy behind a front that strips whatever stands before /lever/ and
// names it in X-Forwarded-Prefix (not for /s/bare, and wrongly for /s/wrong);
// the API is scripted here, under one prefix only.
//
//   NODE_PATH=<dir holding playwright-core> node prefix.browser.mjs <base URL> <chrome binary>
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const [base, chrome] = process.argv.slice(2);
const { origin, host } = new URL(base);
const AT = '/s/one';
const checks = {};
const check = (name, ok, detail) => {
  checks[name] = { ok: !!ok, detail };
};
async function until(f, ms = 5000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await f();
    if (v || Date.now() > end) return v;
    await new Promise((r) => setTimeout(r, 25));
  }
}

const ROOM = '11111111-2222-4333-8444-555555555555.r' + '0'.repeat(31) + '1';
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, terminal: false, agents: [
  { name: 'w1', role: 'worker', label: '', access: 'message', state: 'running', activity: 'idle' },
] };
const rooms = { rooms: [{ id: ROOM, name: 'direct', shape: 'direct', canPost: true,
  members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }] }] };

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1200, height: 800 } });
await ctx.addInitScript(() => {
  window.__violations = [];
  document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(`${e.effectiveDirective} ${e.blockedURI}`));
});
const urls = [];
ctx.on('request', (r) => urls.push(r.url()));
const sockets = [];
await ctx.routeWebSocket(/.*/, (ws) => {
  sockets.push(ws.url());
  ws.send(JSON.stringify({ type: 'state', cols: 100, rows: 30, you: false, typist: '', watchers: ['op@x'] }));
});
await ctx.route(`${origin}${AT}/lever/api/**`, (route) => {
  const path = new URL(route.request().url()).pathname.slice(AT.length);
  const json = (body) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  if (path === '/lever/api/agents') return json(agents);
  if (path === '/lever/api/rooms') return json(rooms);
  if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
  if (path === '/lever/api/agents/w1/terminal') return json({ ticket: 'T'.repeat(43), cols: 100, rows: 30 });
  return json({ messages: [], more: false });
});
const errors = [];
const page = await ctx.newPage();
page.on('pageerror', (e) => errors.push(e.message));
const violations = () => page.evaluate(() => window.__violations);
const allUnder = () => urls.filter((u) => !u.startsWith(`${origin}${AT}/`));

// ---- the chat page ----
await page.goto(`${base}${AT}/`);
const doc = await ctx.request.get(`${base}${AT}/lever/chat`);
const csp = doc.headers()['content-security-policy'];
check('the policy names this prefix\'s files and nothing wider', ['style-src', 'img-src', 'manifest-src'].every((d) => csp.includes(`${d} ${host}${AT}/lever/;`)) &&
  csp.includes(`script-src ${['agentpanel', 'attach', 'base', 'chat', 'chatcore', 'farview', 'fileview', 'roomadmin', 'sidecol'].map((f) => `${host}${AT}/lever/${f}.js`).join(' ')};`) && !csp.includes('nonce'), csp);
check('/ leads to the chat page under the prefix', page.url() === `${origin}${AT}/lever/chat`, page.url());
check('the page starts and lists its room', await until(async () => (await page.textContent('#direct')).includes('w1')));
check('its stylesheet applies', await page.evaluate(() => [...document.styleSheets].some((s) => s.href.endsWith('/s/one/lever/chat.css') && s.cssRules.length > 10)));
await page.click('#direct button');
check('a room opens', await until(async () => (await page.textContent('#room')) === 'w1'));
await page.click('#tabterm');
check('the terminal link', await until(async () => (await page.getAttribute('#liveterm', 'href')) === `${AT}/lever/terminal/w1`));
const cdp = await ctx.newCDPSession(page);
const man = await cdp.send('Page.getAppManifest');
check('the manifest is read, and the app is this prefix\'s', man.url === `${origin}${AT}/lever/manifest.webmanifest` && man.errors.length === 0 &&
  man.manifest && man.manifest.startUrl === `${origin}${AT}/lever/chat` && man.manifest.scope === `${origin}${AT}/lever/`, man);
check('the chat page has no policy violation', (await violations()).length === 0, await violations());
check('every request stays under the prefix', allUnder().length === 0, allUnder());
// The policy admits no script but the document's own: not another path of
// the origin, not even lever's own file asked for by anything else.
const other = await page.evaluate((u) => import(u).then(() => 'loaded', () => 'refused'), `${origin}/s/two/lever/base.js`);
check('a script of another prefix is refused by the policy', other === 'refused' && (await violations()).some((v) => v.startsWith('script-src') && v.includes('/s/two/')), await violations());

await page.evaluate((u) => new Promise((done) => {
  const img = new Image();
  img.onload = img.onerror = done;
  img.src = u;
}), `${origin}/s/two/lever/icon-192.png`);
check('so is an image of another prefix', (await violations()).some((v) => v.startsWith('img-src') && v.includes('/s/two/')), await violations());

// ---- a stable link and the terminal ----
urls.length = 0;
await page.goto(`${base}${AT}/lever/go/nobody/chat`);
check('a stable link\'s page is styled and leads back', (await page.evaluate(() => document.styleSheets.length === 1 && document.styleSheets[0].cssRules.length > 10)) &&
  (await page.evaluate(() => document.querySelector('a').href)) === `${origin}${AT}/lever/chat`);
await page.goto(`${base}${AT}/lever/go/w1/chat`);
check('a stable link opens the chat', page.url().startsWith(`${origin}${AT}/lever/chat`), page.url());
await page.goto(`${base}${AT}/lever/terminal/w1`);
check('the terminal opens', await until(async () => (await page.textContent('#status')) === 'Watching, live'), await page.textContent('#status'));
check('its socket is under the prefix', sockets.length === 1 && sockets[0] === `wss://${host}${AT}/lever/api/agents/w1/terminal/ws`, sockets);
check('both its stylesheets apply', await page.evaluate(() => [...document.styleSheets].filter((s) => s.href && s.cssRules.length > 0).length === 2));
check('the way back', (await page.getAttribute('#back', 'href')) === `${AT}/lever/chat#agent=w1`);
check('the terminal page has no policy violation', (await violations()).length === 0, await violations());
check('every request of these stays under the prefix', allUnder().length === 0, allUnder());

// ---- a front that sends no header, or another prefix ----
const shownText = () => page.evaluate(() => document.body.innerText.trim());
const FIXED = /^This page cannot load its files at this address\.[^\n]*$/;
for (const at of ['/s/bare', '/s/wrong']) {
  for (const doc of ['chat', 'terminal/w1']) {
    urls.length = 0;
    await page.goto(`${base}${at}/lever/${doc}`);
    await page.waitForTimeout(300);
    const text = await shownText();
    check(`${at}, ${doc}: one fixed line, no script and no request to the API`, FIXED.test(text) && (await violations()).some((v) => v.startsWith('script-src')) &&
      urls.every((u) => u.startsWith(`${origin}${at}/lever/`) && !u.includes('/lever/api/')) && sockets.length === 1, { text, urls: [...urls] });
  }
}

// ---- an address the front takes for its prefix and the page does not ----
urls.length = 0;
await page.goto(`${base}/s/%6Fne/lever/chat`);
check('an escaped prefix: the page says so', await until(async () => (await page.textContent('#listnote')).startsWith('This address is not one Lever can use')), await shownText());
const asked = urls.length;
await page.waitForTimeout(6000); // the list's retry is 5 s
check('and asks nothing, then or later', urls.length === asked && urls.every((u) => !u.includes('/lever/api/')), [...urls]);

// ---- crafted addresses: the front sends what it stripped, lever refuses ----
for (const p of ['//evil.test/lever/chat', '/%2F%2Fevil.test/lever/chat', '//evil.test/lever/terminal/w1', '/s/%2e%2e//evil.test/lever/chat']) {
  urls.length = 0;
  const resp = await page.goto(base + p);
  await page.waitForTimeout(300);
  check(`${p}: refused, and nothing else is asked for`, resp.status() === 400 && (await shownText()) === 'bad X-Forwarded-Prefix' &&
    urls.every((u) => u.startsWith(origin + '/') && !u.includes('/lever/') || u === resp.url()), [...urls]);
}

await browser.close();
check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, failed: failed.map(([n]) => n), checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
