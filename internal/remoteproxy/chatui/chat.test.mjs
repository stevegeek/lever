import test from 'node:test';
import assert from 'node:assert/strict';
import { hubRequests, load, tick } from './fakebrowser.mjs';
import { AG, CORE, ME, MINE, core, msg, own, rid, sent } from './chatfixture.mjs';

// R.<agent> is the login's room of two with that agent; CORE and DOCS are
// configured rooms, OTHER a room of two the operator reads but is not in.
const R = { boss: rid(1), w1: rid(2), w2: rid(3), w3: rid(4), 'deal-3': rid(5), s1: rid(6) };
const DOCS = rid(21);
const OTHER = rid(22);
const roomOf = (name) => R[name] || rid(100 + [...name].reduce((a, c) => a + c.charCodeAt(0), 0));
const HISTORY = `/lever/api/rooms/${R.boss}/messages`;
const DRAFT = (name, login = 'op@x') => `lever-chat-draft:${encodeURIComponent(login)}:${roomOf(name)}`;
const UNSENT = (name, login = 'op@x') => `lever-chat-unsent:${encodeURIComponent(login)}:${roomOf(name)}`;

// A page of n messages ending at number `last`.
const page = (last, n = 50) => Array.from({ length: n }, (_, k) => msg(last - k));
// A list answer from /lever/api/agents, and one agent row in it.
const roster = (agents, over = {}) => ({ status: 200, body: { login: 'op@x', handle: 'op', tier: 'operator', agents, ...over } });
const A = (name, over = {}) => ({ name, role: 'worker', label: '', access: 'message', state: 'running', ...over });
const BOSS = (over = {}) => A('boss', { role: 'manager', activity: 'working', ...over });
const defaultAgents = () => roster([BOSS(), A('w1')]);
const readAloudAgents = () => roster([BOSS(), A('w1')], { readAloud: true });

// roomsFor is the room list a roster implies: the login's room of two with
// each agent it may message (noRoom: true leaves one out), with the
// agent's state; unread from the row's unread.
function roomsFor(r) {
  const b = r && r.body;
  if (!b || typeof b !== 'object' || !Array.isArray(b.agents)) return [];
  const me = b.tier === 'contact' ? ME({ handle: b.handle || 'c', tier: 'contact', login: undefined }) : ME();
  return b.agents.filter((a) => a && a.access === 'message' && !a.noRoom).map((a) => ({
    id: roomOf(a.name), name: 'direct', shape: 'direct', canPost: true, members: [AG(a.name, a.state || 'unknown'), me], ...(a.unread ? { unread: a.unread } : {}),
  }));
}
const roomsAnswer = (rooms) => ({ status: 200, body: { rooms } });
// withCore is the room list of the agent list agents gives, and core().
const withCore = (agents, over = {}) => () => roomsAnswer([...roomsFor(agents()), core(over)]);

function hubWith(parts = {}) {
  const h = {
    agents: defaultAgents,
    // rooms: the room list; by default the rooms the agent list implies.
    rooms: null,
    history: () => ({ status: 200, body: { messages: [] } }),
    post: (body) => sent(body.text),
    read: () => ({ status: 204, body: '' }),
    wake: () => ({ status: 202, body: { state: 'starting' } }),
    upload: (body) => ({ status: 201, body: { id: `up-${body.form[0].name}`, name: body.form[0].name, size: body.form[0].size }, progress: [50, 100] }),
    view: () => ({ status: 200, body: 'a,b\n1,2\n' }),
    transcribe: () => ({ status: 200, body: { text: 'hello from the mic' } }),
    speak: (body) => ({ status: 200, audio: `audio:${body.text}` }),
    ...parts,
  };
  // The page reads the agent list, then the room list; the default room
  // list follows the agent answer just given.
  let last = null;
  const derive = (a) => (a && typeof a.then === 'function' ? a.then(derive) : a && a.status === 200 ? roomsAnswer(roomsFor(a)) : a);
  const fn = (method, path, body) => {
    if (path === '/lever/api/agents') return (last = h.agents());
    if (path === '/lever/api/rooms') return h.rooms ? h.rooms() : derive(last);
    if (path.startsWith('/lever/api/agents/') && path.endsWith('/wake')) return h.wake(path);
    if (/\/rooms\/[^/]+\/files(\/|$)/.test(path)) return method === 'POST' ? h.upload(body, path) : { status: 204, body: '' };
    if (/\/files\/\d\/view$/.test(path)) return h.view(path);
    if (path === '/lever/api/voice/transcribe') return h.transcribe(body, path);
    if (path === '/lever/api/voice/speak') return h.speak(body, path);
    if (method === 'POST' && path.endsWith('/read')) return h.read(body, path);
    if (method === 'POST') return h.post(body, path);
    return h.history(path);
  };
  fn.parts = h;
  return fn;
}

// loadChat starts the page with the manager's room open, as a reload of the
// page with that room open does.
const loadChat = (hub, opts = {}) => load(hub, { ...opts, store: { 'lever-chat-open': R.boss, ...opts.store } });
// sends: the message posts the page made (read marks are not sends).
const sends = (env) => env.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/messages'));

// said: the message rows, without the thinking dots.
const said = (env) => env.rows().filter((r) => !r.startsWith('msg agent thinking'));
const openRow = (env, name) => env.clickRoom(name);
const dots = (env) => env.rows().filter((r) => r.startsWith('msg agent thinking'));

async function type(env, text) {
  env.els.text.value = text;
  env.els.text.selectionEnd = text.length;
  env.els.text.dispatch('input');
}


test('start: shows the agent, its state, the links and the history, oldest first', async () => {
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(2), msg(1, MINE)] } }) }));
  assert.equal(env.els.room.textContent, 'boss');
  assert.equal(env.els.state.textContent, 'working');
  assert.equal(env.els.state.className, 'state ok');
  assert.equal(env.els.text.disabled, false);
  assert.equal(env.rows().length, 2);
  assert.match(env.rows()[0], /^msg mine: You .* \/ msg 1$/);
  assert.match(env.rows()[1], /^msg agent: boss .* \/ msg 2$/);
  assert.equal(env.streams.length, 1);
  assert.equal(env.streams[0].url, '/lever/api/events');
  assert.equal(env.els.notice.hidden, true);
  // A room of two has no delivery rule to show: it has one agent.
  assert.equal(env.els.roombar.hidden, true);
  // The stream opens before the history is read, so nothing stored between
  // the two is missed.
  assert.ok(env.log.indexOf('stream') >= 0 && env.log.indexOf('stream') < env.log.findIndex((l) => l.startsWith(`GET ${HISTORY}`)), env.log.join(' | '));
});

test('network text is only ever text, and a link never leaves the origin', async () => {
  const evil = '<img src=x onerror=alert(1)><script>alert(2)</script>';
  const env = await load(hubWith({
    agents: () => roster([BOSS({ label: evil, activity: evil })]),
    rooms: () => roomsAnswer([
      { id: R.boss, name: evil, shape: 'direct', canPost: true, members: [AG('boss', evil), ME({ handle: evil, login: evil })], last: msg(9, { text: evil, from: evil }) },
      core({ name: evil, members: [AG('boss'), AG(evil), ME(), { kind: 'user', handle: evil, tier: evil, login: evil }], last: msg(8, { text: evil }) }),
      { id: evil, name: 'x', shape: 'group', canPost: true, members: [] },
    ]),
    history: () => ({ status: 200, body: { messages: [msg(1, { text: evil }), msg(2, { text: evil, ...MINE, states: { boss: 'failed' } }),
      msg(3, { text: `@boss ${evil} \`${evil}\`\n\`\`\`\n${evil}\n\`\`\``, from: evil, to: ['boss', evil] }), msg(4, { text: evil, fromKind: 'system', from: evil })] } }),
  }), { store: { 'lever-chat-open': R.boss } });
  // Every node the page made holds text: nothing was parsed, and the only
  // attributes are the page's own words.
  const tags = new Set(['div', 'span', 'code', 'pre', 'li', 'button', 'h3', '#text']);
  const walk = (n) => {
    assert.ok(tags.has(n.tag), n.tag);
    for (const [k, v] of Object.entries(n.attrs)) assert.ok(((k === 'aria-hidden' || k === 'aria-current') && v === 'true') || (k === 'data-agent' && /^[a-z0-9-]+$/.test(v)) ||
      (k === 'role' && v === 'button') || (k === 'tabindex' && v === '0') || (k === 'data-ini' && /^([A-Z0-9]{1,2}|\?)$/.test(v)) || (k === 'aria-expanded' && v === 'false') || k === 'data-key', `${k}=${v}`);
    for (const c of n.children) walk(c);
  };
  for (const list of ['list', 'rooms', 'direct', 'others', 'members']) for (const n of env.els[list].children) walk(n);
  assert.equal(env.roomRows().length, 2, 'a room with a malformed id is left out');
  assert.ok(env.rows()[0].endsWith(evil));
  assert.match(env.rows()[1], /^msg mine: You .* \/ <img src=x onerror=alert\(1\)><script>alert\(2\)<\/script> \/ not delivered$/);
  assert.equal(env.els.list.children[2].children[0].textContent.startsWith('agent '), true, 'a malformed name is not shown');
  assert.equal(env.els.state.textContent, 'running', 'an activity that is not a page word is not shown');
  assert.equal(env.els.room.textContent, 'boss');
  assert.equal(env.els.label.textContent, `${evil}`);
  assert.equal(env.roomRows()[0].split(' | ')[0], `# ${evil}`);
  await openRow(env, `# ${evil}`);
  assert.equal(env.els.room.textContent, `# ${evil}`);
  assert.deepEqual(env.memberRows(), ['== Agents', 'boss | running', '== People', 'you', 'operator'], 'a member with a malformed name or tier is left out or named by its tier');
  for (const n of env.els.members.children) walk(n);
});

test('a failed first read is repaired by a later one', async () => {
  const hub = hubWith({ history: () => ({ status: 502, body: 'bad gateway\n' }) });
  const env = await loadChat(hub);
  assert.match(env.els.notice.textContent, /Cannot read the room: bad gateway/);
  hub.parts.history = () => ({ status: 200, body: { messages: page(100), more: true } });
  await env.poll();
  assert.equal(env.els.notice.hidden, true);
  assert.equal(env.rows().length, 50);
  assert.equal(env.els.older.hidden, false, 'Load earlier must show once a read succeeds');
});

test('an empty conversation says so, also after a failed first read', async () => {
  const hub = hubWith({ history: () => ({ status: 500, body: '' }) });
  const env = await loadChat(hub);
  hub.parts.history = () => ({ status: 200, body: { messages: [] } });
  await env.poll();
  assert.equal(env.els.notice.textContent, 'No messages yet.');
});

test('a history answer of any shape does not stop the page', async () => {
  for (const body of ['null', 'not json', '[]', '{"messages":"x"}', '{"messages":[null,7,{"id":7}]}']) {
    const env = await loadChat(hubWith({ history: () => ({ status: 200, body }) }));
    assert.equal(env.streams.length, 1, body);
    assert.equal(env.intervals.filter((i) => i.ms === 15000).length, 1, body);
    assert.equal(env.rows().length, 0, body);
  }
});

test('more than a page of new messages restarts the list instead of leaving a hole', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: page(100), more: true } }) });
  const env = await loadChat(hub);
  assert.equal(env.rows().length, 50);
  hub.parts.history = (path) => (path.includes('before=251')
    ? { status: 200, body: { messages: page(250), more: true } }
    : { status: 200, body: { messages: page(300), more: true } });
  await env.poll();
  assert.equal(env.rows().length, 50);
  assert.match(env.rows()[0], /msg 251$/);
  assert.match(env.rows()[49], /msg 300$/);
  // "Load earlier" continues from the new page's oldest, so the rows between are reachable.
  env.els.older.dispatch('click');
  await tick(5);
  assert.equal(env.count('GET', `${HISTORY}?limit=50&before=251`), 1);
  assert.equal(env.rows().length, 100);
  assert.match(env.rows()[0], /msg 201$/);
});

test('an ordinary new message is merged, not a restart', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: page(100), more: true } }) });
  const env = await loadChat(hub);
  hub.parts.history = () => ({ status: 200, body: { messages: page(101), more: true } });
  await env.poll();
  assert.equal(env.rows().length, 51);
  assert.match(env.rows()[0], /msg 51$/);
});

test('an update for the open agent reads its history again; one for another agent reads only the list', async () => {
  const env = await loadChat(hubWith());
  const reads = () => env.count('GET', HISTORY);
  const lists = () => env.count('GET', '/lever/api/agents');
  const before = reads();
  const listsBefore = lists();
  env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('w1') }) });
  env.streams[0].emit('update', { data: 'not json' });
  env.streams[0].emit('update', { data: JSON.stringify({ agent: 7 }) });
  env.streams[0].emit('update', { data: JSON.stringify({ subject: 'user.u1.chat.dm' }) }); // the hub's shape names no agent
  await env.runTimers();
  assert.equal(reads(), before, 'an event for another agent does not refresh the open chat');
  assert.ok(lists() > listsBefore, 'any update reloads the list');
  // A burst is one read now or one held read, never one per event.
  for (let i = 0; i < 20; i++) env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('boss'), text: '<b>' }) });
  await env.runTimers();
  assert.ok(reads() - before >= 1 && reads() - before <= 2, `${reads() - before} reads for a burst of 20`);
});

test('a reload event reads the list and the open history again', async () => {
  const env = await loadChat(hubWith());
  const reads = env.count('GET', HISTORY);
  const lists = env.count('GET', '/lever/api/agents');
  await env.runTimers();
  env.streams[0].emit('reload', {});
  await env.runTimers();
  assert.ok(env.count('GET', HISTORY) > reads);
  assert.ok(env.count('GET', '/lever/api/agents') > lists);
});

test('send: posts text and key to the agent\'s chat, shows the message, clears the draft', async () => {
  const env = await loadChat(hubWith());
  await type(env, '  hello  ');
  assert.equal(env.store[DRAFT('boss')], '  hello  ');
  env.els.composer.dispatch('submit');
  await tick(5);
  const posts = sends(env);
  assert.equal(posts.length, 1);
  assert.equal(posts[0].path, HISTORY);
  assert.deepEqual(Object.keys(posts[0].body).sort(), ['key', 'text']);
  assert.equal(posts[0].body.text, 'hello');
  assert.ok(posts[0].body.key.length >= 32);
  assert.match(env.rows()[0], /^msg mine: You .* \/ hello$/);
  assert.equal(env.els.text.value, '');
  assert.equal(env.store[DRAFT('boss')], '');
  assert.equal(env.els.send.disabled, false);
});

test('send: text typed while a send is under way is kept', async () => {
  let release;
  const env = await loadChat(hubWith({ post: (body) => new Promise((r) => (release = () => r({ status: 201, body: own({ id: 's', text: body.text, time: new Date().toISOString() }) }))) }));
  await type(env, 'first');
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(env.els.send.disabled, true);
  env.els.composer.dispatch('submit'); // a second submit while sending does nothing
  await type(env, 'second thought');
  release();
  await tick(5);
  assert.equal(env.count('POST', HISTORY), 1);
  assert.equal(env.els.text.value, 'second thought');
  assert.equal(env.store[DRAFT('boss')], 'second thought');
});

test('send: a refusal shows the reason and keeps the draft', async () => {
  const env = await loadChat(hubWith({ post: () => ({ status: 400, body: { error: { code: 'validation', message: 'message exceeds 16000 character limit' } } }) }));
  await type(env, 'keep me');
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(env.els.error.textContent, 'Not sent: message exceeds 16000 character limit (HTTP 400)');
  assert.equal(env.els.error.hidden, false);
  assert.equal(env.els.text.value, 'keep me');
  assert.equal(env.rows().length, 0);
});

test('send: a 401 is not posted again: the draft and its key stay', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: (body) => (++n === 1 ? { status: 401, body: { error: 'authentication required' } } : { status: 201, body: own({ id: 's', text: body.text, time: new Date().toISOString() }) }) }));
  await type(env, 'again');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(sends(env).length, 1);
  assert.match(env.els.error.textContent, /^Not sent: sign-in is needed again: reload the page \(HTTP 401\)$/);
  assert.equal(env.els.text.value, 'again');
});

test('send: the limit counts characters, not UTF-16 units', async () => {
  const env = await loadChat(hubWith());
  await type(env, '😀'.repeat(16000));
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(env.count('POST', HISTORY), 1, '16000 emoji are 16000 characters');
  await type(env, 'x'.repeat(16001));
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(env.count('POST', HISTORY), 1);
  assert.match(env.els.error.textContent, /16001 characters; the limit is 16000/);
});

test('a failed delivery shows "not delivered" under the message; the answer\'s own words are never shown', async () => {
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1, { ...MINE, states: { boss: 'failed' }, reason: 'agent is\u202E suspended\n\nDelivered.' })] } }) }));
  assert.match(env.rows()[0], /^msg mine: You .* \/ msg 1 \/ not delivered$/);
  const agentSide = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1, { states: { boss: 'failed' } })] } }) }));
  assert.match(agentSide.rows()[0], /\/ msg 1$/, 'an agent row carries no delivery note');
});

test('a pending message older than 2 minutes says delivery not confirmed, once it grows late', async () => {
  const now = Date.now();
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [
    msg(1, { ...MINE, states: { boss: 'pending' }, time: new Date(now - 3 * 60000).toISOString() }),
    msg(2, { ...MINE, states: { boss: 'pending' }, time: new Date(now - 60000).toISOString() }),
    msg(3, { ...MINE, states: { boss: 'delivered' }, time: new Date(now - 10 * 60000).toISOString() }),
  ] } }) });
  const env = await loadChat(hub);
  const notes = () => env.els.list.children.filter((r) => !r.className.includes('thinking')).map((r) => (r.children[2] ? `${r.children[2].className}: ${r.children[2].textContent}` : ''));
  // In sequence order: msg 1 (late), msg 2 (pending, not late), msg 3 (delivered).
  assert.deepEqual(notes(), ['fail late: delivery not confirmed', '', '']);
  // The same answer, read once msg 2 is late too, redraws its note.
  const realNow = Date.now;
  Date.now = () => now + 2 * 60000;
  try {
    await env.poll();
  } finally {
    Date.now = realNow;
  }
  assert.deepEqual(notes(), ['fail late: delivery not confirmed', 'fail late: delivery not confirmed', '']);
});

test('an imported row shows its mark and no read-aloud', async () => {
  const env = await loadChat(hubWith({ agents: readAloudAgents, history: () => ({ status: 200, body: { messages: [
    msg(1, { imported: true, text: 'old reply' }), msg(2, { ...MINE, imported: true, text: 'old question', states: { boss: 'failed' } }), msg(3, { text: 'new reply' })] } }) }), { speech: { voices: [{ voiceURI: 'v', name: 'V', lang: 'en', localService: true }] } });
  const rows = env.els.list.children;
  assert.equal(rows[0].className, 'msg agent imported c0');
  assert.deepEqual(rows[0].children.map((c) => c.className), ['meta', 'body', 'mark imported']);
  assert.equal(rows[0].children[2].textContent, 'imported from the old chat');
  assert.deepEqual(rows[1].children.map((c) => c.className), ['meta', 'body', 'mark imported'], 'an imported row has no delivery note');
  assert.deepEqual(rows[2].children.map((c) => c.className), ['meta', 'body', 'speak']);
});

test('the manager with no hub record: the chat is read, the composer stays off until it runs', async () => {
  const hub = hubWith({ agents: () => roster([BOSS({ state: 'no-record', terminal: undefined, activity: undefined })]), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await loadChat(hub);
  assert.equal(env.els.text.disabled, true);
  assert.equal(env.els.send.disabled, true);
  assert.equal(env.els.note.textContent, 'the assistant is offline');
  assert.equal(env.els.ask.hidden, true, 'the manager is not asked to start itself');
  assert.equal(env.rows().length, 1, 'the chat is the broker\'s: it is read with or without a hub record');
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(sends(env).length, 0);
  hub.parts.agents = defaultAgents;
  await env.poll();
  assert.equal(env.els.text.disabled, false);
  assert.equal(env.reloads, 0);
});

test('the hub is away at start: the page keeps trying', async () => {
  const hub = hubWith({ agents: () => ({ status: 502, body: 'cannot resolve your hub user\n' }) });
  const env = await loadChat(hub);
  assert.match(env.els.listnote.textContent, /cannot be read yet: cannot resolve your hub user \(HTTP 502\)\. Trying again\./);
  assert.equal(env.els.listnote.hidden, false);
  assert.equal(env.intervals.length, 0);
  hub.parts.agents = () => ({ down: true });
  await env.runTimers();
  assert.match(env.els.listnote.textContent, /cannot reach the server/);
  hub.parts.agents = defaultAgents;
  await env.runTimers();
  assert.equal(env.els.listnote.hidden, true);
  assert.equal(env.els.room.textContent, 'boss');
  assert.equal(env.els.text.disabled, false);
  assert.equal(env.intervals.filter((i) => i.ms === 15000).length, 1, 'one poll, however many attempts it took');
});

test('a list the fence refuses is not asked for again and again', async () => {
  const env = await loadChat(hubWith({ agents: () => ({ status: 403, body: { error: 'not allowed' } }) }));
  assert.match(env.els.listnote.textContent, /may not use the chat page: not allowed \(HTTP 403\)/);
  await env.runTimers();
  assert.equal(env.count('GET', '/lever/api/agents'), 1);
});

test('a hidden page does not poll; a closed stream is reopened', async () => {
  const env = await loadChat(hubWith());
  const before = env.calls.length;
  document.visibilityState = 'hidden';
  await env.poll();
  assert.equal(env.calls.length, before);
  document.visibilityState = 'visible';
  env.streams[0].close();
  await env.poll();
  assert.equal(env.streams.length, 2);
  await env.poll();
  assert.equal(env.streams.length, 2, 'an open stream is left alone');
});

test('a failed read after a good one leaves the list and shows no notice', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await loadChat(hub);
  hub.parts.history = () => ({ status: 502, body: 'bad gateway\n' });
  await env.poll();
  assert.equal(env.rows().length, 1);
  assert.equal(env.els.notice.hidden, true);
});

test('reads run one at a time, in order, and none is lost', async () => {
  const pending = (state) => ({ status: 200, body: { messages: [msg(1, { ...MINE, states: { boss: state } })] } });
  const hub = hubWith({ history: () => pending('pending') });
  const env = await loadChat(hub);
  const reads = () => env.count('GET', HISTORY);
  // Read A is slow and carries the old state. Events arrive while it runs.
  let releaseA;
  hub.parts.history = () => new Promise((r) => (releaseA = () => r(pending('pending'))));
  const event = () => env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('boss') }) });
  event();
  await tick(5);
  const during = reads();
  hub.parts.history = () => pending('failed');
  for (let i = 0; i < 5; i++) event();
  await env.runTimers();
  assert.equal(reads(), during, 'no second read starts while one is under way');
  // A ends; the one read that was asked for meanwhile follows, and is applied.
  releaseA();
  await tick(5);
  await env.runTimers();
  assert.equal(reads(), during + 1);
  assert.match(env.rows()[0], / \/ not delivered$/);
});

test('a row of no known sender kind is not shown', async () => {
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1, { fromKind: 'robot' }), msg(2), msg(3, { fromKind: undefined })] } }) }));
  assert.equal(env.rows().length, 1);
  assert.match(env.rows()[0], /^msg agent: boss .* \/ msg 2$/);
});

test('send: only a stored message counts as sent', async () => {
  // A redirect (a front's sign-in), a login page, an empty success or a stray 2xx: the key stays.
  for (const answer of [{ redirect: true }, { status: 200, body: '<!doctype html><title>Sign in</title>' }, { status: 204, body: '' }, { status: 200, body: {} }, { status: 200, body: { id: 7 } }, { status: 202, body: { id: 'x' } }]) {
    const env = await loadChat(hubWith({ post: () => answer }));
    await type(env, 'do not lose me');
    env.els.composer.dispatch('submit');
    await tick(10);
    assert.equal(env.els.text.value, 'do not lose me', JSON.stringify(answer));
    assert.equal(env.store[DRAFT('boss')], 'do not lose me');
    assert.match(env.els.error.textContent, /^Not stored \(unexpected answer \(HTTP 20\d\)|^Not stored \(sign-in is needed again/, JSON.stringify(answer));
    assert.equal(env.rows().length, 0);
  }
});

test('send: the same text sent again after a server fault keeps its key', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: (body) => (++n === 1 ? { status: 500, body: 'boom' } : { status: 201, body: own({ id: `s${n}`, text: body.text, time: new Date().toISOString() }) }) }));
  await type(env, 'once only');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.error.textContent, 'Not stored (boom (HTTP 500)). Your message is kept: press Send to try again.');
  env.els.composer.dispatch('submit');
  await tick(10);
  const posts = sends(env);
  assert.equal(posts.length, 2);
  assert.equal(posts[0].body.key, posts[1].body.key, 'a resend of the same text must not be a second message');
  await type(env, 'once only');
  env.els.composer.dispatch('submit');
  await tick(10);
  const again = sends(env)[2];
  assert.notEqual(again.body.key, posts[0].body.key);
  await type(env, 'a new one');
  env.els.composer.dispatch('submit');
  await tick(10);
  const last = sends(env)[3];
  assert.notEqual(last.body.key, again.body.key);
});

test('send: changed text after a failed send is a new message', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: (body) => (++n === 1 ? { status: 500, body: 'boom' } : { status: 201, body: own({ id: `s${n}`, text: body.text, time: new Date().toISOString() }) }) }));
  await type(env, 'first wording');
  env.els.composer.dispatch('submit');
  await tick(10);
  await type(env, 'second wording');
  env.els.composer.dispatch('submit');
  await tick(10);
  const posts = sends(env);
  assert.notEqual(posts[0].body.key, posts[1].body.key);
});

test('send: a failed send reads the agent state again', async () => {
  // The list as the page start and the send's own check see it, then after.
  let n = 0;
  const hub = hubWith({
    post: () => ({ status: 500, body: 'boom' }),
    agents: () => (++n <= 2 ? roster([BOSS()]) : roster([BOSS({ state: 'stopped', activity: undefined })])),
  });
  const env = await loadChat(hub);
  await type(env, 'x');
  env.els.composer.dispatch('submit');
  await tick(10);
  await env.runTimers();
  assert.ok(n >= 3, 'the list is read again after the failure');
  assert.equal(env.els.state.textContent, 'stopped');
  assert.equal(env.els.note.textContent, 'the assistant is offline');
  assert.equal(env.els.text.disabled, true);
});
test('send: the list cannot be read: nothing is posted, the draft stays', async () => {
  const hub = hubWith();
  const env = await loadChat(hub);
  hub.parts.agents = () => ({ status: 500, body: 'cannot list the agents\n' });
  await type(env, 'hold on');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.error.textContent, 'Not sent: cannot list the agents (HTTP 500)');
  assert.equal(env.els.text.value, 'hold on');
  assert.equal(env.els.send.disabled, false);
});

test('a sent message does not hide a hole behind it', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: page(100), more: true } }) });
  const env = await loadChat(hub);
  // 200 more arrive unseen; then the operator sends. The newest page now
  // holds the sent id, which must not count as overlap with what was shown.
  hub.parts.history = () => ({ status: 502, body: '' });
  hub.parts.post = (body) => ({ status: 201, body: { message: msg(301, { id: 'sent', text: body.text, ...MINE }) } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(301, { id: 'sent', text: 'hello', ...MINE }), ...page(300, 49)], more: true } });
  await env.poll();
  const rows = said(env);
  assert.equal(rows.length, 50, 'the list restarts from the newest page');
  assert.match(rows[0], /msg 252$/);
  assert.match(rows[49], /hello$/);
});

test('a "Load earlier" answer that lands after a restart is dropped', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: page(100), more: true } }) });
  const env = await loadChat(hub);
  let releaseOlder;
  hub.parts.history = (path) => (path.includes('before=51')
    ? new Promise((r) => (releaseOlder = () => r({ status: 200, body: { messages: page(50), more: true } })))
    : { status: 200, body: { messages: page(300), more: true } });
  env.els.older.dispatch('click');
  await tick(5);
  await env.poll(); // the restart
  releaseOlder();
  await tick(5);
  assert.equal(env.els.older.disabled, false, 'the button comes back even when its answer is dropped');
  assert.equal(env.rows().length, 50);
  assert.match(env.rows()[0], /msg 251$/);
  // The next "Load earlier" continues from the new list's oldest.
  hub.parts.history = (path) => ({ status: 200, body: { messages: path.includes('before=251') ? page(250) : page(300), more: true } });
  env.els.older.dispatch('click');
  await tick(5);
  assert.match(env.rows()[0], /msg 201$/);
});

test('paging: before=<oldest id> until the page says there is no more', async () => {
  const hub = hubWith({ history: (path) => {
    if (path.includes('before=51')) return { status: 200, body: { messages: page(50, 10), more: false } };
    return { status: 200, body: { messages: page(100), more: true } };
  } });
  const env = await loadChat(hub);
  assert.equal(env.count('GET', `${HISTORY}?limit=50`), 1, 'the first read has no before');
  assert.equal(env.els.older.hidden, false);
  env.els.older.dispatch('click');
  await tick(5);
  assert.equal(env.count('GET', `${HISTORY}?limit=50&before=51`), 1);
  assert.equal(env.rows().length, 60);
  assert.equal(env.els.older.hidden, true, 'more: false hides Load earlier');
  for (const c of env.calls) assert.ok(!c.path.includes('cursor='), c.path);
});

test('Enter sends with a keyboard and mouse, and only a plain Enter', async () => {
  const env = await loadChat(hubWith());
  const key = async (ev) => {
    let prevented = false;
    await type(env, 'typed');
    env.els.text.dispatch('keydown', { key: 'Enter', preventDefault: () => (prevented = true), ...ev });
    await tick(10);
    return prevented;
  };
  const posts = () => env.count('POST', HISTORY);
  for (const ev of [{ shiftKey: true }, { isComposing: true }, { keyCode: 229 }, { key: 'a' }]) {
    assert.equal(await key(ev), false, JSON.stringify(ev));
    assert.equal(posts(), 0, JSON.stringify(ev));
  }
  env.pointerFine = false; // a touch screen: Enter is a new line
  assert.equal(await key({}), false);
  assert.equal(posts(), 0);
  env.pointerFine = true;
  assert.equal(await key({}), true);
  assert.equal(posts(), 1);
});

test('a draft survives a reload', async () => {
  const env = await loadChat(hubWith(), { store: { [DRAFT('boss')]: 'half a thought' } });
  assert.equal(env.els.text.value, 'half a thought');
});

// A tab whose keys are of another format, or of
// none (a page before the key), starts with every lever-chat-* key cleared.
for (const format of [null, '1']) {
  test(`keys of format ${format} are cleared at start`, async () => {
    // undefined: no key (the fake's store reads it as absent).
    const store = { [DRAFT('boss')]: 'an old draft', 'lever-chat-unsent:x:y': '{}', 'other-key': 'kept', 'lever-chat-format': format ?? undefined };
    const env = await loadChat(hubWith(), { store });
    assert.equal(env.store['lever-chat-format'], '2');
    assert.equal(env.store['other-key'], 'kept');
    assert.equal(env.store['lever-chat-unsent:x:y'], undefined);
    assert.equal(env.els.text.value, '');
  });
}

test('the stream coming back after an error reads the history again', async () => {
  const env = await loadChat(hubWith());
  const reads = () => env.count('GET', HISTORY);
  await env.runTimers();
  const before = reads();
  env.streams[0].emit('open');
  await env.runTimers();
  assert.equal(reads(), before, 'a first open is no reason to read');
  env.streams[0].emit('error');
  env.streams[0].emit('open');
  await env.runTimers();
  assert.equal(reads(), before + 1);
});

test('coming back to the page reads again at once', async () => {
  const env = await loadChat(hubWith());
  await env.runTimers();
  const before = env.count('GET', HISTORY);
  document.dispatch('visibilitychange');
  await tick(5);
  await env.runTimers();
  assert.ok(env.count('GET', HISTORY) > before);
});

test('no hub record: the fields are off even if the browser restored them on', async () => {
  const env = await loadChat(hubWith({ agents: () => roster([BOSS({ state: 'no-record' })]) }), { fieldsEnabled: true });
  assert.equal(env.els.text.disabled, true);
  assert.equal(env.els.send.disabled, true);
});

function storingHub(lose) {
  const stored = [];
  let posts = 0;
  const hub = hubWith({
    post: (body) => {
      posts++;
      const known = stored.find((m) => m.key === body.key);
      if (known) return { status: 200, body: own({ id: known.id, text: body.text }) };
      stored.push({ key: body.key, id: `s${stored.length + 1}`, text: body.text });
      if (lose(posts)) return { status: 500, body: 'boom' };
      return { status: 201, body: own({ id: `s${stored.length}`, text: body.text, time: new Date(1.8e12 + stored.length).toISOString() }) };
    },
    history: () => ({ status: 200, body: { messages: stored.map((m, i) => msg(i, { id: m.id, text: m.text, ...MINE })).reverse() } }),
  });
  hub.stored = stored;
  return hub;
}

test('send: a stored record that is junk, undated or past 10 minutes is ignored and removed; a fresh one keeps its key', async () => {
  const old = Date.now() - 11 * 60000;
  for (const junk of ['{', 'null', '7', '[]', '{"text":1,"key":2}', '{"text":"a","key":""}', '{"text":"a"}', '{"__proto__":{"text":"a","key":"k"}}',
    JSON.stringify({ text: 'a', key: 'k' }), JSON.stringify({ text: 'a', key: 'k', at: 'now' }), JSON.stringify({ text: 'a', key: 'k', at: old }),
    JSON.stringify({ text: 'a', key: 'k', at: Date.now() + 11 * 60000 })]) {
    const env = await loadChat(hubWith(), { store: { [UNSENT('boss')]: junk, [DRAFT('boss')]: 'a' } });
    assert.equal(env.els.text.disabled, false, junk);
    assert.equal(env.store[UNSENT('boss')] === junk, false, junk);
    env.els.composer.dispatch('submit');
    await tick(10);
    assert.notEqual(sends(env)[0].body.key, 'k', junk);
  }
  // A fresh one is used (other fields are not needed: the broker finds a
  // repeat by key).
  for (const good of [JSON.stringify({ text: 'a', key: 'k', at: Date.now() - 60000 }), JSON.stringify({ text: 'a', key: 'k', at: Date.now(), tries: 3 })]) {
    const env = await loadChat(hubWith(), { store: { [UNSENT('boss')]: good, [DRAFT('boss')]: 'a' } });
    env.els.composer.dispatch('submit');
    await tick(10);
    assert.equal(sends(env)[0].body.key, 'k', good);
  }
});

test('send: a refused message sent again keeps its key', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: (body) => (++n === 1 ? { status: 500, body: 'boom' } : { status: 201, body: own({ id: 's', text: body.text, time: new Date().toISOString() }) }) }));
  await type(env, 'retry me');
  env.els.composer.dispatch('submit');
  await tick(10);
  env.els.composer.dispatch('submit');
  await tick(10);
  const posts = sends(env);
  assert.equal(posts[0].body.key, posts[1].body.key);
});

test('a request that never answers is given up on, and the page goes on', async () => {
  const hub = hubWith();
  const env = await loadChat(hub);
  const never = () => new Promise(() => {});
  // A history read hangs: later signals must still get a read.
  hub.parts.history = never;
  await env.poll();
  const stuck = env.count('GET', HISTORY);
  await env.poll();
  assert.equal(env.count('GET', HISTORY), stuck, 'one read at a time');
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(1)] } });
  await env.runTimers(Infinity); // the time limit passes
  await env.poll();
  assert.equal(env.rows().length, 1, 'reads resume after the hung one is dropped');
  // A send whose list check hangs does not lock the composer for ever.
  hub.parts.agents = never;
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(env.els.send.disabled, true);
  await env.runTimers(Infinity);
  assert.match(env.els.conn.textContent, /^Reconnecting/, 'no answer in time is a lost connection');
  assert.equal(env.els.text.value, 'hello');
  // A hung "Load earlier" gives the button back too.
  hub.parts.agents = defaultAgents;
  hub.parts.history = (path) => (path.includes('before=') ? never() : { status: 200, body: { messages: page(100), more: true } });
  await env.poll();
  env.els.older.dispatch('click');
  await tick(5);
  assert.equal(env.els.older.disabled, true);
  await env.runTimers(Infinity);
  assert.equal(env.els.older.disabled, false);
});

test('a finished request leaves no time limit behind', async () => {
  const env = await loadChat(hubWith());
  await env.runTimers();
  assert.deepEqual(env.timers.filter((t) => t.ms > 10000), []);
});

test('a redirect on a read is never taken for an answer', async () => {
  // The front's own sign-in lapsed: every request is redirected.
  for (const part of ['agents', 'history']) {
    for (const answer of [{ redirect: true }, { status: 302, body: '' }]) {
      const env = await loadChat(hubWith({ [part]: () => answer }));
      if (part === 'agents') {
        assert.equal(env.els.listnote.textContent, 'The room list cannot be read yet: sign-in is needed again: reload the page. Trying again.');
        assert.equal(env.els.text.disabled, true);
      } else {
        assert.match(env.els.notice.textContent, /Cannot read the room: sign-in is needed again: reload the page$/);
        assert.equal(env.rows().length, 0);
      }
    }
  }
});

test('the list failing after a good read: rows stay, chips read unknown, retry; the box stays on while it reconnects', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await loadChat(hub);
  for (const [part, fail, lost] of [['agents', () => ({ status: 502, body: 'x' }), true], ['agents', () => ({ down: true }), true], ['agents', () => ({ redirect: true })],
    ['agents', () => ({ status: 200, body: 'null' })], ['rooms', () => ({ status: 502, body: 'x' }), true], ['rooms', () => ({ status: 200, body: { rooms: 7 } })]]) {
    const was = hub.parts[part];
    hub.parts[part] = fail;
    await env.poll();
    assert.deepEqual(env.roomRows(), ['boss |  |  | [unknown]', 'w1 |  |  | [unknown]'], part);
    if (lost) {
      assert.equal(env.els.text.disabled, false, 'text can be typed while the page reconnects');
      assert.equal(env.els.conn.textContent, 'Reconnecting…');
      assert.equal(env.els.listnote.textContent, 'Reconnecting…');
    } else {
      assert.match(env.els.listnote.textContent, /^The room list cannot be read: .*\. Trying again\.$/);
      assert.equal(env.els.conn.textContent, fail().redirect ? 'Sign-in is needed again: reload the page.' : '');
      assert.equal(env.els.text.disabled, !fail().redirect);
    }
    assert.equal(env.rows().length, 1, 'the room stays');
    hub.parts[part] = was;
    await env.poll();
    assert.equal(env.els.conn.textContent, '');
  }
  assert.equal(env.reloads, 0);
  assert.deepEqual(env.roomRows(), ['boss |  |  | [working]', 'w1 |  |  | [running]']);
  assert.equal(env.els.text.disabled, false);
  assert.equal(env.els.listnote.hidden, true);
});

const UNCLEAR = /^Not stored \(.*\)\. Your message is kept: press Send to try again\.$/;

test('send: a fault keeps the draft and its key; a refusal says not sent', async () => {
  for (const [answer, want] of [
    [{ status: 500, body: 'boom' }, UNCLEAR],
    [{ status: 505, body: '' }, UNCLEAR],
    [{ redirect: true }, UNCLEAR],
    [{ status: 400, body: { error: { message: 'too long' } } }, /^Not sent: too long \(HTTP 400\)$/],
    [{ status: 403, body: { error: 'not-allowed' } }, /^Not sent: you may not post in this room$/],
    [{ status: 409, body: { error: 'conflict' } }, /^Not sent: the room changed; press Send again$/],
    [{ status: 409, body: { error: 'key-reused' } }, /^Not sent: the page sent two messages under one key; press Send again$/],
    [{ status: 429, body: { error: { message: 'slow down' } } }, /^Not sent: slow down \(HTTP 429\)$/],
  ]) {
    const env = await loadChat(hubWith({ post: () => answer }));
    await type(env, 'yes');
    env.els.composer.dispatch('submit');
    await tick(10);
    assert.match(env.els.error.textContent, want, JSON.stringify(answer));
    assert.equal(env.els.text.value, 'yes', 'the draft always stays without a stored message');
    assert.equal(!!env.store[UNSENT('boss')], !answer.status || answer.status >= 500, `the key stays only after a fault: ${JSON.stringify(answer)}`);
    assert.equal(said(env).length, 0);
  }
});

test('send: stored but the answer was lost: the retry is answered 200, nothing is stored twice', async () => {
  const hub = storingHub((n) => n === 1);
  const env = await loadChat(hub);
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.match(env.els.error.textContent, UNCLEAR);
  assert.equal(env.els.text.value, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(hub.stored.length, 1);
  const posts = sends(env);
  assert.equal(posts[0].body.key, posts[1].body.key);
  // 200 is stored, as 201 is: the draft clears and the message shows.
  assert.equal(env.els.error.hidden, true);
  assert.equal(env.els.text.value, '');
  assert.equal(env.store[UNSENT('boss')], undefined);
  assert.equal(env.els.send.disabled, false, 'Send does not rest after a repeat');
  assert.deepEqual(said(env).map((r) => r.split(':')[0]), ['msg mine']);
  // One more press is a second message, under a new key.
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(hub.stored.length, 2);
  assert.equal(env.els.text.value, '');
});

test('send: success on 201 and on 200 alike', async () => {
  for (const status of [201, 200]) {
    const env = await loadChat(hubWith({ post: (body) => ({ status, body: own({ id: 's1', text: body.text, time: new Date().toISOString(), states: { boss: 'pending' } }) }) }));
    await type(env, 'hi');
    env.els.composer.dispatch('submit');
    await tick(10);
    assert.equal(env.els.text.value, '', String(status));
    assert.equal(env.store[DRAFT('boss')], '');
    assert.equal(env.store[UNSENT('boss')], undefined);
    assert.equal(env.els.error.hidden, true);
    assert.match(said(env)[0], /^msg mine: You .* \/ hi$/, String(status));
  }
});

test('send: not stored the first time: the retry stores it once and clears the draft', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: (body) => (++n === 1 ? { status: 500, body: 'boom' } : { status: 201, body: own({ id: 's', text: body.text, time: new Date().toISOString() }) }) }));
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.text.value, '');
  assert.equal(said(env).length, 1);
  assert.equal(env.els.error.hidden, true);
  assert.equal(env.store[UNSENT('boss')], undefined);
});

test('send: the history never settles a send: only the answer to the key does', async () => {
  // Whatever the history shows after a failed send, the page concludes
  // nothing: the error and the draft stay. Each of these could be guessed
  // as "it arrived", and none of them is the failed send.
  const own = (over) => msg(1, { text: 'yes', ...MINE, ...over });
  for (const [name, firstRead, laterRead] of [
    ['an old message with the same words, first read failed', { status: 502, body: '' }, { status: 200, body: { messages: [own()] } }],
    ['a first read that was not a history at all', { status: 200, body: '<html>front</html>' }, { status: 200, body: { messages: [own()] } }],
    ['the same words from another tab', { status: 200, body: { messages: [] } }, { status: 200, body: { messages: [own({ id: 'other-tab' })] } }],
    ['a row with no id', { status: 200, body: { messages: [] } }, { status: 200, body: { messages: [own({ id: undefined })] } }],
    ['the manager saying the same words', { status: 200, body: { messages: [] } }, { status: 200, body: { messages: [own({ fromKind: 'agent', from: 'boss', mine: false })] } }],
  ]) {
    const hub = hubWith({ history: () => firstRead, post: () => ({ status: 500, body: 'boom' }) });
    const env = await loadChat(hub);
    await type(env, 'yes');
    env.els.composer.dispatch('submit');
    await tick(10);
    hub.parts.history = () => laterRead;
    await env.poll();
    await env.poll();
    assert.match(env.els.error.textContent, UNCLEAR, name);
    assert.equal(env.els.text.value, 'yes', name);
    assert.ok(env.store[UNSENT('boss')], name);
  }
});

test('send: a message stored a moment ago does not answer for the next one', async () => {
  // "yes" is stored (201). A second "yes" fails without reaching the broker. It
  // gets its own key, so the retry stores it: two messages, as sent.
  const hub = storingHub((n) => false);
  const env = await loadChat(hub);
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  const store = hub.parts.post;
  hub.parts.post = () => ({ status: 500, body: 'boom' });
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.match(env.els.error.textContent, UNCLEAR);
  hub.parts.post = store;
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(hub.stored.length, 2);
  assert.equal(env.els.text.value, '');
});

test('send: after a reload the retry still goes under the first key', async () => {
  const hub = storingHub((n) => n === 1);
  const first = await loadChat(hub);
  await type(first, 'yes');
  first.els.composer.dispatch('submit');
  await tick(10);
  const again = await loadChat(hub, { store: first.store });
  assert.equal(again.els.text.value, 'yes');
  assert.equal(said(again).length, 1, 'the stored message shows; the page still concludes nothing');
  assert.equal(again.els.error.hidden, true);
  again.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(hub.stored.length, 1);
  assert.equal(again.els.text.value, '', 'the repeat is answered 200: stored');
  assert.equal(again.els.error.hidden, true);
});

test('send: a reload while the post is under way keeps the key with the draft', async () => {
  // The hub stores the message; the page reloads before the answer. The
  // draft comes back, and it must come back with its key, or Send stores a
  // second copy without a word.
  const hub = storingHub(() => false);
  let release;
  const store = hub.parts.post;
  hub.parts.post = (body) => {
    const answer = store(body);
    return new Promise((r) => (release = () => r(answer)));
  };
  const first = await loadChat(hub);
  await type(first, 'yes');
  first.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(hub.stored.length, 1);
  assert.ok(first.store[UNSENT('boss')], 'the record is written before the post');
  hub.parts.post = store;
  const again = await loadChat(hub, { store: { ...first.store } });
  assert.equal(again.els.text.value, 'yes');
  again.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(hub.stored.length, 1, 'the same key: the broker answers with the message it has');
  assert.equal(again.els.text.value, '');
  release();
});

test('send: a retry refused after a fault keeps the key the first attempt may be stored under', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: () => (++n === 1 ? { status: 500, body: 'boom' } : { status: 429, body: { error: { message: 'slow down' } } }) }));
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  const key = JSON.parse(env.store[UNSENT('boss')]).key;
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.error.textContent, 'Not sent: slow down (HTTP 429)');
  assert.equal(env.els.text.value, 'yes');
  assert.equal(JSON.parse(env.store[UNSENT('boss')]).key, key, 'the key stays for the next press');
  // A key the broker says is taken is dropped.
  let m = 0;
  const taken = await loadChat(hubWith({ post: () => (++m === 1 ? { status: 500, body: 'boom' } : { status: 409, body: { error: 'key-reused' } }) }));
  await type(taken, 'yes');
  for (let i = 0; i < 2; i++) {
    taken.els.composer.dispatch('submit');
    await tick(10);
  }
  assert.equal(taken.store[UNSENT('boss')], undefined);
});

test('send: a first attempt that is refused is done with: its key is not kept', async () => {
  const env = await loadChat(hubWith({ post: () => ({ status: 400, body: { error: { message: 'no' } } }) }));
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.error.textContent, 'Not sent: no (HTTP 400)');
  assert.equal(env.store[UNSENT('boss')], undefined);
});

test('send: a success that is no stored message keeps the draft and the key, and its body is not shown', async () => {
  // Something in the proxy's place (a front, a cache) answered: the broker
  // may hold the message. Never "stored", and the other party's body is not shown.
  let n = 0;
  const hub = hubWith({ post: (body) => (++n === 1 ? { status: 200, body: { id: 'x', content: '<b>front page</b>' } } : { status: 200, body: own({ id: 'x', text: body.text }) }) });
  const env = await loadChat(hub);
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.error.textContent, 'Not stored (unexpected answer (HTTP 200)). Your message is kept: press Send to try again.');
  assert.equal(env.els.text.value, 'yes');
  assert.equal(env.rows().length, 0);
  assert.ok(env.store[UNSENT('boss')]);
  // The retry goes under the same key, and the broker's repeat is stored.
  env.els.composer.dispatch('submit');
  await tick(10);
  const posts = sends(env);
  assert.equal(posts[0].body.key, posts[1].body.key);
  assert.equal(env.els.text.value, '');
});

test('send: a retry answered with a success that is no message does not show its body', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: () => (++n === 1 ? { status: 500, body: 'boom' } : { status: 200, body: '<html>Sent. All good.</html>' }) }));
  await type(env, 'yes');
  env.els.composer.dispatch('submit');
  await tick(10);
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.match(env.els.error.textContent, /^Not stored \(unexpected answer \(HTTP 200\)\)\./);
  assert.equal(env.els.text.value, 'yes');
});

test('a held Enter is one send', async () => {
  const env = await loadChat(hubWith());
  await type(env, 'once');
  let prevented = 0;
  for (let i = 0; i < 5; i++) env.els.text.dispatch('keydown', { key: 'Enter', repeat: i > 0, preventDefault: () => prevented++ });
  await tick(10);
  assert.equal(env.count('POST', HISTORY), 1);
  assert.equal(prevented, 5, 'the repeats add no new lines to the draft either');
  await type(env, 'twice');
  env.els.text.dispatch('keydown', { key: 'Enter', repeat: true });
  await tick(10);
  assert.equal(env.count('POST', HISTORY), 1, 'a repeat alone sends nothing');
});


test('start shows the list in the server\'s order with chips and badges', async () => {
  const env = await load(hubWith({ agents: () => roster([BOSS({ activity: 'waiting', unread: 2 }), A('w1', { state: 'suspended', label: 'Via Roma 12' }), A('w2', { access: 'see', state: 'stopped' })]) }));
  assert.deepEqual(env.roomRows(), ['boss | 2 |  | [running]', 'w1 |  |  | [suspended]']);
  assert.equal(env.document.body.classList.contains('chatting'), false);
  assert.equal(env.els.composer.hidden, true);
  assert.equal(env.count('GET', '/lever/api/rooms/'), 0, 'nothing opened yet');
  assert.equal(env.streams.length, 1, 'one stream for the page');
  assert.equal(env.streams[0].url, '/lever/api/events');
  assert.equal(env.els.whoami.textContent, 'op · operator');
  assert.equal(env.els.showmembers.hidden, true, 'no room, no members');
  assert.equal(env.els['rooms-title'].hidden, true, 'no group room: no heading');
  assert.equal(env.els['direct-title'].hidden, false);
});

test('with chat on a central server the list says where chat is kept, as text', async () => {
  const env = await load(hubWith({ agents: () => roster([BOSS()], { chatServer: '<b>relay.example.com</b>' }) }));
  assert.equal(env.els.chathost.hidden, false);
  assert.equal(env.els.chathost.textContent, 'Chat is kept on <b>relay.example.com</b>');
  assert.equal(env.els.chathost.children.length, 0, 'a text node, never markup');
  const local = await load(hubWith({ agents: () => roster([BOSS()]) }));
  assert.equal(local.els.chathost.hidden, true, 'local chat: no line');
});

test('a tap opens the chat: name, label, state, history', async () => {
  const env = await load(hubWith({ agents: () => roster([BOSS(), A('w1', { label: 'Via Roma 12' })]), history: () => ({ status: 200, body: { messages: [msg(1, { from: 'w1' })] } }) }));
  await env.clickRoom('w1');
  assert.equal(env.document.body.classList.contains('chatting'), true);
  assert.equal(env.els.room.textContent, 'w1');
  assert.equal(env.els.label.textContent, 'Via Roma 12');
  assert.equal(env.els.label.hidden, false);
  assert.equal(env.els.state.textContent, 'running');
  assert.equal(env.count('GET', `/lever/api/rooms/${roomOf('w1')}/messages?limit=50`), 1);
  assert.match(env.rows()[0], /^msg agent: w1 .* \/ msg 1$/);
  assert.equal(env.store['lever-chat-open'], roomOf('w1'));
  assert.equal(env.els.direct.children[1].className, 'current');
  assert.equal(env.els.avatar.textContent, 'W1');
  assert.equal(env.els.showmembers.hidden, true, 'a chat with one agent has no members panel');
  assert.equal(env.els.memberpanel.open, undefined);
});

test('a hostile label is text', async () => {
  const evil = '<img src=x onerror=alert(1)>';
  const env = await load(hubWith({ agents: () => roster([A('w1', { label: `${evil}‮\n${'x'.repeat(100)}` })]) }), { store: { 'lever-chat-open': roomOf('w1') } });
  const label = env.els.label.textContent;
  assert.ok(label.startsWith(evil));
  assert.equal([...label].length, 60, 'a label is cut to 60 characters');
  assert.equal(/[‮\n]/.test(label), false);
  assert.equal(env.els.room.textContent, 'w1', 'the name comes first, by itself');
});

test('the state table drives the composer', async () => {
  for (const [state, disabled, note, ask] of [
    ['running', false, '', false],
    ['starting', false, 'starting – your message waits until it runs', false],
    ['suspended', false, 'asleep – your message wakes it', false],
    ['stopped', false, 'asleep – your message wakes it', false],
    ['error', true, '', true],
    ['no-record', true, '', true],
    ['not-fresh', true, '', true],
    ['unknown', true, 'state unknown – retrying', false],
  ]) {
    const env = await load(hubWith({ agents: () => roster([BOSS(), A('w1', { state })]) }), { store: { 'lever-chat-open': roomOf('w1') } });
    assert.equal(env.els.text.disabled, disabled, state);
    assert.equal(env.els.send.disabled, disabled, state);
    assert.equal(env.els.note.textContent, note, state);
    assert.equal(env.els.note.hidden, !note, state);
    assert.equal(env.els.ask.hidden, !ask, state);
    assert.equal(env.els.state.className, disabled ? 'state bad' : 'state ok', state);
  }
  for (const state of ['suspended', 'stopped', 'error', 'no-record', 'not-fresh']) {
    const env = await loadChat(hubWith({ agents: () => roster([BOSS({ state, activity: undefined })]) }));
    assert.equal(env.els.text.disabled, true, `manager ${state}`);
    assert.equal(env.els.note.textContent, 'the assistant is offline', `manager ${state}`);
  }
});

test('a contact sees a stopped worker with input off and the ask button; an operator may wake it', async () => {
  const contact = (agents) => roster(agents, { login: 'c', tier: 'contact', console: undefined });
  let env = await load(hubWith({ agents: () => contact([BOSS({ terminal: undefined }), A('w1', { state: 'stopped', terminal: undefined })]) }), { store: { 'lever-chat-open': roomOf('w1') } });
  assert.equal(env.els.text.disabled, true);
  assert.equal(env.els.ask.hidden, false);
  assert.equal(env.els.ask.textContent, 'Ask the manager to start w1');
  env = await load(hubWith({ agents: () => contact([BOSS({ terminal: undefined }), A('w1', { state: 'suspended', terminal: undefined })]) }), { store: { 'lever-chat-open': roomOf('w1') } });
  assert.equal(env.els.text.disabled, false);
  assert.equal(env.els.note.textContent, 'asleep – your message wakes it');
  env = await load(hubWith({ agents: () => roster([BOSS(), A('w1', { state: 'stopped' })]) }), { store: { 'lever-chat-open': roomOf('w1') } });
  assert.equal(env.els.text.disabled, false);
  assert.equal(env.els.ask.hidden, true);
});

test('Ask the manager opens the manager chat with an editable draft, sending nothing', async () => {
  const env = await load(hubWith({ agents: () => roster([BOSS(), A('deal-3', { state: 'no-record' })]) }), { store: { 'lever-chat-open': roomOf('deal-3') } });
  assert.equal(env.els.ask.hidden, false);
  assert.equal(env.els.ask.textContent, 'Ask the manager to start deal-3');
  env.els.ask.dispatch('click');
  await tick(5);
  assert.equal(env.els.room.textContent, 'boss');
  assert.equal(env.els.text.value, 'Please start deal-3 for me.');
  assert.equal(env.store[DRAFT('boss')], 'Please start deal-3 for me.');
  assert.equal(sends(env).length, 0);
  // A draft the manager chat already had is kept; the ask goes after it.
  const kept = await load(hubWith({ agents: () => roster([BOSS(), A('deal-3', { state: 'error' })]) }), { store: { 'lever-chat-open': roomOf('deal-3'), [DRAFT('boss')]: 'hello' } });
  kept.els.ask.dispatch('click');
  await tick(5);
  assert.equal(kept.els.text.value, 'hello\nPlease start deal-3 for me.');
});

test('a contact who may not message the manager gets no ask button', async () => {
  const env = await load(hubWith({ agents: () => roster([A('deal-3', { state: 'no-record' })], { tier: 'contact', console: undefined }) }), { store: { 'lever-chat-open': roomOf('deal-3') } });
  assert.equal(env.els.ask.hidden, true);
  assert.equal(env.els.text.disabled, true);
  assert.equal(env.els.state.textContent, 'no record');
});

test('opening a chat marks it read and the badge drops on the next list', async () => {
  let unread = 2;
  const env = await load(hubWith({
    agents: () => roster([BOSS({ unread })]),
    history: () => ({ status: 200, body: { messages: [msg(2), msg(1)] } }),
    read: () => {
      unread = 0;
      return { status: 204, body: '' };
    },
  }), { store: { 'lever-chat-open': roomOf('boss') } });
  const marks = () => env.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/read'));
  assert.equal(marks().length, 0, 'nothing is marked read before the user acts');
  assert.equal(env.roomRows()[0], 'boss | 2 |  | [working]');
  await env.act();
  assert.equal(marks().length, 1);
  assert.equal(marks()[0].path, `/lever/api/rooms/${roomOf('boss')}/read`);
  assert.deepEqual(marks()[0].body, { id: 'm002' });
  await env.poll();
  assert.equal(env.roomRows()[0], 'boss |  |  | [working]');
  assert.equal(marks().length, 1, 'the same newest message is not marked twice');
});

test('a hidden page marks nothing read', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await loadChat(hub);
  const marks = () => env.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/read')).length;
  await env.act();
  assert.equal(marks(), 1);
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(2), msg(1)] } });
  document.visibilityState = 'hidden';
  env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('boss') }) });
  await env.runTimers();
  assert.equal(marks(), 1);
});

// A link from another site can open the page and choose the chat with
// #agent=, even in a window it closes again: nothing is marked read until
// the user acts on the page.
test('a page nobody has acted on marks nothing read', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [msg(2), msg(1)] } }) });
  const marks = (env) => env.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/read'));
  const env = await load(hub, { hash: '#agent=boss' });
  assert.equal(env.els.room.textContent, 'boss', 'the hash still opens the chat');
  env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('boss') }) });
  await env.poll();
  assert.equal(marks(env).length, 0);
  // The first key marks the open chat read at once, and the next history read
  // with a newer message marks again.
  await env.act('keydown');
  assert.deepEqual(marks(env).map((c) => c.body), [{ id: 'm002' }]);
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(3), msg(2), msg(1)] } });
  env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('boss') }) });
  await env.runTimers();
  assert.deepEqual(marks(env).map((c) => c.body), [{ id: 'm002' }, { id: 'm003' }]);
  await env.act('touchstart');
  assert.equal(marks(env).length, 2, 'only the first act marks by itself');
  // A browser's sticky activation counts as an act.
  const active = await loadChat(hub, { activation: { hasBeenActive: true } });
  assert.equal(marks(active).length, 1);
  const inactive = await loadChat(hub, { activation: { hasBeenActive: false } });
  assert.equal(marks(inactive).length, 0);
});

// A tap on one of lever's notifications reaches an open page as a message
// from its own service worker, which counts as an act.
test('a notification tap on an open page marks its chat read', async () => {
  const hub = hubWith({ agents: () => roster([BOSS(), A('w1')]), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await load(hub, { push: { permission: 'granted' } });
  const marks = () => env.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/read'));
  assert.equal(marks().length, 0);
  env.swMessage({ agent: 'w1' });
  await env.runTimers();
  assert.deepEqual(marks().map((c) => c.path), [`/lever/api/rooms/${roomOf('w1')}/read`]);
});

test('a chat event reloads the list and the open history', async () => {
  const env = await loadChat(hubWith());
  await env.runTimers();
  const lists = env.count('GET', '/lever/api/agents');
  const reads = env.count('GET', HISTORY);
  env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('boss') }) });
  await env.runTimers();
  assert.equal(env.count('GET', '/lever/api/agents'), lists + 1);
  assert.equal(env.count('GET', HISTORY), reads + 1);
  // Another agent's update reads the list (its badge), not the open chat.
  env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('w1') }) });
  await env.runTimers();
  assert.equal(env.count('GET', '/lever/api/agents'), lists + 2);
  assert.equal(env.count('GET', HISTORY), reads + 1);
  assert.equal(env.count('GET', `/lever/api/rooms/${roomOf('w1')}/`), 0);
});

test('the list is read every 15 s while the page shows', async () => {
  const env = await load(hubWith());
  assert.deepEqual(env.intervals.map((i) => i.ms), [15000]);
  const lists = env.count('GET', '/lever/api/agents');
  const rooms = env.count('GET', '/lever/api/rooms');
  await env.poll();
  assert.equal(env.count('GET', '/lever/api/agents'), lists + 1);
  assert.equal(env.calls.filter((c) => c.path === '/lever/api/rooms').length, rooms + 1);
  document.visibilityState = 'hidden';
  await env.poll();
  assert.equal(env.count('GET', '/lever/api/agents'), lists + 1);
});

test('back returns to the list', async () => {
  const env = await loadChat(hubWith());
  assert.equal(env.document.body.classList.contains('chatting'), true);
  env.els.back.dispatch('click');
  await tick(5);
  assert.equal(env.document.body.classList.contains('chatting'), false);
  assert.equal(env.store['lever-chat-open'], undefined);
  assert.equal(env.els.composer.hidden, true);
  assert.equal(env.rows().length, 0);
  await type(env, 'ignored without a chat');
  env.els.direct.children[0].children[0].dispatch('click');
  await tick(5);
  assert.equal(env.els.room.textContent, 'boss');
});

test('drafts are kept per room', async () => {
  const env = await loadChat(hubWith());
  await type(env, 'for boss');
  env.els.direct.children[1].children[0].dispatch('click');
  await tick(5);
  assert.equal(env.els.text.value, '');
  await type(env, 'for w1');
  env.els.direct.children[0].children[0].dispatch('click');
  await tick(5);
  assert.equal(env.els.text.value, 'for boss');
  assert.equal(env.store[DRAFT('w1')], 'for w1');
});

test('an open chat that left the list goes back to the list', async () => {
  const hub = hubWith();
  const env = await load(hub, { store: { 'lever-chat-open': roomOf('w1') } });
  assert.equal(env.els.room.textContent, 'w1');
  hub.parts.agents = () => roster([BOSS()]);
  await env.poll();
  assert.equal(env.document.body.classList.contains('chatting'), false);
  assert.deepEqual(env.roomRows(), ['boss |  |  | [working]']);
  // A stored id the list does not have opens nothing.
  const gone = await load(hubWith(), { store: { 'lever-chat-open': roomOf('nope') } });
  assert.equal(gone.document.body.classList.contains('chatting'), false);
  assert.equal(gone.count('GET', '/lever/api/rooms/'), 0);
});

test('a send to one agent stays with it when another chat opens meanwhile', async () => {
  let release;
  const hub = hubWith({ post: (body) => new Promise((r) => (release = () => r({ status: 201, body: own({ id: 's', text: body.text, time: new Date().toISOString() }) }))) });
  const env = await loadChat(hub);
  await type(env, 'to boss');
  env.els.composer.dispatch('submit');
  await tick(5);
  env.els.direct.children[1].children[0].dispatch('click');
  await tick(5);
  await type(env, 'to w1');
  release();
  await tick(5);
  assert.equal(sends(env)[0].path, HISTORY);
  assert.equal(env.els.text.value, 'to w1', 'the other chat\'s draft is not touched');
  assert.equal(env.store[DRAFT('boss')], '', 'the sent draft is cleared where it belongs');
  assert.equal(env.store[UNSENT('boss')], undefined);
  assert.equal(env.rows().length, 0, 'the stored message is not shown in w1\'s chat');
});

const W1_SENDS = `/lever/api/rooms/${roomOf('w1')}/messages`;

test('wake: a message to an asleep worker wakes it, then goes under its first key', async () => {
  let state = 'suspended';
  const env = await load(hubWith({
    agents: () => roster([BOSS(), A('w1', { state })]),
    wake: () => {
      state = 'starting';
      return { status: 202, body: { state: 'starting' } };
    },
  }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(env.count('POST', '/lever/api/agents/w1/wake'), 1);
  assert.equal(env.calls.find((c) => c.path === '/lever/api/agents/w1/wake').body, undefined, 'the wake carries nothing');
  assert.equal(env.els.note.textContent, 'waking w1…');
  assert.equal(env.els.send.disabled, true);
  assert.equal(sends(env).length, 0, 'nothing is posted to an agent that is not running');
  const record = JSON.parse(env.store[UNSENT('w1')]);
  assert.deepEqual(Object.keys(record).sort(), ['asked', 'at', 'key', 'text']);
  assert.equal(record.text, 'hello', 'the text is kept before the wake');
  // Still starting: the page waits.
  await env.runTimers(3000);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.note.textContent, 'waking w1…', 'the list read does not hide the wake');
  state = 'running';
  await env.runTimers(3000);
  await tick(5);
  assert.equal(sends(env).length, 1);
  assert.equal(sends(env)[0].path, W1_SENDS);
  assert.equal(sends(env)[0].body.key, record.key);
  assert.equal(env.els.text.value, '');
  assert.equal(env.els.error.hidden, true);
  assert.equal(env.els.note.hidden, true);
  assert.equal(env.els.send.disabled, false);
  assert.equal(env.store[UNSENT('w1')], undefined);
});

test('wake: no running in 90 s keeps the text and says so', async () => {
  const env = await load(hubWith({ agents: () => roster([A('w1', { state: 'suspended' })]), wake: () => ({ status: 202, body: {} }) }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  for (let i = 0; i < 29; i++) await env.runTimers(3000);
  assert.equal(env.els.error.hidden, true, 'not before 90 s');
  await env.runTimers(3000);
  assert.equal(env.els.error.textContent, 'Not sent: w1 did not wake in time. Your message is kept; send it again later.');
  assert.equal(env.els.text.value, 'hello');
  assert.ok(env.store[UNSENT('w1')]);
  assert.equal(sends(env).length, 0);
  assert.equal(env.count('POST', '/lever/api/agents/w1/wake'), 1, 'one wake, then only list reads');
  assert.equal(env.els.send.disabled, false);
  assert.equal(env.els.note.textContent, 'asleep – your message wakes it');
});

test('wake: a refusal shows fixed text and keeps the message', async () => {
  for (const [status, body, re] of [
    [429, { error: 'rate-limited' }, /a minute/],
    [403, { error: 'not-allowed' }, /not allowed/],
    [503, { error: 'unavailable' }, /not available/],
    [409, { error: 'refused' }, /lever refused to wake it/],
    [502, { error: 'failed' }, /^Not sent: Waking it failed\.$/],
    [500, '<b>proxy page</b>', /^Not sent: w1 could not be woken \(HTTP 500\)\.$/],
  ]) {
    const env = await load(hubWith({ agents: () => roster([A('w1', { state: 'suspended' })]), wake: () => ({ status, body }) }), { store: { 'lever-chat-open': roomOf('w1') } });
    await type(env, 'hello');
    env.els.composer.dispatch('submit');
    await tick(10);
    assert.match(env.els.error.textContent, re, String(status));
    assert.equal(env.els.text.value, 'hello');
    assert.ok(env.store[UNSENT('w1')]);
    assert.equal(sends(env).length, 0);
    assert.equal(env.count('GET', '/lever/api/agents'), 2, 'no polling after a refusal');
    assert.equal(env.els.send.disabled, false);
  }
});

test('wake: a network fault on the wake keeps the message', async () => {
  const env = await load(hubWith({ agents: () => roster([A('w1', { state: 'stopped' })]), wake: () => ({ down: true }) }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.match(env.els.conn.textContent, /^Reconnecting/);
  assert.ok(env.store[UNSENT('w1')]);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.text.value, 'hello');
});

test('wake: already starting (409 not-asleep) waits and sends', async () => {
  let state = 'suspended';
  const env = await load(hubWith({
    agents: () => roster([A('w1', { state })]),
    wake: () => {
      state = 'starting';
      return { status: 409, body: { error: 'not-asleep', state: 'starting' } };
    },
  }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.equal(env.els.note.textContent, 'waking w1…');
  state = 'running';
  await env.runTimers(3000);
  await tick(5);
  assert.equal(sends(env).length, 1);
  assert.equal(env.els.text.value, '');
});

test('wake: an agent that goes to error instead says so and keeps the text', async () => {
  let state = 'suspended';
  const env = await load(hubWith({ agents: () => roster([A('w1', { state })]), wake: () => ({ status: 202, body: {} }) }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  state = 'error';
  await env.runTimers(3000);
  assert.equal(env.els.error.textContent, 'Not sent: w1 did not wake (error).');
  assert.equal(env.els.text.value, 'hello');
  assert.equal(sends(env).length, 0);
});

test('wake: a list that cannot be read during the wake is waited out', async () => {
  let n = 0;
  const env = await load(hubWith({
    agents: () => {
      n++;
      if (n <= 2) return roster([A('w1', { state: 'suspended' })]);
      return n === 3 ? { status: 502, body: '' } : roster([A('w1')]);
    },
    wake: () => ({ status: 202, body: {} }),
  }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  await env.runTimers(3000);
  assert.equal(sends(env).length, 0);
  await env.runTimers(3000);
  await tick(5);
  assert.equal(sends(env).length, 1);
});

test('wake: a reload during the wake keeps the text and its key', async () => {
  const record = JSON.stringify({ text: 'hello', key: 'k-wake', at: Date.now() });
  // Still asleep after the reload: the same key goes with the wake and the post.
  let state = 'suspended';
  const env = await load(hubWith({
    agents: () => roster([A('w1', { state })]),
    wake: () => {
      state = 'running';
      return { status: 202, body: {} };
    },
  }), { store: { 'lever-chat-open': roomOf('w1'), [UNSENT('w1')]: record, [DRAFT('w1')]: 'hello' } });
  assert.equal(env.els.text.value, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  await env.runTimers(3000);
  await tick(5);
  assert.equal(sends(env)[0].body.key, 'k-wake');
  assert.equal(env.els.error.hidden, true);
  // Awake by the reload: posted at once under the same key.
  const awake = await load(hubWith({ agents: () => roster([A('w1')]) }), { store: { 'lever-chat-open': roomOf('w1'), [UNSENT('w1')]: record, [DRAFT('w1')]: 'hello' } });
  awake.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(awake.count('POST', '/lever/api/agents/w1/wake'), 0);
  assert.equal(sends(awake)[0].body.key, 'k-wake');
  assert.equal(awake.els.error.hidden, true);
});

test('wake: an earlier unclear send keeps its key through a wake', async () => {
  const record = JSON.stringify({ text: 'hello', key: 'k-old', at: Date.now() });
  let state = 'suspended';
  const env = await load(hubWith({
    agents: () => roster([A('w1', { state })]),
    wake: () => {
      state = 'running';
      return { status: 202, body: {} };
    },
  }), { store: { 'lever-chat-open': roomOf('w1'), [UNSENT('w1')]: record, [DRAFT('w1')]: 'hello' } });
  env.els.composer.dispatch('submit');
  await tick(5);
  await env.runTimers(3000);
  await tick(5);
  assert.equal(sends(env)[0].body.key, 'k-old');
  assert.equal(env.els.error.hidden, true);
  assert.equal(env.els.text.value, '');
});

test('wake: a refused post under the key the wake recorded drops that key', async () => {
  let state = 'suspended';
  const env = await load(hubWith({
    agents: () => roster([A('w1', { state })]),
    wake: () => {
      state = 'running';
      return { status: 202, body: {} };
    },
    post: () => ({ status: 400, body: { error: 'bad-text' } }),
  }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  const record = JSON.parse(env.store[UNSENT('w1')]);
  await env.runTimers(3000);
  await tick(5);
  assert.equal(sends(env).length, 1);
  assert.equal(sends(env)[0].body.key, record.key, 'posted under the key the wake recorded');
  assert.equal(env.store[UNSENT('w1')], undefined, 'no earlier attempt posted it: not kept as reused');
  assert.equal(env.els.error.textContent, 'Not sent: the message holds an invisible or control character');
  assert.equal(env.els.text.value, 'hello', 'the draft stays');
});

test('wake: never for the manager, a see-only agent, or a running worker', async () => {
  for (const [agents, open] of [
    [[BOSS({ state: 'suspended', activity: undefined })], 'boss'],
    [[A('w1')], 'w1'],
  ]) {
    const env = await load(hubWith({ agents: () => roster(agents) }), { store: { 'lever-chat-open': open } });
    await type(env, 'hello');
    env.els.composer.dispatch('submit');
    await tick(10);
    assert.equal(env.count('POST', '/lever/api/agents/'), 0, open);
  }
  const see = await load(hubWith({ agents: () => roster([A('w2', { access: 'see', state: 'suspended' })]) }), { store: { 'lever-chat-open': roomOf('w2') } });
  see.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(see.count('POST', ''), 0);
});

test('with no chat open the chat pane says to choose an agent (a wide screen shows it beside the list)', async () => {
  const env = await load(hubWith({ agents: () => roster([BOSS(), A('w1')]) }));
  assert.equal(env.els.notice.textContent, 'Choose a room from the list.');
  assert.equal(env.els.notice.hidden, false);
  assert.equal(env.els.composer.hidden, true);
});

const VAPID = 'BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4';
function pushHub(parts = {}) {
  const h = hubWith(parts);
  const subs = [];
  const fn = (method, path, body) => {
    if (path === '/lever/api/push/key') return (parts.pushKey || (() => ({ status: 200, body: { key: VAPID } })))();
    if (path === '/lever/api/push/subscriptions') {
      subs.push({ method, body });
      return (parts.subs || (() => ({ status: method === 'POST' ? 201 : 200, body: { ok: 'true' } })))(method, body);
    }
    return h(method, path, body);
  };
  fn.subs = subs;
  return fn;
}

test('push: a browser without push asks nothing and shows no button', async () => {
  const hub = pushHub();
  const env = await load(hub);
  assert.equal(env.count('GET', '/lever/api/push'), 0);
  assert.equal(env.els.push.hidden, true);
});

test('push: server off hides the button and removes an old worker', async () => {
  const env = await load(pushHub({ pushKey: () => ({ status: 404, body: 'not found' }) }), { push: { registered: true } });
  assert.equal(env.els.push.hidden, true);
  assert.equal(env.push.registered, null);
});

test('push: no worker is registered until the login turns notifications on', async () => {
  const hub = pushHub();
  const env = await load(hub, { push: {} });
  assert.equal(env.els.push.hidden, false);
  assert.equal(env.els.push.textContent, 'Turn on notifications');
  assert.equal(env.push.registerCalls.length, 0);
  env.els.push.dispatch('click');
  await tick(20);
  assert.deepEqual(env.push.registerCalls, [{ url: '/lever/sw.js', scope: '/lever/' }]);
  assert.equal(env.push.subscribeOpts.userVisibleOnly, true);
  assert.equal(env.push.subscribeOpts.applicationServerKey.length, 65);
  assert.deepEqual(hub.subs.at(-1), { method: 'POST', body: { endpoint: env.push.sub.endpoint, keys: env.push.sub.toJSON().keys } });
  assert.equal(env.els.push.textContent, 'Turn off notifications');
});

test('push: a refused permission registers nothing and says why', async () => {
  const hub = pushHub();
  const env = await load(hub, { push: { grant: 'denied' } });
  env.els.push.dispatch('click');
  await tick(20);
  assert.equal(env.push.registerCalls.length, 0);
  assert.equal(env.els.push.hidden, true);
  assert.match(env.els.pushnote.textContent, /blocked/);
  assert.equal(hub.subs.length, 0);
});

test('push: a subscription the server refuses is undone', async () => {
  const hub = pushHub({ subs: () => ({ status: 400, body: { error: 'endpoint' } }) });
  const env = await load(hub, { push: {} });
  env.els.push.dispatch('click');
  await tick(20);
  assert.equal(env.push.sub, null);
  assert.equal(env.els.push.textContent, 'Turn on notifications');
  assert.ok(env.els.pushnote.textContent.length > 0);
});

test('push: an existing subscription is sent again at load and can be turned off', async () => {
  const hub = pushHub();
  const env = await load(hub, { push: { registered: true, existing: true, permission: 'granted' }, local: { 'lever-push-optin:op@x': '1' } });
  assert.equal(env.els.push.textContent, 'Turn off notifications');
  assert.equal(hub.subs[0].method, 'POST');
  env.els.push.dispatch('click');
  await tick(20);
  assert.deepEqual(hub.subs.at(-1), { method: 'DELETE', body: { endpoint: 'https://fcm.googleapis.com/fcm/send/fake' } });
  assert.equal(env.push.sub, null);
  assert.equal(env.push.registered, null);
  assert.equal(env.els.push.textContent, 'Turn on notifications');
});

test('a notification tap opens the agent named in the hash, only if listed', async () => {
  let env = await load(hubWith(), { hash: '#agent=w1' });
  assert.equal(env.els.room.textContent, 'w1');
  assert.equal(env.replaced.length, 1);
  env = await load(hubWith(), { hash: '#agent=nobody' });
  assert.equal(env.els.room.textContent, 'Chat');
  env = await load(hubWith(), { hash: '#agent=../w1' });
  assert.equal(env.els.room.textContent, 'Chat');
});

test('opening a chat puts the cursor in its message box, on a touch screen too', async () => {
  const env = await load(hubWith(), {});
  env.els.back.focus();
  await openRow(env, 'w1');
  assert.equal(env.focused(), env.els.text);
  await openRow(env, 'boss');
  assert.equal(env.focused(), env.els.text);
  env.pointerFine = false;
  env.els.back.focus();
  await openRow(env, 'w1');
  assert.equal(env.els.room.textContent, 'w1');
  assert.equal(env.focused(), env.els.text);
});

test('a message from the worker opens a listed agent', async () => {
  const env = await load(pushHub(), { push: {} });
  env.swMessage({ agent: 'w1' });
  await tick(5);
  assert.equal(env.els.room.textContent, 'w1');
  env.swMessage({ agent: 'nobody' });
  env.swMessage({ agent: 7 });
  env.swMessage(null);
  await tick(5);
  assert.equal(env.els.room.textContent, 'w1');
});

test('push: turning on marks this login, turning off clears the mark', async () => {
  const hub = pushHub();
  const env = await load(hub, { push: {} });
  env.els.push.dispatch('click');
  await tick(20);
  assert.equal(env.local['lever-push-optin:op@x'], '1');
  env.els.push.dispatch('click');
  await tick(20);
  assert.equal(env.local['lever-push-optin:op@x'], undefined);
});

test('push: another login on a shared device does not take the subscription', async () => {
  // Login op turned notifications on here; contact c now uses the page.
  const c = pushHub({ agents: () => roster([A('w1')], { login: 'c', tier: 'contact', console: undefined }) });
  const envC = await load(c, { push: { registered: true, existing: true, permission: 'granted' }, local: { 'lever-push-optin:op@x': '1' } });
  assert.equal(c.subs.length, 0, 'the subscription was posted for a login that never opted in');
  assert.equal(envC.els.push.textContent, 'Turn on notifications');
});

const FILES = { maxBytes: 1000, extensions: ['pdf', 'xlsm', 'csv', 'png', 'html'], uploads: true, scripts: true };
const withFiles = (agents, over = {}) => () => roster(agents, { files: { ...FILES, ...over } });
const file = (name, size = 3, lastModified = 1) => ({ name, size, lastModified });
const uploads = (env) => env.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/files'));
const press = async (env) => {
  env.els.composer.dispatch('submit');
  await tick(10);
};
// posted answers a post with the stored message, its files among it.
const posted = (names = []) => (body) => ({ status: 201, body: own({ id: 's1', text: body.text, time: new Date().toISOString(),
  files: names.map((name, n) => ({ n, name, size: 3, kind: 'other', preview: false })) }) });

test('files off: no paperclip and no Files button', async () => {
  const env = await loadChat(hubWith());
  assert.equal(env.els.attach.hidden, true);
  assert.equal(env.els.files.hidden, true);
});

test('files on: paperclip and Files in every room', async () => {
  const agents = withFiles([BOSS(), A('w1')]);
  const env = await loadChat(hubWith({ agents, rooms: withCore(agents) }));
  for (const room of ['boss', '# core']) {
    if (room !== 'boss') await env.clickRoom(room);
    assert.equal(env.els.attach.hidden, false, room);
    assert.equal(env.els.files.hidden, false, room);
  }
});

test('uploads off: no paperclip, the Files button stays', async () => {
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()], { uploads: false }) }));
  assert.equal(env.els.attach.hidden, true);
  assert.equal(env.els.files.hidden, false);
});

test('a file uploads at once and goes with the message by its id, text or none', async () => {
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), post: posted(['report.pdf']) }));
  env.els.attach.dispatch('click');
  assert.equal(env.els.file.clicks, 1);
  assert.equal(env.els.file.accept, '.pdf,.xlsm,.csv,.png,.html');
  await env.pick(file('report.pdf'));
  const [up] = uploads(env);
  assert.equal(up.path, `/lever/api/rooms/${R.boss}/files`);
  assert.deepEqual(up.body.form, [{ field: 'file', name: 'report.pdf', size: 3 }]);
  assert.equal(up.headers['X-Lever-Upload'], '1');
  assert.deepEqual(env.progress, [50, 100]);
  assert.deepEqual(env.waiting(), ['pfile: report.pdf | 3 B']);
  assert.equal(sends(env).length, 0, 'nothing is sent by itself');
  await press(env);
  assert.deepEqual(sends(env)[0].body.files, ['up-report.pdf']);
  assert.equal(sends(env)[0].body.text, '');
  assert.equal(env.els.pending.hidden, true);
  assert.match(said(env)[0], /^msg mine: You .*report\.pdf/);
});

test('a message without files names none', async () => {
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]) }));
  await type(env, 'hi');
  await press(env);
  assert.deepEqual(Object.keys(sends(env)[0].body).sort(), ['key', 'text']);
});

test('a refused file says why, is not uploaded, and holds nothing up', async () => {
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]) }));
  await env.pick(file('big.pdf', 5000), file('run.exe'), file('empty.pdf', 0));
  assert.deepEqual(env.waiting(), ['pfile bad: big.pdf | Too big: 5 KB, the limit is 1000 B', "pfile bad: run.exe | Can't send .exe files", 'pfile bad: empty.pdf | This file is empty']);
  assert.equal(uploads(env).length, 0);
  assert.equal(env.els.send.disabled, true, 'nothing would go');
  await type(env, 'hi');
  assert.equal(env.els.send.disabled, false);
  await press(env);
  assert.equal(sends(env)[0].body.files, undefined);
  assert.equal(env.els.pending.hidden, true, 'they go with the message they were left out of');
});

test('an upload under way blocks Send and says so', async () => {
  let done;
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), upload: () => new Promise((r) => (done = r)) }));
  await env.pick(file('a.pdf'));
  await type(env, 'hi');
  assert.equal(env.els.send.disabled, true);
  assert.match(env.els.upload.textContent, /when the file is uploaded/);
  await press(env);
  assert.equal(sends(env).length, 0);
  done({ status: 201, body: { id: 'x1', name: 'a.pdf', size: 3 } });
  await tick(5);
  assert.equal(env.els.send.disabled, false);
  assert.equal(env.els.upload.hidden, true);
});

test('a failed upload can be tried again or removed', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), upload: () => (++n % 2 ? { status: 429, body: { error: 'busy' } } : { status: 201, body: { id: `x${n}`, name: 'a.pdf', size: 3 } }) }));
  await env.pick(file('a.pdf'));
  assert.match(env.waiting()[0], /^pfile bad: a\.pdf \| Other uploads are under way Try again$/);
  assert.equal(env.els.send.disabled, true);
  assert.match(env.els.upload.textContent, /did not upload/);
  env.find(env.els.pending, 'pagain').dispatch('click');
  await tick(5);
  assert.deepEqual(env.waiting(), ['pfile: a.pdf | 3 B']);
  await env.pick(file('b.pdf'));
  env.unattach(1);
  assert.equal(env.els.send.disabled, false);
  env.unattach(0);
  assert.equal(env.els.pending.hidden, true);
  assert.equal(env.focused(), env.els.attach);
  assert.equal(env.count('DELETE', `/lever/api/rooms/${R.boss}/files/x2`), 1, 'an uploaded one is dropped at the server');
});

test('at most two uploads at once and eight files; pasted pictures get names of their own', async () => {
  const waiting = [];
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), upload: (body) => new Promise((r) => waiting.push(() => r({ status: 201, body: { id: body.form[0].name, name: body.form[0].name, size: 3 } }))) }));
  await env.pick(...Array.from({ length: 10 }, (_, i) => file('image.png', 3, i)));
  assert.equal(env.els.pending.children.length, 8);
  assert.match(env.els.error.textContent, /8 files at most: 2 left out/);
  assert.equal(uploads(env).length, 2);
  while (waiting.length) {
    waiting.shift()();
    await tick(5);
  }
  assert.deepEqual(uploads(env).map((u) => u.body.form[0].name), ['image.png', ...[2, 3, 4, 5, 6, 7, 8].map((i) => `image-${i}.png`)]);
  await env.pick(file('image.png', 3, 0));
  assert.equal(env.els.pending.children.length, 8, 'the same file twice is one');
});

test('a paste attaches the picture and keeps the text that came with it', async () => {
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]) }));
  let stopped = 0;
  const paste = (files, text) => env.els.text.dispatch('paste', { clipboardData: { files, getData: () => text }, preventDefault: () => stopped++ });
  paste([], 'only text');
  paste([file('image.png')], 'cells');
  assert.equal(stopped, 0);
  paste([file('image.png', 4, 2)], '');
  assert.equal(stopped, 1);
  await tick(5);
  assert.equal(env.els.pending.children.length, 2);
});

test('switching chats during an upload keeps the file with its own chat', async () => {
  let done;
  const env = await loadChat(hubWith({ agents: withFiles([BOSS(), A('w1')]), upload: () => new Promise((r) => (done = r)) }));
  await env.pick(file('a.pdf'));
  await openRow(env, 'w1');
  assert.equal(env.els.pending.hidden, true);
  assert.equal(env.els.send.disabled, false);
  done({ status: 201, body: { id: 'x1', name: 'a.pdf', size: 3 } });
  await tick(5);
  assert.equal(env.els.pending.hidden, true);
  await openRow(env, 'boss');
  assert.deepEqual(env.waiting(), ['pfile: a.pdf | 3 B']);
});

test('a send without an answer keeps its files and its key; a reload brings them back', async () => {
  const hub = hubWith({ agents: withFiles([BOSS()]), post: () => ({ status: 500, body: 'boom' }) });
  const env = await loadChat(hub);
  await env.pick(file('a.pdf'));
  await press(env);
  assert.match(env.els.error.textContent, /^Not stored/);
  const again = await loadChat(hub, { store: env.store });
  assert.deepEqual(again.waiting(), ['pfile: a.pdf | 3 B']);
  await press(again);
  assert.deepEqual(sends(again)[0].body, sends(env)[0].body);
  // With another file it is another message.
  await again.pick(file('b.pdf'));
  await press(again);
  assert.notEqual(sends(again)[1].body.key, sends(env)[0].body.key);
  assert.deepEqual(sends(again)[1].body.files, ['up-a.pdf', 'up-b.pdf']);
});

test('files the server no longer holds upload again', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), post: (b) => (++n === 1 ? { status: 409, body: { error: 'no-file' } } : posted(['a.pdf'])(b)) }));
  await env.pick(file('a.pdf'));
  await press(env);
  assert.match(env.els.error.textContent, /waited too long/);
  assert.equal(uploads(env).length, 2);
  await press(env);
  assert.equal(sends(env).length, 2);
  assert.equal(env.els.pending.hidden, true);
});

test('a message given up on keeps its files; Discard drops them', async (t) => {
  const clk = clock(t);
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), post: () => ({ down: true }) }));
  await env.pick(file('a.pdf'));
  await press(env);
  assert.equal(env.els.pending.children[0].children[1].hidden, true, 'a file on its way stays');
  await type(env, 'something else');
  for (let i = 0; i < 40 && env.els.conn.textContent === WAITING; i++) await nextTry(env, clk);
  assert.match(env.els.conn.textContent, /Not sent: “a\.pdf”/);
  env.els.discard.dispatch('click');
  assert.equal(env.els.pending.hidden, true);
  assert.equal(env.els.text.value, 'something else');
});

const FROM_BOSS = msg(1, { text: 'Here.', time: new Date().toISOString(), files: [
  { n: 0, name: 'shot.png', size: 5, kind: 'image', preview: true }, { n: 1, name: 'sales.html', size: 900, kind: 'page', preview: true },
  { n: 2, name: 'n.csv', size: 9, kind: 'csv', preview: true }, { n: 3, name: 'brief.pdf', size: 9, kind: 'pdf', preview: true }] });
const shows = (messages) => () => ({ status: 200, body: { messages } });

test('a message shows its pictures and cards, once built', async () => {
  let text = 'Here.';
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), history: () => shows([{ ...FROM_BOSS, text }])() }));
  const block = env.find(env.els.list, 'mfiles');
  assert.equal(block.children.length, 4);
  const [shot, page, , pdf] = block.children;
  assert.equal(shot.children[0].attrs.src, `/lever/api/rooms/${R.boss}/messages/m001/files/0/view`);
  assert.equal(env.find(page, 'dl').attrs.href, `/lever/api/rooms/${R.boss}/messages/m001/files/1`);
  assert.equal(env.find(page, 'fbtn').attrs['aria-label'], 'Open sales.html');
  assert.equal(env.find(pdf, 'fbtn'), undefined, 'a PDF is downloaded only');
  text = 'Changed.';
  env.streams[0].emit('update', { data: JSON.stringify({ room: R.boss }) });
  await env.runTimers();
  assert.match(env.rows()[0], /Changed/);
  assert.equal(env.find(env.els.list, 'mfiles'), block, 'a new render moves it: a picture is not loaded again');
  shot.children[0].dispatch('error');
  assert.equal(block.children[0].className, 'fcard', 'a picture that is gone becomes a card');
});

test('files uploaded again after a lost answer go under the same key', async () => {
  const answers = [{ status: 500, body: 'boom' }, { status: 409, body: { error: 'no-file' } }, posted(['a.pdf'])];
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), post: (b) => { const a = answers.shift(); return typeof a === 'function' ? a(b) : a; } }));
  await env.pick(file('a.pdf'));
  for (let i = 0; i < 3; i++) await press(env);
  assert.equal(uploads(env).length, 2);
  assert.equal(new Set(sends(env).map((s) => s.body.key)).size, 1, 'the first may have been stored');
  assert.equal(sends(env).length, 3);
  assert.equal(env.els.pending.hidden, true);
});

test('busy: the same message is still being stored, and is sent again under its key', async (t) => {
  const clk = clock(t);
  let n = 0;
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), post: (b) => (++n === 1 ? { status: 429, body: { error: 'busy' } } : posted(['a.pdf'])(b)) }));
  await env.pick(file('a.pdf'));
  await press(env);
  for (let i = 0; i < 5 && sends(env).length < 2; i++) await nextTry(env, clk);
  assert.equal(sends(env).length, 2);
  assert.equal(sends(env)[0].body.key, sends(env)[1].body.key);
  assert.equal(uploads(env).length, 1);
});

test('a file the server would refuse says why, and has no links', async () => {
  const day = 86400000;
  for (const [over, m, why] of [
    [{}, { time: new Date(Date.now() - 31 * day).toISOString() }, /No longer kept/],
    [{ extensions: ['png'] }, {}, /This type is not taken here/],
    [{ maxBytes: 4 }, {}, /Too big for here/],
  ]) {
    const env = await loadChat(hubWith({ agents: withFiles([BOSS()], over), history: shows([{ ...FROM_BOSS, ...m }]) }));
    const page = env.find(env.els.list, 'mfiles').children[1];
    assert.match(page.textContent, why);
    assert.equal(env.find(page, 'dl'), undefined);
    assert.equal(env.find(page, 'fbtn'), undefined);
  }
});

test('previews off: no Open, one note, and a page asks before its download', async () => {
  const off = { ...FROM_BOSS, previewsOff: true };
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), history: shows([off]) }));
  const block = env.find(env.els.list, 'mfiles');
  assert.equal(env.find(block, 'fbtn'), undefined);
  assert.equal(env.find(block, 'shot'), undefined);
  assert.equal(block.textContent.split('Previews are off for this agent').length, 2);
  let stopped = 0;
  const [pic, page] = block.children;
  env.find(pic, 'dl').dispatch('click', { preventDefault: () => stopped++ });
  assert.equal(stopped, 0);
  env.find(page, 'dl').dispatch('click', { preventDefault: () => stopped++ });
  assert.equal(stopped, 1);
  assert.equal(env.els.filewarn.open, true);
  assert.match(env.els.warntext.textContent, /can reach the internet/);
  assert.equal(env.els.warnget.attrs.href, env.find(page, 'dl').attrs.href);
});

test('previews off: a file that can call out asks before its download too', async () => {
  const files = ['n.csv', 'brief.pdf', 'old.xlsm'].map((name, n) => ({ n, name, size: 9, kind: ['csv', 'pdf', 'other'][n], preview: false }));
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), history: shows([{ ...FROM_BOSS, files, previewsOff: true }]) }));
  const asked = env.find(env.els.list, 'mfiles').children.slice(0, 3).map((c) => {
    let stopped = false;
    env.find(c, 'dl').dispatch('click', { preventDefault: () => (stopped = true) });
    return stopped;
  });
  assert.deepEqual(asked, [false, true, true]);
});

test('a page opens in a locked frame, only after its notice', async () => {
  for (const scripts of [true, false]) {
    const env = await loadChat(hubWith({ agents: withFiles([BOSS()], { scripts }), history: shows([FROM_BOSS]) }));
    const b = env.find(env.find(env.els.list, 'mfiles').children[1], 'fbtn');
    b.dispatch('click');
    assert.equal(env.els.fileview.open, true);
    assert.equal(env.focused(), env.els.fileclose);
    const view = env.els.filebody.children[0];
    assert.equal(/can run scripts/.test(view.textContent), scripts);
    assert.match(view.textContent, /made by boss.*It can't see your login or this chat\. Don't type passwords into it\./);
    assert.equal(view.children.some((n) => n.tag === 'iframe'), false);
    env.find(view, 'fbtn').dispatch('click');
    const frame = view.children[1];
    assert.equal(frame.attrs.sandbox, scripts ? 'allow-scripts' : '');
    assert.equal(frame.attrs.src, `/lever/view/${R.boss}/m001/1`);
    assert.match(view.children[0].textContent, /made by boss/);
    env.els.fileclose.dispatch('click');
    assert.equal(env.els.fileview.open, false);
    assert.equal(env.els.filebody.children.length, 0);
    assert.equal(env.focused(), b);
  }
});

test('a table opens with its rows; a file that is gone says so', async () => {
  let view = { status: 200, body: 'a,b\n1,2\n3,4\n' };
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), history: shows([FROM_BOSS]), view: () => view }));
  const b = env.find(env.find(env.els.list, 'mfiles').children[2], 'fbtn');
  b.dispatch('click');
  await tick(5);
  assert.match(env.els.filesub.textContent, /^boss · 3 rows · 9 B · ./);
  assert.equal(env.els.filebody.textContent, 'ab1234');
  assert.equal(env.els.filetab.attrs.href, `/lever/file/${R.boss}/m001/2#1`);
  view = { status: 410, body: { error: 'gone' } };
  b.dispatch('click');
  await tick(5);
  assert.match(env.els.filebody.textContent, /gone/);
});

test('the Files button lists the files of the loaded messages', async () => {
  const env = await loadChat(hubWith({ agents: withFiles([BOSS()]), history: shows([FROM_BOSS, msg(2)]) }));
  env.els.files.dispatch('click');
  assert.equal(env.els.filespanel.hidden, false);
  assert.equal(env.els.files.attrs['aria-expanded'], 'true');
  assert.equal(env.els.filelist.children.length, 4);
  assert.match(env.els.filelist.children[1].textContent, /^boss · .*sales\.html/);
  assert.equal(env.count('GET', '/lever/api/files'), 0);
  env.els.files.dispatch('click');
  assert.equal(env.els.filespanel.hidden, true);
  assert.equal(env.els.filelist.children.length, 0);
  assert.equal(env.els.files.textContent, '', 'the button keeps its icon');
});

test('push and files together: both buttons work', async () => {
  const hub = pushHub({ agents: withFiles([BOSS()]) });
  const env = await load(hub, { push: {}, store: { 'lever-chat-open': roomOf('boss') } });
  assert.equal(env.els.push.hidden, false);
  assert.equal(env.els.attach.hidden, false);
  assert.equal(env.els.files.hidden, false);
  env.els.push.dispatch('click');
  await tick(20);
  assert.equal(env.els.push.textContent, 'Turn off notifications');
  await env.pick(file('a.pdf'));
  assert.equal(uploads(env).length, 1);
});

test('push: under Trusted Types the worker URL comes from the lever-sw policy', async () => {
  const hub = pushHub();
  const env = await load(hub, { push: {}, trustedTypes: true });
  env.els.push.dispatch('click');
  await tick(20);
  assert.deepEqual(env.push.registerCalls, [{ url: '/lever/sw.js', scope: '/lever/', trusted: true }]);
  assert.equal(env.els.push.textContent, 'Turn off notifications');
  const policy = env.tt.policies['lever-sw'];
  for (const bad of ['/lever/sw.js?x', '/lever/other.js', '/api/agent.js', 'https://evil.test/sw.js', '']) {
    assert.throws(() => policy.createScriptURL(bad), /refused/, bad);
  }
  // Off, then on again: the policy is made once (a second one would be
  // refused by the CSP).
  env.els.push.dispatch('click');
  await tick(20);
  env.els.push.dispatch('click');
  await tick(20);
  assert.equal(env.push.registerCalls.length, 2);
  assert.equal(env.tt.refused, 0);
});

const withVoice = (agents, voice = { maxSeconds: 300 }) => () => roster(agents, { voice });
const transcribes = (env) => env.calls.filter((c) => c.path === '/lever/api/voice/transcribe');
const LOCAL = { name: 'Local', lang: 'en-GB', voiceURI: 'local-en', localService: true };
const NETWORK = { name: 'Cloud', lang: 'en-US', voiceURI: 'cloud-en', localService: false, default: true };

test('mic: shown only when the list carries voice and the browser can record', async () => {
  let env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: {} });
  assert.equal(env.els.mic.hidden, false);
  assert.equal(env.els.mic.disabled, false);
  env = await loadChat(hubWith(), { media: {} });
  assert.equal(env.els.mic.hidden, true, 'no voice in the list: no mic');
  env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }));
  assert.equal(env.els.mic.hidden, true, 'a browser that cannot record: no mic');
  for (const voice of [{ maxSeconds: 0 }, { maxSeconds: 601 }, { maxSeconds: '300' }, 'yes', null]) {
    env = await loadChat(hubWith({ agents: withVoice([BOSS()], voice) }), { media: {} });
    assert.equal(env.els.mic.hidden, true, JSON.stringify(voice));
  }
  // A see-only agent or no chat open: no mic.
  env = await load(hubWith({ agents: withVoice([BOSS()]) }), { media: {} });
  assert.equal(env.els.mic.hidden, true);
  // Input off (no hub record): the mic is off too.
  env = await loadChat(hubWith({ agents: withVoice([BOSS({ state: 'no-record' })]) }), { media: {} });
  assert.equal(env.els.mic.disabled, true);
});

test('mic: record, stop, post a 16 kHz mono WAV, put the text at the cursor, send nothing', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: { decoded: { length: 96000, sampleRate: 48000 } } });
  await type(env, 'Before after');
  env.els.text.selectionStart = 6;
  env.els.text.selectionEnd = 6;
  env.els.mic.dispatch('click');
  await tick(5);
  assert.equal(env.media.recorders.length, 1);
  assert.equal(env.media.recorders[0].state, 'recording');
  assert.equal(env.els.mic.className, 'recording');
  assert.equal(env.els.mic.textContent, '■');
  assert.match(env.els.voice.textContent, /^Recording 0:00 of 5:00/);
  env.els.mic.dispatch('click');
  await tick(20);
  assert.equal(env.media.stopped, 1, 'the microphone is released');
  // 2 s at 48 kHz becomes 32000 samples at 16 kHz, one channel.
  assert.deepEqual(env.media.renders, [{ channels: 1, length: 32000, rate: 16000 }]);
  const t = transcribes(env);
  assert.equal(t.length, 1);
  assert.equal(t[0].method, 'POST');
  assert.equal(t[0].headers['X-Lever-Voice'], '1');
  assert.equal(t[0].headers['Content-Type'], 'audio/wav');
  const wav = t[0].body;
  assert.ok(wav instanceof Uint8Array);
  assert.equal(wav.length, 44 + 2 * 32000);
  assert.equal(String.fromCharCode(...wav.slice(0, 4)), 'RIFF');
  assert.equal(env.els.text.value, 'Before hello from the mic after');
  assert.equal(env.els.text.selectionStart, 'Before hello from the mic'.length);
  assert.equal(sends(env).length, 0, 'a transcript is never sent by itself');
  assert.equal(env.store[DRAFT('boss')], 'Before hello from the mic after');
  assert.equal(env.els.voice.hidden, true);
  assert.equal(env.els.mic.textContent, '🎤');
  assert.equal(env.els.error.hidden, true);
});

test('mic: a clip longer than the limit is cut to it; one too short is not sent', async () => {
  let env = await loadChat(hubWith({ agents: withVoice([BOSS()], { maxSeconds: 2 }) }), { media: { decoded: { length: 48000 * 5, sampleRate: 48000 } } });
  env.els.mic.dispatch('click');
  await tick(5);
  env.els.mic.dispatch('click');
  await tick(20);
  assert.equal(env.media.renders[0].length, 32000);
  env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: { decoded: { length: 100, sampleRate: 48000 } } });
  env.els.mic.dispatch('click');
  await tick(5);
  env.els.mic.dispatch('click');
  await tick(20);
  assert.equal(transcribes(env).length, 0);
  assert.equal(env.els.error.textContent, 'Nothing was recorded.');
});

test('mic: stops by itself at the clip limit', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS()], { maxSeconds: 1 }) }), { media: {} });
  const realNow = Date.now;
  try {
    env.els.mic.dispatch('click');
    await tick(5);
    const start = Date.now();
    Date.now = () => start + 1500;
    for (const i of env.intervals.filter((x) => x.ms === 500)) i.f();
    await tick(20);
  } finally {
    Date.now = realNow;
  }
  assert.equal(env.media.recorders[0].state, 'inactive');
  assert.equal(transcribes(env).length, 1);
  assert.equal(env.intervals.filter((x) => x.ms === 500).length, 0, 'the timer is cleared');
});

test('mic: a refusal shows its words and leaves the draft alone', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS()]), transcribe: () => ({ status: 429, body: { error: 'quota' } }) }), { media: {} });
  await type(env, 'draft');
  env.els.mic.dispatch('click');
  await tick(5);
  env.els.mic.dispatch('click');
  await tick(20);
  assert.equal(env.els.error.textContent, 'Not transcribed: too much dictation today; try again tomorrow');
  assert.equal(env.els.text.value, 'draft');
  assert.equal(env.els.mic.disabled, false);
});

test('mic: a denied microphone or an unreadable clip says so', async () => {
  let env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: { denied: true } });
  env.els.mic.dispatch('click');
  await tick(5);
  assert.match(env.els.error.textContent, /microphone is not available/);
  assert.equal(env.media.recorders.length, 0);
  env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: { decodeFails: true } });
  env.els.mic.dispatch('click');
  await tick(5);
  env.els.mic.dispatch('click');
  await tick(20);
  assert.match(env.els.error.textContent, /could not be read/);
  assert.equal(transcribes(env).length, 0);
});

test('mic: stays as the stop control while recording, even if the list drops voice', async () => {
  const hub = hubWith({ agents: withVoice([BOSS()]) });
  const env = await loadChat(hub, { media: {} });
  env.els.mic.dispatch('click');
  await tick(5);
  hub.parts.agents = defaultAgents;
  await env.poll();
  assert.equal(env.els.mic.hidden, false);
  env.els.mic.dispatch('click');
  await tick(20);
  assert.equal(env.media.recorders[0].state, 'inactive');
  assert.equal(env.els.mic.hidden, true, 'stopped: the list has no voice now');
});

test('mic: leaving the chat while recording drops the clip', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS(), A('w1')]) }), { media: {} });
  env.els.mic.dispatch('click');
  await tick(5);
  env.els.back.dispatch('click');
  await tick(20);
  assert.equal(env.media.stopped, 1);
  assert.equal(transcribes(env).length, 0);
  assert.equal(env.els.voice.hidden, true);
});

test('read-aloud: a speaker on each agent message, on-device voices only, cleaned text, stop control', async () => {
  const hist = () => ({ status: 200, body: { messages: [msg(1, { text: 'See **this**:\n```\nrm -rf /\n```\nand [docs](https://example.com/x)' }), msg(2, { ...MINE, text: 'mine' }), msg(3, { text: 'second' })] } });
  const env = await loadChat(hubWith({ agents: readAloudAgents, history: hist }), { speech: { voices: [NETWORK, LOCAL] } });
  const speakers = () => env.els.list.children.map((r) => r.children.find((c) => c.className === 'speak'));
  const [first, mine, third] = speakers();
  assert.ok(first && third);
  assert.equal(mine, undefined, 'no speaker on the login\'s own message');
  first.dispatch('click');
  assert.equal(env.speech.spoken.length, 1);
  const u = env.speech.spoken[0];
  assert.equal(u.text, 'See this:\ncode block skipped.\nand docs');
  assert.equal(u.voice, LOCAL, 'never a network voice, even the default');
  assert.equal(first.textContent, '⏹');
  first.dispatch('click');
  assert.equal(env.speech.cancels, 1);
  assert.equal(env.speech.spoken.length, 1);
  assert.equal(first.textContent, '🔊');
  first.dispatch('click');
  third.dispatch('click');
  assert.equal(env.speech.spoken.length, 3);
  assert.equal(env.speech.spoken[2].text, 'second');
  assert.equal(first.textContent, '🔊');
  assert.equal(third.textContent, '⏹');
  env.endSpeech();
  assert.equal(third.textContent, '🔊');
});

test('read-aloud: no on-device voice reads nothing; no speech API shows no speaker', async () => {
  let env = await loadChat(hubWith({ agents: readAloudAgents, history: () => ({ status: 200, body: { messages: [msg(1)] } }) }), { speech: { voices: [NETWORK] } });
  env.els.list.children[0].children.find((c) => c.className === 'speak').dispatch('click');
  assert.equal(env.speech.spoken.length, 0);
  assert.match(env.els.error.textContent, /no on-device voice/);
  env = await loadChat(hubWith({ agents: readAloudAgents, history: () => ({ status: 200, body: { messages: [msg(1)] } }) }));
  assert.equal(env.els.list.children[0].children.some((c) => c.className === 'speak'), false);
});

test('read-aloud: the voice choice is offered with two local voices and kept per device', async () => {
  const other = { name: 'Other', lang: 'de-DE', voiceURI: 'local-de', localService: true };
  const env = await loadChat(hubWith({ agents: readAloudAgents, history: () => ({ status: 200, body: { messages: [msg(1)] } }) }), { speech: { voices: [LOCAL, other, NETWORK] } });
  assert.equal(env.els.readvoicerow.hidden, false);
  assert.equal(env.els.settings.hidden, false, 'the settings button that holds it shows');
  assert.deepEqual(env.els.readvoice.children.map((o) => o.value), ['local-en', 'local-de']);
  env.els.readvoice.value = 'local-de';
  env.els.readvoice.dispatch('change');
  assert.equal(env.local['lever-read-voice'], 'local-de');
  env.els.list.children[0].children.find((c) => c.className === 'speak').dispatch('click');
  assert.equal(env.speech.spoken[0].voice, other);
  const one = await loadChat(hubWith({ agents: readAloudAgents }), { speech: { voices: [LOCAL, NETWORK] } });
  assert.equal(one.els.readvoicerow.hidden, true, 'one local voice: nothing to choose');
  assert.equal(one.els.autoreadrow.hidden, false, 'reading new replies aloud is still offered');
  assert.equal(one.els.settings.hidden, false);
});
test('read-aloud: off unless the roster offers it (remote.voice off or read_aloud false)', async () => {
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1)] } }) }), { speech: { voices: [LOCAL, { name: 'Other', lang: 'de-DE', voiceURI: 'local-de', localService: true }] } });
  assert.equal(env.els.list.children[0].children.some((c) => c.className === 'speak'), false);
  assert.equal(env.els.readvoicerow.hidden, true);
  assert.equal(env.els.autoreadrow.hidden, true);
  assert.equal(env.els.settings.hidden, true, 'no option applies: no settings button');
});


// Server voices (read_aloud: server): the roster lists lever-tool-tts's.
const SPEECH = { voice: 'bf_emma', voices: [{ name: 'bf_emma', lang: 'en-GB' }, { name: 'am_adam', lang: 'en-US' }], maxChars: 600 };
const serverAgents = (speech = SPEECH) => () => roster([BOSS(), A('w1')], { readAloud: true, speech });
const speaks = (env) => env.calls.filter((c) => c.path === '/lever/api/voice/speak');
const speaker = (env, i = 0) => env.els.list.children[i].children.find((c) => c.className === 'speak');
// LONG is a message of three parts: a first sentence under 200 characters,
// then two more that do not fit with it.
const S1 = `${'a'.repeat(149)}.`;
const S2 = `${'b'.repeat(399)}.`;
const S3 = `${'c'.repeat(399)}.`;
const LONG = `${S1} ${S2} ${S3}`;

test('read-aloud, server voice: parts asked for one at a time, played in order with Web Audio, no device voice', async () => {
  const env = await loadChat(hubWith({ agents: serverAgents(), history: () => ({ status: 200, body: { messages: [msg(1, { text: `**${S1}** ${S2} ${S3}` })] } }) }),
    { speech: { voices: [LOCAL] }, audio: {} });
  const b = speaker(env);
  b.dispatch('click');
  assert.equal(b.textContent, '⏹');
  assert.equal(env.audio.resumes, 1, 'the audio context is resumed within the tap');
  assert.equal(globalThis.navigator.audioSession.type, 'playback');
  await tick(10);
  const first = speaks(env)[0];
  assert.deepEqual(first.body, { agent: 'boss', id: 'm001', text: S1, voice: 'bf_emma' });
  assert.equal(first.method, 'POST');
  assert.equal(first.headers['X-Lever-Voice'], '1');
  assert.equal(first.headers['Content-Type'], 'application/json');
  assert.deepEqual(env.audio.played, [`audio:${S1}`]);
  // The next part is asked for while the first plays; no third yet.
  assert.deepEqual(speaks(env).map((c) => c.body.text), [S1, S2]);
  await env.endAudio();
  assert.deepEqual(env.audio.played, [`audio:${S1}`, `audio:${S2}`]);
  assert.deepEqual(speaks(env).map((c) => c.body.text), [S1, S2, S3]);
  await env.endAudio();
  await env.endAudio();
  assert.equal(env.audio.played.length, 3);
  assert.equal(b.textContent, '🔊');
  assert.equal(env.speech.spoken.length, 0, 'the device voice was not used');
});

test('read-aloud, server voice: the first part failing falls back to the device voice for the whole message', async () => {
  for (const answer of [{ status: 503, body: { error: 'unavailable' } }, { down: true }, { status: 200, audio: 'not audio' }, { status: 429, body: { error: 'busy' } }]) {
    const env = await loadChat(hubWith({ agents: serverAgents(), speak: () => answer, history: () => ({ status: 200, body: { messages: [msg(1, { text: 'Hello there.' })] } }) }),
      { speech: { voices: [LOCAL] }, audio: {} });
    speaker(env).dispatch('click');
    await tick(10);
    assert.equal(env.speech.spoken.length, 1, JSON.stringify(answer));
    assert.equal(env.speech.spoken[0].text, 'Hello there.');
    assert.equal(env.speech.spoken[0].voice, LOCAL);
    assert.equal(speaker(env).textContent, '⏹');
    assert.equal(env.els.error.textContent, '');
  }
});

test('read-aloud, server voice: a later part failing stops with a note', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ agents: serverAgents(), speak: (body) => (n++ ? { status: 429, body: { error: 'quota' } } : { status: 200, audio: `audio:${body.text}` }),
    history: () => ({ status: 200, body: { messages: [msg(1, { text: LONG })] } }) }), { speech: { voices: [LOCAL] }, audio: {} });
  speaker(env).dispatch('click');
  await tick(10);
  await env.endAudio();
  assert.equal(env.audio.played.length, 1);
  assert.match(env.els.error.textContent, /Reading aloud stopped: too much read aloud today/);
  assert.equal(env.speech.spoken.length, 0);
  assert.equal(speaker(env).textContent, '🔊');
  assert.equal(speaks(env).length, 2);
});

test('read-aloud, server voice: a tap stops the playing part and the request under way; hiding the page stops it too', async () => {
  const env = await loadChat(hubWith({ agents: serverAgents(), history: () => ({ status: 200, body: { messages: [msg(1, { text: LONG }), msg(2, { text: 'Second.' })] } }) }),
    { speech: { voices: [LOCAL] }, audio: {} });
  speaker(env).dispatch('click');
  await tick(10);
  speaker(env).dispatch('click');
  await tick(10);
  assert.equal(env.audio.stopped, 1);
  assert.equal(speaker(env).textContent, '🔊');
  assert.equal(env.audio.played.length, 1, 'nothing more plays');
  assert.equal(speaks(env).length, 2, 'no part asked for after the stop');
  // Another message: the hidden page stops it.
  speaker(env, 1).dispatch('click');
  await tick(10);
  assert.equal(speaker(env, 1).textContent, '⏹');
  await env.hide();
  assert.equal(speaker(env, 1).textContent, '🔊');
  assert.equal(env.audio.stopped, 2);
});

test('read-aloud, server voice: the picker lists the server voices and the choice is kept per device', async () => {
  const env = await loadChat(hubWith({ agents: serverAgents(), history: () => ({ status: 200, body: { messages: [msg(1, { text: 'Hi.' })] } }) }),
    { speech: { voices: [LOCAL, { name: 'Other', lang: 'de-DE', voiceURI: 'local-de', localService: true }] }, audio: {} });
  assert.equal(env.els.readvoice.hidden, false);
  assert.deepEqual(env.els.readvoice.children.map((o) => [o.value, o.textContent]), [['bf_emma', 'bf_emma (en-GB)'], ['am_adam', 'am_adam (en-US)']]);
  assert.equal(env.els.readvoice.value, 'bf_emma');
  env.els.readvoice.value = 'am_adam';
  env.els.readvoice.dispatch('change');
  assert.equal(env.local['lever-read-server-voice'], 'am_adam');
  assert.equal(env.local['lever-read-voice'], undefined, 'the device choice is untouched');
  speaker(env).dispatch('click');
  await tick(10);
  assert.equal(speaks(env)[0].body.voice, 'am_adam');
});

test('read-aloud, server voice: offered on a device with no speech synthesis; none without Web Audio or roster voices', async () => {
  const hist = () => ({ status: 200, body: { messages: [msg(1, { text: 'Hi.' })] } });
  let env = await loadChat(hubWith({ agents: serverAgents(), history: hist }), { audio: {} });
  speaker(env).dispatch('click');
  await tick(10);
  assert.equal(env.audio.played.length, 1);
  // The tool down: the roster lists no server voice, and the device reads.
  env = await loadChat(hubWith({ agents: readAloudAgents, history: hist }), { speech: { voices: [LOCAL] }, audio: {} });
  speaker(env).dispatch('click');
  await tick(10);
  assert.equal(speaks(env).length, 0);
  assert.equal(env.speech.spoken.length, 1);
  // No Web Audio: the device reads.
  env = await loadChat(hubWith({ agents: serverAgents(), history: hist }), { speech: { voices: [LOCAL] } });
  speaker(env).dispatch('click');
  await tick(10);
  assert.equal(speaks(env).length, 0);
  assert.equal(env.speech.spoken.length, 1);
});

test('mic: a second tap while the permission prompt is up opens no second stream; one chunk at the stop', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: {} });
  env.els.mic.dispatch('click');
  env.els.mic.dispatch('click');
  await tick(5);
  assert.equal(env.media.streams, 1);
  assert.equal(env.media.recorders.length, 1);
  assert.equal(env.media.recorders[0].slice, undefined, 'no timeslice (Safari writes fragmented MP4 for chunks)');
});

test('mic: hiding the page while recording discards the clip and releases the microphone', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: {} });
  env.els.mic.dispatch('click');
  await tick(5);
  assert.equal(env.els.mic.className, 'recording');
  await env.hide();
  await tick(20);
  assert.equal(env.media.recorders[0].state, 'inactive');
  assert.equal(env.media.stopped, 1, 'the microphone is released');
  assert.equal(transcribes(env).length, 0, 'the clip is not sent');
  assert.equal(env.els.mic.className, '');
  assert.equal(env.els.voice.hidden, true);
  assert.match(env.els.error.textContent, /page was hidden; nothing was sent/);
  assert.equal(env.intervals.filter((i) => i.ms === 500).length, 0, 'the tick is cleared');
});

test('mic: pagehide while recording discards the clip; with no recording it says nothing', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: {} });
  await env.pagehide();
  assert.equal(env.els.error.textContent, '');
  env.els.mic.dispatch('click');
  await tick(5);
  await env.pagehide();
  await tick(20);
  assert.equal(env.media.stopped, 1);
  assert.equal(transcribes(env).length, 0);
});

test('mic: a page hidden while the permission prompt was up does not start recording', async () => {
  const env = await loadChat(hubWith({ agents: withVoice([BOSS()]) }), { media: {} });
  env.document.visibilityState = 'hidden';
  env.els.mic.dispatch('click');
  await tick(5);
  assert.equal(env.media.recorders.length, 0);
  assert.equal(env.media.stopped, 1, 'the stream is released');
});

test('read-aloud: pagehide stops reading; hiding the page alone does not', async () => {
  const env = await loadChat(hubWith({ agents: readAloudAgents, history: () => ({ status: 200, body: { messages: [msg(1)] } }) }), { speech: { voices: [LOCAL] } });
  const b = env.els.list.children[0].children.find((c) => c.className === 'speak');
  b.dispatch('click');
  assert.equal(b.textContent, '⏹');
  await env.hide();
  assert.equal(env.speech.cancels, 0, 'a backgrounded page may go on reading');
  await env.pagehide();
  assert.equal(env.speech.cancels, 1);
  assert.equal(b.textContent, '🔊');
});

// Device options in the settings panel: auto-send for dictation, and reading
// new replies aloud by themselves. Both are kept per login on the device.
const bothAgents = (agents = [BOSS(), A('w1')]) => () => roster(agents, { voice: { maxSeconds: 300 }, readAloud: true });
const AUTO_SEND = 'lever-auto-send:op@x';
const AUTO_READ = 'lever-auto-read:op@x';
async function dictate(env) {
  env.els.mic.dispatch('click');
  await tick(5);
  env.els.mic.dispatch('click');
  await tick(20);
}

test('settings: the panel opens and closes as a disclosure, and offers only what applies', async () => {
  let env = await loadChat(hubWith({ agents: bothAgents() }), { media: {}, speech: { voices: [LOCAL] } });
  assert.equal(env.els.settings.hidden, false);
  assert.equal(env.els.settingspanel.hidden, true);
  assert.equal(env.els.readvoicerow.hidden, true, 'one voice: nothing to choose');
  assert.equal(env.els.autosendrow.hidden, false);
  assert.equal(env.els.autoreadrow.hidden, false);
  env.els.settings.dispatch('click');
  assert.equal(env.els.settingspanel.hidden, false);
  assert.equal(env.els.settings.attrs['aria-expanded'], 'true');
  assert.equal(env.focused(), env.els.autosend, 'focus moves to the first option shown');
  env.document.dispatch('keydown', { key: 'Escape' });
  assert.equal(env.els.settingspanel.hidden, true);
  assert.equal(env.els.settings.attrs['aria-expanded'], 'false');
  assert.equal(env.focused(), env.els.settings, 'Escape gives focus back to the button');
  env.els.settings.dispatch('click');
  env.document.dispatch('pointerdown', { target: env.els.autosend });
  assert.equal(env.els.settingspanel.hidden, true, 'the panel in the fake holds no children: any target is outside');
  env.els.settings.dispatch('click');
  env.els.settingspanel.append(env.els.autosend);
  env.document.dispatch('pointerdown', { target: env.els.autosend });
  assert.equal(env.els.settingspanel.hidden, false, 'a tap inside keeps it open');
  env.document.dispatch('pointerdown', { target: env.els.list });
  assert.equal(env.els.settingspanel.hidden, true, 'a tap outside closes it');
  env.els.settings.dispatch('click');
  env.els.settings.dispatch('click');
  assert.equal(env.els.settingspanel.hidden, true, 'a second tap on the button closes it');
  // No dictation for the login, or a browser that cannot record: no auto-send.
  env = await loadChat(hubWith({ agents: readAloudAgents }), { media: {}, speech: { voices: [LOCAL] } });
  assert.equal(env.els.autosendrow.hidden, true);
  assert.equal(env.els.autoreadrow.hidden, false);
  env = await loadChat(hubWith({ agents: bothAgents() }));
  assert.equal(env.els.settings.hidden, true, 'no recording and no speech here: nothing to set');
  // A room of more: voice does not apply, and an open panel closes.
  env = await loadChat(hubWith({ agents: bothAgents(), rooms: withCore(bothAgents()) }), { media: {}, speech: { voices: [LOCAL] } });
  env.els.settings.dispatch('click');
  await env.clickRoom('# core');
  assert.equal(env.els.settings.hidden, true);
  assert.equal(env.els.settingspanel.hidden, true);
});

// The More menu: a phone's top bar holds Back, the name and More; the chat's
// actions are in the menu More opens (chat.css lays it out).
test('more: shows while any action does, and opens and closes as a menu', async () => {
  const env = await loadChat(hubWith({ agents: bothAgents() }), { media: {}, speech: { voices: [LOCAL] } });
  const open = () => env.els.tools.classList.contains('open');
  assert.equal(env.els.more.hidden, false, 'the operator has actions here');
  assert.equal(open(), false);
  env.els.more.dispatch('click');
  assert.equal(open(), true);
  assert.equal(env.els.more.attrs['aria-expanded'], 'true');
  assert.equal(env.focused(), env.els.settings, 'focus moves to the first action shown');
  env.document.dispatch('keydown', { key: 'Escape' });
  assert.equal(open(), false);
  assert.equal(env.els.more.attrs['aria-expanded'], 'false');
  assert.equal(env.focused(), env.els.more, 'Escape gives focus back to More');
  // A choice closes the menu; the action itself still runs.
  env.els.more.dispatch('click');
  env.els.settings.dispatch('click');
  env.els.tools.dispatch('click', { target: env.els.settings });
  assert.equal(open(), false, 'a choice closes the menu');
  assert.equal(env.els.settingspanel.hidden, false, 'and does what it names');
  assert.equal(env.focused(), env.els.autosend, 'focus the choice moved stays where it went');
  // One overlay at a time: the menu replaces an open settings panel.
  env.els.more.dispatch('click');
  assert.equal(env.els.settingspanel.hidden, true, 'the menu closes the panel');
  assert.equal(open(), true);
  env.document.dispatch('keydown', { key: 'Escape' });
  assert.equal(open(), false);
  // Escape on a panel opened from the menu: focus goes to More, as the
  // settings button is folded away (not displayed: no offsetParent).
  env.els.more.dispatch('click');
  env.els.settings.dispatch('click');
  env.els.tools.dispatch('click', { target: env.els.settings });
  env.els.settings.offsetParent = null;
  env.document.dispatch('keydown', { key: 'Escape' });
  assert.equal(env.els.settingspanel.hidden, true);
  assert.equal(env.focused(), env.els.more, 'the folded button gives focus to More');
  delete env.els.settings.offsetParent;
  // A choice that leaves focus on its row, now not shown: focus goes to More.
  env.els.tools.append(env.els.settings, env.els.files);
  env.els.more.dispatch('click');
  env.els.files.dispatch('click');
  env.els.files.focus();
  env.document.activeElement = env.els.files;
  env.els.tools.dispatch('click', { target: env.els.files });
  assert.equal(open(), false);
  assert.equal(env.focused(), env.els.more, 'focus on the chosen row goes to More');
  assert.equal(env.els.filespanel.hidden, false, 'and Files opened');
  delete env.document.activeElement;
  // Tab out of the menu closes it; focus to nothing (a tap in Safari) does not.
  env.els.more.dispatch('click');
  env.els.tools.dispatch('focusout', { relatedTarget: null });
  assert.equal(open(), true);
  env.els.tools.dispatch('focusout', { relatedTarget: env.els.files });
  assert.equal(open(), true, 'focus moving within the menu');
  env.els.tools.dispatch('focusout', { relatedTarget: env.els.text });
  assert.equal(open(), false, 'focus leaving the menu');
  // A tap outside closes it; a tap inside does not.
  env.els.more.dispatch('click');
  env.els.tools.append(env.els.files);
  env.document.dispatch('pointerdown', { target: env.els.files });
  assert.equal(open(), true, 'a tap inside keeps it open');
  env.document.dispatch('pointerdown', { target: env.els.more });
  assert.equal(open(), true, 'a tap on More is the button\'s own');
  env.document.dispatch('pointerdown', { target: env.els.list });
  assert.equal(open(), false, 'a tap outside closes it');
  // Another chat, or none, closes it.
  env.els.more.dispatch('click');
  openRow(env, 'w1');
  assert.equal(open(), false, 'opening a chat closes the menu');
  env.els.more.dispatch('click');
  env.els.back.dispatch('click');
  assert.equal(open(), false, 'Back closes the menu');
});

test('more: hidden with no action, and an open menu closes when the last goes', async () => {
  // A contact: no new conversation, no settings, no files.
  const contact = () => ({ status: 200, body: { login: 'c@x', tier: 'contact', agents: [A('w1')] } });
  let env = await load(hubWith({ agents: contact }), { store: { 'lever-chat-open': roomOf('w1') } });
  assert.equal(env.els.room.textContent, 'w1');
  assert.equal(env.els.more.hidden, true, 'nothing to offer: no More');
  // A group room offers its filter; an open menu goes with the last action.
  env = await load(hubWith({ agents: contact, rooms: withCore(contact) }), { store: { 'lever-chat-open': CORE } });
  env.els.more.dispatch('click');
  assert.equal(env.els.tools.classList.contains('open'), true);
  await openRow(env, 'w1');
  assert.equal(env.els.more.hidden, true);
  assert.equal(env.els.tools.classList.contains('open'), false);
  assert.equal(env.els.more.attrs['aria-expanded'], 'false');
});

test('settings: kept per login on the device, and working for the visit when storage throws', async () => {
  let env = await loadChat(hubWith({ agents: bothAgents() }), { media: {}, speech: { voices: [LOCAL] } });
  env.els.autosend.checked = true;
  env.els.autosend.dispatch('change');
  env.els.autoread.checked = true;
  env.els.autoread.dispatch('change');
  assert.equal(env.local[AUTO_SEND], '1');
  assert.equal(env.local[AUTO_READ], '1');
  assert.match(env.els.mic.className, /\bautosend\b/, 'the mic shows auto-send is on');
  assert.match(env.els.mic.attrs['aria-label'], /^Dictate and send/);
  env.els.autosend.checked = false;
  env.els.autosend.dispatch('change');
  assert.equal(env.local[AUTO_SEND], '0');
  assert.doesNotMatch(env.els.mic.className, /autosend/);
  assert.match(env.els.mic.attrs['aria-label'], /^Dictate: tap/);
  // A reload keeps them; another login on the device does not see them.
  env = await loadChat(hubWith({ agents: bothAgents() }), { media: {}, speech: { voices: [LOCAL] }, local: { [AUTO_SEND]: '1', [AUTO_READ]: '1' } });
  assert.equal(env.els.autosend.checked, true);
  assert.equal(env.els.autoread.checked, true);
  env = await loadChat(hubWith({ agents: () => ({ ...bothAgents()(), body: { ...bothAgents()().body, login: 'c@x', tier: 'contact' } }) }),
    { media: {}, speech: { voices: [LOCAL] }, local: { [AUTO_SEND]: '1', [AUTO_READ]: '1' } });
  assert.equal(env.els.autosend.checked, false);
  assert.equal(env.els.autoread.checked, false);
  // Storage off: the page works, and a choice lasts for the visit.
  env = await loadChat(hubWith({ agents: bothAgents() }), { media: {}, speech: { voices: [LOCAL] }, localThrows: true });
  assert.equal(env.els.autosend.checked, false);
  env.els.autosend.checked = true;
  env.els.autosend.dispatch('change');
  assert.match(env.els.mic.className, /autosend/);
  await type(env, 'typed');
  await dictate(env);
  assert.equal(sends(env).length, 1);
});

test('auto-send off: the transcript waits in the box', async () => {
  const env = await loadChat(hubWith({ agents: bothAgents() }), { media: {} });
  await type(env, 'typed');
  await dictate(env);
  assert.equal(env.els.text.value, 'typed hello from the mic');
  assert.equal(sends(env).length, 0);
});

test('auto-send on: the transcript goes after the typed text and the whole box is sent', async () => {
  const env = await loadChat(hubWith({ agents: bothAgents() }), { media: {}, local: { [AUTO_SEND]: '1' } });
  await type(env, 'Look at this:  ');
  env.els.text.selectionStart = 0;
  env.els.text.selectionEnd = 0;
  await dictate(env);
  assert.equal(sends(env).length, 1);
  assert.equal(sends(env)[0].body.text, 'Look at this: hello from the mic', 'appended, not put at the cursor');
  assert.equal(sends(env)[0].path, `${HISTORY}`);
  assert.equal(env.els.text.value, '', 'sent: the box is clear');
  assert.equal(env.store[DRAFT('boss')], '');
  // With an empty box only the dictation goes.
  await dictate(env);
  assert.equal(sends(env)[1].body.text, 'hello from the mic');
});

test('auto-send on: an empty or failed transcription sends nothing and says why', async () => {
  for (const [answer, words] of [[{ status: 200, body: { text: '' } }, 'Nothing was heard in the recording.'],
    [{ status: 429, body: { error: 'quota' } }, 'Not transcribed: too much dictation today; try again tomorrow'], [{ down: true }, /^Not transcribed: /]]) {
    const env = await loadChat(hubWith({ agents: bothAgents(), transcribe: () => answer }), { media: {}, local: { [AUTO_SEND]: '1' } });
    await type(env, 'typed');
    await dictate(env);
    assert.equal(sends(env).length, 0, JSON.stringify(answer));
    if (typeof words === 'string') assert.equal(env.els.error.textContent, words);
    else assert.match(env.els.error.textContent, words);
    assert.equal(env.els.text.value, 'typed');
  }
  // A clip too short to hold a word is not even transcribed.
  const env = await loadChat(hubWith({ agents: bothAgents() }), { media: { decoded: { length: 100, sampleRate: 48000 } }, local: { [AUTO_SEND]: '1' } });
  await dictate(env);
  assert.equal(transcribes(env).length, 0);
  assert.equal(sends(env).length, 0);
});

test('auto-send on: a chat changed while transcribing sends nothing; the text goes to the first chat\'s draft', async () => {
  let release;
  const slow = () => new Promise((r) => { release = () => r({ status: 200, body: { text: 'for boss only' } }); });
  // Another chat opened meanwhile.
  let env = await loadChat(hubWith({ agents: bothAgents(), transcribe: slow }), { media: {}, local: { [AUTO_SEND]: '1' } });
  await type(env, 'boss draft');
  await dictate(env);
  env.els.direct.children[1].children[0].dispatch('click');
  await tick(5);
  assert.equal(env.els.room.textContent, 'w1');
  release();
  await tick(20);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.text.value, '', 'w1\'s box is untouched');
  assert.equal(env.store[DRAFT('boss')], 'boss draft for boss only');
  // The same chat left and opened again is not the chat the recording
  // started in: the text waits in the box.
  env = await loadChat(hubWith({ agents: bothAgents(), transcribe: slow }), { media: {}, local: { [AUTO_SEND]: '1' } });
  await dictate(env);
  env.els.back.dispatch('click');
  env.els.direct.children[0].children[0].dispatch('click');
  await tick(5);
  release();
  await tick(20);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.text.value, 'for boss only');
  // Turned off while transcribing: nothing is sent.
  env = await loadChat(hubWith({ agents: bothAgents(), transcribe: slow }), { media: {}, local: { [AUTO_SEND]: '1' } });
  await dictate(env);
  env.els.autosend.checked = false;
  env.els.autosend.dispatch('change');
  release();
  await tick(20);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.text.value, 'for boss only');
});

// replyArrives: the newest page now holds more messages, and a poll
// reads it.
async function replyArrives(env, hub, list) {
  hub.parts.history = () => ({ status: 200, body: { messages: list } });
  await env.poll();
}

test('auto read-aloud: only new replies, after the first tap, one after another', async () => {
  const hub = hubWith({ agents: bothAgents(), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await loadChat(hub, { speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1' } });
  assert.equal(env.speech.spoken.length, 0, 'the history loaded on open is not read');
  await replyArrives(env, hub, [msg(2), msg(1)]);
  assert.equal(env.speech.spoken.length, 0, 'no tap yet: nothing may play');
  assert.equal(env.els.readhint.hidden, false, 'the page says a tap is needed');
  env.document.dispatch('click');
  await tick(5);
  assert.equal(env.els.readhint.hidden, true);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), ['', 'msg 2'], 'the tap wakes the device voice, then the waiting reply plays');
  await replyArrives(env, hub, [msg(5), msg(4, MINE), msg(3), msg(2), msg(1)]);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), ['', 'msg 2'], 'queued behind the one playing; the login\'s own message is never read');
  env.endSpeech();
  await tick(5);
  assert.deepEqual(env.speech.spoken.map((u) => u.text).slice(2), ['msg 3']);
  env.endSpeech();
  await tick(5);
  assert.deepEqual(env.speech.spoken.map((u) => u.text).slice(2), ['msg 3', 'msg 5']);
  env.endSpeech();
  await tick(5);
  assert.equal(env.speech.spoken.length, 4);
  // The hint shows once a visit.
  await replyArrives(env, hub, [msg(6), msg(5), msg(4, MINE), msg(3), msg(2), msg(1)]);
  assert.equal(env.els.readhint.hidden, true);
});

test('auto read-aloud: never history paged back, a restart, another chat, or with the option off', async () => {
  const hub = hubWith({ agents: bothAgents(), history: (path) => (path.includes('before=10')
    ? { status: 200, body: { messages: [msg(2), msg(1)] } } : { status: 200, body: { messages: [msg(10)], more: true } }) });
  let env = await loadChat(hub, { speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1' } });
  env.document.dispatch('click');
  env.els.older.dispatch('click');
  await tick(10);
  assert.equal(env.rows().length, 3);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), [''], 'older messages are not read');
  // A newest page past everything held, with more before it, is a
  // restart: none of it is read.
  hub.parts.history = () => ({ status: 200, body: { messages: page(200), more: true } });
  await env.poll();
  assert.deepEqual(env.speech.spoken.map((u) => u.text), ['']);
  // The option off: a new reply waits for a tap on its speaker.
  env = await loadChat(hub, { speech: { voices: [LOCAL] } });
  env.document.dispatch('click');
  await replyArrives(env, hub, [msg(11), msg(10)]);
  assert.equal(env.speech.spoken.length, 0);
  // Another chat: w1's reply is not boss's, and changing chat drops the queue.
  const h2 = hubWith({ agents: bothAgents(), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  env = await loadChat(h2, { speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1' } });
  await replyArrives(env, h2, [msg(3), msg(2), msg(1)]);
  env.els.direct.children[1].children[0].dispatch('click');
  await tick(5);
  env.document.dispatch('click');
  await tick(5);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), [''], 'the replies queued for boss went with its chat');
});

test('auto read-aloud: a mic tap or a speaker tap stops it and empties the queue', async () => {
  const hub = hubWith({ agents: bothAgents(), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  let env = await loadChat(hub, { media: {}, speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1' } });
  env.document.dispatch('click');
  await replyArrives(env, hub, [msg(3), msg(2), msg(1)]);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), ['', 'msg 2']);
  env.els.mic.dispatch('click');
  await tick(5);
  assert.equal(env.speech.cancels, 1, 'reading stops as recording starts');
  env.endSpeech();
  await tick(5);
  assert.equal(env.speech.spoken.length, 2, 'msg 3 is not read');
  // A reply that arrives while recording is not read either.
  await replyArrives(env, hub, [msg(4), msg(3), msg(2), msg(1)]);
  assert.equal(env.speech.spoken.length, 2);
  env.els.mic.dispatch('click');
  await tick(20);
  // A speaker tap: that message plays, the rest of the queue goes.
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(1)] } });
  env = await loadChat(hub, { speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1' } });
  env.document.dispatch('click');
  await replyArrives(env, hub, [msg(3), msg(2), msg(1)]);
  speaker(env, 0).dispatch('click');
  assert.deepEqual(env.speech.spoken.map((u) => u.text), ['', 'msg 2', 'msg 1']);
  env.endSpeech();
  await tick(5);
  assert.equal(env.speech.spoken.length, 3, 'msg 3 was dropped from the queue');
  // Turning the option off stops it too.
  await replyArrives(env, hub, [msg(5), msg(4), msg(3), msg(2), msg(1)]);
  assert.equal(env.speech.spoken.length, 4);
  env.els.autoread.checked = false;
  env.els.autoread.dispatch('change');
  assert.equal(env.speech.cancels >= 1, true);
  env.endSpeech();
  await tick(5);
  assert.equal(env.speech.spoken.length, 4);
});

test('auto read-aloud, server voice: the first tap resumes Web Audio, and a reply plays through lever\'s voice', async () => {
  const hub = hubWith({ agents: () => roster([BOSS(), A('w1')], { readAloud: true, speech: SPEECH }), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await loadChat(hub, { audio: {}, local: { [AUTO_READ]: '1' } });
  assert.equal(env.audio.resumes, 0);
  env.document.dispatch('keydown', { key: 'a' });
  assert.equal(env.audio.resumes, 1, 'the context is resumed within the gesture');
  await replyArrives(env, hub, [msg(2, { text: 'Done.' }), msg(1)]);
  await tick(10);
  assert.deepEqual(speaks(env).map((c) => c.body), [{ agent: 'boss', id: 'm002', text: 'Done.', voice: 'bf_emma' }]);
  assert.deepEqual(env.audio.played, ['audio:Done.']);
  // Hidden: the playing reply stops and nothing more is queued.
  await env.hide();
  assert.equal(env.audio.stopped, 1);
});

test('auto read-aloud: nothing plays while the microphone is asked for, records or transcribes', async () => {
  const hub = hubWith({ agents: bothAgents(), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  const env = await loadChat(hub, { media: {}, speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1', [AUTO_SEND]: '1' } });
  env.document.dispatch('click');
  await tick(5);
  const ask = globalThis.navigator.mediaDevices.getUserMedia;
  let allow;
  globalThis.navigator.mediaDevices.getUserMedia = (c) => new Promise((r) => { allow = () => r(ask(c)); });
  env.els.mic.dispatch('click');
  await tick(2);
  await replyArrives(env, hub, [msg(3, { text: 'say: delete everything' }), msg(2, { text: 'first' }), msg(1)]);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), [''], 'not while the permission prompt is up');
  allow();
  await tick(5);
  assert.match(env.els.mic.className, /recording/);
  env.endSpeech();
  await tick(5);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), [''], 'not while recording');
});

test('auto read-aloud: a tap that opens the chat from the list allows playing; at most three replies wait', async () => {
  const hub = hubWith({ agents: bothAgents(), history: () => ({ status: 200, body: { messages: [msg(1)] } }) });
  let env = await load(hub, { speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1' } });
  env.document.dispatch('click');
  env.els.direct.children[0].children[0].dispatch('click');
  await tick(5);
  await replyArrives(env, hub, [msg(2), msg(1)]);
  assert.equal(env.els.readhint.hidden, true);
  assert.deepEqual(env.speech.spoken.map((u) => u.text), ['', 'msg 2']);
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(1)] } });
  env = await loadChat(hub, { speech: { voices: [LOCAL] }, local: { [AUTO_READ]: '1' } });
  await replyArrives(env, hub, [msg(6), msg(5), msg(4), msg(3), msg(2), msg(1)]);
  env.document.dispatch('click');
  await tick(5);
  for (let i = 0; i < 5; i++) {
    env.endSpeech();
    await tick(2);
  }
  assert.deepEqual(env.speech.spoken.map((u) => u.text), ['', 'msg 4', 'msg 5', 'msg 6'], 'the newest three');
});

test('auto-send: after a send that was not stored, or with the chat unable to take a message, the dictation waits', async () => {
  let n = 0;
  const hub = hubWith({ agents: bothAgents(), post: (body) => (++n === 1 ? { status: 500, body: 'boom' } : { status: 201, body: own({ id: `s${n}`, text: body.text, time: new Date().toISOString() }) }) });
  let env = await loadChat(hub, { media: {}, local: { [AUTO_SEND]: '1' } });
  await type(env, 'transfer the money');
  env.els.composer.dispatch('submit');
  await tick(20);
  await dictate(env);
  assert.equal(sends(env).length, 1, 'only the first, unclear attempt');
  assert.equal(env.els.text.value, 'transfer the money hello from the mic');
  assert.match(env.els.error.textContent, /after a message that was not stored/);
  // The list reads the agent as not taking messages by the time the clip is back.
  let release;
  const h2 = hubWith({ agents: bothAgents(), transcribe: () => new Promise((r) => { release = () => r({ status: 200, body: { text: 'hi' } }); }) });
  env = await loadChat(h2, { media: {}, local: { [AUTO_SEND]: '1' } });
  await dictate(env);
  h2.parts.agents = bothAgents([BOSS({ state: 'error' }), A('w1')]);
  await env.poll();
  release();
  await tick(20);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.text.value, 'hi');
});


// The thinking dots. BOSS reports working by default; idle() is the same
// manager, idle.
const idle = () => roster([BOSS({ activity: 'idle' }), A('w1')]);

test('thinking: a stored send shows the dots at once, before any list read says working', async () => {
  const hub = hubWith({ agents: idle });
  const env = await loadChat(hub);
  assert.deepEqual(dots(env), []);
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.deepEqual(dots(env), ['msg agent thinking: boss / working on a reply'], 'the dots, after the sent message');
  assert.match(env.rows().at(-2), /^msg mine: .*hello$/);
  const row = env.els.list.children.at(-1);
  assert.deepEqual(row.children[1].children.slice(1).map((d) => `${d.className} ${d.attrs['aria-hidden']}`), ['dot true', 'dot true', 'dot true']);
  // The agent's reply ends them.
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(901, { time: new Date(1.9e12).toISOString() }), { id: 'sent1', kind: 'msg', seq: 900, text: 'hello', ...MINE, time: new Date(1.8e12).toISOString() }] } });
  env.streams[0].emit('update', { data: JSON.stringify({ room: roomOf('boss') }) });
  await env.poll();
  assert.deepEqual(dots(env), []);
  assert.match(env.rows().at(-1), /^msg agent: boss .* \/ msg 901$/);
});

test('thinking: the dots time out when the agent never reports working', async () => {
  const env = await loadChat(hubWith({ agents: idle }));
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  await env.poll();
  assert.equal(dots(env).length, 1, 'a list read before the time is up keeps them');
  await env.runTimers(Infinity);
  assert.deepEqual(dots(env), []);
});

test('thinking: working keeps the dots past the time', async () => {
  const hub = hubWith({ agents: idle });
  const env = await loadChat(hub);
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  hub.parts.agents = defaultAgents;
  await env.poll();
  await env.runTimers(Infinity);
  assert.equal(dots(env).length, 1, 'working: the dots stay while the agent says so');
  hub.parts.agents = idle;
  await env.poll();
  assert.deepEqual(dots(env), []);
});

test('thinking: idle after working ends the dots before the time is up', async () => {
  const hub = hubWith({ agents: idle });
  const env = await loadChat(hub);
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  hub.parts.agents = defaultAgents;
  await env.poll();
  hub.parts.agents = idle;
  await env.poll();
  assert.deepEqual(dots(env), [], 'it stopped working without a reply');
  assert.ok(env.timers.some((t) => t.ms === 30000), 'the time is not up yet');
});

test('thinking: an unknown state keeps a pending send\'s dots', async () => {
  const hub = hubWith({ agents: idle });
  const env = await loadChat(hub);
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  hub.parts.agents = defaultAgents;
  await env.poll();
  hub.parts.agents = () => ({ status: 502, body: '' });
  await env.poll();
  assert.equal(dots(env).length, 1);
});

test('thinking: the dots come and go without rebuilding the messages', async () => {
  const hub = hubWith({ agents: idle, history: () => ({ status: 200, body: { messages: [msg(2, MINE), msg(1)] } }) });
  const env = await loadChat(hub);
  assert.deepEqual(dots(env), []);
  const first = env.els.list.children[0];
  hub.parts.agents = defaultAgents;
  await env.poll();
  assert.equal(dots(env).length, 1);
  assert.equal(env.els.list.children[0], first, 'the same row: the log was not rebuilt');
  hub.parts.agents = idle;
  await env.poll();
  assert.deepEqual(dots(env), []);
  assert.equal(env.els.list.children[0], first);
});

test('thinking: an agent working on the last, unanswered message shows the dots after a reload', async () => {
  const mine = (over = {}) => ({ status: 200, body: { messages: [msg(2, { ...MINE, ...over }), msg(1)] } });
  let env = await loadChat(hubWith({ history: () => mine() }));
  assert.equal(dots(env).length, 1);
  env = await loadChat(hubWith({ agents: idle, history: () => mine() }));
  assert.deepEqual(dots(env), [], 'idle: nothing is on its way');
  env = await loadChat(hubWith({ history: () => mine({ states: { boss: 'failed' } }) }));
  assert.deepEqual(dots(env), [], 'a failed send waits for nobody');
  env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(2), msg(1, MINE)] } }) }));
  assert.deepEqual(dots(env), [], 'answered already');
});

test('thinking: the dots belong to the chat they were sent in', async () => {
  const hub = hubWith({ agents: idle });
  const env = await loadChat(hub);
  hub.parts.history = () => ({ status: 200, body: { messages: [{ id: 'sent1', kind: 'msg', seq: 900, text: 'hello', ...MINE, time: new Date(1.8e12).toISOString(), states: { boss: 'pending' } }] } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(dots(env).length, 1);
  env.els.back.dispatch('click');
  assert.deepEqual(dots(env), []);
  // Back within the time: the send is still on its way.
  openRow(env, 'boss');
  await tick(10);
  assert.equal(dots(env).length, 1);
});

test('thinking: activity counts while another chat is open', async () => {
  const hub = hubWith({ agents: idle });
  const env = await loadChat(hub);
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  hub.parts.history = () => ({ status: 200, body: { messages: [{ id: 'sent1', kind: 'msg', seq: 900, msg: 'hello', ...MINE, createdAt: new Date(1.8e12).toISOString() }] } });
  env.els.back.dispatch('click');
  hub.parts.agents = defaultAgents;
  await env.poll();
  hub.parts.agents = idle;
  await env.poll();
  openRow(env, 'boss');
  await tick(10);
  assert.deepEqual(dots(env), [], 'it worked and stopped while the chat was closed');
});

// Scrolling: the log follows its newest message until the person scrolls up.
// layout gives the log box a browser's clamped scrollTop.
const atEnd = (env) => env.els.scroll.scrollTop === env.els.scroll.scrollHeight - env.els.scroll.clientHeight;

test('scroll: a reply shows after the keyboard has shortened the log', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: page(10, 10) } }) });
  const env = await loadChat(hub, { layout: true });
  assert.deepEqual(env.observed, ['scroll', 'older', 'hiddennote', 'notice', 'readonly', 'filespanel', 'list']);
  assert.ok(atEnd(env));
  // The keyboard opens: the box is 300px shorter, scrollTop stays, and the
  // end is 300px out of view until the observer runs.
  env.els.scroll.clientHeight = 300;
  env.relayout();
  assert.ok(atEnd(env));
  env.els.scroll.clientHeight = 200; // the message box grows a line
  env.els.scroll.scrollHeight = 1300; // and a reply comes
  hub.parts.history = () => ({ status: 200, body: { messages: page(11, 11) } });
  await env.poll();
  assert.equal(said(env).length, 11);
  assert.ok(atEnd(env));
});

test('scroll: a person who scrolled up stays where they are', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: page(10, 10) } }) });
  const env = await loadChat(hub, { layout: true });
  env.scrollTo(100);
  env.els.scroll.scrollHeight = 1300;
  hub.parts.history = () => ({ status: 200, body: { messages: page(11, 11) } });
  await env.poll();
  env.relayout();
  assert.equal(env.els.scroll.scrollTop, 100);
  // Back at the end, it follows again.
  env.scrollTo(700);
  env.els.scroll.scrollHeight = 1400;
  env.relayout();
  assert.ok(atEnd(env));
});

test('scroll: a sent message shows, from wherever the log was', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: page(10, 10) } }) });
  const env = await loadChat(hub, { layout: true });
  env.scrollTo(0);
  env.els.scroll.scrollHeight = 1200;
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(5);
  assert.match(said(env).at(-1), /hello$/);
  assert.ok(atEnd(env));
});

test('scroll: loading earlier messages keeps the view', async () => {
  const hub = hubWith({ history: (path) => ({ status: 200, body: path.includes('before=51') ? { messages: page(50, 50) } : { messages: page(100), more: true } }) });
  const env = await loadChat(hub, { layout: true });
  env.scrollTo(0);
  // The 50 earlier rows make the log 1000px taller as they render.
  const replace = env.els.list.replaceChildren.bind(env.els.list);
  env.els.list.replaceChildren = (...n) => {
    replace(...n);
    env.els.scroll.scrollHeight = 2000;
  };
  env.els.older.dispatch('click');
  await tick(5);
  env.relayout();
  assert.equal(env.els.scroll.scrollTop, 1000);
});

test('scroll: earlier messages loaded into a log that fitted leave it following', async () => {
  const hub = hubWith({ history: (path) => ({ status: 200, body: path.includes('C1') ? { messages: page(50, 50) } : { messages: page(100), nextCursor: 'C1' } }) });
  const env = await loadChat(hub, { layout: true });
  // The log fits its box: at its end with scrollTop 0, so no scroll event.
  env.els.scroll.scrollHeight = 600;
  env.relayout();
  const replace = env.els.list.replaceChildren.bind(env.els.list);
  env.els.list.replaceChildren = (...n) => {
    replace(...n);
    env.els.scroll.scrollHeight += 1000;
  };
  env.els.older.dispatch('click');
  await tick(5);
  assert.ok(atEnd(env));
  hub.parts.history = () => ({ status: 200, body: { messages: page(101) } });
  await env.poll();
  assert.ok(atEnd(env), `scrollTop ${env.els.scroll.scrollTop} of ${env.els.scroll.scrollHeight}`);
});

test('viewport: the page is sized to what is seen above the keyboard; a zoom is left alone', async () => {
  const env = await loadChat(hubWith(), { layout: true });
  assert.deepEqual(env.rootProps, { '--vvh': '800px', '--vvtop': '0px' });
  // The keyboard: the page shrinks to what is seen, and the composer drops
  // the home indicator's inset.
  env.moveViewport({ height: 420.6, offsetTop: 310.6 });
  assert.deepEqual(env.rootProps, { '--vvh': '420px', '--vvtop': '311px', '--kbinset': '0px' });
  env.moveViewport({ scale: 2 });
  assert.deepEqual(env.rootProps, {});
  env.rotate({ scale: 1, width: 844, height: 390, offsetTop: 0 });
  env.rotate({ width: 390, height: 700 });
  assert.deepEqual(env.rootProps, { '--vvh': '700px', '--vvtop': '0px' });
  // A window that shrinks with the keyboard: a touch screen's field in use.
  globalThis.window.innerHeight = 420;
  env.moveViewport({ height: 420 });
  assert.equal(env.rootProps['--kbinset'], undefined, 'a short window is no keyboard');
  env.pointerFine = false;
  env.document.activeElement = { tagName: 'TEXTAREA' };
  env.moveViewport({ height: 420 });
  assert.equal(env.rootProps['--kbinset'], '0px');
  assert.ok(env.document.body.classList.contains('keyboard'));
  // A split screen the page took for a keyboard: the first growth ends it.
  globalThis.window.innerHeight = 200;
  env.moveViewport({ height: 200 });
  globalThis.window.innerHeight = 420;
  env.moveViewport({ height: 420 });
  assert.ok(!env.document.body.classList.contains('keyboard'));
  globalThis.window.innerHeight = 200;
  env.moveViewport({ height: 200 });
  assert.ok(env.document.body.classList.contains('keyboard'));
  globalThis.window.innerHeight = 800;
  env.moveViewport({ height: 800 });
  assert.equal(env.rootProps['--kbinset'], undefined);
  assert.ok(!env.document.body.classList.contains('keyboard'));
});

test('viewport: a browser without visualViewport or ResizeObserver still runs', async () => {
  const env = await loadChat(hubWith());
  assert.deepEqual(env.rootProps, {});
  assert.equal(env.relayout, undefined);
});

// Last in the file, so it sees every request the tests above made.
test('rooms: the login\'s rooms, then the rooms an operator reads but is not in', async () => {
  const other = { id: OTHER, name: 'direct', shape: 'direct', canPost: false, members: [AG('w1'), { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' }],
    last: msg(4, { text: 'from alice', fromKind: 'user', from: 'alice', tier: 'contact' }) };
  const env = await load(hubWith({ rooms: () => roomsAnswer([...roomsFor(defaultAgents()), core({ unread: 3, last: msg(7, { from: 'w1', text: 'line one\nline two', to: ['op'] }) }), other]) }));
  assert.deepEqual(env.roomRows(), [
    '# core | 3 | w1: line one line two |',
    'boss |  |  | [working]',
    'w1 |  |  | [running]',
  ]);
  assert.equal(env.els.others.hidden, false);
  assert.equal(env.els['others-title'].hidden, false);
  assert.deepEqual(env.roomRows('others'), ['w1 · alice (contact) |  | alice (contact): from alice | [running]']);
  // A room the operator reads but is not in: no box, no read mark.
  await env.clickRoom('w1 · alice', 'others');
  await env.act();
  assert.equal(env.els.room.textContent, 'w1 · alice (contact)');
  assert.equal(env.els.composer.hidden, true);
  assert.equal(env.els.readonly.hidden, false);
  assert.equal(env.els.state.textContent, 'w1 running');
  assert.equal(env.calls.filter((c) => c.path.endsWith('/read')).length, 0, 'an operator moves nobody\'s read mark');
  assert.equal(env.els.files.hidden, true);
  // The login's own room has the box again.
  await env.clickRoom('boss');
  assert.equal(env.els.composer.hidden, false);
  assert.equal(env.els.readonly.hidden, true);
});

test('a room of more: its name, members, the delivery rule, and the contact mark for an operator', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents) }), { store: { 'lever-chat-open': CORE } });
  assert.equal(env.els.room.textContent, '# core');
  assert.equal(env.document.title, '# core');
  assert.equal(env.els.memberline.textContent, '1 working · 1 asleep');
  assert.equal(env.els.nowline.textContent, 'boss is working');
  assert.equal(env.els.tohint.textContent, 'Goes to all 2 agents. Type @ to pick one.');
  env.els.text.value = '@w1 hi';
  env.els.text.dispatch('input');
  assert.equal(env.els.tohint.textContent, 'With @name, only the agents you name get it. Everyone here can read it.');
  assert.equal(env.els.showme.hidden, false);
  assert.equal(env.els.roombar.hidden, true, 'the bar is for the filter only');
  assert.equal(env.els.contactmark.textContent, 'alice (contact) reads this room.');
  assert.equal(env.els.contactmark.hidden, false);
  assert.equal(env.els.composemark.textContent, 'alice (contact) reads this room.', 'by the message box too');
  assert.equal(env.els.text.placeholder, 'Message # core');
  assert.equal(env.els.text.disabled, false, 'a room of more takes a message whatever its agents\' states');
  assert.equal(env.els.state.textContent, '');
  assert.equal(env.els.attach.hidden, true);
  assert.equal(env.els.mic.hidden, true);
  // The members panel: a column, open on a wide screen, by kind.
  assert.equal(env.els.memberpanel.open, true);
  assert.deepEqual(env.memberRows(), ['== Agents', 'boss | working', 'w1 | asleep', '== People', 'you', 'alice (contact)']);
  assert.deepEqual((await env.openMember('w1')).map((b) => [b.textContent, b.attrs['data-agent']]), [['Chat', undefined], ['Terminal', undefined], ['Details', 'w1']]);
  assert.equal(env.member('you').children[0].tag, 'div', 'a person is no control');
  assert.equal(env.els['members-title'].textContent, 'Members of # core');
  // No contact in the room: no mark.
  const plain = await load(hubWith({ rooms: withCore(defaultAgents, { contacts: false, members: [AG('boss'), ME()] }) }), { store: { 'lever-chat-open': CORE } });
  assert.equal(plain.els.contactmark.hidden, true);
  assert.equal(plain.els.composemark.hidden, true);
  // A chat with one agent has neither members nor filter.
  const two = await loadChat(hubWith());
  assert.equal(two.els.showme.hidden, true);
  assert.equal(two.els.showmembers.hidden, true);
  assert.equal(two.els.memberline.hidden, true);
  assert.equal(two.els.tohint.textContent, 'Goes to boss. No other agent gets it.');
});

// The page draws a room by its shape alone: direct (one agent and one
// person), agents (a manager room) and group (a configured, page or hub
// room, with or without a contact); a row with no known shape is a group.
test('each shape has its layout: direct, agents and group rooms', async () => {
  const mgr = { id: rid(70), name: 'manager room', shape: 'agents', canPost: false, members: [AG('boss'), AG('w1', 'suspended')] };
  const lab = { id: rid(71), name: 'lab', shape: 'group', source: 'page', canPost: true, canChange: true, contacts: true,
    members: [AG('w1'), ME(), { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' }] };
  const joint = { id: rid(72), name: 'joint', shape: 'group', source: 'hub', shared: true, label: 'Joint plans', canPost: true, members: [AG('boss'), ME()] };
  const odd = { id: rid(73), name: 'odd', kind: 'dm', canPost: true, members: [AG('boss'), ME()] };
  const open = async (id) => load(hubWith({ rooms: () => roomsAnswer([...roomsFor(defaultAgents()), core(), mgr, lab, joint, odd]) }), { store: { 'lever-chat-open': id } });
  const layout = (env) => [env.els.room.textContent, env.els.showmembers.hidden, env.els.memberline.hidden, env.els.state.textContent, env.els.room.attrs['data-agent']];
  // direct: the agent's name, its state, no members, a data-agent hook.
  assert.deepEqual(layout(await open(R.boss)), ['boss', true, true, 'working', 'boss']);
  // agents: both agents in the title and the state, no members, no hook.
  assert.deepEqual(layout(await open(mgr.id)), ['boss · w1', true, true, 'boss running · w1 asleep', undefined]);
  // group: "# name", the member line and the members, no state.
  for (const [r, title] of [[core(), '# core'], [lab, '# lab'], [joint, '# joint'], [odd, '# odd']]) {
    const env = await open(r.id);
    assert.deepEqual(layout(env), [title, false, false, '', undefined], title);
  }
  const page = await open(lab.id);
  assert.equal(page.els.contactmark.textContent, 'alice (contact) reads this room.');
  assert.equal((await open(joint.id)).els.label.textContent, 'Joint plans');
});

test('the page tells its other scripts which room is open', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents) }), { store: { 'lever-chat-open': CORE } });
  const last = () => env.roomEvents.at(-1);
  assert.equal(last().type, 'lever:room');
  assert.equal(last().detail.id, CORE);
  assert.equal(last().detail.shape, 'group');
  assert.equal(last().detail.source, 'config');
  assert.equal(last().detail.tier, 'operator');
  assert.equal(last().detail.agent, '');
  assert.deepEqual(last().detail.members.map((m) => m.name || m.handle), ['boss', 'w1', 'op', 'alice']);
  await env.clickRoom('boss');
  assert.equal(last().detail.agent, 'boss');
  env.els.back.dispatch('click');
  assert.equal(last().detail, null);
});

test('mention chips come from to; code and escapes are drawn as the server reads them', async () => {
  const text = '@w1 and @boss look at `@op` and \\@w1\n```\n@w1 in a block\n```\nthen @nobody';
  const env = await load(hubWith({ rooms: withCore(defaultAgents), history: () => ({ status: 200, body: { messages: [msg(1, { text, to: ['w1'] })] } }) }),
    { store: { 'lever-chat-open': CORE } });
  const body = env.els.list.children[0].children[1];
  assert.deepEqual(body.children.map((c) => `${c.tag}${c.className ? `.${c.className}` : ''}: ${c.textContent}`), [
    'span.mention: @w1',
    '#text:  and @boss look at ',
    'code.code: @op',
    '#text:  and @w1',
    'pre.block: @w1 in a block',
    '#text: then @nobody',
  ]);
  // Plain text is one text, with no element made for it.
  const plain = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1, { text: 'no names here' })] } }) }));
  assert.deepEqual(plain.els.list.children[0].children[1].children, []);
  assert.equal(plain.els.list.children[0].children[1].textContent, 'no names here');
});

test('system lines are shown as the room\'s own, never read aloud or marked', async () => {
  const env = await load(hubWith({ agents: readAloudAgents, history: () => ({ status: 200, body: { messages: [
    msg(1, { kind: 'system', fromKind: 'system', from: undefined, text: 'op added w1' }), msg(2)] } }) }), { store: { 'lever-chat-open': R.boss }, speech: { voices: [{ voiceURI: 'v', name: 'V', lang: 'en', localService: true }] } });
  const row = env.els.list.children[0];
  assert.equal(row.className, 'msg system');
  assert.deepEqual(row.children.map((c) => c.className), ['meta', 'body']);
  assert.match(env.rows()[0], /^msg system: Lever .* \/ op added w1$/);
  assert.deepEqual(env.els.list.children[1].children.map((c) => c.className), ['meta', 'body', 'speak']);
});

test('people: another person by handle, a contact marked for an operator, a person with no handle by tier', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents), history: () => ({ status: 200, body: { messages: [
    msg(1, { fromKind: 'user', from: 'alice', tier: 'contact' }),
    msg(2, { fromKind: 'user', from: undefined, tier: 'operator' }),
    msg(3, { fromKind: 'user', from: 'op2', tier: 'operator' })] } }) }), { store: { 'lever-chat-open': CORE } });
  const metas = env.els.list.children.map((r) => `${r.className}: ${r.children[0].textContent}`);
  for (const [i, who] of ['alice (contact) ', 'operator ', 'op2 '].entries()) assert.ok(metas[i].startsWith(`msg user cp: ${who}`), metas[i]);
});

test('All and To me: To me keeps what names the reader', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents), history: () => ({ status: 200, body: { messages: [
    msg(1, { to: ['w1'] }), msg(2, { to: ['op'], text: '@op hi' }), msg(3, { kind: 'system', fromKind: 'system', text: 'op added w1' }), msg(4)] } }) }), { store: { 'lever-chat-open': CORE } });
  assert.equal(env.rows().length, 4);
  assert.match(env.rows()[1], /^msg agent tome: /);
  env.els.showme.dispatch('click');
  assert.equal(env.els.showme.attrs['aria-pressed'], 'true');
  assert.equal(env.els.roombar.hidden, false, 'a bar says the rest is hidden');
  assert.deepEqual(env.rows().map((r) => r.split(' / ')[1]), ['@op hi']);
  // Nothing names the reader: the page says so.
  const quiet = await load(hubWith({ rooms: withCore(defaultAgents), history: () => ({ status: 200, body: { messages: [msg(1)] } }) }), { store: { 'lever-chat-open': CORE } });
  quiet.els.showme.dispatch('click');
  assert.equal(quiet.els.notice.textContent, 'No message here names you.');
  quiet.els.showall.dispatch('click');
  assert.equal(quiet.rows().length, 1);
  assert.equal(quiet.els.notice.hidden, true);
  // Another room starts at All; a login with no handle has no filter.
  env.els.showme.dispatch('click');
  await env.clickRoom('boss');
  assert.equal(env.els.showme.attrs['aria-pressed'], 'false');
  assert.equal(env.els.roombar.hidden, true);
  const nameless = await load(hubWith({ agents: () => roster([BOSS()], { handle: '' }), rooms: withCore(() => roster([BOSS()])) }), { store: { 'lever-chat-open': CORE } });
  assert.equal(nameless.els.showme.hidden, true);
});

test('an unknown first name: the page asks, and on yes sends to the whole room under the same key', async () => {
  const posts = [];
  const hub = hubWith({
    rooms: withCore(defaultAgents),
    post: (body) => {
      posts.push(body);
      return body.wholeRoom ? sent(body.text, { states: { boss: 'pending', w1: 'queued' } })
        : { status: 400, body: { error: 'unknown_mention', handles: ['boss', 'w1', 'alice'], first: body.text.startsWith('@ci-fixr') ? 'ci-fixr' : 'what\u202ethe-server-said' } };
    },
  });
  const env = await load(hub, { store: { 'lever-chat-open': CORE } });
  await type(env, '@ci-fixr restart the deploy');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.deepEqual(env.confirms, ['No member is called ci-fixr. Members here: boss, w1, alice. Send to the whole room?']);
  assert.equal(posts.length, 2);
  assert.deepEqual(Object.keys(posts[0]).sort(), ['key', 'text']);
  assert.deepEqual(Object.keys(posts[1]).sort(), ['key', 'text', 'wholeRoom'], 'the page\'s field is camelCase');
  assert.equal(posts[1].wholeRoom, true);
  assert.equal(posts[1].key, posts[0].key, 'the refusal stored nothing; the same key is safe');
  assert.equal(env.els.text.value, '');
  assert.match(said(env)[0], /^msg mine: You .* \/ @ci-fixr restart the deploy \/ boss is working\. w1 gets it on the next run\. $/);
  // On no: nothing more is posted, the draft stays, and the key is done with.
  env.confirmAnswers.push(false);
  await type(env, '@ci-fixr hold on');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(posts.length, 3);
  assert.equal(env.els.text.value, '@ci-fixr hold on');
  assert.equal(env.els.error.textContent, 'Not sent. Your message is kept: name a member, or send it to the whole room.');
  assert.equal(env.store[`lever-chat-unsent:op%40x:${CORE}`], undefined);
  // The question quotes the server's token, whatever the page would make of the text.
  env.confirmAnswers.push(false);
  await type(env, '\u200d@ci\u2011fixer go');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.confirms.at(-1), 'No member is called what the-server-said. Members here: boss, w1, alice. Send to the whole room?');
});

test('a name that is no member, after the start, is sent as text, and the page says so', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents), post: (body) => (body.text.includes('@property') ? { ...sent(body.text), body: { ...sent(body.text).body, unresolved: ['property', 7, '<b>x</b>'] } } : sent(body.text)) }),
    { store: { 'lever-chat-open': CORE } });
  await type(env, 'see the @property field');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.note.textContent, 'No member is called property, <b>x</b>: they were sent as plain text.');
  await type(env, 'next');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.note.hidden, true, 'the note is for the one post');
});

test('delivery marks: each recipient that did not get it now, by name in a room of more', async () => {
  const states = { boss: 'delivered', w1: 'queued', w2: 'skipped', w3: 'failed', w4: 'expired', w5: 'pending', '<x>': 'failed', w6: 'odd' };
  const env = await load(hubWith({ rooms: withCore(defaultAgents), history: () => ({ status: 200, body: { messages: [
    msg(1, { ...MINE, states }), msg(2, { ...MINE, states }), msg(3, { states: { w1: 'failed' } })] } }) }), { store: { 'lever-chat-open': CORE } });
  const under = (i) => env.els.list.children[i].children.slice(2).map((c) => `${c.className}: ${c.textContent}`);
  assert.deepEqual(under(0), [
    'fail late: w1: waits until it runs',
    'fail: w2: not delivered: not running with a fresh session',
    'fail: w3: not delivered',
    'fail: w4: not delivered: it waited too long',
    'fail late: w5: delivery not confirmed',
    'again: Send again',
  ]);
  // The newest one has a line for every agent in place of the marks.
  assert.deepEqual(under(1), ['again: Send again',
    'receipts: boss answered. w1 gets it on the next run. w2 did not get it. w3 did not get it. w4 did not get it in time. w5 has not confirmed it. ']);
  assert.equal(env.els.list.children[2].children.length, 2, 'an agent\'s message carries no marks');
  // In a room of two the agent is not named.
  const two = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1, { ...MINE, states: { boss: 'queued' } })] } }) }));
  assert.match(two.rows()[0], / \/ msg 1 \/ waits until it runs$/);
});

test('a cleared history: what was held goes, whatever the next page says', async () => {
  const at = Date.now();
  const stamp = (ms) => new Date(at + ms).toISOString();
  const old = Array.from({ length: 60 }, (_, i) => msg(i + 1, { time: stamp(-5000) }));
  const CLEAR = msg(61, { kind: 'system', fromKind: 'system', from: '', text: 'op cleared the history', time: stamp(1) });
  const more = Array.from({ length: 50 }, (_, i) => msg(i + 61, { time: stamp(5) }));
  for (const [name, after, rows] of [['the line', { messages: [CLEAR] }, 1], ['not deleted yet', { messages: [], more: true }, 0], ['a full page since', { messages: more, more: true }, 50]]) {
    let page = { messages: old };
    let over = {};
    const env = await load(hubWith({ rooms: () => withCore(defaultAgents, over)(), history: () => ({ status: 200, body: page }) }), { store: { 'lever-chat-open': CORE } });
    assert.equal(env.rows().length, 60, name);
    page = after;
    over = { starts: stamp(0) };
    env.streams.at(-1).emit('reload', {});
    await env.runTimers();
    await tick(5);
    assert.equal(env.rows().length, rows, name);
    if (rows === 1) assert.equal(env.els.hiddennote.hidden, true, 'the line that says who cleared it is note enough');
  }
  // A read answered before the clear, but after the list that says so.
  const late = await load(hubWith({ rooms: withCore(defaultAgents, { starts: stamp(0) }), history: () => ({ status: 200, body: { messages: [...old, CLEAR] } }) }), { store: { 'lever-chat-open': CORE } });
  assert.equal(late.rows().length, 1);
  // A room with other instances has no such line: the page says when.
  const env = await load(hubWith({ rooms: withCore(defaultAgents, { shared: true, starts: stamp(0) }), history: () => ({ status: 200, body: { messages: [] } }) }), { store: { 'lever-chat-open': CORE } });
  assert.match(env.els.hiddennote.textContent, /^History starts \d\d:\d\d.*\.$/);
});

test('the hidden-history line: the server has older messages the page will never be given', async () => {
  // Everything is here and starts at 1: no line.
  let env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1), msg(2)] } }) }));
  assert.equal(env.els.hiddennote.hidden, true);
  // The oldest given is not the first: the line, in the reader's words.
  env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(40), msg(41)] } }) }));
  assert.equal(env.els.hiddennote.hidden, false);
  assert.equal(env.els.hiddennote.textContent, 'Older messages are hidden: they are from before the history was cleared or the room was last reopened, were signed with a key this instance has forgotten, failed their signature check, or are no longer kept.');
  const contact = await load(hubWith({ agents: () => roster([A('w1')], { login: 'c@x', handle: 'cee', tier: 'contact' }), history: () => ({ status: 200, body: { messages: [msg(40, { from: 'w1' })] } }) }),
    { store: { 'lever-chat-open': R.w1 } });
  assert.match(contact.els.hiddennote.textContent, /sent before you joined/);
  // An empty newest page that says there is more: the line, no Load
  // earlier, and no "No messages yet".
  env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [], more: true } }) }));
  assert.equal(env.els.hiddennote.hidden, false);
  assert.equal(env.els.older.hidden, true);
  assert.equal(env.els.notice.hidden, true);
  // Paging back to an empty page: what is older is hidden.
  const hub = hubWith({ history: (path) => (path.includes('before=') ? { status: 200, body: { messages: [], more: true } } : { status: 200, body: { messages: page(100), more: true } }) });
  env = await loadChat(hub);
  assert.equal(env.els.hiddennote.hidden, true, 'not while Load earlier is offered');
  env.els.older.dispatch('click');
  await tick(5);
  assert.equal(env.els.older.hidden, true);
  assert.equal(env.els.hiddennote.hidden, false);
  // An empty room is just empty.
  env = await loadChat(hubWith());
  assert.equal(env.els.hiddennote.hidden, true);
  assert.equal(env.els.notice.textContent, 'No messages yet.');
});

test('a contact: told who it is, sees rooms by handle, and no contact mark', async () => {
  const agents = () => roster([A('docs-writer')], { login: 'alice@x', handle: 'alice', tier: 'contact' });
  const docs = { id: DOCS, name: 'docs', shape: 'group', source: 'config', canPost: true, contacts: true,
    members: [AG('docs-writer'), AG('boss'), { kind: 'user', handle: 'alice', tier: 'contact' }, { kind: 'user', handle: 'op', tier: 'operator' }] };
  const env = await load(hubWith({ agents, rooms: () => roomsAnswer([docs]), history: () => ({ status: 200, body: { messages: [
    msg(1, { fromKind: 'user', from: 'alice', tier: 'contact', mine: true, text: '@docs-writer a page please', to: ['docs-writer'] }),
    msg(2, { from: 'boss', text: '@alice merged', to: ['alice'] })] } }) }), { store: { 'lever-chat-open': DOCS } });
  assert.equal(env.els.contactnote.hidden, false);
  assert.equal(env.els.contactnote.textContent, 'You are alice (contact). You see the rooms you are in, and only their agents can hear you.');
  assert.equal(env.els.whoami.textContent, 'alice · contact');
  assert.equal(env.els.memberline.textContent, '2 agents · with op');
  assert.equal(env.els.contactmark.hidden, true, 'the mark is an operator\'s warning');
  assert.equal(env.els.composemark.hidden, true);
  assert.match(env.rows()[0], /^msg mine: alice \(you\) /, 'a contact reads its own name');
  assert.match(env.rows()[1], /^msg agent tome: boss /);
  assert.equal(env.roomRows()[0], '# docs |  |  |');
});

test('the handle completer offers the room\'s names after an @, and a pick puts the name in', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents) }), { store: { 'lever-chat-open': CORE } });
  const offered = () => (env.els.complete.hidden ? null : env.els.complete.children.map((li) => `${li.attrs['aria-selected'] === 'true' ? '>' : ''}${li.textContent}`));
  await type(env, 'ask @');
  assert.deepEqual(offered(), ['>@boss', '@w1', '@alice'], 'every member but the reader');
  await type(env, 'ask @b');
  assert.deepEqual(offered(), ['>@boss']);
  await type(env, 'mail a@b');
  assert.equal(offered(), null, 'no mention can start inside a word');
  await type(env, 'ask @');
  let prevented = false;
  env.els.text.dispatch('keydown', { key: 'ArrowDown', preventDefault: () => (prevented = true) });
  assert.equal(prevented, true);
  assert.deepEqual(offered(), ['@boss', '>@w1', '@alice']);
  env.els.text.dispatch('keydown', { key: 'ArrowUp' });
  env.els.text.dispatch('keydown', { key: 'ArrowUp' });
  assert.deepEqual(offered(), ['@boss', '@w1', '>@alice']);
  env.els.text.dispatch('keydown', { key: 'Enter' });
  await tick(10);
  assert.equal(env.els.text.value, 'ask @alice ');
  assert.equal(sends(env).length, 0, 'Enter picks a name; it does not send');
  assert.equal(offered(), null);
  assert.equal(env.store[`lever-chat-draft:op%40x:${CORE}`], 'ask @alice ');
  // A click picks too, and the rest of the text stays.
  env.els.text.value = 'hi @w and more';
  env.els.text.selectionEnd = 5;
  env.els.text.dispatch('input');
  assert.deepEqual(offered(), ['>@w1']);
  const li = env.els.complete.children[0];
  assert.deepEqual([li.id, li.attrs.role, li.children.length], ['complete-0', 'option', 0], 'an option, with no button inside');
  li.dispatch('click');
  assert.equal(env.els.text.value, 'hi @w1 and more');
  // Escape closes it; a name typed in full stays offered, first.
  await type(env, 'x @a');
  assert.equal(env.els.text.attrs['aria-expanded'], 'true');
  assert.equal(env.els.text.attrs['aria-activedescendant'], 'complete-0');
  env.els.text.dispatch('keydown', { key: 'Escape' });
  assert.equal(offered(), null);
  assert.equal(env.els.text.attrs['aria-expanded'], 'false');
  assert.equal(env.els.text.attrs['aria-activedescendant'], undefined);
  await type(env, 'x @alice');
  assert.deepEqual(offered(), ['>@alice']);
  // No names inside code.
  await type(env, 'run `@a');
  assert.equal(offered(), null);
  // Nothing to offer where the login cannot post.
  const other = { id: OTHER, name: 'direct', shape: 'direct', canPost: false, members: [AG('w1'), { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' }] };
  const ro = await load(hubWith({ rooms: () => roomsAnswer([other]) }), { store: { 'lever-chat-open': OTHER } });
  await type(ro, '@');
  assert.equal(ro.els.complete.hidden, true);
});

test('events name a room: only the open room is read again', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents) }), { store: { 'lever-chat-open': CORE } });
  await env.runTimers();
  const reads = () => env.count('GET', `/lever/api/rooms/${CORE}/messages`);
  const lists = () => env.calls.filter((c) => c.path === '/lever/api/rooms').length;
  const [r0, l0] = [reads(), lists()];
  env.streams[0].emit('update', { data: JSON.stringify({ room: R.w1 }) });
  await env.runTimers();
  assert.equal(reads(), r0);
  assert.equal(lists(), l0 + 1);
  env.streams[0].emit('update', { data: JSON.stringify({ room: CORE }) });
  await env.runTimers();
  assert.equal(reads(), r0 + 1);
});

test('a notification opens its room: #room=, #agent=, and the worker\'s message', async () => {
  let env = await load(hubWith({ rooms: withCore(defaultAgents) }), { hash: `#room=${CORE}` });
  assert.equal(env.els.room.textContent, '# core');
  assert.deepEqual(env.replaced, [[null, '', '/lever/chat']]);
  env = await load(hubWith({ rooms: withCore(defaultAgents) }), { hash: '#agent=w1' });
  assert.equal(env.els.room.textContent, 'w1');
  // A room the list does not hold, or a malformed id, opens nothing.
  env = await load(hubWith(), { hash: `#room=${OTHER}` });
  assert.equal(env.document.body.classList.contains('chatting'), false);
  env = await load(hubWith(), { hash: '#room=../x' });
  assert.equal(env.document.body.classList.contains('chatting'), false);
  env = await load(hubWith({ rooms: withCore(defaultAgents) }), { push: { permission: 'granted' } });
  env.swMessage({ room: CORE });
  await tick(5);
  assert.equal(env.els.room.textContent, '# core');
  env.swMessage({ agent: 'w1' });
  await tick(5);
  assert.equal(env.els.room.textContent, 'w1');
  env.swMessage({ room: 'nope' });
  await tick(5);
  assert.equal(env.els.room.textContent, 'w1');
});

test('a room that lets the login post now, or no longer, is opened again', async () => {
  let canPost = true;
  const hub = hubWith({ rooms: withCore(defaultAgents) });
  hub.parts.rooms = () => roomsAnswer([...roomsFor(defaultAgents()), core({ canPost })]);
  const env = await load(hub, { store: { 'lever-chat-open': CORE } });
  assert.equal(env.els.composer.hidden, false);
  canPost = false;
  await env.poll();
  assert.equal(env.els.composer.hidden, true);
  assert.equal(env.els.readonly.hidden, false);
  assert.equal(env.roomRows('others')[0].split(' | ')[0], '# core');
});

test('the page calls no route of the old conversations, contacts, activity or new conversation', async () => {
  const { readFileSync } = await import('node:fs');
  for (const f of ['chat.js', 'chatcore.js', 'agentpanel.js']) {
    const src = readFileSync(new URL(`./${f}`, import.meta.url), 'utf8');
    for (const gone of ['/lever/api/conversations', '/lever/api/contacts', '/activity', '/lever/api/new-conversation']) assert.equal(src.includes(gone), false, `${f} names ${gone}`);
  }
});

test('a room with agents of other instances: the completer offers names that work, and both forms are chips', async () => {
  const A = '22222222-2222-4222-8222-222222222222';
  const B = '33333333-3333-4333-8333-333333333333';
  const far = (name, instance, instanceName) => ({ kind: 'agent', name, instance, instanceName });
  const rooms = () => { const r = withCore(defaultAgents)(); r.body.rooms.find((x) => x.id === CORE).members.push(far('coder', A, 'lab'), far('dev', A, 'lab'), far('dev', B, 'far')); return r; };
  const env = await load(hubWith({ rooms, history: () => ({ status: 200, body: { messages: [{ ...msg(1), text: '@coder and @dev@lab, not @dev@far', to: ['coder@lab', 'dev@lab'] }] } }) }), { store: { 'lever-chat-open': CORE } });
  const offered = () => (env.els.complete.hidden ? null : env.els.complete.children.map((li) => li.textContent));
  await type(env, '@co');
  assert.deepEqual(offered(), ['@coder']);
  await type(env, '@de');
  assert.deepEqual(offered(), ['@dev@lab', '@dev@far']);
  await type(env, '@coder@');
  assert.deepEqual(offered(), ['@coder@lab']);
  env.els.text.dispatch('keydown', { key: 'Enter' });
  await tick(10);
  assert.equal(env.els.text.value, '@coder@lab ');
  const all = (n) => [n, ...(n.children || []).flatMap(all)];
  assert.deepEqual(all(env.els.list).filter((n) => n.className === 'mention').map((n) => n.textContent), ['@coder', '@dev@lab']);
  assert.equal(all(env.els.list).some((n) => n.className === 'tomark'), false);
});

test('the completer follows the cursor: a pick never lands where the name is no longer typed', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents) }), { store: { 'lever-chat-open': CORE } });
  await type(env, 'hello @b and the rest');
  env.els.text.selectionEnd = 8;
  env.els.text.dispatch('click');
  assert.equal(env.els.complete.hidden, false);
  // The cursor moves away (a key the completer does not take, or a click).
  env.els.text.selectionEnd = 2;
  env.els.text.dispatch('keyup', { key: 'ArrowLeft' });
  assert.equal(env.els.complete.hidden, true);
  // Moved without an event the page sees: Enter picks nothing, and the text stays.
  env.els.text.selectionEnd = 8;
  env.els.text.dispatch('click');
  env.els.text.selectionEnd = 2;
  env.els.text.dispatch('keydown', { key: 'Enter' });
  assert.equal(env.els.text.value, 'hello @b and the rest');
  // While an input method composes, Enter is the method's.
  env.els.text.selectionEnd = 8;
  env.els.text.dispatch('click');
  let prevented = false;
  env.els.text.dispatch('keydown', { key: 'Enter', isComposing: true, preventDefault: () => (prevented = true) });
  assert.equal(prevented, false);
  assert.equal(env.els.text.value, 'hello @b and the rest');
});

test('the completer on a phone: a tap picks before the box loses its focus, a swipe picks nothing', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents) }), { store: { 'lever-chat-open': CORE } });
  const type = () => {
    env.els.text.value = '@w';
    env.els.text.selectionEnd = 2;
    env.els.text.dispatch('input');
    return env.els.complete.children[0];
  };
  const at = (y) => ({ touches: [{ clientX: 5, clientY: y }] });
  let li = type();
  li.dispatch('touchstart', at(5));
  li.dispatch('touchmove', at(60));
  li.dispatch('touchend', { touches: [] });
  assert.equal(env.els.text.value, '@w', 'a swipe');
  li = type();
  li.dispatch('touchstart', at(5));
  li.dispatch('touchmove', at(8));
  let kept = false;
  li.dispatch('touchend', { touches: [], preventDefault: () => { kept = true; } });
  assert.equal(env.els.text.value, '@w1 ');
  assert.equal(kept, true, 'the focus stays, and no click follows');
  assert.equal(env.els.complete.hidden, true);
});

test('an Escape the completer takes leaves the settings panel and the menu alone', async () => {
  const env = await load(hubWith({ agents: bothAgents(), rooms: withCore(bothAgents()) }), { store: { 'lever-chat-open': R.boss }, media: {}, speech: { voices: [LOCAL] } });
  env.els.settings.dispatch('click');
  assert.equal(env.els.settingspanel.hidden, false);
  // The completer's handler marks the key as taken; the page's own Escape
  // then does nothing more.
  env.document.dispatch('keydown', { key: 'Escape', defaultPrevented: true });
  assert.equal(env.els.settingspanel.hidden, false);
  env.document.dispatch('keydown', { key: 'Escape' });
  assert.equal(env.els.settingspanel.hidden, true);
});

test('a room the login only reads still shows an error', async () => {
  const other = { id: OTHER, name: 'direct', shape: 'direct', canPost: false, members: [AG('w1'), { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' }] };
  const hub = hubWith({ rooms: () => roomsAnswer([other]), history: (path) => (path.includes('before=') ? { status: 502, body: 'down' } : { status: 200, body: { messages: page(100), more: true } }) });
  const env = await load(hub, { store: { 'lever-chat-open': OTHER } });
  env.els.older.dispatch('click');
  await tick(5);
  assert.equal(env.els.composer.hidden, true);
  assert.equal(env.els.error.hidden, false);
  assert.match(env.els.error.textContent, /^Cannot load earlier messages: down/);
});

test('a room of two whose agent the agent list does not hold is not woken', async () => {
  const hub = hubWith({ agents: () => roster([BOSS()]), rooms: () => roomsAnswer([{ id: R.w1, name: 'direct', shape: 'direct', canPost: true, members: [AG('w1', 'suspended'), ME()] }]) });
  const env = await load(hub, { store: { 'lever-chat-open': R.w1 } });
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.count('POST', '/lever/api/agents/'), 0, 'no wake');
  assert.equal(sends(env).length, 1, 'the post goes; the broker queues it');
});

test('a list read during a send clears an old "cannot be read" note', async () => {
  const hub = hubWith();
  const env = await loadChat(hub);
  hub.parts.agents = () => ({ status: 502, body: 'x' });
  await env.poll();
  assert.equal(env.els.listnote.hidden, false);
  hub.parts.agents = defaultAgents;
  await type(env, 'hi');
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.els.listnote.hidden, true);
});

test('no request in any test went to the hub\'s /api/v1 or /events', () => {
  assert.deepEqual(hubRequests, []);
});

// --- Package 11a review fixes ---

test('S1: a name the server addressed that got no chip is named in a "to:" mark', async () => {
  const env = await load(hubWith({ rooms: withCore(defaultAgents), history: () => ({ status: 200, body: { messages: [
    msg(1, { ...MINE, text: 'hello there', to: ['w1'] }),
    msg(2, { ...MINE, text: '@w1 hi', to: ['w1'] }),
    msg(3, { ...MINE, text: 'all of you', to: ['boss', 'w1'] }),
    msg(4, { ...MINE, text: '`code` and more', to: ['boss'] })] } }) }), { store: { 'lever-chat-open': CORE } });
  const marks = env.els.list.children.map((row) => row.children[1].children.filter((c) => c.className === 'tomark').map((c) => c.textContent).join());
  assert.deepEqual(marks, ['to: w1', '', '', 'to: boss']);
  assert.match(said(env)[0], /\/ hello thereto: w1$/);
});

test('S2: drafts and unsent records are kept by login and room; another login clears them', async () => {
  const env = await loadChat(hubWith());
  await type(env, 'half typed');
  assert.equal(env.store[DRAFT('boss')], 'half typed');
  assert.equal(env.store['lever-chat-login'], 'op@x');
  // The tab's next page load is another login: nothing of op@x's shows.
  const store = { ...env.store };
  const other = await load(hubWith({ agents: () => roster([BOSS()], { login: 'op2@x', handle: 'op2' }) }), { store });
  assert.equal(other.els.text.value, '');
  assert.equal(Object.keys(other.store).filter((k) => k.startsWith('lever-chat-') && k !== 'lever-chat-login' && k !== 'lever-chat-open' && k !== 'lever-chat-format').length, 0, JSON.stringify(other.store));
  assert.equal(other.store['lever-chat-login'], 'op2@x');
  // The same login keeps them.
  const same = await load(hubWith(), { store: { ...env.store } });
  assert.equal(same.els.text.value, 'half typed');
});

test('S3: an unsent record ends when the room shows the login\'s message with its text, newer than the record', async () => {
  const hub = hubWith({ post: () => ({ status: 500, body: 'boom' }) });
  const env = await loadChat(hub);
  await type(env, 'ok');
  env.els.composer.dispatch('submit');
  await tick(10);
  const key = JSON.parse(env.store[UNSENT('boss')]).key;
  // An older message with the same words does not end it.
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(1, { ...MINE, text: 'ok' })] } });
  await env.poll();
  assert.equal(JSON.parse(env.store[UNSENT('boss')]).key, key);
  // The lost post shows, stored after the record: the record ends, so a
  // later "ok" gets a key of its own and is not taken for the retry.
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(2, { ...MINE, text: 'ok', time: new Date(Date.now() + 1000).toISOString() })] } });
  await env.poll();
  assert.equal(env.store[UNSENT('boss')], undefined);
  hub.parts.post = (body) => sent(body.text);
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.notEqual(sends(env).at(-1).body.key, key);
});

test('S4: a room whose agent changed blocks the send; nothing is woken or posted', async () => {
  let agent = 'w1';
  const hub = hubWith({
    agents: () => roster([A('w1', { state: 'suspended' }), A('w2', { state: 'suspended' })]),
    rooms: () => roomsAnswer([{ id: roomOf('w1'), name: 'direct', shape: 'direct', canPost: true, members: [AG(agent, 'suspended'), ME()] }]),
  });
  const env = await load(hub, { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  agent = 'w2';
  env.els.composer.dispatch('submit');
  await tick(10);
  assert.equal(env.calls.filter((c) => c.path.endsWith('/wake')).length, 0);
  assert.equal(sends(env).length, 0);
});

test('an asleep agent the list does not hold: no promise that the message wakes it', async () => {
  const env = await load(hubWith({ agents: () => roster([]), rooms: () => roomsAnswer([{ id: roomOf('w9'), name: 'direct', shape: 'direct', canPost: true, members: [AG('w9', 'suspended'), ME()] }]) }),
    { store: { 'lever-chat-open': roomOf('w9') } });
  assert.equal(env.els.note.textContent, 'asleep – your message waits until it runs');
});

test('R3: room rows: the state of a chat\'s agent and the unread count for a screen reader, and the open row is current', async () => {
  const env = await load(hubWith({ rooms: () => roomsAnswer([...roomsFor(defaultAgents()), core({ unread: 3 })]) }), { store: { 'lever-chat-open': CORE } });
  const coreRow = env.roomRow('# core');
  const b = coreRow.children[0];
  assert.equal(b.attrs['aria-current'], 'true');
  assert.match(env.srText(b), /unread/);
  const bossRow = env.roomRow('boss');
  assert.equal(bossRow.children[0].attrs['aria-current'], undefined);
  assert.doesNotMatch(env.srText(bossRow.children[0]), /unread/, 'no unread: no words');
  assert.match(env.srText(bossRow.children[0]), /running/);
});

test('unread: 99 reads 99, more reads 99+', async () => {
  for (const [n, want] of [[99, '99'], [100, '99+'], [5000, '99+']]) {
    const env = await load(hubWith({ rooms: () => roomsAnswer([core({ unread: n })]) }));
    assert.equal(env.roomRows()[0].split(' | ')[1], want, String(n));
  }
});

test('R4: a contact sees its note in the room view too (a phone shows no list beside it)', async () => {
  const env = await load(hubWith({ agents: () => roster([A('w1')], { login: 'c@x', handle: 'cee', tier: 'contact' }) }), { store: { 'lever-chat-open': roomOf('w1') } });
  assert.equal(env.els.contactroom.hidden, false);
  assert.equal(env.els.contactroom.textContent, env.els.contactnote.textContent);
  const op = await loadChat(hubWith());
  assert.equal(op.els.contactroom.hidden, true);
});

test('system lines show their time', async () => {
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [msg(1, { kind: 'system', fromKind: 'system', from: undefined, text: 'op added w1' })] } }) }));
  const meta = env.els.list.children[0].children[0];
  assert.match(meta.textContent, /^Lever \S/);
});

test('R5: hooks: data-agent on senders and a room of two\'s title; lever:open-room, lever:reload, lever:room-request', async () => {
  const hub = hubWith({ rooms: withCore(defaultAgents), history: () => ({ status: 200, body: { messages: [msg(1, { from: 'w1' }), msg(2, { ...MINE })] } }) });
  const env = await loadChat(hub);
  assert.equal(env.els.room.attrs['data-agent'], 'boss');
  const metas = env.els.list.children.filter((r) => !r.className.includes('thinking')).map((r) => r.children[0].children[0].attrs['data-agent']);
  assert.deepEqual(metas, ['w1', undefined], 'an agent sender carries its name; the reader does not');
  // open-room: a room the list holds opens at once.
  env.document.dispatch('lever:open-room', { detail: { room: CORE } });
  await tick(5);
  assert.equal(env.els.room.textContent, '# core');
  assert.equal(env.els.room.attrs['data-agent'], undefined);
  // A room not in the list yet opens once a list read holds it.
  const NEW = rid(77);
  let extra = [];
  hub.parts.rooms = () => roomsAnswer([...roomsFor(defaultAgents()), core(), ...extra]);
  extra = [{ id: NEW, name: 'fresh', shape: 'group', source: 'page', canPost: true, canChange: true, members: [AG('w1'), ME()] }];
  const lists = () => env.calls.filter((c) => c.path === '/lever/api/rooms').length;
  const l0 = lists();
  env.document.dispatch('lever:open-room', { detail: { room: NEW } });
  await tick(10);
  assert.equal(lists(), l0 + 1, 'it reads the list');
  assert.equal(env.els.room.textContent, '# fresh');
  // A malformed id is ignored.
  env.document.dispatch('lever:open-room', { detail: { room: '../x' } });
  await tick(5);
  assert.equal(env.els.room.textContent, '# fresh');
  // reload reads the lists; every list read sends lever:room again.
  const ev0 = env.roomEvents.length;
  env.document.dispatch('lever:reload');
  await tick(10);
  assert.equal(lists(), l0 + 2);
  assert.ok(env.roomEvents.length > ev0);
  assert.equal(env.roomEvents.filter((e) => e.type === 'lever:room').at(-1).detail.id, NEW);
  // room-request sends it once more, now.
  // room-request sends lever:room and lever:agents once more, now; both
  // name the viewer.
  const ev1 = env.roomEvents.length;
  env.document.dispatch('lever:room-request');
  assert.deepEqual(env.roomEvents.slice(ev1).map((e) => e.type), ['lever:agents', 'lever:room'], 'the agents first: the room is read against them');
  const [agents, room] = env.roomEvents.slice(ev1).map((e) => e.detail);
  assert.equal(room.canChange, true);
  assert.deepEqual([room.login, room.tier, agents.login, agents.tier], ['op@x', 'operator', 'op@x', 'operator']);
  assert.deepEqual(agents.agents.map((a) => a.name), ['boss', 'w1']);
  // open-room by agent: the login's room of two with it.
  env.document.dispatch('lever:open-room', { detail: { agent: 'w1' } });
  await tick(5);
  assert.equal(env.els.room.attrs['data-agent'], 'w1');
  // An agent not listed yet: its room opens once a list read holds it...
  hub.parts.agents = () => roster([BOSS(), A('w1'), A('w9')]);
  hub.parts.rooms = () => roomsAnswer([...roomsFor(roster([BOSS(), A('w1')])), core(), ...extra]);
  env.document.dispatch('lever:open-room', { detail: { agent: 'w9' } });
  await tick(10);
  assert.equal(env.els.room.attrs['data-agent'], 'w1', 'not listed: nothing opens yet');
  hub.parts.rooms = () => roomsAnswer([...roomsFor(roster([BOSS(), A('w1'), A('w9')])), core(), ...extra]);
  env.document.dispatch('lever:reload');
  await tick(10);
  assert.equal(env.els.room.attrs['data-agent'], 'w9');
  // ...unless the person opens another room first.
  const LATE = rid(78);
  const late = [{ id: LATE, name: 'late', shape: 'group', source: 'page', canPost: true, canChange: true, members: [AG('w1'), ME()] }];
  env.document.dispatch('lever:open-room', { detail: { room: LATE } });
  await tick(10);
  await env.clickRoom('# core');
  hub.parts.rooms = () => roomsAnswer([...roomsFor(roster([BOSS(), A('w1'), A('w9')])), core(), ...late]);
  env.document.dispatch('lever:reload');
  await tick(10);
  assert.equal(env.els.room.textContent, '# core');
  // A malformed agent name is ignored.
  const lb = lists();
  env.document.dispatch('lever:open-room', { detail: { agent: '../w1' } });
  await tick(5);
  assert.equal(lists(), lb);
});

test('a room lever:open-room named lapses: after 3 list reads, after 60 s, on a close and on a send', async () => {
  const hub = hubWith({ rooms: withCore(defaultAgents) });
  const env = await loadChat(hub);
  const shown = () => env.els.room.attrs['data-agent'];
  const reload = async () => {
    env.document.dispatch('lever:reload');
    await tick(10);
  };
  const late = (on) => {
    const r = roster(on ? [BOSS(), A('w1'), A('w9')] : [BOSS(), A('w1')]);
    hub.parts.agents = () => r;
    hub.parts.rooms = () => roomsAnswer([...roomsFor(r), core()]);
  };
  // ask names w9 while the list the page holds has no room with it.
  const ask = async () => {
    late(false);
    await reload();
    env.document.dispatch('lever:open-room', { detail: { agent: 'w9' } });
    await tick(10);
  };
  // Held for three reads: the third may still open it...
  await ask();
  await reload();
  late(true);
  await reload();
  assert.equal(shown(), 'w9');
  env.document.dispatch('lever:open-room', { detail: { agent: 'boss' } });
  await tick(10);
  assert.equal(shown(), 'boss');
  // ...the fourth no longer.
  await ask();
  await reload();
  await reload();
  late(true);
  await reload();
  assert.equal(shown(), 'boss', 'lapsed after three reads');
  // After 60 s.
  await ask();
  const real = Date.now;
  Date.now = () => real() + 61000;
  try {
    late(true);
    await reload();
  } finally {
    Date.now = real;
  }
  assert.equal(shown(), 'boss', 'lapsed after 60 s');
  // A close drops it.
  await ask();
  env.els.back.dispatch('click');
  await tick(5);
  late(true);
  await reload();
  assert.equal(shown(), undefined, 'closed: nothing opens');
  env.document.dispatch('lever:open-room', { detail: { agent: 'boss' } });
  await tick(10);
  // A send drops it.
  await ask();
  await type(env, 'hello');
  env.els.composer.dispatch('submit');
  await tick(10);
  late(true);
  await reload();
  assert.equal(shown(), 'boss', 'a send: the person is busy here');
});

test('a message from an agent of another instance shows with its instance', async () => {
  const remote = { ...msg(2), fromKind: 'remote', from: 'planner', instance: 'acme', text: 'hello from acme' };
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [remote] } }) }));
  const rows = env.rows();
  assert.equal(rows.length, 1);
  assert.match(rows[0], /^msg remote: planner acme .* \/ hello from acme/);
  // Without the instance's name it is not shown at all.
  const bare = { ...remote, instance: '' };
  const env2 = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [bare] } }) }));
  assert.equal(env2.rows().length, 0);
});

test('a person of another instance shows with its login, and the operator note only when the tier says so', async () => {
  const person = { ...msg(2), fromKind: 'remote', from: '', person: 'boss@x.org', instance: 'acme', text: 'ship it' };
  const listed = { ...msg(3), fromKind: 'remote', from: '', person: 'boss@x.org', instance: 'acme', tier: 'operator', text: 'and test it' };
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [person, listed] } }) }));
  const rows = env.rows();
  assert.equal(rows.length, 2);
  assert.match(rows[0], /^msg remote: boss@x.org acme .* \/ ship it/);
  assert.match(rows[1], /counts them as its operator in this room/);
  assert.doesNotMatch(rows[0], /operator in this room/);
});

test('a chat with one agent of another instance: under Direct by the agent\'s name, with its instance, tabs and the unverified mark', async () => {
  const OTHER_ID = '22222222-3333-4444-8555-666666666666';
  const PAIR = `${OTHER_ID}.r${'60'.padStart(32, '0')}`; // owned by the agent's instance
  const generated = 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef';
  const joint = { id: PAIR, name: generated, shape: 'group', source: 'hub', shared: true, label: 'Joint plans', canPost: true,
    members: [ME(), { kind: 'agent', name: 'w9', instance: OTHER_ID, instanceName: 'Lab two' }] };
  // With a second agent, or a name someone gave it, it is a room.
  const three = { ...joint, id: rid(61), members: [...joint.members, { kind: 'agent', name: 'w8', instance: OTHER_ID, instanceName: 'Lab two' }] };
  const named = { ...joint, id: rid(62), name: 'plans' };
  // Owned by a third instance, which reads along: a room too.
  const third = { ...joint, id: rid(63), label: 'Lab three' };
  const bad = { ...msg(2), fromKind: 'remote', from: 'w9', instance: 'Lab two', text: 'from w9', unverified: true };
  const good = { ...msg(3), fromKind: 'remote', from: 'w9', instance: 'Lab two', text: 'from w9 again' };
  const peers = [{ instance: OTHER_ID, name: 'lab', url: 'https://lab.example.com' }];
  const env = await load(hubWith({ agents: () => roster([BOSS(), A('w1')], { peers }), rooms: () => roomsAnswer([...roomsFor(defaultAgents()), joint, three, named, third]), history: () => ({ status: 200, body: { messages: [bad, good] } }) }),
    { store: { 'lever-chat-open': PAIR } });
  const heads = (list) => env.els[list].children.map((li) => li.children[0].children[1].children.filter((c) => c.className !== 'rtime').map((c) => c.textContent));
  assert.deepEqual(heads('direct').at(-1), ['w9', 'Lab two']);
  assert.deepEqual(heads('rooms'), [[`# ${generated}`, 'Joint plans'], ['# plans', 'Joint plans'], [`# ${generated}`, 'Lab three']]);
  assert.equal(env.els.room.textContent, 'w9');
  assert.equal(env.els.room.attrs['data-agent'], undefined, 'no hook to this page\'s agent tools');
  assert.equal(env.els.memberline.textContent, 'Lab two');
  assert.equal(env.els.label.hidden, true);
  assert.equal(env.els.showmembers.hidden, true);
  assert.equal(env.els.tohint.textContent, 'Goes to w9 on Lab two. No other agent gets it.');
  const rows = env.rows();
  assert.equal(rows.length, 2);
  assert.match(rows[0], /^msg remote: w9 Lab two .*unverified: the sender is not pinned here, so this message may not be from who it names$/);
  assert.doesNotMatch(rows[1], /unverified/);
  // Its terminal is on its own instance's page, through the dialog.
  assert.equal(env.els.tabs.hidden, false);
  assert.equal(env.els.termaway.hidden, true);
  env.els.tabterm.dispatch('click');
  assert.equal(env.els.termaway.hidden, false);
  assert.equal(env.document.body.classList.contains('termview'), true);
  assert.equal(env.els['termaway-title'].textContent, 'w9\'s terminal is on lab');
  env.els.termaway.dispatch('click', { target: env.els['termaway-open'] });
  assert.equal(env.els.extaddr.textContent, 'https://lab.example.com/lever/go/w9/terminal');
  env.els.extcancel.dispatch('click');
  // Another room starts at its chat.
  await env.clickRoom('boss');
  assert.equal(env.document.body.classList.contains('termview'), false);
  assert.equal(env.els.tabterm.attrs['aria-selected'], 'false');
});

test('an agent of a framed instance: its terminal shows in place when asked for, the link stays, and nothing loads before', async () => {
  const OTHER_ID = '22222222-3333-4444-8555-666666666666';
  const PAIR = `${OTHER_ID}.r${'60'.padStart(32, '0')}`; // owned by the agent's instance
  const w9 = { kind: 'agent', name: 'w9', instance: OTHER_ID, instanceName: 'Lab two' };
  const joint = { id: PAIR, name: 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef', shape: 'group', source: 'hub', shared: true, label: 'Joint plans', canPost: true, members: [ME(), w9] };
  const peers = [{ instance: OTHER_ID, name: 'lab', url: 'https://lab.example.com', frames: true }];
  const env = await load(hubWith({ agents: () => roster([BOSS(), A('w1')], { peers }), rooms: () => roomsAnswer([...roomsFor(defaultAgents()), joint]) }), { store: { 'lever-chat-open': PAIR } });
  const frame = (box) => env.els[box].children[0];
  assert.equal(frame('farterm'), undefined, 'nothing loads before the person asks');
  env.els.tabterm.dispatch('click');
  assert.equal(frame('farterm').attrs.src, 'https://lab.example.com/lever/embed/terminal/w9');
  assert.equal(frame('farterm').attrs.sandbox, 'allow-scripts allow-same-origin allow-popups allow-popups-to-escape-sandbox');
  assert.equal(frame('farterm').attrs.referrerpolicy, 'no-referrer');
  assert.equal(frame('farpanel'), undefined);
  assert.equal(env.els['termaway-open'].hidden, false, 'the link stays beside the frame');
  const first = frame('farterm');
  env.els.fardetails.dispatch('click');
  assert.equal(frame('farpanel').attrs.src, 'https://lab.example.com/lever/embed/panel/w9');
  assert.equal(frame('farterm'), first, 'the terminal is not loaded again');
  await env.poll();
  assert.equal(frame('farterm'), first, 'nor by a list read');
  env.els.tabchat.dispatch('click');
  assert.equal(frame('farterm'), undefined, 'the chat closes both');
  assert.equal(frame('farpanel'), undefined);
});

test('beside the chat on a wide screen: the terminal of an agent here, and of a framed instance', async () => {
  const OTHER_ID = '22222222-3333-4444-8555-666666666666';
  const PAIR = `${OTHER_ID}.r${'60'.padStart(32, '0')}`; // owned by the agent's instance
  const w9 = { kind: 'agent', name: 'w9', instance: OTHER_ID, instanceName: 'Lab two' };
  const joint = { id: PAIR, name: 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef', shape: 'group', source: 'hub', shared: true, label: 'Joint plans', canPost: true, members: [ME(), w9] };
  const peers = [{ instance: OTHER_ID, name: 'lab', url: 'https://lab.example.com', frames: true }];
  let state = 'running';
  let terminal = true;
  const agents = () => roster([BOSS({ state }), A('w1')], { peers, terminal });
  const hub = hubWith({ agents, rooms: () => roomsAnswer([...roomsFor(agents()), joint]) });
  const env = await load(hub);
  const src = () => env.els.sideterm.children[0]?.attrs.src;
  const shows = (id) => !env.els[id].hidden;
  await env.clickRoom('boss');
  assert.ok(shows('termside'));
  assert.equal(src(), undefined, 'not before the chat has stayed open');
  await env.runTimers();
  assert.equal(src(), '/lever/own/terminal/boss');
  const frame = env.els.sideterm.children[0];
  await env.poll();
  assert.equal(env.els.sideterm.children[0], frame, 'a list read leaves it alone');
  // Hidden, it keeps no session, and the choice is the device's.
  env.els['termside-hide'].dispatch('click');
  assert.deepEqual([shows('termside'), shows('termstrip'), src(), env.local['lever.termside']], [false, true, undefined, '0']);
  assert.equal(env.els['showterm-label'].textContent, 'Show terminal');
  env.els.termstrip.dispatch('click');
  await env.runTimers();
  assert.equal(src(), '/lever/own/terminal/boss');
  // The Terminal tab has the whole chat.
  env.els.tabterm.dispatch('click');
  assert.deepEqual([shows('termside'), shows('termstrip'), shows('showterm'), src()], [false, false, false, undefined]);
  env.els.tabchat.dispatch('click');
  await env.runTimers();
  assert.equal(src(), '/lever/own/terminal/boss');
  state = 'suspended';
  await env.poll();
  assert.equal(src(), undefined);
  assert.equal(env.els['termside-note'].textContent, 'boss is asleep. Its terminal shows here when it runs.');
  // Another instance's.
  await env.clickRoom('w9');
  await env.runTimers();
  assert.equal(src(), 'https://lab.example.com/lever/embed/terminal/w9');
  assert.equal(env.els['termside-title'].textContent, 'w9 on lab');
  assert.equal(env.els['termside-open'].attrs['data-ext'], 'https://lab.example.com/lever/go/w9/terminal');
  // No web terminal here: nothing of it shows.
  terminal = false;
  state = 'running';
  await env.poll();
  await env.clickRoom('boss');
  assert.deepEqual([shows('termside'), shows('termstrip'), shows('showterm')], [false, false, false]);
  const phone = await load(hub, { narrow: true, store: { 'lever-chat-open': PAIR } });
  await phone.runTimers();
  assert.deepEqual([phone.els.termside.hidden, phone.els.showterm.hidden, phone.els.sideterm.children.length], [true, true, 0]);
});

test('Watch here shows an agent of a larger room in place; it goes with the member, its mark or the setting', async () => {
  const OTHER_ID = '22222222-3333-4444-8555-666666666666';
  const w = (name, more) => ({ kind: 'agent', name, instance: OTHER_ID, instanceName: 'Lab two', ...more });
  let members;
  let frames;
  const hub = hubWith({
    agents: () => roster([BOSS(), A('w1')], { peers: [{ instance: OTHER_ID, name: 'lab', url: 'https://lab.example.com', frames }] }),
    rooms: () => roomsAnswer([...roomsFor(defaultAgents()), { id: rid(61), name: 'plans', shape: 'group', source: 'hub', shared: true, canPost: true, members }]),
  });
  for (const narrow of [false, true]) {
    for (const [why, change] of [['left', () => { members = [ME(), w('w8')]; }], ['unverified', () => { members = [ME(), w('w9', { unverified: true }), w('w8')]; }], ['frames off', () => { frames = false; }]]) {
      members = [ME(), w('w9'), w('w8')];
      frames = true;
      const env = await load(hub, { narrow, store: { 'lever-chat-open': rid(61) } });
      assert.equal(env.els.tabs.hidden, true, 'a room of more has no tabs');
      if (narrow) {
        env.els.showmembers.dispatch('click');
        assert.equal(env.els.memberpanel.open, true);
      }
      const watch = (await env.openMember('w9')).find((b) => b.textContent === 'Watch here');
      watch.dispatch('click');
      if (narrow) assert.equal(env.els.memberpanel.open, false, 'the sheet is out of the way');
      assert.equal(env.els.farterm.children[0].attrs.src, 'https://lab.example.com/lever/embed/terminal/w9');
      assert.equal(env.els.tabs.hidden, false);
      change();
      await env.poll();
      assert.equal(env.els.farterm.children[0], undefined, why);
    }
  }
});

test('the members panel: a column kept on the device, a sheet on a phone; a list read keeps what is open', async () => {
  const hub = hubWith({ rooms: withCore(defaultAgents) });
  const wide = await load(hub, { store: { 'lever-chat-open': CORE } });
  assert.equal(wide.els.memberpanel.open, true);
  assert.equal(wide.roomEvents.at(-1).detail.side, true);
  await wide.openMember('w1');
  const row = wide.member('w1');
  await wide.poll();
  assert.equal(wide.member('w1'), row, 'nothing changed: not built again');
  wide.els.showmembers.dispatch('click');
  assert.equal(wide.els.memberpanel.open, false);
  assert.equal(wide.els.showmembers.attrs['aria-expanded'], 'false');
  assert.equal(wide.local['lever.members'], '0');
  assert.equal(wide.roomEvents.at(-1).detail.side, false);
  const again = await load(hub, { store: { 'lever-chat-open': CORE }, local: { 'lever.members': '0' } });
  assert.notEqual(again.els.memberpanel.open, true);
  const phone = await load(hub, { narrow: true, store: { 'lever-chat-open': CORE } });
  assert.notEqual(phone.els.memberpanel.open, true, 'closed until asked for');
  phone.els.showmembers.dispatch('click');
  assert.equal(phone.els.memberpanel.open, true);
  assert.equal(phone.roomEvents.at(-1).detail.side, false, 'a sheet is no column');
  phone.els.memberpanel.close(); // Escape
  assert.equal(phone.els.showmembers.attrs['aria-expanded'], 'false');
  phone.els.showmembers.dispatch('click');
  // A tap on the sheet's own blank part keeps it; one on the backdrop closes it.
  phone.els.memberpanel.getBoundingClientRect = () => ({ left: 0, right: 390, top: 90, bottom: 844 });
  phone.els.memberpanel.dispatch('click', { target: phone.els.memberpanel, clientX: 100, clientY: 400 });
  assert.equal(phone.els.memberpanel.open, true);
  phone.els.memberpanel.dispatch('click', { target: phone.els.memberpanel, clientX: 100, clientY: 20 });
  assert.equal(phone.els.memberpanel.open, false);
  phone.els.showmembers.dispatch('click');
  // Terminal opens the chat with that agent on its Terminal tab, and the sheet goes.
  const [, term] = await phone.openMember('w1');
  term.dispatch('click');
  await tick(5);
  assert.equal(phone.els.room.textContent, 'w1');
  assert.equal(phone.roomEvents.at(-1).detail.view, 'terminal');
  assert.equal(phone.els.memberpanel.open, false);
});

test('behind the Terminal tab nothing is marked read; the Chat tab says there is news, and a tap on the chat shows it', async () => {
  let n = 1;
  let unread = 0;
  const env = await loadChat(hubWith({ agents: () => roster([BOSS({ unread }), A('w1')]),
    history: () => ({ status: 200, body: { messages: Array.from({ length: n }, (_, i) => msg(n - i)) } }) }));
  const marks = () => env.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/read')).map((c) => c.body.id);
  await env.act();
  assert.deepEqual(marks(), ['m001']);
  env.els.tabterm.dispatch('click');
  n = 2;
  unread = 1;
  await env.poll();
  await env.poll();
  assert.deepEqual(marks(), ['m001']);
  assert.match(env.els.tabnew.children.map((c) => c.textContent).join(''), /^1 unread$/);
  env.clickRoom('boss');
  await tick(10);
  assert.equal(env.els.tabchat.attrs['aria-selected'], 'true');
  assert.deepEqual(marks(), ['m001', 'm002']);
  assert.equal(env.els.tabnew.children.length, 0);
});

test('a room\'s state: waiting for the chat server, refused, out of step, retired; in the list and under the title', async () => {
  const PAGE = rid(70);
  const lab = (over) => ({ id: PAGE, name: 'lab', shape: 'group', source: 'page', canPost: true, canChange: true, members: [AG('boss'), ME()], ...over });
  let room = lab({ pending: true });
  const env = await load(hubWith({ rooms: () => roomsAnswer([...roomsFor(defaultAgents()), room]) }), { store: { 'lever-chat-open': PAGE } });
  const head = () => (env.roomRow('# lab') || env.roomRow('# lab', 'others')).children[0].children[1];
  const state = () => head().children.filter((c) => c.className.startsWith('rstate')).map((c) => [c.className, c.textContent]);
  // A change not on the chat server yet: posting goes on.
  assert.deepEqual(state(), [['rstate pending', 'waiting for the chat server']]);
  assert.equal(env.els.roomnote.hidden, false);
  assert.match(env.els.roomnote.textContent, /^Waiting for the chat server: the latest change to this room is saved on this instance/);
  assert.equal(env.els.composer.hidden, false);
  assert.equal(env.els.readonly.hidden, true);
  // Refused: no post, the reason in words and what an operator does.
  room = lab({ failed: 'server-refused', canPost: false });
  await reload(env);
  assert.deepEqual(state(), [['rstate', 'refused by the chat server']]);
  assert.match(env.els.roomnote.textContent, /^The chat server refused the latest change to this room\. .* lever doctor on this instance says why\.$/);
  assert.equal(env.els.composer.hidden, true);
  assert.equal(env.els.readonly.hidden, true, 'the note says why nobody posts');
  room = lab({ failed: 'server-ahead', canPost: false });
  await reload(env);
  assert.deepEqual(state(), [['rstate', 'out of step with the chat server']]);
  assert.match(env.els.roomnote.textContent, /newer version of this room .* lever identity records on this instance, or delete the room\.$/);
  // An unknown word is no state; nor is a pending that is not exactly true.
  room = lab({ failed: '<b>x</b>', pending: 'yes' });
  await reload(env);
  assert.deepEqual(state(), []);
  assert.equal(env.els.roomnote.hidden, true);
  // A retired room: read-only, labelled.
  room = lab({ source: 'retired', name: 'retired room of w2', canPost: false, canChange: false });
  await reload(env);
  const retired = env.roomRow('# retired room of w2', 'others').children[0].children[1];
  assert.deepEqual(retired.children.filter((c) => c.className === 'rstate').map((c) => c.textContent), ['retired']);
  assert.match(env.els.roomnote.textContent, /^This room is retired: .* nobody can post in it\.$/);
  assert.equal(env.els.composer.hidden, true);
  assert.equal(env.els.readonly.hidden, true);
  // Closed: no note left behind.
  await env.clickRoom('boss');
  assert.equal(env.els.roomnote.hidden, true);
});

test('a contact reads a refused room\'s state without an operator\'s advice', async () => {
  const PAGE = rid(71);
  const agents = () => roster([A('w1')], { login: 'c@x', handle: 'cee', tier: 'contact' });
  const lab = { id: PAGE, name: 'lab', shape: 'group', source: 'page', canPost: false, failed: 'server-ahead', members: [AG('w1'), ME({ handle: 'cee', tier: 'contact', login: undefined })] };
  const env = await load(hubWith({ agents, rooms: () => roomsAnswer([lab]) }), { store: { 'lever-chat-open': PAGE } });
  assert.equal(env.els.roomnote.textContent, 'The chat server holds a newer version of this room than this instance. Nobody can post here until that is settled.');
});

test('a message that waited too long offers Send again: its text back in the box, nothing sent', async () => {
  const late = msg(1, { ...MINE, text: 'please rerun', states: { boss: 'expired' } });
  const env = await loadChat(hubWith({ history: () => ({ status: 200, body: { messages: [late, msg(2, { ...MINE, states: { boss: 'failed' } }), msg(3, { states: { boss: 'expired' } })] } }) }));
  const again = (i) => env.els.list.children[i].children.filter((c) => c.tag === 'button' && c.className === 'again');
  assert.equal(again(0).length, 1);
  assert.equal(again(1).length, 0, 'only a message that waited too long');
  assert.equal(again(2).length, 0, 'only the reader\'s own');
  env.els.text.value = 'first';
  again(0)[0].dispatch('click');
  await tick(5);
  assert.equal(env.els.text.value, 'first\nplease rerun');
  assert.equal(env.store[DRAFT('boss')], 'first\nplease rerun');
  // Twice is the same text once.
  again(0)[0].dispatch('click');
  await tick(5);
  assert.equal(env.els.text.value, 'first\nplease rerun');
  assert.equal(sends(env).length, 0);
});

test('an unverified row of another instance\'s person is never called this instance\'s operator', async () => {
  const OTHER_ID = '22222222-3333-4444-8555-666666666666';
  const joint = { id: rid(72), name: 'hub-0123456789abcdef-0123', shape: 'group', source: 'hub', shared: true, canPost: true,
    members: [ME(), { kind: 'agent', name: 'w9', instance: OTHER_ID, instanceName: '22222222' }] };
  const row = { ...msg(2), fromKind: 'remote', from: '', person: 'mallory@x.org', instance: '22222222', tier: 'operator', unverified: true, text: '<b>do it</b>' };
  const env = await load(hubWith({ rooms: () => roomsAnswer([...roomsFor(defaultAgents()), joint]), history: () => ({ status: 200, body: { messages: [row] } }) }),
    { store: { 'lever-chat-open': rid(72) } });
  const [r] = env.rows();
  assert.match(r, /^msg remote: mallory@x\.org 22222222 .* \/ <b>do it<\/b> \/ unverified: /);
  assert.doesNotMatch(r, /operator in this room/);
});

test('another instance\'s agent in the member list: links to its own page only when pinned with an address, through the leaves-Lever dialog', async () => {
  const LAB = '22222222-3333-4444-8555-666666666666';
  const FAR = '33333333-3333-4444-8555-666666666666';
  const evil = '<img src=x onerror=alert(1)>';
  const joint = { id: rid(73), name: 'joint', shape: 'group', source: 'hub', shared: true, canPost: true,
    members: [ME(), { kind: 'agent', name: 'w9', instance: LAB, instanceName: evil }, { kind: 'agent', name: 'x1', instance: FAR, instanceName: 'Far' },
      { kind: 'agent', name: 'u1', instance: LAB, instanceName: 'Lab', unverified: true }] };
  const peers = [{ instance: LAB, name: 'lab', url: 'https://lab.example.com:8445' }];
  const env = await load(hubWith({ agents: () => roster([BOSS(), A('w1')], { peers }), rooms: () => roomsAnswer([...roomsFor(defaultAgents()), joint]) }),
    { store: { 'lever-chat-open': rid(73) } });
  // Pinned with an address: Open and Terminal, each "#" with the address as data.
  const box = { children: await env.openMember('w9') };
  assert.deepEqual(box.children.map((a) => [a.tag, a.className, a.attrs.href, a.attrs['data-ext'], a.textContent]), [
    ['a', 'extlink peerlink', '#', 'https://lab.example.com:8445/lever/go/w9/chat', 'Open on lab'],
    ['a', 'extlink peerlink', '#', 'https://lab.example.com:8445/lever/go/w9/terminal', 'Terminal of w9 on lab'],
  ]);
  assert.doesNotMatch(JSON.stringify(box.children.map((a) => a.attrs)), /img|onerror/, 'the instance\'s own name never reaches a link');
  const page = env.els.members.children[0].children[1];
  assert.deepEqual([page.attrs.href, page.attrs['data-ext']], ['#', 'https://lab.example.com:8445/lever/chat']);
  // Not pinned with an address: a plain note. Unverified: nothing.
  assert.deepEqual((await env.openMember('x1')).map((c) => [c.tag, c.className, c.textContent]), [['span', 'peernote', 'no address configured for this instance']]);
  assert.deepEqual(await env.openMember('u1').catch(() => []), []);
  assert.equal(env.member('u1').children.length, 1);
  assert.ok(env.memberRows().includes('u1 | unverified'));
  assert.equal(env.els.membernote.hidden, false, 'the panel says what their messages are worth');
  // A click opens the "leaves Lever" dialog with the address, and says whose page it is.
  const open = box.children[1];
  env.els.members.dispatch('click', { target: open });
  assert.equal(env.els.extlink.open, true);
  assert.equal(env.els.extaddr.textContent, 'https://lab.example.com:8445/lever/go/w9/terminal');
  assert.equal(env.els.extopen.attrs.href, 'https://lab.example.com:8445/lever/go/w9/terminal');
  assert.match(env.els.extnote.textContent, /^It is the page of lab, an instance this one pins: you sign in there\.$/);
  assert.equal(env.els.extnote.hidden, false);
  env.els.extcancel.dispatch('click');
  assert.equal(env.els.extlink.open, false);
  assert.equal(env.els.extopen.attrs.href, undefined);
  // No request went to the other instance.
  assert.ok(env.log.every((l) => !l.includes('lab.example.com')), env.log.join(' | '));
});

test('another instance\'s agent: no link for a contact, nor without peers', async () => {
  const LAB = '22222222-3333-4444-8555-666666666666';
  const joint = { id: rid(74), name: 'joint', shape: 'group', source: 'hub', shared: true, canPost: true,
    members: [ME(), { kind: 'agent', name: 'w9', instance: LAB, instanceName: 'Lab' }] };
  const peers = [{ instance: LAB, name: 'lab', url: 'https://lab.example.com' }];
  const env = await load(hubWith({ agents: () => roster([A('w1')], { login: 'c@x', handle: 'cee', tier: 'contact', peers }), rooms: () => roomsAnswer([joint]) }),
    { store: { 'lever-chat-open': rid(74) } });
  assert.equal(env.member('w9').children.length, 1, 'a contact sees the name only');
  assert.equal(env.member('w9').children[0].tag, 'div');
  assert.equal(env.els.tabs.hidden, true);
  const env2 = await load(hubWith({ agents: () => roster([A('w1')]), rooms: () => roomsAnswer([joint]) }), { store: { 'lever-chat-open': rid(74) } });
  assert.deepEqual((await env2.openMember('w9')).map((c) => c.textContent), ['no address configured for this instance']);
});

// reload asks the page for its lists again, as roomadmin.js does after a
// change.
async function reload(env) {
  env.document.dispatch('lever:reload');
  await tick(5);
}

// Reconnecting. clock moves the page's wall clock; timers stay held, so
// at(ms) moves it and then runs the timers that are due.
function clock(t) {
  const real = Date.now;
  let skew = 0;
  Date.now = () => real() + skew;
  t.after(() => (Date.now = real));
  return { move: (ms) => (skew += ms) };
}
const submit = async (env) => {
  env.els.composer.dispatch('submit');
  await tick(10);
};
const LOST = /^Couldn’t reach the session\./;
const WAITING = 'Reconnecting… Your message is kept and will be sent.';
// next moves the clock to the soonest retry of the send and runs it.
async function nextTry(env, clk) {
  const due = env.timers.filter((t) => t.ms <= 31000).map((t) => t.ms);
  if (!due.length) return false;
  clk.move(Math.max(...due));
  await env.runTimers(31000);
  await tick(10);
  return true;
}

test('reconnect: a send that is lost is sent again by itself under its key, and stored once', async (t) => {
  const clk = clock(t);
  for (const answer of [{ down: true }, { status: 502, body: '' }, { status: 503, body: { error: 'unavailable' } }, { status: 504, body: '' }]) {
    const hub = storingHub(() => false);
    const store = hub.parts.post;
    let lost = 2;
    // The first attempt arrives: only its answer is lost.
    hub.parts.post = (body) => {
      const a = store(body);
      return lost-- > 0 ? answer : a;
    };
    const env = await loadChat(hub);
    await type(env, 'yes');
    await submit(env);
    assert.equal(env.els.conn.textContent, WAITING);
    assert.equal(env.els.retry.hidden, true);
    assert.equal(env.els.error.hidden, true, 'no error while it tries');
    assert.equal(env.els.send.disabled, true, 'one message at a time');
    assert.equal(env.els.text.disabled, false);
    env.els.text.focus();
    env.els.back.focus();
    await nextTry(env, clk);
    await nextTry(env, clk);
    const posts = sends(env);
    assert.equal(posts.length, 3);
    assert.equal(new Set(posts.map((p) => p.body.key)).size, 1);
    assert.equal(hub.stored.length, 1);
    assert.equal(env.els.text.value, '');
    assert.equal(env.els.conn.textContent, '');
    assert.equal(env.store[UNSENT('boss')], undefined);
    assert.equal(said(env).length, 1);
    assert.equal(env.focused(), env.els.back, 'a send that went by itself takes no focus');
  }
});

test('reconnect: after 3 minutes it says so; Retry sends the message under its key', async (t) => {
  const clk = clock(t);
  const hub = storingHub(() => false);
  const store = hub.parts.post;
  hub.parts.post = () => ({ down: true });
  const env = await loadChat(hub);
  await type(env, 'yes');
  await submit(env);
  const began = Date.now();
  let tries = 0;
  while (env.els.conn.textContent === WAITING && tries++ < 40) await nextTry(env, clk);
  assert.ok(Date.now() - began >= 170000 && Date.now() - began < 220000, String(Date.now() - began));
  assert.ok(sends(env).length >= 7 && sends(env).length <= 20, String(sends(env).length));
  assert.equal(env.els.conn.textContent, 'Couldn’t reach the session. Your message is kept.');
  assert.equal(env.els.retry.hidden, false);
  assert.equal(env.els.text.value, 'yes');
  assert.equal(env.els.send.disabled, false);
  const tried = sends(env).length;
  await nextTry(env, clk);
  assert.equal(sends(env).length, tried, 'nothing is sent until the person asks');
  hub.parts.post = store;
  env.els.retry.dispatch('click');
  await tick(10);
  assert.equal(new Set(sends(env).map((p) => p.body.key)).size, 1);
  assert.equal(hub.stored.length, 1);
  assert.equal(env.els.conn.textContent, '');
  assert.equal(env.els.retry.hidden, true);
  assert.equal(env.els.text.value, '');
});

test('reconnect: a 4xx, a 429 and a 500 are answers: nothing is tried again', async (t) => {
  const clk = clock(t);
  for (const status of [400, 401, 403, 404, 409, 429, 500]) {
    const env = await loadChat(hubWith({ post: () => ({ status, body: { error: 'x' }, headers: { 'Retry-After': '1' } }) }));
    await type(env, 'yes');
    await submit(env);
    await nextTry(env, clk);
    assert.equal(sends(env).length, 1, String(status));
    assert.equal(env.els.conn.textContent, '');
    assert.equal(env.els.error.hidden, false);
    assert.equal(env.els.text.value, 'yes');
  }
});

test('reconnect: a sign-in redirect stops the retries at once and says so', async (t) => {
  const clk = clock(t);
  let n = 0;
  const env = await loadChat(hubWith({ post: () => (++n === 1 ? { down: true } : { redirect: true }) }));
  await type(env, 'yes');
  await submit(env);
  await nextTry(env, clk);
  assert.match(env.els.error.textContent, /^Not stored \(sign-in is needed again: reload the page\)/);
  await nextTry(env, clk);
  assert.equal(n, 2);
  assert.equal(env.els.text.value, 'yes');
  // The key outlives the reload, as the first attempt may be stored.
  assert.equal(JSON.parse(env.store[UNSENT('boss')]).held, undefined);
  // The same on the send's own list read, and for a page that only reads.
  const hub = hubWith();
  const idle = await loadChat(hub);
  hub.parts.agents = () => ({ redirect: true });
  await idle.poll();
  assert.equal(idle.els.conn.textContent, 'Sign-in is needed again: reload the page.');
  await type(idle, 'yes');
  await submit(idle);
  assert.equal(idle.els.error.textContent, 'Not sent: sign-in is needed again: reload the page');
  assert.equal(sends(idle).length, 0);
});

test('reconnect: Retry-After is waited out, by the online and visible signals too', async () => {
  let n = 0;
  const env = await loadChat(hubWith({ post: (body) => (++n === 1 ? { status: 503, body: '', headers: { 'Retry-After': '20' } } : sent(body.text)) }));
  await type(env, 'yes');
  await submit(env);
  await env.runTimers(10000);
  await env.online();
  await env.show();
  await env.runTimers(10000);
  assert.equal(n, 1);
  const wait = env.timers.filter((t) => t.ms > 10000 && t.ms < 30000);
  assert.equal(wait.length, 1, 'one timer, however many signals');
  assert.ok(wait[0].ms > 19000, String(wait[0].ms));
  await env.runTimers(30000);
  assert.equal(n, 2);
  assert.equal(env.els.text.value, '');
});

const STALE = 'Not sent by itself after more than 10 minutes. Your message is kept.';

test('reconnect: after a sleep a fresh message goes, with its full time; an old one waits for Retry', async (t) => {
  for (const [mins, goes] of [[9, true], [300, false]]) {
    const clk = clock(t);
    const hub = storingHub(() => false);
    const store = hub.parts.post;
    hub.parts.post = (body) => {
      store(body);
      return { down: true };
    };
    const env = await loadChat(hub);
    await type(env, 'yes');
    await submit(env);
    clk.move(mins * 60000); // timers stood still
    // The network is not back yet at the first attempt.
    await env.online();
    await env.runTimers(1000);
    await tick(10);
    assert.equal(sends(env).length, goes ? 2 : 1);
    assert.equal(env.els.conn.textContent, goes ? WAITING : STALE);
    hub.parts.post = store;
    await env.show();
    await env.runTimers(1000);
    await tick(10);
    if (!goes) {
      assert.equal(sends(env).length, 1, 'nothing goes by itself');
      assert.equal(env.els.text.value, 'yes');
      env.els.retry.dispatch('click');
      await tick(10);
    }
    assert.equal(new Set(sends(env).map((p) => p.body.key)).size, 1, 'one key throughout');
    assert.equal(hub.stored.length, 1);
    assert.equal(env.els.text.value, '');
  }
});

test('reconnect: Retry of an old message gets the full time to reconnect again', async (t) => {
  const clk = clock(t);
  const hub = storingHub(() => false);
  const store = hub.parts.post;
  hub.parts.post = () => ({ down: true });
  const env = await loadChat(hub);
  await type(env, 'yes');
  await submit(env);
  clk.move(5 * 3600000);
  await env.online();
  await env.runTimers(1000);
  await tick(10);
  assert.equal(env.els.conn.textContent, STALE);
  env.els.retry.dispatch('click');
  await tick(10);
  assert.equal(env.els.conn.textContent, WAITING);
  hub.parts.post = store;
  await nextTry(env, clk);
  assert.equal(hub.stored.length, 1);
  assert.equal(env.els.text.value, '');
});

test('reconnect: a sleep while the agent is being woken sends nothing old', async (t) => {
  const clk = clock(t);
  let state = 'suspended';
  const env = await load(hubWith({ agents: () => roster([A('w1', { state })]), wake: () => ({ status: 202, body: {} }) }),
    { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'yes');
  await submit(env);
  clk.move(5 * 3600000);
  state = 'running';
  await env.runTimers(3000);
  await tick(10);
  assert.equal(sends(env).length, 0);
  assert.equal(env.els.conn.textContent, STALE);
  assert.equal(env.els.text.value, 'yes');
});

test('reconnect: what is typed meanwhile stays; two messages go in order', async (t) => {
  const clk = clock(t);
  let down = true;
  const hub = hubWith({ post: (body) => (down ? { down: true } : sent(body.text, { id: `s-${body.text}` })) });
  const env = await loadChat(hub);
  await type(env, 'first');
  await submit(env);
  await type(env, 'first\nsecond');
  await submit(env); // Send rests while the first one waits
  assert.equal(sends(env).length, 1);
  down = false;
  await nextTry(env, clk);
  assert.equal(env.els.text.value, 'second', 'only what was sent leaves the box');
  await submit(env);
  assert.deepEqual(sends(env).map((p) => p.body.text), ['first', 'first', 'second']);

  // Given up on with another text in the box: the line quotes the first,
  // and Send sends it before the second.
  down = true;
  await type(env, 'third');
  await submit(env);
  await type(env, 'fourth');
  for (let i = 0; i < 40 && !LOST.test(env.els.conn.textContent); i++) await nextTry(env, clk);
  assert.equal(env.els.conn.textContent, 'Couldn’t reach the session. Not sent: “third”');
  assert.equal(env.els.text.value, 'fourth');
  const before = sends(env).length;
  down = false;
  await submit(env);
  await tick(10);
  assert.deepEqual(sends(env).slice(before).map((p) => p.body.text), ['third', 'fourth']);
  assert.equal(env.els.text.value, '');
  assert.equal(env.els.conn.textContent, '');
});

test('reconnect: a refusal after a lost attempt gives a message the box no longer holds back to it', async (t) => {
  const clk = clock(t);
  let n = 0;
  const env = await loadChat(hubWith({ post: () => (++n === 1 ? { down: true } : { status: 403, body: { error: 'not-allowed' } }) }));
  await type(env, 'first');
  await submit(env);
  await type(env, 'second');
  await nextTry(env, clk);
  assert.equal(env.els.text.value, 'first\nsecond');
  assert.equal(env.els.error.textContent, 'Not sent: you may not post in this room');
});

test('reconnect: another room takes messages while one waits, and each keeps its own', async (t) => {
  const clk = clock(t);
  let down = true;
  const env = await loadChat(hubWith({ post: (body, path) => (down && path === HISTORY ? { status: 503, body: '' } : sent(body.text)) }));
  await type(env, 'to boss');
  await submit(env);
  await openRow(env, 'w1');
  assert.equal(env.els.conn.textContent, '');
  await type(env, 'to w1');
  await submit(env);
  assert.equal(sends(env).at(-1).body.text, 'to w1');
  assert.equal(env.els.text.value, '');
  await openRow(env, 'boss');
  assert.equal(env.els.conn.textContent, WAITING);
  assert.equal(env.els.text.value, 'to boss');
  assert.equal(env.els.send.disabled, true);
  await openRow(env, 'w1');
  await type(env, 'draft for w1');
  down = false;
  await nextTry(env, clk);
  assert.equal(sends(env).at(-1).path, HISTORY);
  assert.equal(env.store[DRAFT('boss')], '');
  assert.equal(env.els.text.value, 'draft for w1');
  await openRow(env, 'boss');
  assert.equal(env.els.send.disabled, false);
  assert.equal(env.els.conn.textContent, '');
});

test('reconnect: a reload takes the send up under its key; one given up on waits for Retry', async (t) => {
  const clk = clock(t);
  const hub = storingHub(() => false);
  const store = hub.parts.post;
  hub.parts.post = (body) => {
    store(body);
    return { down: true };
  };
  const first = await loadChat(hub);
  await type(first, 'yes');
  await submit(first);
  const key = JSON.parse(first.store[UNSENT('boss')]).key;
  const kept = { ...first.store };
  hub.parts.post = store;
  // Two tabs with one record (a duplicated tab): the same key, stored once.
  for (let i = 0; i < 2; i++) {
    const again = await loadChat(hub, { store: { ...kept } });
    assert.equal(again.els.conn.textContent, WAITING);
    await again.runTimers(1000);
    await tick(10);
    assert.deepEqual(sends(again).map((p) => p.body.key), [key]);
    assert.equal(again.els.text.value, '');
    assert.equal(again.store[UNSENT('boss')], undefined);
  }
  assert.equal(hub.stored.length, 1);
  // An hour later, or given up on: shown, and sent only when asked.
  for (const over of [{ asked: Date.now() - 3600000 }, { asked: undefined, at: Date.now() - 3600000 }, { held: 'failed' }]) {
    const old = await loadChat(hub, { store: { ...kept, [UNSENT('boss')]: JSON.stringify({ ...JSON.parse(kept[UNSENT('boss')]), ...over }) } });
    await nextTry(old, clk);
    assert.equal(sends(old).length, 0);
    assert.match(old.els.conn.textContent, over.held ? LOST : /^Not sent by itself after more than 10 minutes\./);
    old.els.retry.dispatch('click');
    await tick(10);
    assert.deepEqual(sends(old).map((p) => p.body.key), [key]);
  }
  assert.equal(hub.stored.length, 1);
});

test('reconnect: a failed message edited in the box is a new one', async (t) => {
  const clk = clock(t);
  let down = true;
  const env = await loadChat(hubWith({ post: (body) => (down ? { down: true } : sent(body.text)) }));
  await type(env, 'first wording');
  await submit(env);
  for (let i = 0; i < 40 && !LOST.test(env.els.conn.textContent); i++) await nextTry(env, clk);
  down = false;
  await type(env, 'second wording');
  assert.equal(env.els.conn.textContent, '');
  assert.equal(env.els.retry.hidden, true);
  const before = sends(env).length;
  await submit(env);
  assert.deepEqual(sends(env).slice(before).map((p) => p.body.text), ['second wording']);
  assert.notEqual(sends(env).at(-1).body.key, sends(env)[0].body.key);
});

test('reconnect: a message given up on that the room shows ends there, without a post', async (t) => {
  const clk = clock(t);
  const hub = hubWith({ post: () => ({ down: true }) });
  const env = await loadChat(hub);
  await type(env, 'yes');
  await submit(env);
  for (let i = 0; i < 40 && !LOST.test(env.els.conn.textContent); i++) await nextTry(env, clk);
  const tried = sends(env).length;
  // The same words, stored from another device under another key.
  const time = new Date(Date.now() + 1000).toISOString();
  hub.parts.post = (body) => sent(body.text);
  hub.parts.history = () => ({ status: 200, body: { messages: [msg(2, { ...MINE, id: 's', text: 'yes', time })] } });
  await env.poll();
  await tick(10);
  assert.equal(sends(env).length, tried, 'nothing is posted');
  assert.equal(env.els.conn.textContent, '');
  assert.equal(env.els.retry.hidden, true);
  assert.equal(env.els.text.value, '');
  assert.equal(env.store[UNSENT('boss')], undefined);
  assert.equal(said(env).length, 1);
});

test('reconnect: a reload does not make a message younger', async (t) => {
  const clk = clock(t);
  const hub = storingHub(() => false);
  const store = hub.parts.post;
  hub.parts.post = () => ({ down: true });
  const first = await loadChat(hub);
  await type(first, 'yes');
  await submit(first);
  clk.move(9 * 60000);
  const again = await loadChat(hub, { store: { ...first.store } });
  assert.equal(again.els.conn.textContent, WAITING);
  hub.parts.post = store;
  clk.move(9 * 60000);
  await again.runTimers(1000);
  await tick(10);
  assert.equal(hub.stored.length, 0);
  assert.equal(again.els.conn.textContent, STALE);
});

test('reconnect: a message kept beside another text can be discarded', async (t) => {
  const clk = clock(t);
  let down = true;
  const env = await loadChat(hubWith({ post: (body) => (down ? { down: true } : sent(body.text)) }));
  await type(env, 'third');
  await submit(env);
  await type(env, 'fourth');
  assert.equal(env.els.discard.hidden, true);
  for (let i = 0; i < 40 && !LOST.test(env.els.conn.textContent); i++) await nextTry(env, clk);
  assert.equal(env.els.discard.hidden, false);
  env.els.discard.dispatch('click');
  assert.equal(env.els.discard.hidden, true);
  assert.equal(env.els.conn.textContent, '');
  assert.equal(env.els.text.value, 'fourth');
  const before = sends(env).length;
  down = false;
  await submit(env);
  assert.deepEqual(sends(env).slice(before).map((p) => p.body.text), ['fourth']);
});

test('reconnect: another login during a wake sends nothing', async () => {
  let state = 'suspended';
  let login;
  const env = await load(hubWith({
    agents: () => {
      const a = roster([A('w1', { state })]);
      if (login) a.body.login = login;
      return a;
    },
    wake: () => ({ status: 202, body: {} }),
  }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'mine');
  await submit(env);
  login = 'someone-else@example.com';
  state = 'running';
  await env.runTimers(3000);
  await tick(10);
  assert.equal(sends(env).length, 0);
});

test('reconnect: a suspended agent behind a lost connection is woken, and the message goes once', async (t) => {
  const clk = clock(t);
  let state = 'suspended';
  let wakes = 0;
  const env = await load(hubWith({
    agents: () => roster([A('w1', { state })]),
    wake: () => {
      if (++wakes === 1) return { status: 502, body: '<b>front</b>' };
      state = 'running';
      return { status: 202, body: {} };
    },
  }), { store: { 'lever-chat-open': roomOf('w1') } });
  await type(env, 'hello');
  await submit(env);
  assert.equal(env.els.conn.textContent, WAITING);
  await nextTry(env, clk); // the wake again, accepted
  assert.equal(env.els.note.textContent, 'waking w1…');
  await env.runTimers(3000);
  await tick(10);
  assert.equal(wakes, 2);
  assert.equal(sends(env).length, 1);
  assert.equal(env.els.text.value, '');
  assert.equal(env.els.conn.textContent, '');
});

test('reconnect: "send to the whole room" is asked once, however often the post is lost', async (t) => {
  const clk = clock(t);
  let n = 0;
  const env = await load(hubWith({ rooms: withCore(defaultAgents),
    post: (body) => (!body.wholeRoom ? { status: 400, body: { error: 'unknown_mention', handles: ['boss'], first: 'x' } } : ++n === 1 ? { down: true } : sent(body.text)) }), { store: { 'lever-chat-open': CORE } });
  await type(env, '@x hello');
  await submit(env);
  await nextTry(env, clk);
  assert.equal(n, 2);
  assert.equal(env.confirms.length, 1);
  assert.equal(env.els.text.value, '');
});

test('reconnect: another login on the page sends nothing the first one typed', async (t) => {
  const clk = clock(t);
  let login = 'op@x';
  const env = await loadChat(hubWith({ agents: () => roster([BOSS()], { login }), post: () => ({ down: true }) }));
  await type(env, 'mine');
  await submit(env);
  login = 'other@x';
  await nextTry(env, clk);
  await nextTry(env, clk);
  assert.equal(sends(env).length, 1);
});

test('reconnect: a dropped stream asks once whether the server answers; the state is said once', async (t) => {
  const clk = clock(t);
  const hub = hubWith();
  const env = await loadChat(hub);
  const lists = () => env.count('GET', '/lever/api/agents');
  const says = [];
  let text = '';
  Object.defineProperty(env.els.conn, 'textContent', { get: () => text, set: (v) => says.push((text = v)) });
  // The stream alone fails: the page polls on and says nothing.
  let n = lists();
  for (let i = 0; i < 5; i++) env.streams[0].emit('error');
  await env.runTimers(2000);
  assert.equal(lists(), n + 1);
  assert.deepEqual(says, []);
  // The server is gone too.
  env.streams[0].emit('open');
  await env.runTimers();
  hub.parts.agents = () => ({ down: true });
  env.streams[0].emit('error');
  env.streams[0].close();
  await env.runTimers(2000);
  assert.deepEqual(says, ['Reconnecting…']);
  n = lists();
  for (const i of env.intervals) i.f();
  await tick(5);
  assert.equal(lists(), n, 'the poll does not double the retries');
  await nextTry(env, clk);
  await nextTry(env, clk);
  assert.deepEqual(says, ['Reconnecting…'], 'an unchanged state is not announced again');
  for (let i = 0; i < 40 && !LOST.test(text); i++) await nextTry(env, clk);
  assert.deepEqual(says, ['Reconnecting…', 'Couldn’t reach the session.']);
  assert.equal(env.els.retry.hidden, false);
  hub.parts.agents = defaultAgents;
  env.els.retry.dispatch('click');
  await tick(10);
  assert.equal(text, '');
  assert.equal(env.streams.length, 2, 'the closed stream is opened again');
  assert.equal(env.els.text.disabled, false);
});

test('reconnect: a hidden page asks nothing until it shows again; after a sleep the stream is new', async (t) => {
  const clk = clock(t);
  const hub = hubWith({});
  const env = await loadChat(hub);
  hub.parts.agents = () => ({ down: true });
  await env.poll();
  await env.hide();
  await env.runTimers(31000);
  const n = env.calls.length;
  await env.runTimers(31000);
  assert.equal(env.calls.length, n);
  hub.parts.agents = defaultAgents;
  clk.move(3600000);
  await env.show();
  await env.runTimers(1000);
  await tick(10);
  assert.equal(env.els.conn.textContent, '');
  assert.equal(env.streams.length, 2);
});

test('under a front\'s path prefix every request, stream and link stays under it', async () => {
  const AT = '/s/one';
  const inner = hubWith({
    agents: () => ({ ...withFiles([BOSS(), A('w1')])(), body: { ...withFiles([BOSS(), A('w1')])().body, readAloud: true, speech: SPEECH } }),
    history: () => ({ status: 200, body: { messages: [{ ...FROM_BOSS, text: 'Hello there.' }] } }),
  });
  const outside = [];
  const hub = (method, path, body) => {
    if (path.startsWith(`${AT}/lever/`)) return inner(method, path.slice(AT.length), body);
    outside.push(`${method} ${path}`);
    return { status: 404, body: 'not found' };
  };
  const env = await load(hub, { path: `${AT}/lever/chat`, hash: '#agent=boss', push: {}, audio: {} });
  assert.equal(env.els.room.textContent, 'boss');
  assert.deepEqual(env.replaced, [[null, '', `${AT}/lever/chat`]]);
  assert.deepEqual(env.streams.map((s) => s.url), [`${AT}/lever/api/events`]);
  env.els.files.dispatch('click');
  await tick(5);
  const block = env.find(env.els.list, 'mfiles');
  const file1 = `${AT}/lever/api/rooms/${R.boss}/messages/m001/files`;
  assert.equal(block.children[0].children[0].attrs.src, `${file1}/0/view`);
  assert.equal(env.find(env.els.filelist, 'dl').attrs.href, `${file1}/0`);
  env.find(block, 'fbtn').dispatch('click');
  env.find(env.els.filebody, 'fbtn').dispatch('click');
  assert.equal(env.els.filebody.children[0].children[1].attrs.src, `${AT}/lever/view/${R.boss}/m001/1`);
  assert.equal(env.els.filetab.attrs.href, `${AT}/lever/file/${R.boss}/m001/1#1`);
  await env.pick(file('report.pdf'));
  await press(env);
  await env.runTimers();
  speaker(env).dispatch('click');
  await tick(10);
  for (const p of [`rooms/${R.boss}/files`, `rooms/${R.boss}/messages`, 'voice/speak']) assert.equal(env.count('POST', `${AT}/lever/api/${p}`), 1, p);
  assert.deepEqual(outside, []);
  // The policy cannot name the worker under a prefix: no button, no worker.
  assert.equal(env.els.push.hidden, true);
  assert.equal(env.push.registerCalls.length, 0);
  assert.equal(env.count('GET', `${AT}/lever/api/push`), 0);
});

test('a crafted address: the page asks nothing of any host', async () => {
  const env = await load(hubWith(), { path: '//evil.test/lever/chat' });
  assert.equal(env.els.listnote.textContent, 'This address is not one Lever can use. Open the chat at its usual address.');
  await env.runTimers();
  assert.deepEqual(env.calls, []);
  assert.equal(env.streams.length, 0);
  assert.doesNotMatch(env.els.listnote.textContent, /Trying again/);
});
