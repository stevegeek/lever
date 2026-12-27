// The room and agent dialogs (roomadmin.js) on the fake browser, beside
// chat.js as chat.html loads them.
import test from 'node:test';
import assert from 'node:assert/strict';
import { load, tick } from './fakebrowser.mjs';
import { AHEAD, ASK_GUARD_MS, CLEAR_FACTS, HOLD_MS, KEPT, PENDING, candidatesOf, confirmOf, instancesOf, offerLine, membersOf, refusalText, ROOM_WORDS, SPAWN_WORDS, templatesOf, templateText } from './roomadmin.js';

// The page's clock, moved on by a test: a question's Confirm takes no click
// in its first ASK_GUARD_MS.
const realNow = Date.now;
let skew = 0;
Date.now = () => realNow() + skew;
const wait = (ms) => {
  skew += ms;
};

const UUID = '11111111-2222-4333-8444-555555555555';
const rid = (n) => `${UUID}.r${n.toString(16).padStart(32, '0')}`;
const TWO = rid(1); // the login's room of two with boss
const CORE = rid(20); // a configured room
const PAGE = rid(30); // a page room
const NEW = rid(31); // the room a create makes
const W9 = rid(40); // the room of two with a started agent

const ME = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
const ALICE = { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' };
const AG = (name) => ({ kind: 'agent', name, state: 'running' });
const two = (agent, id) => ({ id, name: 'direct', shape: 'direct', canPost: true, members: [AG(agent), ME] });
const core = { id: CORE, name: 'core', shape: 'group', source: 'config', canPost: true, members: [AG('boss'), ME] };
const pageRoom = (over = {}) => ({ id: PAGE, name: 'lab', shape: 'group', source: 'page', canPost: true, canChange: true, members: [AG('boss'), ME, ALICE], contacts: true, ...over });

const NOTE = 'alice (contact) will be able to message every agent in this room: boss, <b>w1</b>, and will not see earlier messages.';
const confirm = (token, note = NOTE) => ({ status: 409, body: { error: 'confirm', confirm: note, token } });
const refuse = (status, error) => ({ status, body: { error } });

const candidates = { agents: [{ kind: 'agent', name: 'boss', role: 'manager' }, { kind: 'agent', name: 'w1', label: 'docs <i>pass</i>', role: 'worker' }],
  people: [{ kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' }, { kind: 'user', handle: 'op2', tier: 'operator', login: 'op2@x' },
    { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' }] };
const templates = { templates: [
  { name: 'bench', maxInstances: 3, instances: 1, maxRunning: 2, running: 1, memorySizes: [{ name: 'small', bytes: 2 * 2 ** 30 }, { name: 'large', bytes: 8 * 2 ** 30 }], memoryDefault: 'large' },
  { name: 'full', maxInstances: 1, instances: 1, maxRunning: 1, running: 1 }] };

// hub is a scripted proxy. s.rooms is the room list it answers; each admin
// route answers from the matching function, which may change s.rooms.
function hub(over = {}) {
  const s = {
    tier: 'operator',
    rooms: [two('boss', TWO), core, pageRoom()],
    candidates: () => ({ status: 200, body: candidates }),
    // No other instance pinned, unless a test says otherwise.
    instances: () => ({ status: 200, body: { instances: [] } }),
    templates: () => ({ status: 200, body: templates }),
    create: () => ({ status: 201, body: { id: NEW, name: 'new', kind: 'page', source: 'page', canPost: true, canChange: true, members: [ME] } }),
    add: () => ({ status: 200, body: { ...pageRoom(), members: [AG('boss'), ME, ALICE, AG('w1')] } }),
    remove: (body) => {
      const keep = (m) => (body.agent ? m.name !== body.agent : m.login !== body.person);
      s.rooms = s.rooms.map((r) => (r.id === PAGE ? { ...r, members: r.members.filter(keep) } : r));
      return { status: 200, body: { ...pageRoom(), members: s.rooms.find((r) => r.id === PAGE).members } };
    },
    del: () => ({ status: 200, body: { deleted: true } }),
    rename: (body) => {
      s.rooms = s.rooms.map((r) => (r.id === PAGE ? { ...r, name: body.name } : r));
      return { status: 200, body: { ...pageRoom(), name: body.name } };
    },
    spawn: () => ({ status: 201, body: { name: 'w9', template: 'bench', phase: 'starting' } }),
    ...over,
  };
  const fn = (method, path, body) => {
    if (path === '/lever/api/agents' && method === 'GET') {
      const agents = [{ name: 'boss', role: 'manager', label: '', access: 'message', state: 'running' }];
      if (s.rooms.some((r) => r.id === W9)) agents.push({ name: 'w9', role: 'worker', label: '', access: 'message', state: 'running' });
      return { status: 200, body: { login: s.tier === 'contact' ? 'alice@x' : 'op@x', handle: s.tier === 'contact' ? 'alice' : 'op', tier: s.tier, agents } };
    }
    if (path === '/lever/api/rooms' && method === 'GET') return { status: 200, body: { rooms: s.rooms } };
    if (path === '/lever/api/rooms/candidates') return s.candidates();
    if (path === '/lever/api/rooms/instances') return s.instances();
    if (path === '/lever/api/templates') return s.templates();
    if (path === '/lever/api/rooms' && method === 'POST') return s.create(body);
    if (path === '/lever/api/agents' && method === 'POST') return s.spawn(body);
    if (method === 'DELETE') return s.del(path, body);
    if (path.endsWith('/members/remove')) return s.remove(body, path);
    if (path.endsWith('/members')) return s.add(body, path);
    if (path.endsWith('/name')) return s.rename(body, path);
    if (path.endsWith('/clear')) return s.clear(body, path);
    if (path.endsWith('/read')) return { status: 204, body: '' };
    return { status: 200, body: { messages: [] } };
  };
  fn.s = s;
  return fn;
}

const start = (h, open) => load(h, { scripts: ['roomadmin.js'], store: open ? { 'lever-chat-open': open } : {} });

// Tree helpers over the fake DOM.
function all(node, pred, out = []) {
  if (pred(node)) out.push(node);
  for (const c of node.children || []) all(c, pred, out);
  return out;
}
const textOf = (n) => n.textContent;
const buttons = (node) => all(node, (n) => n.tag === 'button' && !n.hidden && !hiddenUp(n));
function hiddenUp(n) {
  for (let p = n.parentNode; p; p = p.parentNode) if (p.hidden) return true;
  return false;
}
const btn = (node, text) => {
  const b = buttons(node).find((x) => textOf(x) === text);
  if (!b) throw new Error(`no button ${text} in ${buttons(node).map(textOf).join(', ')}`);
  return b;
};
const dialogOf = (env) => env.document.body.children.find((n) => n.tag === 'dialog' && n.open) || null;
const listButtons = (env) => buttons(env.document.getElementById('listslot')).map(textOf);
const slotText = (env) => env.document.getElementById('roomslot').textContent;
async function click(b) {
  assert.equal(b.disabled, false, `${textOf(b)} is disabled`);
  b.dispatch('click');
  await tick(5);
}
// confirmLater presses a question's Confirm once it takes a click.
async function confirmLater(d) {
  wait(ASK_GUARD_MS);
  await click(btn(d, 'Confirm'));
}
const posts = (env, path) => env.calls.filter((c) => c.method !== 'GET' && (!path || c.path === path || c.path.endsWith(path)));
const errorLine = (d) => all(d, (n) => n.tag === 'p' && n.className === 'error')[0];
const askNote = (d) => all(d, (n) => n.className === 'dlgnote confirm')[0];
const askBox = (d) => askNote(d).parentNode;
const checks = (d) => all(d, (n) => n.tag === 'input' && n.type === 'checkbox');
const inputs = (d, tag) => all(d, (n) => n.tag === tag);

test('an operator gets the controls; a contact gets none and makes no request for them', async () => {
  const env = await start(hub(), CORE);
  assert.deepEqual(listButtons(env), ['+ New room', '+ Start an agent']);
  assert.equal(slotText(env), 'Set in lever.yaml');
  await env.clickRoom('# lab');
  assert.deepEqual(buttons(env.els.roomslot).map(textOf), ['Manage room']);
  await env.clickRoom('boss');
  assert.equal(slotText(env), '');

  const h = hub({ tier: 'contact' });
  h.s.rooms = [pageRoom({ canChange: false, members: [AG('boss'), { ...ALICE, login: undefined }] })];
  const c = await start(h, PAGE);
  assert.deepEqual(listButtons(c), []);
  assert.equal(slotText(c), '');
  // The contact's own page room (chat.js's word) still shows nothing.
  c.document.dispatch('lever:room', { detail: { ...pageRoom(), tier: 'contact' } });
  assert.equal(slotText(c), '');
  assert.deepEqual(c.calls.filter((x) => /candidates|templates/.test(x.path) || x.method !== 'GET' && !x.path.endsWith('/read')), []);
});

test('the header controls are built once per room, so a list read keeps the focus', async () => {
  const env = await start(hub(), PAGE);
  const b = btn(env.els.roomslot, 'Manage room');
  await env.poll();
  assert.equal(btn(env.els.roomslot, 'Manage room'), b);
});

test('+ New room: the candidates, a name checked first, then the room is made and opened', async () => {
  const h = hub();
  h.s.create = (body) => {
    h.s.rooms = [...h.s.rooms, { id: NEW, name: body.name, shape: 'group', source: 'page', canPost: true, canChange: true, members: [ME] }];
    return { status: 201, body: { id: NEW, name: body.name, canPost: true, canChange: true, members: [ME] } };
  };
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  assert.ok(d, 'a dialog is open');
  assert.equal(d.attrs['aria-labelledby'], d.children[0].id);
  assert.equal(textOf(d.children[0]), 'New room');
  // Names as text; the reader is not offered, a contact is marked.
  const labels = all(d, (n) => n.tag === 'label' && n.className === 'dlgcheck').map(textOf);
  assert.deepEqual(labels, ['boss', 'w1docs <i>pass</i>', 'op2op2@x', 'alice (contact)alice@x']);
  assert.ok(all(d, (n) => n.text === 'docs <i>pass</i>').length === 1);
  const [name] = inputs(d, 'input').filter((n) => n.type === 'text');
  // A bad name is refused here.
  name.value = 'Not A Name';
  await click(btn(d, 'Make room'));
  assert.equal(posts(env).length, 0);
  assert.match(textOf(errorLine(d)), /^The room was not made: that name is not allowed/);
  name.value = 'new';
  const boxes = checks(d);
  boxes[1].checked = true; // w1
  boxes[2].checked = true; // op2
  await click(btn(d, 'Make room'));
  const [p] = posts(env, '/lever/api/rooms');
  assert.deepEqual(p.body, { name: 'new', agents: ['w1'], people: ['op2@x'] });
  assert.equal(p.headers['Content-Type'], 'application/json');
  assert.equal(dialogOf(env), null);
  await env.runTimers();
  assert.equal(env.els.room.textContent, '# new');
});

test('the contact confirm: the broker\'s question shown as text, resent only with its token', async () => {
  const h = hub();
  const seen = [];
  h.s.create = (body) => {
    seen.push(body);
    return body.token === 'T1' ? { status: 201, body: { id: NEW } } : confirm('T1');
  };
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  let d = dialogOf(env);
  inputs(d, 'input').find((n) => n.type === 'text').value = 'lab2';
  checks(d)[3].checked = true; // alice
  await click(btn(d, 'Make room'));
  assert.deepEqual(seen, [{ name: 'lab2', agents: [], people: ['alice@x'] }]);
  // Shown verbatim, as one text, with nothing parsed out of it.
  const note = askNote(d);
  assert.equal(note.text, NOTE);
  assert.deepEqual(note.children, []);
  assert.equal(note.attrs.role, 'alert');
  assert.equal(askBox(d).hidden, false);
  assert.equal(btn(d, 'Make room').disabled, true);
  // Cancel sends nothing and forgets the token.
  await click(btn(d, 'Cancel'));
  assert.equal(askBox(d).hidden, true);
  assert.equal(seen.length, 1);
  await click(btn(d, 'Make room'));
  assert.equal(seen[1].token, undefined);
  await confirmLater(d);
  assert.deepEqual(seen[2], { name: 'lab2', agents: [], people: ['alice@x'], token: 'T1' });
  assert.equal(seen.length, 3);
  assert.equal(dialogOf(env), null);

  // An edit after the question drops the token: the next request has none.
  await click(btn(env.els.listslot, '+ New room'));
  d = dialogOf(env);
  inputs(d, 'input').find((n) => n.type === 'text').value = 'lab3';
  checks(d)[3].checked = true;
  await click(btn(d, 'Make room'));
  assert.equal(askBox(d).hidden, false);
  d.children[1].dispatch('change');
  assert.equal(askBox(d).hidden, true);
  await click(btn(d, 'Make room'));
  assert.equal(seen.at(-1).token, undefined);
});

test('an expired token is asked again with a fresh one; a confirm with no usable token sends none', async () => {
  const h = hub();
  const seen = [];
  h.s.create = (body) => {
    seen.push(body.token);
    if (body.token === 'T2') return { status: 201, body: { id: NEW } };
    return confirm(body.token ? 'T2' : 'T1', body.token ? `${NOTE} again` : NOTE);
  };
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  inputs(d, 'input').find((n) => n.type === 'text').value = 'lab2';
  await click(btn(d, 'Make room'));
  const again = all(d, (n) => n.className === 'dlghint' && /Asked again/.test(n.text))[0];
  assert.equal(again.hidden, true);
  await confirmLater(d);
  // T1 went stale: the broker asks again, and the page waits.
  assert.deepEqual(seen, [undefined, 'T1']);
  assert.equal(askNote(d).text, `${NOTE} again`);
  assert.equal(again.hidden, false);
  await confirmLater(d);
  assert.deepEqual(seen, [undefined, 'T1', 'T2']);
  assert.equal(dialogOf(env), null);

  // A question without a token, or without words, is not a confirm the page
  // can answer.
  for (const bad of [{ error: 'confirm', confirm: NOTE }, { error: 'confirm', confirm: '', token: 'T9' }, { error: 'confirm', confirm: NOTE, token: 'a b' }]) {
    const h2 = hub({ create: () => ({ status: 409, body: bad }) });
    const e2 = await start(h2);
    await click(btn(e2.els.listslot, '+ New room'));
    const d2 = dialogOf(e2);
    inputs(d2, 'input').find((n) => n.type === 'text').value = 'lab2';
    await click(btn(d2, 'Make room'));
    assert.equal(askBox(d2).hidden, true);
    assert.match(textOf(errorLine(d2)), /asked to confirm, but its question cannot be shown/);
  }
});

test('refusals: each word in plain words, rate limits included; an unknown word falls back', async () => {
  const cases = [
    [refuse(429, 'rate'), 'The room was not made: at most 60 room changes an hour: try again later.'],
    [refuse(409, 'name-taken'), 'The room was not made: a room already has that name.'],
    [refuse(403, 'contact-not-allowed'), 'The room was not made: that contact may not be in rooms (remote.room_contacts does not list them).'],
    [refuse(409, 'too-many-rooms'), 'The room was not made: there are already 64 rooms made on the page.'],
    [refuse(503, 'unavailable'), 'The room was not made: the rooms cannot be changed now; nothing changed.'],
    [refuse(403, 'origin'), 'The room was not made: origin (HTTP 403).'],
    [{ down: true }, 'The room was not made: cannot reach the server.'],
  ];
  for (const [answer, want] of cases) {
    const env = await start(hub({ create: () => answer }));
    await click(btn(env.els.listslot, '+ New room'));
    const d = dialogOf(env);
    inputs(d, 'input').find((n) => n.type === 'text').value = 'lab2';
    await click(btn(d, 'Make room'));
    assert.equal(textOf(errorLine(d)), want);
    assert.equal(btn(d, 'Make room').disabled, false);
  }
  // The candidates cannot be read: said, and the dialog stays.
  const env = await start(hub({ candidates: () => refuse(403, 'not-allowed') }));
  await click(btn(env.els.listslot, '+ New room'));
  assert.equal(textOf(errorLine(dialogOf(env))), 'Who may join cannot be read: only an operator may change rooms.');
});

test('Manage room: members with Remove, who may be added, a confirm on the add', async () => {
  const h = hub();
  const adds = [];
  h.s.add = (body, path) => {
    adds.push({ body, path });
    if (!body.token) return confirm('TA');
    h.s.rooms = [two('boss', TWO), core, pageRoom({ members: [AG('boss'), ME, ALICE, AG('w1')] })];
    return { status: 200, body: { ...pageRoom(), members: [AG('boss'), ME, ALICE, AG('w1')] } };
  };
  const env = await start(h, PAGE);
  const opener = btn(env.els.roomslot, 'Manage room');
  await click(opener);
  const d = dialogOf(env);
  assert.equal(textOf(d.children[0]), '# lab');
  const rows = () => all(d, (n) => n.tag === 'li').map((li) => li.children.map(textOf).join(' | '));
  assert.deepEqual(rows(), ['boss | Remove', 'you | Leave', 'alice (contact) | Remove']);
  const removeAlice = all(d, (n) => n.tag === 'button' && n.attrs['aria-label'] === 'Remove alice (contact) from # lab');
  assert.equal(removeAlice.length, 1);
  const [pick] = inputs(d, 'select');
  // Only who is not in the room yet.
  assert.deepEqual(pick.children.map((o) => [o.value, textOf(o)]), [['agent:w1', 'w1 · docs <i>pass</i>'], ['person:op2@x', 'op2 · op2@x']]);
  pick.value = 'agent:w1';
  await click(btn(d, 'Add'));
  assert.deepEqual(adds[0], { body: { agent: 'w1' }, path: `/lever/api/rooms/${encodeURIComponent(PAGE)}/members` });
  assert.equal(askNote(d).text, NOTE);
  await confirmLater(d);
  assert.deepEqual(adds[1].body, { agent: 'w1', token: 'TA' });
  assert.deepEqual(rows(), ['boss | Remove', 'you | Leave', 'alice (contact) | Remove', 'w1 | Remove']);
  assert.equal(pick.children.length, 1);
  // Escape (the dialog's close) gives the focus back to Manage room.
  d.close();
  assert.equal(env.focused(), opener);
  assert.equal(dialogOf(env), null);
});

test('remove takes no token; delete asks first and sends no body', async () => {
  const h = hub();
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  let d = dialogOf(env);
  const removeAlice = all(d, (n) => n.tag === 'button' && n.attrs['aria-label'] === 'Remove alice (contact) from # lab')[0];
  await click(removeAlice);
  // Asked first, naming who goes; Keep sends nothing.
  assert.equal(posts(env, '/members/remove').length, 0);
  assert.equal(all(d, (n) => n.tag === 'p' && n.text === 'Remove alice (contact) from # lab?').length, 1);
  assert.equal(env.focused(), btn(d, 'Keep'));
  await click(btn(d, 'Keep'));
  assert.equal(env.focused(), removeAlice);
  await click(removeAlice);
  await click(btn(d, 'Remove alice (contact)'));
  const [rm] = posts(env, '/members/remove');
  assert.deepEqual(rm.body, { person: 'alice@x' });
  assert.equal(all(d, (n) => n.tag === 'li').length, 2);
  // A refused remove says so.
  h.s.remove = () => refuse(429, 'rate');
  await click(btn(d, 'Remove'));
  await click(btn(d, 'Remove boss'));
  assert.equal(textOf(errorLine(d)), 'boss was not removed: at most 60 room changes an hour: try again later.');

  // Delete: a second step, then DELETE with no body and no content type.
  await click(btn(d, 'Delete room'));
  assert.equal(posts(env).filter((c) => c.method === 'DELETE').length, 0);
  await click(btn(d, 'Keep it'));
  await click(btn(d, 'Delete room'));
  h.s.rooms = h.s.rooms.filter((r) => r.id !== PAGE);
  await click(btn(d, 'Delete'));
  const [del] = env.calls.filter((c) => c.method === 'DELETE');
  assert.equal(del.path, `/lever/api/rooms/${encodeURIComponent(PAGE)}`);
  assert.equal(del.body, undefined);
  assert.equal(del.headers['Content-Type'], undefined);
  assert.equal(dialogOf(env), null);
  await env.runTimers();
  assert.equal(env.els.room.textContent, 'Chat');

  // A refused delete keeps the dialog and says why; 200 without deleted is
  // not taken for a delete.
  for (const [answer, want] of [[refuse(409, 'config-room'), 'this room is set in lever.yaml'], [{ status: 200, body: {} }, 'the server did not say it was']]) {
    const e2 = await start(hub({ del: () => answer }), PAGE);
    await click(btn(e2.els.roomslot, 'Manage room'));
    d = dialogOf(e2);
    await click(btn(d, 'Delete room'));
    await click(btn(d, 'Delete'));
    assert.equal(textOf(errorLine(d)), `The room was not deleted: ${want}.`);
    assert.ok(dialogOf(e2));
  }
});

test('a template with sizes but no default lets the broker pick', async () => {
  const env = await start(hub({ templates: () => ({ status: 200, body: { templates: [{ name: 'bench', maxInstances: 2, instances: 0, memorySizes: [{ name: 'small', bytes: 1 << 20 }] }] } }) }));
  await click(btn(env.els.listslot, '+ Start an agent'));
  const d = dialogOf(env);
  const [, mem] = inputs(d, 'select');
  assert.deepEqual(mem.children.map((o) => [o.value, textOf(o)]), [['', 'Default'], ['small', 'small (1 MiB)']]);
  assert.equal(mem.value, '');
  await click(btn(d, 'Start'));
  assert.deepEqual(posts(env, '/lever/api/agents')[0].body, { template: 'bench' });
});

test('a redraw keeps what the operator picked', async () => {
  const h = hub();
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  const [pick] = inputs(d, 'select');
  pick.value = 'person:op2@x';
  // boss leaves elsewhere: the list is drawn again, and boss is offered first.
  h.s.rooms = [two('boss', TWO), core, pageRoom({ members: [ME, ALICE] })];
  await env.poll();
  assert.equal(pick.children[0].value, 'agent:boss');
  assert.equal(pick.value, 'person:op2@x');
  await click(btn(d, 'Add'));
  assert.deepEqual(posts(env, '/members')[0].body, { person: 'op2@x' });
});

test('the members dialog follows its room and closes when the room goes', async () => {
  const h = hub();
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  const first = all(d, (n) => n.tag === 'li')[0];
  await env.poll();
  assert.equal(all(d, (n) => n.tag === 'li')[0], first, 'an unchanged room is not drawn again');
  h.s.rooms = [two('boss', TWO), core, pageRoom({ members: [AG('boss'), ME] })];
  await env.poll();
  assert.equal(all(d, (n) => n.tag === 'li').length, 2);
  h.s.rooms = [two('boss', TWO), core];
  await env.poll();
  assert.equal(dialogOf(env), null);
});

test('+ Start an agent: the templates, the body the page may send, then the agent\'s room opens', async () => {
  const h = hub();
  h.s.spawn = (body) => {
    h.s.rooms = [...h.s.rooms, two('w9', W9)];
    return { status: 201, body: { name: 'w9', template: body.template, phase: 'starting' } };
  };
  const env = await start(h, CORE);
  await click(btn(env.els.listslot, '+ Start an agent'));
  const d = dialogOf(env);
  const [tpl, mem] = inputs(d, 'select');
  assert.deepEqual(tpl.children.map((o) => [textOf(o), o.disabled]), [['bench (1 of 3)', false], ['full (1 of 1, full)', true]]);
  assert.equal(tpl.value, 'bench');
  assert.deepEqual(mem.children.map(textOf), ['small (2 GiB)', 'large (8 GiB)']);
  assert.equal(mem.value, 'large');
  // Opened from a configured room: no "also add".
  assert.equal(checks(d).length, 0);
  const [label] = inputs(d, 'input');
  const [task] = inputs(d, 'textarea');
  label.value = '  nightly  ';
  task.value = 'run the bench';
  await click(btn(d, 'Start'));
  const [p] = posts(env, '/lever/api/agents');
  assert.deepEqual(p.body, { template: 'bench', task: 'run the bench', label: 'nightly', memory: 'large' });
  assert.equal(dialogOf(env), null);
  await env.runTimers();
  assert.equal(env.els.room.textContent, 'w9');
});

test('a start that is refused, or too long, says so and starts nothing', async () => {
  for (const [answer, want] of [[refuse(429, 'rate-limited'), 'at most 10 agents an hour may be started from the page: try again later'],
    [refuse(409, 'memory-busy'), 'not enough memory is free: stop or suspend an agent first'], [refuse(400, 'bad-task'), SPAWN_WORDS['bad-task']],
    [{ status: 201, body: { name: 'Bad Name' } }, 'the server did not name the agent']]) {
    const env = await start(hub({ spawn: () => answer }));
    await click(btn(env.els.listslot, '+ Start an agent'));
    const d = dialogOf(env);
    await click(btn(d, 'Start'));
    assert.equal(textOf(errorLine(d)), `Not started: ${want}.`);
    assert.ok(dialogOf(env));
  }
  const env = await start(hub());
  await click(btn(env.els.listslot, '+ Start an agent'));
  const d = dialogOf(env);
  // A task is at most 96 KiB, and the whole body must fit the proxy's
  // 128 KiB, as JSON escapes the task.
  for (const [task, want] of [['a'.repeat((96 << 10) + 1), 'Not started: the task is too long (at most 96 KiB).'],
    ['"'.repeat(70000), "Not started: the task is too long: as sent, escaped, it is over the request's 128 KiB cap."]]) {
    inputs(d, 'textarea')[0].value = task;
    await click(btn(d, 'Start'));
    assert.equal(posts(env).length, 0);
    assert.equal(textOf(errorLine(d)), want);
  }
  // A 96 KiB task is sent.
  inputs(d, 'textarea')[0].value = 'a'.repeat(96 << 10);
  await click(btn(d, 'Start'));
  assert.equal(posts(env).length, 1);
  assert.equal(inputs(d, 'input')[0].maxLength, 60);
  // The proxy's own word for a body over its cap reads the same.
  const big = await start(hub({ spawn: () => refuse(413, 'too-long') }));
  await click(btn(big.els.listslot, '+ Start an agent'));
  await click(btn(dialogOf(big), 'Start'));
  assert.equal(textOf(errorLine(dialogOf(big))), 'Not started: the task is too long.');
  // No template to start from.
  const none = await start(hub({ templates: () => ({ status: 200, body: { templates: [] } }) }));
  await click(btn(none.els.listslot, '+ Start an agent'));
  assert.match(textOf(errorLine(dialogOf(none))), /declares none/);
  assert.equal(btn(dialogOf(none), 'Start').disabled, true);
});

test('started from a page room, the agent may be added to it, through the confirm', async () => {
  const h = hub();
  const adds = [];
  h.s.spawn = () => {
    h.s.rooms = [...h.s.rooms, two('w9', W9)];
    return { status: 201, body: { name: 'w9', template: 'bench', phase: 'starting' } };
  };
  h.s.add = (body) => {
    adds.push(body);
    return body.token === 'TS' ? { status: 200, body: pageRoom() } : body.token ? refuse(429, 'rate') : confirm('TS');
  };
  const env = await start(h, PAGE);
  await click(btn(env.els.listslot, '+ Start an agent'));
  let d = dialogOf(env);
  const [also] = checks(d);
  assert.equal(also.parentNode.textContent, 'Also add it to # lab');
  assert.equal(also.checked, undefined);
  also.checked = true;
  await click(btn(d, 'Start'));
  assert.equal(posts(env, '/lever/api/agents').length, 1);
  assert.deepEqual(adds, [{ agent: 'w9' }]);
  assert.equal(askNote(d).text, NOTE);
  // The agent runs: Start is gone, so a second click cannot start another.
  assert.deepEqual(buttons(d).map(textOf).filter((t) => t === 'Start'), []);
  await confirmLater(d);
  assert.deepEqual(adds[1], { agent: 'w9', token: 'TS' });
  assert.equal(dialogOf(env), null);
  await env.runTimers();
  assert.equal(env.els.room.textContent, 'w9');

  // The add refused: said, and Close still opens the agent's room.
  const h2 = hub({ add: () => refuse(403, 'contact-not-allowed') });
  h2.s.spawn = h.s.spawn;
  h2.s.rooms = [two('boss', TWO), core, pageRoom()];
  const spawn2 = () => {
    h2.s.rooms = [...h2.s.rooms, two('w9', W9)];
    return { status: 201, body: { name: 'w9', template: 'bench', phase: 'starting' } };
  };
  h2.s.spawn = spawn2;
  const e2 = await start(h2, PAGE);
  await click(btn(e2.els.listslot, '+ Start an agent'));
  d = dialogOf(e2);
  checks(d)[0].checked = true;
  await click(btn(d, 'Start'));
  assert.equal(textOf(errorLine(d)), 'w9 started, but was not added to # lab: that contact may not be in rooms (remote.room_contacts does not list them).');
  await click(btn(d, 'Close'));
  await e2.runTimers();
  assert.equal(e2.els.room.textContent, 'w9');
});

test('the readers: rows that do not read are dropped, words map to sentences', () => {
  assert.equal(confirmOf({ status: 409, body: { error: 'confirm', confirm: 'q', token: '1700000000.abcdef' } }).token, '1700000000.abcdef');
  assert.equal(confirmOf({ status: 400, body: { error: 'confirm', confirm: 'q', token: 't' } }), null);
  assert.equal(confirmOf({ status: 409, body: { error: 'confirm', confirm: 'x'.repeat(20001), token: 't' } }), null);
  assert.deepEqual(candidatesOf({ agents: [{ name: '../x' }, { name: 'ok' }], people: [{ login: '' }, { login: 'a@x', handle: 'A!', tier: 'root' }] }),
    { agents: [{ name: 'ok', label: '', role: '' }], people: [{ login: 'a@x', handle: '', tier: '' }] });
  assert.deepEqual(membersOf([{ kind: 'agent', name: 'X' }, { kind: 'user', login: 'a@x', handle: 'a', tier: 'contact' }, null]),
    [{ kind: 'user', login: 'a@x', handle: 'a', tier: 'contact' }]);
  const t = templatesOf({ templates: [{ name: 'b', maxInstances: 0, instances: -1, memorySizes: [{ name: 'm', bytes: 1 }], memoryDefault: 'other' }, { name: '' }] });
  assert.deepEqual(t, [{ name: 'b', instances: 0, max: 0, running: 0, maxRunning: 0, sizes: [{ name: 'm', bytes: 1 }], def: '' }]);
  assert.equal(templateText(t[0]), 'b');
  assert.equal(templatesOf({}), null);
  assert.equal(refusalText({ status: 409, body: { error: 'config-room' } }, ROOM_WORDS), 'this room is set in lever.yaml');
  assert.equal(refusalText({ status: 409, body: { error: 'toString' } }, ROOM_WORDS), 'toString (HTTP 409)');
});

// ---- review fixes --------------------------------------------------------

test('a question focuses Cancel, and its Confirm takes no click in its first half second', async () => {
  const h = hub();
  const seen = [];
  h.s.create = (body) => {
    seen.push(body);
    return body.token === 'T1' ? { status: 201, body: { id: NEW } } : confirm('T1');
  };
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  inputs(d, 'input').find((n) => n.type === 'text').value = 'lab2';
  checks(d)[3].checked = true;
  await click(btn(d, 'Make room'));
  assert.equal(env.focused(), btn(d, 'Cancel'), 'the focus is on Cancel, not Confirm');
  // A second click of a double click, or one meant for Make room: nothing.
  await click(btn(d, 'Confirm'));
  wait(ASK_GUARD_MS - 100);
  await click(btn(d, 'Confirm'));
  assert.equal(seen.length, 1);
  assert.equal(askBox(d).hidden, false, 'the question stays');
  wait(100);
  await click(btn(d, 'Confirm'));
  assert.deepEqual(seen[1], { name: 'lab2', agents: [], people: ['alice@x'], token: 'T1' });
});

test('the broker\'s question loses format and control characters, and keeps its lines', () => {
  const c = confirmOf(confirm('T', 'alice\u202e will see\u200b it\u0007\nsecond line\u2066'));
  assert.equal(c.note, 'alice will see it\nsecond line');
});

test('Leave asks first, naming the room', async () => {
  const env = await start(hub(), PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  await click(btn(d, 'Leave'));
  assert.equal(posts(env, '/members/remove').length, 0);
  assert.equal(all(d, (n) => n.tag === 'p' && n.text === 'Leave # lab? You are no longer one of its members.').length, 1);
  assert.equal(env.focused(), btn(d, 'Stay'));
  const leave = buttons(d).filter((b) => textOf(b) === 'Leave');
  assert.equal(leave.length, 2, 'the row\'s Leave, and the question\'s');
  await click(leave[1]);
  assert.deepEqual(posts(env, '/members/remove').map((c) => c.body), [{ person: 'op@x' }]);
});

test('the members list is not drawn again while a pointer is down, nor just after', async () => {
  const h = hub();
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  const rows = () => all(d, (n) => n.tag === 'li').length;
  assert.equal(rows(), 3);
  d.dispatch('pointerdown');
  h.s.rooms = [two('boss', TWO), core, pageRoom({ members: [AG('boss'), ME] })];
  await env.poll();
  assert.equal(rows(), 3, 'held while the pointer is down');
  wait(HOLD_MS * 2);
  await env.runTimers(HOLD_MS);
  assert.equal(rows(), 3, 'still down');
  d.dispatch('pointerup');
  await env.runTimers(HOLD_MS);
  assert.equal(rows(), 3, 'and just after');
  wait(HOLD_MS);
  await env.runTimers(HOLD_MS);
  assert.equal(rows(), 2, 'then drawn, with the newest members');
  // A pointer that never came up holds it 10 s at most.
  d.dispatch('pointerdown');
  h.s.rooms = [two('boss', TWO), core, pageRoom({ members: [ME] })];
  await env.poll();
  assert.equal(rows(), 2);
  wait(10000);
  await env.runTimers(HOLD_MS);
  assert.equal(rows(), 1);
});

// ---- rooms shared with other instances (a hub) ----------------------------

const OTHER = '22222222-3333-4444-8555-666666666666';
const THIRD = '33333333-4444-4555-8666-777777777777';
const FP = '0123456789abcdef0123456789abcdef';
const AT = new Date(Date.now() - 3 * 3600 * 1000).toISOString();
const instances = { instances: [
  { id: OTHER, name: 'Lab two', fingerprint: FP, pinned: true, offeredAt: AT, fresh: true, offered: [{ name: 'w1', label: 'Site editor', state: 'asleep' }, { name: 'w2', state: 'working' }] },
  // A hostile name: markup, a direction override. Shown as text, or not at all.
  { id: THIRD, name: '<img src=x onerror=alert(1)>‮', fingerprint: 'fedcba9876543210fedcba9876543210', pinned: false, offeredAt: AT, offered: [{ name: '<b>', state: 'idle' }, { name: 'w3', label: 'a‮b', state: '<i>' }] },
  { id: 'not-an-id', name: 'x', fingerprint: FP },
  { id: OTHER, name: 'twice', fingerprint: FP },
] };
const setOf = (d, legend) => all(d, (n) => n.tag === 'fieldset').find((f) => textOf(f.children[0]) === legend);

test('the instances reader: ids and fingerprints checked, a hostile name left out, what each list is worth', () => {
  const xs = instancesOf(instances);
  assert.deepEqual(xs, [
    { id: OTHER, name: 'Lab two', fingerprint: FP, pinned: true, at: AT, fresh: true, agents: [{ name: 'w1', label: 'Site editor', state: 'asleep' }, { name: 'w2', label: '', state: 'working' }] },
    { id: THIRD, name: '', fingerprint: 'fedcba9876543210fedcba9876543210', pinned: false, at: AT, fresh: false, agents: [{ name: 'w3', label: xs[1].agents[0].label, state: '' }] },
  ]);
  assert.ok(!xs[1].agents[0].label.includes('‮'));
  assert.equal(instancesOf({ rooms: [] }), null);
  const now = Date.now();
  assert.equal(offerLine(xs[0], now), 'Only agents that Lab two lets into rooms made here are listed.');
  assert.equal(offerLine({ ...xs[0], fresh: false }, now), 'Lab two is not connected. This list is from 3 h ago. A message wakes it, if the hub can wake it.');
  assert.match(offerLine({ ...xs[0], agents: [] }, now), /^Lab two lets none of its agents into rooms made here/);
  assert.match(offerLine(instancesOf({ instances: [{ id: OTHER, name: 'Lab two', fingerprint: FP, pinned: true }] })[0], now), /^Lab two has not sent its list yet/);
  assert.match(offerLine(xs[1], now), /^That instance is not pinned here/);
  assert.deepEqual(membersOf([{ kind: 'agent', name: 'w1', instance: OTHER, instanceName: '<b>x</b>', notJoined: '<b>' }, { kind: 'remote', name: 'w2', instance: OTHER, instanceName: 'Lab two', notJoined: 'no-agent', state: 'unreachable' },
    { kind: 'agent', name: 'w3', instance: 'bad' }]),
  [{ kind: 'remote', name: 'w1', instance: OTHER, instanceName: '', state: '', notJoined: '' }, { kind: 'remote', name: 'w2', instance: OTHER, instanceName: 'Lab two', state: 'unreachable', notJoined: 'no-agent' }]);
});

test('+ New room on an instance that pins no other instance shows no list of one', async () => {
  const env = await start(hub());
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  assert.deepEqual(all(d, (n) => n.tag === 'legend').map(textOf), ['Agents', 'People']);
});

test('+ New room on a hub: agents ticked in an instance\'s list make a shared room of people only', async () => {
  const h = hub({ instances: () => ({ status: 200, body: instances }) });
  h.s.create = (body) => {
    h.s.rooms = [...h.s.rooms, { id: NEW, name: body.name, shape: 'group', source: 'page', shared: true, canPost: true, canChange: true, members: [ME] }];
    return { status: 201, body: { id: NEW, name: body.name, canPost: true, canChange: true, members: [ME] } };
  };
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  assert.equal(inputs(d, 'input').filter((n) => n.type === 'text').length, 1, 'no name of an agent is typed');
  assert.equal(all(d, (n) => /onerror|‮/.test(n.text || '')).length, 0, 'the hostile name is nowhere');
  // One not pinned here lists no agent, and shows its key.
  const third = setOf(d, 'Agents of an unnamed instance');
  assert.equal(checks(third).length, 0);
  assert.ok(all(third, (n) => n.text === 'Key fingerprint fedc ba98 7654 3210 fedc ba98 7654 3210.').length === 1);
  const lab = setOf(d, 'Agents of Lab two');
  assert.deepEqual(all(lab, (n) => n.className === 'dlghint').map(textOf), ['Only agents that Lab two lets into rooms made here are listed.', 'asleep · w1', 'working']);
  const far = checks(lab);
  const local = checks(d).filter((b) => !far.includes(b));
  local[0].checked = true; // boss
  for (const b of far) {
    b.checked = true;
    b.dispatch('change');
  }
  // The local agents and the contact cannot be picked with them.
  assert.deepEqual(local.map((b) => b.disabled), [true, true, false, true]);
  assert.equal(local[0].checked, false);
  far[1].checked = false;
  far[1].dispatch('change');
  local[2].checked = true; // op2
  inputs(d, 'input').find((n) => n.type === 'text').value = 'joint';
  await click(btn(d, 'Make room'));
  const [p] = posts(env, '/lever/api/rooms');
  assert.deepEqual(p.body, { name: 'joint', agents: [], people: ['op2@x'], shared: [{ instance: OTHER, agents: ['w1'] }] });
  assert.equal(dialogOf(env), null);
});

test('more than 8 agents of one instance are refused before a request', async () => {
  const offered = Array.from({ length: 9 }, (_, i) => ({ name: `a${i}`, state: 'idle' }));
  const env = await start(hub({ instances: () => ({ status: 200, body: { instances: [{ ...instances.instances[0], offered }] } }) }));
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  inputs(d, 'input').find((n) => n.type === 'text').value = 'joint';
  for (const b of checks(setOf(d, 'Agents of Lab two'))) b.checked = true;
  await click(btn(d, 'Make room'));
  assert.equal(textOf(errorLine(d)), 'The room was not made: it may hold at most 8 agents of Lab two.');
  assert.equal(posts(env, '/lever/api/rooms').length, 0);
});

test('Chat beside an agent of another instance opens the direct chat, and says so when there is none', async () => {
  const h = hub({ instances: () => ({ status: 200, body: instances }) });
  const pair = 'hub-0123456789abcdef-' + '0'.repeat(32);
  const own = `${OTHER}.r${'0'.repeat(31)}7`;
  const third = `${THIRD}.r${'0'.repeat(31)}8`;
  // A third instance's room with w2 is no direct chat with it.
  h.s.rooms = [...h.s.rooms, { id: third, name: pair, shape: 'group', source: 'hub', shared: true, canPost: true, members: [ME, { kind: 'agent', name: 'w2', instance: OTHER, instanceName: 'Lab two', state: 'idle' }] },
    { id: own, name: pair, shape: 'group', source: 'hub', shared: true, canPost: true, members: [ME, { kind: 'agent', name: 'w1', instance: OTHER, instanceName: 'Lab two', state: 'asleep' }, { kind: 'user', login: 'op2@x', tier: 'operator' }] }];
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  const [one, two] = all(setOf(d, 'Agents of Lab two'), (n) => n.tag === 'button');
  await click(two);
  assert.match(textOf(errorLine(d)), /^Lab two has opened no direct chat with w2\./);
  await click(one);
  assert.equal(dialogOf(env), null);
  assert.equal(env.roomEvents.findLast((e) => e.type === 'lever:room' && e.detail).detail.id, own);
  assert.equal(posts(env, '/lever/api/rooms').length, 0);
});

test('+ New room on a hub whose list cannot be read says so and still makes local rooms', async () => {
  const h = hub({ instances: () => ({ status: 503, body: { error: 'unavailable' } }) });
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  assert.ok(all(d, (n) => n.text === 'The other instances cannot be read: the rooms cannot be changed now; nothing changed.').length === 1);
  assert.equal(inputs(d, 'select').length, 0);
  assert.ok(checks(d).every((b) => !b.disabled));
});

test('Manage room in a shared room: other instances\' agents read-only, no local agent or contact offered', async () => {
  const h = hub();
  const shared = pageRoom({ shared: true, contacts: false, members: [ME, { kind: 'agent', name: 'w1', instance: OTHER, instanceName: 'Lab two' },
    { kind: 'agent', name: 'w2', instance: THIRD, instanceName: '<i>x</i>' }] });
  h.s.rooms = [two('boss', TWO), core, shared];
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  const rows = all(d, (n) => n.tag === 'li').map((li) => li.children.map(textOf).join(' | '));
  assert.deepEqual(rows, ['you | Leave', 'w1 · Lab two | other instance', 'w2 · another instance | other instance']);
  const [pick] = inputs(d, 'select');
  assert.deepEqual(pick.children.map((o) => o.value), ['person:op2@x']);
});

const nameBox = (d) => inputs(d, 'input').find((n) => n.type === 'text');
const noteLine = (d) => all(d, (n) => n.tag === 'p' && n.attrs.role === 'status')[0];

test('Clear history: asked first, sent once, for any room lever says may be cleared', async () => {
  const h = hub();
  h.s.rooms = [two('boss', TWO), { ...core, canClear: true }, pageRoom()];
  const env = await start(h, CORE);
  assert.match(slotText(env), /Set in lever\.yaml/);
  await click(btn(env.els.roomslot, 'Clear history'));
  let d = dialogOf(env);
  assert.match(textOf(d), /Remove every message in # core, for everyone in it\? This cannot be undone\./);
  for (const f of CLEAR_FACTS) assert.ok(textOf(d).includes(f));
  assert.equal(env.focused(), btn(d, 'Keep it'));
  await click(btn(d, 'Keep it'));
  assert.equal(posts(env).length, 0);
  // A refusal keeps the dialog; pending says so; a clear closes it.
  await click(btn(env.els.roomslot, 'Clear history'));
  d = dialogOf(env);
  h.s.clear = () => refuse(503, 'unavailable');
  await click(btn(d, 'Clear history'));
  assert.match(textOf(errorLine(d)), /^Not cleared: /);
  h.s.clear = () => ({ status: 200, body: { cleared: true, pending: true } });
  await click(btn(d, 'Clear history'));
  assert.equal(textOf(noteLine(d)), PENDING);
  assert.equal(buttons(d).map(textOf).join(), 'Close');
  await click(btn(d, 'Close'));
  h.s.clear = () => ({ status: 200, body: { cleared: true, pending: false } });
  await click(btn(env.els.roomslot, 'Clear history'));
  await click(btn(dialogOf(env), 'Clear history'));
  assert.equal(dialogOf(env), null);
  const sent = posts(env, '/clear');
  assert.equal(sent.length, 3);
  assert.deepEqual([sent[2].path, sent[2].body], [`/lever/api/rooms/${encodeURIComponent(CORE)}/clear`, {}]);
});

test('Clear history is not offered where lever does not say so', async () => {
  const env = await start(hub(), PAGE);
  assert.doesNotMatch(slotText(env), /Clear history/);
});

test('Manage room: rename, checked first, the title and the list follow; refusals in words', async () => {
  const h = hub();
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  const box = nameBox(d);
  assert.equal(box.value, 'lab');
  // The same name, a bad name: said here, nothing sent.
  await click(btn(d, 'Rename'));
  assert.equal(textOf(errorLine(d)), 'Not renamed: that is already its name.');
  box.value = 'Lab Two';
  await click(btn(d, 'Rename'));
  assert.match(textOf(errorLine(d)), /^Not renamed: that name is not allowed/);
  assert.equal(posts(env, '/name').length, 0);
  box.value = ' lab-two ';
  await click(btn(d, 'Rename'));
  const [p] = posts(env, '/name');
  assert.deepEqual([p.path, p.body], [`/lever/api/rooms/${encodeURIComponent(PAGE)}/name`, { name: 'lab-two' }]);
  assert.equal(textOf(d.children[0]), '# lab-two');
  assert.equal(textOf(errorLine(d)), '');
  assert.equal(noteLine(d).hidden, true);
  await env.runTimers();
  assert.equal(env.els.room.textContent, '# lab-two');
  // The questions name the new name.
  await click(btn(d, 'Delete room'));
  assert.match(all(d, (n) => n.tag === 'p' && /^Delete # /.test(n.text || ''))[0].text, /^Delete # lab-two\?/);
  await click(btn(d, 'Keep it'));
  // A refusal keeps the dialog and says why.
  h.s.rename = () => refuse(409, 'name-taken');
  box.value = 'core';
  await click(btn(d, 'Rename'));
  assert.equal(textOf(errorLine(d)), 'Not renamed: a room already has that name.');
  assert.equal(textOf(d.children[0]), '# lab-two');
});

test('a change the chat server has yet to take says so; a refused one says it stands here', async () => {
  const h = hub();
  h.s.add = () => ({ status: 200, body: { ...pageRoom(), members: [AG('boss'), ME, ALICE, AG('w1')], pending: true } });
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  const [pick] = inputs(d, 'select');
  pick.value = 'agent:w1';
  await click(btn(d, 'Add'));
  assert.equal(noteLine(d).hidden, false);
  assert.equal(textOf(noteLine(d)), PENDING);
  assert.equal(textOf(errorLine(d)), '');
  // Refused by the chat server: kept here, said so, the lists read again.
  const lists = () => env.count('GET', '/lever/api/rooms');
  const before = lists();
  h.s.remove = () => refuse(502, 'server-refused');
  await click(btn(d, 'Remove'));
  await click(btn(d, 'Remove boss'));
  assert.equal(noteLine(d).hidden, true);
  assert.equal(textOf(errorLine(d)), KEPT);
  assert.ok(lists() > before, 'the lists are read again');
  h.s.add = () => refuse(502, 'server-refused');
  pick.value = 'person:op2@x';
  await click(btn(d, 'Add'));
  assert.equal(textOf(errorLine(d)), KEPT);
  // The chat server ahead of a change: what settles it.
  h.s.add = () => refuse(409, 'server-ahead');
  pick.value = 'person:op2@x';
  await click(btn(d, 'Add'));
  assert.equal(textOf(errorLine(d)), 'Not added: the chat server holds a newer version of this room than this instance (settle it with lever identity records on this instance, or delete the room).');
});

test('a new room the chat server refuses was not made; too many deleted rooms says when', async () => {
  for (const [answer, want] of [[refuse(502, 'server-refused'), 'The room was not made: the chat server refused it (lever doctor on this instance says why).'],
    [refuse(409, 'too-many-deleted'), 'The room was not made: too many deleted rooms are still remembered on this instance; each is forgotten 30 days after its delete, and then a new room can be made.']]) {
    const env = await start(hub({ create: () => answer }));
    await click(btn(env.els.listslot, '+ New room'));
    const d = dialogOf(env);
    nameBox(d).value = 'lab2';
    await click(btn(d, 'Make room'));
    assert.equal(textOf(errorLine(d)), want);
  }
  // Made, and waiting for the chat server: the room opens all the same.
  const h = hub();
  h.s.create = (body) => {
    h.s.rooms = [...h.s.rooms, { id: NEW, name: body.name, shape: 'group', source: 'page', canPost: true, canChange: true, pending: true, members: [ME] }];
    return { status: 201, body: { id: NEW, name: body.name, canPost: true, canChange: true, members: [ME], pending: true } };
  };
  const env = await start(h);
  await click(btn(env.els.listslot, '+ New room'));
  const d = dialogOf(env);
  nameBox(d).value = 'lab2';
  await click(btn(d, 'Make room'));
  assert.equal(dialogOf(env), null);
  await env.runTimers();
  assert.equal(env.els.room.textContent, '# lab2');
  assert.match(env.els.roomnote.textContent, /^Waiting for the chat server/);
});

test('delete anyway: offered only when the chat server is ahead, asked first, sent with force', async () => {
  const h = hub();
  const dels = [];
  h.s.del = (path, body) => {
    dels.push(body);
    if (!body || body.force !== true) return refuse(409, 'server-ahead');
    h.s.rooms = h.s.rooms.filter((r) => r.id !== PAGE);
    return { status: 200, body: { deleted: true } };
  };
  const env = await start(h, PAGE);
  await click(btn(env.els.roomslot, 'Manage room'));
  const d = dialogOf(env);
  await click(btn(d, 'Delete room'));
  await click(btn(d, 'Delete'));
  assert.deepEqual(dels, [undefined]);
  // The question, as text, and Keep it is focused.
  assert.equal(all(d, (n) => n.tag === 'p' && n.text === AHEAD).length, 1);
  assert.equal(env.focused(), btn(d, 'Keep it'));
  assert.equal(textOf(errorLine(d)), '');
  await click(btn(d, 'Keep it'));
  assert.equal(buttons(d).some((b) => textOf(b) === 'Delete anyway'), false);
  assert.equal(dels.length, 1);
  // Asked again, then confirmed.
  await click(btn(d, 'Delete room'));
  await click(btn(d, 'Delete'));
  await click(btn(d, 'Delete anyway'));
  assert.deepEqual(dels[2], { force: true });
  const forced = env.calls.filter((c) => c.method === 'DELETE')[2];
  assert.equal(forced.headers['Content-Type'], 'application/json');
  assert.equal(dialogOf(env), null);
  // Another refusal never offers it; a refused force says why.
  for (const [del, want] of [[() => refuse(409, 'config-room'), 'this room is set in lever.yaml'], [(p, b) => (b ? refuse(503, 'unavailable') : refuse(409, 'server-ahead')), 'the rooms cannot be changed now; nothing changed']]) {
    const e2 = await start(hub({ del }), PAGE);
    await click(btn(e2.els.roomslot, 'Manage room'));
    const d2 = dialogOf(e2);
    await click(btn(d2, 'Delete room'));
    await click(btn(d2, 'Delete'));
    if (buttons(d2).some((b) => textOf(b) === 'Delete anyway')) await click(btn(d2, 'Delete anyway'));
    assert.equal(textOf(errorLine(d2)), `The room was not deleted: ${want}.`);
    assert.equal(buttons(d2).some((b) => textOf(b) === 'Delete anyway'), false);
  }
});

test('a retired room: labelled read only, no controls', async () => {
  const h = hub();
  h.s.rooms = [two('boss', TWO), { id: PAGE, name: 'retired room of w2', shape: 'group', source: 'retired', canPost: false, members: [ME] }];
  const env = await start(h, PAGE);
  assert.equal(slotText(env), 'Retired: read only');
  assert.deepEqual(buttons(env.els.roomslot), []);
});
