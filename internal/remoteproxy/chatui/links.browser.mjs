// The chat page's web addresses in Playwright's Chromium (TestChatLinksInChromium
// runs it; test support only, not embedded): an address in a message is a link
// that opens only through the "leaves Lever" dialog; Cancel opens nothing;
// Open goes to a new tab with no opener; javascript:, mailto: and ftp: stay
// text; an international host is shown in its ASCII form; the text is never
// markup. An agent of another instance in a shared room's member list has
// links to its chat and terminal on that instance's own page when this
// instance pins it with an address (the agent list's peers), through the
// same dialog; a top-level tab with no Origin and no Referer; an unpinned or
// unverified member has none. The page is lever's own, served by the real gate with its real
// policy; the API is scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node links.browser.mjs <base URL> <chrome binary> [screenshot dir]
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
const LAB = '22222222-3333-4444-8555-666666666666';
const FAR = '33333333-3333-4444-8555-666666666666';
const PEER = 'https://lab.example.com:8445';
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, agents: [
  { name: 'w1', role: 'worker', label: '', access: 'message', state: 'running', activity: 'idle' },
], peers: [{ instance: LAB, name: 'lab', url: PEER }] };
const JOINT = '11111111-2222-4333-8444-555555555555.r' + '0'.repeat(31) + '2';
const rooms = { rooms: [{ id: ROOM, name: 'direct', shape: 'direct', canPost: true,
  members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }] },
{ id: JOINT, name: 'joint', shape: 'group', source: 'hub', shared: true, canPost: true,
  members: [{ kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }, { kind: 'agent', name: 'w9', instance: LAB, instanceName: 'Lab <b>' },
    { kind: 'agent', name: 'x1', instance: FAR, instanceName: 'Far' }, { kind: 'agent', name: 'u1', instance: LAB, instanceName: 'Lab', unverified: true }] }] };
const text = 'read https://example.com/a?b=1, then javascript:alert(1) or mailto:a@b.example or ftp://x.example/f ' +
  'and https://аpple.com/x and https://user:pw@evil.test/p and <b>not markup</b>';
const msgs = [{ id: 'm1', seq: 1, kind: 'msg', fromKind: 'agent', from: 'w1', text, time: new Date().toISOString() },
  { id: 'm2', seq: 2, kind: 'msg', fromKind: 'remote', from: 'planner', instance: 'acme', text: 'from far: https://example.org/z', time: new Date().toISOString() }];

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const errors = [];
const external = [];

const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1200, height: 800 } });
const externalHeaders = [];
await ctx.route((url) => url.origin !== origin, (route) => {
  external.push(route.request().url());
  externalHeaders.push(route.request().headers());
  return route.fulfill({ status: 200, contentType: 'text/plain', body: 'external' });
});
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
  if (path.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
  return json({ error: 'unexpected' }, 404);
});
await page.goto(`${base}/lever/chat#room=${ROOM}`);

const links = () => page.$$eval('#list a.extlink', (as) => as.map((a) => ({ text: a.textContent, href: a.getAttribute('href'), ext: a.getAttribute('data-ext') })));
const got = await until(async () => ((await links()).length >= 4 ? await links() : null));
check('the addresses are links', got && got.length === 4, got);
check('only http(s) addresses: javascript:, mailto: and ftp: stay text',
  got && !got.some((l) => /^(javascript|mailto|ftp):/i.test(l.text)) && (await page.textContent('#list')).includes('javascript:alert(1)'));
check('a link\'s own href is not the address', got && got.every((l) => l.href === '#'), got);
check('the text is never markup', (await page.$$eval('#list .body b', (b) => b.length)) === 0 && (await page.textContent('#list')).includes('<b>not markup</b>'));
check('another instance\'s message gets links too', got && got.some((l) => l.text === 'https://example.org/z'));

// Cancel opens nothing.
await page.click('#list a.extlink >> nth=0', { button: 'middle' });
check('a middle click opens the dialog, not a tab', (await until(() => page.evaluate(() => document.getElementById('extlink').open))) && ctx.pages().length === 1);
await page.keyboard.press('Escape');
check('Escape clears the dialog\'s link', await until(async () => (await page.getAttribute('#extopen', 'href')) === null));
await page.focus('#list a.extlink >> nth=0');
await page.keyboard.press('Enter');
check('Enter on a focused link opens it', await until(() => page.evaluate(() => document.getElementById('extlink').open)));
await page.click('#extcancel');
await page.click('#list a.extlink >> nth=0', { modifiers: ['Control'] });
check('Ctrl+click opens the dialog, not a tab', (await until(() => page.evaluate(() => document.getElementById('extlink').open))) && ctx.pages().length === 1);
await page.click('#extcancel');

await page.click('#list a.extlink >> nth=0');
check('a click opens the dialog', await until(() => page.evaluate(() => document.getElementById('extlink').open)));
check('it names the exact address', (await page.textContent('#extaddr')) === 'https://example.com/a?b=1', await page.textContent('#extaddr'));
check('it says it leaves Lever', (await page.textContent('#exttitle')).includes('leaves Lever'));
check('a plain address has no warning note', await page.isHidden('#extnote'));
if (shots) await page.screenshot({ path: shots + '/extlink.png' });
await page.click('#extcancel');
check('Cancel closes it', await until(() => page.evaluate(() => !document.getElementById('extlink').open)));
check('and opens nothing', ctx.pages().length === 1 && external.length === 0, { pages: ctx.pages().length, external: external.slice() });

// An international host is shown in its ASCII form, with a note.
await page.click('#list a.extlink >> nth=1');
check('the lookalike host is shown in its ASCII form', await until(async () => (await page.textContent('#extaddr')) === 'https://xn--pple-43d.com/x'), await page.textContent('#extaddr'));
check('with a note', (await page.isVisible('#extnote')) && (await page.textContent('#extnote')).includes('outside a to z'));
await page.keyboard.press('Escape');
check('Escape closes it and opens nothing', await until(() => page.evaluate(() => !document.getElementById('extlink').open)) && ctx.pages().length === 1);

// Credentials are shown, not hidden.
await page.click('#list a.extlink >> nth=2');
check('an address with credentials shows them and says so', await until(async () => (await page.textContent('#extaddr')) === 'https://user:pw@evil.test/p') && (await page.textContent('#extnote')).includes('user name or password'));
await page.click('#extcancel');

// Open goes to a new tab, with no opener.
await page.click('#list a.extlink >> nth=0');
await until(() => page.evaluate(() => document.getElementById('extlink').open));
check('Open is a link with no opener', (await page.getAttribute('#extopen', 'rel')) === 'noopener noreferrer' && (await page.getAttribute('#extopen', 'target')) === '_blank' && (await page.getAttribute('#extopen', 'href')) === 'https://example.com/a?b=1');
const [popup] = await Promise.all([page.waitForEvent('popup'), page.click('#extopen')]);
await popup.waitForLoadState().catch(() => {});
check('Open goes to a new tab at that address', popup.url() === 'https://example.com/a?b=1', popup.url());
check('with no opener', (await popup.evaluate(() => window.opener)) === null);
check('the dialog closed, and its link has no address left', (await page.evaluate(() => !document.getElementById('extlink').open)) && (await page.getAttribute('#extopen', 'href')) === null);
await popup.close();

// Another instance's agent in a shared room's member list.
await page.goto(`${base}/lever/chat#room=${JOINT}`);
await page.reload(); // a change of the hash alone loads nothing
await page.click('#members .mrow:has-text("w9")').catch(() => {});
const peerLinks = () => page.$$eval('#members .macts a.peerlink', (as) => as.map((a) => ({ text: a.textContent, href: a.getAttribute('href'), ext: a.getAttribute('data-ext') })));
const pl = await until(async () => ((await peerLinks()).length >= 2 ? await peerLinks() : null));
check('a pinned instance\'s agent has Open and Terminal links to its own page', pl && pl.length === 2 &&
  pl[0].ext === `${PEER}/lever/go/w9/chat` && pl[1].ext === `${PEER}/lever/go/w9/terminal` && pl.every((l) => l.href === '#'), pl);
const pinned = await page.$$eval('#members .mrow', (rs) => rs.findIndex((r) => r.textContent.includes('w9')));
await page.click('#members button.mrow:not([aria-expanded="true"]) >> nth=-1');
check('an unpinned instance\'s agent has a note, no link', (await page.$$eval('#members .peernote', (n) => n.map((x) => x.textContent))).join() === 'no address configured for this instance');
await page.click(`#members .mrow >> nth=${pinned}`);
check('the instance\'s own name is text, never a link', (await page.$$eval('#members b', (b) => b.length)) === 0);
const before = external.length;
await page.click('#members .macts a.peerlink >> nth=1', { button: 'middle' });
check('a middle click on a peer link opens the dialog, not a tab', (await until(() => page.evaluate(() => document.getElementById('extlink').open))) && ctx.pages().length === 1);
check('it names the terminal link and whose page it is', (await page.textContent('#extaddr')) === `${PEER}/lever/go/w9/terminal` &&
  (await page.textContent('#extnote')).includes('the page of lab'), await page.textContent('#extnote'));
const [tab] = await Promise.all([page.waitForEvent('popup'), page.click('#extopen')]);
await tab.waitForLoadState().catch(() => {});
const sentHeaders = externalHeaders[before] || {};
check('it opens a top-level tab at the instance with no opener', tab.url() === `${PEER}/lever/go/w9/terminal` && (await tab.evaluate(() => window.opener)) === null, tab.url());
check('the navigation carries no Origin and no Referer', !('origin' in sentHeaders) && !('referer' in sentHeaders), sentHeaders);
check('the page itself made no request to the instance', external.slice(before).every((u) => u === `${PEER}/lever/go/w9/terminal`), external.slice(before));
await tab.close();

const v = await page.evaluate(() => window.__violations);
check('no policy violation', v.length === 0, v);
await browser.close();
check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
