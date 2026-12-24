// The framed terminal (embed.go): one agent's screen, to watch. It has no way
// to type: it sends nothing on its socket, and the server drops whatever
// comes on one opened with a /watch ticket. It takes nothing from the page
// that frames it: no message, no query, no fragment.

import { pageAt, under } from './base.js';

const PROTOCOL = 'lever-term.v1';
const NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;
const TICKET = /^[A-Za-z0-9_-]{16,128}$/;
const RETRY = [1000, 2000, 4000, 8000, 16000, 30000];
const STABLE_MS = 10000;
const WAIT_MS = 15000;
const HIDDEN_MS = 30000;

const size = (v) => (Number.isInteger(v) && v >= 1 && v <= 500 ? v : 0);

function start() {
  const $ = (id) => document.getElementById(id);
  const at = pageAt(location.pathname);
  const agent = at && NAME.test(at.agent) ? at.agent : '';
  const say = (status, note = '') => {
    $('status').textContent = status;
    $('note').textContent = note;
    $('note').hidden = !note;
  };
  if (!agent || typeof Terminal !== 'function') {
    say('Closed', 'The terminal could not load.');
    return;
  }
  const link = $('open');
  link.textContent = 'Open on this instance to type';
  link.setAttribute('href', under(`/lever/go/${agent}/terminal`));
  link.hidden = false;

  const box = $('term');
  const term = new Terminal({
    cols: 80, rows: 24, fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', fontSize: 14, scrollback: 1000,
    allowProposedApi: false, disableStdin: true, theme: { background: '#0e1819' }, cursorBlink: false, linkHandler: { activate() {}, allowNonHttpProtocols: false },
  });
  term.open(box);
  const fit = (tries = 3) => {
    const s = box.querySelector('.xterm-screen');
    const w = box.clientWidth - 16;
    const h = box.clientHeight - 16;
    if (!s || !(s.offsetWidth > 0 && s.offsetHeight > 0 && w > 0 && h > 0)) return;
    const was = term.options.fontSize;
    const next = Math.min(18, Math.max(5, Math.floor(was * Math.min(w / s.offsetWidth, h / s.offsetHeight) * 4) / 4));
    if (Math.abs(next - was) < 0.25) return;
    term.options.fontSize = next;
    if (tries > 1) requestAnimationFrame(() => fit(tries - 1));
  };
  new ResizeObserver(() => fit()).observe(box);
  const resize = (o) => {
    if (!size(o.cols) || !size(o.rows)) return;
    if (o.cols !== term.cols || o.rows !== term.rows) term.resize(o.cols, o.rows);
    requestAnimationFrame(() => fit());
  };

  let ws = null;
  let gen = 0;
  let retries = 0;
  let timer = 0;
  let hideTimer = 0;
  let paused = false;
  const drop = () => {
    gen++;
    clearTimeout(timer);
    const s = ws;
    ws = null;
    if (s) s.close(1000, 'closed');
  };
  const retry = (why) => {
    drop();
    const wait = RETRY[Math.min(retries++, RETRY.length - 1)];
    say('Connecting', `${why} Trying again in ${Math.round(wait / 1000)} s.`);
    timer = setTimeout(connect, wait);
  };
  const WORDS = {
    401: 'Sign in on this instance, then open this again.',
    403: 'You may not open this terminal.',
    404: 'There is no agent here you can open.',
    409: 'The agent is not running.',
    501: 'This agent has no web terminal here.',
  };
  async function connect() {
    drop();
    if (document.visibilityState !== 'visible') {
      paused = true;
      return;
    }
    const my = gen;
    say('Connecting');
    let r;
    let body;
    try {
      r = await fetch(under(`/lever/api/agents/${agent}/watch`), {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}', credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(WAIT_MS),
      });
      body = await r.json().catch(() => null);
    } catch {
      if (my === gen) retry('The terminal is not reachable.');
      return;
    }
    if (my !== gen) return;
    if (WORDS[r.status]) {
      say('Closed', WORDS[r.status]);
      // A stopped agent may start again.
      if (r.status === 409) timer = setTimeout(connect, RETRY.at(-1));
      return;
    }
    if (r.status !== 200 || !body || !TICKET.test(String(body.ticket))) {
      retry('The terminal did not open.');
      return;
    }
    resize(body);
    const sock = new WebSocket(`wss://${location.host}${under(`/lever/api/agents/${agent}/terminal/ws`)}`, [PROTOCOL, body.ticket]);
    sock.binaryType = 'arraybuffer';
    ws = sock;
    let opened = 0;
    timer = setTimeout(() => retry('The terminal did not answer.'), WAIT_MS);
    sock.onopen = () => {
      if (ws !== sock) return;
      clearTimeout(timer);
      opened = Date.now();
      say('Watching, live');
    };
    sock.onmessage = (ev) => {
      if (ws !== sock) return;
      if (typeof ev.data !== 'string') {
        term.write(new Uint8Array(ev.data));
        return;
      }
      try {
        const m = JSON.parse(ev.data);
        if (m && m.type === 'state') resize(m);
      } catch {
        // not a control message
      }
    };
    sock.onclose = (ev) => {
      if (ws !== sock) return;
      // Opening again at once would only meet the same limit, and spend the
      // opens the person's own terminal needs.
      if (ev.reason === 'too fast') {
        drop();
        say('Closed', 'The screen sent output too fast, so the session closed. Open this again to go on.');
        return;
      }
      if (ev.reason !== 'resized' && opened && Date.now() - opened > STABLE_MS) retries = 0;
      retry('The session ended.');
    };
  }
  document.addEventListener('visibilitychange', () => {
    clearTimeout(hideTimer);
    if (document.visibilityState === 'visible') {
      if (paused) {
        paused = false;
        connect();
      }
      return;
    }
    hideTimer = setTimeout(() => {
      drop();
      paused = true;
      say('Paused');
    }, HIDDEN_MS);
  });
  connect();
}

if (typeof document !== 'undefined') start();
