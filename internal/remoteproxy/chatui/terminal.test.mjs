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
    const e = { preventDefault() { e.prevented = true; }, stopImmediatePropagation() { e.stopped = true; }, ...ev };
    for (const f of this.listeners[t] || []) f(e);
    return e;
  }
  querySelector(sel) {
    return this.children[sel] || null;
  }
  closest() {
    return this;
  }
  contains(n) {
    return !!n && n.inside === this.id;
  }
}

let loads = 0;

// load starts terminal.js on a fresh page at path. server answers the ticket
// POST: (call number) → {status, body} or {down: true}.
async function load({ path = '/lever/terminal/w1', server, coarse = false, visibility = 'visible' } = {}) {
  const env = { els: {}, fetches: [], sockets: [], timers: [], terms: [], frames: [] };
  const $ = (id) => (env.els[id] ||= new Node(id));
  for (const id of ['keys', 'note']) $(id).hidden = true;
  const keys = $('keys');
  for (const k of ['esc', 'ctrl', 'tab', 'up', 'down', 'stab', 'cc', 'left', 'right', 'enter', 'tmux']) {
    const b = new Node('key-' + k);
    b.attrs['data-key'] = k;
    keys.children[`[data-key="${k}"]`] = b;
  }
  env.key = (k) => keys.fire('click', { target: keys.children[`[data-key="${k}"]`] });
  env.click = (id) => $(id).fire('click');
  const doc = new Node('document');
  globalThis.document = Object.assign(doc, { title: '', getElementById: $, visibilityState: visibility });
  env.document = doc;
  // env.show sets the tab's visibility, as the browser does.
  env.show = (v) => {
    doc.visibilityState = v;
    doc.fire('visibilitychange');
  };
  globalThis.location = { pathname: path, host: 'mac.ts.net' };
  const win = new Node('window');
  globalThis.window = Object.assign(win, { matchMedia: (q) => ({ matches: q === '(pointer: coarse)' && coarse }) });
  env.window = win;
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
    if (a.text !== undefined) return { status: a.status, text: async () => a.text };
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
    write(d, then) {
      this.written.push(typeof d === 'string' ? d : Array.from(d));
      if (then) then();
    }
    dispose() {
      this.disposed = true;
    }
    scrollLines(n) {
      (this.scrolled ||= []).push(n);
    }
    scrollPages(n) {
      (this.paged ||= []).push(n);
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
    // xterm.js turns input and pastes into onData; a test types with it too.
    paste(d) {
      this.pasted = (this.pasted || []).concat(d);
      this.type(d);
    }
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

// typing opens a session and takes the keyboard. Start typing is clicked
// past the guard that follows its enabling.
async function typing(opts) {
  const env = await load(opts);
  env.ws().open();
  env.clock += 1000;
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
  assert.equal(m.keySequence('constructor'), '');
  assert.equal(m.keySequence('down', true), '\x1bOB');
  assert.equal(m.cleanPaste('a\tb\r\nc\x1b[201~d\x00\x07\x7f\x9b2J\u00e9'), 'a\tb\r\nc[201~d2J\u00e9');
  assert.equal(m.size(500), 500);
  for (const v of [0, 501, 1.5, '80', null, -1]) assert.equal(m.size(v), 0);
  assert.deepEqual(m.chunks(new Uint8Array(9000)).map((c) => c.length), [4096, 4096, 808]);
  assert.equal(m.fitFontSize(14, 1000, 500, 500, 500), 7);
  assert.equal(m.fitFontSize(14, 400, 200, 4000, 4000), 18);
  assert.equal(m.fitFontSize(14, 4000, 2000, 100, 100), 5);
  assert.equal(m.fitFontSize(14, 0, 0, 100, 100), 14);
  assert.equal(m.closeAction('resized', 1e6, -Infinity), 'now');
  assert.equal(m.closeAction('resized', 1e6, 1e6 - 60000), 'now');
  assert.equal(m.closeAction('resized', 1e6, 1e6 - 59999), 'later');
  assert.equal(m.closeAction('expired', 1e6, -Infinity), 'later');
  assert.equal(m.closeAction('too fast', 1e6, -Infinity), 'stop');
  assert.equal(m.closeAction('', 1e6, -Infinity), 'later');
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
  assert.equal(env.text('title'), 'w1 · terminal');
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
  env.clock += 1000;
  env.click('type');
  assert.deepEqual(ws.controls(), [{ type: 'take' }]);
  assert.equal(env.text('type'), 'Asking…');
  assert.equal(env.els.type.disabled, true);
  env.click('type');
  assert.deepEqual(ws.controls(), [{ type: 'take' }], 'one take while one is out');
  env.term.type('x');
  assert.deepEqual(ws.bytes(), [], 'no key before the server gives the keyboard');
  ws.control({ type: 'state', cols: 120, rows: 37, you: true, typist: 'op', watchers: ['op', 'other@x'] });
  assert.equal(env.text('status'), 'Typing');
  assert.equal(env.text('type'), 'Watch');
  assert.equal(env.term.options.disableStdin, false);
  assert.ok(env.term.focused > 0);
  assert.equal(env.text('s-typing'), 'you');
  assert.equal(env.text('s-watching'), 'you, op, other@x');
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
  env.clock += 1000;
  env.click('type');
  env.ws().control({ type: 'refused', holder: '<b>other@x</b>' });
  assert.equal(env.text('note'), '<b>other@x</b> is typing. One person types at a time.');
  assert.equal(env.text('status'), 'Watching, live');
  assert.equal(env.text('type'), 'Start typing');
  assert.equal(env.els.type.disabled, false);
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
  env.clock += 1000;
  env.click('type');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: false, typist: 'x@y' });
  assert.equal(env.text('status'), 'Watching, live');
  assert.equal(env.text('note'), 'Anything left in the prompt is sent with the next message.');
});

test('a resized session reopens at once, in Watch', async () => {
  {
    const env = await typing();
    env.clock += 5000;
    env.ws().end('resized');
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

test('resized reopens at once only once a minute; then it backs off', async () => {
  const env = await load();
  env.ws().open();
  env.ws().end('resized');
  assert.equal(await env.runTimer(), 0);
  env.ws().open();
  env.clock += 59000;
  env.ws().end('resized');
  assert.match(env.text('note'), /^The pane changed size again\. Trying again in 1 s\.$/);
  assert.equal(await env.runTimer(), 1000);
  env.ws().open();
  env.clock += 20000;
  env.ws().end('resized');
  // A minute has passed since the last at once; the long session did not
  // reset the pause, because it ended resized.
  assert.equal(await env.runTimer(), 0);
  env.ws().open();
  env.ws().end('resized');
  assert.equal(await env.runTimer(), 2000);
  // expired is no reason of the protocol's: the pause.
  env.ws().open();
  env.clock += 60000;
  env.ws().end('expired');
  assert.deepEqual(env.pending(), [1000], 'a long session that did not end resized resets the pause');
});

test('too fast stops; Reconnect opens a new session', async () => {
  const env = await typing();
  env.clock += 60000;
  env.ws().end('too fast');
  assert.equal(env.text('status'), 'Closed');
  assert.equal(env.text('note'), 'The screen sent output too fast, so the session closed. Reconnect opens a new one. Anything left in the prompt is sent with the next message.');
  assert.equal(env.text('type'), 'Reconnect');
  assert.equal(env.els.banner.hidden, true);
  assert.deepEqual(env.pending(), []);
  env.click('type');
  await flush();
  assert.equal(env.sockets.length, 2);
  assert.equal(env.els.banner.hidden, false);
});

test('any other close reconnects after a growing pause', async () => {
  const env = await load();
  env.ws().open();
  env.ws().end('something new');
  assert.match(env.text('note'), /^The session ended\. Trying again in 1 s\.$/);
  assert.equal(await env.runTimer(), 1000);
  env.ws().end('', 1006);
  assert.match(env.text('note'), /Trying again in 2 s/);
  assert.equal(await env.runTimer(), 2000);
  assert.equal(env.sockets.length, 3);
});

test('the ticket route refuses: no socket, and the right words', async () => {
  const cases = [
    [401, 'Sign in again, then Reconnect.', 'Reconnect'],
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
    assert.equal(env.els.banner.hidden, true, 'no Watch banner once closed');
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
  assert.deepEqual(env.pending(), [1000]);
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
  env.clock += 1000;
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

test('Pass tmux keys: typing only, per session, from the panel or the key bar', async () => {
  const env = await typing({ coarse: true });
  const bar = env.els.keys.children['[data-key="tmux"]'];
  assert.equal(env.els.tmuxkeys.disabled, false);
  env.els.tmuxkeys.checked = true;
  env.els.tmuxkeys.fire('change');
  assert.deepEqual(env.ws().controls().at(-1), { type: 'tmux-keys', on: true });
  assert.equal(bar.attrs['aria-pressed'], 'true');
  env.key('tmux');
  assert.deepEqual(env.ws().controls().at(-1), { type: 'tmux-keys', on: false });
  assert.equal(env.els.tmuxkeys.checked, false);
  assert.equal(bar.attrs['aria-pressed'], 'false');
  env.key('tmux');
  assert.equal(env.els.tmuxkeys.checked, true);
  assert.deepEqual(env.term.inputs, [], 'the toggle sends no key');
  env.clock += 5000;
  env.ws().end('resized');
  await env.runTimer();
  assert.equal(env.els.tmuxkeys.checked, false);
  assert.equal(bar.attrs['aria-pressed'], 'false');
  env.ws().open();
  assert.equal(env.els.tmuxkeys.disabled, true, 'only the one who types passes tmux keys');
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
  assert.equal(env.els.banner.hidden, true);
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

test('a hidden tab gives the keyboard back and closes after the grace; shown, it reopens in Watch', async () => {
  const env = await typing();
  const ws = env.ws();
  env.show('hidden');
  assert.deepEqual(env.pending(), [30000]);
  assert.equal(env.text('status'), 'Typing', 'a short look away keeps the session');
  env.show('visible');
  assert.deepEqual(env.pending(), []);
  env.show('hidden');
  assert.equal(await env.runTimer(), 30000);
  assert.deepEqual(ws.controls().at(-1), { type: 'release' });
  assert.deepEqual(ws.closed, { code: 1000, reason: 'hidden' });
  assert.equal(env.text('status'), 'Paused');
  assert.match(env.text('note'), /^The tab was hidden, so the session closed\. It opens again in Watch when you come back\. Anything left/);
  assert.equal(env.els.banner.hidden, true);
  assert.equal(env.fetches.length, 1);
  env.show('visible');
  await flush();
  assert.equal(env.fetches.length, 2);
  env.ws().open();
  assert.equal(env.text('status'), 'Watching, live');
  assert.deepEqual(env.ws().controls(), [], 'the new session is in Watch');
});

test('the page never connects by itself while hidden', async () => {
  const hidden = await load({ visibility: 'hidden' });
  assert.equal(hidden.fetches.length, 0);
  assert.equal(hidden.text('status'), 'Paused');
  hidden.show('visible');
  await flush();
  assert.equal(hidden.fetches.length, 1);
  // A retry that comes due while hidden waits for the tab.
  const env = await load({ server: (n) => (n === 1 ? { down: true } : { status: 200, body: { ticket: 'T'.repeat(43), cols: 80, rows: 24 } }) });
  assert.deepEqual(env.pending(), [1000]);
  globalThis.document.visibilityState = 'hidden';
  await env.runTimer();
  assert.equal(env.fetches.length, 1);
  assert.equal(env.text('status'), 'Paused');
  // A resized close while hidden waits too.
  env.show('visible');
  await flush();
  env.ws().open();
  globalThis.document.visibilityState = 'hidden';
  env.ws().end('resized');
  await env.runTimer();
  assert.equal(env.fetches.length, 2);
  assert.equal(env.text('status'), 'Paused');
  // Detach while hidden stays detached when shown.
  env.click('detach');
  env.show('visible');
  await flush();
  assert.equal(env.fetches.length, 2);
  assert.equal(env.text('status'), 'Closed');
});

test('active: from keys, pastes and the key bar while typing, once per 10 s, never from onData', async () => {
  const env = await typing({ coarse: true });
  const actives = () => env.ws().controls().filter((c) => c.type === 'active').length;
  env.term.type('x');
  env.term.type('\x1b[?1;2c');
  assert.equal(actives(), 0, 'onData sends no active');
  env.els.term.fire('keydown');
  assert.equal(actives(), 1);
  env.els.term.fire('keydown');
  env.key('enter');
  env.els.term.fire('paste', { clipboardData: { getData: () => 'p' } });
  env.clock += 9999;
  env.els.term.fire('keydown');
  assert.equal(actives(), 1);
  env.clock += 1;
  env.key('esc');
  assert.equal(actives(), 2);
  env.clock += 10000;
  env.els.term.fire('paste', { clipboardData: { getData: () => 'p' } });
  assert.equal(actives(), 3);
  // In Watch, nothing.
  env.click('type');
  env.clock += 10000;
  env.els.term.fire('keydown');
  env.els.term.fire('paste', { clipboardData: { getData: () => 'p' } });
  assert.equal(actives(), 3);
  // A new session sends its first at once.
  env.clock += 1000;
  env.click('type');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  env.els.term.fire('keydown');
  assert.equal(actives(), 4);
});

test('a paste is cleaned of control characters before xterm.js pastes it', async () => {
  const env = await typing();
  const e = env.els.term.fire('paste', { clipboardData: { getData: (t) => (t === 'text/plain' ? 'ls\x1b[201~\x03rm -rf ~\x1b[200~\r\n\x9b' : '') } });
  assert.ok(e.prevented && e.stopped, 'xterm.js never sees the raw paste');
  assert.deepEqual(env.term.pasted, ['ls[201~rm -rf ~[200~\r\n']);
  assert.deepEqual(env.ws().bytes().map(dec), ['ls[201~rm -rf ~[200~\r\n']);
  // In Watch the paste is stopped and goes nowhere.
  env.click('type');
  const w = env.els.term.fire('paste', { clipboardData: { getData: () => 'x' } });
  assert.ok(w.prevented && w.stopped);
  assert.equal(env.term.pasted.length, 1);
});

test('a take with no answer expires; so does one the next state answers without you', async () => {
  const env = await load();
  env.ws().open();
  env.clock += 1000;
  env.click('type');
  assert.equal(env.text('type'), 'Asking…');
  assert.equal(await env.runTimer(), 5000);
  assert.equal(env.text('type'), 'Start typing');
  assert.equal(env.els.type.disabled, false);
  assert.equal(env.text('note'), 'No answer to Start typing. Try again.');
  // A late keyboard is given back.
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  assert.equal(env.text('status'), 'Watching, live');
  assert.deepEqual(env.ws().controls().at(-1), { type: 'release' });
  env.clock += 1000;
  env.click('type');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: false, typist: 'other@x' });
  assert.equal(env.text('type'), 'Start typing');
  assert.deepEqual(env.pending(), []);
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  assert.equal(env.text('status'), 'Watching, live');
});

test('a socket that does not open in 15 s is dropped and retried', async () => {
  const env = await load();
  const ws = env.ws();
  assert.deepEqual(env.pending(), [15000]);
  assert.equal(await env.runTimer(), 15000);
  assert.deepEqual(ws.closed, { code: 1000, reason: 'timeout' });
  assert.match(env.text('note'), /^The terminal did not answer\. Trying again in 1 s\.$/);
  assert.equal(await env.runTimer(), 1000);
  assert.equal(env.sockets.length, 2);
  // A late open of the dropped socket is closed.
  ws.closed = null;
  ws.open();
  assert.deepEqual(ws.closed, { code: 1000, reason: 'replaced' });
});

test('Start typing ignores clicks just after it is enabled or the page gains the focus', async () => {
  const env = await load();
  env.ws().open();
  env.click('type');
  env.clock += 699;
  env.click('type');
  assert.deepEqual(env.ws().controls(), [], 'too soon after the button was enabled');
  env.clock += 1;
  env.window.fire('focus');
  env.clock += 600;
  env.click('type');
  assert.deepEqual(env.ws().controls(), [], 'too soon after the focus');
  env.clock += 100;
  env.click('type');
  assert.deepEqual(env.ws().controls(), [{ type: 'take' }]);
  // A refusal enables the button again, behind the guard.
  env.ws().control({ type: 'refused', holder: 'x@y' });
  env.click('type');
  assert.deepEqual(env.ws().controls(), [{ type: 'take' }]);
});

test('a click aimed at Watch does not take the keyboard back when the server releases it', async () => {
  const env = await typing();
  env.clock += 5000;
  env.ws().control({ type: 'released', reason: 'idle' });
  assert.equal(env.els.type.textContent, 'Start typing');
  env.click('type');
  assert.equal(env.ws().controls().filter((c) => c.type === 'take').length, 1, 'the click within the guard took nothing');
  env.clock += 1000;
  env.click('type');
  assert.equal(env.ws().controls().filter((c) => c.type === 'take').length, 2);
});

test('a socket that never opens after a paused long session does not reset the pause', async () => {
  const env = await load();
  env.ws().end('', 1006);
  assert.equal(await env.runTimer(), 1000);
  env.ws().end('', 1006);
  assert.equal(await env.runTimer(), 2000);
  env.ws().open();
  env.clock += 120000;
  env.show('hidden');
  assert.equal(await env.runTimer(), 30000);
  assert.equal(env.text('status'), 'Paused');
  env.show('visible');
  await flush();
  env.ws().end('', 1006);
  assert.match(env.text('note'), /Trying again in 4 s/, 'a socket that never opened is not a long session');
});

test('under a front\'s path prefix the ticket, the socket and the way back stay under it', async () => {
  const env = await load({ path: '/s/one/lever/terminal/w1' });
  assert.equal(env.fetches[0].url, '/s/one/lever/api/agents/w1/terminal');
  assert.equal(env.ws().url, 'wss://mac.ts.net/s/one/lever/api/agents/w1/terminal/ws');
  assert.equal(env.els.back.attrs.href, '/s/one/lever/chat#agent=w1');
  const bad = await load({ path: '//evil.test/lever/terminal/w1' });
  assert.equal(bad.fetches.length, 0);
});

const ticket = (over) => ({ status: 200, body: { ticket: 'T'.repeat(43), cols: 120, rows: 37, ...over } });

test('beside a chat of this instance it types as the page does, and the first click counts', async () => {
  const env = await load({ path: '/s/a/lever/own/terminal/w1' });
  assert.equal(env.fetches[0].url, '/s/a/lever/api/agents/w1/terminal');
  assert.equal(env.els.open.attrs.href, '/s/a/lever/terminal/w1');
  env.ws().open();
  env.clock += 1000;
  env.window.fire('focus');
  env.click('type');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  assert.equal(env.text('status'), 'Typing');
  assert.equal(env.text('type'), 'Stop typing');
  env.window.fire('blur');
  assert.equal(env.text('status'), 'Typing', 'the chat beside it may take the focus');
});

test('on a hub\'s page it only watches, unless the server allows typing there', async () => {
  for (const typing of [undefined, false, 'true']) {
    const env = await load({ path: '/lever/embed/terminal/w1', server: () => ticket({ typing }) });
    assert.equal(env.fetches[0].url, '/lever/api/agents/w1/watch');
    env.ws().open();
    env.clock += 1000;
    assert.equal(env.els.type.hidden, true);
    assert.equal(env.els.open.textContent, 'Open in a tab to type');
    assert.equal(env.els.open.attrs.href, '/lever/go/w1/terminal');
    env.click('type');
    assert.deepEqual(env.ws().controls(), []);
  }
});

test('typing on a hub\'s page takes a second click, and ends when the focus leaves', async () => {
  const env = await load({ path: '/lever/embed/terminal/w1', server: () => ticket({ typing: true }) });
  env.ws().open();
  env.clock += 1000;
  assert.equal(env.els.type.hidden, false);
  env.window.fire('focus');
  // However long ago the page moved the focus here.
  env.clock += 60000;
  env.click('type');
  assert.deepEqual(env.ws().controls(), []);
  assert.match(env.text('note'), /once more/);
  env.clock += 700;
  env.click('type');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  assert.equal(env.text('status'), 'Typing');
  env.window.fire('blur');
  assert.equal(env.text('status'), 'Watching, live');
  assert.deepEqual(env.ws().controls(), [{ type: 'take' }, { type: 'release' }]);
  // An answer that comes after the focus left takes nothing.
  env.clock += 1000;
  env.click('type');
  env.window.fire('blur');
  env.ws().control({ type: 'state', cols: 120, rows: 37, you: true });
  assert.equal(env.text('status'), 'Watching, live');
  assert.deepEqual(env.ws().controls().slice(2), [{ type: 'take' }, { type: 'release' }]);
});

test('in a frame a stopped agent is asked for again', async () => {
  let n = 0;
  const env = await load({ path: '/lever/own/terminal/w1', server: () => (++n === 1 ? { status: 409, body: {} } : ticket()) });
  assert.equal(env.text('note'), 'The agent is not running.');
  assert.equal(await env.runTimer(), 30000);
  assert.equal(env.sockets.length, 1);
});

test('scroll back shows the history over the live screen, and sends nothing', async () => {
  const env = await load({ server: (n) => (n === 1 ? ticket() : { status: 200, text: 'old\nnew\n' }) });
  env.ws().open();
  const wheel = env.els.term.fire('wheel', { deltaY: -100 });
  assert.equal(wheel.stopped, true, 'tmux would scroll the pane for everyone');
  await flush();
  assert.equal(env.fetches[1].url, '/lever/api/agents/w1/terminal/history');
  const [, past] = env.terms;
  assert.equal(env.els.past.hidden, false);
  assert.deepEqual(past.written, ['\x1b[?25lold\nnew']);
  assert.deepEqual(past.scrolled, [-3]);
  // The live screen goes on below.
  env.ws().onmessage({ data: new ArrayBuffer(2) });
  assert.equal(env.term.written.length, 1);
  const key = (k) => env.document.fire('keydown', { key: k });
  assert.equal(key('PageUp').stopped, true);
  assert.deepEqual(past.paged, [-1]);
  key('Shift');
  assert.equal(env.els.past.hidden, false);
  // The wheel past its end, Escape (which the agent does not get), the
  // button, and any other key (which it does) bring the live screen back.
  past.buffer = { active: { viewportY: 5, baseY: 9 } };
  env.els.pastterm.fire('wheel', { deltaY: 10 });
  assert.equal(env.els.past.hidden, false);
  past.buffer.active.viewportY = 9;
  env.els.pastterm.fire('wheel', { deltaY: 10 });
  assert.equal(env.els.past.hidden, true);
  assert.equal(past.disposed, true);
  for (const [close, stopped] of [[() => key('Escape'), true], [() => key('a'), undefined], [() => env.click('live'), undefined]]) {
    env.click('history');
    await flush();
    assert.equal(env.els.past.hidden, false);
    assert.equal(close().stopped, stopped);
    assert.equal(env.els.past.hidden, true);
  }
  assert.deepEqual(env.ws().sent, []);
});

test('a history that cannot be read says so, and can be asked for again', async () => {
  const env = await load({ server: (n) => (n === 1 ? ticket() : { status: n === 2 ? 429 : 502, text: '' }) });
  env.ws().open();
  env.click('history');
  await flush();
  assert.match(env.text('note'), /Too many/);
  env.click('history');
  await flush();
  assert.equal(env.text('note'), 'The history could not be read.');
  assert.equal(env.terms.length, 1);
  assert.equal(env.els.history.disabled, false);
});

test('while typing, a key with Ctrl closes the history and goes to the agent; a copy from it does not', async () => {
  const env = await typing({ server: (n) => (n === 1 ? ticket() : { status: 200, text: 'old\n' }) });
  const ctrlC = (inside) => env.document.fire('keydown', { key: 'c', ctrlKey: true, target: { inside } });
  env.click('history');
  await flush();
  const focused = env.term.focused;
  env.document.fire('keydown', { key: 'c', ctrlKey: true, target: { inside: 'past' } });
  assert.equal(env.els.past.hidden, false);
  assert.equal(ctrlC().stopped, undefined);
  assert.equal(env.els.past.hidden, true);
  assert.equal(env.term.focused, focused + 1, 'the live screen has the keys again');
});

test('a key while the history is read gives the read up, and it never shows', async () => {
  let go;
  const hold = new Promise((r) => { go = r; });
  const env = await typing({ server: (n) => (n === 1 ? ticket() : n === 2 ? { hold, down: true } : { status: 200, text: 'old\n' }) });
  env.click('history');
  env.document.fire('keydown', { key: 'a' });
  // A second read shows; the first one's failure leaves it alone.
  env.click('history');
  await flush();
  assert.equal(env.els.past.hidden, false);
  go();
  await flush();
  assert.equal(env.els.past.hidden, false);
  assert.equal(env.els.note.hidden, true);
});
