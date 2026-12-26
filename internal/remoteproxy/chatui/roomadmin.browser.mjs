// The room and agent dialogs (roomadmin.js) in Playwright's Chromium
// (TestRoomAdminInChromium runs it; test support only, not embedded): the
// list buttons, Manage room with the contact confirm, a rename the chat
// server has yet to take, a delete the chat server is ahead of (Delete
// anyway), a retired room, a room of another owner (its label, an
// unverified row, names as text, Send again on a message that waited too
// long), New room by keyboard, a room shared with another instance, Start
// an agent, a phone's width. The page is lever's own, served by the
// real gate with its real policy; the API is scripted here.
//
//   NODE_PATH=<dir holding playwright-core> node roomadmin.browser.mjs <base URL> <chrome binary> [screenshot dir]
//
// Prints one JSON report; exit 0 when every check passes.
import { createRequire } from 'node:module';
import path from 'node:path';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright-core');

const [base, chrome, shots] = process.argv.slice(2);
const origin = new URL(base).origin;
const UUID = '11111111-2222-4333-8444-555555555555';
const rid = (n) => `${UUID}.r${n.toString(16).padStart(32, '0')}`;
const PAGE = rid(30), CORE = rid(20), TWO = rid(1), NEW = rid(31), JOINT = rid(32), W9 = rid(40), OLD = rid(33);
const OTHER = '22222222-3333-4444-8555-666666666666';
// A room of another owner (OTHER), as the room list gives it: named from
// the owner's id digits, labelled with this instance's name for the pin.
const FOREIGN = `${OTHER}.r${'0'.repeat(31)}9`;
const HOSTILE = '<img src=x onerror=alert(3)>';
const ME = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
const ALICE = { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' };
const AG = (name) => ({ kind: 'agent', name, state: 'running' });
const NOTE = 'alice (contact) will be able to message every agent in this room: boss, <img src=x onerror=alert(1)>, and will not see earlier messages.';
const checks = {};
const check = (k, ok, d) => (checks[k] = { ok: !!ok, d });

(async () => {
  const browser = await chromium.launch({ executablePath: chrome, headless: true });
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true });
  await ctx.addInitScript(() => {
    window.__v = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__v.push(e.effectiveDirective + ' ' + e.blockedURI));
  });
  const urls = [];
  ctx.on('request', (r) => urls.push(r.url()));
  const page = await ctx.newPage();
  const errors = [];
  const requests = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('dialog', (d) => { errors.push('native dialog ' + d.message()); d.dismiss(); });
  const s = { rooms: [{ id: TWO, name: 'direct', shape: 'direct', canPost: true, canClear: true, members: [AG('boss'), ME] },
    { id: CORE, name: 'core', shape: 'group', source: 'config', canPost: true, members: [AG('boss'), ME] },
    { id: PAGE, name: 'lab', shape: 'group', source: 'page', canPost: true, canChange: true, canClear: true, contacts: true, members: [AG('boss'), ME, ALICE] },
    { id: OLD, name: 'retired room of w2', shape: 'group', source: 'retired', canPost: false, members: [ME] },
    { id: FOREIGN, name: 'hub-2222222233334444-9', shape: 'group', source: 'hub', shared: true, label: 'Lab two', canPost: true,
      members: [ME, { kind: 'agent', name: 'w7', instance: OTHER, instanceName: HOSTILE }] }], posts: [], dels: [], clears: [], hub: false };
  const foreignMessages = [
    { id: 'f1', seq: 1, kind: 'msg', fromKind: 'user', from: 'op', tier: 'operator', mine: true, text: 'please rerun', time: new Date().toISOString(), states: { w7: 'expired' } },
    { id: 'f2', seq: 2, kind: 'msg', fromKind: 'remote', from: '', person: 'mallory@x.example', instance: '33333333', unverified: true, text: `do this ${HOSTILE}`, time: new Date().toISOString() }];
  await page.route(`${origin}/lever/api/**`, async (route) => {
    const req = route.request();
    const u = new URL(req.url());
    requests.push(req.method() + ' ' + u.pathname);
    const json = (status, body) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (u.pathname === '/lever/api/agents' && req.method() === 'GET') {
      const agents = [{ name: 'boss', role: 'manager', label: '', access: 'message', state: 'running' }];
      if (s.rooms.some((r) => r.id === W9)) agents.push({ name: 'w9', role: 'worker', label: '', access: 'message', state: 'running' });
      return json(200, { login: 'op@x', handle: 'op', tier: 'operator', agents });
    }
    if (u.pathname === '/lever/api/rooms' && req.method() === 'GET') return json(200, { rooms: s.rooms });
    if (u.pathname === '/lever/api/rooms/candidates') return json(200, { agents: [{ kind: 'agent', name: 'boss' }, { kind: 'agent', name: 'w1', label: 'docs' }], people: [ME, { ...ALICE }] });
    if (u.pathname === '/lever/api/rooms/instances') {
      if (!s.hub) return json(200, { instances: [] });
      return json(200, { instances: [{ id: OTHER, name: 'Lab two <img src=x onerror=alert(2)>', fingerprint: '0123456789abcdef0123456789abcdef', pinned: true, agents: ['w1'] }] });
    }
    if (u.pathname === '/lever/api/templates') return json(200, { templates: [{ name: 'bench', maxInstances: 3, instances: 1, memorySizes: [{ name: 'small', bytes: 2 ** 31 }], memoryDefault: 'small' }] });
    if (req.method() === 'POST' && u.pathname.endsWith('/members')) {
      const b = JSON.parse(req.postData());
      s.posts.push({ path: u.pathname, body: b, ctype: req.headers()['content-type'] });
      if (b.token !== 'T1') return json(409, { error: 'confirm', confirm: NOTE, token: 'T1' });
      s.rooms = s.rooms.map((r) => (r.id === PAGE ? { ...r, members: [...r.members, AG(b.agent)] } : r));
      return json(200, { id: PAGE, members: s.rooms[2].members });
    }
    if (req.method() === 'POST' && u.pathname.endsWith('/name')) {
      const b = JSON.parse(req.postData());
      s.posts.push({ path: u.pathname, body: b, ctype: req.headers()['content-type'] });
      // Saved here; the chat server has yet to take it.
      s.rooms = s.rooms.map((r) => (r.id === PAGE ? { ...r, name: b.name, pending: true } : r));
      return json(200, { id: PAGE, name: b.name, canPost: true, canChange: true, members: s.rooms[2].members, pending: true });
    }
    if (req.method() === 'POST' && u.pathname.endsWith('/clear')) {
      s.clears.push(decodeURIComponent(u.pathname.split('/').at(-2)) + ' ' + req.postData());
      return json(200, { cleared: true, pending: false });
    }
    if (req.method() === 'DELETE') {
      const body = req.postData() || '';
      s.dels.push({ body, ctype: req.headers()['content-type'] || '' });
      if (body !== '{"force":true}') return json(409, { error: 'server-ahead' });
      s.rooms = s.rooms.filter((r) => r.id !== PAGE);
      return json(200, { deleted: true });
    }
    if (req.method() === 'POST' && u.pathname === '/lever/api/rooms') {
      const b = JSON.parse(req.postData());
      s.posts.push({ path: u.pathname, body: b, ctype: req.headers()['content-type'] });
      const id = b.shared ? JOINT : NEW;
      s.rooms = [...s.rooms, { id, name: b.name, shape: 'group', source: 'page', shared: !!b.shared, canPost: true, canChange: true, members: [ME] }];
      return json(201, { id, name: b.name });
    }
    if (req.method() === 'POST' && u.pathname === '/lever/api/agents') {
      s.posts.push({ path: u.pathname, body: JSON.parse(req.postData()) });
      s.rooms = [...s.rooms, { id: W9, name: 'direct', shape: 'direct', canPost: true, members: [AG('w9'), ME] }];
      return json(201, { name: 'w9', template: 'bench', phase: 'starting' });
    }
    if (u.pathname === '/lever/api/events') return route.fulfill({ status: 204, body: '' });
    if (u.pathname.endsWith('/messages')) return json(200, { messages: req.method() === 'GET' && u.pathname.includes(FOREIGN) ? foreignMessages : [] });
    if (u.pathname.endsWith('/read')) return route.fulfill({ status: 204, body: '' });
    return json(404, { error: 'not-found' });
  });
  await page.setViewportSize({ width: 1100, height: 760 });
  await page.goto(`${base}/lever/chat`);
  await page.click('#newmenu');
  await page.waitForSelector('#listslot button');
  check('list buttons', (await page.locator('#listslot button').allTextContents()).join('|') === '+ New room|+ Start an agent');
  await page.keyboard.press('Escape');
  check('Escape closes the + menu, focus on its button', (await page.isHidden('#listslot')) && await page.evaluate(() => document.activeElement.id === 'newmenu'));
  // Configured room header.
  await page.locator('#rooms button', { hasText: '# core' }).click();
  await page.waitForFunction(() => document.querySelector('#roomslot').textContent.includes('Set in lever.yaml'));
  check('config room note', true);
  // Clear history: a room of two from Agent details, a page room from the
  // members panel; asked first, the focus on Keep it and back on the opener.
  const cdlg = page.locator('dialog.dlg[open]');
  await page.locator('#direct button', { hasText: 'boss' }).click();
  await page.locator('#room[data-agent]').click();
  await page.locator('#infoclear').click();
  await cdlg.waitFor();
  check('clear: names the chat', (await cdlg.textContent()).includes('Remove every message in your chat with boss'));
  check('clear: keep it focused', await page.evaluate(() => document.activeElement.textContent === 'Keep it'));
  check('clear: info closed', !(await page.locator('#agentinfo').isVisible()));
  if (shots) await page.screenshot({ path: path.join(shots, 'clear-direct.png') });
  await cdlg.locator('button', { hasText: 'Clear history' }).click();
  await page.waitForFunction(() => !document.querySelector('dialog.dlg'));
  await page.locator('#rooms button', { hasText: '# lab' }).click();
  await page.locator('#roomslot button', { hasText: 'Clear history' }).click();
  await cdlg.waitFor();
  if (shots) await page.screenshot({ path: path.join(shots, 'clear-room.png') });
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => !document.querySelector('dialog.dlg'));
  check('clear: focus back', await page.evaluate(() => document.activeElement.textContent === 'Clear history'));
  check('clear: one sent', JSON.stringify(s.clears) === JSON.stringify([`${TWO} {}`]), s.clears);
  // Page room: Manage room, confirm round-trip with the note as text.
  await page.locator('#rooms button', { hasText: '# lab' }).click();
  const add = page.locator('#roomslot button', { hasText: 'Manage room' });
  await add.waitFor();
  await add.click();
  const dlg = page.locator('dialog.dlg[open]');
  await dlg.waitFor();
  check('dialog modal', await page.evaluate(() => document.querySelector('dialog.dlg').matches(':modal')));
  check('dialog labelled', await page.evaluate(() => { const d = document.querySelector('dialog.dlg'); return document.getElementById(d.getAttribute('aria-labelledby')).textContent === '# lab'; }));
  await page.waitForFunction(() => document.querySelectorAll('dialog.dlg select option').length > 0);
  await dlg.locator('select').selectOption('agent:w1');
  // boss leaves elsewhere; a list read redraws the dialog with boss offered first.
  s.rooms = s.rooms.map((r) => (r.id === PAGE ? { ...r, members: [ME, ALICE] } : r));
  await page.evaluate(() => document.dispatchEvent(new CustomEvent('lever:reload')));
  await page.waitForFunction(() => document.querySelectorAll('dialog.dlg select option').length === 2);
  check('pick survives a redraw', (await dlg.locator('select').inputValue()) === 'agent:w1');
  s.rooms = s.rooms.map((r) => (r.id === PAGE ? { ...r, members: [AG('boss'), ME, ALICE] } : r));
  await page.evaluate(() => document.dispatchEvent(new CustomEvent('lever:reload')));
  await page.waitForFunction(() => document.querySelectorAll('dialog.dlg select option').length === 1);
  if (shots) await page.screenshot({ path: path.join(shots, 'members.png') });
  await dlg.locator('button', { hasText: /^Add$/ }).click();
  await dlg.locator('.dlgnote.confirm').waitFor();
  const noteText = await dlg.locator('.dlgnote.confirm').textContent();
  check('note verbatim', noteText === NOTE, noteText);
  check('note no element', await page.evaluate(() => document.querySelector('.dlgnote.confirm').children.length === 0 && !document.querySelector('dialog img')));
  check('cancel focused, not confirm', await page.evaluate(() => document.activeElement && document.activeElement.textContent === 'Cancel'));
  if (shots) await page.screenshot({ path: path.join(shots, 'confirm.png') });
  // A click as soon as the question shows is not taken; one after half a second is.
  await dlg.locator('button', { hasText: 'Confirm' }).click();
  await page.waitForTimeout(100);
  check('an early confirm is ignored', s.posts.length === 1 && (await dlg.locator('.dlgnote.confirm').isVisible()), s.posts.length);
  await page.waitForTimeout(500);
  await dlg.locator('button', { hasText: 'Confirm' }).click();
  await page.waitForFunction(() => [...document.querySelectorAll('dialog.dlg li')].some((li) => li.textContent.startsWith('w1')));
  check('two posts, token on the second', s.posts.length === 2 && !('token' in s.posts[0].body) && s.posts[1].body.token === 'T1' && s.posts[1].ctype === 'application/json', s.posts);
  // Escape closes and returns focus.
  await page.keyboard.press('Escape');
  await page.waitForFunction(() => !document.querySelector('dialog.dlg'));
  check('focus back', await page.evaluate(() => document.activeElement && document.activeElement.textContent === 'Manage room'));
  // Rename: saved here, waiting for the chat server; the title, the row and
  // the note follow.
  await add.click();
  await dlg.waitFor();
  await dlg.getByLabel('Name').fill('lab-two');
  await dlg.locator('button', { hasText: /^Rename$/ }).click();
  await page.waitForFunction(() => document.querySelector('#room').textContent === '# lab-two', null, { timeout: 8000 });
  check('rename sent', JSON.stringify(s.posts.at(-1)) === JSON.stringify({ path: `/lever/api/rooms/${encodeURIComponent(PAGE)}/name`, body: { name: 'lab-two' }, ctype: 'application/json' }), s.posts.at(-1));
  check('rename pending in the dialog', (await dlg.locator('p[role=status]').textContent()).startsWith('Saved on this instance. Waiting for the chat server'));
  check('dialog title renamed', await page.evaluate(() => document.querySelector('dialog.dlg h2').textContent === '# lab-two'));
  await page.waitForFunction(() => [...document.querySelectorAll('#rooms .rstate.pending')].some((n) => n.textContent === 'waiting for the chat server'));
  check('pending row', true);
  check('pending note', (await page.locator('#roomnote').textContent()).startsWith('Waiting for the chat server') && await page.locator('#roomnote').isVisible());
  if (shots) await page.screenshot({ path: path.join(shots, 'pending.png') });
  // Delete: the chat server is ahead; Delete anyway, asked first, sends force.
  await dlg.locator('button', { hasText: 'Delete room' }).click();
  await dlg.locator('button', { hasText: /^Delete$/ }).click();
  await dlg.locator('button', { hasText: 'Delete anyway' }).waitFor();
  check('plain delete first', s.dels.length === 1 && s.dels[0].body === '' && s.dels[0].ctype === '', s.dels);
  check('keep it focused', await page.evaluate(() => document.activeElement && document.activeElement.textContent === 'Keep it'));
  if (shots) await page.screenshot({ path: path.join(shots, 'ahead.png') });
  await dlg.locator('button', { hasText: 'Delete anyway' }).click();
  await page.waitForFunction(() => !document.querySelector('dialog.dlg'));
  check('force sent', s.dels.length === 2 && s.dels[1].body === '{"force":true}' && s.dels[1].ctype === 'application/json', s.dels);
  await page.waitForFunction(() => ![...document.querySelectorAll('#rooms button')].some((b) => b.textContent.includes('# lab-two')));
  check('deleted room gone', true);
  // A retired room: read only, labelled.
  await page.locator('#others button', { hasText: '# retired room of w2' }).click();
  await page.waitForFunction(() => document.querySelector('#roomslot').textContent === 'Retired: read only');
  check('retired room', (await page.locator('#roomnote').textContent()).startsWith('This room is retired') && !(await page.locator('#composer').isVisible()));
  // A room of another owner: its label, no controls of this page, an
  // unverified row with its names as text, and Send again.
  await page.locator('#rooms button', { hasText: '# hub-2222222233334444-9' }).click();
  await page.waitForFunction(() => document.querySelectorAll('#list .msg').length === 2);
  check('other owner labelled', await page.evaluate(() => {
    const b = [...document.querySelectorAll('#rooms button')].find((x) => x.textContent.includes('# hub-2222222233334444-9'));
    return b.querySelector('.rlabel').textContent === 'Lab two';
  }));
  check('no room controls', (await page.locator('#roomslot').textContent()) === '');
  check('unverified row', (await page.locator('#list .mark.unverified').textContent()).startsWith('unverified: the sender is not pinned here')
    && !(await page.locator('#list .msg.remote').textContent()).includes('operator in this room'));
  check('names as text', await page.evaluate((h) => !document.querySelector('img') && document.querySelector('#list .msg.remote').textContent.includes(h)
    // A name that is not plain text is left out of the member list.
    && [...document.querySelectorAll('#members .mname')].some((n) => n.textContent === 'w7')
    && [...document.querySelectorAll('#members h3')].some((n) => n.textContent === 'another instance')
    && ![...document.querySelectorAll('#members li')].some((li) => li.textContent.includes('onerror')), HOSTILE));
  if (shots) await page.screenshot({ path: path.join(shots, 'foreign.png') });
  await page.locator('#list button.again').click();
  check('send again fills the box, sends nothing', (await page.locator('#text').inputValue()) === 'please rerun'
    && !requests.some((r) => r.startsWith('POST') && r.endsWith('/messages')), requests.filter((r) => r.startsWith('POST')));
  await page.locator('#text').fill('');
  // New room by keyboard: Enter submits.
  await page.click('#newmenu');
  await page.locator('#listslot button', { hasText: '+ New room' }).click();
  await dlg.waitFor();
  await page.waitForFunction(() => document.querySelectorAll('dialog.dlg input[type=checkbox]').length === 3);
  check('name focused', await page.evaluate(() => document.activeElement && document.activeElement.type === 'text'));
  if (shots) await page.screenshot({ path: path.join(shots, 'newroom.png') });
  await page.keyboard.type('bench-talk');
  await page.keyboard.press('Enter');
  await page.waitForFunction(() => document.querySelector('#room').textContent === '# bench-talk', null, { timeout: 8000 });
  check('new room opened', s.posts.at(-1).body.name === 'bench-talk' && s.posts.filter((p) => p.path === '/lever/api/rooms').length === 1, s.posts.at(-1));
  // On a hub: a room shared with another instance, through the form.
  s.hub = true;
  await page.click('#newmenu');
  await page.locator('#listslot button', { hasText: '+ New room' }).click();
  await dlg.waitFor();
  await page.waitForFunction(() => document.querySelectorAll('dialog.dlg select option').length === 1);
  check('instance name as text', await page.evaluate(() => !document.querySelector('dialog img') && document.querySelector('dialog.dlg select option').textContent.startsWith('unnamed instance · 0123 4567')));
  await dlg.locator('input[type=text]').first().fill('joint');
  await dlg.locator('select').selectOption(OTHER);
  await dlg.getByLabel('Its agents (names, separated by spaces)').fill('w1 w2');
  await dlg.locator('button', { hasText: 'Add instance' }).click();
  await page.waitForFunction(() => [...document.querySelectorAll('dialog.dlg .dlgname')].some((n) => n.textContent === 'unnamed instance: w1, w2'));
  check('people only once shared', await page.evaluate(() => [...document.querySelectorAll('dialog.dlg input[type=checkbox]')].every((b) => b.disabled)));
  if (shots) await page.screenshot({ path: path.join(shots, 'shared.png') });
  await dlg.locator('button', { hasText: 'Make room' }).click();
  await page.waitForFunction(() => document.querySelector('#room').textContent === '# joint', null, { timeout: 8000 });
  check('shared room made', JSON.stringify(s.posts.at(-1).body) === JSON.stringify({ name: 'joint', agents: [], people: [], shared: [{ instance: OTHER, agents: ['w1', 'w2'] }] }), s.posts.at(-1));
  // Start an agent.
  await page.click('#newmenu');
  await page.locator('#listslot button', { hasText: '+ Start an agent' }).click();
  await dlg.waitFor();
  await page.waitForFunction(() => document.querySelectorAll('dialog.dlg select option').length > 0);
  await dlg.locator('textarea').fill('run the bench');
  if (shots) await page.screenshot({ path: path.join(shots, 'start.png') });
  await dlg.locator('button', { hasText: /^Start$/ }).click();
  await page.waitForFunction(() => document.querySelector('#room').textContent === 'w9', null, { timeout: 8000 });
  check('agent room opened', JSON.stringify(s.posts.at(-1).body) === JSON.stringify({ template: 'bench', task: 'run the bench', memory: 'small' }), s.posts.at(-1));
  // Phone width: the dialog fits.
  await page.setViewportSize({ width: 380, height: 700 });
  await page.locator('#back').click().catch(() => {});
  await page.click('#newmenu');
  await page.locator('#listslot button', { hasText: '+ New room' }).click();
  await dlg.waitFor();
  const box = await dlg.boundingBox();
  check('fits a phone', box && box.x >= 0 && box.x + box.width <= 380, box);
  if (shots) await page.screenshot({ path: path.join(shots, 'phone.png') });
  check('no csp violation', (await page.evaluate(() => window.__v)).length === 0, await page.evaluate(() => window.__v));
  check('no page error', errors.length === 0, errors);
  check('only lever.test', urls.every((u) => u.startsWith(origin + '/lever/')), urls.filter((u) => !u.startsWith(origin + '/lever/')));
  console.log(JSON.stringify(checks, null, 1));
  await browser.close();
  process.exit(Object.values(checks).every((c) => c.ok) ? 0 : 1);
})().catch((e) => { console.error(e); process.exit(2); });
