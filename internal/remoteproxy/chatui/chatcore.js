// The chat page's logic that needs no browser; chat.js does the DOM and the
// network. Everything from the server is data of unknown shape: a field of
// the wrong type reads as absent, never as a fault. The few helpers the
// page's three scripts (chat.js, agentpanel.js, roomadmin.js) share are
// here too, so there is one copy of each: api, postJSON, shown, str, NAME
// and REQUEST_MS.

import { under } from './base.js';

// MAX_MESSAGE is the cap on one message, counted in characters, not UTF-16
// units.
export const MAX_MESSAGE = 16000;

export function messageLength(text) {
  let n = 0;
  for (const _ of text) n++;
  return n;
}

export const str = (v) => (typeof v === 'string' ? v : '');

// NAME is a config name: an agent, a room or a template.
export const NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;
// MENTION is a name a message may mention: a NAME, or agent@instance for an
// agent of another instance.
const MENTION = /^[a-z0-9][a-z0-9-]{0,62}(@[a-z0-9][a-z0-9-]{0,62})?$/;

// No request may wait for ever: a network change can leave one unsettled.
// Longer than the proxy's 30 s wait for the broker, so its answer comes first.
export const REQUEST_MS = 60000;

// api requests path, a /lever/ path, under the page's own prefix (base.js).
// It never throws. It answers {ok, status, body, retryAfter, redirect, text}:
// body is the answer's JSON, else its text (text is always the text); a network fault or no answer in
// time is status 0 with a sentence for body. A redirect is never followed:
// a front that wants a new sign-in answers with one, which followed would
// read as a 200; it is status 0 with redirect set.
export async function api(path, init, ms = REQUEST_MS) {
  const limit = new AbortController();
  const timer = setTimeout(() => limit.abort(), ms);
  try {
    const res = await fetch(under(path), { credentials: 'same-origin', redirect: 'manual', signal: limit.signal, headers: { Accept: 'application/json' }, ...init });
    if (res.type === 'opaqueredirect' || (res.status >= 300 && res.status < 400)) {
      return { ok: false, status: 0, redirect: true, retryAfter: '', body: 'sign-in is needed again: reload the page' };
    }
    const raw = await res.text();
    let body = raw;
    try {
      body = JSON.parse(raw);
    } catch {
      // not JSON: keep the text
    }
    const retryAfter = res.headers && typeof res.headers.get === 'function' ? str(res.headers.get('Retry-After')) : '';
    return { ok: res.ok, status: res.status, body, retryAfter, text: raw };
  } catch {
    return { ok: false, status: 0, retryAfter: '', body: limit.signal.aborted ? 'no answer in time' : 'cannot reach the server' };
  } finally {
    clearTimeout(timer);
  }
}

// postJSON posts body as JSON through api.
export function postJSON(path, body, ms) {
  return api(path, { method: 'POST', headers: { Accept: 'application/json', 'Content-Type': 'application/json' }, body: JSON.stringify(body) }, ms);
}

// Reconnecting. The page tries again by itself when the server or a front
// before it does not answer, for RETRY_WINDOW_MS of wall-clock time.
export const RETRY_WINDOW_MS = 3 * 60000;
const RETRY_FIRST_MS = 1000;
const RETRY_MAX_MS = 30000;
// A timer this late, or one attempt this long, means the machine or the tab
// slept (a hidden tab's timers run a minute late at most).
export const ASLEEP_MS = 90000;
const ATTEMPT_MAX_MS = 150000;

// connectionState reads an api answer: 'signin' when the front wants a new
// sign-in, 'lost' when nothing answered or a gateway said the server is away
// (tried again), '' for any other answer: a 4xx or a 429 is an answer.
export function connectionState(res) {
  if (res.redirect || res.status === 401) return 'signin';
  return !res.status || (res.status >= 502 && res.status <= 504) ? 'lost' : '';
}

// retryAfterMs is a Retry-After header (seconds or a date) in ms from now,
// 0 for none.
export function retryAfterMs(header, now) {
  const h = str(header).trim();
  if (/^[0-9]{1,9}$/.test(h)) return Number(h) * 1000;
  const at = h ? Date.parse(h) : NaN;
  return Number.isNaN(at) ? 0 : Math.max(0, at - now);
}

// nextRetry plans the attempt after one that began at began and found no
// server at now: {since, attempt, at, notBefore}, or null when it is time to
// give up. prev is the plan that attempt followed (null for the first), wait
// what Retry-After asked for. All by the wall clock: after a sleep the window
// starts again, so a laptop that wakes gets its full time to reconnect.
// random (0 to 1) spreads many tabs out; it never shortens wait.
export function nextRetry(prev, began, now, wait = 0, random = Math.random()) {
  const slept = !prev || began - prev.at > ASLEEP_MS || now - began > ATTEMPT_MAX_MS || now < prev.since;
  const since = slept ? now : prev.since;
  const attempt = slept ? 1 : prev.attempt + 1;
  const end = since + RETRY_WINDOW_MS;
  if (now >= end || now + wait > end) return null;
  const step = Math.min(RETRY_MAX_MS, RETRY_FIRST_MS * 2 ** (attempt - 1));
  const at = Math.max(now + (step * (1 + random)) / 2, wait ? now + wait + (random * step) / 2 : 0);
  // The last attempt is at the window's end.
  return { since, attempt, at: Math.max(Math.min(at, end), now + wait), notBefore: now + wait };
}

// HIDDEN is what the server refuses in a message (msgstore.CheckText): control
// characters but a new line and a tab, and characters that show nothing. The
// joiners stay: emoji and some scripts need them. LEAD is what a message may
// not start with besides; a browser newer than the server may know more of
// these.
const HIDDEN = /(?![\n\t\u200c\u200d])[\p{Cc}\p{Cf}\u2028\u2029\u115f\u1160\u3164\uffa0]/gu;
const LEAD = /^(?:\s|[\p{Cc}\p{Cf}\p{Mn}\p{Me}\p{Default_Ignorable_Code_Point}])+/u;

// hiddenParts splits a message at what cannot be sent: {parts, count, clean}.
// parts are strings, and null for each hidden character; clean is the text
// without them.
export function hiddenParts(text) {
  const lead = (LEAD.exec(text) || [''])[0];
  const parts = [];
  let count = 0;
  let from = 0;
  const cut = (at, length) => {
    if (at > from) parts.push(text.slice(from, at));
    parts.push(null);
    from = at + length;
    count++;
  };
  let at = 0;
  for (const c of lead) {
    if (!/\s/.test(c) || c.search(HIDDEN) === 0) cut(at, c.length);
    at += c.length;
  }
  for (const m of text.slice(lead.length).matchAll(HIDDEN)) cut(lead.length + m.index, m[0].length);
  if (from < text.length) parts.push(text.slice(from));
  return { parts, count, clean: count ? parts.filter((p) => p !== null).join('').trim() : text };
}

// leftover is what stays in the message box once text was sent from it:
// what was typed after it, even right against it (a key hit with Enter). A
// box that holds something else stays.
export function leftover(box, text) {
  const b = box.trimStart();
  return b.startsWith(text) ? b.slice(text.length).trimStart() : box;
}

// connectionText is the line over the message box: {text, retry}. held: the
// room's message the page is sending again, {waiting}, or gave up on,
// {failed, lead, text}, text set when the box no longer holds it. link: the
// page's own reads, 'waiting', 'failed', 'signin' or ''.
export function connectionText(held, link) {
  if (held && held.waiting) return { text: 'Reconnecting… Your message is kept and will be sent.', retry: false };
  if (held && held.failed) {
    const what = held.text ? `Not sent: “${oneLine(held.text, 60)}${[...held.text].length > 60 ? '…' : ''}”` : 'Your message is kept.';
    return { text: `${held.lead || LOST} ${what}`, retry: true };
  }
  if (link === 'waiting') return { text: 'Reconnecting…', retry: false };
  if (link === 'failed') return { text: LOST, retry: true };
  if (link === 'signin') return { text: 'Sign-in is needed again: reload the page.', retry: false };
  return { text: '', retry: false };
}
const LOST = 'Couldn’t reach the session.';

// shown writes text into node, as text, and hides it when there is none.
export function shown(node, text) {
  node.textContent = text;
  node.hidden = !text;
}

// Rooms (GET /lever/api/rooms). The broker decides who reads and posts
// where; the page only shows what the list says. A room id is the server's
// (ids.Room: "<instance uuid>.r<32 hex>"); a row with any other id is left
// out, so no path is ever built from a malformed one.
export const ROOM_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\.r[0-9a-f]{32}$/;
// SHAPES: how the page draws a room, a display hint the broker gives (no
// access rule reads it): direct (one agent and one person), agents (agents
// only), group (anything else).
const SHAPES = new Set(['direct', 'agents', 'group']);
// SOURCES: where a room comes from. config (lever.yaml), page (made on this
// page), hub (another instance's room), retired (lever.yaml no longer sets
// it up: its operators still read it, nobody posts or changes it).
const SOURCES = new Set(['config', 'page', 'hub', 'retired']);
// FAILED: why the chat server does not hold a room's latest change. Any
// other word reads as none.
const FAILED = new Set(['server-refused', 'server-ahead']);
const TIERS = new Set(['operator', 'contact']);
const ROOMS_MAX = 512;
const MEMBERS_MAX = 128;
// The list keeps counts up to 100: 99 reads "99", anything more "99+".
const UNREAD_MAX = 99;
const UNREAD_KEEP = UNREAD_MAX + 1;
const PREVIEW_MAX = 80;

// INSTANCE_ID is an instance's id (a UUID v4), as a shared room's member
// of another instance carries it.
export const INSTANCE_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

// NOT_JOINED is why an agent of another instance takes no part in a room.
export const NOT_JOINED = new Set(['no-agent', 'not-joined']);

// member is a room member as the page shows it, or null: an agent by its
// config name, a person by handle (none: ''), its tier, and its login only
// when the list carries one (an operator's reading). An agent of another
// instance (a shared room) is kind 'remote', with its instance's id and the
// name that instance gives itself: shown, never a control of this page.
function member(m, states) {
  if (!m || typeof m !== 'object') return null;
  if (m.kind === 'agent' && m.instance !== undefined) {
    if (!NAME.test(str(m.name)) || !INSTANCE_ID.test(str(m.instance))) return null;
    const r = { kind: 'remote', name: m.name, instance: m.instance, instanceName: INSTANCE.test(str(m.instanceName)) ? m.instanceName : '',
      state: FAR_STATES.has(str(m.state)) ? m.state : '', seen: m.state === 'unreachable' ? str(m.seen) : '',
      notJoined: NOT_JOINED.has(str(m.notJoined)) ? m.notJoined : '' };
    // A row the broker marks unverified never gets a link (peerLink).
    if (m.unverified === true) r.unverified = true;
    return r;
  }
  if (m.kind === 'agent') {
    if (!NAME.test(str(m.name))) return null;
    return { kind: 'agent', name: m.name, state: states.has(str(m.state)) ? m.state : 'unknown' };
  }
  if (m.kind !== 'user') return null;
  return { kind: 'user', handle: NAME.test(str(m.handle)) ? m.handle : '', tier: TIERS.has(str(m.tier)) ? m.tier : '', login: oneLine(m.login, 200) };
}

// roomList is null when body is not a list. A row needs a well-formed id;
// a duplicate id is dropped. Only the exact true counts for a flag.
export function roomList(body) {
  if (!body || typeof body !== 'object' || !Array.isArray(body.rooms)) return null;
  const seen = new Set();
  const out = [];
  for (const r of body.rooms.slice(0, ROOMS_MAX)) {
    if (!r || typeof r !== 'object' || !ROOM_ID.test(str(r.id)) || seen.has(r.id)) continue;
    seen.add(r.id);
    const members = [];
    for (const m of Array.isArray(r.members) ? r.members.slice(0, MEMBERS_MAX) : []) {
      const x = member(m, STATES);
      if (x) members.push(x);
    }
    const last = messageItem(r.last);
    out.push({
      id: r.id,
      name: oneLine(r.name, 80),
      shape: SHAPES.has(str(r.shape)) ? r.shape : 'group',
      source: SOURCES.has(str(r.source)) ? r.source : '',
      // On the central server; label is the name the server or the hub
      // gives it, the other side's word, shown as text.
      shared: r.shared === true,
      label: INSTANCE.test(str(r.label)) ? r.label : '',
      canPost: r.canPost === true,
      canChange: r.canChange === true,
      canClear: r.canClear === true,
      // Nothing from before it is shown: the room was made, or cleared, then.
      starts: Number.isNaN(Date.parse(str(r.starts))) ? '' : r.starts,
      contacts: r.contacts === true,
      // A chat hook reads the room: notesPath has what it adds.
      notes: r.notes === true,
      // pending: the room's latest change is saved on this instance and the
      // chat server has not taken it yet (it heals); failed: see FAILED.
      pending: r.pending === true,
      failed: FAILED.has(str(r.failed)) ? r.failed : '',
      members,
      unread: Number.isInteger(r.unread) && r.unread > 0 ? Math.min(r.unread, UNREAD_KEEP) : 0,
      last,
    });
  }
  return out;
}

export function roomPath(id) {
  return `/lever/api/rooms/${encodeURIComponent(str(id))}`;
}

// historyPath pages back by before=<a sequence number>; 0 is the newest page.
export function historyPath(id, before, limit) {
  const q = new URLSearchParams({ limit: String(limit) });
  if (Number.isInteger(before) && before > 0) q.set('before', String(before));
  return `${roomPath(id)}/messages?${q}`;
}

// notesPath asks what the chat hooks add to the same page of messages.
export function notesPath(id, before, limit) {
  return historyPath(id, before, limit).replace(/[/]messages[?]/, '/notes?');
}

// notesAnswer is the notes route's answer: {notes: Map of message id → its
// notes, next: when to ask again, in ms}; null when it is none.
export function notesAnswer(body) {
  if (!body || typeof body !== 'object' || !body.notes || typeof body.notes !== 'object') return null;
  const notes = new Map();
  for (const [id, of] of Object.entries(body.notes)) {
    const good = (Array.isArray(of) ? of : []).filter((n) => n && str(n.match) && externalLink(n.href));
    notes.set(id, good.map((n) => ({ match: n.match, href: externalLink(n.href).href, title: oneLine(n.title, 200) })));
  }
  const s = Number(body.next);
  return { notes, next: Math.min(Math.max(Number.isFinite(s) ? s : 300, 5), 3600) * 1000 };
}

const sameNote = (a, b) => ['match', 'href', 'title'].every((k) => a[k] === b[k]);

// mergeNotes takes the notes of an answer into held; true when one changed.
export function mergeNotes(held, notes) {
  let changed = false;
  for (const [id, now] of notes) {
    const was = held.get(id) || [];
    if (was.length !== now.length || now.some((n, i) => !sameNote(n, was[i]))) changed = true;
    held.set(id, now);
  }
  return changed;
}

// noteParts cuts the plain text among a message's parts (segments) where a
// note's words stand as whole words (no letter, digit or "_" beside them):
// {kind: 'note', text, href, title}. The first place wins, then the longest
// words. Code, mentions and web addresses stay as they are. An agent writes
// the text, so it is one pass over it, with at most NOTE_LINKS links.
const NOTE_LINKS = 200;
const WORD = /[\p{L}\p{N}_]/u;
export function noteParts(parts, notes) {
  if (!notes || !notes.length) return parts;
  const of = new Map(notes.map((n) => [n.match, n]));
  const words = [...of.keys()].sort((a, b) => b.length - a.length).map((w) => w.replace(/[\\^$.*+?()[\]{}|/]/g, '\\$&'));
  const find = new RegExp(`(?:${words.join('|')})(?![\\p{L}\\p{N}_])`, 'gu');
  let left = NOTE_LINKS;
  return parts.flatMap((p) => {
    if (p.kind !== 'text') return [p];
    const out = [];
    const t = p.text;
    let from = 0;
    find.lastIndex = 0;
    for (let m = find.exec(t); m && left > 0; m = find.exec(t)) {
      const at = m.index;
      if (at > 0 && WORD.test(charBefore(t, at))) {
        find.lastIndex = at + [...m[0]][0].length; // never inside a character of two units
        continue;
      }
      if (at > from) out.push({ kind: 'text', text: t.slice(from, at) });
      const note = of.get(m[0]);
      out.push({ kind: 'note', text: m[0], href: note.href, title: note.title });
      from = at + m[0].length;
      left--;
    }
    if (from < t.length) out.push({ kind: 'text', text: t.slice(from) });
    return out;
  });
}

// isMe: m is the reading login. An operator's list names people by login;
// anyone's by handle.
export function isMe(m, roster) {
  if (!m || m.kind !== 'user' || !roster) return false;
  if (m.login && roster.login) return m.login.toLowerCase() === roster.login.toLowerCase();
  return !!m.handle && m.handle === roster.handle;
}

// personName is how a person is named: its handle, else its tier's word.
function personName(m) {
  return m.handle || (m.tier === 'contact' ? 'contact' : 'operator');
}

// memberName is a member as the page names it in a list: "you", an agent's
// name, or a person's name marked "(contact)" when it is one.
export function memberName(m, roster) {
  if (isMe(m, roster)) return 'you';
  if (m.kind === 'agent') return m.name;
  if (m.kind === 'remote') return `${m.name} (${m.instanceName || 'another instance'})`;
  return m.tier === 'contact' ? `${personName(m)} (contact)` : personName(m);
}

export const agentsOf = (room) => room.members.filter((m) => m.kind === 'agent');

// roomTitle: "# name" for a group room (configured, page or hub); the agent
// for a direct room the reader is in, "agent · person" for one it reads as
// an operator; the agents of an agents room (a manager room).
export function roomTitle(room, roster) {
  const far = pairAgent(room, roster);
  if (far) return far.name;
  if (room.shape === 'group') return `# ${room.name || 'room'}`;
  const agents = agentsOf(room).map((m) => m.name);
  if (room.shape === 'agents') return agents.join(' · ') || 'manager room';
  const person = room.members.find((m) => m.kind === 'user');
  const agent = agents[0] || 'direct';
  if (!person || room.canPost || isMe(person, roster)) return agent;
  return `${agent} · ${memberName(person, roster)}`;
}

// GENERATED is the name the server gives a room another instance owns (the
// broker's foreignRoomName): digits nobody chose, and nobody can read.
const GENERATED = /^hub-[0-9a-f]{16}-[0-9a-f]{32}$/;

// pairAgent is the other instance's agent of a room that is a chat with it
// alone: owned by that agent's instance (a third one that owned it would read
// along), so with no name of its own to show, with one agent and the reader as
// its only person. The page lists such a room
// under Direct by the agent's name. null for any other room.
export function pairAgent(room, roster) {
  if (!room || room.shape !== 'group' || !GENERATED.test(room.name) || room.members.length !== 2) return null;
  const far = room.members.find((m) => m.kind === 'remote');
  return far && str(room.id).startsWith(`${far.instance}.`) && room.members.some((m) => isMe(m, roster)) ? far : null;
}

// directWith is the direct chat an agent of another instance has here: a
// room that instance itself owns (its id says so: in a room a third one owns,
// that one reads along), with no other agent, that the reader is in. Several
// people may be in it. undefined when there is none.
export const directWith = (rooms, instance, agent, roster) => rooms.find((r) => {
  const agents = r.members.filter((m) => m.kind !== 'user');
  return r.id.startsWith(`${instance}.`) && r.shape === 'group' && agents.length === 1
    && agents[0].kind === 'remote' && agents[0].name === agent && agents[0].instance === instance && r.members.some((m) => isMe(m, roster));
});

// isDirect: the room belongs in the list's Direct part.
export const isDirect = (room, roster) => room.shape !== 'group' || !!pairAgent(room, roster);

// initials are the two letters of a name's avatar.
export function initials(name) {
  const parts = str(name).split(/[^a-z0-9]+/i).filter(Boolean);
  if (!parts.length) return '?';
  return (parts.length > 1 ? parts[0][0] + parts[1][0] : parts[0].slice(0, 2)).toUpperCase();
}

const listed = (names) => (names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names.at(-1)}`);

// memberLine is a group room's members in one line: how many agents and on
// which instances, then the people other than the reader, by name.
export function memberLine(room, roster) {
  const agents = room.members.filter((m) => m.kind !== 'user');
  const far = [...new Set(agents.filter((m) => m.kind === 'remote').map((m) => m.instanceName || 'another instance'))];
  const here = agents.some((m) => m.kind === 'agent') ? ['this instance'] : [];
  const people = room.members.filter((m) => m.kind === 'user' && !isMe(m, roster)).map((m) => memberName(m, roster));
  const count = agents.length === 1 ? '1 agent' : `${agents.length} agents`;
  return [`${count}${far.length ? ` on ${listed([...here, ...far])}` : ''}`, ...(people.length ? [`with ${listed(people)}`] : [])].join(' · ');
}

// pairPlace is the instance of the one agent of a pair room, in words, so
// its name never reads as an agent's here; '' for any other room.
export function pairPlace(room, roster) {
  const m = pairAgent(room, roster);
  return m ? m.instanceName || 'another instance' : '';
}

// toHint says above the message box who gets what is typed there. The server
// decides: with an "@" in the text the page gives the rule, not a guess.
export function toHint(room, roster, text) {
  const agents = room.members.filter((m) => m.kind !== 'user');
  if (!agents.length) return 'No agent is in this room.';
  if (isDirect(room, roster)) {
    const place = pairPlace(room, roster);
    return `Goes to ${agents[0].name}${place && place !== agents[0].name ? ` on ${place}` : ''}. No other agent gets it.`;
  }
  if (str(text).includes('@')) return 'With @name, only the agents you name get it. Everyone here can read it.';
  if (agents.length === 1) return `Goes to ${agents[0].name}.`;
  return `Goes to all ${agents.length} agents. Type @ to pick one.`;
}

// twoAgent is the agent of a room of two the reader is in (it may post in
// it, so the one person there is the reader), or '': the rooms where files,
// voice, wake and the thinking dots apply.
export function twoAgent(room) {
  if (!room || room.shape !== 'direct' || !room.canPost) return '';
  const agent = room.members.find((m) => m.kind === 'agent');
  return agent ? agent.name : '';
}

// contactNames are the contacts of a room, by name, for the operator's
// "reads this room" mark.
function contactNames(room) {
  return room.members.filter((m) => m.kind === 'user' && m.tier === 'contact').map(personName);
}

// roomStateMark is a room's state in a few words, for its row in the list:
// a change the chat server has not taken, or refused, or a retired room;
// '' for none.
export function roomStateMark(room) {
  if (room.failed === 'server-refused') return 'refused by the chat server';
  if (room.failed === 'server-ahead') return 'out of step with the chat server';
  if (room.pending) return 'waiting for the chat server';
  return room.source === 'retired' ? 'retired' : '';
}

// roomStateNote says the same in sentences, in the open room. What to do
// about it is for an operator, who runs this instance.
export function roomStateNote(room, tier) {
  const op = tier === 'operator';
  if (room.failed === 'server-refused') {
    return `The chat server refused the latest change to this room. The change is kept on this instance, and nobody can post here until the chat server takes it.${op ? ' lever doctor on this instance says why.' : ''}`;
  }
  if (room.failed === 'server-ahead') {
    return `The chat server holds a newer version of this room than this instance. Nobody can post here until that is settled.${op ? ' Settle it with lever identity records on this instance, or delete the room.' : ''}`;
  }
  if (room.pending) return 'Waiting for the chat server: the latest change to this room is saved on this instance and reaches the chat server when it answers.';
  if (room.source === 'retired') return 'This room is retired: its agent or its entry in lever.yaml is gone. You can read its history; nobody can post in it.';
  return '';
}

export function contactMark(room) {
  const names = contactNames(room);
  if (!room.contacts || !names.length) return room.contacts ? 'A contact reads this room.' : '';
  return `${names.join(', ')} (contact) ${names.length === 1 ? 'reads' : 'read'} this room.`;
}

// fullHandle names an agent of another instance in full, agent@instance:
// the instance by the name this instance's config gives it, else by the
// first 16 digits of its id.
const fullHandle = (m) => `${m.name}@${NAME.test(m.instanceName) ? m.instanceName : m.instance.replaceAll('-', '').slice(0, 16)}`;

// LONG_FORM_ONLY are the words for a person here or for everyone, which
// never name another instance's agent alone (the server's longFormOnly).
const LONG_FORM_ONLY = new Set(['all', 'channel', 'contact', 'everyone', 'here', 'lever', 'operator', 'room', 'you']);

// elsewhere is what segments takes of that name for m: the names of the
// other instances of the room. Not the writer's own name beside them: it
// never names itself in full, and may call this instance what this one calls
// it. undefined for a message written here.
export function elsewhere(m, room) {
  if (m.fromKind !== 'remote') return undefined;
  const out = new Set();
  for (const x of room ? room.members : []) {
    if (x.kind === 'remote' && !(m.instance && x.instanceName === m.instance)) for (const n of [x.instanceName, x.instance.replaceAll('-', '').slice(0, 16)]) out.add(str(n).toLowerCase());
  }
  return out;
}

// handles are the names a message here may mention: every member's but the
// reader's own, people without a handle left out. An agent of another
// instance has its plain name when no other member has it, else its full
// one, as the server resolves them.
export function roomHandles(room, roster) {
  const out = [];
  const members = room.members.filter((m) => !isMe(m, roster));
  const plain = (m) => (m.kind === 'user' ? m.handle : m.name);
  for (const m of members) {
    const shared = m.kind === 'remote' && (LONG_FORM_ONLY.has(m.name) || members.some((o) => o !== m && plain(o) === m.name));
    const h = shared ? fullHandle(m) : plain(m);
    if (h && !out.includes(h)) out.push(h);
  }
  return out;
}

// fullHandles are the full names of the other instances' agents here: what
// completes a name once its second "@" is typed.
export const fullHandles = (room) => room.members.filter((m) => m.kind === 'remote').map(fullHandle);

export function placeholder(room, roster) {
  const place = pairPlace(room, roster);
  const title = roomTitle(room, roster);
  return `Message ${title}${place && place !== title ? ` on ${place}` : ''}`;
}

// preview is a room's last line for the list: "who: text", one line.
export function preview(room, roster) {
  const m = room.last;
  const text = m && (m.text || filesOf(m).map((f) => f.name).join(', '));
  return text ? oneLine(`${fromName(m, roster)}: ${text}`, PREVIEW_MAX) : '';
}

// A page of a room (GET /lever/api/rooms/{room}/messages): {messages, more,
// read, unread}, oldest first.
export function historyItems(body) {
  if (!body || typeof body !== 'object' || !Array.isArray(body.messages)) return [];
  return body.messages.map(messageItem).filter(Boolean);
}

const FROM_KINDS = new Set(['agent', 'user', 'system', 'remote']);
// INSTANCE is the name another instance gives itself, as plain text: it is
// that instance's own word and is shown, never acted on.
export const INSTANCE = /^[A-Za-z0-9][A-Za-z0-9 ._-]{0,62}$/;
// PERSON is a login at another instance (an email address in practice), as
// plain text: no white space, control or format character.
const PERSON = /^[^\s\p{Cc}\p{Cf}]{1,320}$/u;
// personShown is a login as a message's line shows it: cut to PERSON_MAX
// characters, so it cannot fill the line that names its instance, and with
// "_" for a character that draws as a blank.
const PERSON_MAX = 64;
const personShown = (s) => {
  const c = Array.from(s.replace(/[\u115f\u1160\u2800\u3164\uffa0]/g, '_'));
  return c.length > PERSON_MAX ? `${c.slice(0, PERSON_MAX - 1).join('')}\u2026` : c.join('');
};
const DELIVERY = new Set(['pending', 'queued', 'delivered', 'failed', 'expired', 'skipped']);
const TO_MAX = 128;

// messageItem is a message in the page's shape, or null without an id.
// Each field is read as data of unknown shape: to keeps only names; states
// keeps only an agent's name (name@instance for another instance's) with a
// known word.
export function messageItem(m) {
  if (!m || typeof m !== 'object' || !str(m.id)) return null;
  const to = [];
  for (const t of Array.isArray(m.to) ? m.to.slice(0, TO_MAX) : []) if (MENTION.test(str(t)) && !to.includes(t)) to.push(t);
  const states = {};
  if (m.states && typeof m.states === 'object' && !Array.isArray(m.states)) {
    for (const [k, v] of Object.entries(m.states).slice(0, TO_MAX)) if (MENTION.test(k) && DELIVERY.has(str(v))) states[k] = v;
  }
  return {
    id: m.id,
    seq: Number.isSafeInteger(m.seq) && m.seq > 0 ? m.seq : 0,
    kind: m.kind === 'system' ? 'system' : m.kind === 'msg' ? 'msg' : '',
    fromKind: FROM_KINDS.has(str(m.fromKind)) ? m.fromKind : '',
    from: NAME.test(str(m.from)) ? m.from : '',
    tier: TIERS.has(str(m.tier)) ? m.tier : '',
    mine: m.mine === true,
    to,
    text: str(m.text),
    time: str(m.time),
    states,
    ...messageFiles(m),
    // Only a remote message has one: the name its instance gives itself,
    // and whether its key is not the one this instance pins for it.
    ...(m.fromKind === 'remote' ? { instance: INSTANCE.test(str(m.instance)) ? m.instance : '', person: PERSON.test(str(m.person)) ? m.person : '',
      unverified: m.unverified === true } : {}),
  };
}

// pageMore: older messages than the page's are there to read.
export function pageMore(body) {
  return !!body && typeof body === 'object' && body.more === true;
}

// pageRestarts: the newest page, read again, says there is more before it
// and does not start right after a sequence number held below it, so
// messages may have arrived unseen between the two. The reader restarts
// from it rather than show a hole. Only what is held below the page counts:
// the login's own message, merged from a post's answer, may stand above a
// hole. (Messages the broker leaves out leave gaps in the numbers too: a
// restart for one of those costs a redraw, never a hole.)
export function pageRestarts(items, held, more) {
  if (!more || !items.length) return false;
  const low = Math.min(...items.map((m) => m.seq || Infinity));
  if (low === Infinity) return false;
  let below = 0;
  for (const m of held.values()) if (m.seq < low && m.seq > below) below = m.seq;
  return low > below + 1;
}

// dropBefore removes the messages held from before starts, the time a
// room's history was last cleared, and reports whether there was one.
export function dropBefore(held, starts) {
  const at = Date.parse(str(starts));
  if (Number.isNaN(at)) return false;
  let gone = false;
  for (const [id, m] of held) {
    if (Date.parse(str(m.time)) < at) {
      held.delete(id);
      gone = true;
    }
  }
  return gone;
}

// when is a message's time as the page shows it: the day only when it is not
// today.
export function when(m) {
  const t = Date.parse(str(m.time));
  if (Number.isNaN(t)) return '';
  const d = new Date(t);
  const sameDay = d.toDateString() === new Date().toDateString();
  const hm = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return sameDay ? hm : `${d.toLocaleDateString([], { day: 'numeric', month: 'short' })} ${hm}`;
}

export function messageText(m) {
  return str(m && m.text);
}

const sameStates = (a, b) => {
  const ka = Object.keys(a || {});
  return ka.length === Object.keys(b || {}).length && ka.every((k) => a[k] === b[k]);
};

// A message is kept by id; a later answer replaces it when anything shown
// changed.
export function mergeMessages(map, items) {
  let changed = false;
  for (const m of items) {
    if (!m || !m.id) continue;
    const old = map.get(m.id);
    if (!old || old.text !== m.text || old.seq !== m.seq || !sameStates(old.states, m.states) || old.unverified !== m.unverified ||
      JSON.stringify(filesOf(old)) !== JSON.stringify(filesOf(m)) || old.previewsOff !== m.previewsOff) {
      map.set(m.id, m);
      changed = true;
    }
  }
  return changed;
}

const time = (m) => {
  const t = Date.parse(str(m.time));
  return Number.isNaN(t) ? 0 : t;
};

// By sequence number, as the server orders a room, then by time; the id breaks a tie, so the order never depends on arrival.
export function sortedMessages(map) {
  return [...map.values()].sort((a, b) => a.seq - b.seq || time(a) - time(b) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

// classify is 'system', 'mine' (the reading login wrote it), 'agent',
// 'user' (another person), 'remote' (an agent of another instance, shown with
// its instance's name), or 'hidden' (nothing to show).
export function classify(m) {
  if (!messageText(m) && !filesOf(m).length) return 'hidden';
  if (m.kind === 'system' || m.fromKind === 'system') return 'system';
  // Written by exactly one of an agent and a person of another instance.
  if (m.fromKind === 'remote') return m.instance && !!m.from !== !!m.person ? 'remote' : 'hidden';
  if (m.fromKind === 'user') return m.mine ? 'mine' : 'user';
  return m.fromKind === 'agent' ? 'agent' : 'hidden';
}

// fromName names a message's writer: "you", an agent, a person by handle
// (else its tier's word, marked when a contact), or "Lever" for a system
// line.
export function fromName(m, roster) {
  switch (classify(m)) {
    case 'system':
      return 'Lever';
    case 'mine':
      // A contact reads its own name, as the contact view shows it.
      return roster && roster.tier === 'contact' && roster.handle ? `${roster.handle} (you)` : 'You';
    case 'agent':
      return m.from || 'agent';
    case 'remote':
      return `${m.from || personShown(m.person)} (${m.instance})`;
    default: {
      const who = m.from || (m.tier === 'contact' ? 'contact' : 'operator');
      return m.tier === 'contact' && roster && roster.tier === 'operator' ? `${who} (contact)` : who;
    }
  }
}

// writer is a message's name and, for one of another instance, the name that
// instance goes by, apart: the page draws the instance as a tag.
export function writer(m, roster) {
  if (classify(m) !== 'remote') return { name: fromName(m, roster), instance: '' };
  return { name: m.from || personShown(m.person), instance: m.instance };
}

// UNVERIFIED marks a message of another instance signed with a key this
// instance does not pin for it (now or before): an instance that is not
// pinned here at all, or a key that is not the pinned one. The chat server
// or another instance could have written it.
export const UNVERIFIED = 'unverified: the sender is not pinned here, so this message may not be from who it names';

// unverifiedMark is the mark a message carries, or ''.
export function unverifiedMark(m) {
  return classify(m) === 'remote' && m.unverified === true ? UNVERIFIED : '';
}

// toMe: the message names the reader (to holds its handle).
export function toMe(m, handle) {
  return !!handle && m.to.some((t) => t.toLowerCase() === handle.toLowerCase());
}

// A person's own message carries a mark for each recipient agent that did
// not get it now: queued, skipped, failed or expired, or pending past
// PENDING_MS. In a room of two the agent is not named. now is in ms.
export const PENDING_MS = 120000;
export const NOT_DELIVERED = 'not delivered';
export const NOT_CONFIRMED = 'delivery not confirmed';
const STATE_WORDS = {
  queued: 'waits until it runs',
  skipped: 'not delivered: not running with a fresh session',
  failed: NOT_DELIVERED,
  expired: 'not delivered: it waited too long',
};

export function deliveryMarks(m, now, single) {
  if (classify(m) !== 'mine') return [];
  const out = [];
  for (const [name, state] of Object.entries(m.states).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    let word = Object.hasOwn(STATE_WORDS, state) ? STATE_WORDS[state] : '';
    if (state === 'pending' && time(m) && now - time(m) > PENDING_MS) word = NOT_CONFIRMED;
    if (!word) continue;
    const bad = state === 'failed' || state === 'expired' || state === 'skipped';
    out.push({ text: single ? word : `${name}: ${word}`, bad, late: state === 'pending' });
  }
  return out;
}

// Mentions, by the server's rules (internal/mention, plan 3.3). The page
// draws a chip only for a name the message's to holds, so it never claims
// a mention the server did not resolve; these rules find where such a name
// stands, and what is code. The page never decides what a text mentions:
// a name the server addressed that the page draws no chip for is named in
// a "to:" mark (toMark), and the "send to the whole room?" question quotes
// the server's own refusal (wholeRoomAsk).
const MAX_NAME = 63;
const isAlnum = (c) => (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9');
const BLOCKS_WIDE = /[\p{L}\p{M}\p{Nd}\p{Pd}\p{Pc}\p{Cf}]/u;

function blocks(c, ascii) {
  if (!c) return false;
  if (c.codePointAt(0) < 0x80) return isAlnum(c) || ascii.includes(c);
  return BLOCKS_WIDE.test(c);
}

// charBefore and charAt are whole characters (a surrogate pair is one).
function charBefore(s, i) {
  if (i <= 0) return '';
  const lo = s.charCodeAt(i - 1);
  if (lo >= 0xdc00 && lo <= 0xdfff && i >= 2) {
    const hi = s.charCodeAt(i - 2);
    if (hi >= 0xd800 && hi <= 0xdbff) return s.slice(i - 2, i);
  }
  return s[i - 1];
}

const charAt = (s, i) => String.fromCodePoint(s.codePointAt(i));

function run(s, i, c) {
  let n = 0;
  while (i + n < s.length && s[i + n] === c) n++;
  return n;
}

function closingRun(s, i, n) {
  while (i < s.length) {
    if (s[i] !== '`') {
      i++;
      continue;
    }
    const m = run(s, i, '`');
    if (m === n) return i;
    i += m;
  }
  return -1;
}

// fenceRun is [character, length] of the fence a line starts with, or null.
function fenceRun(body) {
  if (!body || (body[0] !== '`' && body[0] !== '~')) return null;
  const n = run(body, 0, body[0]);
  if (n < 3 || (body[0] === '`' && body.slice(n).includes('`'))) return null;
  return [body[0], n];
}

const fenceCloses = (body, fc, fn) => {
  const f = fenceRun(body);
  return !!f && f[0] === fc && f[1] >= fn && /^[ \t]*$/.test(body.slice(f[1]));
};

// candidateAt is the name whose "@" is text[at], or ''.
function candidateAt(text, at) {
  if (at > 0 && blocks(charBefore(text, at), '_.-/@\\')) return '';
  let j = at + 1;
  if (j >= text.length || !isAlnum(text[j])) return '';
  while (j < text.length && j - at - 1 < MAX_NAME && (isAlnum(text[j]) || text[j] === '-')) j++;
  if (j < text.length && blocks(charAt(text, j), '_/@')) return '';
  return text.slice(at + 1, j).replace(/-+$/, '');
}

// foreignAt is the agent@instance whose first "@" is text[at], or ''.
const FOREIGN = /@([A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)/y;
function foreignAt(text, at) {
  if (at > 0 && blocks(charBefore(text, at), '_.-/@\\')) return '';
  FOREIGN.lastIndex = at;
  const m = FOREIGN.exec(text);
  const end = m ? at + m[0].length : 0;
  return m && !(end < text.length && (text[end] === '-' || blocks(charAt(text, end), '_/@'))) ? m[1] : '';
}

// lines calls each(body, pos, kind) for every line: kind is 'fence' for a
// fence line, 'code' inside a fenced block, '' for text.
function lines(text, each) {
  let fc = '';
  let fn = 0;
  let pos = 0;
  for (const body of text.split('\n')) {
    if (fc) {
      if (fenceCloses(body, fc, fn)) {
        fc = '';
        each(body, pos, 'fence');
      } else {
        each(body, pos, 'code');
      }
    } else {
      const f = fenceRun(body);
      if (f) {
        [fc, fn] = f;
        each(body, pos, 'fence');
      } else {
        each(body, pos, '');
      }
    }
    pos += body.length + 1;
  }
}

// lineParts walks one text line: code spans, candidates, and the rest.
function lineParts(text, pos, body, onCode, onName, onText) {
  let i = 0;
  let from = 0;
  const flush = (to) => {
    if (to > from) onText(body.slice(from, to), pos + from);
  };
  while (i < body.length) {
    const c = body[i];
    if (c === '`') {
      const n = run(body, i, '`');
      const end = closingRun(body, i + n, n);
      if (end >= 0) {
        flush(i);
        onCode(body.slice(i + n, end));
        i = end + n;
        from = i;
      } else {
        i += n;
      }
    } else if (c === '@') {
      const name = foreignAt(text, pos + i) || candidateAt(text, pos + i);
      if (name) {
        flush(i);
        onName(name);
        i += 1 + name.length;
        from = i;
      } else {
        i++;
      }
    } else {
      i++;
    }
  }
  flush(body.length);
}

// segments is text cut into what the page draws: {kind: 'text'|'code'|
// 'block'|'mention', text}. A mention is a candidate whose name to holds
// (to: lower-case names), its name that entry of to: a plain name also
// stands for the one agent@instance of that name when to has no member of
// that name. elsewhere, for a message from another instance, is the names
// (lower case) of every instance but this one: there name@instance with any
// other instance stands for the plain name, since its writer names this
// instance in full and to never does. Any other candidate stays text. "\@" outside code
// is shown without its backslash; code is shown as written.
export function segments(text, to, elsewhere) {
  const t = str(text);
  const out = [];
  const addressee = (name) => {
    if (to.has(name)) return name;
    const [plain, instance] = name.split('@');
    if (instance) return elsewhere && !elsewhere.has(instance) && to.has(plain) ? plain : '';
    const full = [...to].filter((n) => n.startsWith(`${name}@`));
    return full.length === 1 ? full[0] : '';
  };
  const add = (kind, s) => {
    const last = out[out.length - 1];
    if (last && last.kind === 'text' && kind === 'text') last.text += s;
    else if (s || kind === 'code' || kind === 'block') out.push({ kind, text: s });
  };
  let block = null;
  let first = true;
  lines(t, (body, pos, kind) => {
    const nl = first ? '' : '\n';
    first = false;
    if (kind === 'fence') {
      if (block === null) {
        if (nl) add('text', nl);
        block = [];
      } else {
        add('block', block.join('\n'));
        block = null;
      }
      return;
    }
    if (kind === 'code') {
      block.push(body);
      return;
    }
    if (nl) add('text', nl);
    lineParts(t, pos, body,
      (code) => add('code', code),
      (name) => {
        const of = addressee(name.toLowerCase());
        if (of) out.push({ kind: 'mention', text: `@${name}`, name: of });
        else add('text', `@${name}`);
      },
      (s, at) => add('text', s.replace(/\\(?=@[A-Za-z0-9])/g, (_, k) => (charBefore(t, at + k) === '\\' ? '\\' : ''))));
  });
  if (block !== null) add('block', block.join('\n'));
  // The line breaks either side of a block are the block's own: it is drawn
  // as a box.
  for (let i = 1; i < out.length; i++) {
    if (out[i - 1].kind === 'block' && out[i].kind === 'text' && out[i].text.startsWith('\n')) out[i].text = out[i].text.slice(1);
    if (out[i].kind === 'block' && out[i - 1].kind === 'text' && out[i - 1].text.endsWith('\n')) out[i - 1].text = out[i - 1].text.slice(0, -1);
  }
  const kept = out.filter((s) => s.text || s.kind === 'code' || s.kind === 'block');
  // A web address in plain text (not in code, not a mention) is a link.
  return kept.flatMap((s) => (s.kind === 'text' ? linkParts(s.text) : [s]));
}

// externalLink is the web address a piece of message text names, or null:
// only http and https, with a host, no longer than LINK_MAX. href is the
// address as the browser normalizes it (a non-ASCII host in its ASCII,
// punycode, form: so a lookalike name is seen for what it is); creds says it
// carries a user name or password; idn says the host was written with
// non-ASCII letters. A message is never markup: this only names what to
// draw as a link.
export const LINK_MAX = 2048;
export function externalLink(raw) {
  const s = str(raw);
  if (!s || s.length > LINK_MAX || !/^https?:[/][/]/i.test(s) || /[\s\p{Cc}\p{Cf}]/u.test(s)) return null;
  let u;
  try {
    u = new URL(s);
  } catch {
    return null;
  }
  if (!/^https?:$/.test(u.protocol) || !u.hostname || ownFile(u)) return null;
  // A host in punycode (a label starting xn--) was written with letters a to z
  // cannot spell, however the address was written.
  return { href: u.href, host: u.host, creds: !!(u.username || u.password), idn: /(^|[.])xn--/i.test(u.hostname) };
}

// ownFile is whether u is an address of this page's own API. A link to one in
// a message would download a file past the page's words about it.
function ownFile(u) {
  const here = globalThis.location;
  if (!here || u.hostname !== here.hostname) return false;
  try {
    return /[/]lever[/]+api([/]|$)/.test(decodeURIComponent(u.pathname));
  } catch {
    return true;
  }
}

// A link in text is the longest run after the web scheme and two slashes with
// no white space, quote, angle bracket or backtick; the sentence's own closing marks
// at its end are not part of it (a ")" only when no "(" is in it).
const LINK_RUN = /https?:\/\/[^\s<>"'`]+/gi;
function trimLink(s) {
  let end = s.length;
  const opened = s.includes('(');
  while (end > 0) {
    const c = s[end - 1];
    if ('.,;:!?*]}>'.includes(c)) end--;
    else if (c === ')' && !opened) end--;
    else break;
  }
  return s.slice(0, end);
}

// linkParts cuts text into [{kind: 'text', text}, {kind: 'link', text, link}]
// where link is externalLink's answer; text that names no address is one
// text part.
export function linkParts(text) {
  const t = str(text);
  const out = [];
  let at = 0;
  for (const m of t.matchAll(LINK_RUN)) {
    const run = trimLink(m[0]);
    const link = externalLink(run);
    if (!link) continue;
    if (m.index > at) out.push({ kind: 'text', text: t.slice(at, m.index) });
    out.push({ kind: 'link', text: run, link });
    at = m.index + run.length;
  }
  if (at < t.length) out.push({ kind: 'text', text: t.slice(at) });
  return out;
}

// The handle completer: completeAt is {start, prefix} when the text before
// the cursor ends in "@" and the start of a name where a mention may stand,
// outside code, else null; the name may be agent@instance, typed as far as
// its second "@" or past it. completions are the room's handles that start
// with the prefix, in the room's order, at most COMPLETE_MAX; a handle the
// prefix already spells in full comes first, so Enter keeps @bench-1 when
// bench-12 is also in the room.
const COMPLETE_MAX = 8;

// inCode: position end of v is inside code by the server's rules, counting
// a fenced block or a code span opened before end and not yet closed (the
// person is typing inside it).
function inCode(v, end) {
  const before = v.slice(0, end);
  let code = false;
  lines(before, (body, pos, kind) => {
    if (pos + body.length < end) return;
    // A fence line holds no mention either.
    if (kind === 'code' || kind === 'fence') {
      code = true;
      return;
    }
    let i = 0;
    while (i < body.length) {
      if (body[i] !== '`') {
        i++;
        continue;
      }
      const n = run(body, i, '`');
      const close = closingRun(body, i + n, n);
      if (close < 0) {
        code = true;
        return;
      }
      i = close + n;
    }
  });
  return code;
}

export function completeAt(value, cursor) {
  const v = str(value);
  const end = Number.isInteger(cursor) && cursor >= 0 && cursor <= v.length ? cursor : v.length;
  const m = /@([A-Za-z0-9][A-Za-z0-9-]{0,62}(?:@(?:[A-Za-z0-9][A-Za-z0-9-]{0,62})?)?)?$/.exec(v.slice(0, end));
  if (!m) return null;
  const at = end - m[0].length;
  if (at > 0 && blocks(charBefore(v, at), '_.-/@\\')) return null;
  if (inCode(v, at)) return null;
  return { start: at, prefix: m[1] || '' };
}

export function completions(handles, prefix) {
  const p = str(prefix).toLowerCase();
  const hit = handles.filter((h) => h.toLowerCase().startsWith(p));
  const exact = hit.filter((h) => h.toLowerCase() === p);
  return [...exact, ...hit.filter((h) => h.toLowerCase() !== p)].slice(0, COMPLETE_MAX);
}

// pickCompletion puts "@handle " in place of what completeAt found.
export function pickCompletion(value, cursor, at, handle) {
  const v = str(value);
  const end = Number.isInteger(cursor) && cursor >= at.start ? cursor : v.length;
  const head = `${v.slice(0, at.start)}@${handle}`;
  const tail = v.slice(end);
  const out = `${head}${/^\s/.test(tail) ? '' : ' '}`;
  return { value: out + tail, cursor: out.length };
}

// The prompt for a post the server refused because it starts with a name
// that is no member here, or names two agents of other instances
// (unknown_mention): body is the refusal, whose first is the token the
// server refused and handles the room's names.
export function wholeRoomAsk(body) {
  const b = body && typeof body === 'object' ? body : {};
  const first = oneLine(b.first, 64);
  const all = Array.isArray(b.handles) ? b.handles.filter((h) => MENTION.test(str(h))) : [];
  const same = first ? all.filter((h) => h.startsWith(`${first.toLowerCase()}@`)) : [];
  if (same.length > 1) return `More than one agent here is called ${first}: write ${same.slice(0, 16).map((h) => `@${h}`).join(' or ')}. Send to the whole room?`;
  const names = all.slice(0, 16);
  const ask = first ? `No member is called ${first}.` : 'The message starts with a name that is no member here.';
  return `${ask}${names.length ? ` Members here: ${names.join(', ')}.` : ''} Send to the whole room?`;
}

// toMark names a message's recipients when the page drew no chip for one
// of the agents its to holds, unless to is every agent of the room (a
// message to the whole room needs no mark): a name the server resolved is
// shown whatever this browser's Unicode tables make of the text. '' for
// none. drawn: the entries of to, lower case, drawn as chips.
export function toMark(m, room, drawn) {
  if (!m.to.length || !room) return '';
  const agents = [...agentsOf(room).map((a) => a.name), ...fullHandles(room)].map((n) => n.toLowerCase());
  const missing = m.to.some((t) => agents.includes(t.toLowerCase()) && !drawn.has(t.toLowerCase()));
  if (!missing) return '';
  const to = new Set(m.to.map((t) => t.toLowerCase()));
  if (agents.every((a) => to.has(a))) return '';
  return `to: ${m.to.join(', ')}`;
}

// unresolvedNote names what a stored post mentioned that is no member.
export function unresolvedNote(body) {
  const names = body && typeof body === 'object' && Array.isArray(body.unresolved) ? body.unresolved.filter((n) => typeof n === 'string').slice(0, 8).map((n) => oneLine(n, 64)).filter(Boolean) : [];
  if (!names.length) return '';
  return `No member is called ${names.join(', ')}: ${names.length === 1 ? 'it was' : 'they were'} sent as plain text.`;
}

// hiddenNote is the line above a room's first message when the server has
// messages before it the page will never be given: the broker's dropped
// class (before the room's cut, a key this instance forgot, no span, a bad
// signature), before the reader joined, or rotated out of the log. A
// retired key's rows are not among them: they are shown as past.
export function hiddenNote(tier) {
  return tier === 'operator'
    ? 'Older messages are hidden: they are from before the history was cleared or the room was last reopened, were signed with a key this instance has forgotten, failed their signature check, or are no longer kept.'
    : 'Older messages are hidden: they were sent before you joined, or before the history was cleared or the room was last reopened, were signed with a key this instance has forgotten, failed their signature check, or are no longer kept.';
}

const SEND_WORDS = {
  'key-reused': 'the page sent two messages under one key; press Send again',
  conflict: 'the room changed; press Send again',
  'not-allowed': 'you may not post in this room',
  'too-long': 'the message is too long',
  'bad-text': 'the message holds an invisible or control character',
  empty: 'the message is empty',
  'bad-key': 'the page sent a malformed message key; reload the page',
  rate: 'you have sent too many messages this hour; wait a while',
  'bad-request': 'the message was not understood',
  unavailable: 'the chat is unavailable right now',
  origin: 'the request did not come from this page',
  'no-file': 'a file waited too long and must upload again; press Send when it has',
  full: 'the chat server has no room for more files',
  quota: 'too much sent in files for now; wait a while',
  busy: 'other files are being sent; try again in a moment',
  off: 'files are off here',
  'uploads-off': 'sending files is off here',
};

// One fixed phrase per reason word the page knows, else the answer's text.
export function sendErrorText(status, body) {
  const word = body && typeof body === 'object' && typeof body.error === 'string' ? body.error : '';
  return Object.hasOwn(SEND_WORDS, word) ? SEND_WORDS[word] : errorText(status, body);
}

// oneLine makes another party's text safe to quote in the page's own
// sentence: one line, at most max characters, without control and format
// characters (a direction override would redraw the page's words) or blank
// glyphs, so it cannot set a part of itself apart or push the page's words
// out of sight.
export function oneLine(text, max) {
  const flat = str(text).replace(/[\p{Cc}\p{Cf}\u2800\u3164\u115F\u1160\uFFA0]/gu, ' ').replace(/\s+/g, ' ').trim();
  // By character, so a cut never splits one.
  return [...flat].slice(0, max).join('');
}

export function errorText(status, body) {
  let msg = '';
  if (body && typeof body === 'object') {
    msg = str(body.message) || str(body.error) || str(body.error && body.error.message);
  } else {
    msg = str(body);
  }
  msg = oneLine(msg, 300);
  // Lever answers no 401: it is a front's, whose session ended.
  if (status === 401) return 'sign-in is needed again: reload the page (HTTP 401)';
  // Status 0 is the page's own word for "no answer": nothing to name.
  if (!status) return msg || 'no answer';
  return msg ? `${msg} (HTTP ${status})` : `request failed (HTTP ${status})`;
}

// makeCoalescer runs fn at most once per gapMs: the first call at once, later
// ones in the gap as one run at its end.
export function makeCoalescer(fn, gapMs, now = () => Date.now(), setTimer = (f, ms) => setTimeout(f, ms)) {
  let last = -Infinity;
  let pending = false;
  const run = () => {
    pending = false;
    last = now();
    fn();
  };
  return () => {
    if (pending) return;
    const wait = last + gapMs - now();
    if (wait <= 0) {
      run();
      return;
    }
    pending = true;
    setTimer(run, wait);
  };
}

// The agent list (/lever/api/agents) is read as data of unknown shape, and
// shows only fixed words for what an agent reports about itself.

// After a wake the list is read every 3 s for up to 90 s.
export const WAKE_POLL_MS = 3000;
export const WAKE_POLLS = 30;
export const LIST_MS = 15000;

const STATES = new Set(['running', 'starting', 'suspended', 'stopped', 'error', 'no-record', 'not-fresh', 'unknown']);
// question: a question waits for an answer in the agent's terminal.
// refused: the model API refuses the credential of the agent's instance.
const ACTIVITIES = new Set(['working', 'waiting', 'idle', 'question', 'refused']);
export const QUESTION = 'waiting for an answer';
export const REFUSED = 'Claude login refused';
// The words the server gives for an agent of another instance.
const FAR_STATES = new Set(['working', 'idle', 'question', 'refused', 'asleep', 'stopped', 'unreachable']);
const LABEL_MAX = 60;

// agentList is null when body is not a list. A row needs a name and a known
// access; a duplicate name is dropped; a see-only row keeps only name, role,
// access, state and label.
export function agentList(body) {
  if (!body || typeof body !== 'object' || !Array.isArray(body.agents)) return null;
  const seen = new Set();
  const agents = [];
  for (const r of body.agents) {
    if (!r || typeof r !== 'object') continue;
    const name = str(r.name);
    const access = str(r.access);
    if (!name || seen.has(name) || (access !== 'message' && access !== 'see')) continue;
    seen.add(name);
    const state = STATES.has(str(r.state)) ? r.state : 'unknown';
    const a = { name, role: r.role === 'manager' ? 'manager' : 'worker', access, state, label: oneLine(r.label, LABEL_MAX) };
    if (access === 'message') {
      a.activity = state === 'running' && ACTIVITIES.has(str(r.activity)) ? r.activity : '';
    }
    agents.push(a);
  }
  return {
    login: str(body.login),
    // handle: the login's own name in rooms ('' for none); To me matches it.
    handle: NAME.test(str(body.handle)) ? body.handle : '',
    // Only the exact word earns the operator's view.
    tier: body.tier === 'operator' ? 'operator' : 'contact',
    // The server offers it to the operator only, and refuses anyone else.
    newConversation: body.tier === 'operator' && body.newConversation === true,
    // terminal: this instance has a web terminal (operator only).
    terminal: body.tier === 'operator' && body.terminal === true,
    // chatServer: the central chat server's host (operator only), shown as
    // text; '' for local chat.
    chatServer: body.tier === 'operator' ? oneLine(str(body.chatServer), 255) : '',
    // peers: the pinned instances with a page address (operator only).
    peers: body.tier === 'operator' ? peerList(body.peers) : [],
    // frame: the sites that may show the chat in a frame, and whether a person
    // may write there (operator only).
    frame: frameConfig(body),
    agents,
    files: filesConfig(body),
    voice: voiceConfig(body),
    readAloud: !!(body && typeof body === 'object' && body.readAloud === true),
    speech: speechConfig(body),
  };
}

// Links to another instance's own page. The address of each comes
// from this instance's config only (chat.instances[].url, on a hub
// chat.serve.instances[].url), through the agent list's peers: never from a
// room, a record or a message. The page never calls it; a person opens a
// link in a new tab and signs in there.

// PEER_ORIGIN is a page address as config allows it: the scheme, a host of
// letters, digits, '-' and '.', and an optional port; nothing else.
const PEER_ORIGIN = /^https[:][/][/][A-Za-z0-9.-]{1,253}(?::[0-9]{1,5})?$/;
const PEERS_MAX = 64;

// peerList reads the agent list's peers: {instance, name, url}, each with
// a well-formed id and address, an instance once.
export function peerList(v) {
  if (!Array.isArray(v)) return [];
  const seen = new Set();
  const out = [];
  for (const p of v.slice(0, PEERS_MAX)) {
    if (!p || typeof p !== 'object' || !INSTANCE_ID.test(str(p.instance)) || !PEER_ORIGIN.test(str(p.url)) || seen.has(p.instance)) continue;
    seen.add(p.instance);
    out.push({ instance: p.instance, name: NAME.test(str(p.name)) ? p.name : '', url: p.url, frames: p.frames === true });
  }
  return out;
}

// peerLabel names a pinned instance as this instance's config does: its
// name, else its id's first 16 hex digits. Never the name an instance gives
// itself.
export function peerLabel(p) {
  return p.name || str(p.instance).replaceAll('-', '').slice(0, 16);
}

export const NO_PEER_ADDRESS = 'no address configured for this instance';

// peerLink is what the member list shows beside an agent of another
// instance, for an operator: {label, chat, terminal} (that instance's
// stable links to the agent) when this instance pins it with a page
// address, {note} when it has none, and null for anyone else, for any other
// member, and for a row marked unverified.
export function peerLink(m, roster) {
  if (!m || m.kind !== 'remote' || m.unverified === true || !roster || roster.tier !== 'operator') return null;
  if (!NAME.test(str(m.name)) || !INSTANCE_ID.test(str(m.instance))) return null;
  const p = (Array.isArray(roster.peers) ? roster.peers : []).find((x) => x.instance === m.instance);
  if (!p) return { note: NO_PEER_ADDRESS };
  const base = `${p.url}/lever/go/${encodeURIComponent(m.name)}`;
  return { label: peerLabel(p), chat: `${base}/chat`, terminal: `${base}/terminal` };
}

// peerFrame is the address of m's framable page ('terminal' or 'panel') on
// its own instance, for an operator, or '' when this instance's config does
// not frame that one (frames).
export function peerFrame(m, roster, what) {
  const l = peerLink(m, roster);
  if (!l || !l.chat || (what !== 'terminal' && what !== 'panel')) return '';
  const p = roster.peers.find((x) => x.instance === m.instance);
  return p.frames === true ? `${p.url}/lever/embed/${what}/${m.name}` : '';
}

// peerPage is the address of the chat page of the instance m belongs to, for
// an operator, or ''.
export function peerPage(m, roster) {
  if (!peerLink(m, roster)) return '';
  const p = roster.peers.find((x) => x.instance === m.instance);
  return p ? `${p.url}/lever/chat` : '';
}

// peerFor is the pinned instance whose page href is on, or null: the
// "leaves Lever" dialog says so.
export function peerFor(href, roster) {
  let origin;
  try {
    origin = new URL(str(href)).origin;
  } catch {
    return null;
  }
  for (const p of roster && Array.isArray(roster.peers) ? roster.peers : []) {
    try {
      if (new URL(p.url).origin === origin) return p;
    } catch {
      // a peer that is no address: none
    }
  }
  return null;
}

const CHIP = {
  starting: 'starting',
  suspended: 'asleep',
  stopped: 'stopped',
  error: 'error',
  'no-record': 'no record',
  'not-fresh': 'not fresh',
};

export function chipText(a) {
  const state = str(a && a.state);
  if (state === 'running' && a.activity === 'refused') return REFUSED;
  if (state === 'running') return a.activity === 'question' ? `${QUESTION} in its terminal` : ACTIVITIES.has(str(a.activity)) ? a.activity : 'running';
  return Object.hasOwn(CHIP, state) ? CHIP[state] : 'unknown';
}

// presence is what an agent is doing, as one word for every page: an agent
// here by its state and its activity (the agent list's, '' when the login
// may not see it), one of another instance by the server's word; '' when it
// is not known.
export function presence(m, activity) {
  if (!m || m.kind === 'user') return '';
  if (m.kind === 'remote') return m.state === 'question' ? QUESTION : m.state === 'refused' ? REFUSED : m.state;
  switch (m.state) {
    case 'running':
      return activity === 'question' ? QUESTION : activity === 'refused' ? REFUSED : activity === 'working' ? 'working' : activity ? 'idle' : 'running';
    case 'suspended':
      return 'asleep';
    case 'stopped':
    case 'error':
    case 'no-record':
      return 'stopped';
    default:
      return '';
  }
}

// ago is how long before now (ms) an instance was last heard from.
export function ago(iso, now) {
  const t = Date.parse(str(iso));
  if (Number.isNaN(t)) return '';
  const min = Math.max(1, Math.round((now - t) / 60000));
  if (min < 60) return `${min} min ago`;
  const h = Math.round(min / 60);
  return h < 48 ? `${h} h ago` : `${Math.round(h / 24)} days ago`;
}

// notJoinedText says why an agent of another instance takes no part, or ''.
export function notJoinedText(m) {
  if (!m.notJoined) return '';
  const where = m.instanceName || 'its instance';
  if (m.state === 'unreachable') return `not joined when ${where} was last connected`;
  return m.notJoined === 'no-agent' ? `not joined: ${where} offers no agent with this name` : `not joined: ${where} has not let it in`;
}

// presenceText is a member's word in the members panel.
export function presenceText(m, now) {
  const out = notJoinedText(m);
  if (out) return out;
  if (m.state === 'question') return QUESTION;
  if (m.state === 'refused') return REFUSED;
  if (m.state !== 'unreachable') return m.state;
  const at = ago(m.seen, now);
  return at ? `unreachable, last seen ${at}` : 'unreachable';
}

// askingIn is the room's agents that wait for an answer in their terminal.
export const askingIn = (room, activityOf) => room.members.filter((m) => presence(m, activityOf(m)) === QUESTION);

// askingText is what the bar over the message box says of them: a title and
// a line.
export function askingText(members) {
  const one = members.length === 1;
  // Another instance does not keep every message for later.
  const kept = members.every((m) => m.kind !== 'remote');
  return { title: `${listed(members.map((m) => m.name))} ${one ? 'is' : 'are'} ${QUESTION}`,
    text: `A question is open in ${one ? 'its' : 'their'} terminal. ${kept ? 'Messages wait' : 'A message may not get there'} until it is answered.` };
}

const PRESENCE_ORDER = [REFUSED, 'working', QUESTION, 'idle', 'running', 'asleep', 'stopped', 'unreachable'];

// agentKey is how a message's states name a member agent.
const agentKey = (m) => (m.kind === 'remote' ? fullHandle(m) : m.name);

// stateSummary counts the room's agents by presence: "2 working · 1 idle";
// '' when no agent's is known, or one's activity is not.
export function stateSummary(room, activityOf) {
  const n = new Map();
  for (const m of room.members) {
    const p = presence(m, activityOf(m));
    if (p) n.set(p, (n.get(p) || 0) + 1);
  }
  if (n.has('running')) return ''; // a login that may not see what an agent does
  return PRESENCE_ORDER.filter((p) => n.has(p)).map((p) => `${n.get(p)} ${p}`).join(' · ');
}

// workingLine names the agents at work in the room; '' for none. It says
// they are busy, not that they answer this room.
export function workingLine(room, activityOf) {
  const at = room.members.filter((m) => presence(m, activityOf(m)) === 'working').map((m) => m.name);
  return at.length ? `${listed(at)} ${at.length === 1 ? 'is' : 'are'} working` : '';
}

// receipts says, under the reader's newest message, what became of it for
// each agent it was sent to: [{state, text}], one for each different thing.
// ordered is the room's messages, oldest first. An agent that got
// it and then posted to the reader (handle) or to the whole room answered. [] when the newest message is not the reader's, no agent got
// one, or every one of them answered.
export function receipts(ordered, room, activityOf, now, handle) {
  let i = ordered.length - 1;
  while (i >= 0 && classify(ordered[i]) !== 'mine') i--;
  const m = ordered[i];
  if (!m) return { id: '', lines: [] };
  const by = new Map();
  for (const x of room.members) if (x.kind !== 'user') by.set(agentKey(x), x);
  const spoke = new Set(ordered.slice(i + 1).filter((x) => x.from && !x.unverified && (!x.to.length || toMe(x, handle))).map((x) => (x.fromKind === 'remote' ? `${x.from}@${x.instance}` : x.from)));
  const groups = new Map();
  const add = (state, key, who, say) => {
    if (!groups.has(key)) groups.set(key, { state, who: [], say });
    groups.get(key).who.push(who);
  };
  let open = false;
  const late = time(m) && now - time(m) > PENDING_MS;
  for (const [key, st] of Object.entries(m.states).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    const x = by.get(key);
    const who = x ? x.name : key;
    const p = x ? presence(x, activityOf(x)) : '';
    if (spoke.has(key) && (st === 'delivered' || st === 'pending')) {
      add('idle', 'answered', who, () => 'answered');
      continue;
    }
    open = true;
    if (st === 'failed' || st === 'expired') {
      add('error', st, who, () => (st === 'failed' ? 'did not get it' : 'did not get it in time'));
    } else if (st === 'queued' && p === QUESTION) {
      add('asleep', 'question', who, (n) => `get${n === 1 ? 's' : ''} it once the question in ${n === 1 ? 'its' : 'their'} terminal is answered`);
    } else if (st === 'queued') {
      add('asleep', 'queued', who, (n) => `get${n === 1 ? 's' : ''} it on the next run`);
    } else if (p === 'unreachable' && st === 'pending') {
      const at = ago(x.seen, now);
      add('unreachable', `away ${x.instance}`, who, () => `can’t be reached${at ? `: ${x.instanceName || 'its instance'} last seen ${at}` : ''}`);
    } else if (st === 'pending' && (p === 'asleep' || p === 'stopped')) {
      // Its instance decides in a moment: queued, or skipped.
      add('asleep', `is ${p}`, who, (n) => `${n === 1 ? 'is' : 'are'} ${p}`);
    } else if (st === 'skipped') {
      const word = p === 'asleep' || p === 'stopped' ? p : '';
      add('error', `skipped ${word}`, who, (n) => (word ? `${n === 1 ? 'is' : 'are'} ${word} and won’t get it` : `did not get it${x && x.kind === 'agent' ? ': not running with a fresh session' : ''}`));
    } else if (st === 'pending' && (late || p !== 'working')) {
      add('starting', 'pending', who, (n) => (late ? `ha${n === 1 ? 's' : 've'} not confirmed it` : `get${n === 1 ? 's' : ''} it in a moment`));
    } else if (p === 'working') {
      add('working', 'working', who, (n) => `${n === 1 ? 'is' : 'are'} working`);
    } else {
      add('idle', 'has', who, (n) => `${n === 1 ? 'has' : 'have'} it`);
    }
  }
  if (!open) return { id: m.id, lines: [] };
  return { id: m.id, lines: [...groups.values()].map((g) => ({ state: g.state, text: `${listed(g.who)} ${g.say(g.who.length)}` })) };
}

export function badgeText(unread) {
  if (!Number.isInteger(unread) || unread <= 0) return '';
  return unread > UNREAD_MAX ? `${UNREAD_MAX}+` : String(unread);
}

const NOTE_STARTING = 'starting – your message waits until it runs';
const NOTE_ASLEEP = 'asleep – your message wakes it';
const NOTE_ASLEEP_WAITS = 'asleep – your message waits until it runs';
const NOTE_OFFLINE = 'the assistant is offline';
const NOTE_UNKNOWN = 'state unknown – retrying';

// inputView is what a room of two with agent a offers its person: input,
// note, ask (only when the login may message the manager), wake. The
// manager is never woken from the page. a is the agent list's row, or the
// room's member when the list does not hold it (unlisted: true): the page
// wakes only an agent the list holds, so it promises no wake for one.
export function inputView(a, canAskManager, tier) {
  const off = { input: false, note: '', ask: false, wake: false };
  if (!a) return { ...off, note: NOTE_UNKNOWN };
  const manager = a.role === 'manager';
  switch (a.state) {
    case 'running':
      return { ...off, input: true };
    case 'starting':
      return { ...off, input: true, note: NOTE_STARTING };
    case 'suspended':
    case 'stopped':
      if (manager) return { ...off, note: NOTE_OFFLINE };
      // A contact (anything but 'operator') wakes only a suspended worker: a
      // stopped one was stopped by the operator on purpose. The server refuses too.
      if (a.state === 'stopped' && tier !== 'operator') return { ...off, ask: !!canAskManager };
      if (a.unlisted) return { ...off, input: true, note: NOTE_ASLEEP_WAITS };
      return { ...off, input: true, note: NOTE_ASLEEP, wake: true };
    case 'error':
    case 'no-record':
    case 'not-fresh':
      return manager ? { ...off, note: NOTE_OFFLINE } : { ...off, ask: !!canAskManager };
    default:
      return { ...off, note: NOTE_UNKNOWN };
  }
}

// Nothing sends the draft but the person.
export function askDraft(name) {
  return `Please start ${name} for me.`;
}

const WAKE_TEXT = {
  'not-allowed': 'You are not allowed to wake this agent.',
  'not-asleep': 'It is not asleep any more.',
  'rate-limited': 'It was woken a moment ago; try again in a minute.',
  unavailable: 'Waking is not available on this instance.',
  refused: 'lever refused to wake it.',
  failed: 'Waking it failed.',
  origin: 'The request was refused.',
};

// One fixed sentence per reason word, never the answer's text.
export function wakeText(status, body, name) {
  const word = body && typeof body === 'object' ? str(body.error) : '';
  if (Object.hasOwn(WAKE_TEXT, word)) return WAKE_TEXT[word];
  return `${name} could not be woken (HTTP ${status || 'no answer'}).`;
}

// hashAgent is the #agent=<name> a notification or a /lever/go link opened,
// if a config name, else ''.
export function hashAgent(hash) {
  const m = typeof hash === 'string' ? /^#agent=([a-z0-9][a-z0-9-]{0,62})$/.exec(hash) : null;
  return m ? m[1] : '';
}

// hashRoom is the #room=<id> a notification opened, if a room id, else ''.
export function hashRoom(hash) {
  const m = typeof hash === 'string' ? /^#room=(.+)$/.exec(hash) : null;
  return m && ROOM_ID.test(m[1]) ? m[1] : '';
}

// pushKeyBytes is the 65-byte uncompressed P-256 point, else null.
export function pushKeyBytes(key) {
  if (typeof key !== 'string' || !/^[A-Za-z0-9_-]{87}$/.test(key)) return null;
  let bin;
  try {
    bin = atob(`${key.replace(/-/g, '+').replace(/_/g, '/')}=`);
  } catch {
    return null;
  }
  if (bin.length !== 65 || bin.charCodeAt(0) !== 4) return null;
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

export function pushView({ available, permission, subscribed, busy, error }) {
  if (!available) return { hidden: true, disabled: true, text: '', note: '' };
  if (permission === 'denied') return { hidden: true, disabled: true, text: '', note: 'Notifications are blocked for this page in the browser settings.' };
  return { hidden: false, disabled: !!busy, text: subscribed ? 'Turn off notifications' : 'Turn on notifications', note: error || '' };
}

// Files in the chat (remote.files).

export const AGENT_NAME = NAME;
export const FILES_MAX = 8; // in one message
const FILE_KEEP_MS = 30 * 86400000; // the chat server's
// Longer than the proxy waits for a post that stores files, so its answer comes first.
export const POST_FILES_MS = 11 * 60000;
export const UPLOAD_MS = 3600000; // the server's own body deadline: 10 min plus max_bytes at 64 KiB/s, at most 1 h

export function filesConfig(body) {
  const f = body && typeof body === 'object' ? body.files : null;
  if (!f || typeof f !== 'object' || !Number.isInteger(f.maxBytes) || f.maxBytes <= 0 || !Array.isArray(f.extensions)) return null;
  return { maxBytes: f.maxBytes, extensions: f.extensions.filter((e) => typeof e === 'string' && /^[a-z0-9]{1,10}$/.test(e)),
    uploads: f.uploads === true, scripts: f.scripts === true };
}

// KIND_WORDS: the kinds of file the server names, as a card says them.
const KIND_WORDS = { image: 'Image', text: 'Text', markdown: 'Text', csv: 'Table', pdf: 'PDF', page: 'Page', other: '' };
// What the page can show. A PDF is not: the browser's viewer needs a plugin
// or a frame with the page's own origin.
const SHOWN = new Set(['image', 'text', 'markdown', 'csv', 'page']);
const FILE_NAME_MAX = 120;

// messageFiles is a message's files, {files, previewsOff}, or {} with none:
// each {n, name, size, kind, open}, n its number in the message, open when it
// can be shown and not only downloaded.
function messageFiles(m) {
  const files = [];
  for (const f of Array.isArray(m.files) ? m.files.slice(0, FILES_MAX) : []) {
    if (!f || typeof f !== 'object' || !Number.isInteger(f.n) || f.n < 0 || f.n >= FILES_MAX || files.some((x) => x.n === f.n)) continue;
    const kind = Object.hasOwn(KIND_WORDS, str(f.kind)) ? f.kind : 'other';
    files.push({ n: f.n, name: oneLine(f.name, FILE_NAME_MAX) || 'file', size: Number.isInteger(f.size) && f.size >= 0 ? f.size : 0, kind,
      open: f.preview === true && m.previewsOff !== true && SHOWN.has(kind) });
  }
  return files.length ? { files, previewsOff: m.previewsOff === true } : {};
}

export const filesOf = (m) => (m && m.files) || [];

export const fileMeta = (f) => [KIND_WORDS[f.kind], sizeText(f.size)].filter(Boolean).join(' · ');

// fileTag is the short word on a file's icon: its extension.
export function fileTag(name) {
  const ext = extension(name);
  return ext && ext.length <= 4 ? ext.toUpperCase() : 'FILE';
}

// The addresses of file n of a message, built here and never taken from an
// answer: the download, the bytes the page shows, the document for the
// frame, and lever's page around the same (its fragment is the message's
// sequence number, which finds the message in one read).
const fileKey = (room, m, n) => `${encodeURIComponent(room)}/${encodeURIComponent(m.id)}/${n}`;
export const downloadPath = (room, m, n) => `${roomPath(room)}/messages/${encodeURIComponent(m.id)}/files/${n}`;
export const viewPath = (room, m, n) => `${downloadPath(room, m, n)}/view`;
export const framePath = (room, m, n) => `/lever/view/${fileKey(room, m, n)}`;
export const filePagePath = (room, m, n) => `/lever/file/${fileKey(room, m, n)}#${m.seq}`;

export const PREVIEWS_OFF = 'Previews are off for this agent. It has no internet access, and a preview could give it a way out.';
export const PAGE_WARNING = 'Opened on your computer, this file can reach the internet.';
// canReachOut is whether the program that opens a file of this kind on a
// computer may load something from the web for it.
export const canReachOut = (f) => ['page', 'pdf', 'other'].includes(f.kind);

// pageNotice stands before and above a page someone made.
export function pageNotice(name, scripts) {
  return `This page was made by ${name}${scripts ? ' and can run scripts' : ''}. It can't see your login or this chat. Don't type passwords into it.`;
}

export function viewErrorText(status, body) {
  const word = body && typeof body === 'object' ? body.error : '';
  if (word === 'gone') return 'This file is gone: files are kept for 30 days.';
  if (word === 'too-large') return 'This file is too large to show here. Download it to read it.';
  if (word === 'rate' || word === 'busy') return 'Too many files at once. Try again in a moment.';
  if (word === 'unavailable') return 'Files are unavailable right now. Try again in a moment.';
  if (word === 'off') return 'Files are off here.';
  if (word === 'no-preview') return 'This file cannot be shown here. Download it to open it.';
  if (word === 'not-found') return 'This file was not found.';
  return `This file cannot be shown: ${errorText(status, body)}`;
}

// noFileText is why the server would refuse file f of message m, download
// included, or '': cfg is the page's own rule for files, null for off.
export function noFileText(m, f, cfg, now = Date.now()) {
  if (!cfg) return 'Files are off here';
  if (!cfg.extensions.includes(extension(f.name))) return 'This type is not taken here';
  if (f.size > cfg.maxBytes) return 'Too big for here';
  return now - Date.parse(m.time) > FILE_KEEP_MS ? 'No longer kept' : '';
}

export function sizeText(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1048576) return `${Math.round(n / 1024)} KB`;
  return `${(n / 1048576).toFixed(1).replace(/\.0$/, '')} MB`;
}

function extension(name) {
  const dot = name.lastIndexOf('.');
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
}

// uploadName is the name a file goes up under: in the server's own letters
// (it would replace any other), and unlike every name in taken, as a message
// holds no name twice and every pasted picture is "image.png".
export function uploadName(raw, taken) {
  const clean = str(raw).replace(/[^A-Za-z0-9._ -]/gu, '_').trim().replace(/^[.-]/, '_').replace(/[. ]+$/, '') || 'file';
  const dot = clean.lastIndexOf('.');
  const ext = dot > 0 && clean.length - dot <= 16 ? clean.slice(dot) : '';
  const base = clean.slice(0, clean.length - ext.length);
  for (let i = 1; ; i++) {
    const tail = (i > 1 ? `-${i}` : '') + ext;
    const name = base.slice(0, FILE_NAME_MAX - tail.length) + tail;
    if (!taken.includes(name)) return name;
  }
}

// fileCheck says why a file cannot be sent, before any request; the server
// checks the same and more.
export function fileCheck(file, cfg) {
  const ext = extension(str(file.name));
  if (!ext) return "Can't send a file with no type";
  if (!cfg.extensions.includes(ext)) return `Can't send .${ext} files`;
  if (file.size > cfg.maxBytes) return `Too big: ${sizeText(file.size)}, the limit is ${sizeText(cfg.maxBytes)}`;
  return file.size > 0 ? '' : 'This file is empty';
}

const UPLOAD_WORDS = {
  off: 'Files are off here',
  'uploads-off': 'Sending files is off here',
  extension: 'This type of file is not accepted',
  'too-large': 'This file is too big',
  rate: 'Too many uploads this hour',
  quota: 'Too much uploaded today',
  busy: 'Other uploads are under way',
  waiting: 'Too many files wait for a message. Send some, or wait an hour',
  timeout: 'The upload took too long',
  'bad-form': 'The upload was not understood',
  origin: 'The upload did not come from this page',
  'not-allowed': 'You may not send files here',
  unavailable: 'Files are unavailable right now',
};
// Another try would get the same answer.
const UPLOAD_FINAL = new Set(['off', 'uploads-off', 'extension', 'too-large', 'not-allowed']);

// uploadRefusal reads a refused upload: {why, final}.
export function uploadRefusal(status, body) {
  const word = body && typeof body === 'object' ? str(body.error) : '';
  const known = Object.hasOwn(UPLOAD_WORDS, word);
  return { why: known ? UPLOAD_WORDS[word] : `Not uploaded: ${errorText(status, body)}`, final: known && UPLOAD_FINAL.has(word) };
}

// sendBlock says why a message cannot go yet, from its files' states; ''
// when it can. A refused file is not sent, so it holds nothing up.
export function sendBlock(states) {
  const up = states.filter((s) => s === 'queued' || s === 'up').length;
  if (up) return up === 1 ? 'You can send when the file is uploaded.' : `You can send when the ${up} files are uploaded.`;
  const failed = states.filter((s) => s === 'failed').length;
  if (failed) return failed === 1 ? 'A file did not upload. Try again or remove it, then send.' : `${failed} files did not upload. Try again or remove them, then send.`;
  return '';
}

// csvTable reads a CSV text: {rows, total, cols, wide}. rows are the first
// maxRows, each cut to maxCols cells; total counts them all, cols is the
// widest, wide says cells were cut. The separator is the one of comma,
// semicolon and tab the first line holds most of, outside quotes.
export function csvTable(text, maxRows, maxCols) {
  const first = str(text).replace(/"[^"]*"/g, '').split('\n', 1)[0];
  const sep = [',', ';', '\t'].reduce((a, b) => (first.split(b).length > first.split(a).length ? b : a));
  const out = { rows: [], total: 0, cols: 0, wide: false };
  let row = [];
  let n = 0; // cells of this row, the cut ones too
  let cell = '';
  let any = false; // the row holds something, if only an empty quoted cell
  const endCell = () => {
    if (n < maxCols) row.push(cell);
    else out.wide = true;
    n++;
    cell = '';
  };
  const endRow = () => {
    if (any) {
      endCell();
      out.total++;
      out.cols = Math.max(out.cols, row.length);
      if (out.rows.length < maxRows) out.rows.push(row);
    }
    [row, n, cell, any] = [[], 0, '', false];
  };
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (c === '"' && cell === '') {
      any = true;
      for (i++; i < text.length; i++) {
        if (text[i] !== '"') cell += text[i];
        else if (text[i + 1] === '"') cell += text[++i];
        else break;
      }
    } else if (c === sep) {
      any = true;
      endCell();
    } else if (c === '\n' || c === '\r') {
      endRow();
    } else {
      any = true;
      cell += c;
    }
  }
  endRow();
  return out;
}

// Dictation and read-aloud (remote.voice). A transcript goes into the message
// box, never straight to the agent.
export const VOICE_RATE = 16000;
export const VOICE_MAX_SECONDS = 600; // the config's ceiling
export const VOICE_MIN_SAMPLES = VOICE_RATE / 10; // the server refuses less

export function voiceConfig(body) {
  const v = body && typeof body === 'object' ? body.voice : null;
  if (!v || typeof v !== 'object' || !Number.isInteger(v.maxSeconds) || v.maxSeconds <= 0 || v.maxSeconds > VOICE_MAX_SECONDS) return null;
  return { maxSeconds: v.maxSeconds };
}

// The server's own body deadline for a clip of maxSeconds, plus transcription.
export function voiceRequestMs(maxSeconds) {
  return (120 + 2 * maxSeconds) * 1000;
}

export function resampledLength(inLength, inRate, outRate = VOICE_RATE) {
  if (!(inLength > 0) || !(inRate > 0)) return 0;
  return Math.max(1, Math.ceil((inLength * outRate) / inRate));
}

// encodeWAV writes the canonical 44-byte header the proxy checks byte for
// byte (voice.CheckWAV), then PCM s16le mono.
export function encodeWAV(samples, rate = VOICE_RATE) {
  const n = samples.length;
  const buf = new ArrayBuffer(44 + 2 * n);
  const v = new DataView(buf);
  const ascii = (at, s) => {
    for (let i = 0; i < s.length; i++) v.setUint8(at + i, s.charCodeAt(i));
  };
  ascii(0, 'RIFF');
  v.setUint32(4, 36 + 2 * n, true);
  ascii(8, 'WAVE');
  ascii(12, 'fmt ');
  v.setUint32(16, 16, true);
  v.setUint16(20, 1, true); // PCM
  v.setUint16(22, 1, true); // mono
  v.setUint32(24, rate, true);
  v.setUint32(28, rate * 2, true);
  v.setUint16(32, 2, true);
  v.setUint16(34, 16, true);
  ascii(36, 'data');
  v.setUint32(40, 2 * n, true);
  for (let i = 0; i < n; i++) {
    const s = Math.max(-1, Math.min(1, Number.isFinite(samples[i]) ? samples[i] : 0));
    v.setInt16(44 + 2 * i, s < 0 ? Math.round(s * 0x8000) : Math.round(s * 0x7fff), true);
  }
  return new Uint8Array(buf);
}

export function clockText(seconds) {
  const s = Math.max(0, Math.floor(seconds));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}

export function insertText(value, start, end, text) {
  const v = typeof value === 'string' ? value : '';
  const t = typeof text === 'string' ? text.trim() : '';
  const a = Number.isInteger(start) && start >= 0 && start <= v.length ? start : v.length;
  const b = Number.isInteger(end) && end >= a && end <= v.length ? end : a;
  if (!t) return { value: v, cursor: b };
  const before = v.slice(0, a);
  const after = v.slice(b);
  const pre = before && !/\s$/.test(before) ? ' ' : '';
  const post = after && !/^\s/.test(after) ? ' ' : '';
  const out = `${before}${pre}${t}${post}`;
  return { value: out + after, cursor: out.length };
}

const VOICE_WORDS = {
  'voice-off': 'dictation is off for this login',
  origin: 'the clip did not come from this page',
  rate: 'too many clips this hour; try again later',
  quota: 'too much dictation today; try again tomorrow',
  busy: 'other clips are being transcribed; try again in a moment',
  'too-long': 'the clip is too long',
  'bad-audio': 'the recording could not be read',
  timeout: 'the clip took too long to send; try again on a faster connection',
  unavailable: 'transcription is unavailable right now',
};

export function voiceErrorText(status, body) {
  const word = body && typeof body === 'object' && typeof body.error === 'string' ? body.error : '';
  return Object.hasOwn(VOICE_WORDS, word) ? VOICE_WORDS[word] : errorText(status, body);
}

export function transcriptOf(body) {
  if (!body || typeof body !== 'object' || typeof body.text !== 'string') return null;
  return [...body.text.trim()].slice(0, MAX_MESSAGE).join('');
}

export const CODE_SKIPPED = 'code block skipped';
const SPEAK_MAX = 20000; // characters read from one message

function hostOf(u) {
  try {
    return new URL(u).hostname.replace(/^www\./, '');
  } catch {
    return '';
  }
}

export function speechText(text) {
  let t = str(text).slice(0, SPEAK_MAX).replace(/\r\n?/g, '\n');
  // Fenced code blocks (``` or ~~~), closed or running to the end.
  t = t.replace(/(^|\n)[ \t]*(`{3,}|~{3,})[^\n]*\n[\s\S]*?(?:\n[ \t]*\2[ \t]*(?=\n|$)|$)/g, `$1${CODE_SKIPPED}.\n`);
  // Indented code: lines indented four spaces or a tab, after a blank line.
  t = t.replace(/(^|\n\n)(?:(?: {4}|\t)[^\n]*(?:\n|$))+/g, `$1${CODE_SKIPPED}.\n`);
  // Images: their alt text. Links: their text.
  t = t.replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1');
  t = t.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1');
  // Bare URLs and <URL>: the host name.
  t = t.replace(/<?\bhttps?:\/\/[^\s<>)\]]+>?/g, (m) => hostOf(m.replace(/^<|>$/g, '')) || 'link');
  // Inline code keeps its words; emphasis, headings, quotes, rules, list
  // markers and table pipes go.
  t = t.replace(/`+([^`\n]*)`+/g, '$1');
  t = t.replace(/(\*\*|__)(.+?)\1/g, '$2').replace(/(^|[\s(])[*_]([^*_\n]+)[*_](?=[\s).,;:!?]|$)/gm, '$1$2').replace(/~~(.+?)~~/g, '$1');
  t = t.replace(/^[ \t]*#{1,6}[ \t]+/gm, '').replace(/^[ \t]*>[ \t]?/gm, '');
  t = t.replace(/^[ \t]*([-*_])(?:[ \t]*\1){2,}[ \t]*$/gm, '');
  t = t.replace(/^[ \t]*\|?(?:[ \t]*:?-+:?[ \t]*\|)+[ \t]*:?-*:?[ \t]*$/gm, '');
  t = t.replace(/^[ \t]*(?:[-*+]|\d+[.)])[ \t]+/gm, '');
  t = t.replace(/^[ \t]*\|/gm, '').replace(/\|[ \t]*$/gm, '').replace(/[ \t]*\|[ \t]*/g, ', ');
  t = t.replace(/<\/?[a-zA-Z][^<>]*>/g, ' ');
  t = t.replace(/[\p{Cc}\p{Cf}]/gu, (c) => (c === '\n' ? '\n' : ' '));
  return t.replace(/[ \t]+/g, ' ').replace(/ *\n+ */g, '\n').trim();
}

// Read-aloud never uses a voice that sends the text to a service.
export function localVoices(voices) {
  return (Array.isArray(voices) ? voices : []).filter((v) => v && v.localService === true && typeof v.voiceURI === 'string');
}

// Server voices: lever-tool-tts on the operator's host.
const SPEECH_VOICES_MAX = 100;
const SPEECH_CHARS_MIN = 100;
const SPEECH_CHARS_MAX = 2000;
// A short first part starts the voice sooner.
export const SPEECH_FIRST = 200;
const speechVoiceRE = /^[A-Za-z0-9_.-]{1,40}$/;

export function speechConfig(body) {
  const v = body && typeof body === 'object' ? body.speech : null;
  if (!v || typeof v !== 'object' || !Array.isArray(v.voices) || !Number.isInteger(v.maxChars) ||
    v.maxChars < SPEECH_CHARS_MIN || v.maxChars > SPEECH_CHARS_MAX) return null;
  const voices = [];
  for (const x of v.voices.slice(0, SPEECH_VOICES_MAX)) {
    if (!x || typeof x !== 'object' || typeof x.name !== 'string' || !speechVoiceRE.test(x.name)) continue;
    voices.push({ name: x.name, lang: oneLine(x.lang, 20) });
  }
  if (!voices.length) return null;
  const voice = voices.some((x) => x.name === v.voice) ? v.voice : voices[0].name;
  return { voice, voices, maxChars: v.maxChars };
}

export function pickServerVoice(cfg, saved) {
  if (!cfg) return '';
  return cfg.voices.some((x) => x.name === saved) ? saved : cfg.voice;
}

// speechParts splits into whole sentences where it can, the first part at
// most SPEECH_FIRST characters, the others maxChars. Characters are code
// points, as the server counts them.
export function speechParts(text, maxChars) {
  const max = Math.max(1, Math.min(maxChars, SPEECH_CHARS_MAX));
  // No lookbehind: older Safari cannot parse it, and the module would not load.
  const sentences = str(text).replace(/([.!?…:;])\s+/g, '$1\n').split(/\n+/).map((x) => x.trim()).filter(Boolean);
  const first = Math.min(SPEECH_FIRST, max);
  const pieces = [];
  for (const sentence of sentences) {
    let rest = [...sentence];
    for (let lim = pieces.length ? max : first; rest.length > lim; lim = max) {
      let cut = rest.lastIndexOf(' ', lim);
      if (cut <= 0) cut = lim;
      pieces.push(rest.slice(0, cut).join('').trim());
      rest = rest.slice(cut);
      while (rest[0] === ' ') rest.shift();
    }
    if (rest.length) pieces.push(rest.join(''));
  }
  const parts = [];
  let cur = '';
  for (const piece of pieces) {
    const limit = parts.length === 0 ? Math.min(SPEECH_FIRST, max) : max;
    const joined = cur ? `${cur} ${piece}` : piece;
    if (cur && [...joined].length > limit) {
      parts.push(cur);
      cur = piece;
    } else {
      cur = joined;
    }
  }
  if (cur) parts.push(cur);
  // A part with nothing to say (only symbols) would be refused.
  return parts.filter((p) => /[\p{L}\p{N}]/u.test(p));
}

const SPEAK_WORDS = {
  'voice-off': 'read-aloud is off for this login',
  origin: 'the request did not come from this page',
  rate: 'too much read aloud this hour; try again later',
  quota: 'too much read aloud today; try again tomorrow',
  busy: 'other messages are being read; try again in a moment',
  'too-long': 'a part of the message is too long',
  'bad-text': 'nothing in the message can be read aloud',
  'bad-voice': 'the voice is not available; choose another',
  agent: 'this agent is not on your list',
  unavailable: 'the server voice is unavailable right now',
};

export function speakErrorText(status, body) {
  const word = body && typeof body === 'object' && typeof body.error === 'string' ? body.error : '';
  return Object.hasOwn(SPEAK_WORDS, word) ? SPEAK_WORDS[word] : errorText(status, body);
}

// pickVoice prefers the saved voice, then the browser's default, then the
// page's language, then the first.
export function pickVoice(voices, savedURI, lang) {
  const local = localVoices(voices);
  if (!local.length) return null;
  const want = str(lang).toLowerCase().split('-')[0];
  return local.find((v) => v.voiceURI === savedURI) ||
    local.find((v) => v.default === true) ||
    (want && local.find((v) => str(v.lang).toLowerCase().split('-')[0] === want)) ||
    local[0];
}


// The thinking dots: an empty bubble on the agent's side while a reply is
// likely on its way. The last message shown must be the user's own and
// delivered (an agent's reply ends the dots; a failed send waits for nobody).
// Then either the agent reports working, or a send was stored a moment ago
// (pending): the dots come at once, not with the next list read, which can
// be LIST_MS away. The page drops pending after THINKING_MS, or when the
// agent, having reported working, reports anything else.
export const THINKING_MS = 30000;

export function thinkingShown(ordered, activity, pending) {
  let last = '';
  let failed = false;
  for (const m of ordered) {
    const kind = classify(m);
    if (kind !== 'mine' && kind !== 'agent') continue;
    last = kind;
    failed = kind === 'mine' && Object.values(m.states).some((st) => st === 'failed' || st === 'expired' || st === 'skipped');
  }
  return last === 'mine' && !failed && (activity === 'working' || !!pending);
}

function frameConfig(body) {
  const f = body.tier === 'operator' && body.frame && typeof body.frame === 'object' ? body.frame : {};
  return { sites: (Array.isArray(f.sites) ? f.sites : []).slice(0, 4).filter((s) => PEER_ORIGIN.test(str(s))), write: f.write === true };
}

// inFrame is roster as the framed chat uses it: no file to send, no voice, no
// new conversation.
export function inFrame(roster) {
  return { ...roster, newConversation: false, files: roster.files && { ...roster.files, uploads: false }, voice: null, readAloud: false, speech: null };
}

// ofSite reports a web address on one of the sites that frame the chat: it
// opens in the whole window, since such a site may refuse a frame itself.
export function ofSite(href, sites) {
  const l = externalLink(href);
  return !!l && !l.creds && sites.some((s) => new URL(s).origin === new URL(l.href).origin);
}

// chatWith is the login's chat with agent of instance alone, or null: a room
// of this instance's own, whose rooms' ids start with its own, or a room of
// two with another's. A room that anyone else reads is never it.
export function chatWith(rooms, instance, agent, roster) {
  const own = rooms.find((r) => r.source !== 'hub' && r.id.startsWith(`${instance}.`) && twoAgent(r, roster) === agent);
  return own || rooms.find((r) => {
    const far = pairAgent(r, roster);
    return !!far && far.instance === instance && far.name === agent;
  }) || null;
}
