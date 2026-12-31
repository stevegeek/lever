import test from 'node:test';
import assert from 'node:assert/strict';
import { load, sseStream, tick } from './fakebrowser.mjs';
import {
  DASH,
  LIVE_BUFFER_MAX,
  LIVE_DOCK_KEY,
  LIVE_SHORT_MS,
  POLL_DEADLINE_MS,
  queuedText,
  agentPath,
  ago,
  confirmText,
  duration,
  forceText,
  infoError,
  infoHead,
  infoRows,
  liveBackoff,
  liveFrame,
  liveFrameNote,
  liveRefusal,
  outcome,
  pickAgent,
  refusalText,
  sseParser,
  terminalPath,
  verbsFor,
} from './agentpanel.js';
import { LIVE_CHAT_MIN, LIVE_W_DEFAULT, LIVE_W_KEY, LIVE_W_MIN, clampLiveWidth, savedLiveWidth, saveLiveWidth } from './sidecol.js';

// ---- the pure parts ------------------------------------------------------

test('sseParser: events across chunks, CRLF, comments, retry and many data lines', () => {
  const got = [];
  const p = sseParser((type, data) => got.push([type, data]));
  assert.equal(p.push('retry: 5000\n\n: keep-alive\n\nevent: pa'), true);
  p.push('ne\ndata: {"text":"a"}\n');
  assert.deepEqual(got, []);
  p.push('\nevent: gone\r\ndata: {}\r\n\r');
  p.push('\ndata: one\ndata:two\n\n');
  assert.deepEqual(got, [['pane', '{"text":"a"}'], ['gone', '{}'], ['message', 'one\ntwo']]);
});

test('sseParser: an event past the buffer cap drops the stream', () => {
  const p = sseParser(() => {});
  assert.equal(p.push(`data: ${'x'.repeat(LIVE_BUFFER_MAX)}`), false);
  const q = sseParser(() => {});
  assert.equal(q.push(`data: ${'x'.repeat(LIVE_BUFFER_MAX / 2 + 1)}\ndata: ${'x'.repeat(LIVE_BUFFER_MAX / 2)}\n`), false, 'counted over the data lines too');
});

test('liveFrame and its note: tooLarge carries no text; stale and tooLarge grey out; truncated says so', () => {
  assert.equal(liveFrame('not json'), null);
  assert.equal(liveFrame('7'), null);
  const f = liveFrame(JSON.stringify({ text: 'a\nb', truncated: false, at: '2026-12-13T10:00:00Z' }));
  assert.deepEqual(f, { text: 'a\nb', truncated: false, tooLarge: false, stale: false, at: Date.parse('2026-12-13T10:00:00Z') });
  assert.equal(liveFrame(JSON.stringify({ text: 'kept?', tooLarge: true })).text, '', 'too large: no text');
  assert.equal(liveFrame(JSON.stringify({ text: 'x'.repeat(100000) })).text.length, 64 * 1024);
  assert.equal(liveFrame(JSON.stringify({ text: 7, at: 'soon' })).text, '');
  assert.deepEqual(liveFrameNote({ tooLarge: true }), { note: 'The pane is too large to show. The text here is older.', grey: true });
  assert.deepEqual(liveFrameNote({ stale: true }), { note: 'The pane cannot be read now. The text here is the last read.', grey: true });
  assert.deepEqual(liveFrameNote({ truncated: true }), { note: 'Some lines were too long and were cut.', grey: false });
  assert.deepEqual(liveFrameNote({}), { note: '', grey: false });
});

test('liveBackoff grows to a cap, and a 429 waits longer', () => {
  assert.deepEqual([0, 1, 2, 3].map((n) => liveBackoff(n, false)), [5000, 10000, 20000, 40000]);
  assert.equal(liveBackoff(50, false), 120000);
  assert.equal(liveBackoff(0, true), 15000);
  assert.equal(liveBackoff(9, true), 120000);
  assert.equal(liveRefusal(403, 'w1', 0).retry, false);
  assert.equal(liveRefusal(-1, 'w1', 0).retry, false);
  assert.match(liveRefusal(429, 'w1', 15000).text, /^Too many live views at once: .* Trying again in 15 s\.$/);
  assert.equal(liveRefusal(503, 'w1', 5000).text, 'The live output cannot be read now. Trying again in 5 s.');
  assert.equal(ago(0, 1000), '');
  assert.equal(ago(1000, 4000), 'updated 3 s ago');
  assert.equal(ago(0 + 1, 1 + 125000), 'updated 2 min ago');
});

const op = { tier: 'operator', newConversation: true };
const W = (state, over = {}) => ({ name: 'ci-fixer', role: 'worker', access: 'message', state, activity: '', ...over });
const M = (state, over = {}) => ({ name: 'boss', role: 'manager', access: 'message', state, activity: '', ...over });
const on = (vs) => Object.entries(vs).filter(([, v]) => v.enabled).map(([k]) => k);
const offered = (vs) => Object.entries(vs).filter(([, v]) => v.offered).map(([k]) => k);

test('verbsFor: the five worker buttons by state, the manager\'s four, nothing for a contact', () => {
  assert.deepEqual(offered(verbsFor(W('running'), op)), ['start', 'suspend', 'restart', 'stop', 'new-conversation']);
  assert.deepEqual(on(verbsFor(W('running'), op)), ['suspend', 'restart', 'stop', 'new-conversation']);
  assert.deepEqual(on(verbsFor(W('suspended'), op)), ['start', 'stop', 'new-conversation']);
  assert.deepEqual(on(verbsFor(W('stopped'), op)), ['start', 'new-conversation']);
  assert.deepEqual(on(verbsFor(W('no-record'), op)), ['start']);
  assert.deepEqual(on(verbsFor(W('starting'), op)), ['suspend', 'stop']);
  assert.deepEqual(on(verbsFor(W('unknown'), op)), [], 'an unknown state allows nothing');
  assert.deepEqual(offered(verbsFor(M('running'), op)), ['start', 'suspend', 'restart', 'new-conversation'], 'the manager has no stop');
  assert.deepEqual(on(verbsFor(M('running'), op)), ['suspend', 'restart', 'new-conversation']);
  assert.deepEqual(on(verbsFor(M('suspended'), op)), ['start', 'new-conversation']);
  assert.deepEqual(offered(verbsFor(M('running'), { tier: 'operator' })), ['start', 'suspend', 'restart'], 'new conversation only when the list offers it');
  assert.deepEqual(offered(verbsFor(W('running'), { tier: 'contact' })), []);
  assert.deepEqual(offered(verbsFor(W('running', { access: 'see' }), op)), []);
  assert.deepEqual(offered(verbsFor(null, op)), []);
});

test('confirmText: every verb asks; the plan\'s stop text; a stopped start says it is a new conversation', () => {
  assert.equal(confirmText('stop', W('running')), "Stop ends ci-fixer's conversation. Suspend keeps it. Stop ci-fixer?");
  assert.match(confirmText('start', W('stopped')), /^ci-fixer was stopped, so Start begins a new conversation\./);
  assert.equal(confirmText('start', W('suspended')), 'Start ci-fixer? It continues its conversation.');
  assert.equal(confirmText('start', W('no-record')), 'Start ci-fixer on its task?');
  assert.match(confirmText('suspend', W('running')), /conversation is kept/);
  assert.equal(confirmText('restart', W('running')), 'Restart ci-fixer? It gets a new container on the same conversation.');
  assert.match(confirmText('new-conversation', W('running')), /^Start a new conversation for ci-fixer\? The current one is saved on the host first\./);
  assert.match(confirmText('new-conversation', W('running', { activity: 'working' })), /ci-fixer is working now: its turn is cut off\.$/);
  assert.match(confirmText('suspend', M('running')), /`lever start` on the host brings it back/);
  assert.match(confirmText('new-conversation', M('running')), /lever backs up the current one/);
  assert.equal(forceText('restart', 'boss'), 'boss is in the middle of a turn. Interrupt it and restart it anyway?');
});

test('refusalText: a fixed sentence per word and reason; never the answer\'s own text', () => {
  const w = W('running');
  assert.equal(refusalText('start', w, 409, { error: 'refused', reason: 'phase-changed' }), "ci-fixer's state changed meanwhile; nothing was changed. Look again and retry.");
  assert.equal(refusalText('start', w, 409, { error: 'refused', reason: 'already-running' }), 'ci-fixer is already running; nothing was changed.');
  assert.equal(refusalText('stop', w, 409, { error: 'refused', reason: 'already-halted' }), 'ci-fixer already is stopped; nothing was changed.');
  assert.equal(refusalText('suspend', w, 409, { error: 'refused', reason: 'already-halted' }), 'ci-fixer already is halted; nothing was changed.');
  assert.match(refusalText('new-conversation', w, 409, { error: 'refused', reason: 'session-too-large' }), /cannot be saved .* `lever worker new-session ci-fixer` on the host/);
  assert.equal(refusalText('restart', w, 409, { error: 'refused', reason: 'odd-one' }), 'lever refused to restart ci-fixer (odd-one).');
  assert.equal(refusalText('restart', w, 409, { error: 'refused', reason: '<b>x</b> rm -rf' }), 'lever refused to restart ci-fixer.', 'an unsafe reason is not shown');
  assert.match(refusalText('restart', w, 502, { error: 'failed', reason: 'runtime-error' }), /^lever could not restart ci-fixer \(runtime-error\); `lever doctor`/);
  assert.equal(refusalText('stop', w, 429, { error: 'rate-limited' }, '4'), 'Too many changes in a short time; try again in 4 s.');
  assert.equal(refusalText('stop', w, 429, { error: 'rate-limited' }, 'soon'), 'Too many changes in a short time; try again in a minute.');
  assert.equal(refusalText('restart', w, 409, { error: 'not-running', state: 'suspended' }), 'ci-fixer is not running: Start starts it.');
  assert.match(refusalText('start', M('no-record'), 409, { error: 'no-record' }), /`lever start` on the host creates it/);
  assert.match(refusalText('suspend', M('running'), 409, { error: 'config-changed' }), /run `lever apply` on the host/);
  assert.match(refusalText('suspend', M('running'), 409, { error: 'in-progress' }), /already changing the manager/);
  assert.equal(refusalText('stop', w, 403, { error: 'not-allowed' }), 'Only an operator can do this.');
  assert.equal(refusalText('stop', w, 418, { error: '<img src=x>' }), 'Stop ci-fixer: refused (HTTP 418).');
  assert.equal(refusalText('stop', w, 500, 'stack trace text'), 'Stop ci-fixer: refused (HTTP 500).');
  assert.match(refusalText('stop', w, 0, null), /^No answer from the server/);
});

test('outcome: ok, failed, lost, and running', () => {
  const w = W('running');
  assert.equal(outcome('restart', w, 200, { state: 'running' }), null);
  assert.equal(outcome('restart', w, 0, null), null);
  assert.deepEqual(outcome('restart', w, 200, { state: 'ok' }), { text: 'ci-fixer restarted on the same conversation.', bad: false });
  assert.deepEqual(outcome('start', W('stopped'), 200, { state: 'ok' }, true), { text: 'ci-fixer started on a new conversation; what the stop left is saved on the host.', bad: false });
  assert.deepEqual(outcome('restart', w, 200, { state: 'failed', error: 'refused', reason: 'not-running' }), { text: 'ci-fixer is not running; nothing was changed.', bad: true });
  assert.match(outcome('stop', w, 404, { error: 'unknown' }).text, /lost track/);
  assert.equal(outcome('new-conversation', M('running'), 200, { state: 'ok', backup: '20261019T054104Z-2' }).text,
    'boss is on a new conversation. The old one is backup 20261019T054104Z-2: `lever conversation restore 20261019T054104Z-2` on the host puts it back.');
  for (const backup of [undefined, '', '../x', '20261019T054104Z; rm']) {
    assert.equal(outcome('new-conversation', M('running'), 200, { state: 'ok', backup }).text, 'boss is on a new conversation.', String(backup));
  }
});

const NOW = Date.parse('2026-12-13T10:00:00Z');
const INFO = {
  name: 'ci-fixer', role: 'spawned', template: 'ci', startedBy: 'manager', created: '2026-12-13T08:13:00Z', state: 'running', activity: 'working',
  activitySince: '2026-12-13T09:15:00Z', doing: 'running the chaos test', model: 'claude-opus-4-1', contextTokens: 90000, contextWindow: 200000,
  todayTokens: 1234567, upSince: '2026-12-13T08:58:00Z', restarts: 0, rooms: ['core', 'ops'], folder: 'lever', folderWritable: true, network: 'closed',
};

test('infoRows: the facts, as text, each absent one a dash', () => {
  const rows = Object.fromEntries(infoRows(INFO, NOW));
  assert.deepEqual(Object.keys(rows), ['State', 'Doing', 'Model', 'Context used', 'Tokens today', 'Up for', 'Template', 'Rooms', 'Folder', 'Network'], 'who started it is in the head line only');
  assert.match(rows.State, /^running · working since \d\d:\d\d\b/);
  assert.equal(rows.Doing, 'running the chaos test');
  assert.equal(rows.Model, 'claude-opus-4-1');
  assert.equal(rows['Context used'], '45% (90,000 of 200,000 tokens)');
  assert.equal(rows['Tokens today'], '1,234,567');
  assert.equal(rows['Up for'], '1 h 02 min, no restarts');
  assert.equal(rows.Template, 'ci');
  assert.equal(rows.Rooms, '# core, # ops');
  assert.equal(rows.Folder, 'lever (read-write)');
  assert.equal(rows.Network, 'closed, allow-list only');
  const bare = Object.fromEntries(infoRows({ name: 'w', role: 'worker', state: 'suspended', rooms: [], contextTokens: 5, folder: 'x' }, NOW));
  for (const k of ['Doing', 'Model', 'Context used', 'Tokens today', 'Up for', 'Template', 'Rooms', 'Network']) assert.equal(bare[k], DASH, k);
  assert.equal(bare.State, 'suspended');
  assert.equal(bare.Folder, 'x (read-only)');
  assert.equal(Object.fromEntries(infoRows({ restarts: 2 }, NOW))['Up for'], `${DASH}, 2 restarts`);
  assert.equal(Object.fromEntries(infoRows({ restarts: 1, upSince: '2026-12-13T09:59:30Z' }, NOW))['Up for'], 'less than a minute, 1 restart');
  assert.equal(Object.fromEntries(infoRows({ contextTokens: -3, contextWindow: 0, todayTokens: 'many' }, NOW))['Context used'], DASH);
  const evil = Object.fromEntries(infoRows({ doing: 'a\u202eb\nc<script>', network: 'weird\u0000word' }, NOW));
  assert.equal(evil.Doing, 'a b c<script>', 'one line: controls and format characters go; the rest is text');
  assert.equal(evil.Network, 'weird word');
  assert.match(infoHead(INFO, NOW), /^spawned agent · started by manager at \d\d:\d\d\b/);
  assert.equal(infoHead({ role: 'manager' }, NOW), 'manager');
  assert.equal(infoHead({ role: 'x' }, NOW), 'agent');
  assert.equal(infoError(403, 'w'), "Only an operator can see w's details.");
  assert.equal(duration(2 * 86400000 + 3 * 3600000), '2 d 3 h');
});

test('pickAgent: the person\'s pick, the room\'s agent, a running member, then the manager', () => {
  const ags = [{ name: 'boss', role: 'manager' }, { name: 'w1', role: 'worker' }, { name: 'w2', role: 'worker' }];
  const room = (agent, members) => ({ agent, members });
  assert.equal(pickAgent(ags, room('w1', []), 'w2', ''), 'w2');
  assert.equal(pickAgent(ags, room('w1', []), 'gone', ''), 'w1');
  assert.equal(pickAgent(ags, room('', [{ kind: 'agent', name: 'w1', state: 'suspended' }, { kind: 'agent', name: 'w2', state: 'running' }]), '', ''), 'w2');
  assert.equal(pickAgent(ags, room('', [{ kind: 'agent', name: 'w1', state: 'suspended' }, { kind: 'user', name: 'w2' }]), '', ''), 'w1');
  assert.equal(pickAgent(ags, null, '', 'w2'), 'w2');
  assert.equal(pickAgent(ags, null, '', ''), 'boss');
  assert.equal(pickAgent([], null, '', ''), '');
});

test('paths: an agent name is checked and encoded; the terminal link only for a checked name', () => {
  assert.equal(agentPath('w1', 'live'), '/lever/api/agents/w1/live');
  assert.equal(agentPath('a/b?c', 'info'), '/lever/api/agents/a%2Fb%3Fc/info');
  assert.equal(terminalPath('ci-fixer'), '/lever/terminal/ci-fixer');
  for (const bad of ['', '../x', 'A', '//evil.test', 'x y', 7]) assert.equal(terminalPath(bad), '', String(bad));
});

// ---- the page ------------------------------------------------------------

const UUID = '11111111-2222-4333-8444-555555555555';
const rid = (n) => `${UUID}.r${n.toString(16).padStart(32, '0')}`;
const ROOM = { boss: rid(1), w1: rid(2), w2: rid(3) };
const CORE = rid(20);
const roster = (agents, over = {}) => ({ status: 200, body: { login: 'op@x', handle: 'op', tier: 'operator', agents, ...over } });
const A = (name, over = {}) => ({ name, role: 'worker', label: '', access: 'message', state: 'running', ...over });
const BOSS = (over = {}) => A('boss', { role: 'manager', ...over });
const ME = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
const pane = (text, over = {}) => `event: pane\ndata: ${JSON.stringify({ text, truncated: false, at: new Date().toISOString(), ...over })}\n\n`;

// hubWith answers the page's requests. live answers each stream (by default
// a new sseStream, kept in hub.streams); verb and status the buttons.
function hubWith(parts = {}) {
  const h = {
    agents: () => roster([BOSS(), A('w1')], { newConversation: true }),
    rooms: null,
    history: () => ({ status: 200, body: { messages: [] } }),
    info: (name) => ({ status: 200, body: { ...INFO, name } }),
    verb: () => ({ status: 202, body: { state: 'starting', id: 'run1' } }),
    status: () => ({ status: 200, body: { state: 'ok' } }),
    ...parts,
  };
  const streams = [];
  h.live ||= () => {
    const s = sseStream();
    streams.push(s);
    return { status: 200, stream: s };
  };
  let last = null;
  const roomsFor = (a) => ({ status: 200, body: { rooms: a.body.agents.filter((x) => x.access === 'message').map((x) => ({
    id: ROOM[x.name], name: 'direct', shape: 'direct', canPost: true, members: [{ kind: 'agent', name: x.name, state: x.state }, a.body.tier === 'contact' ? { ...ME, tier: 'contact', login: undefined } : ME],
  })) } });
  const fn = (method, path, body) => {
    if (path === '/lever/api/agents') return (last = h.agents());
    if (path === '/lever/api/rooms') return h.rooms ? h.rooms() : roomsFor(last);
    const m = /^\/lever\/api\/agents\/([^/]+)\/(.+)$/.exec(path);
    if (m && m[2] === 'live') return h.live(decodeURIComponent(m[1]));
    if (m && m[2] === 'info') return h.info(decodeURIComponent(m[1]));
    if (m && m[2] === 'status') return h.status(decodeURIComponent(m[1]), body);
    if (m && method === 'POST') return h.verb(decodeURIComponent(m[1]), m[2], body);
    if (method === 'POST' && path.endsWith('/read')) return { status: 204, body: '' };
    if (method === 'POST') return { status: 400, body: { error: 'unexpected' } };
    return h.history(path);
  };
  fn.parts = h;
  fn.streams = streams;
  return fn;
}

const open = (hub, opts = {}) => load(hub, { panel: true, ...opts, local: { [LIVE_DOCK_KEY]: '1', ...opts.local }, store: { 'lever-chat-open': ROOM.boss, ...opts.store } });
const liveCalls = (env) => env.calls.filter((c) => c.path.endsWith('/live')).map((c) => c.path);
const verbCalls = (env) => env.calls.filter((c) => c.method === 'POST' && /\/lever\/api\/agents\/[^/]+\/(start|suspend|restart|stop|new-conversation)$/.test(c.path));
const click = async (node) => {
  node.dispatch('click');
  await tick(5);
};

test('a contact gets no panel, no stream, no header buttons and no details', async () => {
  const hub = hubWith({ agents: () => roster([BOSS(), A('w1')], { tier: 'contact', handle: 'c', login: 'c@x' }) });
  const env = await open(hub);
  assert.equal(env.els.live.hidden, true);
  assert.deepEqual(liveCalls(env), []);
  assert.equal(env.els.tabs.hidden, true, 'no Terminal tab');
  assert.equal(env.els.about.hidden, true);
  env.document.dispatch('click', { target: env.els.room });
  await tick(5);
  assert.equal(env.els.agentinfo.open, undefined);
  assert.equal(env.count('GET', '/lever/api/agents/boss/info'), 0);
});

test('the live panel follows the open room\'s agent and shows each capture as text', async () => {
  const hub = hubWith();
  const env = await open(hub);
  assert.equal(env.els.live.hidden, false);
  assert.equal(env.els.live.className, 'live dock');
  assert.deepEqual(liveCalls(env), ['/lever/api/agents/boss/live']);
  assert.equal(env.calls.find((c) => c.path.endsWith('/live')).headers.Accept, 'text/event-stream');
  assert.deepEqual(env.els.liveagent.children.map((o) => o.textContent), ['boss', 'w1']);
  assert.equal(env.els.liveagent.value, 'boss');
  assert.equal(env.els.liveterm.attrs.href, '/lever/terminal/boss');
  assert.equal(env.els.liveterm.hidden, false);
  const s = hub.streams[0];
  s.push('retry: 5000\n\n');
  s.push(pane('<b>hi</b>\n● Bash(make)'));
  await tick(5);
  assert.equal(env.els.livetext.textContent, '<b>hi</b>\n● Bash(make)', 'text as it is, never markup');
  assert.equal(env.els.livetext.children.length, 0);
  assert.equal(env.els.livetext.className, 'livetext');
  assert.match(env.els.livewhen.textContent, /^updated \d+ s ago$/);
  assert.equal(env.els.livenote.hidden, true);
  // Another room: its agent.
  await env.clickRoom('w1');
  assert.equal(env.els.liveagent.value, 'w1');
  assert.equal(s.aborted, true, 'the old stream is let go');
  assert.equal(liveCalls(env).at(-1), '/lever/api/agents/w1/live');
});

test('stale and tooLarge grey the text out; truncated says lines were cut', async () => {
  const hub = hubWith();
  const env = await open(hub);
  const s = hub.streams[0];
  s.push(pane('one'));
  await tick(5);
  s.push(pane('one', { stale: true }));
  await tick(5);
  assert.equal(env.els.livetext.className, 'livetext grey');
  assert.equal(env.els.livenote.textContent, 'The pane cannot be read now. The text here is the last read.');
  s.push(pane('two'));
  await tick(5);
  assert.equal(env.els.livetext.className, 'livetext');
  assert.equal(env.els.livenote.hidden, true);
  s.push(pane('', { tooLarge: true }));
  await tick(5);
  assert.equal(env.els.livetext.textContent, 'two', 'the older text stays');
  assert.equal(env.els.livetext.className, 'livetext grey');
  assert.match(env.els.livenote.textContent, /too large to show/);
  s.push(pane('three', { truncated: true }));
  await tick(5);
  assert.equal(env.els.livetext.className, 'livetext');
  assert.equal(env.els.livenote.textContent, 'Some lines were too long and were cut.');
});

test('gone closes the stream; it opens again only on a new run', async () => {
  const hub = hubWith();
  const env = await open(hub);
  const s = hub.streams[0];
  s.push(pane('hi'));
  s.push('event: gone\ndata: {}\n\n');
  await tick(5);
  assert.equal(s.aborted, true);
  assert.match(env.els.livenote.textContent, /^boss stopped\./);
  assert.equal(env.els.livetext.className, 'livetext grey');
  // The list still says running: no reconnect.
  await env.poll();
  await env.runTimers(200000);
  assert.equal(liveCalls(env).length, 1);
  hub.parts.agents = () => roster([BOSS({ state: 'suspended' }), A('w1')]);
  await env.poll();
  assert.equal(liveCalls(env).length, 1);
  hub.parts.agents = () => roster([BOSS(), A('w1')]);
  await env.poll();
  assert.equal(liveCalls(env).length, 2, 'a new run opens a new stream');
});

test('a 429 backs off rather than reconnecting at once; a fault backs off growing', async () => {
  let answer = { status: 429, body: 'rate' };
  const hub = hubWith({ live: () => answer });
  const env = await open(hub);
  assert.equal(liveCalls(env).length, 1);
  assert.match(env.els.livenote.textContent, /^Too many live views at once: .* Trying again in 15 s\.$/);
  await env.runTimers(10000);
  assert.equal(liveCalls(env).length, 1, 'not at the 5 s of a fault');
  answer = { status: 503, body: 'unavailable' };
  await env.runTimers(15000);
  assert.equal(liveCalls(env).length, 2);
  assert.equal(env.els.livenote.textContent, 'The live output cannot be read now. Trying again in 10 s.', 'the second failure in a row waits longer');
  await env.runTimers(5000);
  assert.equal(liveCalls(env).length, 2);
  answer = { down: true };
  await env.runTimers(10000);
  assert.equal(liveCalls(env).length, 3);
  assert.equal(env.els.livenote.textContent, 'Cannot reach the server. Trying again in 20 s.');
});

test('a 403 is not retried', async () => {
  const hub = hubWith({ live: () => ({ status: 403, body: 'not-allowed' }) });
  const env = await open(hub);
  await env.runTimers(200000);
  await env.poll();
  await env.poll();
  assert.equal(liveCalls(env).length, 1, 'not on a list read either');
  assert.equal(env.els.livenote.textContent, 'Only an operator can watch boss.');
  await click(env.els.livetoggle);
  await click(env.els.tabterm);
  assert.equal(liveCalls(env).length, 2, 'opening the panel again tries once more');
});

test('a stream that ends after frames reconnects after the retry time, quietly; a hidden tab closes it', async () => {
  const hub = hubWith();
  const env = await open(hub);
  hub.streams[0].push(pane('a'));
  await tick(5);
  hub.streams[0].end();
  await tick(5);
  assert.equal(env.els.livenote.hidden, true);
  assert.equal(env.els.livetext.textContent, 'a');
  await env.runTimers(4000);
  assert.equal(liveCalls(env).length, 1);
  await env.runTimers(5000);
  assert.equal(liveCalls(env).length, 2);
  await env.hide();
  assert.equal(hub.streams[1].aborted, true);
  await env.runTimers(200000);
  await env.poll();
  assert.equal(liveCalls(env).length, 2, 'nothing while hidden');
  await env.show();
  assert.equal(liveCalls(env).length, 3);
});

test('an agent that is not running has no stream; the panel says so. Closed, the panel reads nothing', async () => {
  const hub = hubWith({ agents: () => roster([BOSS({ state: 'suspended' }), A('w1')], { newConversation: true }) });
  const env = await open(hub);
  assert.deepEqual(liveCalls(env), []);
  assert.equal(env.els.livenote.textContent, 'boss is asleep: nothing to show.');
  env.els.liveagent.value = 'w1';
  env.els.liveagent.dispatch('change');
  await tick(5);
  assert.deepEqual(liveCalls(env), ['/lever/api/agents/w1/live']);
  await click(env.els.livetoggle);
  assert.equal(env.els.live.hidden, true);
  assert.equal(env.local[LIVE_DOCK_KEY], '0', 'kept on the device');
  assert.equal(hub.streams[0].aborted, true);
  await env.poll();
  assert.equal(liveCalls(env).length, 1);
  await env.clickRoom('w1');
  await click(env.els.tabterm);
  assert.equal(liveCalls(env).length, 2);
});

test('the Terminal tab shows the agent\'s output in place of the chat; on a wide screen it can go beside it', async () => {
  const hub = hubWith();
  const phone = await open(hub, { narrow: true });
  assert.equal(phone.els.live.hidden, true, 'kept beside the chat, but there is no room for it');
  assert.deepEqual(liveCalls(phone), []);
  await click(phone.els.tabterm);
  assert.equal(phone.els.live.className, 'live fill');
  assert.equal(phone.els.live.hidden, false);
  assert.equal(phone.els.liveagent.hidden, true, 'the tab is this agent\'s');
  assert.equal(phone.els.livetoggle.hidden, true);
  assert.deepEqual(liveCalls(phone), ['/lever/api/agents/boss/live']);
  await click(phone.els.tabchat);
  assert.equal(phone.els.live.hidden, true);
  assert.equal(hub.streams[0].aborted, true, 'the chat reads no pane');
  const wide = await open(hub, { local: { [LIVE_DOCK_KEY]: '0' } });
  assert.equal(wide.els.live.hidden, true);
  await click(wide.els.tabterm);
  assert.equal(wide.els.livetoggle.textContent, 'Show beside the chat');
  await click(wide.els.livetoggle);
  assert.equal(wide.els.live.className, 'live dock');
  assert.equal(wide.els.tabchat.attrs['aria-selected'], 'true');
  assert.equal(wide.els.livetoggle.textContent, 'Close');
  assert.equal(wide.local[LIVE_DOCK_KEY], '1');
});

test('the info modal opens from a message and the header, and shows facts as text', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [{ id: 'm1', seq: 1, kind: 'msg', fromKind: 'agent', from: 'boss', text: 'hello', time: new Date().toISOString() }] } }) });
  const env = await open(hub);
  // The message's name carries data-agent (chat.js).
  const who = env.els.list.children[0].children[0].children[0];
  assert.equal(who.attrs['data-agent'], 'boss');
  env.document.dispatch('click', { target: who });
  await tick(5);
  assert.equal(env.els.agentinfo.open, true);
  assert.equal(env.els.infoname.textContent, 'boss');
  assert.equal(env.focused(), env.els.infoclose);
  const facts = env.els.infofacts.children.map((n) => n.textContent);
  assert.equal(facts.length, 20);
  assert.deepEqual(facts.slice(6, 10), ['Context used', '45% (90,000 of 200,000 tokens)', 'Tokens today', '1,234,567']);
  assert.match(env.els.infosub.textContent, /^spawned agent · started by manager at/);
  assert.equal(env.els.infoterm.attrs.href, '/lever/terminal/boss');
  assert.deepEqual(['start', 'suspend', 'restart', 'stop', 'new-conversation'].map((v) => env.els[`info-${v}`].hidden), [false, false, false, true, false], 'the manager has no Stop');
  await click(env.els.infoclose);
  assert.equal(env.els.agentinfo.open, false);
  assert.equal(env.focused(), who, 'the focus goes back');
  // The header's Agent details.
  assert.equal(env.els.about.hidden, false);
  env.document.dispatch('click', { target: env.els.about });
  await tick(5);
  assert.equal(env.els.agentinfo.open, true);
  // A data-agent outside the member list and the messages opens nothing.
  env.els.agentinfo.close();
  const elsewhere = env.document.createElement('span');
  elsewhere.setAttribute('data-agent', 'boss');
  env.document.dispatch('click', { target: elsewhere });
  await tick(5);
  assert.equal(env.els.agentinfo.open, false);
});

test('the info modal: a failed read says so; an absent value is a dash', async () => {
  let info = { status: 503, body: { error: 'unavailable' } };
  const hub = hubWith({ info: () => info });
  const env = await open(hub);
  await click(env.els.liveabout);
  assert.equal(env.els.infonote.textContent, 'Agent details are not available on this instance.');
  env.els.agentinfo.close();
  info = { status: 200, body: { name: 'boss', role: 'manager', state: 'running', rooms: [] } };
  await click(env.els.liveabout);
  assert.equal(env.els.infonote.hidden, true);
  const facts = env.els.infofacts.children.map((n) => n.textContent);
  assert.equal(facts[facts.indexOf('Model') + 1], DASH);
  assert.equal(facts[facts.indexOf('Context used') + 1], DASH);
});

test('a worker\'s restart: asked, posted, followed by its status; the buttons wait meanwhile', async () => {
  let polls = 0;
  const hub = hubWith({ status: (name, body) => (++polls < 3 ? { status: 200, body: { state: 'running' } } : { status: 200, body: { state: 'ok' }, seen: body }) });
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  assert.equal(env.els.liveagent.value, 'w1');
  assert.equal(env.els['live-stop'].hidden, false);
  assert.equal(env.els['live-start'].disabled, true, 'running: nothing to start');
  await click(env.els['live-restart']);
  assert.deepEqual(env.confirms, ['Restart w1? It gets a new container on the same conversation.']);
  assert.deepEqual(verbCalls(env).map((c) => [c.path, c.body]), [['/lever/api/agents/w1/restart', {}]]);
  assert.equal(verbCalls(env)[0].headers['Content-Type'], 'application/json');
  assert.equal(env.els['live-suspend'].disabled, true, 'one change at a time');
  assert.equal(env.els.livemsg.textContent, 'restarting w1…');
  for (let i = 0; i < 3; i++) await env.runTimers(3000);
  assert.deepEqual(env.calls.filter((c) => c.path === '/lever/api/agents/w1/status').map((c) => c.body), [{ id: 'run1' }, { id: 'run1' }, { id: 'run1' }]);
  assert.equal(env.els.livemsg.textContent, 'w1 restarted on the same conversation.');
  assert.equal(env.els.livemsg.className, 'agentmsg');
  assert.equal(env.els['live-suspend'].disabled, false);
});

test('a declined confirm sends nothing; a button the state does not allow sends nothing', async () => {
  const hub = hubWith();
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  env.confirmAnswers.push(false);
  await click(env.els['live-stop']);
  assert.equal(env.confirms.length, 1);
  assert.deepEqual(verbCalls(env), []);
  await click(env.els['live-start']);
  assert.equal(env.confirms.length, 1, 'start on a running agent is not even asked');
  assert.deepEqual(verbCalls(env), []);
});

test('Start on a stopped worker says it is a new conversation, before and after', async () => {
  const hub = hubWith({ agents: () => roster([BOSS(), A('w1', { state: 'stopped' })]), verb: () => ({ status: 200, body: { state: 'ok' } }) });
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  await click(env.els['live-start']);
  assert.match(env.confirms[0], /^w1 was stopped, so Start begins a new conversation\./);
  assert.equal(env.els.livemsg.textContent, 'w1 started on a new conversation; what the stop left is saved on the host.');
});

test('refusals show fixed text: phase-changed, already-halted, rate-limited with its wait', async () => {
  let answer = { status: 409, body: { error: 'refused', reason: 'phase-changed' } };
  const hub = hubWith({ verb: () => answer });
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  await click(env.els['live-suspend']);
  assert.equal(env.els.livemsg.textContent, "w1's state changed meanwhile; nothing was changed. Look again and retry.");
  assert.equal(env.els.livemsg.className, 'agentmsg bad');
  answer = { status: 409, body: { error: 'refused', reason: 'already-halted' } };
  await click(env.els['live-stop']);
  assert.equal(env.els.livemsg.textContent, 'w1 already is stopped; nothing was changed.');
  answer = { status: 429, body: { error: 'rate-limited' }, headers: { 'Retry-After': '4' } };
  await click(env.els['live-suspend']);
  assert.equal(env.els.livemsg.textContent, 'Too many changes in a short time; try again in 4 s.');
  answer = { status: 200, body: { state: 'failed', error: 'refused', reason: 'session-limit' } };
  await click(env.els['live-new-conversation']);
  assert.match(env.els.livemsg.textContent, /`lever worker session delete w1 SESSION` on the host makes room/);
});

test('the manager: no Stop; New conversation goes to the lifecycle route, never the old one; mid-turn is asked again', async () => {
  const seen = [];
  const hub = hubWith({
    agents: () => roster([BOSS({ activity: 'working' }), A('w1')], { newConversation: true }),
    verb: (name, verb, body) => {
      seen.push([name, verb, body]);
      return body.force ? { status: 202, body: { state: 'starting', id: 'r9' } } : { status: 409, body: { error: 'busy' } };
    },
    status: () => ({ status: 200, body: { state: 'ok', backup: '20261019T054104Z' } }),
  });
  const env = await open(hub);
  assert.equal(env.els['live-stop'].hidden, true);
  await click(env.els['live-new-conversation']);
  assert.match(env.confirms[0], /^Start boss on a new conversation\? lever backs up the current one .* boss is working now: its turn is cut off\.$/);
  assert.equal(env.confirms[1], 'boss is in the middle of a turn. Interrupt it and start a new conversation anyway?');
  assert.deepEqual(seen, [['boss', 'new-conversation', {}], ['boss', 'new-conversation', { force: true }]]);
  await env.runTimers(3000);
  assert.match(env.els.livemsg.textContent, /^boss is on a new conversation\. The old one is backup 20261019T054104Z/);
  assert.equal(env.count('POST', '/lever/api/new-conversation'), 0);
  // Declined at the second question: nothing forced.
  seen.length = 0;
  env.confirmAnswers.push(true, false);
  await click(env.els['live-suspend']);
  assert.deepEqual(seen, [['boss', 'suspend', {}]]);
  assert.equal(env.els.livemsg.hidden, true);
});

test('the manager\'s buttons: suspend asks with the way back; a start on a suspended manager', async () => {
  const hub = hubWith({ agents: () => roster([BOSS({ state: 'suspended' }), A('w1')], { newConversation: true }), verb: () => ({ status: 200, body: { state: 'ok' } }) });
  const env = await open(hub);
  assert.deepEqual(['start', 'suspend', 'restart', 'new-conversation'].map((v) => env.els[`live-${v}`].disabled), [false, true, true, false]);
  await click(env.els['live-start']);
  assert.equal(env.confirms[0], 'Start boss? It continues its conversation.');
  assert.equal(env.els.livemsg.textContent, 'boss is starting.');
});

test('a run whose status is never known ends with a note at the deadline; a 429 keeps waiting, longer', async () => {
  let answer = { status: 429, body: { error: 'rate-limited' } };
  const hub = hubWith({ status: () => answer });
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  const reads = () => env.calls.filter((c) => c.path === '/lever/api/agents/w1/status').length;
  const real = Date.now;
  let skew = 0;
  Date.now = () => real() + skew;
  try {
    await click(env.els['live-restart']);
    await env.runTimers(3000);
    assert.equal(reads(), 1);
    // A 429 is not an end: the next read waits twice as long.
    await env.runTimers(3000);
    assert.equal(reads(), 1);
    await env.runTimers(6000);
    assert.equal(reads(), 2);
    answer = { status: 200, body: { state: 'running' } };
    await env.runTimers(12000);
    assert.equal(reads(), 3);
    await env.runTimers(3000);
    assert.equal(reads(), 4, 'an answer brings the wait back to 3 s');
    assert.equal(env.els.livemsg.textContent, 'restarting w1…');
    // However many reads, the wait ends at the deadline.
    skew = POLL_DEADLINE_MS + 1000;
    await env.runTimers(3000);
    assert.match(env.els.livemsg.textContent, /lost track of the change to w1/);
    assert.equal(env.els['live-restart'].disabled, false);
  } finally {
    Date.now = real;
  }
});

test('a configured room: the panel shows a running agent of it, once its members are closed', async () => {
  const hub = hubWith({
    agents: () => roster([BOSS(), A('w1', { state: 'suspended' }), A('w2')]),
    rooms: () => ({ status: 200, body: { rooms: [{ id: CORE, name: 'core', shape: 'group', source: 'config', canPost: true,
      members: [{ kind: 'agent', name: 'w1', state: 'suspended' }, { kind: 'agent', name: 'w2', state: 'running' }, ME] }] } }),
  });
  const env = await open(hub, { store: { 'lever-chat-open': CORE } });
  assert.equal(env.els.live.hidden, true, 'the members have the column');
  assert.deepEqual(liveCalls(env), []);
  await click(env.els.showmembers);
  assert.equal(env.els.live.className, 'live dock');
  assert.equal(env.els.liveagent.value, 'w2');
  assert.deepEqual(liveCalls(env), ['/lever/api/agents/w2/live']);
});

test('a chat with another instance\'s agent alone has no local agent\'s output beside it', async () => {
  const PAIR = `22222222-3333-4444-8555-666666666666.r${'0'.repeat(31)}1`; // owned by the agent's instance
  const hub = hubWith({ rooms: () => ({ status: 200, body: { rooms: [{ id: PAIR, name: 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef', shape: 'group', source: 'hub', shared: true, canPost: true,
    members: [ME, { kind: 'agent', name: 'boss', instance: '22222222-3333-4444-8555-666666666666', instanceName: 'lab' }] }] } }) });
  const env = await open(hub, { store: { 'lever-chat-open': PAIR } });
  assert.equal(env.els.room.textContent, 'boss');
  assert.equal(env.els.live.hidden, true);
  await click(env.els.tabterm);
  assert.equal(env.els.live.hidden, true);
  assert.deepEqual(liveCalls(env), []);
});

test('a panel that loads after the lists were read asks for them, and shows at once', async () => {
  const hub = hubWith();
  const env = await load(hub, { store: { 'lever-chat-open': ROOM.boss }, local: { [LIVE_DOCK_KEY]: '1' } });
  assert.deepEqual(liveCalls(env), []);
  await import('./agentpanel.js?late=1');
  await tick(5);
  assert.ok(env.roomEvents.some((e) => e.type === 'lever:room-request'));
  assert.equal(env.els.live.hidden, false);
  assert.deepEqual(liveCalls(env), ['/lever/api/agents/boss/live']);
});

test('the script holds no outside URL and writes no markup', async () => {
  const { readFileSync } = await import('node:fs');
  const src = readFileSync(new URL('./agentpanel.js', import.meta.url), 'utf8');
  assert.doesNotMatch(src, /https?:|\/\/[a-z]/i);
  assert.doesNotMatch(src, /innerHTML|outerHTML|insertAdjacentHTML|\.href\s*=/);
});

test('a finished press asks chat.js to read the lists again', async () => {
  const hub = hubWith({ verb: () => ({ status: 200, body: { state: 'ok' } }) });
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  const before = env.count('GET', '/lever/api/agents');
  await click(env.els['live-restart']);
  assert.ok(env.roomEvents.some((e) => e.type === 'lever:reload'));
  await env.runTimers(2000);
  assert.ok(env.count('GET', '/lever/api/agents') > before, 'the list is read again');
});

test('a refused status read ends the wait with its text', async () => {
  const hub = hubWith({ status: () => ({ status: 403, body: { error: 'not-allowed' } }) });
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  await click(env.els['live-restart']);
  await env.runTimers(3000);
  await env.runTimers(3000);
  assert.equal(env.calls.filter((c) => c.path === '/lever/api/agents/w1/status').length, 1);
  assert.equal(env.els.livemsg.textContent, 'Only an operator can do this.');
});

test('after gone, a list that still says running a while later is a new run', async () => {
  const hub = hubWith();
  const env = await open(hub);
  hub.streams[0].push('event: gone\ndata: {}\n\n');
  await tick(5);
  await env.poll();
  assert.equal(liveCalls(env).length, 1);
  const real = Date.now;
  Date.now = () => real() + 60000;
  try {
    await env.poll();
  } finally {
    Date.now = real;
  }
  assert.equal(liveCalls(env).length, 2);
});

// ---- review fixes --------------------------------------------------------

test('sseParser: a long line in many small chunks, and a CRLF split across them, read as one', () => {
  const got = [];
  const p = sseParser((type, data) => got.push([type, data]));
  const text = 'x'.repeat(5000);
  p.push('event: pane\r');
  p.push('\ndata: ');
  for (let i = 0; i < text.length; i += 7) assert.equal(p.push(text.slice(i, i + 7)), true);
  p.push('\r');
  p.push('\n\r\n');
  p.push('data: b\n\n');
  assert.deepEqual(got, [['pane', text], ['message', 'b']]);
});

test('confirmText names the waiting messages of a new conversation, only when there are some', () => {
  assert.equal(queuedText(3), ' 3 waiting messages will be delivered to the new conversation.');
  assert.equal(queuedText(1), ' 1 waiting message will be delivered to the new conversation.');
  for (const q of [0, undefined, -1, 1.5, '3']) assert.equal(queuedText(q), '');
  assert.equal(confirmText('new-conversation', W('running'), 3),
    'Start a new conversation for ci-fixer? The current one is saved on the host first. 3 waiting messages will be delivered to the new conversation.');
  assert.equal(confirmText('new-conversation', W('running'), 0), 'Start a new conversation for ci-fixer? The current one is saved on the host first.');
  assert.match(confirmText('new-conversation', M('running', { activity: 'working' }), 2), /2 waiting messages will be delivered to the new conversation\. boss is working now/);
});

test('refusalText: not-a-worker, revoked and bad-session have fixed sentences', () => {
  const w = W('running');
  assert.equal(refusalText('start', w, 403, { error: 'refused', reason: 'not-a-worker' }), 'ci-fixer is not an agent lever can change from here; nothing was changed.');
  assert.match(refusalText('start', w, 403, { error: 'refused', reason: 'revoked' }), /^ci-fixer's identity is revoked, so lever will not change it; nothing was changed\./);
  assert.equal(refusalText('new-conversation', w, 400, { error: 'refused', reason: 'bad-session' }), "lever could not name ci-fixer's new conversation; nothing was changed. Try again.");
});

test('New conversation reads the info (kept 5 s) and says how many messages wait', async () => {
  let queued = 2;
  const hub = hubWith({ info: (name) => ({ status: 200, body: { ...INFO, name, queued } }), verb: () => ({ status: 200, body: { state: 'ok' } }) });
  const env = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  const infos = () => env.count('GET', '/lever/api/agents/w1/info');
  env.confirmAnswers.push(false);
  await click(env.els['live-new-conversation']);
  assert.equal(infos(), 1);
  assert.match(env.confirms[0], / 2 waiting messages will be delivered to the new conversation\.$/);
  assert.deepEqual(verbCalls(env), [], 'declined: nothing sent');
  // Read again within 5 s: the kept answer.
  queued = 0;
  env.confirmAnswers.push(false);
  await click(env.els['live-new-conversation']);
  assert.equal(infos(), 1);
  assert.match(env.confirms[1], /2 waiting messages/);
  // Later, a new read; none waiting: not named.
  const real = Date.now;
  Date.now = () => real() + 6000;
  try {
    await click(env.els['live-new-conversation']);
  } finally {
    Date.now = real;
  }
  assert.equal(infos(), 2);
  assert.equal(env.confirms[2], 'Start a new conversation for w1? The current one is saved on the host first.');
  assert.equal(verbCalls(env).length, 1);
  // An info that cannot be read leaves the count out, and the verb is still asked.
  hub.parts.info = () => ({ status: 503, body: { error: 'unavailable' } });
  const e2 = await open(hub, { store: { 'lever-chat-open': ROOM.w1 } });
  e2.confirmAnswers.push(false);
  await click(e2.els['live-new-conversation']);
  assert.equal(e2.confirms[0], 'Start a new conversation for w1? The current one is saved on the host first.');
});

test('closing the info goes back to the header\'s Agent details when its opener is gone', async () => {
  let n = 1;
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [{ id: `m${n}`, seq: n, kind: 'msg', fromKind: 'agent', from: 'boss', text: 'hello', time: new Date().toISOString() }] } }) });
  const env = await open(hub);
  const who = env.els.list.children[0].children[0].children[0];
  env.document.dispatch('click', { target: who });
  await tick(5);
  assert.equal(env.els.agentinfo.open, true);
  // A new message draws the log again: the name that opened it is gone.
  who.remove();
  await click(env.els.infoclose);
  assert.equal(env.focused(), env.els.about);
});

test('senders are keyboard controls for an operator: Enter or Space opens the info', async () => {
  const hub = hubWith({ history: () => ({ status: 200, body: { messages: [{ id: 'm1', seq: 1, kind: 'msg', fromKind: 'agent', from: 'boss', text: 'hi', time: new Date().toISOString() }] } }) });
  const env = await open(hub);
  const who = env.els.list.children[0].children[0].children[0];
  assert.deepEqual([who.attrs.role, who.attrs.tabindex], ['button', '0']);
  let prevented = 0;
  env.document.dispatch('keydown', { target: who, key: 'Enter', preventDefault: () => prevented++ });
  await tick(5);
  assert.equal(env.els.agentinfo.open, true);
  assert.equal(prevented, 1);
  env.els.agentinfo.close();
  await tick(5);
  env.document.dispatch('keydown', { target: who, key: ' ', preventDefault: () => prevented++ });
  await tick(5);
  assert.equal(env.els.agentinfo.open, true);
  assert.equal(prevented, 2);
  env.els.agentinfo.close();
  await tick(5);
  env.document.dispatch('keydown', { target: who, key: 'a', preventDefault: () => prevented++ });
  await tick(5);
  assert.equal(env.els.agentinfo.open, false);
  // A contact's are plain names.
  const c = await open(hubWith({ history: hub.parts.history, agents: () => roster([BOSS(), A('w1')], { tier: 'contact', handle: 'c', login: 'c@x' }) }));
  const m = c.els.list.children[0].children[0].children[0];
  assert.equal(m.attrs['data-agent'], 'boss');
  assert.deepEqual([m.attrs.role, m.attrs.tabindex], [undefined, undefined]);
});

test('a stream that ends soon after it opened backs off growing, frames or not; one that lasted reconnects in 5 s', async () => {
  const hub = hubWith();
  const env = await open(hub);
  const real = Date.now;
  let skew = 0;
  Date.now = () => real() + skew;
  try {
    for (const [i, wait] of [[0, 5000], [1, 10000], [2, 20000]]) {
      hub.streams[i].push(pane('a'));
      await tick(5);
      hub.streams[i].end();
      await tick(5);
      await env.runTimers(wait - 1);
      assert.equal(liveCalls(env).length, i + 1, `not before ${wait} ms`);
      await env.runTimers(wait);
      assert.equal(liveCalls(env).length, i + 2);
    }
    // One that lasts 30 s: back to the server's retry time.
    hub.streams[3].push(pane('a'));
    await tick(5);
    skew = LIVE_SHORT_MS + 1000;
    hub.streams[3].push(pane('b'));
    await tick(5);
    hub.streams[3].end();
    await tick(5);
    await env.runTimers(5000);
    assert.equal(liveCalls(env).length, 5);
  } finally {
    Date.now = real;
  }
});

test('the live panel width keeps the chat its share and never goes narrow', () => {
  assert.equal(clampLiveWidth(600, 2560), 600);
  assert.equal(clampLiveWidth(5000, 2560), 2560 - LIVE_CHAT_MIN);
  assert.equal(clampLiveWidth(100, 2560), LIVE_W_MIN);
  assert.equal(clampLiveWidth(900, 1200), 1200 - LIVE_CHAT_MIN);
  // a window too narrow for both: the minimum wins
  assert.equal(clampLiveWidth(900, 600), LIVE_W_MIN);
  for (const bad of [NaN, 'x', -5, 0, undefined, null]) assert.equal(clampLiveWidth(bad, 2000), LIVE_W_DEFAULT);
  assert.equal(clampLiveWidth(500.6, 2000), 501);
});

test('the live panel width is kept on the device, and a broken store is no error', () => {
  const m = new Map();
  const store = { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, v) };
  assert.equal(savedLiveWidth(store), 0);
  saveLiveWidth(store, 612.4);
  assert.equal(m.get(LIVE_W_KEY), '612');
  assert.equal(savedLiveWidth(store), 612);
  m.set(LIVE_W_KEY, 'junk');
  assert.equal(savedLiveWidth(store), 0);
  const broken = { getItem() { throw new Error('denied'); }, setItem() { throw new Error('full'); } };
  assert.equal(savedLiveWidth(broken), 0);
  assert.doesNotThrow(() => saveLiveWidth(broken, 500));
});

test('dragging the grip sets the live panel width, keeps it, and a narrower window shrinks it', async () => {
  const env = await open(hubWith());
  const grip = env.document.getElementById('livegrip');
  const live = env.document.getElementById('live');
  assert.equal(live.style['--livew'], `${LIVE_W_DEFAULT}px`);
  // drag 200 px to the left from the default: 200 px wider
  grip.dispatch('pointerdown', { button: 0, clientX: 900, pointerId: 1, preventDefault() {} });
  grip.dispatch('pointermove', { clientX: 700 });
  assert.equal(live.style['--livew'], `${LIVE_W_DEFAULT + 200}px`);
  assert.equal(env.local[LIVE_W_KEY], undefined, 'nothing is stored until the drag ends');
  grip.dispatch('pointerup', {});
  assert.equal(env.local[LIVE_W_KEY], String(LIVE_W_DEFAULT + 200));
  // too far: the chat keeps its share (the window here is 1400 wide)
  grip.dispatch('pointerdown', { button: 0, clientX: 900, pointerId: 1, preventDefault() {} });
  grip.dispatch('pointermove', { clientX: -5000 });
  grip.dispatch('pointerup', {});
  assert.equal(live.style['--livew'], `${1400 - LIVE_CHAT_MIN}px`);
  // the keys: the arrow keys move it, Enter resets it
  const key = (k) => grip.dispatch('keydown', { key: k, preventDefault() {} });
  key('Home');
  assert.equal(live.style['--livew'], `${LIVE_W_MIN}px`);
  key('ArrowLeft');
  assert.equal(live.style['--livew'], `${LIVE_W_MIN + 24}px`);
  key('Enter');
  assert.equal(live.style['--livew'], `${LIVE_W_DEFAULT}px`);
  assert.equal(env.local[LIVE_W_KEY], String(LIVE_W_DEFAULT));
});

test('a saved live panel width is used on load, and is clamped to the window', async () => {
  const env = await open(hubWith(), { local: { [LIVE_W_KEY]: '700' } });
  assert.equal(env.document.getElementById('live').style['--livew'], '700px');
  const env2 = await open(hubWith(), { local: { [LIVE_W_KEY]: '5000' } });
  assert.equal(env2.document.getElementById('live').style['--livew'], `${1400 - LIVE_CHAT_MIN}px`);
});

test('under a front\'s path prefix the live stream and the terminal link stay under it', async () => {
  const inner = hubWith();
  const env = await open((method, path, body) => (path.startsWith('/s/one/lever/') ? inner(method, path.slice('/s/one'.length), body) : { status: 404, body: '' }), { path: '/s/one/lever/chat' });
  assert.equal(env.els.liveterm.attrs.href, '/s/one/lever/terminal/boss');
  assert.equal(inner.streams.length, 1);
  assert.ok(env.calls.every((c) => c.path.startsWith('/s/one/lever/')), env.calls.map((c) => c.path).join(' '));
});
