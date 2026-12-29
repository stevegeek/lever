// Files in the chat in Playwright's Chromium (TestChatFilesInChromium runs it;
// test support only, not embedded): a file is picked, pasted or dropped, waits
// in the message box and goes with the message; a message's files show in the
// conversation and open in the preview, a page only in a locked frame. The
// page is lever's own, with its real policy; the API, the frame's document and
// the page of one file are scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node files.browser.mjs <base URL> <chrome binary> [screenshot dir]
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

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

const rid = (n) => `11111111-2222-4333-8444-555555555555.r${'0'.repeat(31)}${n}`;
const LONG = `${'a-very-long-name-for-one-small-file-'.repeat(3)}v2.csv`;
const agents = { login: 'op@x', handle: 'op', tier: 'operator', newConversation: false, terminal: true,
  files: { uploads: true, scripts: true, maxBytes: 25 * 1048576, extensions: ['pdf', 'csv', 'png', 'md', 'html', 'txt'] },
  agents: ['design', 'closed'].map((name) => ({ name, role: 'worker', label: 'studio', access: 'message', state: 'running', activity: 'idle' })) };
const me = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
const agent = (name) => ({ kind: 'agent', name, state: 'running' });
const rooms = [
  { id: rid(1), name: 'direct', shape: 'direct', canPost: true, members: [agent('design'), me] },
  { id: rid(2), name: 'direct', shape: 'direct', canPost: true, members: [agent('closed'), me] },
  { id: rid(3), name: 'team', shape: 'group', canPost: true, members: [agent('design'), agent('closed'), me] },
];
// Yesterday: a file is offered for 30 days.
const DAY = new Date(Date.now() - 86400000).toISOString().slice(0, 10);
const at = (hm) => new Date(`${DAY}T${hm}:00Z`).toISOString();
const mine = (seq, text, files, over) => ({ id: `m${seq}`, seq, kind: 'msg', fromKind: 'user', from: 'op', tier: 'operator', mine: true, text, time: at('09:41'), files, ...over });
const said = (seq, from, text, files, over) => ({ id: `m${seq}`, seq, kind: 'msg', fromKind: 'agent', from, text, time: at('09:46'), files, ...over });
const f = (n, name, size, kind, preview = true) => ({ n, name, size, kind, preview });
const CSV = `Date,Region,Units,Total\n${Array.from({ length: 1212 }, (_, i) => `2026-11-${String(1 + (i % 28)).padStart(2, '0')},${['North', 'South', 'East', 'West'][i % 4]},${120 + ((i * 37) % 300)},"${(3 + (i % 9)).toString()},${100 + ((i * 53) % 900)}"`).join('\n')}\n`;
const MD = '# Notes\n\nSee `npm run build` and https://example.com/a.\n\n```\n<b>not markup</b>\n```\n';
const PAGE = `<!doctype html><meta name=viewport content="width=device-width"><style>body{margin:0;padding:20px;background:#fbf7f0;color:#2a211a;font-family:Georgia,serif}i{display:block;height:22px;margin:8px 0;border-radius:4px;background:#c8622d}</style>
<h2>November sales</h2><p id=p>no script</p><i style="width:92%"></i><i style="width:70%"></i><i style="width:48%"></i>
<script>p.textContent='Up 12% on October';let r=[];try{r.push(parent.document.title)}catch{r.push('parent closed')}try{localStorage.x=1;r.push('storage')}catch{r.push('no storage')}
fetch('${origin}/lever/api/agents').then(()=>r.push('fetched'),()=>r.push('no network')).then(()=>{document.title=r.join(', ')})</script>`;
const history = {
  [rid(1)]: () => [
    mine(1, "The red box is too tight. Can you fix it, and send me last month's numbers?", [f(0, 'screen.png', 48000, 'image')]),
    said(2, 'design', 'Done. Here is the new page, and the numbers for Excel.', [f(0, 'sales-report.html', 86016, 'page'), f(1, 'november-sales.csv', 18432, 'csv')]),
    said(3, 'design', '', [f(0, LONG, 900, 'csv'), f(1, 'notes.md', 120, 'markdown'), f(2, 'brief.pdf', 240000, 'pdf', false), f(3, 'gone.png', 5, 'image')]),
  ],
  [rid(2)]: () => [said(1, 'closed', 'The page and the numbers.', [f(0, 'report.html', 86016, 'page', false), f(1, 'numbers.csv', 18432, 'csv', false)], { previewsOff: true })],
  [rid(3)]: () => [],
};

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const errors = [];
const dir = mkdtempSync(join(tmpdir(), 'chatfiles-'));

// A picture to send and to show, and the files to pick.
const draw = await browser.newPage({ viewport: { width: 440, height: 300 } });
await draw.setContent('<body style="margin:0;font:20px system-ui"><div style="background:#12383b;color:#fff;padding:12px">A screen</div><p style="margin:16px">Some lines of text</p><div style="margin:16px;height:110px;border:6px solid #c8401c;border-radius:10px"></div>');
const PNG = await draw.screenshot();
await draw.close();
const path = (name, body) => {
  writeFileSync(join(dir, name), body);
  return join(dir, name);
};
const picked = { png: path('screen.png', PNG), pdf: path('brief.pdf', '%PDF-1.4 x'), mov: path('recording.mov', 'x'), csv: path('n.csv', 'a,b\n1,2\n'), long: path(LONG, 'a,b\n') };

// open starts the page in its own context with its own server state.
async function open(over) {
  const s = { uploads: [], sent: [], deleted: [], hold: null, next: null, posts: 0 };
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, ...over });
  await ctx.addInitScript(() => {
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(`${e.effectiveDirective} ${e.blockedURI}`));
  });
  const page = await ctx.newPage();
  page.on('pageerror', (e) => errors.push(e.message));
  let csp = '';
  await ctx.route(`${origin}/lever/**`, async (route) => {
    const req = route.request();
    const p = new URL(req.url()).pathname;
    const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (p === '/lever/chat') {
      const res = await route.fetch();
      // This server has no terminal; one that has names it in the policy.
      csp = res.headers()['content-security-policy'].replace('frame-src ', `frame-src ${new URL(base).host}/lever/own/terminal/ `);
      return route.fulfill({ response: res, headers: { ...res.headers(), 'content-security-policy': csp } });
    }
    if (p.startsWith('/lever/own/terminal/')) return route.fulfill({ contentType: 'text/html', body: '<body style="background:#0e1819;color:#e9f1f0;font:14px monospace">$ the terminal' });
    if (p.startsWith('/lever/view/')) {
      return route.fulfill({ contentType: 'text/html; charset=utf-8', body: PAGE, headers: { 'Content-Security-Policy':
        "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'" } });
    }
    if (p.startsWith('/lever/file/')) {
      // The chat page's policy with this page's scripts.
      const host = new URL(base).host;
      const scripts = ['base.js', 'chatcore.js', 'fileview.js', 'file.js'].map((x) => `${host}/lever/${x}`).join(' ');
      return route.fulfill({ contentType: 'text/html; charset=utf-8', body: readFileSync(new URL('./file.html', import.meta.url), 'utf8'),
        headers: { 'Content-Security-Policy': csp.replace(/script-src [^;]*/, `script-src ${scripts}`) } });
    }
    if (!p.startsWith('/lever/api/')) return route.continue();
    if (p === '/lever/api/agents') return json(agents);
    if (p === '/lever/api/rooms') return json({ rooms });
    if (p === '/lever/api/events') return route.fulfill({ contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
    const room = decodeURIComponent(p.split('/')[4]);
    if (p.endsWith('/files') && req.method() === 'POST') {
      const name = /filename="([^"]*)"/.exec(req.postDataBuffer().toString('latin1'))[1];
      if (s.hold) await s.hold;
      const refuse = s.next;
      s.next = null;
      if (refuse) return json({ error: refuse }, 429);
      s.uploads.push({ room, name, header: req.headers()['x-lever-upload'] });
      return json({ id: `up${s.uploads.length}`, name, size: 8 }, 201);
    }
    if (req.method() === 'DELETE') {
      s.deleted.push(p);
      return route.fulfill({ status: 204, body: '' });
    }
    if (p.endsWith('/messages') && req.method() === 'POST') {
      const b = req.postDataJSON();
      s.posts++;
      const m = mine(100 + s.posts, b.text, (b.files || []).map((id, n) => f(n, s.uploads[Number(id.slice(2)) - 1].name, 8, 'other', false)), { time: new Date().toISOString() });
      s.sent.push({ room, files: b.files, text: b.text, m });
      return json({ message: m }, 201);
    }
    if (p.endsWith('/messages')) {
      const q = new URL(req.url()).searchParams;
      let list = [...history[room](), ...s.sent.filter((x) => x.room === room).map((x) => x.m)];
      if (q.get('before')) list = list.filter((m) => m.seq < Number(q.get('before')));
      return json({ messages: list.slice(-Number(q.get('limit'))) });
    }
    if (p.endsWith('/view')) {
      const [, , , , , , id, , n] = p.split('/');
      const file = history[room]().find((m) => m.id === id).files[Number(n)];
      if (file.name === 'gone.png') return json({ error: 'gone' }, 410);
      if (file.kind === 'image') return route.fulfill({ contentType: 'image/png', body: PNG });
      return route.fulfill({ contentType: 'text/plain; charset=utf-8', body: file.kind === 'csv' ? CSV : MD });
    }
    return p.endsWith('/read') ? route.fulfill({ status: 204, body: '' }) : json({ error: 'unexpected' }, 404);
  });
  await page.goto(`${base}/lever/chat#room=${rid(1)}`);
  await page.waitForSelector('.mfiles');
  return { ctx, page, s };
}

const text = (page, sel) => page.evaluate((q) => [...document.querySelectorAll(q)].map((n) => n.textContent), sel);
const visible = (page, sel) => page.isVisible(sel);
const focused = (page) => page.evaluate(() => document.activeElement.id || document.activeElement.getAttribute('aria-label'));
const box = (page, sel) => page.evaluate((q) => {
  const r = document.querySelector(q).getBoundingClientRect();
  return { x: r.x, y: r.y, w: r.width, h: r.height };
}, sel);
const fits = (page) => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth && document.getElementById('scroll').scrollWidth <= document.getElementById('scroll').clientWidth);
const openRoom = (page, n) => page.evaluate((room) => document.dispatchEvent(new CustomEvent('lever:open-room', { detail: { room } })), rid(n));

// ---- the tour, on each screen and in both schemes, with its pictures ----
const PHONE = { viewport: { width: 402, height: 800 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true };
const DESK = { viewport: { width: 1440, height: 800 } };
for (const [name, over] of [['phone', PHONE], ['computer', DESK]]) {
  for (const colorScheme of ['light', 'dark']) {
    const { ctx, page, s } = await open({ ...over, colorScheme });
    const here = `${name} ${colorScheme}: `;
    const wide = name === 'computer';
    const shot = (n) => (shots ? page.screenshot({ path: `${shots}/${name}-${colorScheme}-${n}.png` }) : undefined);
    if (wide) await page.waitForSelector('#sideterm iframe', { state: 'attached' });

    await until(() => page.evaluate(() => document.querySelector('.shot img').naturalWidth > 0));
    check(`${here}a picture shows in the conversation`, await page.evaluate(() => document.querySelector('.shot img').naturalWidth === 440));
    check(`${here}one that is gone becomes a card`, await until(async () => (await text(page, '#list .fcard b')).includes('gone.png')), await text(page, '#list .fcard b'));
    check(`${here}long names and cards fit the screen`, await fits(page));
    await page.evaluate(() => { document.getElementById('scroll').scrollTop = 0; });
    await shot('conversation');

    await page.setInputFiles('#file', [picked.png, picked.pdf]);
    await page.fill('#text', 'The red box is too tight.');
    check(`${here}a picture waits as a thumbnail, another file as a chip`, await until(() => page.evaluate(() => {
      const c = document.querySelector('#pending .pthumb canvas');
      return !!c && c.getContext('2d').getImageData(10, 5, 1, 1).data[3] === 255 && document.querySelectorAll('#pending .pfile').length === 1;
    })));
    await until(() => page.isEnabled('#send'));
    await shot('waiting');
    const x = await box(page, '#pending li:last-child .pdrop');
    check(`${here}a remove button is reached 22px from its middle`, await page.evaluate(([px, py]) => document.elementFromPoint(px, py).className === 'pdrop', [x.x + x.w / 2 - 20, x.y + x.h / 2 + 12]));
    await page.click('#send');
    check(`${here}the message goes with its files`, await until(() => s.sent.length === 1 && s.sent[0].files.length === 2 && s.sent[0].text === 'The red box is too tight.'), s.sent);
    check(`${here}and the box is empty`, await until(async () => (await page.isHidden('#pending')) && (await page.inputValue('#text')) === ''));

    await page.setInputFiles('#file', [picked.mov]);
    check(`${here}a refused file says why, and nothing can be sent`, (await text(page, '#pending .bad')).join().includes("Can't send .mov files") && (await page.isDisabled('#send')));
    await shot('refused');
    await page.click('#pending .pdrop');
    check(`${here}removing it leaves the box empty`, await page.isHidden('#pending'));

    // A page: the notice, then the frame.
    await page.click('[aria-label="Open sales-report.html"]');
    check(`${here}a page asks first`, (await text(page, '.pvsafe')).join().startsWith('This page was made by design and can run scripts.') && (await page.$$('#filebody iframe')).length === 0);
    check(`${here}focus is on Close`, (await focused(page)) === 'fileclose', await focused(page));
    const v = await box(page, '#fileview');
    check(`${here}the file is ${wide ? 'a column in the terminal\'s place' : 'over the whole screen'}`, wide
      ? v.h === 800 && v.x > 700 && v.x + v.w === 1440 && !(await visible(page, '#termside')) && !(await visible(page, '#termstrip')) && (await visible(page, '#text'))
      : v.x === 0 && v.y === 0 && v.w === 402 && v.h === 800, v);
    await shot('page-notice');
    await page.click('.pvask .fbtn');
    const frame = await until(() => page.frames().find((x2) => x2.url().includes('/lever/view/')));
    await until(async () => (await frame.title()).split(',').length === 3);
    check(`${here}its script runs, shut in`, (await frame.title()) === 'parent closed, no storage, no network', await frame.title());
    check(`${here}the frame is locked`, (await page.getAttribute('#filebody iframe', 'sandbox')) === 'allow-scripts');
    check(`${here}the notice stays above it`, (await text(page, '.pvsafe')).length === 1);
    await shot('page');
    await page.keyboard.press('Escape');
    check(`${here}Escape closes it, and focus goes back`, (await until(async () => !(await visible(page, '#fileview')))) && (await focused(page)) === 'Open sales-report.html', await focused(page));
    if (wide) check(`${here}the terminal comes back`, (await visible(page, '#termside')) && (await until(async () => (await page.$$('#sideterm iframe')).length === 1)));

    await page.click('[aria-label="Open november-sales.csv"]');
    await page.waitForSelector('table.csv');
    check(`${here}a table shows its first 1000 rows and says so`, (await page.$$('table.csv tr')).length === 1000 && (await text(page, '.pvnote')).join().includes('the first 1,000 of 1,213 rows') &&
      (await page.textContent('#filesub')).includes('1,213 rows'), [await text(page, '.pvnote'), await page.textContent('#filesub')]);
    await shot('csv');
    await page.click('#fileclose');

    await openRoom(page, 2);
    await page.waitForSelector('.filesoff');
    check(`${here}previews off: one note, no Open`, (await page.$$('.filesoff')).length === 1 && (await page.$$('#list .fbtn')).length === 0);
    await shot('previews-off');
    await page.click('[aria-label="Download report.html"]');
    check(`${here}its page asks before the download`, (await visible(page, '#filewarn')) && (await page.textContent('#warntext')).includes('can reach the internet'));
    await page.click('#warncancel');
    check(`${here}and focus goes back`, (await focused(page)) === 'Download report.html');
    check(`${here}nothing was refused by the policy`, (await page.evaluate(() => window.__violations)).length === 0, await page.evaluate(() => window.__violations));
    await ctx.close();
  }
}

// ---- the message box, on a computer ----
const { ctx, page, s } = await open(DESK);
await openRoom(page, 3);
await until(() => page.isVisible('#attach'));
check('a room of more takes files too', await page.isEnabled('#attach'));

let release;
s.hold = new Promise((r) => (release = r));
await page.setInputFiles('#file', [picked.pdf]);
await page.fill('#text', 'hello');
check('an upload under way blocks Send, and says so', (await page.isDisabled('#send')) && (await page.textContent('#upload')).includes('when the file is uploaded'));
await openRoom(page, 1);
await until(async () => (await page.textContent('#room')) === 'design');
check('another chat has none of it', (await page.isHidden('#pending')) && (await page.isHidden('#upload')));
release();
s.hold = null;
await until(() => s.uploads.length === 1);
await openRoom(page, 3);
check('the file stayed with its own chat', (await until(async () => (await text(page, '#pending b')).join() === 'brief.pdf')) && s.uploads[0].room === rid(3) && s.uploads[0].header === '1', s.uploads);
check('and Send works', await until(() => page.isEnabled('#send')));
s.next = 'busy';
await page.setInputFiles('#file', [picked.csv]);
check('a failed upload says why and can be tried again', await until(async () => (await text(page, '#pending .bad')).join().includes('Other uploads are under way')));
if (shots) await page.screenshot({ path: `${shots}/computer-light-failed.png` });
await page.click('.pagain');
check('it uploads then', await until(() => s.uploads.length === 2 && page.isEnabled('#send')));
for (let i = 2; i > 0; i--) await page.click('#pending .pdrop');
check('removed files are dropped at the server', await until(() => s.deleted.length === 2), s.deleted);
check('and focus has a place', (await focused(page)) === 'attach');

// A paste of a picture with text.
await page.fill('#text', '');
await page.focus('#text');
const paste = (withText) => page.evaluate(([bytes, t]) => {
  const d = new DataTransfer();
  d.items.add(new File([new Uint8Array(bytes)], 'image.png', { type: 'image/png' }));
  if (t) d.setData('text/plain', t);
  return document.getElementById('text').dispatchEvent(new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true }));
}, [[...PNG], withText]);
check('a pasted picture is attached; text that came with it is left to the browser', (await paste('')) === false && (await paste('cells')) === true && (await until(async () => (await page.$$('#pending .pthumb')).length === 2)));

// A drop, as the browser itself delivers it.
const cdp = await ctx.newCDPSession(page);
const drop = async (sel) => {
  const r = await box(page, sel);
  const o = { x: r.x + r.w / 2, y: r.y + r.h / 2, data: { items: [], files: [picked.csv], dragOperationsMask: 1 } };
  for (const type of ['dragEnter', 'dragOver', 'drop']) await cdp.send('Input.dispatchDragEvent', { type, ...o });
};
await drop('#scroll');
await new Promise((r) => setTimeout(r, 200));
check('a file dropped outside the box does nothing, and the page stays', page.url().startsWith(`${base}/lever/chat`) && ctx.pages().length === 1 && (await page.$$('#pending li')).length === 2, page.url());
await drop('#text');
check('one dropped on the box is attached', await until(async () => (await text(page, '#pending b')).join() === 'n.csv'), await text(page, '#pending b'));

// Eight at once.
await page.setInputFiles('#file', Array.from({ length: 7 }, (_, i) => ({ name: 'image.png', mimeType: 'image/png', buffer: Buffer.concat([PNG, Buffer.alloc(i + 1)]) })));
check('eight files at most, and it says so', (await page.$$('#pending li')).length === 8 && (await page.textContent('#error')).includes('2 left out'), await page.textContent('#error'));
check('each under its own name', await until(() => s.uploads.length === 10 && new Set(s.uploads.slice(2).map((u) => u.name)).size === 8), s.uploads.map((u) => u.name));
await until(() => page.isEnabled('#send'));
if (shots) await page.screenshot({ path: `${shots}/computer-light-eight.png` });
await page.setViewportSize({ width: 402, height: 800 });
check('eight files on a phone stay on one line', (await box(page, '#pending')).h < 90 && (await fits(page)), await box(page, '#pending'));
if (shots) await page.screenshot({ path: `${shots}/phone-light-eight.png` });
await page.setViewportSize({ width: 1440, height: 800 });
await page.click('#send');
check('files go with no text', await until(() => s.sent.length === 1 && s.sent[0].files.length === 8 && s.sent[0].text === ''), s.sent);

// The Files button, a text preview, and a screen that narrows.
await openRoom(page, 1);
await page.waitForSelector('.mfiles');
await page.click('#files');
check('Files lists the files of the conversation', (await page.$$('#filelist li')).length === 7, await text(page, '#filelist b'));
if (shots) await page.screenshot({ path: `${shots}/computer-light-files.png` });
await page.click('#files');
await page.click('[aria-label="Open notes.md"]');
await page.waitForSelector('.pvtext pre');
check('Markdown is text with its code marked', (await page.textContent('.pvtext pre')) === '<b>not markup</b>' && (await page.$$('.pvtext b')).length === 0 && (await page.textContent('.pvtext code')) === 'npm run build');
await page.click('.pvtext .extlink');
check('its address goes through the dialog', await visible(page, '#extlink'));
await page.click('#extcancel');
await page.setViewportSize({ width: 900, height: 800 });
check('a narrower screen puts it over the page', await until(() => page.evaluate(() => document.getElementById('fileview').matches(':modal'))));
await page.setViewportSize({ width: 1440, height: 800 });
check('a wider one back beside the chat', await until(() => page.evaluate(() => document.getElementById('fileview').open && !document.getElementById('fileview').matches(':modal'))));

// The same in a new tab, for each kind.
const tab = async (label) => {
  await page.click(`[aria-label="${label}"]`);
  const [t] = await Promise.all([ctx.waitForEvent('page'), page.click('#filetab')]);
  t.on('pageerror', (e) => errors.push(e.message));
  return t;
};
let t = await tab('Open sales-report.html');
await t.waitForSelector('.pvask');
check('a new tab is lever\'s page, with the notice', new URL(t.url()).pathname.startsWith('/lever/file/') && (await t.title()) === 'sales-report.html' && (await t.evaluate(() => window.opener)) === null);
if (shots) await t.screenshot({ path: `${shots}/computer-light-tab-notice.png` });
await t.click('.pvask .fbtn');
check('and the same locked frame', (await t.getAttribute('#filebody iframe', 'sandbox')) === 'allow-scripts' && (await until(() => t.frames().find((x) => x.url().includes('/lever/view/'))?.locator('#p').textContent().then((x) => x.startsWith('Up'), () => false))));
if (shots) await t.screenshot({ path: `${shots}/computer-light-tab-page.png` });
check('the policy allows all it does', (await t.evaluate(() => window.__violations)).length === 0, await t.evaluate(() => window.__violations));
await t.goto(t.url().split('#')[0]);
check('without the message\'s number it is found too', await until(async () => (await t.title()) === 'sales-report.html'));
await t.close();
t = await tab('Open november-sales.csv');
check('a table in a new tab', await t.waitForSelector('table.csv').then(() => true, () => false));
if (shots) await t.screenshot({ path: `${shots}/computer-light-tab-csv.png` });
await t.close();
t = await tab('Open picture screen.png');
check('a picture in a new tab', await until(() => t.evaluate(() => (document.querySelector('.pvview img') || {}).naturalWidth === 440)));
await t.close();
if (shots) await page.screenshot({ path: `${shots}/computer-light-picture.png` });
await openRoom(page, 2);
check('another chat closes the file', await until(async () => !(await visible(page, '#fileview'))));
check('nothing was refused by the policy', (await page.evaluate(() => window.__violations)).length === 0, await page.evaluate(() => window.__violations));
await browser.close();
rmSync(dir, { recursive: true });

check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks: failed.length ? Object.fromEntries(failed) : Object.keys(checks).length }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
