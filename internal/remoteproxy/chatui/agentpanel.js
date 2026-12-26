// An operator's tools for the agents on the chat page (plan 4.3, 4.5, 4.7):
// the live output panel (the Terminal tab of a chat with an agent; on a wide
// screen also, when the reader puts it there, a column beside the chat), the
// agent info modal (opened from the header, the member list or a sender's
// name), and the lifecycle buttons:
// start, suspend, restart, stop and new conversation for a worker; start,
// suspend, restart and new conversation for the manager (it has no stop).
// The terminal link opens /lever/terminal/<agent>.
//
// It reads what chat.js tells the page (the hooks are listed at the top of
// chat.js): the "lever:agents" event (the agent list: tier, states, roles)
// and the "lever:room" event (the open room); it sends "lever:room-request"
// at load and "lever:reload" after a button's run, and
// it fills its own nodes only (#live, #agentinfo). A contact gets none of it: the proxy and the broker refuse a
// contact every route used here all the same.
//
// SECURITY: everything read from the network (the pane's text above all,
// which an agent's tools write) is written as text only: textContent, never
// markup. No URL is built from network text: a link names an agent from the
// list, checked against the name rule and encoded. A test in the proxy
// package enforces this.

import { under } from './base.js';
import { NAME, api, chipText, oneLine, postJSON, shown, str } from './chatcore.js';

export const VERBS = ['start', 'suspend', 'restart', 'stop', 'new-conversation'];
export const VERB_LABEL = { start: 'Start', suspend: 'Suspend', restart: 'Restart', stop: 'Stop', 'new-conversation': 'New conversation' };

// The width of the live panel on a wide screen (the right-hand column) is
// the reader's to set: a grip on its left edge drags it, the arrow keys move
// it, and the choice lasts on the device. It keeps at least LIVE_CHAT_MIN px
// for the chat and never goes under LIVE_W_MIN, so a narrower window shrinks
// it to fit and a wider one gets the saved width back.
// LIVE_DOCK_KEY: '1' while the reader keeps the panel beside the chat.
export const LIVE_DOCK_KEY = 'lever.livedock';
export const LIVE_W_KEY = 'lever.livewidth';
export const LIVE_W_MIN = 320;
export const LIVE_W_DEFAULT = 448; // 28rem, the width before it could be set
export const LIVE_CHAT_MIN = 420;
export const LIVE_W_STEP = 24;

// clampLiveWidth is w kept between LIVE_W_MIN and what leaves the chat its
// share of a viewport vw px wide; a non-number is the default.
export function clampLiveWidth(w, vw) {
  const n = Number(w);
  const max = Math.max(LIVE_W_MIN, Math.floor(Number(vw) || 0) - LIVE_CHAT_MIN);
  const v = Number.isFinite(n) && n > 0 ? Math.round(n) : LIVE_W_DEFAULT;
  return Math.min(Math.max(v, LIVE_W_MIN), max);
}

// savedLiveWidth reads the stored width, 0 when none (or no storage).
export function savedLiveWidth(storage) {
  try {
    const n = Number(storage.getItem(LIVE_W_KEY));
    return Number.isFinite(n) && n > 0 ? n : 0;
  } catch {
    return 0;
  }
}

export function saveLiveWidth(storage, w) {
  try {
    storage.setItem(LIVE_W_KEY, String(Math.round(w)));
  } catch {
    // no storage: the width lasts until the page is closed
  }
}

export function agentPath(name, rest) {
  return `/lever/api/agents/${encodeURIComponent(str(name))}/${rest}`;
}

// terminalPath is the terminal document of a checked agent name, else ''.
export function terminalPath(name) {
  return NAME.test(str(name)) ? under(`/lever/terminal/${encodeURIComponent(name)}`) : '';
}

// The live stream (GET /lever/api/agents/<name>/live), read with fetch so a
// refusal's status is seen: 429 (too many streams) backs off longer than a
// fault. The server cleans each capture to at most 16 KiB; anything far past
// that is not the server's answer.
export const LIVE_TEXT_MAX = 64 * 1024;
export const LIVE_BUFFER_MAX = 1 << 20;
export const LIVE_BASE_MS = 5000; // the server's "retry: 5000"
export const LIVE_RATE_MS = 15000; // the first wait after a 429
export const LIVE_MAX_MS = 120000;

// liveBackoff is the wait before the next try, after n failures in a row.
export function liveBackoff(n, rate) {
  const base = rate ? LIVE_RATE_MS : LIVE_BASE_MS;
  return Math.min(base * 2 ** Math.max(0, Math.min(n, 10)), LIVE_MAX_MS);
}

// sseParser reads server-sent events from text chunks and calls onEvent(type,
// data) for each. push answers false when an event grows past the buffer
// cap: the stream is then dropped. It keeps where its search for a line end
// stopped (scan), so a long line that comes in many chunks is searched once,
// not again from its start on every chunk.
export function sseParser(onEvent) {
  let buf = '';
  let scan = 0; // buf holds no line end before here
  let type = '';
  let data = [];
  const line = (l) => {
    if (l === '') {
      if (data.length) onEvent(type || 'message', data.join('\n'));
      type = '';
      data = [];
      return;
    }
    if (l.startsWith(':')) return;
    const at = l.indexOf(':');
    const field = at < 0 ? l : l.slice(0, at);
    let value = at < 0 ? '' : l.slice(at + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'event') type = value;
    else if (field === 'data') data.push(value);
  };
  return {
    push(chunk) {
      buf += chunk;
      const end = /[\r\n]/g;
      let start = 0; // the first character not yet read as a line
      for (;;) {
        end.lastIndex = Math.max(start, scan);
        const m = end.exec(buf);
        if (!m) {
          scan = buf.length;
          break;
        }
        // A lone \r at the end may be half of a \r\n.
        if (m[0] === '\r' && m.index === buf.length - 1) {
          scan = m.index;
          break;
        }
        line(buf.slice(start, m.index));
        start = m.index + (m[0] === '\r' && buf[m.index + 1] === '\n' ? 2 : 1);
      }
      if (start) {
        buf = buf.slice(start);
        scan -= start;
      }
      return buf.length + data.reduce((n, d) => n + d.length, 0) <= LIVE_BUFFER_MAX;
    },
  };
}

// liveFrame is a pane event's data as the page uses it, or null.
export function liveFrame(data) {
  let b;
  try {
    b = JSON.parse(data);
  } catch {
    return null;
  }
  if (!b || typeof b !== 'object') return null;
  const at = Date.parse(str(b.at));
  const tooLarge = b.tooLarge === true;
  return {
    text: tooLarge ? '' : str(b.text).slice(0, LIVE_TEXT_MAX),
    truncated: b.truncated === true,
    tooLarge,
    stale: b.stale === true,
    at: Number.isNaN(at) ? 0 : at,
  };
}

// liveFrameNote is what the panel says about a frame ('' for nothing) and
// whether its text is greyed out (not the pane as it is now).
export function liveFrameNote(f) {
  if (f.tooLarge) return { note: 'The pane is too large to show. The text here is older.', grey: true };
  if (f.stale) return { note: 'The pane cannot be read now. The text here is the last read.', grey: true };
  if (f.truncated) return { note: 'Some lines were too long and were cut.', grey: false };
  return { note: '', grey: false };
}

// liveRefusal is the panel's sentence for a stream that did not open or
// ended, and whether to try again.
export function liveRefusal(status, name, waitMs) {
  const again = waitMs > 0 ? ` Trying again in ${Math.ceil(waitMs / 1000)} s.` : '';
  switch (status) {
    case 403:
      return { text: `Only an operator can watch ${name}.`, retry: false };
    case 429:
      return { text: `Too many live views at once: 4 agents for each person, 8 for the instance.${again}`, retry: true };
    case -1:
      return { text: 'Sign-in is needed again: reload the page.', retry: false };
    case 0:
      return { text: `Cannot reach the server.${again}`, retry: true };
    default:
      return { text: `The live output cannot be read now.${again}`, retry: true };
  }
}

// ago is "updated … ago" for a capture time at, in ms, against now.
export function ago(at, now) {
  if (!at) return '';
  const s = Math.max(0, Math.round((now - at) / 1000));
  if (s < 60) return `updated ${s} s ago`;
  const m = Math.floor(s / 60);
  if (m < 60) return `updated ${m} min ago`;
  return `updated ${Math.floor(m / 60)} h ago`;
}

// The buttons. offered: shown for this agent; enabled: its state allows
// the verb now. The proxy and the broker decide again; these only spare a
// press that would be refused.
export function verbsFor(a, roster) {
  const out = {};
  for (const v of VERBS) out[v] = { offered: false, enabled: false };
  if (!a || !roster || roster.tier !== 'operator' || a.access !== 'message') return out;
  const s = str(a.state);
  const manager = a.role === 'manager';
  const on = (v, offered, enabled) => (out[v] = { offered, enabled: offered && enabled && s !== 'unknown' });
  if (manager) {
    on('start', true, ['suspended', 'stopped', 'error'].includes(s));
    on('suspend', true, s === 'running');
    on('restart', true, s === 'running');
    on('new-conversation', roster.newConversation === true, s === 'running' || s === 'suspended');
    return out;
  }
  on('start', true, ['suspended', 'stopped', 'error', 'no-record'].includes(s));
  on('suspend', true, ['running', 'starting', 'error'].includes(s));
  on('restart', true, s === 'running');
  on('stop', true, ['running', 'starting', 'suspended', 'error'].includes(s));
  on('new-conversation', true, ['running', 'suspended', 'stopped', 'error'].includes(s));
  return out;
}

// queuedText names the messages a new conversation delivers: '' when there
// are none or the count is not known.
export function queuedText(queued) {
  if (!Number.isSafeInteger(queued) || queued <= 0) return '';
  return queued === 1 ? ' 1 waiting message will be delivered to the new conversation.' : ` ${queued} waiting messages will be delivered to the new conversation.`;
}

// confirmText is the question asked before a verb is sent (always asked).
// queued is the agent's waiting messages (info's queued), for New
// conversation; undefined when not known.
export function confirmText(verb, a, queued) {
  const n = a.name;
  const manager = a.role === 'manager';
  const working = a.state === 'running' && a.activity === 'working' ? ` ${n} is working now: its turn is cut off.` : '';
  switch (verb) {
    case 'start':
      if (!manager && a.state === 'stopped') return `${n} was stopped, so Start begins a new conversation. What the stop left is saved on the host first. Start ${n}?`;
      if (!manager && a.state === 'no-record') return `Start ${n} on its task?`;
      return `Start ${n}? It continues its conversation.`;
    case 'suspend':
      if (manager) return `Suspend ${n}? Its container stops and its conversation is kept. The workers, the broker and this page keep running, and Start here brings it back. If this page goes down too, \`lever up\` on the host brings it back.${working}`;
      return `Suspend ${n}? Its container stops and its conversation is kept: Start continues it.${working}`;
    case 'restart':
      return `Restart ${n}? It gets a new container on the same conversation.${working}`;
    case 'stop':
      return `Stop ends ${n}'s conversation. Suspend keeps it. Stop ${n}?${working}`;
    case 'new-conversation':
      if (manager) return `Start ${n} on a new conversation? lever backs up the current one (it can be restored on the host) and ${n} starts again with its boot prompt. Its context is cleared.${queuedText(queued)}${working}`;
      return `Start a new conversation for ${n}? The current one is saved on the host first.${queuedText(queued)}${working}`;
  }
  return '';
}

// forceText asks again when the manager is in a turn (409 busy).
export function forceText(verb, name) {
  const what = { suspend: 'suspend it', restart: 'restart it', 'new-conversation': 'start a new conversation' }[verb] || 'go on';
  return `${name} is in the middle of a turn. Interrupt it and ${what} anyway?`;
}

// pendingText is said while a verb runs.
export function pendingText(verb, name) {
  return {
    start: `starting ${name}…`,
    suspend: `suspending ${name}…`,
    restart: `restarting ${name}…`,
    stop: `stopping ${name}…`,
    'new-conversation': `starting ${name} on a new conversation…`,
  }[verb] || '';
}

const BACKUP_ID = /^[0-9]{8}T[0-9]{6}Z(-[0-9]{1,3})?$/;

function doneText(verb, a, body, wasStopped) {
  const n = a.name;
  switch (verb) {
    case 'start':
      return wasStopped && a.role !== 'manager' ? `${n} started on a new conversation; what the stop left is saved on the host.` : `${n} is starting.`;
    case 'suspend':
      return `${n} is suspended; its conversation is kept.`;
    case 'restart':
      return `${n} restarted on the same conversation.`;
    case 'stop':
      return `${n} is stopped; its conversation is ended.`;
    case 'new-conversation': {
      if (a.role !== 'manager') return `${n} is on a new conversation. The old one is saved on the host: \`lever worker session list ${n}\` shows it.`;
      const backup = str(body && body.backup);
      if (BACKUP_ID.test(backup)) return `${n} is on a new conversation. The old one is backup ${backup}: \`lever conversation restore ${backup}\` on the host puts it back.`;
      return `${n} is on a new conversation.`;
    }
  }
  return '';
}

// The broker's reasons the page names (the proxy passes one safe token).
function reasonText(reason, verb, a) {
  const n = a.name;
  const fresh = `\`lever worker new-session ${n}\` on the host starts a new conversation without a copy of the old one.`;
  switch (reason) {
    case 'phase-changed':
      return `${n}'s state changed meanwhile; nothing was changed. Look again and retry.`;
    case 'already-running':
      return `${n} is already running; nothing was changed.`;
    case 'already-halted':
      return `${n} already is ${verb === 'stop' ? 'stopped' : 'halted'}; nothing was changed.`;
    case 'not-running':
      return `${n} is not running; nothing was changed.`;
    case 'not-asleep':
      return `${n} is neither suspended nor stopped; nothing was changed.`;
    case 'no-record':
      return `${n} has no record; Start starts it on its task.`;
    case 'session-too-large':
    case 'session-unsaveable':
    case 'session-store':
      return `${n}'s current conversation cannot be saved (${reason}), so it was not replaced. ${fresh}`;
    case 'session-limit':
      return `${n} keeps as many saved conversations as it may. \`lever worker session delete ${n} SESSION\` on the host makes room; nothing was changed.`;
    case 'sessions-off':
      return `lever keeps no saved conversations on this instance, so the current one cannot be saved. ${fresh}`;
    case 'worker-cap':
    case 'template-busy':
    case 'memory-busy':
      return `Too many agents are running to start ${n} now (${reason}).`;
    case 'past-deadline':
      return `${n} is past its template's longest run time.`;
    case 'busy':
      return `lever is already changing ${n}; try again when it is done.`;
    case 'not-a-worker':
      return `${n} is not an agent lever can change from here; nothing was changed.`;
    case 'revoked':
      return `${n}'s identity is revoked, so lever will not change it; nothing was changed. \`lever doctor\` on the host shows why.`;
    case 'bad-session':
      return `lever could not name ${n}'s new conversation; nothing was changed. Try again.`;
  }
  return '';
}

// TEXT: one fixed sentence per word of the proxy's answer.
function wordText(word, verb, a, status) {
  const n = a.name;
  const manager = a.role === 'manager';
  switch (word) {
    case 'not-allowed':
      return 'Only an operator can do this.';
    case 'bad-request':
      return 'The request was refused.';
    case 'running':
      return `${n} is already running.`;
    case 'not-running':
      return verb === 'restart' ? `${n} is not running: Start starts it.` : `${n} is not running; nothing was changed.`;
    case 'no-record':
      return manager ? `${n} has no record: \`lever up\` on the host creates it.` : `${n} has no record; Start starts it on its task.`;
    case 'unknown':
      return `${n}'s state is not known now; try again in a moment.`;
    case 'busy':
      return `${n} is in the middle of a turn; nothing was changed.`;
    case 'in-progress':
      return manager
        ? 'lever is already changing the manager (a button, a new conversation, a restore, or lever up, apply, stop or reload). Try again when it is done.'
        : `Another change to ${n} is running; try again when it is done.`;
    case 'unavailable':
      return 'This is not available on this instance.';
    case 'config-changed':
      return 'lever.yaml changed since the last apply; run `lever apply` on the host.';
    case 'suspended-start-failed':
      return `${n} was suspended, but its start failed. Start tries again; \`lever doctor\` on the host shows why.`;
    case 'timeout':
      return `lever did not finish in time; ${n}'s state in the list shows how it ended.`;
    case 'origin':
      return 'The request was refused.';
  }
  return status ? `${VERB_LABEL[verb] || verb} ${n}: refused (HTTP ${status}).` : '';
}

// refusalText is the sentence for a refused or failed verb: a fixed one for
// each word and reason, never the answer's own text.
export function refusalText(verb, a, status, body, retryAfter) {
  const b = body && typeof body === 'object' ? body : {};
  const word = str(b.error);
  const reason = /^[a-z0-9-]{1,40}$/.test(str(b.reason)) ? b.reason : '';
  if (word === 'rate-limited') {
    const s = Number.parseInt(str(retryAfter), 10);
    return Number.isInteger(s) && s > 0 && s < 100000 ? `Too many changes in a short time; try again in ${s} s.` : 'Too many changes in a short time; try again in a minute.';
  }
  if (word === 'refused' || word === 'failed') {
    const known = reasonText(reason, verb, a);
    if (known) return known;
    if (word === 'refused') return `lever refused to ${(VERB_LABEL[verb] || verb).toLowerCase()} ${a.name}${reason ? ` (${reason})` : ''}.`;
    return `lever could not ${(VERB_LABEL[verb] || verb).toLowerCase()} ${a.name}${reason ? ` (${reason})` : ''}; \`lever doctor\` on the host shows why.`;
  }
  const t = wordText(word, verb, a, status);
  if (t) return t;
  return `No answer from the server: ${a.name} may have changed all the same; the list shows its state.`;
}

// outcome reads a verb's answer or its status: null while it runs (or the
// read failed), else {text, bad}.
export function outcome(verb, a, status, body, wasStopped) {
  const b = body && typeof body === 'object' ? body : {};
  if (status === 200 && b.state === 'ok') return { text: doneText(verb, a, b, wasStopped), bad: false };
  if (status === 200 && b.state === 'failed') return { text: refusalText(verb, a, status, b), bad: true };
  if (status === 404) return { text: lostText(a.name), bad: false };
  return null;
}

// The server no longer holds the run (it restarted), or the page stopped
// waiting: neither says it failed.
export function lostText(name) {
  return `The page lost track of the change to ${name}; the list shows its state.`;
}

// The info modal (GET /lever/api/agents/<name>/info). An absent value is a
// dash; nothing is guessed.
export const DASH = '—';

function count(n) {
  return Number.isSafeInteger(n) && n >= 0 ? n : null;
}

function num(n) {
  return n.toLocaleString('en-US');
}

function clock(t, now) {
  const d = new Date(t);
  const hm = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return d.toDateString() === new Date(now).toDateString() ? hm : `${d.toLocaleDateString([], { day: 'numeric', month: 'short' })} ${hm}`;
}

function time(v) {
  const t = Date.parse(str(v));
  return Number.isNaN(t) || t <= 0 ? 0 : t;
}

// duration is "1 h 02 min", "5 min", "2 d 3 h", "less than a minute".
export function duration(ms) {
  const m = Math.floor(Math.max(0, ms) / 60000);
  if (m < 1) return 'less than a minute';
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  if (h < 24) return `${h} h ${String(m % 60).padStart(2, '0')} min`;
  return `${Math.floor(h / 24)} d ${h % 24} h`;
}

const ROLE = { manager: 'manager', worker: 'worker', spawned: 'spawned agent' };
const NETWORK = { closed: 'closed, allow-list only', open: 'open' };

// infoHead is the modal's sub line: role, who started it and when.
export function infoHead(info, now) {
  const role = ROLE[str(info.role)] || 'agent';
  const by = oneLine(info.startedBy, 64);
  const at = time(info.created);
  if (by && at) return `${role} · started by ${by} at ${clock(at, now)}`;
  if (by) return `${role} · started by ${by}`;
  return role;
}

// infoRows is the modal's facts as [label, value] pairs, every value text.
export function infoRows(info, now) {
  const rows = [];
  const state = oneLine(info.state, 40) || DASH;
  const activity = oneLine(info.activity, 40);
  const since = time(info.activitySince);
  rows.push(['State', `${activity && activity !== state ? `${state} · ${activity}` : state}${since ? ` since ${clock(since, now)}` : ''}`]);
  rows.push(['Doing', oneLine(info.doing, 200) || DASH]);
  rows.push(['Model', oneLine(info.model, 80) || DASH]);
  const used = count(info.contextTokens);
  const window = count(info.contextWindow);
  rows.push(['Context used', used !== null && window ? `${Math.round((used * 100) / window)}% (${num(used)} of ${num(window)} tokens)` : DASH]);
  const today = count(info.todayTokens);
  rows.push(['Tokens today', today !== null ? num(today) : DASH]);
  const up = time(info.upSince);
  const restarts = count(info.restarts);
  const upText = up ? duration(now - up) : DASH;
  const restartText = restarts === null ? '' : restarts === 0 ? 'no restarts' : restarts === 1 ? '1 restart' : `${restarts} restarts`;
  rows.push(['Up for', restartText ? `${upText}, ${restartText}` : upText]);
  rows.push(['Template', oneLine(info.template, 64) || DASH]);
  // Who started it is in the head line (infoHead), not here again.
  const rooms = Array.isArray(info.rooms) ? info.rooms.slice(0, 64).map((r) => oneLine(r, 80)).filter(Boolean) : [];
  rows.push(['Rooms', rooms.length ? rooms.map((r) => `# ${r}`).join(', ') : DASH]);
  const folder = oneLine(info.folder, 200);
  rows.push(['Folder', folder ? `${folder} (${info.folderWritable === true ? 'read-write' : 'read-only'})` : DASH]);
  const net = str(info.network);
  rows.push(['Network', Object.hasOwn(NETWORK, net) ? NETWORK[net] : oneLine(net, 60) || DASH]);
  return rows;
}

// infoError is the modal's sentence for an info read that failed.
export function infoError(status, name) {
  if (status === 403) return `Only an operator can see ${name}'s details.`;
  if (status === 503) return 'Agent details are not available on this instance.';
  if (!status) return 'Cannot reach the server.';
  return `${name}'s details cannot be read now (HTTP ${status}).`;
}

// pickAgent is the agent the live panel shows: the person's own pick, else
// the open room's agent (a room of two), else a running agent of the open
// room, else any of its agents, else the one shown, else the manager.
export function pickAgent(agents, room, picked, shownName) {
  const mine = new Set(agents.map((a) => a.name));
  if (picked && mine.has(picked)) return picked;
  if (room) {
    if (room.agent && mine.has(room.agent)) return room.agent;
    const members = (Array.isArray(room.members) ? room.members : []).filter((m) => m && m.kind === 'agent' && mine.has(m.name));
    const running = members.find((m) => m.state === 'running');
    if (running) return running.name;
    if (members.length) return members[0].name;
  }
  if (shownName && mine.has(shownName)) return shownName;
  const mgr = agents.find((a) => a.role === 'manager');
  return mgr ? mgr.name : agents.length ? agents[0].name : '';
}

// ---------------------------------------------------------------------------
// The page. Only runs where chat.html's nodes are.

const POLL_MS = 3000;
// A verb's status is read every POLL_MS until POLL_DEADLINE_MS have passed:
// a worker's new conversation has 15 minutes in the broker, and the
// proxy's budget for a run (remoteproxy.LifeBudget) is 25. A deadline, not
// a count of reads, so a slow read or a wait after a 429 never stretches
// it. A 429 doubles the wait, up to POLL_MAX_MS, and the page keeps waiting.
export const POLL_DEADLINE_MS = 30 * 60000;
const POLL_MAX_MS = 60000;
// The info answer is used again for this long (the proxy caches it as long).
const INFO_MS = 5000;
// A stream that ends sooner than this is a failure for the backoff, even
// one that carried frames: a server that drops each stream at once is not
// reconnected to every 5 s.
export const LIVE_SHORT_MS = 30000;
const WHEN_MS = 5000;
// After gone, a list that still says running this much later is a new run.
const GONE_MS = 40000;

function start() {
  const $ = (id) => document.getElementById(id);
  const el = {
    live: $('live'),
    toggle: $('livetoggle'),
    grip: $('livegrip'),
    dot: $('livedot'),
    agent: $('liveagent'),
    when: $('livewhen'),
    term: $('liveterm'),
    about: $('liveabout'),
    body: $('livebody'),
    note: $('livenote'),
    text: $('livetext'),
    msg: $('livemsg'),
    info: $('agentinfo'),
    infodot: $('infodot'),
    infoname: $('infoname'),
    infosub: $('infosub'),
    infoclose: $('infoclose'),
    infoclear: $('infoclear'),
    infonote: $('infonote'),
    facts: $('infofacts'),
    infoterm: $('infoterm'),
    infomsg: $('infomsg'),
    about2: $('about'),
    more: $('more'),
    members: $('members'),
    list: $('list'),
    room: $('room'),
  };
  const btn = {};
  for (const where of ['live', 'info']) {
    for (const v of VERBS) {
      const b = $(`${where}-${v}`);
      btn[`${where}-${v}`] = b;
      b.addEventListener('click', () => {
        const name = where === 'live' ? liveName : infoName;
        if (name) void press(name, v);
      });
    }
  }
  let roster = null; // {tier, newConversation, agents}
  let room = null; // the open room, as chat.js last told it
  let roomSeen = false; // chat.js has told it once
  let roomId = '';
  let picked = ''; // the agent the person chose in the panel
  let liveName = ''; // the agent the panel shows
  const wide = window.matchMedia('(min-width: 1100px)');
  const none = { getItem: () => null, setItem() {} };
  const store = () => {
    try {
      return typeof localStorage === 'undefined' ? none : localStorage;
    } catch {
      return none; // storage blocked: reading the global throws
    }
  };
  let docked = false; // the reader keeps the panel beside the chat (wide screens)
  try {
    docked = store().getItem(LIVE_DOCK_KEY) === '1';
  } catch {
    // no storage: not docked
  }
  let live = null; // the stream: {name, ctl}
  let liveFails = 0; // failures in a row
  let liveTimer = 0;
  let liveAt = 0; // the shown capture's time
  let gone = null; // {name, down, at}: the stream said gone; wait for a new run
  let refused = ''; // the agent whose stream was refused for good (403, sign-in)
  let whenTimer = 0;
  let infoName = ''; // the agent the modal shows
  let infoSeq = 0;
  let opener = null; // focus goes back here when the modal closes
  const infos = new Map(); // agent → {at, body}: the last info answer
  const busy = new Set(); // agents with a verb running
  const results = new Map(); // agent → {text, bad}: the last verb's end

  const operator = () => !!roster && roster.tier === 'operator';
  const agents = () => (roster ? roster.agents.filter((a) => a.access === 'message') : []);
  const agentOf = (name) => agents().find((a) => a.name === name) || null;

  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

  function link(a, name) {
    const p = terminalPath(name);
    a.hidden = !p;
    if (p) a.setAttribute('href', p);
  }

  // ---- the buttons -------------------------------------------------------

  function syncButtons(where, name) {
    const a = agentOf(name);
    const vs = verbsFor(a, roster);
    for (const v of VERBS) {
      const b = btn[`${where}-${v}`];
      b.hidden = !vs[v].offered;
      b.disabled = !vs[v].enabled || busy.has(name);
    }
    const r = results.get(name);
    const m = where === 'live' ? el.msg : el.infomsg;
    shown(m, r ? r.text : '');
    m.className = r && r.bad ? 'agentmsg bad' : 'agentmsg';
  }

  function setResult(name, text, bad) {
    if (text) results.set(name, { text, bad });
    else results.delete(name);
    syncAll();
  }

  // readInfo is name's info answer: the one read in the last INFO_MS, else a
  // new read. {status, body}; a failed read is not kept.
  async function readInfo(name) {
    const had = infos.get(name);
    if (had && Date.now() - had.at < INFO_MS) return { status: 200, body: had.body };
    const res = await api(agentPath(name, 'info'));
    if (res.status === 200 && res.body && typeof res.body === 'object') infos.set(name, { at: Date.now(), body: res.body });
    return res;
  }

  // The verbs ask with the browser's own confirm, not a question in the
  // page as the room dialogs do: the panel's buttons sit on the page, not in
  // a dialog with room for one, and window.confirm is modal, keeps the focus
  // and cannot be pressed by a click meant for something else that moved
  // under the pointer. The room dialogs show the broker's question, which
  // can be long, inside their own modal.
  async function press(name, verb) {
    let a = agentOf(name);
    if (!a || busy.has(name) || !verbsFor(a, roster)[verb].enabled) return;
    let queued;
    if (verb === 'new-conversation') {
      busy.add(name);
      syncAll();
      const info = await readInfo(name);
      busy.delete(name);
      syncAll();
      const q = info.status === 200 && info.body && typeof info.body === 'object' ? info.body.queued : undefined;
      queued = Number.isSafeInteger(q) ? q : undefined;
      // The list may have changed while the info was read.
      a = agentOf(name);
      if (!a || busy.has(name) || !verbsFor(a, roster)[verb].enabled) return;
    }
    if (!window.confirm(confirmText(verb, a, queued))) return;
    const wasStopped = a.state === 'stopped';
    busy.add(name);
    setResult(name, pendingText(verb, name), false);
    try {
      const path = agentPath(name, verb);
      let res = await postJSON(path, {});
      if (res.status === 409 && res.body && res.body.error === 'busy' && a.role === 'manager') {
        if (!window.confirm(forceText(verb, name))) {
          setResult(name, '', false);
          return;
        }
        res = await postJSON(path, { force: true });
      }
      let out = res.status === 200 ? outcome(verb, a, res.status, res.body, wasStopped) : null;
      if (res.status !== 202 && !out) {
        setResult(name, refusalText(verb, a, res.status, res.body, res.retryAfter), true);
        return;
      }
      const id = res.body && typeof res.body.id === 'string' ? res.body.id : '';
      const deadline = Date.now() + POLL_DEADLINE_MS;
      let wait = POLL_MS;
      while (!out && Date.now() < deadline) {
        await sleep(wait);
        const s = await postJSON(agentPath(name, 'status'), { id });
        // Too many reads: wait longer, and keep waiting.
        if (s.status === 429) {
          wait = Math.min(wait * 2, POLL_MAX_MS);
          continue;
        }
        wait = POLL_MS;
        out = outcome(verb, a, s.status, s.body, wasStopped);
        // A refused read will not pass by waiting (a lost tier, a bad id).
        if (!out && s.status >= 400 && s.status < 500) out = { text: refusalText(verb, a, s.status, s.body, s.retryAfter), bad: true };
      }
      if (!out) out = { text: lostText(name), bad: false };
      setResult(name, out.text, out.bad);
    } finally {
      busy.delete(name);
      infos.delete(name);
      document.dispatchEvent(new CustomEvent('lever:reload'));
      // A verb that runs the agent again lets the panel follow its new run.
      if (gone && gone.name === name && verb !== 'stop' && verb !== 'suspend') gone.down = true;
      syncAll();
      if (infoName === name) void loadInfo(name);
    }
  }

  // ---- the live panel ----------------------------------------------------

  // mode is where the panel shows: 'fill', the Terminal tab; 'dock', the
  // right-hand column of a wide screen, unless the room's members have it;
  // '' for not at all, and then it reads nothing.
  function mode() {
    if (!operator() || !agents().length) return '';
    if (room && room.view === 'terminal' && agentOf(room.agent)) return 'fill';
    // A chat with no agent of this instance never has one's output beside it.
    if (room && !(room.members || []).some((m) => m && m.kind === 'agent')) return '';
    return docked && wide.matches && !(room && room.side) ? 'dock' : '';
  }

  function wantLive() {
    const a = agentOf(liveName);
    return mode() !== '' && document.visibilityState !== 'hidden' && !!a && a.state === 'running' && !gone && refused !== liveName;
  }

  function stopLive() {
    if (live) live.ctl.abort();
    live = null;
    clearTimeout(liveTimer);
    liveTimer = 0;
  }

  // Written only when it changes: a status region read out on every frame
  // would never be quiet.
  function showLiveNote(text) {
    if (el.note.textContent !== text || el.note.hidden !== !text) shown(el.note, text);
  }

  function setWhen() {
    el.when.textContent = liveAt ? ago(liveAt, Date.now()) : '';
  }

  function syncWhenTimer() {
    const want = !!liveAt && !el.live.hidden;
    if (want && !whenTimer) whenTimer = setInterval(setWhen, WHEN_MS);
    if (!want && whenTimer) {
      clearInterval(whenTimer);
      whenTimer = 0;
    }
  }

  function clearText() {
    el.text.textContent = '';
    el.text.className = 'livetext';
    liveAt = 0;
    setWhen();
  }

  function retryLive(status) {
    const rate = status === 429;
    const wait = status === 403 || status === -1 ? 0 : liveBackoff(liveFails, rate);
    const r = liveRefusal(status, liveName, wait);
    liveFails++;
    showLiveNote(r.text);
    el.text.className = 'livetext grey';
    if (!r.retry) {
      refused = liveName;
      return;
    }
    clearTimeout(liveTimer);
    liveTimer = setTimeout(() => {
      liveTimer = 0;
      if (!live && wantLive()) void connect();
    }, wait);
  }

  function onFrame(me, type, data) {
    if (live !== me) return;
    if (type === 'gone') {
      gone = { name: me.name, down: false, at: Date.now() };
      stopLive();
      syncWhenTimer();
      el.text.className = 'livetext grey';
      showLiveNote(`${me.name} stopped. The panel follows it again when it runs.`);
      el.dot.className = 'mdot st-stopped';
      return;
    }
    if (type !== 'pane') return;
    const f = liveFrame(data);
    if (!f) return;
    me.got = true;
    // Only a stream that has lasted ends the failures in a row: one that
    // drops at once after each first frame keeps backing off.
    if (Date.now() - me.at >= LIVE_SHORT_MS) liveFails = 0;
    const n = liveFrameNote(f);
    if (!f.tooLarge) {
      const end = el.text.scrollHeight - el.text.scrollTop - el.text.clientHeight < 40;
      el.text.textContent = f.text;
      if (end) el.text.scrollTop = el.text.scrollHeight;
    }
    el.text.className = n.grey ? 'livetext grey' : 'livetext';
    showLiveNote(n.note);
    if (f.at) liveAt = f.at;
    setWhen();
    syncWhenTimer();
  }

  async function connect() {
    stopLive();
    if (!wantLive()) {
      syncWhenTimer();
      return;
    }
    const ctl = new AbortController();
    const me = { name: liveName, ctl, got: false, at: Date.now() };
    live = me;
    syncWhenTimer();
    if (!el.text.textContent) showLiveNote(`Connecting to ${me.name}…`);
    let res;
    try {
      res = await fetch(under(agentPath(me.name, 'live')), { credentials: 'same-origin', redirect: 'manual', cache: 'no-store', signal: ctl.signal, headers: { Accept: 'text/event-stream' } });
    } catch {
      if (live === me) {
        live = null;
        retryLive(0);
      }
      return;
    }
    if (live !== me) return;
    if (res.type === 'opaqueredirect' || res.status !== 200 || !res.body || typeof res.body.getReader !== 'function') {
      live = null;
      retryLive(res.type === 'opaqueredirect' || (res.status >= 300 && res.status < 400) ? -1 : res.status);
      return;
    }
    const reader = res.body.getReader();
    const dec = new TextDecoder();
    const parse = sseParser((type, data) => onFrame(me, type, data));
    let ok = true;
    try {
      for (;;) {
        const { done, value } = await reader.read();
        if (live !== me) return;
        if (done) break;
        if (!parse.push(dec.decode(value, { stream: true }))) {
          ok = false;
          break;
        }
        if (live !== me) return;
      }
    } catch {
      ok = false;
    }
    if (live !== me) return;
    // The stream ended: the server's 30 minutes, a restart or a fault. One
    // that carried frames reconnects quietly: after the server's retry time
    // when it lasted, else after a growing backoff.
    ctl.abort();
    live = null;
    if (!me.got || !ok) {
      retryLive(503);
      return;
    }
    let wait = LIVE_BASE_MS;
    if (Date.now() - me.at < LIVE_SHORT_MS) wait = liveBackoff(liveFails++, false);
    else liveFails = 0;
    clearTimeout(liveTimer);
    liveTimer = setTimeout(() => {
      liveTimer = 0;
      if (!live && wantLive()) void connect();
    }, wait);
  }

  function renderOptions() {
    const list = agents();
    const names = list.map((a) => a.name);
    const have = [...el.agent.children].map((o) => o.value);
    if (have.join(' ') !== names.join(' ')) {
      el.agent.replaceChildren(...list.map((a) => {
        const o = document.createElement('option');
        o.value = a.name;
        o.textContent = a.name;
        return o;
      }));
    }
    el.agent.value = liveName;
  }

  // ---- the panel's width ---------------------------------------------------

  // The width the chat and the column share: the chat pane's, which is the
  // window less the room list on a wide screen.
  const availW = () => (el.live.parentElement && el.live.parentElement.clientWidth) || window.innerWidth;
  let liveW = savedLiveWidth(store());
  let sizing = false; // a drag is on: syncLive keeps the class
  function setLiveWidth(w, keep) {
    liveW = clampLiveWidth(w, availW());
    el.live.style.setProperty('--livew', `${liveW}px`);
    el.grip.ariaValueNow = String(liveW);
    el.grip.ariaValueMin = String(LIVE_W_MIN);
    el.grip.ariaValueMax = String(clampLiveWidth(1e6, availW()));
    if (keep) saveLiveWidth(store(), liveW);
  }
  // The saved width is clamped to the window each time, not overwritten: a
  // narrow window shrinks the panel and a wide one gets the choice back.
  function fitLiveWidth() {
    el.live.style.setProperty('--livew', `${clampLiveWidth(liveW || LIVE_W_DEFAULT, availW())}px`);
  }
  if (el.grip) {
    setLiveWidth(liveW || LIVE_W_DEFAULT, false);
    let from = null;
    el.grip.addEventListener('pointerdown', (e) => {
      if (e.button !== undefined && e.button !== 0) return;
      from = { x: e.clientX, w: clampLiveWidth(liveW || LIVE_W_DEFAULT, availW()) };
      if (el.grip.setPointerCapture) el.grip.setPointerCapture(e.pointerId);
      sizing = true;
      el.live.classList.add('sizing');
      e.preventDefault();
    });
    el.grip.addEventListener('pointermove', (e) => {
      if (from) setLiveWidth(from.w + (from.x - e.clientX), false);
    });
    const end = () => {
      if (!from) return;
      from = null;
      sizing = false;
      el.live.classList.remove('sizing');
      setLiveWidth(liveW, true);
    };
    el.grip.addEventListener('pointerup', end);
    el.grip.addEventListener('pointercancel', end);
    el.grip.addEventListener('lostpointercapture', end);
    el.grip.addEventListener('keydown', (e) => {
      const d = { ArrowLeft: LIVE_W_STEP, ArrowRight: -LIVE_W_STEP }[e.key];
      if (d) {
        setLiveWidth(clampLiveWidth(liveW || LIVE_W_DEFAULT, availW()) + d, true);
      } else if (e.key === 'Home') {
        setLiveWidth(LIVE_W_MIN, true);
      } else if (e.key === 'End') {
        setLiveWidth(1e6, true);
      } else if (e.key === 'Escape' || e.key === 'Enter') {
        setLiveWidth(LIVE_W_DEFAULT, true);
      } else {
        return;
      }
      e.preventDefault();
    });
    el.grip.addEventListener('dblclick', () => setLiveWidth(LIVE_W_DEFAULT, true));
    window.addEventListener('resize', () => {
      fitLiveWidth();
      el.grip.ariaValueMax = String(clampLiveWidth(1e6, availW()));
    });
  }

  function syncLive() {
    const list = agents();
    const where = mode();
    el.live.hidden = !where;
    if (el.live.hidden) {
      stopLive();
      syncWhenTimer();
      return;
    }
    const was = liveName;
    liveName = where === 'fill' ? room.agent : pickAgent(list, room, picked, liveName);
    if (liveName !== was) {
      stopLive();
      clearText();
      liveFails = 0;
      if (gone && gone.name !== liveName) gone = null;
      refused = '';
    }
    renderOptions();
    const a = agentOf(liveName);
    el.dot.className = `mdot st-${a ? a.state : 'unknown'}`;
    el.live.className = `live ${where}${sizing ? ' sizing' : ''}`;
    el.agent.hidden = where === 'fill';
    // The Terminal tab's panel, or a column of its own.
    for (const [k, v] of where === 'fill' ? [['role', 'tabpanel'], ['aria-labelledby', 'tabterm']] : [['role', ''], ['aria-labelledby', '']]) {
      if (v) el.live.setAttribute(k, v);
      else el.live.removeAttribute(k);
    }
    el.toggle.hidden = where === 'fill' && !wide.matches;
    const say = where === 'fill' ? 'Show beside the chat' : 'Close';
    if (el.toggle.textContent !== say) el.toggle.textContent = say;
    link(el.term, liveName);
    syncButtons('live', liveName);
    if (!a) return;
    if (gone && gone.name === liveName) {
      // A run the list never showed a gap before (a restart elsewhere
      // between two reads) is followed once the list has had time to say.
      if (a.state !== 'running') gone.down = true;
      else if (gone.down || Date.now() - gone.at > GONE_MS) gone = null;
    }
    if (a.state === 'unknown' && live) {
      // The list could not be read: the stream says for itself when it ends.
    } else if (wantLive()) {
      if (!live && !liveTimer) void connect();
    } else {
      stopLive();
      if (!gone) {
        if (a.state !== 'running') {
          clearText();
          showLiveNote(`${liveName} is ${chipText(a)}: nothing to show.`);
        }
      }
    }
    syncWhenTimer();
  }

  // ---- the info modal ----------------------------------------------------

  function renderFacts(rows) {
    el.facts.replaceChildren(...rows.flatMap(([k, v]) => {
      const dt = document.createElement('dt');
      dt.textContent = k;
      const dd = document.createElement('dd');
      dd.textContent = v;
      return [dt, dd];
    }));
  }

  function syncInfo() {
    if (!infoName) return;
    const a = agentOf(infoName);
    if (!a || !operator()) {
      closeInfo();
      return;
    }
    el.infodot.className = `mdot st-${a.state}`;
    link(el.infoterm, infoName);
    syncButtons('info', infoName);
    // The open chat's own history, from its agent's info only.
    el.infoclear.hidden = !(room && room.canClear === true && room.agent === infoName);
  }

  async function loadInfo(name) {
    const seq = ++infoSeq;
    infos.delete(name); // the modal shows a fresh read
    const res = await readInfo(name);
    if (seq !== infoSeq || infoName !== name) return;
    if (res.status !== 200 || !res.body || typeof res.body !== 'object') {
      shown(el.infonote, infoError(res.status, name));
      return;
    }
    shown(el.infonote, '');
    el.infosub.textContent = infoHead(res.body, Date.now());
    renderFacts(infoRows(res.body, Date.now()));
  }

  function openInfo(name, from) {
    const a = agentOf(name);
    if (!operator() || !a) return;
    opener = from || document.activeElement || null;
    infoName = name;
    el.infoname.textContent = name;
    el.infosub.textContent = a.role === 'manager' ? 'manager' : 'worker';
    shown(el.infonote, 'Reading…');
    renderFacts([]);
    syncInfo();
    if (typeof el.info.showModal === 'function') {
      if (!el.info.open) el.info.showModal();
    } else {
      el.info.hidden = false;
    }
    el.infoclose.focus();
    void loadInfo(name);
  }

  const shows = (n) => n && n.isConnected !== false && !n.hidden && n.offsetParent !== null;

  function closeInfo() {
    if (!infoName) return;
    infoName = '';
    infoSeq++;
    if (typeof el.info.close === 'function') {
      if (el.info.open) el.info.close();
    } else {
      el.info.hidden = true;
    }
    // The opener may be gone (a list read drew the messages again) or in the
    // shut More menu: then the header's own controls.
    const back = [opener, el.about2, $('memberclose'), el.more].find(shows);
    if (back) back.focus();
    opener = null;
  }

  function syncAll() {
    syncLive();
    syncInfo();
  }

  // ---- wiring ------------------------------------------------------------

  document.addEventListener('lever:agents', (e) => {
    const d = e && e.detail;
    if (!d || typeof d !== 'object' || !Array.isArray(d.agents)) return;
    roster = {
      tier: d.tier === 'operator' ? 'operator' : 'contact',
      newConversation: d.newConversation === true,
      agents: d.agents.filter((a) => a && NAME.test(str(a.name))).map((a) => ({
        name: a.name, role: a.role === 'manager' ? 'manager' : 'worker', access: a.access === 'message' ? 'message' : 'see', state: str(a.state) || 'unknown', activity: str(a.activity),
      })),
    };
    // chat.js sends the room right after the agents: until the first one,
    // the panel would pick an agent before it knows the room.
    if (roomSeen) syncAll();
  });

  document.addEventListener('lever:room', (e) => {
    roomSeen = true;
    const d = e ? e.detail : null;
    room = d && typeof d === 'object' && Array.isArray(d.members) ? d : null;
    const id = room ? str(room.id) : '';
    if (id && id !== roomId) picked = '';
    if (id) roomId = id;
    syncAll();
  });

  // These open an agent's info: Details in the member list and in the
  // header, a message's sender and a room of two's title (each carries
  // data-agent). A keyboard does too: chat.js makes the senders' names controls
  // (role button, tabindex 0), and Enter or Space on one opens it.
  const agentNode = (e) => {
    const t = e && e.target;
    if (!t || typeof t.closest !== 'function' || !operator()) return null;
    const n = t.closest('[data-agent]');
    if (!n || !(el.members.contains(n) || el.list.contains(n) || n === el.room || n === el.about2)) return null;
    const name = typeof n.getAttribute === 'function' ? n.getAttribute('data-agent') : '';
    return NAME.test(str(name)) && agentOf(name) ? { n, name } : null;
  };
  document.addEventListener('click', (e) => {
    const hit = agentNode(e);
    if (hit) openInfo(hit.name, hit.n);
  });
  document.addEventListener('keydown', (e) => {
    if (!e || (e.key !== 'Enter' && e.key !== ' ')) return;
    const hit = agentNode(e);
    if (!hit || hit.n.getAttribute('role') !== 'button') return;
    e.preventDefault();
    openInfo(hit.name, hit.n);
  });

  el.agent.addEventListener('change', () => {
    picked = str(el.agent.value);
    syncAll();
  });
  // From the tab to beside the chat, and from there away.
  el.toggle.addEventListener('click', () => {
    docked = mode() === 'fill';
    try {
      store().setItem(LIVE_DOCK_KEY, docked ? '1' : '0');
    } catch {
      // no storage: the choice lasts until the page is closed
    }
    if (gone && gone.name === liveName) gone = null;
    refused = '';
    document.dispatchEvent(new CustomEvent('lever:view', { detail: { view: 'chat' } }));
    syncAll();
    // Closed, the button is gone.
    const to = docked ? null : [$('tabterm'), $('showmembers'), el.more].find(shows);
    if (to) to.focus();
  });
  if (typeof wide.addEventListener === 'function') wide.addEventListener('change', () => syncAll());
  el.about.addEventListener('click', () => {
    if (liveName) openInfo(liveName, el.about);
  });
  el.infoclose.addEventListener('click', () => closeInfo());
  // roomadmin.js asks, and gives the focus back to what opened the info.
  el.infoclear.addEventListener('click', () => {
    const from = opener;
    closeInfo();
    document.dispatchEvent(new CustomEvent('lever:clear-history', { detail: { opener: from } }));
  });
  // The browser's Escape closes the dialog itself.
  el.info.addEventListener('close', () => {
    if (infoName) closeInfo();
  });
  // chat.js may have read the lists before this script ran.
  document.dispatchEvent(new CustomEvent('lever:room-request'));
  // A hidden tab keeps no stream open.
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') {
      stopLive();
      syncWhenTimer();
    } else {
      syncLive();
    }
  });
}

if (typeof document === 'object' && document && typeof document.getElementById === 'function' && document.getElementById('live')) start();
