// terminal.js under node --test: a fake document, a fake xterm.js, a fake
// fetch and a fake WebSocket. Package 9's server is not here; the socket is
// scripted to the protocol terminal.js's header describes.
import test from 'node:test';
import assert from 'node:assert/strict';

const flush = async () => {
  for (let i = 0; i < 5; i++) await new Promise((r) => setImmediate(r));
};

class Node {
  constructor(id) {
    Object.assign(this, { id, textContent: '', hidden: false, disabled: false, checked: false, className: '', attrs: {}, listeners: {}, children: {} });
    Object.assign(this, { clientWidth: 800, clientHeight: 480 });
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
  }
  getAttribute(k) {
    return k in this.attrs ? this.attrs[k] : null;
  }
  addEventListener(t, f) {
    (this.listeners[t] ||= []).push(f);
  }
  fire(t, ev = {}) {
    for (const f of this.listeners[t] || []) f({ preventDefault() {}, ...ev });
  }
  querySelector(sel) {
    return this.children[sel] || null;
  }
  closest() {
    return this;
  }
}

let loads = 0;

// load starts terminal.js on a fresh page at path. server answers the ticket
// POST: (call number) → {status, body} or {down: true}.
async function load({ path = '/lever/terminal/w1', server, coarse = false } = {}) {
  const env = { els: {}, fetches: [], sockets: [], timers: [], terms: [], frames: [] };
  const $ = (id) => (env.els[id] ||= new Node(id));
  for (const id of ['keys', 'note']) $(id).hidden = true;
  const keys = $('keys');
  for (const k of ['esc', 'ctrl', 'tab', 'up', 'down', 'stab', 'cc', 'left', 'right', 'enter']) {
    const b = new Node('key-' + k);
    b.attrs['data-key'] = k;
    keys.children[`[data-key="${k}"]`] = b;
  }
  env.key = (k) => keys.fire('click', { target: keys.children[`[data-key="${k}"]`] });
  env.click = (id) => $(id).fire('click');
  globalThis.document = { title: '', getElementById: $ };
  globalThis.location = { pathname: path, host: 'mac.ts.net' };
  globalThis.window = { matchMedia: (q) => ({ matches: q === '(pointer: coarse)' && coarse }), addEventListener() {} };
  globalThis.requestAnimationFrame = (f) => env.frames.push(f);
  globalThis.getComputedStyle = () => ({ paddingLeft: '8px', paddingRight: '8px', paddingTop: '8px', paddingBottom: '8px' });
  // The clock: a test moves env.clock.
  env.clock = 1.8e12;
  Date.now = () => env.clock;
  delete globalThis.ResizeObserver;
  globalThis.setTimeout = (f, ms) => {
    const t = { f, ms, done: false };
    env.timers.push(t);
    return t;
  };
  globalThis.clearTimeout = (t) => {
    if (t) t.done = true;
  };
  // runTimer runs the next pending timer and reports its delay.
  env.runTimer = async () => {
    const t = env.timers.find((x) => !x.done);
    assert.ok(t, 'no timer pending');
    t.done = true;
    t.f();
    await flush();
    return t.ms;
  };
  env.pending = () => env.timers.filter((x) => !x.done).map((x) => x.ms);
  let calls = 0;
  const answer = server || (() => ({ status: 200, body: { ticket: 'T'.repeat(43), cols: 120, rows: 37 } }));
  globalThis.fetch = async (url, opts) => {
    env.fetches.push({ url, ...opts });
    const a = answer(++calls);
    if (a.hold) await a.hold;
    if (a.down) throw new TypeError('network');
    return { status: a.status, json: async () => (a.body === undefined ? Promise.reject(new Error('no body')) : a.body) };
  };
  globalThis.WebSocket = class {
    constructor(url, protocols) {
      Object.assign(this, { url, protocols, readyState: 0, sent: [], closed: null, protocol: '' });
      env.sockets.push(this);
    }
    send(d) {
      this.sent.push(typeof d === 'string' ? d : Uint8Array.from(d));
    }
    close(code, reason) {
      this.closed = { code, reason };
      this.readyState = 3;
    }
    // Test side.
    open(protocol = 'lever-term.v1') {
      this.readyState = 1;
      this.protocol = protocol;
      this.onopen && this.onopen();
    }
    control(obj) {
      this.onmessage({ data: JSON.stringify(obj) });
    }
    output(bytes) {
      this.onmessage({ data: Uint8Array.from(bytes).buffer });
    }
    end(reason = '', code = 1000) {
      this.readyState = 3;
      this.onclose({ code, reason });
    }
    controls() {
      return this.sent.filter((d) => typeof d === 'string').map((d) => JSON.parse(d));
    }
    bytes() {
      return this.sent.filter((d) => typeof d !== 'string');
    }
  };
  globalThis.Terminal = class {
    constructor(options) {
      this.options = { ...options };
      this.dataFns = [];
      this.binFns = [];
      this.written = [];
      this.inputs = [];
      this.focused = 0;
      this.modes = { applicationCursorKeysMode: false };
      env.terms.push(this);
    }
    open(el) {
      this.el = el;
    }
    resize(c, r) {
      this.cols = c;
      this.rows = r;
    }
    write(d) {
      this.written.push(Array.from(d));
    }
    focus() {
      this.focused++;
    }
    onData(f) {
      this.dataFns.push(f);
    }
    onBinary(f) {
      this.binFns.push(f);
    }
    // xterm.js turns input into onData; a test types with it too.
    input(d) {
      this.inputs.push(d);
      this.type(d);
    }
    type(d) {
      for (const f of this.dataFns) f(d);
    }
  };
  await import(`./terminal.js?load=${++loads}`);
  await flush();
  env.term = env.terms[0];
  env.ws = () => env.sockets[env.sockets.length - 1];
  env.text = (id) => $(id).textContent;
  return env;
}

// typing opens a session and takes the keyboard.
async function typing(opts) {
  const env = await load(opts);
  env.ws().open();
  env.click('type');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true, typist: 'op', watchers: ['op'] });
  return env;
}

const dec = (b) => Buffer.from(b).toString('latin1');

test('the helpers', async () => {
  const m = await import(`./terminal.js?load=${++loads}`);
  assert.equal(m.agentFromPath('/lever/terminal/w1'), 'w1');
  for (const p of ['/lever/terminal/W1', '/lever/terminal/', '/lever/terminal/w1/x', '/lever/terminal/-a', '/lever/terminal/a%2Fb', '/lever/chat']) assert.equal(m.agentFromPath(p), '', p);
  assert.equal(m.ctrlByte('c'), '\x03');
  assert.equal(m.ctrlByte('C'), '\x03');
  assert.equal(m.ctrlByte('['), '\x1b');
  assert.equal(m.ctrlByte(' '), '\x00');
  assert.equal(m.ctrlByte('?'), '\x7f');
  assert.equal(m.ctrlByte('1'), '');
  assert.equal(m.ctrlByte('ab'), '');
  assert.equal(m.keySequence('up', false), '\x1b[A');
  assert.equal(m.keySequence('up', true), '\x1bOA');
  assert.equal(m.keySequence('left', false), '\x1b[D');
  assert.equal(m.keySequence('stab'), '\x1b[Z');
  assert.equal(m.keySequence('cc'), '\x03');
  assert.equal(m.keySequence('enter'), '\r');
  assert.equal(m.keySequence('nope'), '');
  assert.equal(m.size(500), 500);
  for (const v of [0, 501, 1.5, '80', null, -1]) assert.equal(m.size(v), 0);
  assert.deepEqual(m.chunks(new Uint8Array(9000)).map((c) => c.length), [4096, 4096, 808]);
  assert.equal(m.fitFontSize(14, 1000, 500, 500, 500), 7);
  assert.equal(m.fitFontSize(14, 400, 200, 4000, 4000), 18);
  assert.equal(m.fitFontSize(14, 4000, 2000, 100, 100), 5);
  assert.equal(m.fitFontSize(14, 0, 0, 100, 100), 14);
  assert.equal(m.closeAction('resized', 3000), 'now');
  assert.equal(m.closeAction('expired', 60000), 'now');
  assert.equal(m.closeAction('resized', 2999), 'later');
  assert.equal(m.closeAction('too fast', 60000), 'later');
  assert.equal(m.closeAction('', 60000), 'later');
  assert.equal(m.handle('x'.repeat(100)).length, 64);
  assert.equal(m.handle(7), '');
});

test('a session opens in Watch, with the ticket in the protocols only', async () => {
  const env = await load();
  assert.equal(env.fetches.length, 1);
  const f = env.fetches[0];
  assert.equal(f.url, '/lever/api/agents/w1/terminal');
  assert.equal(f.method, 'POST');
  assert.equal(f.headers['Content-Type'], 'application/json');
  assert.equal(f.body, '{}');
  const ws = env.ws();
  assert.equal(ws.url, 'wss://mac.ts.net/lever/api/agents/w1/terminal/ws');
  assert.deepEqual(ws.protocols, ['lever-term.v1', 'T'.repeat(43)]);
  assert.ok(!ws.url.includes('TTTT'));
  assert.equal(ws.binaryType, 'arraybuffer');
  assert.equal(env.term.cols, 120);
  assert.equal(env.term.rows, 37);
  assert.equal(env.text('s-size'), '120 × 37');
  ws.open();
  assert.equal(env.text('status'), 'Watching, live');
  assert.equal(env.text('type'), 'Start typing');
  assert.equal(env.term.options.disableStdin, true);
  assert.equal(env.text('title'), 'Terminal · w1');
  assert.equal(env.text('s-agent'), 'w1');
  assert.equal(env.text('attach'), 'lever attach w1');
  assert.equal(env.els.back.attrs.href, '/lever/chat#agent=w1');
  assert.equal(globalThis.document.title, 'w1 · terminal');
  // xterm.js's settings of 4.4.
  const o = env.term.options;
  assert.equal(o.scrollback, 1000);
  assert.equal(o.allowProposedApi, false);
  assert.equal(o.windowOptions, undefined);
  assert.equal(typeof o.linkHandler.activate, 'function');
  assert.equal(o.linkHandler.activate(), undefined);
  // In Watch nothing typed leaves the page, nor xterm.js's own answers.
  env.term.type('ls\r');
  env.term.type('\x1b[?1;2c');
  for (const f of env.term.binFns) f('\x1b[M !!');
  assert.deepEqual(ws.sent, []);
  // The pane's output is drawn.
  ws.output([0x1b, 0x5b, 0x33, 0x31, 0x6d, 0x68, 0x69]);
  assert.deepEqual(env.term.written, [[0x1b, 0x5b, 0x33, 0x31, 0x6d, 0x68, 0x69]]);
});

test('Start typing asks for the keyboard and types only once it is given', async () => {
  const env = await load();
  const ws = env.ws();
  ws.open();
  env.click('type');
  assert.deepEqual(ws.controls(), [{ type: 'take' }]);
  env.term.type('x');
  assert.deepEqual(ws.bytes(), [], 'no key before the server gives the keyboard');
  ws.control({ type: 'state', cols: 120, rows: 37, you: true, typist: 'op', watchers: ['op', 'other@x'] });
  assert.equal(env.text('status'), 'Typing');
  assert.equal(env.text('type'), 'Watch');
  assert.equal(env.term.options.disableStdin, false);
  assert.ok(env.term.focused > 0);
  assert.equal(env.text('s-typing'), 'you');
  assert.equal(env.text('s-watching'), 'op, other@x');
  assert.match(env.text('banner'), /You hold the keyboard/);
  env.term.type('hé\r');
  assert.deepEqual(ws.bytes().map((b) => Array.from(b)), [[0x68, 0xc3, 0xa9, 0x0d]]);
  for (const f of env.term.binFns) f('\x1b[M\xff!');
  assert.deepEqual(Array.from(ws.bytes()[1]), [0x1b, 0x5b, 0x4d, 0xff, 0x21]);
  // A desktop has no key bar.
  assert.equal(env.els.keys.hidden, true);
});

test('a refusal names the typist as text', async () => {
  const env = await load();
  env.ws().open();
  env.click('type');
  env.ws().control({ type: 'refused', holder: '<b>other@x</b>' });
  assert.equal(env.text('note'), '<b>other@x</b> is typing. One person types at a time.');
  assert.equal(env.text('status'), 'Watching, live');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: false, typist: 'other@x', watchers: [] });
  assert.equal(env.text('s-typing'), 'other@x');
  assert.equal(env.text('s-watching'), 'you');
  // Junk is ignored.
  env.ws().onmessage({ data: '{not json' });
  env.ws().control(null);
  env.ws().control({ type: 'state', cols: 9999, rows: 'x', you: 'yes' });
  assert.equal(env.text('status'), 'Watching, live');
  assert.equal(env.term.cols, 120);
});

test('Watch gives the keyboard back and warns about the prompt', async () => {
  const env = await typing();
  const ws = env.ws();
  env.click('type');
  assert.deepEqual(ws.controls().at(-1), { type: 'release' });
  assert.equal(env.text('status'), 'Watching, live');
  assert.equal(env.term.options.disableStdin, true);
  assert.equal(env.text('note'), 'Anything left in the prompt is sent with the next message.');
  env.term.type('y');
  assert.deepEqual(ws.bytes(), []);
});

test('the server takes the keyboard back: idle, the hour, another state', async () => {
  const env = await typing();
  env.ws().control({ type: 'released', reason: 'idle' });
  assert.equal(env.text('status'), 'Watching, live');
  assert.match(env.text('note'), /^The keyboard was released after 10 minutes with no key\. Anything left/);
  env.click('type');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: false, typist: 'x@y' });
  assert.equal(env.text('status'), 'Watching, live');
  assert.equal(env.text('note'), 'Anything left in the prompt is sent with the next message.');
});

test('a resized or expired session reopens at once, in Watch', async () => {
  for (const reason of ['resized', 'expired']) {
    const env = await typing();
    env.clock += 5000;
    env.ws().end(reason);
    assert.equal(env.text('status'), 'Connecting');
    assert.equal(env.term.options.disableStdin, true);
    assert.match(env.text('note'), /opens in Watch\. Anything left in the prompt/);
    assert.equal(await env.runTimer(), 0);
    assert.equal(env.fetches.length, 2);
    assert.equal(env.sockets.length, 2);
    env.ws().open();
    assert.equal(env.text('status'), 'Watching, live');
    assert.deepEqual(env.ws().controls(), [], 'a new session never takes the keyboard by itself');
  }
});

test('a resized session that lived a moment reconnects after the pause', async () => {
  const env = await load();
  env.ws().open();
  env.ws().end('resized');
  assert.deepEqual(env.pending(), [1000]);
});

test('any other close reconnects after a growing pause', async () => {
  const env = await load();
  env.ws().open();
  env.ws().end('too fast');
  assert.match(env.text('note'), /^The screen sent output too fast\. Trying again in 1 s\.$/);
  assert.equal(await env.runTimer(), 1000);
  env.ws().end('', 1006);
  assert.match(env.text('note'), /Trying again in 2 s/);
  assert.equal(await env.runTimer(), 2000);
  assert.equal(env.sockets.length, 3);
});

test('the ticket route refuses: no socket, and the right words', async () => {
  const cases = [
    [404, 'There is no agent here you can open.', 'Reconnect'],
    [403, 'You may not open this terminal.', 'Reconnect'],
    [409, 'The agent is not running. Start it from the chat, then Reconnect.', 'Reconnect'],
    [501, 'This agent has no web terminal here. On the host, run: lever attach w1', 'Reconnect'],
  ];
  for (const [status, words, button] of cases) {
    const env = await load({ server: () => ({ status, body: { error: 'x' } }) });
    assert.equal(env.sockets.length, 0);
    assert.equal(env.text('note'), words);
    assert.equal(env.text('status'), 'Closed');
    assert.equal(env.text('type'), button);
    assert.deepEqual(env.pending(), [], 'no retry');
  }
  // Reconnect tries again.
  const env = await load({ server: (n) => (n === 1 ? { status: 409, body: {} } : { status: 200, body: { ticket: 'A'.repeat(43), cols: 80, rows: 25 } }) });
  env.click('type');
  await flush();
  assert.equal(env.sockets.length, 1);
  assert.deepEqual(env.ws().protocols, ['lever-term.v1', 'A'.repeat(43)]);
});

test('a bad answer, a 429 or a network fault retries; a bad ticket opens nothing', async () => {
  for (const a of [{ down: true }, { status: 429, body: {} }, { status: 500 }, { status: 200, body: { ticket: 'bad ticket!', cols: 80, rows: 24 } },
    { status: 200, body: { ticket: 'short', cols: 80, rows: 24 } }, { status: 200, body: { ticket: 'T'.repeat(43) + ', x', cols: 80, rows: 24 } }]) {
    const env = await load({ server: () => a });
    assert.equal(env.sockets.length, 0, JSON.stringify(a));
    assert.deepEqual(env.pending(), [1000]);
  }
});

test('a socket that does not speak lever-term.v1 is closed', async () => {
  const env = await load();
  env.ws().open('');
  assert.deepEqual(env.ws().closed, { code: 1000, reason: 'protocol' });
  assert.equal(env.text('status'), 'Connecting');
});

test('the key bar: a phone only, typing only, sticky Ctrl, arrows by mode', async () => {
  const desk = await typing();
  assert.equal(desk.els.keys.hidden, true);
  const env = await load({ coarse: true });
  const ws = env.ws();
  ws.open();
  assert.equal(env.els.keys.hidden, true, 'no key bar in Watch');
  env.key('enter');
  assert.deepEqual(env.term.inputs, []);
  env.click('type');
  ws.control({ type: 'state', cols: 120, rows: 37, you: true });
  assert.equal(env.els.keys.hidden, false);
  const sent = () => ws.bytes().map(dec);
  env.key('esc');
  env.key('stab');
  env.key('up');
  env.term.modes.applicationCursorKeysMode = true;
  env.key('up');
  env.key('cc');
  env.key('tab');
  env.key('enter');
  assert.deepEqual(sent(), ['\x1b', '\x1b[Z', '\x1b[A', '\x1bOA', '\x03', '\t', '\r']);
  // Ctrl holds for the next key, then lets go.
  env.key('ctrl');
  assert.equal(env.els.keys.children['[data-key="ctrl"]'].attrs['aria-pressed'], 'true');
  env.term.type('c');
  env.term.type('c');
  assert.deepEqual(sent().slice(-2), ['\x03', 'c']);
  assert.equal(env.els.keys.children['[data-key="ctrl"]'].attrs['aria-pressed'], 'false');
  // Tapped twice it is off; a bar key lets it go.
  env.key('ctrl');
  env.key('ctrl');
  env.term.type('d');
  env.key('ctrl');
  env.key('left');
  env.term.type('e');
  assert.deepEqual(sent().slice(-3), ['d', '\x1bOD', 'e']);
  // Back in Watch the bar goes and Ctrl is let go.
  env.key('ctrl');
  env.click('type');
  assert.equal(env.els.keys.hidden, true);
  assert.equal(env.els.keys.children['[data-key="ctrl"]'].attrs['aria-pressed'], 'false');
});

test('a long paste goes in frames of at most 4 KiB', async () => {
  const env = await typing();
  env.term.type('x'.repeat(10000));
  assert.deepEqual(env.ws().bytes().map((b) => b.length), [4096, 4096, 1808]);
});

test('Pass tmux keys is sent, and off again for a new session', async () => {
  const env = await typing();
  env.els.tmuxkeys.checked = true;
  env.els.tmuxkeys.fire('change');
  assert.deepEqual(env.ws().controls().at(-1), { type: 'tmux-keys', on: true });
  env.clock += 5000;
  env.ws().end('resized');
  await env.runTimer();
  assert.equal(env.els.tmuxkeys.checked, false);
  env.ws().open();
  assert.equal(env.els.tmuxkeys.disabled, false);
  // The server's state shows the switch as it holds it.
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: false, tmuxKeys: true });
  assert.equal(env.els.tmuxkeys.checked, true);
});

test('Detach gives the keyboard back, closes, and does not reconnect', async () => {
  const env = await typing();
  const ws = env.ws();
  env.click('detach');
  assert.deepEqual(ws.controls().at(-1), { type: 'release' });
  assert.deepEqual(ws.closed, { code: 1000, reason: 'detach' });
  assert.equal(env.text('status'), 'Closed');
  assert.equal(env.text('note'), 'Detached. Anything left in the prompt is sent with the next message.');
  assert.equal(env.els.detach.hidden, true);
  ws.end('detach');
  assert.deepEqual(env.pending(), []);
  env.click('type');
  await flush();
  assert.equal(env.sockets.length, 2);
});

test('a size from the server resizes the terminal and fits the font', async () => {
  const env = await load();
  env.ws().open();
  // xterm.js's screen grows with the font: about 0.6 × 1.2 of it a cell.
  const t = env.term;
  env.els.term.children['.xterm-screen'] = {
    get offsetWidth() { return t.cols * t.options.fontSize * 0.6; },
    get offsetHeight() { return t.rows * t.options.fontSize * 1.2; },
  };
  env.ws().control({ type: 'state', cols: 200, rows: 50, you: false });
  assert.equal(env.term.cols, 200);
  assert.equal(env.text('s-size'), '200 × 50');
  while (env.frames.length) env.frames.shift()();
  // 800 × 480 holds 200 × 50 cells at 6.5 px (780 × 390), not at 6.75.
  assert.equal(env.term.options.fontSize, 6.5);
});

test('a path with no agent opens nothing', async () => {
  const env = await load({ path: '/lever/terminal/Bad' });
  assert.equal(env.fetches.length, 0);
  assert.equal(env.terms.length, 0);
  assert.equal(env.text('note'), 'There is no agent here you can open.');
  assert.equal(env.els.type.disabled, true);
});

test('sticky Ctrl lets go on input of more than one character', async () => {
  const env = await typing({ coarse: true });
  env.key('ctrl');
  env.term.type('ok');
  env.term.type('c');
  assert.deepEqual(env.ws().bytes().map(dec), ['ok', 'c']);
});

test('a keyboard the page did not ask for is given back', async () => {
  const env = await load();
  env.ws().open();
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  assert.equal(env.text('status'), 'Watching, live');
  assert.deepEqual(env.ws().controls(), [{ type: 'release' }]);
  env.term.type('x');
  assert.deepEqual(env.ws().bytes(), []);
});

test('a released reason is looked up among the page\'s own words only', async () => {
  const env = await typing();
  env.ws().control({ type: 'released', reason: 'constructor' });
  assert.equal(env.text('note'), 'The keyboard was released. Anything left in the prompt is sent with the next message.');
});

test('Detach and Reconnect while a ticket is out: one socket, the old answer dropped', async () => {
  let release;
  const held = new Promise((r) => (release = r));
  const tk = (c) => ({ status: 200, body: { ticket: c.repeat(43), cols: 80, rows: 24 } });
  const env = await load({ server: (n) => (n === 1 ? { ...tk('A'), hold: held } : tk('B')) });
  env.click('detach');
  env.click('type');
  await flush();
  assert.equal(env.sockets.length, 1);
  assert.deepEqual(env.ws().protocols[1], 'B'.repeat(43));
  release();
  await flush();
  assert.equal(env.sockets.length, 1, 'the stale answer opens no socket');
  // A socket that was replaced and opens late is closed at once.
  const first = env.ws();
  env.clock += 5000;
  first.open();
  first.end('resized');
  await env.runTimer();
  const second = env.ws();
  assert.notEqual(second, first);
  first.closed = null;
  first.onopen();
  assert.deepEqual(first.closed, { code: 1000, reason: 'replaced' });
  assert.equal(env.ws(), second);
});
