// The framed terminal's session: how it opens, ends, waits and pauses.
import { test } from 'node:test';
import assert from 'node:assert/strict';

let n = 0;
const tick = async () => {
  for (let i = 0; i < 10; i++) await Promise.resolve();
};

// load runs the script for w1 with a fake page, clock and network.
async function load(status = 200) {
  const env = { now: 0, timers: [], socks: [], fetches: [], written: [], status };
  const els = {};
  const el = (id) => (els[id] ??= { hidden: false, textContent: '', attrs: {}, clientWidth: 0, setAttribute(k, v) { this.attrs[k] = v; }, querySelector: () => null });
  const on = {};
  const set = (k, v) => Object.defineProperty(globalThis, k, { value: v, configurable: true, writable: true });
  set('document', { getElementById: el, visibilityState: 'visible', addEventListener: (k, f) => { on[k] = f; } });
  set('location', { pathname: '/lever/embed/terminal/w1', host: 'lab.example' });
  set('Terminal', class { constructor(o) { env.options = o; this.options = o; } open() {} resize(c, r) { env.size = [c, r]; } write(b) { env.written.push(b); } });
  set('ResizeObserver', class { observe() {} });
  set('requestAnimationFrame', () => {});
  set('setTimeout', (f, ms) => env.timers.push({ f, at: env.now + ms }));
  set('clearTimeout', (id) => { if (env.timers[id - 1]) env.timers[id - 1].f = null; });
  Date.now = () => env.now;
  set('fetch', async (url) => {
    env.fetches.push(url);
    return { status: env.status, json: async () => ({ ticket: 'T'.repeat(43), cols: 100, rows: 30 }) };
  });
  set('WebSocket', class { constructor(url, p) { this.url = url; this.p = p; env.socks.push(this); } close() { this.closed = true; } });
  env.els = els;
  env.wait = async (ms) => {
    env.now += ms;
    for (const t of [...env.timers]) {
      const f = t.f;
      if (f && t.at <= env.now) {
        t.f = null;
        f();
      }
    }
    await tick();
  };
  env.visible = async (v) => {
    document.visibilityState = v ? 'visible' : 'hidden';
    on.visibilitychange();
    await tick();
  };
  await import(`./embedterm.js?${n++}`);
  await tick();
  return env;
}
const real = { setTimeout, clearTimeout, now: Date.now };
test.afterEach(() => {
  globalThis.setTimeout = real.setTimeout;
  globalThis.clearTimeout = real.clearTimeout;
  Date.now = real.now;
  delete globalThis.document;
});

test('it opens with a watch ticket, takes no input, and draws', async () => {
  const env = await load();
  assert.deepEqual(env.fetches, ['/lever/api/agents/w1/watch']);
  const [s] = env.socks;
  assert.equal(s.url, 'wss://lab.example/lever/api/agents/w1/terminal/ws');
  assert.equal(env.options.disableStdin, true);
  s.onopen();
  assert.equal(env.els.status.textContent, 'Watching, live');
  s.onmessage({ data: new ArrayBuffer(3) });
  s.onmessage({ data: '{"type":"state","cols":90,"rows":20}' });
  s.onmessage({ data: 'not json' });
  assert.equal(env.written.length, 1);
  assert.deepEqual(env.size, [90, 20]);
  assert.equal(env.els.open.attrs.href, '/lever/go/w1/terminal');
});

test('a session that ends opens again, later each time; too much output stops it', async () => {
  const env = await load();
  for (const wait of [1000, 2000, 4000]) {
    env.socks.at(-1).onopen();
    env.socks.at(-1).onclose({ reason: 'resized' });
    const had = env.socks.length;
    await env.wait(wait - 1);
    assert.equal(env.socks.length, had);
    await env.wait(1);
    assert.equal(env.socks.length, had + 1);
  }
  const s = env.socks.at(-1);
  s.onopen();
  await env.wait(20000);
  s.onclose({ reason: 'too fast' });
  const had = env.fetches.length;
  await env.wait(3600000);
  assert.equal(env.fetches.length, had);
  assert.match(env.els.note.textContent, /too fast/);
});

test('a refusal says why and is not tried again, but for a stopped agent', async () => {
  for (const [status, more] of [[401, 0], [403, 0], [404, 0], [409, 1], [501, 0]]) {
    const env = await load(status);
    assert.equal(env.els.status.textContent, 'Closed', String(status));
    assert.equal(env.socks.length, 0);
    await env.wait(30000);
    assert.equal(env.fetches.length, 1 + more, String(status));
  }
});

test('hidden for a while it closes; seen again it opens', async () => {
  const env = await load();
  env.socks[0].onopen();
  await env.visible(false);
  await env.wait(29999);
  assert.equal(env.socks[0].closed, undefined);
  await env.wait(1);
  assert.equal(env.socks[0].closed, true);
  await env.wait(3600000);
  assert.equal(env.fetches.length, 1);
  await env.visible(true);
  assert.equal(env.fetches.length, 2);
});
