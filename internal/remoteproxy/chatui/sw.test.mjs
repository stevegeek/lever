import test from 'node:test';
import assert from 'node:assert/strict';

const R1 = '3f2a6c1e-8b4d-4a2f-9c3e-1d2b3c4d5e6f.r0123456789abcdef0123456789abcdef';
const R2 = '3f2a6c1e-8b4d-4a2f-9c3e-1d2b3c4d5e6f.rfedcba9876543210fedcba9876543210';
const R3 = '3f2a6c1e-8b4d-4a2f-9c3e-1d2b3c4d5e6f.r00000000000000000000000000000000';

const ROOMS = [
  { id: R1, name: 'direct', shape: 'direct', members: [{ kind: 'agent', name: 'w1' }, { kind: 'user', handle: 'op' }] },
  { id: R2, name: 'core', shape: 'group', members: [] },
  { id: R3, name: '<b>', shape: 'group', members: [] },
];

let loads = 0;
// loadSW runs sw.js against a fake worker global.
async function loadSW({ agents = [{ name: 'w1', access: 'message' }, { name: 'w2', access: 'see' }], rooms = ROOMS, fetchFails = false, windows = [] } = {}) {
  const env = { shown: [], opened: [], posted: [], focused: 0, fetches: [], listeners: {} };
  globalThis.self = {
    addEventListener: (t, f) => (env.listeners[t] = f),
    registration: { showNotification: async (title, o) => env.shown.push({ title, o }) },
    clients: {
      matchAll: async () => windows.map((url) => ({ url, postMessage: (m) => env.posted.push(m), focus: async () => env.focused++ })),
      openWindow: async (u) => env.opened.push(u),
    },
  };
  globalThis.fetch = async (path) => {
    env.fetches.push(path);
    if (fetchFails) throw new Error('network');
    return { ok: true, json: async () => (path === '/lever/api/rooms' ? { rooms } : { agents }) };
  };
  await import(`./sw.js?load=${++loads}`);
  env.push = async (raw) => {
    let done;
    env.listeners.push({ data: raw === undefined ? null : { json: () => JSON.parse(raw) }, waitUntil: (p) => (done = p) });
    await done;
  };
  env.click = async (data) => {
    let done, closed = false;
    env.listeners.notificationclick({ notification: { data, close: () => (closed = true) }, waitUntil: (p) => (done = p) });
    await done;
    return closed;
  };
  return env;
}

test('a room push names a listed room and carries no text', async () => {
  const env = await loadSW();
  await env.push(`{"v":1,"room":"${R1}"}`);
  assert.equal(env.shown[0].title, 'New message from w1');
  assert.equal(env.shown[0].o.tag, R1);
  assert.deepEqual(env.shown[0].o.data, { room: R1 });
  assert.equal(env.shown[0].o.body, undefined);
  assert.deepEqual(env.fetches, ['/lever/api/rooms']);
  env.shown.length = 0;
  await env.push(`{"v":1,"room":"${R2}"}`);
  assert.equal(env.shown[0].title, 'New message in core');
});

test('a room the login never opened is not named', async () => {
  for (const id of [R1, R2]) {
    const env = await loadSW();
    await env.push(`{"v":1,"room":"${id}","new":true}`);
    assert.equal(env.shown[0].title, 'New message in a room you have not opened');
    assert.deepEqual(env.shown[0].o.data, { room: id });
    assert.deepEqual(env.fetches, []);
  }
});

test('anything else shows the plain text', async () => {
  for (const raw of [`{"v":1,"room":"${R3}"}`, '{"v":1,"room":"3f2a6c1e-8b4d-4a2f-9c3e-1d2b3c4d5e6f.r11111111111111111111111111111111"}',
    `{"v":2,"room":"${R1}"}`, '{"v":1,"room":"../x"}', '{"v":1,"agent":"w1"}', 'not json', undefined]) {
    const env = await loadSW();
    await env.push(raw);
    assert.equal(env.shown[0].title, 'New message', String(raw));
  }
  const down = await loadSW({ fetchFails: true });
  await down.push(`{"v":1,"room":"${R1}"}`);
  assert.equal(down.shown[0].title, 'New message');
});

test('a waiting push says the agent waits, and nothing more', async () => {
  const env = await loadSW();
  await env.push('{"v":1,"agent":"w1","kind":"waiting"}');
  assert.equal(env.shown[0].title, 'w1 is waiting for you');
  assert.deepEqual(env.shown[0].o.data, { agent: 'w1' });
  assert.equal(env.shown[0].o.body, undefined);
  for (const raw of ['{"v":1,"agent":"nobody","kind":"waiting"}', '{"v":1,"agent":"w2","kind":"waiting"}']) {
    const other = await loadSW();
    await other.push(raw);
    assert.equal(other.shown[0].title, 'An agent is waiting for you', raw);
  }
});

test('a question push names an agent of a listed room, and nothing of the question', async () => {
  const env = await loadSW({ rooms: [...ROOMS.slice(0, 2), { id: R3, shape: 'group', members: [{ kind: 'agent', name: 'builder' }] }] });
  await env.push(`{"v":1,"room":"${R1}","agent":"w1","kind":"question"}`);
  await env.push(`{"v":1,"room":"${R3}","agent":"builder","kind":"question"}`);
  await env.push(`{"v":1,"room":"${R1}","agent":"nobody","kind":"question"}`);
  assert.deepEqual(env.shown.map((s) => s.title), ['w1 is waiting for an answer in its terminal', 'builder is waiting for an answer in its terminal', 'An agent is waiting for an answer in its terminal']);
  assert.deepEqual(env.shown[0].o.data, { room: R1 });
  assert.notEqual(env.shown[0].o.tag, R1); // it does not replace a message's
  assert.equal(env.shown[0].o.body, undefined);
  const down = await loadSW({ fetchFails: true });
  await down.push(`{"v":1,"room":"${R1}","agent":"w1","kind":"question"}`);
  assert.equal(down.shown[0].title, 'An agent is waiting for an answer in its terminal');
});

test('a refused credential is told of beside a question', async () => {
  const env = await loadSW();
  await env.push(`{"v":1,"room":"${R1}","agent":"w1","kind":"question"}`);
  await env.push(`{"v":1,"room":"${R1}","agent":"w1","kind":"refused"}`);
  await env.push(`{"v":1,"room":"${R1}","agent":"nobody","kind":"refused"}`);
  assert.deepEqual(env.shown.slice(1).map((s) => s.title), ['w1 can’t work: its Claude login was refused', 'An agent can’t work: its Claude login was refused']);
  assert.deepEqual(env.shown[1].o.data, { room: R1 });
  assert.notEqual(env.shown[1].o.tag, env.shown[0].o.tag);
  assert.equal(env.shown[1].o.body, undefined);
});

test('a tap focuses an open chat or opens one', async () => {
  let env = await loadSW({ windows: ['https://mac.ts.net/lever/chat'] });
  assert.equal(await env.click({ room: R1 }), true);
  assert.deepEqual(env.posted, [{ room: R1 }]);
  assert.equal(env.focused, 1);
  assert.equal(env.opened.length, 0);
  env = await loadSW();
  await env.click({ room: R1 });
  assert.deepEqual(env.opened, [`/lever/chat#room=${R1}`]);
  env = await loadSW();
  await env.click({ agent: 'w1' });
  assert.deepEqual(env.opened, ['/lever/chat#agent=w1']);
  env = await loadSW();
  await env.click({ room: '../evil', agent: '../evil' });
  assert.deepEqual(env.opened, ['/lever/chat']);
});

test('a tap focuses only an open chat page, not another lever page', async () => {
  const env = await loadSW({ windows: ['https://mac.ts.net/lever/chatx', 'https://mac.ts.net/agents', 'not a url'] });
  await env.click({ room: R1 });
  assert.equal(env.focused, 0);
  assert.deepEqual(env.posted, []);
  assert.deepEqual(env.opened, [`/lever/chat#room=${R1}`]);
});
