// The chat in another site's frame, in Playwright's Chromium
// (TestFramedChatInChromium runs it; test support only, not embedded): a
// listed site shows it and another does not; it reads, and writes only where
// that is on; one agent's chat alone has no list; what leaves the frame opens
// where it should. The chat is lever's own page, served by the real gate with
// its real policy; the other sites and the API are scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node framed.browser.mjs <base URL> <chrome binary> <listed site> <instance that lists the site> <one that does not> [screenshot dir]
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const [base, chrome, site, labURL, shyURL, shots] = process.argv.slice(2);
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

const OWN = '11111111-2222-4333-8444-555555555555';
const LAB = '22222222-2222-4222-8222-222222222222';
const SHY = '32222222-2222-4222-8222-222222222222';
const id = (n, inst = OWN) => `${inst}.r${String(n).padStart(32, '0')}`;
const op = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
let write = false;
let far = true;
let shared = false; // someone else is in the room with w3
let together = false; // a room with an agent of each instance
let unread = 0;
let signedOut = false;
let refusals = 0;
const agents = () => ({ login: 'op@x', handle: 'op', tier: 'operator', newConversation: true, terminal: true,
  files: { uploads: true, maxBytes: 1000, extensions: ['txt'] },
  agents: [{ name: 'w1', role: 'worker', label: '', access: 'message', state: 'running', activity: 'question' }],
  peers: [{ instance: LAB, name: 'lab', url: labURL, frames: true }, { instance: SHY, name: 'shy', url: shyURL, frames: true }],
  frame: { sites: [site], write } });
const rooms = () => ({ rooms: [
  { id: id(1), name: 'direct', shape: 'direct', canPost: true, notes: true, members: [{ kind: 'agent', name: 'w1', state: 'running' }, op] },
  { id: id(2), name: 'core', shape: 'group', source: 'config', canPost: true, unread, members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'agent', name: 'w2', state: 'running' }, op] },
  ...(far ? [{ id: id(3, LAB), name: `hub-${'0'.repeat(16)}-${'0'.repeat(32)}`, shape: 'group', source: 'hub', shared: true, label: 'Lab', canPost: true, members: [op, ...(shared ? [{ kind: 'user', handle: 'ann', tier: 'operator', login: 'ann@x' }] : []), { kind: 'agent', name: 'w3', instance: LAB, instanceName: 'Lab' }] }] : []),
  ...(together ? [{ id: id(4), name: 'both', shape: 'group', source: 'config', canPost: true, members: [op, { kind: 'agent', name: 'w1', instance: LAB, instanceName: 'lab' }, { kind: 'agent', name: 'w5', instance: SHY, instanceName: 'shy' }] }] : [])] });
const text = (room) => ({ [id(1)]: 'T12 and T13, from w1', [id(2)]: 'the core room', [id(3, LAB)]: 'far words' })[room];
const posts = [];

// The other sites are scripted, so the browser takes them for public ones: a
// frame of this test's local address would be refused before its policy counts.
const browser = await chromium.launch({ executablePath: chrome, headless: true, args: ['--disable-features=LocalNetworkAccessChecks'] });
const errors = [];
async function open(path, outer = site, size = { width: 1200, height: 800 }, outerPage = '/board', touch = false) {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: size, hasTouch: touch, isMobile: touch });
  await ctx.addInitScript(() => {
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(`${e.effectiveDirective} ${e.blockedURI}`));
  });
  await ctx.route((url) => ![base, labURL, shyURL].some((b) => url.href.startsWith(`${b}/`)), (route) => {
    const u = new URL(route.request().url());
    const body = u.pathname === '/signal' ? `<!doctype html><title>Board</title><script>window.got = []; addEventListener('message', (e) => got.push({ origin: e.origin, source: e.source === document.getElementById('f').contentWindow, data: e.data }));</script><iframe id="f" hidden src="${base}${path}"></iframe>` : u.pathname === '/board' ? `<!doctype html><title>Board</title><meta name="viewport" content="width=device-width"><style>body{margin:0}iframe{display:block;border:0;width:100%;height:100vh}</style><iframe id="f" src="${base}${path}"></iframe>` : `<!doctype html><title>elsewhere</title>${u.href}`;
    return route.fulfill({ status: 200, contentType: 'text/html', body });
  });
  await ctx.route(`${base}/lever/api/**`, (route) => {
    const p = new URL(route.request().url()).pathname;
    const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (p === '/lever/api/agents') return json(agents());
    if (p === '/lever/api/rooms') {
      if (signedOut) refusals++;
      return signedOut ? json({ error: 'signed out' }, 401) : json(rooms());
    }
    // For the signal the stream comes up again and again: each time it reads the list.
    if (p === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: `retry: ${outerPage === '/signal' ? 200 : 60000}\n\n` });
    const m = /^\/lever\/api\/rooms\/([^/]+)\/(\w+)$/.exec(p);
    if (m && m[2] === 'messages' && route.request().method() === 'POST') {
      posts.push(JSON.parse(route.request().postData()).text);
      return json({ message: { id: `p${posts.length}`, seq: 50 + posts.length, kind: 'msg', fromKind: 'user', from: 'op', mine: true, text: posts.at(-1), time: new Date().toISOString() } }, 201);
    }
    if (m && m[2] === 'messages') return json({ messages: [{ id: 'm1', seq: 1, kind: 'msg', fromKind: 'agent', from: 'w1', text: text(m[1]), time: new Date().toISOString() }] });
    if (m && m[2] === 'notes') return json({ notes: { m1: [{ match: 'T12', href: `${site}/t/12`, title: 'Pump' }, { match: 'T13', href: 'https://else.example/t/13', title: 'Valve' }] }, next: 60 });
    if (m && m[2] === 'read') return route.fulfill({ status: 204, body: '' });
    return json({ error: 'unexpected' }, 404);
  });
  const page = await ctx.newPage();
  const failed = [];
  page.on('requestfailed', (r) => failed.push(`${r.url()} ${r.failure().errorText}`));
  page.on('pageerror', (e) => errors.push(e.message));
  await page.goto(`${outer}${outerPage}`);
  const f = await (await page.waitForSelector('#f', { state: 'attached' })).contentFrame();
  return { ctx, page, f, failed };
}
const shown = (f, sel) => f.$eval(sel, (n) => n.getClientRects().length > 0);
const clean = async (f) => (await f.evaluate(() => window.__violations)).length === 0;

// A site that is not listed.
{
  const { ctx, f, failed } = await open('/lever/embed/chat', 'https://evil.example');
  check('a site not listed is refused by the policy', await until(async () => failed.some((x) => x.includes('/lever/embed/chat') && x.includes('BLOCKED_BY_RESPONSE'))), failed);
  check('and shows nothing', (await f.$('#app').catch(() => null)) === null);
  await ctx.close();
}

// Every room, read only.
{
  const { ctx, page, f } = await open('/lever/embed/chat');
  check('the list shows', await until(async () => (await f.$$('#rooms li, #direct li, #others li')).length === 3), await f.$$eval('li', (l) => l.map((x) => x.textContent)));
  await f.click('#direct button >> nth=0');
  check('a room opens', await until(async () => (await f.textContent('#list')).includes('from w1')));
  const hidden = ['#composer', '#newmenu', '#tabs', '#termside', '#termstrip', '#showterm', '#live', '#about', '#push', '#settings'];
  const seen = [];
  for (const s of hidden) if (await shown(f, s)) seen.push(s);
  check('nothing to write or act with', seen.length === 0, seen);
  check('it says where to write', await shown(f, '#framedread'));
  check('no agent is a control', (await f.$$('#list [role=button], #list button.agent')).length === 0);
  check('the agent waits for an answer', await shown(f, '#askbar'));
  const [term] = await Promise.all([ctx.waitForEvent('page'), f.click('#askbar-open')]);
  check('its terminal opens in a tab', term.url().startsWith(`${base}/lever/`) && term.url().includes('terminal'), term.url());
  await term.close();
  await until(async () => (await f.$$('#list a.notelink')).length === 2);
  check('links know their target', JSON.stringify(await f.$$eval('#list a.notelink', (as) => as.map((a) => a.target))) === '["_top","_blank"]');
  check('no policy violation', await clean(f), await f.evaluate(() => window.__violations));
  if (shots) await page.screenshot({ path: `${shots}/framed-all.png` });
  await f.click('#list a.notelink >> nth=0');
  check('a link to the site takes the window', await until(async () => page.url() === `${site}/t/12`), page.url());
  await ctx.close();
}

// One agent, writing on.
write = true;
for (const [name, size] of [['wide', { width: 1200, height: 700 }], ['narrow', { width: 375, height: 650 }]]) {
  const { ctx, page, f } = await open(`/lever/embed/chat/${OWN}/w1`, site, size);
  check(`${name}: the agent's chat opens, not the group`, await until(async () => (await f.textContent('#list')).includes('from w1')));
  check(`${name}: no list and no way to it`, !(await shown(f, '#pane-list')) && !(await shown(f, '#back')));
  check(`${name}: no wider than its frame`, await f.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  check(`${name}: it takes no focus`, await f.evaluate(() => document.activeElement === document.body));
  check(`${name}: no file to send`, (await shown(f, '#composer')) && !(await shown(f, '#attach')) && !(await shown(f, '#framedread')));
  await f.fill('#text', `hello ${name}`);
  await f.click('#send');
  check(`${name}: a message goes`, await until(async () => posts.includes(`hello ${name}`)), posts);
  check(`${name}: and shows, with the box empty`, await until(async () => (await f.textContent('#list')).includes(`hello ${name}`) && (await f.inputValue('#text')) === ''));
  check(`${name}: nothing is kept as the open room`, await f.evaluate((r) => !Object.values(localStorage).includes(r), id(1)));
  if (shots) await page.screenshot({ path: `${shots}/framed-one-${name}.png` });
  check(`${name}: no policy violation`, await clean(f), await f.evaluate(() => window.__violations));
  await ctx.close();
}

// An agent of another instance, and one with no chat yet.
{
  const a = await open(`/lever/embed/chat/${LAB}/w3`);
  check("another instance's agent", await until(async () => (await a.f.textContent('#list')).includes('far words')));
  await a.ctx.close();
  far = false;
  const { ctx, page, f } = await open(`/lever/embed/chat/${LAB}/w3`, site, { width: 375, height: 650 });
  check('no chat says so', await until(async () => (await shown(f, '#notice')) && (await f.textContent('#notice')).includes('no chat with w3')), await f.textContent('#notice'));
  check('and shows no box', !(await shown(f, '#composer')) && !(await shown(f, '#framedread')));
  if (shots) await page.screenshot({ path: `${shots}/framed-none.png` });
  far = true;
  await f.evaluate(() => document.dispatchEvent(new CustomEvent('lever:reload')));
  check('it shows when it comes', await until(async () => (await f.textContent('#list')).includes('far words')));
  const reload = () => f.evaluate(() => document.dispatchEvent(new CustomEvent('lever:reload')));
  write = false;
  await reload();
  check('writing turned off takes the box away', await until(async () => !(await shown(f, '#composer')) && (await shown(f, '#framedread'))));
  write = true;
  await reload();
  check('and turned on brings it back', await until(async () => (await shown(f, '#composer')) && !(await shown(f, '#framedread'))));
  shared = true;
  await reload();
  check('a room someone else joined is no longer it', await until(async () => (await f.textContent('#notice')).includes('no chat with w3') && !(await shown(f, '#composer')) && !(await f.textContent('#list')).includes('far words')));
  await ctx.close();
}

// The terminals of other instances, in the framed chat: one instance lists
// the site around it, the other only the chat.
together = true;
{
  const { ctx, page, f, failed } = await open('/lever/embed/chat');
  await until(async () => (await f.$$('#rooms li, #direct li, #others li')).length === 4);
  await f.click('#rooms button:has-text("both")');
  await until(async () => (await shown(f, '#composer')) || (await shown(f, '#framedread')));
  const watch = async (name) => {
    if (!(await shown(f, '#members').catch(() => false))) await f.click('#showmembers');
    await f.click(`#members button.mrow:has-text("${name}")`);
    await f.click('#members button:has-text("Watch here")');
  };
  await watch('w1');
  const far = () => page.frames().find((x) => x.url() === `${labURL}/lever/embed/terminal/w1`);
  check("another instance's terminal shows in place", await until(async () => !!far() && (await far().$('body.framed')) !== null), page.frames().map((x) => x.url()));
  check('its note names the setting', (await f.textContent('#termaway')).includes("lab's remote.hub_origins must also list the site around this chat"), await f.textContent('#termaway'));
  if (shots) await page.screenshot({ path: `${shots}/framed-terminal.png` });
  // Two presses: the first after the focus came only selects it.
  const term = far();
  check('it offers to type', await until(async () => (await term.textContent('#type')) === 'Start typing' && (await term.isEnabled('#type'))), await term.textContent('#type'));
  await page.waitForTimeout(800);
  await term.click('#type');
  await page.waitForTimeout(800);
  await term.click('#type');
  check('and it types, when that instance allows it', await until(async () => (await term.textContent('#status')) === 'Typing'), await term.textContent('#note'));
  await page.keyboard.type('typed-in-two-frames');
  await new Promise((r) => setTimeout(r, 300));
  await f.click('#tabchat');
  check('back to the chat ends it', await until(async () => !far() && (await shown(f, '#list'))));
  await watch('w5');
  check('an instance that does not list the site refuses', await until(async () => failed.some((x) => x.includes(`${shyURL}/lever/embed/terminal/w5`) && x.includes('BLOCKED_BY_RESPONSE'))), failed);
  check('terminals: no policy violation', await clean(f), await f.evaluate(() => window.__violations));
  await ctx.close();
}
// On a phone the screen keeps most of the height: a whole phone, a frame
// with little room, which scrolls, and a phone on its side.
for (const [name, size] of [['phone', { width: 390, height: 700 }], ['short phone', { width: 375, height: 420 }], ['phone on its side', { width: 844, height: 390 }]]) {
  const { ctx, page, f } = await open('/lever/embed/chat', site, size, '/board', true);
  // A phone's top inset: the page around the frame keeps clear of it.
  await (await ctx.newCDPSession(page)).send('Emulation.setSafeAreaInsetsOverride', { insets: { top: 59 } });
  await until(async () => (await f.$$('#rooms li, #direct li, #others li')).length === 4);
  await f.click('#rooms button:has-text("both")');
  await until(() => shown(f, '#showmembers'));
  await f.click('#showmembers');
  await f.click('#members button.mrow:has-text("w1")');
  await f.click('#members button:has-text("Watch here")');
  const far = () => page.frames().find((x) => x.url() === `${labURL}/lever/embed/terminal/w1`);
  check(`${name}: the terminal shows`, await until(async () => (await far().textContent('#status')) === 'Watching, live'));
  const term = far();
  // What of it shows with nothing scrolled: where a warning must be.
  const inView = (sel) => term.$eval(sel, (n) => {
    const r = n.getBoundingClientRect();
    return r.height > 0 && r.top >= 0 && r.bottom <= innerHeight;
  });
  const height = () => term.$eval('.termbox', (n) => n.getBoundingClientRect().height);
  const sizes = async () => ({ screen: await height(), frame: await term.evaluate(() => innerHeight), page: size.height });
  check(`${name}: the screen is readable`, (await height()) >= 240, await sizes());
  if (name === 'phone') check('phone: it has most of the height', (await height()) >= size.height / 2, await sizes());
  check(`${name}: its status is not cut`, await term.$eval('#status', (n) => n.scrollWidth <= n.clientWidth));
  const top = await f.$eval('#pane-chat header',(n) => getComputedStyle(n).paddingTop);
  check(`${name}: no inset on top`, top === '8px', top);
  check(`${name}: the help is folded`, !(await shown(f, '#termaway-note')) && (await shown(f, '#farhelp')));
  check(`${name}: no wider than its frame`, await f.evaluate(() => document.documentElement.scrollWidth <= innerWidth && document.getElementById('termaway').scrollWidth <= innerWidth));
  // Its bottom edge can be brought into view.
  const reach = (fr, sel, box) => fr.evaluate(([s, b]) => {
    const n = document.querySelector(s);
    n.scrollIntoView({ block: 'end' });
    const r = n.getBoundingClientRect();
    return r.height > 0 && r.bottom <= document.querySelector(b).getBoundingClientRect().bottom + 1 && r.bottom <= innerHeight + 1;
  }, [sel, box]);
  if (shots) await page.screenshot({ path: `${shots}/framed-terminal-${name.replaceAll(' ', '-')}.png` });
  check(`${name}: all of the frame can be reached`, await reach(f, '#farterm', '#termaway'));
  await f.click('#farhelp');
  check(`${name}: the help opens`, (await shown(f, '#termaway-note')) && (await f.getAttribute('#farhelp', 'aria-expanded')) === 'true' && (await height()) >= 240, await sizes());
  await f.click('#farhelp');
  await page.waitForTimeout(800);
  await term.click('#type');
  await page.waitForTimeout(800);
  await term.click('#type');
  check(`${name}: it types`, await until(async () => (await term.textContent('#status')) === 'Typing'), await term.textContent('#note'));
  check(`${name}: and warns about secrets, in view`, (await inView('#banner')) && (await term.textContent('#banner')).includes('Never type a secret'), await term.textContent('#banner'));
  check(`${name}: with the key bar`, await shown(term, '#keys'));
  check(`${name}: the screen stays readable`, (await height()) >= 240, await sizes());
  if (shots) await page.screenshot({ path: `${shots}/framed-typing-${name.replaceAll(' ', '-')}.png` });
  check(`${name}: the key bar can be reached`, await reach(term, '#keys', '.screen'));
  check(`${name}: and the warning stays in view`, await inView('#banner'));
  await ctx.close();
}
// On its own the page keeps clear of the top itself.
{
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 390, height: 700 } });
  const page = await ctx.newPage();
  await (await ctx.newCDPSession(page)).send('Emulation.setSafeAreaInsetsOverride', { insets: { top: 59 } });
  await page.goto(`${base}/lever/chat`);
  const top = () => page.$eval('#pane-list header', (n) => getComputedStyle(n).paddingTop);
  check('on its own the page keeps its inset', await until(async () => (await top()) === '75px'), await top());
  await ctx.close();
}
together = false;

// The unread signal, in a hidden frame.
{
  const signal = (outer) => open('/lever/embed/unread', outer, undefined, '/signal');
  const { ctx, page, f } = await signal(site);
  const got = () => page.evaluate(() => window.got);
  const last = async (v) => (await got()).at(-1)?.data.unread === v;
  check('signal: nothing unread', await until(() => last(false)), await got());
  unread = 2;
  check('signal: something unread', await until(() => last(true)), await got());
  unread = 0;
  check('signal: and read', await until(() => last(false)), await got());
  signedOut = true;
  unread = 1;
  const refused = refusals;
  check('signal: it asks when signed out', await until(async () => refusals > refused + 1), refusals);
  check('signal: and says nothing', await last(false), await got());
  signedOut = false;
  check('signal: and goes on once signed in', await until(() => last(true)), await got());
  const all = await got();
  check('signal: each word once', JSON.stringify(all.map((m) => m.data.unread)) === '[false,true,false,true]', all);
  check('signal: one word, from the frame', all.every((m) => m.origin === base && m.source && JSON.stringify(Object.keys(m.data).sort()) === '["type","unread"]' && m.data.type === 'lever-unread'), all.slice(0, 2));
  check('signal: no policy violation', await clean(f), await f.evaluate(() => window.__violations));
  await ctx.close();
  const bad = await signal('https://evil.example');
  await until(async () => bad.failed.some((x) => x.includes('/lever/embed/unread') && x.includes('BLOCKED_BY_RESPONSE')));
  check('signal: none for a site not listed', bad.failed.length > 0 && (await bad.page.evaluate(() => window.got.length)) === 0, bad.failed);
  await bad.ctx.close();
}
check('no page error', errors.length === 0, errors);

await browser.close();
const ok = Object.values(checks).every((c) => c.ok);
console.log(JSON.stringify({ ok, checks }, null, 1));
process.exit(ok ? 0 : 1);
