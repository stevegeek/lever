import test from 'node:test';
import assert from 'node:assert/strict';
import { anyUnread } from './embedunread.js';

test('anyUnread: one yes or no, and nothing for an answer that is no list', () => {
  assert.equal(anyUnread({ rooms: [] }), false);
  assert.equal(anyUnread({ rooms: [{ unread: 0 }, {}, null, { unread: '3' }, { unread: -1 }] }), false);
  assert.equal(anyUnread({ rooms: [{}, { unread: 1 }] }), true);
  for (const b of [null, 7, 'x', {}, { rooms: {} }]) assert.equal(anyUnread(b), null);
});

// The page with a fake site around it, a stream and a clock.
test('the site hears a change once, and the same word only at the tick', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout', 'setInterval', 'Date'] });
  const got = [];
  const streams = [];
  const on = {};
  let unread = 0;
  let status = 200;
  let reads = 0;
  const settle = () => new Promise((r) => setImmediate(r));
  const pass = async (ms) => {
    t.mock.timers.tick(ms);
    await settle();
    await settle();
  };
  const was = {};
  const set = (o) => {
    for (const [k, v] of Object.entries(o)) {
      was[k] = Object.getOwnPropertyDescriptor(globalThis, k);
      Object.defineProperty(globalThis, k, { value: v, configurable: true, writable: true });
    }
  };
  t.after(() => {
    for (const [k, d] of Object.entries(was)) if (d) Object.defineProperty(globalThis, k, d); else delete globalThis[k];
  });
  const doc = { visibilityState: 'visible', querySelector: () => ({ content: 'https://a.example https://b.example' }), addEventListener: (n, f) => { on[n] = f; } };
  set({
    document: doc,
    window: { parent: { postMessage: (m, to) => got.push([m.unread, to]) } },
    location: { pathname: '/s/x/lever/embed/unread' },
    fetch: async (url) => {
      assert.equal(url, '/s/x/lever/api/rooms');
      reads++;
      return { ok: status === 200, json: async () => ({ rooms: [{ unread }] }) };
    },
    EventSource: class {
      static CLOSED = 2;
      constructor() { this.readyState = 1; this.on = {}; streams.push(this); }
      addEventListener(n, f) { this.on[n] = f; }
      close() { this.readyState = 2; }
    },
  });
  const words = () => got.splice(0).filter(([, to]) => to === 'https://a.example').map(([v]) => v);
  await import('./embedunread.js?page');
  await settle();
  await settle();
  assert.deepEqual(got, [[false, 'https://a.example'], [false, 'https://b.example']], 'each listed site, at once');
  words();
  // A busy chat with nothing unread: the list is read, and nothing is said.
  for (let i = 0; i < 5; i++) {
    streams[0].on.update();
    streams[0].on.update();
    await pass(1500);
  }
  assert.equal(reads, 6, 'a burst is one read');
  assert.deepEqual(words(), []);
  for (const name of ['update', 'reload', 'open']) {
    unread = unread ? 0 : 3;
    streams[0].on[name]();
    await pass(1500);
    assert.deepEqual(words(), [unread > 0], name);
  }
  // The tick, at 30 s: the word again, and what no event said.
  await pass(30000 - 8 * 1500);
  assert.deepEqual(words(), [true]);
  unread = 0;
  await pass(30000);
  assert.deepEqual(words(), [true, false]);
  // Hidden: no word again and no read, but a change is told.
  doc.visibilityState = 'hidden';
  let n = reads;
  await pass(30000);
  assert.deepEqual([words(), reads], [[], n]);
  unread = 1;
  streams[0].on.update();
  await pass(1500);
  assert.deepEqual(words(), [true]);
  // A stream given up and a read that failed are both made good, hidden too.
  status = 502;
  unread = 0;
  streams[0].on.update();
  await pass(1500);
  streams[0].readyState = 2;
  status = 200;
  await pass(27000);
  assert.equal(streams.length, 2);
  assert.deepEqual(words(), [false]);
  // Signed out: reads, and no word, not even at the tick.
  doc.visibilityState = 'visible';
  status = 401;
  on.visibilitychange();
  await pass(1500);
  n = reads;
  await pass(60000);
  assert.ok(reads > n);
  assert.deepEqual(words(), []);
  // After a sleep the stream is a new one.
  status = 200;
  t.mock.timers.setTime(Date.now() + 3600000);
  await pass(30000);
  assert.ok(streams.length >= 3);
  assert.equal(streams[1].readyState, 2);
});
