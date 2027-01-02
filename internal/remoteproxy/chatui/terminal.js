// The terminal document's script (stage 4, 4.4): one agent's tmux pane,
// drawn by the vendored xterm.js (window.Terminal, loaded before this module).
//
// The same script runs the page (terminal.html) and the document of a frame
// (embedterminal.html; see start).
//
// The page opens in Watch. A session is two steps: POST
// /lever/api/agents/{agent}/terminal answers {ticket, cols, rows}; then a
// WebSocket to .../terminal/ws offers the protocols "lever-term.v1" and the
// ticket, which never goes into a URL. On the socket:
//
//   - a binary message is terminal bytes: the pane's output from the server,
//     keys from the page (at most inputChunk bytes each);
//   - a text message is one JSON control object. Its key is "type"; an
//     unknown type, an unknown field or a message that is not JSON is
//     ignored.
//       page -> server:
//         {"type":"take"}     asks for the keyboard;
//         {"type":"release"}  gives it back;
//         {"type":"active"}   the person typed: sent from real key presses,
//                             pastes and key-bar taps while typing, at most
//                             once per 10 s, never for xterm.js's own
//                             answers. The server's idle timer counts only
//                             these, not bytes;
//         {"type":"tmux-keys","on":bool}
//                             passes tmux's prefix (Ctrl-B) for this
//                             session only. The server ignores it from a
//                             session that does not hold the keyboard.
//       server -> page:
//         {"type":"state","cols":n,"rows":n,"you":bool,"typist":"handle",
//          "watchers":["handle",...],"tmuxKeys":bool}
//                             "typist" is "" when nobody types; "watchers"
//                             leaves out the receiving session and the
//                             typist. A take
//                             is answered by a state with "you" true or by
//                             a refused, before any other state: the next
//                             state without "you" ends the page's wait;
//         {"type":"refused","holder":"handle"}
//         {"type":"released","reason":"idle"|"limit"|...}
//   - a close names its reason (the code is not read). "resized" opens a new
//     session at once, at most once a minute; after that, and for any other
//     reason, unknown ones included, the page reconnects after a growing
//     pause. "too fast" stops: the person reconnects by hand. Every new
//     session is in Watch: the page never takes the keyboard by itself, and
//     answers a "you" it did not ask for with a release.
//
// For the server (package 9): xterm.js's own answers to the screen's queries
// (DA, DSR, OSC 10/11) arrive in the same binary messages as keys; the page
// cannot tell them apart. A long paste goes out in back-to-back frames with
// no pacing: above 64 KiB/s of input the server applies backpressure (stops
// reading the socket); it never drops input or closes for its rate.
//
// A hidden tab gives the keyboard back and closes its session after
// hiddenGrace, and reconnects in Watch when it is shown again; the page
// never connects by itself while hidden. A 401 stops: the person signs in
// again.
//
// The live screen holds no history: tmux keeps it. Scroll back (the button, or
// the wheel up) reads it, GET .../terminal/history, and draws it over the
// screen in a terminal of its own; the session goes on below.
//
// The server decides who types (it drops input from a session without the
// keyboard); the page's Watch only mirrors it. Everything the server sends is
// written as text or into xterm.js; no markup is built from it.

import { pageAt, under } from './base.js';

export const PROTOCOL = 'lever-term.v1';
// An input frame is at most 4 KiB (4.4's limits); a WebSocket message from
// the browser at most 8 KiB.
export const inputChunk = 4096;
const retryDelays = [1000, 2000, 4000, 8000, 16000, 30000];
// A session that lived this long, and did not end resized or too fast,
// resets the pause before the next one.
const stableSession = 10000;
// A "resized" close opens a new session at once only this often, so a
// server that closes every session cannot drive a loop.
const nowEvery = 60000;
// The ticket route's answer, and the socket's handshake, are waited for
// this long.
const ticketWait = 15000;
const handshakeWait = 15000;
// A take with no answer is forgotten after this long.
const takeWait = 5000;
// {"type":"active"} goes at most this often.
const activeEvery = 10000;
// A hidden tab keeps its session this long.
const hiddenGrace = 30000;
// Start typing ignores clicks this long after the page gains the focus or
// the button is enabled, so a click meant for something else, or a page
// that moves the button under the pointer, does not take the keyboard.
const clickGuard = 700;
// The history's rows; the server sends at most as many.
const pastRows = 2000;
const agentRE = /^[a-z0-9][a-z0-9-]{0,62}$/;
const ticketRE = /^[A-Za-z0-9_-]{16,128}$/;
const maxHandle = 64;
const maxWatchers = 16;

// agentFromPath reads the agent from <prefix>/lever/terminal/{agent}, or ''
// when the path holds none.
export function agentFromPath(path) {
  const at = pageAt(path);
  return at && agentRE.test(at.agent) ? at.agent : '';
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
// ('c' -> ^C), or '' when Ctrl does nothing to it.
export function ctrlByte(ch) {
  if (typeof ch !== 'string' || ch.length !== 1) return '';
  const c = ch.charCodeAt(0);
  if (c >= 97 && c <= 122) return String.fromCharCode(c - 96);
  if (c >= 64 && c <= 95) return String.fromCharCode(c - 64);
  if (c === 32) return '\x00';
  if (c === 63) return '\x7f';
  return '';
}

// The key bar's sequences; an arrow has two, for the pane's normal and
// application cursor-key modes, as xterm.js's own keys do.
const keySeqs = {
  up: ['\x1b[A', '\x1bOA'],
  down: ['\x1b[B', '\x1bOB'],
  right: ['\x1b[C', '\x1bOC'],
  left: ['\x1b[D', '\x1bOD'],
  esc: '\x1b',
  tab: '\t',
  stab: '\x1b[Z',
  cc: '\x03',
  enter: '\r',
};

// keySequence is what a key of the bar sends, or '' for no such key.
export function keySequence(key, appCursor) {
  if (typeof key !== 'string' || !Object.hasOwn(keySeqs, key)) return '';
  const seq = keySeqs[key];
  return Array.isArray(seq) ? seq[appCursor ? 1 : 0] : seq;
}

// cleanPaste keeps tab, CR and LF and drops every other control character
// (C0, DEL and C1), so a paste cannot carry ESC: it cannot end bracketed
// paste early and run what follows as typed keys.
export function cleanPaste(text) {
  return String(text).replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]/g, '');
}

// chunks splits bytes into input frames of at most inputChunk.
export function chunks(bytes) {
  const out = [];
  for (let i = 0; i < bytes.length; i += inputChunk) out.push(bytes.subarray(i, i + inputChunk));
  return out;
}

// fitFontSize scales a font so a screen of w x h pixels drawn at size fs
// fits availW x availH, within 5 to 18 px. A phone shows the whole pane,
// small.
export function fitFontSize(fs, w, h, availW, availH) {
  if (!(fs > 0 && w > 0 && h > 0 && availW > 0 && availH > 0)) return fs;
  const next = Math.floor(fs * Math.min(availW / w, availH / h) * 4) / 4;
  return Math.min(18, Math.max(5, next));
}

// closeAction says what follows a close at time now: 'stop' waits for the
// person, 'now' opens a new session at once, 'later' after the pause.
// lastNow is when a close last opened one at once.
export function closeAction(reason, now, lastNow) {
  if (reason === 'too fast') return 'stop';
  return reason === 'resized' && now - lastNow >= nowEvery ? 'now' : 'later';
}

const releaseNote = 'Anything left in the prompt is sent with the next message.';
const releasedWords = {
  idle: 'The keyboard was released after 10 minutes with no key.',
  limit: 'The keyboard was released after 60 minutes.',
};
const watchBanner = 'Watch only: your keys go nowhere. Start typing to take the keyboard; one person types at a time, and the audit log records it.';
const typingBanner = 'You hold the keyboard. What you type goes to the agent\'s tmux pane. Watch or Detach gives it back.';

function start() {
  // A frame's document has fewer parts than the page: one it lacks is an
  // element nobody sees.
  const $ = (id) => document.getElementById(id) || document.createElement('span');
  const el = {
    title: $('title'), back: $('back'), status: $('status'), type: $('type'), detach: $('detach'), banner: $('banner'),
    note: $('note'), term: $('term'), keys: $('keys'), agent: $('s-agent'), typing: $('s-typing'), watching: $('s-watching'),
    size: $('s-size'), since: $('s-since'), tmux: $('tmuxkeys'), attach: $('attach'), open: $('open'), history: $('history'), past: $('past'), pastTerm: $('pastterm'), live: $('live'),
  };
  const agent = agentFromPath(location.pathname);
  // framed: the document in a frame, beside a chat of this instance or on a
  // hub's page (hub). A hub's page could cover the frame or move the focus
  // into it. So there the server says whether it may type, the first click
  // after the focus comes never takes the keyboard, and the keyboard goes
  // back when the focus leaves.
  const page = (pageAt(location.pathname) || {}).page;
  const hub = page === 'embed/terminal';
  const framed = hub || page === 'own/terminal';
  let mayType = !hub;
  const note = (text) => {
    el.note.textContent = text;
    el.note.hidden = !text;
  };
  if (!agent || typeof Terminal !== 'function') {
    el.status.textContent = 'Closed';
    el.type.disabled = true;
    el.detach.hidden = true;
    el.banner.hidden = true;
    note(agent ? 'The terminal could not load.' : 'There is no agent here you can open.');
    return;
  }
  document.title = agent + ' · terminal';
  el.title.textContent = agent + ' · terminal';
  el.agent.textContent = agent;
  el.attach.textContent = 'lever attach ' + agent;
  el.back.setAttribute('href', under('/lever/chat#agent=' + agent));
  el.open.setAttribute('href', under(hub ? '/lever/go/' + agent + '/terminal' : '/lever/terminal/' + agent));
  el.open.hidden = false;

  // 4.4's settings: links do nothing, no window reports (the default), no
  // proposed API, 1,000 lines, the system's monospace, no addon. Title
  // changes and the bell are not listened to.
  const look = {
    cols: 80,
    rows: 24,
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
    fontSize: 14,
    scrollback: 1000,
    allowProposedApi: false,
    disableStdin: true,
    cursorBlink: false,
    theme: framed ? { background: '#0e1819' } : {},
    linkHandler: { activate() {}, allowNonHttpProtocols: false },
  };
  const term = new Terminal(look);
  term.open(el.term);

  // mode: 'connecting', 'watch', 'typing', 'paused' (closed while the tab
  // is hidden; it reconnects when shown) or 'stopped' (waits for the
  // person).
  let mode = 'connecting';
  let ws = null;
  let openedAt = 0;
  let retries = 0;
  // timer is the next connect, or the handshake's limit.
  let timer = null;
  let hideTimer = null;
  let ctrl = false;
  let cols = 0;
  let rows = 0;
  // gen counts connect()s: an older one that wakes finds itself stale.
  let gen = 0;
  // takePending: the page asked for the keyboard and has had no answer.
  let takePending = false;
  let takeTimer = null;
  // lastNow: when a close last opened a session at once.
  let lastNow = -Infinity;
  let lastActive = -Infinity;
  // Start typing ignores clicks until then.
  let guardUntil = 0;
  // On a hub's page: the focus came, and no click on Start typing since.
  let cold = hub;
  const coarse = !!(window.matchMedia && window.matchMedia('(pointer: coarse)').matches);
  const encoder = new TextEncoder();

  // press shows a toggle of the key bar as on or off.
  const press = (key, on) => {
    const b = el.keys.querySelector('[data-key="' + key + '"]');
    if (b) b.setAttribute('aria-pressed', on ? 'true' : 'false');
  };
  const setCtrl = (on) => {
    ctrl = on;
    press('ctrl', on);
  };
  const setTmux = (on) => {
    el.tmux.checked = on;
    press('tmux', on);
  };
  const render = () => {
    const typing = mode === 'typing';
    const closed = mode === 'stopped' || mode === 'paused';
    term.options.disableStdin = !typing;
    el.keys.hidden = !(typing && coarse);
    el.banner.className = typing ? 'banner on' : 'banner';
    el.banner.hidden = closed || (framed && mode === 'connecting');
    el.banner.textContent = !framed ? (typing ? typingBanner : watchBanner)
      : typing ? 'Your keys go to the agent, and messages to it wait until you stop. Never type a secret here: the agent owns this screen and can draw a false prompt.'
        : mayType ? 'Watch only until you start typing.' : 'Watch only: this instance does not allow typing from this page.';
    // In a frame as wide as a phone the whole text would cut the status.
    const narrow = framed && !!(window.matchMedia && window.matchMedia('(max-width: 420px)').matches);
    el.open.title = mayType ? 'Open in a tab' : 'Open in a tab to type';
    el.open.textContent = narrow ? el.open.title.replace(' in a tab', '') : el.open.title;
    el.status.className = 'status ' + (mode === 'watch' || typing ? 'live' : closed ? 'off' : '');
    el.status.textContent = { connecting: 'Connecting', watch: 'Watching, live', typing: 'Typing', paused: 'Paused', stopped: 'Closed' }[mode];
    el.type.textContent = typing ? (framed ? 'Stop typing' : 'Watch') : closed ? 'Reconnect' : mode === 'watch' && takePending ? 'Asking…' : 'Start typing';
    const disabled = mode === 'connecting' || (mode === 'watch' && takePending);
    if (el.type.disabled && !disabled) guardUntil = Date.now() + clickGuard;
    el.type.disabled = disabled;
    el.type.hidden = !mayType && !closed;
    el.detach.hidden = mode === 'stopped';
    // tmux keys are per session and only for the one who types.
    el.tmux.disabled = !typing;
    if (!typing) setCtrl(false);
  };
  const setMode = (m) => {
    // The button flips from Watch to Start typing in place: a click aimed
    // at Watch must not take the keyboard back.
    if (mode === 'typing' && m !== 'typing') guardUntil = Date.now() + clickGuard;
    mode = m;
    render();
    if (m === 'typing') term.focus();
  };
  const setPending = (on) => {
    takePending = on;
    clearTimeout(takeTimer);
    takeTimer = null;
    if (on) {
      takeTimer = setTimeout(() => {
        if (!takePending) return;
        setPending(false);
        note('No answer to Start typing. Try again.');
      }, takeWait);
    }
    render();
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
      if (past && past !== true) past.options.fontSize = next;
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
      backToLive();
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
  // active tells the server the person typed, at most once per activeEvery.
  // Only the person's own actions call it, never onData, which also carries
  // xterm.js's answers to the screen.
  const active = () => {
    if (mode !== 'typing') return;
    const now = Date.now();
    if (now - lastActive < activeEvery) return;
    lastActive = now;
    control({ type: 'active' });
  };

  // ---- scroll back ----
  // past is the history's terminal while it shows, true while it is read.
  let past = null;
  // reads counts them: a read that was given up finds itself stale.
  let reads = 0;
  const backToLive = () => {
    if (!past) return;
    reads++;
    if (past !== true) past.dispose();
    past = null;
    el.past.hidden = true;
    el.history.disabled = false;
    // The history or a button had the focus: the keys go to the agent again.
    if (mode === 'typing') term.focus();
  };
  const scrollBack = async (lines) => {
    if (past) return;
    past = true;
    const my = ++reads;
    el.history.disabled = true;
    let text;
    try {
      const r = await fetch(under('/lever/api/agents/' + agent + '/terminal/history'), { credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(ticketWait) });
      if (r.status !== 200) throw new Error(String(r.status));
      text = await r.text();
    } catch (e) {
      if (my !== reads) return;
      backToLive();
      note(e && e.message === '429' ? 'Too many reads of the history. Wait a minute.' : 'The history could not be read.');
      return;
    }
    if (my !== reads) return;
    el.past.hidden = false;
    past = new Terminal({ ...look, cols: term.cols, rows: term.rows, fontSize: term.options.fontSize, scrollback: pastRows, convertEol: true });
    past.open(el.pastTerm);
    const shown = past;
    // No cursor: this is not the screen that takes keys.
    past.write('\x1b[?25l' + text.replace(/\n$/, ''), () => {
      if (past === shown) past.scrollLines(-lines);
    });
  };
  const pastEnd = () => past && past !== true && past.buffer.active.viewportY >= past.buffer.active.baseY;
  el.history.addEventListener('click', () => scrollBack(Math.max(1, term.rows - 2)));
  el.live.addEventListener('click', backToLive);
  // The wheel would reach tmux, which scrolls the pane for everyone.
  el.term.addEventListener('wheel', (e) => {
    e.preventDefault();
    e.stopImmediatePropagation();
    if (e.deltaY < 0) scrollBack(3);
  }, { capture: true, passive: false });
  // The wheel and a finger scroll anywhere in the box, which can be taller
  // than the rows drawn. moved holds the part of a row not yet scrolled.
  let moved = 0;
  let touchY = 0;
  const drag = (px) => {
    if (!past || past === true) return;
    const screen = el.pastTerm.querySelector('.xterm-screen');
    moved += px / ((screen && screen.offsetHeight / past.rows) || 16);
    const n = Math.trunc(moved);
    moved -= n;
    if (n) past.scrollLines(n);
  };
  el.pastTerm.addEventListener('wheel', (e) => {
    e.preventDefault();
    e.stopImmediatePropagation();
    if (e.deltaY > 0 && pastEnd()) backToLive();
    else drag(e.deltaMode === 1 ? e.deltaY * 16 : e.deltaY);
  }, { capture: true, passive: false });
  el.pastTerm.addEventListener('touchstart', (e) => {
    touchY = e.touches[0].clientY;
  }, { passive: true });
  el.pastTerm.addEventListener('touchmove', (e) => {
    e.preventDefault();
    drag(touchY - e.touches[0].clientY);
    touchY = e.touches[0].clientY;
  }, { passive: false });
  // While the history shows, Page Up and Page Down move it and Escape closes
  // it, and none of them reaches the agent. Any other key is meant for the
  // live screen, which comes back.
  document.addEventListener('keydown', (e) => {
    if (!past || ['Shift', 'Control', 'Alt', 'Meta'].includes(e.key)) return;
    // A copy from the history, say.
    if ((e.ctrlKey || e.metaKey) && e.target && el.past.contains(e.target)) return;
    if (past === true) {
      if (e.key !== 'PageUp' && e.key !== 'PageDown') backToLive();
      return;
    }
    if (e.key === 'PageUp' || e.key === 'PageDown') past.scrollPages(e.key === 'PageUp' ? -1 : 1);
    else {
      // The focused button's own keys.
      if (e.target === el.live && (e.key === 'Enter' || e.key === ' ' || e.key === 'Tab')) return;
      backToLive();
      if (e.key !== 'Escape') return;
    }
    e.preventDefault();
    e.stopImmediatePropagation();
  }, true);

  // Keys and xterm.js's own answers reach the socket only while typing.
  term.onData((d) => {
    if (mode !== 'typing') return;
    if (ctrl) {
      // Ctrl holds for the next input only, whatever it is: an answer of
      // xterm.js's to the screen (a DSR, say) that comes first lets it go.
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
  el.term.addEventListener('keydown', () => active(), true);
  // A paste is taken before xterm.js sees it: its control characters go,
  // then xterm.js pastes the rest (bracketed when the pane asks).
  el.term.addEventListener('paste', (e) => {
    e.preventDefault();
    e.stopImmediatePropagation();
    if (mode !== 'typing') return;
    const text = e.clipboardData ? e.clipboardData.getData('text/plain') : '';
    active();
    if (text) term.paste(cleanPaste(text));
  }, true);

  // The bar keeps the focus in xterm.js, so the phone's keyboard stays up.
  el.keys.addEventListener('pointerdown', (e) => e.preventDefault());
  el.keys.addEventListener('mousedown', (e) => e.preventDefault());
  el.keys.addEventListener('click', (e) => {
    const b = e.target && e.target.closest ? e.target.closest('button') : null;
    const key = b && b.getAttribute('data-key');
    if (!key || mode !== 'typing') return;
    backToLive();
    active();
    if (key === 'ctrl') {
      setCtrl(!ctrl);
    } else if (key === 'tmux') {
      const on = !el.tmux.checked;
      setTmux(on);
      control({ type: 'tmux-keys', on });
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
    // watchers leaves out this session and the typist.
    el.watching.textContent = 'you' + (w.length ? ', ' + w.slice(0, maxWatchers).join(', ') + (w.length > maxWatchers ? ' and ' + (w.length - maxWatchers) + ' more' : '') : '');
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
      if (typeof m.tmuxKeys === 'boolean') setTmux(m.tmuxKeys);
      if (m.you === true && mode === 'watch') {
        if (!takePending) {
          // The page never takes the keyboard by itself.
          control({ type: 'release' });
          return;
        }
        setPending(false);
        note('');
        setMode('typing');
      } else if (m.you !== true && mode === 'typing') {
        note(releaseNote);
        setMode('watch');
      } else if (m.you !== true && takePending) {
        setPending(false);
      }
    } else if (m.type === 'refused') {
      setPending(false);
      const who = handle(m.holder);
      note((who || 'Someone else') + ' is typing. One person types at a time.');
    } else if (m.type === 'released') {
      if (mode === 'typing') setMode('watch');
      note(((typeof m.reason === 'string' && Object.hasOwn(releasedWords, m.reason) ? releasedWords[m.reason] : 'The keyboard was released.')) + ' ' + releaseNote);
    }
  };

  // autoConnect is every connect the person did not ask for: none while the
  // tab is hidden.
  const autoConnect = () => {
    if (document.visibilityState === 'visible') connect();
    else pause();
  };
  const schedule = (delay) => {
    clearTimeout(timer);
    timer = setTimeout(autoConnect, delay);
  };
  const retry = (text) => {
    const delay = retryDelays[Math.min(retries, retryDelays.length - 1)];
    retries++;
    note(text + ' Trying again in ' + Math.round(delay / 1000) + ' s.');
    setMode('connecting');
    schedule(delay);
  };
  // drop closes the current socket, if any, and forgets it.
  const drop = (reason) => {
    const sock = ws;
    ws = null;
    if (sock) sock.close(1000, reason);
  };
  // halt ends the session the page has, or the one it is opening, in mode
  // m ('stopped' or 'paused'), giving the keyboard back first.
  const halt = (m, reason, text) => {
    const was = mode;
    clearTimeout(timer);
    clearTimeout(hideTimer);
    hideTimer = null;
    gen++;
    if (was === 'typing') control({ type: 'release' });
    drop(reason);
    takePending = false;
    clearTimeout(takeTimer);
    setMode(m);
    note(text + (was === 'typing' ? ' ' + releaseNote : ''));
  };
  const stop = (text, reason = 'stop') => halt('stopped', reason, text);
  const pause = () => halt('paused', 'hidden', 'The tab was hidden, so the session closed. It opens again in Watch when you come back.');

  async function connect() {
    clearTimeout(timer);
    drop('replaced');
    // A socket that never opens must not count as a long session.
    openedAt = 0;
    const my = ++gen;
    takePending = false;
    clearTimeout(takeTimer);
    lastActive = -Infinity;
    setMode('connecting');
    setTmux(false);
    let r;
    let body = null;
    const limit = new AbortController();
    const wait = setTimeout(() => limit.abort(), ticketWait);
    try {
      r = await fetch(under('/lever/api/agents/' + agent + (hub ? '/watch' : '/terminal')), {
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
      case 401:
        stop('Sign in again, then Reconnect.');
        return;
      case 404:
        stop('There is no agent here you can open.');
        return;
      case 403:
        stop('You may not open this terminal.');
        return;
      case 409:
        stop(framed ? 'The agent is not running.' : 'The agent is not running. Start it from the chat, then Reconnect.');
        // In a frame it comes back with the agent.
        if (framed) schedule(retryDelays.at(-1));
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
    if (hub) mayType = body.typing === true;
    setSize(size(body.cols), size(body.rows));
    let sock;
    try {
      sock = new WebSocket('wss://' + location.host + under('/lever/api/agents/' + agent + '/terminal/ws'), [PROTOCOL, ticket]);
    } catch {
      retry('The terminal did not open.');
      return;
    }
    sock.binaryType = 'arraybuffer';
    ws = sock;
    timer = setTimeout(() => {
      if (ws !== sock) return;
      drop('timeout');
      retry('The terminal did not answer.');
    }, handshakeWait);
    // A socket that is no longer the page's is closed, never used.
    sock.onopen = () => {
      if (ws !== sock) {
        sock.close(1000, 'replaced');
        return;
      }
      clearTimeout(timer);
      if (sock.protocol !== PROTOCOL) {
        drop('protocol');
        retry('The terminal did not open.');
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
      clearTimeout(timer);
      ws = null;
      const was = mode;
      const now = Date.now();
      const lived = openedAt ? now - openedAt : 0;
      openedAt = 0;
      takePending = false;
      clearTimeout(takeTimer);
      const reason = e && typeof e.reason === 'string' ? e.reason : '';
      const left = was === 'typing' ? ' ' + releaseNote : '';
      const action = closeAction(reason, now, lastNow);
      if (action === 'stop') {
        stop('The screen sent output too fast, so the session closed. Reconnect opens a new one.');
        return;
      }
      if (reason !== 'resized' && lived >= stableSession) retries = 0;
      if (action === 'now') {
        lastNow = now;
        note('The pane changed size: a new session opens in Watch.' + left);
        setMode('connecting');
        schedule(0);
        return;
      }
      retry((reason === 'resized' ? 'The pane changed size again.' : 'The session ended.') + left);
    };
  }

  el.type.addEventListener('click', () => {
    if (mode === 'watch') {
      if (!mayType || takePending) return;
      if (cold || Date.now() < guardUntil) {
        cold = false;
        if (hub) note('Press Start typing once more to take the keyboard.');
        return;
      }
      note('');
      setPending(true);
      control({ type: 'take' });
    } else if (mode === 'typing') {
      control({ type: 'release' });
      setMode('watch');
      note(releaseNote);
    } else if (mode === 'stopped' || mode === 'paused') {
      retries = 0;
      note('');
      connect();
    }
  });
  el.detach.addEventListener('click', () => stop('Detached.', 'detach'));
  el.tmux.addEventListener('change', () => {
    const on = !!el.tmux.checked;
    setTmux(on);
    control({ type: 'tmux-keys', on });
  });
  // Beside this instance's own chat, the click that brings the focus into the
  // frame is the person's.
  window.addEventListener('focus', () => {
    if (!framed || hub) guardUntil = Date.now() + clickGuard;
    cold = hub;
  });
  if (hub) {
    window.addEventListener('blur', () => {
      if (takePending) {
        // An answer that still comes finds no one asking, and is released.
        setPending(false);
      } else if (mode === 'typing') {
        control({ type: 'release' });
        setMode('watch');
        note('You left the terminal, so the keyboard was released. ' + releaseNote);
      }
    });
  }
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      clearTimeout(hideTimer);
      hideTimer = null;
      guardUntil = Date.now() + clickGuard;
      if (mode === 'paused') connect();
    } else if (mode !== 'stopped' && mode !== 'paused' && !hideTimer) {
      hideTimer = setTimeout(() => {
        hideTimer = null;
        if (document.visibilityState !== 'visible' && mode !== 'stopped' && mode !== 'paused') pause();
      }, hiddenGrace);
    }
  });

  render();
  autoConnect();
}

if (typeof document !== 'undefined' && document.getElementById) start();
