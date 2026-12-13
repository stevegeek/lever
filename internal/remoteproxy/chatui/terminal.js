// The terminal document's script (stage 4, 4.4): one agent's tmux pane,
// drawn by the vendored xterm.js (window.Terminal, loaded before this module).
//
// The page opens in Watch. A session is two steps: POST
// /lever/api/agents/{agent}/terminal answers {ticket, cols, rows}; then a
// WebSocket to .../terminal/ws offers the protocols "lever-term.v1" and the
// ticket, which never goes into a URL. On the socket:
//
//   - a binary message is terminal bytes: the pane's output from the server,
//     keys from the page (at most inputChunk bytes each);
//   - a text message is one JSON control object.
//       page → server: {"type":"take"}, {"type":"release"},
//                      {"type":"tmux-keys","on":bool}
//       server → page: {"type":"state","cols":n,"rows":n,"you":bool,
//                       "typist":"handle","watchers":["handle",...],
//                       "tmuxKeys":bool}
//                      {"type":"refused","holder":"handle"}
//                      {"type":"released","reason":"idle"|"limit"|...}
//   - a close names its reason (the code is not read): "resized" and
//     "expired" open a new session at once, unless the session lived under
//     minLife; any other close reconnects after a pause. Every new session is
//     in Watch: the page never takes the keyboard by itself, and answers a
//     "you" it did not ask for with a release.
//
// For the server (package 9): xterm.js's own answers to the screen's queries
// (DA, DSR, OSC 10/11) arrive in the same binary messages as keys; the page
// cannot tell them apart. A long paste goes out in back-to-back frames with
// no pacing.
//
// The server decides who types (it drops input from a session without the
// keyboard); the page's Watch only mirrors it. Everything the server sends is
// written as text or into xterm.js; no markup is built from it.

export const PROTOCOL = 'lever-term.v1';
// An input frame is at most 4 KiB (4.4's limits); a WebSocket message from
// the browser at most 8 KiB.
export const inputChunk = 4096;
const retryDelays = [1000, 2000, 4000, 8000, 16000, 30000];
// A session that lived this long resets the pause before the next one.
const stableSession = 10000;
// A "resized" or "expired" session shorter than this reconnects after the
// pause instead of at once, so a server that closes every session at once
// cannot drive a loop.
const minLife = 3000;
// The ticket route's answer is waited for this long.
const ticketWait = 15000;
const agentRE = /^[a-z0-9][a-z0-9-]{0,62}$/;
const ticketRE = /^[A-Za-z0-9_-]{16,128}$/;
const maxHandle = 64;
const maxWatchers = 16;

// agentFromPath reads the agent from /lever/terminal/{agent}, or '' when
// the path holds none.
export function agentFromPath(path) {
  const m = /^\/lever\/terminal\/([^/]+)$/.exec(String(path));
  return m && agentRE.test(m[1]) ? m[1] : '';
}

// size checks one of the server's two integers: 1 to 500.
export function size(v) {
  return Number.isInteger(v) && v >= 1 && v <= 500 ? v : 0;
}

// handle bounds a login the server named, for display as text.
export function handle(v) {
  return typeof v === 'string' ? v.slice(0, maxHandle) : '';
}

// ctrlByte maps one character to its control byte, as a held Ctrl would
// ('c' → ^C), or '' when Ctrl does nothing to it.
export function ctrlByte(ch) {
  if (typeof ch !== 'string' || ch.length !== 1) return '';
  const c = ch.charCodeAt(0);
  if (c >= 97 && c <= 122) return String.fromCharCode(c - 96);
  if (c >= 64 && c <= 95) return String.fromCharCode(c - 64);
  if (c === 32) return '\x00';
  if (c === 63) return '\x7f';
  return '';
}

// keySequence is what a key of the bar sends. An arrow follows the pane's
// cursor-key mode, as xterm.js's own keys do.
export function keySequence(key, appCursor) {
  const arrow = { up: 'A', down: 'B', right: 'C', left: 'D' }[key];
  const csi = appCursor ? '\x1bO' : '\x1b\x5b';
  if (arrow) return csi + arrow;
  return { esc: '\x1b', tab: '\t', stab: '\x1b[Z', cc: '\x03', enter: '\r' }[key] || '';
}

// chunks splits bytes into input frames of at most inputChunk.
export function chunks(bytes) {
  const out = [];
  for (let i = 0; i < bytes.length; i += inputChunk) out.push(bytes.subarray(i, i + inputChunk));
  return out;
}

// fitFontSize scales a font so a screen of w × h pixels drawn at size fs
// fits availW × availH, within 5 to 18 px. A phone shows the whole pane,
// small.
export function fitFontSize(fs, w, h, availW, availH) {
  if (!(fs > 0 && w > 0 && h > 0 && availW > 0 && availH > 0)) return fs;
  const next = Math.floor(fs * Math.min(availW / w, availH / h) * 4) / 4;
  return Math.min(18, Math.max(5, next));
}

// closeAction says what follows a close: 'now' opens a new session at once,
// 'later' after the pause.
export function closeAction(reason, lived) {
  return (reason === 'resized' || reason === 'expired') && lived >= minLife ? 'now' : 'later';
}

const releaseNote = 'Anything left in the prompt is sent with the next message.';
const releasedWords = {
  idle: 'The keyboard was released after 10 minutes with no key.',
  limit: 'The keyboard was released after 60 minutes.',
};
const watchBanner = 'Watch only: your keys go nowhere. Start typing to take the keyboard; one person types at a time, and the audit log records it.';
const typingBanner = 'You hold the keyboard. What you type goes to the agent\'s tmux pane. Watch or Detach gives it back.';

function start() {
  const $ = (id) => document.getElementById(id);
  const el = {
    title: $('title'), back: $('back'), status: $('status'), type: $('type'), detach: $('detach'), banner: $('banner'),
    note: $('note'), term: $('term'), keys: $('keys'), agent: $('s-agent'), typing: $('s-typing'), watching: $('s-watching'),
    size: $('s-size'), since: $('s-since'), tmux: $('tmuxkeys'), attach: $('attach'),
  };
  const agent = agentFromPath(location.pathname);
  const note = (text) => {
    el.note.textContent = text;
    el.note.hidden = !text;
  };
  if (!agent || typeof Terminal !== 'function') {
    el.status.textContent = 'Closed';
    el.type.disabled = true;
    el.detach.hidden = true;
    note(agent ? 'The terminal could not load.' : 'There is no agent here you can open.');
    return;
  }
  document.title = agent + ' · terminal';
  el.title.textContent = 'Terminal · ' + agent;
  el.agent.textContent = agent;
  el.attach.textContent = 'lever attach ' + agent;
  el.back.setAttribute('href', '/lever/chat#agent=' + agent);

  // 4.4's settings: links do nothing, no window reports (the default), no
  // proposed API, 1,000 lines, the system's monospace, no addon. Title
  // changes and the bell are not listened to.
  const term = new Terminal({
    cols: 80,
    rows: 24,
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
    fontSize: 14,
    scrollback: 1000,
    allowProposedApi: false,
    disableStdin: true,
    cursorBlink: false,
    linkHandler: { activate() {}, allowNonHttpProtocols: false },
  });
  term.open(el.term);

  // mode: 'connecting', 'watch', 'typing' or 'stopped'.
  let mode = 'connecting';
  let ws = null;
  let openedAt = 0;
  let retries = 0;
  let timer = null;
  let ctrl = false;
  let cols = 0;
  let rows = 0;
  // gen counts connect()s: an older one that wakes finds itself stale.
  let gen = 0;
  // takePending: the page asked for the keyboard and has had no answer.
  let takePending = false;
  const coarse = !!(window.matchMedia && window.matchMedia('(pointer: coarse)').matches);
  const encoder = new TextEncoder();

  const setCtrl = (on) => {
    ctrl = on;
    const b = el.keys.querySelector('[data-key="ctrl"]');
    if (b) b.setAttribute('aria-pressed', on ? 'true' : 'false');
  };
  const render = () => {
    const typing = mode === 'typing';
    term.options.disableStdin = !typing;
    el.keys.hidden = !(typing && coarse);
    el.banner.textContent = typing ? typingBanner : watchBanner;
    el.status.className = 'status ' + (mode === 'watch' || typing ? 'live' : mode === 'stopped' ? 'off' : '');
    el.status.textContent = { connecting: 'Connecting', watch: 'Watching, live', typing: 'Typing', stopped: 'Closed' }[mode];
    el.type.textContent = typing ? 'Watch' : mode === 'stopped' ? 'Reconnect' : 'Start typing';
    el.type.disabled = mode === 'connecting';
    el.detach.hidden = mode === 'stopped';
    el.tmux.disabled = !(typing || mode === 'watch');
    if (!typing) setCtrl(false);
  };
  const setMode = (m) => {
    mode = m;
    render();
    if (m === 'typing') term.focus();
  };

  const fit = (tries = 3) => {
    const screen = el.term.querySelector('.xterm-screen');
    if (!screen) return;
    const fs = term.options.fontSize;
    // clientWidth and clientHeight hold the box's padding; the screen gets
    // what is inside it.
    const cs = getComputedStyle(el.term);
    const padW = (parseFloat(cs.paddingLeft) || 0) + (parseFloat(cs.paddingRight) || 0);
    const padH = (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
    const next = fitFontSize(fs, screen.offsetWidth, screen.offsetHeight, el.term.clientWidth - padW, el.term.clientHeight - padH);
    if (Math.abs(next - fs) >= 0.25) {
      term.options.fontSize = next;
      if (tries > 1) requestAnimationFrame(() => fit(tries - 1));
    }
  };
  if (typeof ResizeObserver === 'function') new ResizeObserver(() => fit()).observe(el.term);
  window.addEventListener('resize', () => fit());

  const setSize = (c, r) => {
    if (!c || !r) return;
    if (c !== cols || r !== rows) {
      cols = c;
      rows = r;
      term.resize(c, r);
      requestAnimationFrame(() => fit());
    }
    el.size.textContent = c + ' × ' + r;
  };

  const control = (obj) => {
    if (ws && ws.readyState === 1) ws.send(JSON.stringify(obj));
  };
  const sendBytes = (bytes) => {
    if (mode !== 'typing' || !ws || ws.readyState !== 1) return;
    for (const c of chunks(bytes)) ws.send(c);
  };
  const sendText = (s) => sendBytes(encoder.encode(s));

  // Keys and xterm.js's own answers reach the socket only while typing.
  term.onData((d) => {
    if (mode !== 'typing') return;
    if (ctrl) {
      // Ctrl holds for the next input only, whatever it is.
      const b = d.length === 1 ? ctrlByte(d) : '';
      setCtrl(false);
      if (b) d = b;
    }
    sendText(d);
  });
  term.onBinary((d) => {
    if (mode !== 'typing') return;
    const b = new Uint8Array(d.length);
    for (let i = 0; i < d.length; i++) b[i] = d.charCodeAt(i) & 0xff;
    sendBytes(b);
  });

  // The bar keeps the focus in xterm.js, so the phone's keyboard stays up.
  el.keys.addEventListener('pointerdown', (e) => e.preventDefault());
  el.keys.addEventListener('mousedown', (e) => e.preventDefault());
  el.keys.addEventListener('click', (e) => {
    const b = e.target && e.target.closest ? e.target.closest('button') : null;
    const key = b && b.getAttribute('data-key');
    if (!key || mode !== 'typing') return;
    if (key === 'ctrl') {
      setCtrl(!ctrl);
    } else {
      setCtrl(false);
      const seq = keySequence(key, !!(term.modes && term.modes.applicationCursorKeysMode));
      if (seq) term.input(seq, true);
    }
    term.focus();
  });

  const showSession = (s) => {
    el.typing.textContent = s.you ? 'you' : handle(s.typist) || 'nobody';
    const w = Array.isArray(s.watchers) ? s.watchers.map(handle).filter(Boolean) : [];
    el.watching.textContent = w.length ? w.slice(0, maxWatchers).join(', ') + (w.length > maxWatchers ? ' and ' + (w.length - maxWatchers) + ' more' : '') : 'you';
  };

  const onControl = (text) => {
    let m;
    try {
      m = JSON.parse(text);
    } catch {
      return;
    }
    if (!m || typeof m !== 'object') return;
    if (m.type === 'state') {
      setSize(size(m.cols), size(m.rows));
      showSession(m);
      if (typeof m.tmuxKeys === 'boolean') el.tmux.checked = m.tmuxKeys;
      if (m.you === true && mode === 'watch') {
        if (!takePending) {
          // The page never takes the keyboard by itself.
          control({ type: 'release' });
          return;
        }
        takePending = false;
        note('');
        setMode('typing');
      } else if (m.you !== true && mode === 'typing') {
        note(releaseNote);
        setMode('watch');
      }
    } else if (m.type === 'refused') {
      takePending = false;
      const who = handle(m.holder);
      note((who || 'Someone else') + ' is typing. One person types at a time.');
    } else if (m.type === 'released') {
      if (mode === 'typing') setMode('watch');
      note(((typeof m.reason === 'string' && Object.hasOwn(releasedWords, m.reason) ? releasedWords[m.reason] : 'The keyboard was released.')) + ' ' + releaseNote);
    }
  };

  const schedule = (delay) => {
    clearTimeout(timer);
    timer = setTimeout(connect, delay);
  };
  const retry = (text) => {
    const delay = retryDelays[Math.min(retries, retryDelays.length - 1)];
    retries++;
    note(text + ' Trying again in ' + Math.round(delay / 1000) + ' s.');
    setMode('connecting');
    schedule(delay);
  };
  const stop = (text) => {
    clearTimeout(timer);
    setMode('stopped');
    note(text);
  };

  // drop closes the current socket, if any, and forgets it.
  const drop = (reason) => {
    const sock = ws;
    ws = null;
    if (sock) sock.close(1000, reason);
  };

  async function connect() {
    clearTimeout(timer);
    drop('replaced');
    const my = ++gen;
    takePending = false;
    setMode('connecting');
    el.tmux.checked = false;
    let r;
    let body = null;
    const limit = new AbortController();
    const wait = setTimeout(() => limit.abort(), ticketWait);
    try {
      r = await fetch('/lever/api/agents/' + agent + '/terminal', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
        credentials: 'same-origin',
        cache: 'no-store',
        signal: limit.signal,
      });
      body = await r.json().catch(() => null);
    } catch {
      if (my === gen && mode === 'connecting') retry('The terminal is not reachable.');
      return;
    } finally {
      clearTimeout(wait);
    }
    if (my !== gen || mode !== 'connecting') return;
    switch (r.status) {
      case 200:
        break;
      case 404:
        stop('There is no agent here you can open.');
        return;
      case 403:
        stop('You may not open this terminal.');
        return;
      case 409:
        stop('The agent is not running. Start it from the chat, then Reconnect.');
        return;
      case 501:
        stop('This agent has no web terminal here. On the host, run: lever attach ' + agent);
        return;
      default:
        retry('The terminal did not open.');
        return;
    }
    const ticket = body && typeof body.ticket === 'string' && ticketRE.test(body.ticket) ? body.ticket : '';
    if (!ticket) {
      retry('The terminal did not open.');
      return;
    }
    setSize(size(body.cols), size(body.rows));
    let sock;
    try {
      sock = new WebSocket('wss://' + location.host + '/lever/api/agents/' + agent + '/terminal/ws', [PROTOCOL, ticket]);
    } catch {
      retry('The terminal did not open.');
      return;
    }
    sock.binaryType = 'arraybuffer';
    ws = sock;
    // A socket that is no longer the page's is closed, never used.
    sock.onopen = () => {
      if (ws !== sock) {
        sock.close(1000, 'replaced');
        return;
      }
      if (sock.protocol !== PROTOCOL) {
        sock.close(1000, 'protocol');
        return;
      }
      openedAt = Date.now();
      el.since.textContent = new Date(openedAt).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
      showSession({ you: false });
      setMode('watch');
    };
    sock.onmessage = (e) => {
      if (ws !== sock) return;
      if (typeof e.data === 'string') onControl(e.data);
      else term.write(new Uint8Array(e.data));
    };
    sock.onclose = (e) => {
      if (ws !== sock) return;
      ws = null;
      const was = mode;
      const lived = openedAt ? Date.now() - openedAt : 0;
      openedAt = 0;
      takePending = false;
      if (lived >= stableSession) retries = 0;
      const reason = e && typeof e.reason === 'string' ? e.reason : '';
      const left = was === 'typing' ? ' ' + releaseNote : '';
      if (closeAction(reason, lived) === 'now') {
        note((reason === 'resized' ? 'The pane changed size: a new session opens in Watch.' : 'The session reached its hour: a new one opens in Watch.') + left);
        setMode('connecting');
        schedule(0);
        return;
      }
      retry((reason === 'too fast' ? 'The screen sent output too fast.' : 'The session ended.') + left);
    };
  }

  el.type.addEventListener('click', () => {
    if (mode === 'watch') {
      note('');
      takePending = true;
      control({ type: 'take' });
    } else if (mode === 'typing') {
      control({ type: 'release' });
      setMode('watch');
      note(releaseNote);
    } else if (mode === 'stopped') {
      retries = 0;
      note('');
      connect();
    }
  });
  el.detach.addEventListener('click', () => {
    const was = mode;
    clearTimeout(timer);
    gen++;
    if (was === 'typing') control({ type: 'release' });
    drop('detach');
    stop('Detached.' + (was === 'typing' ? ' ' + releaseNote : ''));
  });
  el.tmux.addEventListener('change', () => control({ type: 'tmux-keys', on: !!el.tmux.checked }));

  render();
  connect();
}

if (typeof document !== 'undefined' && document.getElementById) start();
