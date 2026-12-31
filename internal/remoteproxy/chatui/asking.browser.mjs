// An agent that waits for an answer in its terminal, on the chat page in
// Playwright's Chromium (TestAskingAgentInChromium runs it; test support only,
// not embedded): the mark in the list, the line under the name, and the bar
// over the message box with its button.
//
//   NODE_PATH=<dir holding playwright-core> node asking.browser.mjs <base URL> <chrome binary> [screenshot dir]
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
async function until(f, ms = 5000) {
  for (const end = Date.now() + ms; ; ) {
    const v = await f();
    if (v || Date.now() > end) return v;
    await new Promise((r) => setTimeout(r, 25));
  }
}

const LAB = '22222222-2222-4222-8222-222222222222';
const rid = (n) => `11111111-2222-4333-8444-555555555555.r${'0'.repeat(31)}${n}`;
const FAR = `${LAB}.r${'0'.repeat(31)}3`;
const me = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
// world is what the scripted API answers from.
const world = (tier, asks) => ({
  agents: { login: 'op@x', handle: 'op', tier, newConversation: false, terminal: tier === 'operator', peers: [],
    agents: ['w1', 'w2'].map((name) => ({ name, role: 'worker', label: '', access: 'message', state: 'running', activity: asks && name === 'w1' ? asks : 'idle' })) },
  rooms: { rooms: [
    { id: rid(1), name: 'direct', shape: 'direct', canPost: true, members: [{ kind: 'agent', name: 'w1', state: 'running' }, me], last: { id: 'm1', kind: 'msg', fromKind: 'agent', from: 'w1', text: 'On it.', time: new Date().toISOString() } },
    { id: rid(2), name: 'team', shape: 'group', canPost: true, members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'agent', name: 'w2', state: 'running' }, me] },
    { id: FAR, name: 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef', shape: 'group', source: 'hub', shared: true, canPost: true,
      members: [{ kind: 'agent', name: 'builder', instance: LAB, instanceName: 'lab', state: asks || 'idle' }, me] },
  ] },
});
const messages = [{ id: 'm0', seq: 1, kind: 'msg', fromKind: 'user', from: 'op', tier: 'operator', mine: true, text: 'Please update the packages and run the tests.', time: new Date().toISOString() },
  { id: 'm1', seq: 2, kind: 'msg', fromKind: 'agent', from: 'w1', text: 'On it. I start with the packages.', time: new Date().toISOString() }];

const browser = await chromium.launch({ executablePath: chrome, headless: true });
const errors = [];
async function open(tier, opts) {
  const at = { now: world(tier, 'question') };
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, ...opts });
  const page = await ctx.newPage();
  page.on('pageerror', (e) => errors.push(e.message));
  await page.route(`${origin}/lever/api/**`, (route) => {
    const path = new URL(route.request().url()).pathname;
    const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (path === '/lever/api/agents') return json(at.now.agents);
    if (path === '/lever/api/rooms') return json(at.now.rooms);
    if (path === '/lever/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: 'retry: 60000\n\n' });
    if (path.endsWith('/messages')) return json({ messages });
    if (path.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
    return json({ error: 'unexpected' }, 404);
  });
  await page.goto(`${base}/lever/chat`);
  await page.waitForSelector('#direct button');
  return { page, at };
}
const shot = (page, name) => (shots ? page.screenshot({ path: `${shots}/asking-${name}.png` }) : undefined);
const row = (page, name) => page.locator(`#direct button:has-text("${name}")`);
const fits = (page) => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
// The bar is between the messages and the message box.
const placed = (page) => page.evaluate(() => {
  const r = (s) => document.querySelector(s).getBoundingClientRect();
  return r('#scroll').bottom <= r('#askbar').top && r('#askbar').bottom <= r('#composer').top + 1 && r('#composer').top - r('#askbar').bottom < 20;
});
const bar = (page) => page.textContent('#askbar');

// ---- a computer ----
const wide = await open('operator', { viewport: { width: 1500, height: 800 } });
let p = wide.page;
for (const name of ['w1', 'builder']) {
  check(`the list marks ${name}`, (await row(p, name).textContent()).includes('waiting for an answer') && (await row(p, name).locator('.mdot.st-question').count()) === 1, await row(p, name).textContent());
}
await row(p, 'w1').click();
check('the line under the name says it', await until(async () => (await p.textContent('#state')) === 'waiting for an answer in its terminal'), await p.textContent('#state'));
// The terminal shows beside the chat by default: the question is in view.
if (await p.isVisible('#termside')) {
  check('no bar with the terminal beside the chat', await p.isHidden('#askbar'));
  await p.click('#termside-hide');
}
check('the bar says who waits and what that does', (await p.isVisible('#askbar')) && (await bar(p)).includes('w1 is waiting for an answer') && (await bar(p)).includes('Messages wait until it is answered'), await bar(p));
check('a message can still be written', await p.isEnabled('#text'));
check('the bar is just over the message box', await placed(p));
await shot(p, 'computer');
await p.click('#askbar-open');
check('its button opens the terminal beside the chat', await p.isVisible('#termside'));
check('and the bar makes way for it', await p.isHidden('#askbar'));
await p.click('#termside-hide');
await p.click('#rooms button');
check('a group names the agent, with no button', (await p.isVisible('#askbar')) && (await bar(p)).includes('w1 is waiting') && !(await p.isVisible('#askbar-open')), await bar(p));
await row(p, 'builder').click();
check('an agent of another instance', (await p.isVisible('#askbar')) && (await bar(p)).includes('builder is waiting') && (await p.textContent('#memberline')).includes('waiting for an answer'), await p.textContent('#memberline'));
await p.click('#askbar-open');
check('its button opens the Terminal tab', (await p.getAttribute('#tabterm', 'aria-selected')) === 'true' && (await p.isHidden('#askbar')));
await p.click('#tabchat');
await row(p, 'w1').click();
check('back on w1', await until(() => p.isVisible('#askbar')));
wide.at.now = world('operator', '');
await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
check('once answered it all goes by itself', await until(async () => (await p.isHidden('#askbar')) && (await p.textContent('#state')) === 'idle' && !(await p.textContent('#direct')).includes('waiting'), 20000), await p.textContent('#direct'));

// ---- a refused credential: the word in the list and under the name ----
wide.at.now = world('operator', 'refused');
await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
check('refused: under the name, with no bar', (await until(async () => (await p.textContent('#state')) === 'Claude login refused', 20000)) && (await p.isHidden('#askbar')), await p.textContent('#state'));
for (const name of ['w1', 'builder']) {
  check(`refused: the list marks ${name}`, (await row(p, name).textContent()).includes('Claude login refused') && (await row(p, name).locator('.mdot.st-refused').count()) === 1, await row(p, name).textContent());
}
await shot(p, 'refused');

// ---- a phone ----
const phone = await open('operator', { viewport: { width: 390, height: 800 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true });
p = phone.page;
await shot(p, 'phone-list');
await row(p, 'w1').tap();
check('phone: the bar shows, within the screen', (await until(() => p.isVisible('#askbar'))) && (await fits(p)) && (await placed(p)));
await shot(p, 'phone');
await p.tap('#text');
await p.setViewportSize({ width: 390, height: 440 });
await until(() => p.evaluate(() => document.body.classList.contains('keyboard')), 1000);
const left = await p.evaluate(() => document.querySelector('#scroll').getBoundingClientRect().height);
check('phone: the messages keep room over the keyboard', left >= 160 && (await p.isVisible('#askbar-open')), left);
await shot(p, 'phone-keyboard');
await p.setViewportSize({ width: 390, height: 800 });
await p.tap('#askbar-open');
check('phone: its button opens the terminal', (await p.getAttribute('#tabterm', 'aria-selected')) === 'true' && (await p.isHidden('#askbar')));

// ---- a contact has no terminal to answer in ----
const contact = await open('contact', { viewport: { width: 1200, height: 800 } });
await row(contact.page, 'w1').click();
await contact.page.waitForSelector('#composer:not([hidden])');
check('a contact gets no bar', await contact.page.isHidden('#askbar'));
await browser.close();

check('no page error', errors.length === 0, errors);
const failed = Object.entries(checks).filter(([, c]) => !c.ok);
console.log(JSON.stringify({ pass: failed.length === 0, checks }, null, 1));
process.exit(failed.length === 0 ? 0 : 1);
