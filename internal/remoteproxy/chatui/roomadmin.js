// lever's chat page: the room and agent dialogs (plan 4.8). + New room and
// + Start an agent under the room list; Manage room (rename the room, add
// and remove members, delete the room) in a page room's header, "Set in
// lever.yaml" in a configured room's, "Retired: read only" in a retired
// room's. Operators only: a contact's page shows none of it and makes none
// of these requests, and the proxy and the broker refuse them all the same.
//
// On a central chat server, + New room can also name agents of other
// instances: those an instance this one pins (chat.instances) offers, from
// the list the broker gives. No name is typed. Chat beside one opens the
// direct chat with it, and makes no room. Such a room holds people of this instance only. Its other
// instances' agents show read-only in Manage room.
//
// A change is written on this instance first, then on the chat server. An
// answer with pending: true is a change the chat server has not taken yet
// (it heals by itself); the dialog says so. A refusal of the chat server
// (server-refused, server-ahead) is said in plain words; a delete the
// server is ahead of may be sent again with force, after its own question.
//
// A change that gives a contact reach is asked first: the broker answers 409
// {"error":"confirm","confirm":<its question>,"token":<its token>}. The page
// shows the question as the broker wrote it and sends the same request again
// with that token only when the operator confirms; any other request goes
// without one. A token that went stale gets a fresh question.
//
// SECURITY: everything read from the network (names, labels, logins, the
// broker's question) is written as text only (textContent). No markup sink,
// no URL built from it: every request goes to a fixed lever route, a room id
// or a name only as an encoded path segment or in a JSON body. A test in the
// proxy package enforces this.
//
// The page's other scripts (the hooks are listed at the top of chat.js):
// chat.js says who is signed in (lever:agents, lever:room) and which room
// is open, in lever:room; this script asks it to show a room (lever:open-room,
// by room id or by the agent of a room of two) or to read the lists again
// (lever:reload).

import { INSTANCE, INSTANCE_ID, NAME, NOT_JOINED, ROOM_ID, ago, api, errorText, notJoinedText, oneLine, postJSON as post, roomPath, shown, str } from './chatcore.js';

const TOKEN = /^[\w.:-]{1,512}$/;
const CONFIRM_MAX = 20000; // the broker's question, shown whole up to this (64 members' names fit)
// A task is at most 96 KiB (plan 4.8, the broker's cap), and the proxy
// takes a start's JSON body of at most 128 KiB, the task as JSON escapes
// it; the broker checks again.
const TASK_MAX = 96 << 10;
const BODY_MAX = 128 << 10;
const LABEL_MAX = 60; // the broker's cap, in characters
const TIERS = new Set(['operator', 'contact']);
// A question's Confirm takes no click this soon after it shows: a second
// click meant for the button it replaced lands on nothing.
export const ASK_GUARD_MS = 500;
// The members list is not drawn again while a pointer is down in the
// dialog, nor this soon after: a row never moves under a press.
export const HOLD_MS = 400;

// What each refusal word means, by route family. A word not listed falls
// back to the server's own words (errorText).
export const ROOM_WORDS = {
  'bad-request': 'the request was not understood',
  'bad-name': 'that name is not allowed: lowercase letters, digits and dashes, starting with a letter or digit',
  'bad-member': 'that agent, person or instance may not be in this room',
  'not-offered': 'that instance has no agent of that name for this one: open the form again for its list now',
  unchecked: 'that instance has not sent the list of its agents yet: it must connect once',
  'not-allowed': 'only an operator may change rooms',
  'contact-not-allowed': 'that contact may not be in rooms (remote.room_contacts does not list them)',
  'no-room': 'the room is gone',
  'config-room': 'this room is set in lever.yaml',
  'name-taken': 'a room already has that name',
  'already-member': 'they are already in this room',
  'not-member': 'they are not in this room',
  'too-many-rooms': 'there are already 64 rooms made on the page',
  'too-many-members': 'the room already has as many members as it may hold',
  rate: 'at most 60 room changes an hour: try again later',
  unavailable: 'the rooms cannot be changed now; nothing changed',
  'server-refused': 'the chat server refused it (lever doctor on this instance says why)',
  'server-ahead': 'the chat server holds a newer version of this room than this instance (settle it with lever identity records on this instance, or delete the room)',
  'too-many-deleted': 'too many deleted rooms are still remembered on this instance; each is forgotten 30 days after its delete, and then a new room can be made',
};
// PENDING is said after a change the chat server has not taken yet.
export const PENDING = 'Saved on this instance. Waiting for the chat server to take it: the room shows this until it does.';
// KEPT is said when the chat server refused a change that stands here.
export const KEPT = 'Saved on this instance, but the chat server refused it: nobody can post in this room until the chat server takes it. lever doctor on this instance says why.';
// AHEAD is the delete's question once the chat server said it is ahead.
export const AHEAD = 'The chat server holds a newer version of this room than this instance. Delete it anyway? It is deleted on the chat server too, with all its messages, whatever that newer version holds. This cannot be undone.';
// CLEAR_FACTS is what Clear history's question says besides.
export const CLEAR_FACTS = [
  'Messages still waiting for an agent are dropped, not delivered.',
  'Agents keep what they have already read in their own sessions.',
  'The host keeps copies of delivered messages in its delivery log for at least two days.',
];
export const SPAWN_WORDS = {
  'bad-request': 'the request was not understood',
  'bad-task': 'the task holds a control or hidden character, or starts like a flag',
  'bad-label': 'the label is too long or holds a control character',
  'bad-memory': 'the template does not offer that memory size',
  'not-allowed': 'only an operator may start an agent',
  'no-template': 'there is no such template',
  'template-full': 'the template already has as many agents as it allows',
  'template-busy': 'the template already has as many agents running as it allows',
  'memory-busy': 'not enough memory is free: stop or suspend an agent first',
  'jail-rules-missing': "the jail's VM has restarted: run lever start on its host",
  'task-too-long': 'the task is too long',
  'too-long': 'the task is too long',
  'rate-limited': 'at most 10 agents an hour may be started from the page: try again later',
  unavailable: 'agents cannot be started now',
};

export function refusalText(res, words) {
  const word = res && res.body && typeof res.body === 'object' ? str(res.body.error) : '';
  if (word && Object.hasOwn(words, word)) return words[word];
  return errorText(res ? res.status : 0, res ? res.body : '');
}

// confirmOf is the broker's question and token, or null when res is not a
// confirm. A confirm with no usable question or token is null too: the page
// never sends a token it did not get, and never asks a question it cannot
// show whole.
export function confirmOf(res) {
  const b = res && res.status === 409 && res.body && typeof res.body === 'object' ? res.body : null;
  if (!b || b.error !== 'confirm') return null;
  // Its lines are kept; format characters (a direction override would
  // reorder its words) and other control characters are not.
  const note = str(b.confirm).replace(/[\p{Cf}]|[^\P{Cc}\n]/gu, '');
  const token = str(b.token);
  if (!note.trim() || note.length > CONFIRM_MAX || !TOKEN.test(token)) return null;
  return { note, token };
}

// candidatesOf reads GET /lever/api/rooms/candidates: agents by name, people
// by login. A row that does not read is dropped.
export function candidatesOf(body) {
  if (!body || typeof body !== 'object') return null;
  const agents = [];
  const people = [];
  for (const a of Array.isArray(body.agents) ? body.agents.slice(0, 512) : []) {
    if (a && NAME.test(str(a.name))) agents.push({ name: a.name, label: oneLine(a.label, LABEL_MAX), role: oneLine(a.role, 20) });
  }
  for (const p of Array.isArray(body.people) ? body.people.slice(0, 512) : []) {
    const login = p ? oneLine(p.login, 200) : '';
    if (login) people.push({ login, handle: NAME.test(str(p.handle)) ? p.handle : '', tier: TIERS.has(str(p.tier)) ? p.tier : '' });
  }
  return { agents, people };
}

// membersOf reads a room's members, from chat.js's room or a route's answer.
// An agent of another instance (kind 'remote' in chat.js's room, an agent
// with an instance in a route's answer) is kind 'remote': shown, never
// removed from here.
export function membersOf(list) {
  const out = [];
  for (const m of Array.isArray(list) ? list.slice(0, 128) : []) {
    if (!m || typeof m !== 'object') continue;
    if ((m.kind === 'remote' || m.kind === 'agent' && m.instance !== undefined) && NAME.test(str(m.name))) {
      if (INSTANCE_ID.test(str(m.instance))) out.push({ kind: 'remote', name: m.name, instance: m.instance, instanceName: INSTANCE.test(str(m.instanceName)) ? m.instanceName : '',
        state: m.state === 'unreachable' ? m.state : '', notJoined: NOT_JOINED.has(str(m.notJoined)) ? m.notJoined : '' });
    } else if (m.kind === 'agent' && NAME.test(str(m.name))) out.push({ kind: 'agent', name: m.name });
    else if (m.kind === 'user') {
      out.push({ kind: 'user', login: oneLine(m.login, 200), handle: NAME.test(str(m.handle)) ? m.handle : '', tier: TIERS.has(str(m.tier)) ? m.tier : '' });
    }
  }
  return out;
}

// AGENTS_MAX is how many agents of one instance a shared room may name, and
// INSTANCES_MAX how many other instances it may hold (the broker's caps).
export const AGENTS_MAX = 8;
export const INSTANCES_MAX = 7;
const OFFER_STATES = new Set(['working', 'idle', 'asleep', 'stopped']);
const FINGERPRINT = /^[0-9a-f]{32}$/;

// instancesOf reads GET /lever/api/rooms/instances: each instance by its
// id, the name it gives itself (its own word: '' when it is not plain
// text), its key's fingerprint, whether this instance pins that key, and
// the agents it offers (null: it never said), with when it said so and
// whether it is connected now. A row that does not read is dropped.
export function instancesOf(body) {
  if (!body || typeof body !== 'object' || !Array.isArray(body.instances)) return null;
  const out = [];
  for (const x of body.instances.slice(0, 512)) {
    if (!x || !INSTANCE_ID.test(str(x.id)) || !FINGERPRINT.test(str(x.fingerprint)) || out.some((o) => o.id === x.id)) continue;
    const known = !Number.isNaN(Date.parse(str(x.offeredAt)));
    const agents = [];
    for (const a of Array.isArray(x.offered) ? x.offered.slice(0, 128) : []) {
      if (a && NAME.test(str(a.name)) && !agents.some((o) => o.name === a.name)) agents.push({ name: a.name, label: oneLine(a.label, LABEL_MAX), state: OFFER_STATES.has(str(a.state)) ? a.state : '' });
    }
    out.push({ id: x.id, name: INSTANCE.test(str(x.name)) ? x.name : '', fingerprint: x.fingerprint, pinned: x.pinned === true, agents: known ? agents : null, at: known ? x.offeredAt : '', fresh: known && x.fresh === true });
  }
  return out;
}

// fingerprintText groups a fingerprint by four digits, as `lever identity
// show` prints it.
const fingerprintText = (fp) => (fp.match(/.{1,4}/g) || []).join(' ');

// offerLine is what an instance's list is worth, above it.
export function offerLine(x, now) {
  const name = x.name || 'That instance';
  if (!x.pinned) return `${name} is not pinned here: a room can hold its agents once chat.instances pins it.`;
  if (!x.agents) return `${name} has not sent its list yet, so its agents cannot be checked. Connect it once, then pick from the list.`;
  if (!x.fresh) return `${name} is not connected. This list is from ${ago(x.at, now)}. A message wakes it, if the hub can wake it.`;
  return x.agents.length ? `Only agents that ${x.name || 'it'} lets into rooms made here are listed.` : `${name} lets none of its agents into rooms made here (join, in its lever.yaml).`;
}

// templatesOf reads GET /lever/api/templates.
export function templatesOf(body) {
  if (!body || typeof body !== 'object' || !Array.isArray(body.templates)) return null;
  const count = (v) => (Number.isInteger(v) && v >= 0 ? v : 0);
  const out = [];
  for (const t of body.templates.slice(0, 256)) {
    if (!t || !NAME.test(str(t.name))) continue;
    const sizes = [];
    for (const m of Array.isArray(t.memorySizes) ? t.memorySizes.slice(0, 32) : []) {
      if (m && NAME.test(str(m.name))) sizes.push({ name: m.name, bytes: count(m.bytes) });
    }
    const def = sizes.some((m) => m.name === t.memoryDefault) ? t.memoryDefault : '';
    out.push({ name: t.name, instances: count(t.instances), max: count(t.maxInstances), running: count(t.running), maxRunning: count(t.maxRunning), sizes, def });
  }
  return out;
}

// templateText is a template as its option reads: "bench (1 of 3)".
export function templateText(t) {
  const full = t.max > 0 && t.instances >= t.max;
  return t.max > 0 ? `${t.name} (${t.instances} of ${t.max}${full ? ', full' : ''})` : t.name;
}

function bytesText(n) {
  if (n >= 1 << 30) return `${Math.round((n / (1 << 30)) * 10) / 10} GiB`;
  if (n >= 1 << 20) return `${Math.round(n / (1 << 20))} MiB`;
  return n ? `${n} B` : '';
}

const personName = (p) => p.handle || p.login || (p.tier === 'contact' ? 'a contact' : 'an operator');
const contactMark = (p) => (p.tier === 'contact' ? ' (contact)' : '');

// The state chat.js told us.
let who = { login: '', tier: '' };
let room = null; // the open room (lever:room's detail), or null
let roomDialog = null; // the open members dialog: {id, render}

const isOperator = () => who.tier === 'operator';
const isMe = (p) => !!p.login && !!who.login && p.login.toLowerCase() === who.login.toLowerCase();

function make(tag, className, text) {
  const n = document.createElement(tag);
  if (className) n.className = className;
  if (text) n.textContent = text;
  return n;
}

function button(text, className, onClick) {
  const b = make('button', className, text);
  b.type = 'button';
  b.addEventListener('click', onClick);
  return b;
}

// askOpen asks chat.js to open a room ({room} or {agent}, with {instance}
// for another instance's), or with neither only to read the lists again.
// False: there is no direct chat with that agent of another instance.
function askOpen(detail) {
  if (typeof CustomEvent !== 'function') return false;
  const name = detail.room || detail.agent ? 'lever:open-room' : 'lever:reload';
  return document.dispatchEvent(new CustomEvent(name, { detail, cancelable: true }));
}

let dialogs = 0;

// dialog builds a modal dialog: a title, a body, a line for errors, a
// confirm area, and a row of buttons. Escape or Cancel closes it, and the
// focus goes back to what opened it.
function dialog(title, opener) {
  const id = `dlg-title-${++dialogs}`;
  const d = make('dialog', 'dlg');
  d.setAttribute('aria-labelledby', id);
  const h = make('h2', '', title);
  h.id = id;
  const form = make('form', 'dlgform');
  const body = make('div', 'dlgbody');
  const error = make('p', 'error');
  error.setAttribute('role', 'alert');
  error.hidden = true;
  // What a change that went through left to wait for (PENDING).
  const note = make('p', 'dlghint');
  note.setAttribute('role', 'status');
  note.hidden = true;
  // The broker's question: shown as it wrote it, as text.
  const ask = make('div', 'dlgask');
  ask.hidden = true;
  const askText = make('p', 'dlgnote confirm');
  askText.setAttribute('role', 'alert');
  const askAgain = make('p', 'dlghint', 'Asked again: the room changed, or the first question expired.');
  askAgain.hidden = true;
  const askYes = button('Confirm', 'primary', () => {});
  const askNo = button('Cancel', '', () => {});
  const askRow = make('div', 'dlgrow');
  askRow.append(askYes, askNo);
  ask.append(askText, askAgain, askRow);
  const row = make('div', 'dlgrow');
  form.append(body, error, note, ask, row);
  d.append(h, form);
  form.addEventListener('submit', (ev) => ev.preventDefault());
  d.addEventListener('close', () => {
    d.remove();
    // The opener may be gone (the room was deleted, or left) or not shown
    // (it is in the list's + menu, shut by now): then the + button.
    const shows = (n) => n && n.isConnected !== false && n.offsetParent !== null;
    const back = shows(opener) ? opener : document.getElementById('newmenu');
    if (back) back.focus();
  });
  document.body.append(d);
  const close = () => d.close();
  // pending is the one request a confirm may send again: its path, body
  // and the token the broker gave for it.
  let pending = null;
  let askedAt = 0; // when the question showed
  const view = {
    d,
    form,
    body,
    row,
    close,
    busy: false,
    held: new Set(),
    extra: () => [],
    error: (text) => shown(error, text),
    note: (text) => shown(note, text),
    title: (text) => {
      h.textContent = text;
    },
    // confirm shows the broker's question; Confirm sends req again with its
    // token, through send. Anything else the operator does drops it.
    confirm(c, req, send, again) {
      pending = { ...req, token: c.token };
      shown(askText, c.note);
      askAgain.hidden = !again;
      ask.hidden = false;
      for (const b of row.children) b.disabled = true;
      askYes.disabled = false;
      askNo.disabled = false;
      // The focus goes to Cancel: an Enter or a click meant for what was
      // there before does not confirm.
      askNo.focus();
      askedAt = Date.now();
      view.resend = send;
    },
    dropConfirm() {
      pending = null;
      ask.hidden = true;
      askText.textContent = '';
      for (const b of row.children) b.disabled = view.busy || view.held.has(b);
    },
  };
  askYes.addEventListener('click', () => {
    const p = pending;
    if (!p || view.busy || Date.now() - askedAt < ASK_GUARD_MS) return;
    view.dropConfirm();
    void view.resend(p);
  });
  askNo.addEventListener('click', () => view.dropConfirm());
  // An edit after the question is a different request: the token is not
  // for it.
  form.addEventListener('input', () => {
    if (pending) view.dropConfirm();
  });
  form.addEventListener('change', () => {
    if (pending) view.dropConfirm();
  });
  return view;
}

// setBusy turns the dialog's buttons off while a request runs, and back
// on after, except those held off (a Start with no template to start).
function setBusy(v, on) {
  v.busy = on;
  for (const b of [...v.row.children, ...v.extra()]) b.disabled = on || v.held.has(b);
}

// wordOf is a refusal's one word, or ''.
const wordOf = (res) => (res && res.body && typeof res.body === 'object' ? str(res.body.error) : '');

// answered says what a change's answer leaves to know: a change the chat
// server has yet to take (pending), and after a refusal of the chat server
// the lists are read again, as the change may stand here.
function answered(v, res) {
  if (res.ok) v.note(res.body && res.body.pending === true ? PENDING : '');
  else if (wordOf(res) === 'server-refused' || wordOf(res) === 'server-ahead') askOpen({});
}

// change runs one room change: path and body, the token when the operator
// confirmed. done gets the answer of a change that went through. kept: the
// change is of a room that exists, which stays changed on this instance when
// the chat server refuses it (KEPT); a new room is undone instead.
async function change(v, req, what, done, kept = false) {
  if (v.busy) return;
  setBusy(v, true);
  v.error('');
  v.note('');
  const body = req.token ? { ...req.body, token: req.token } : req.body;
  const res = await post(req.path, body);
  setBusy(v, false);
  if (!v.d.open) return;
  if (res.ok) {
    done(res.body);
    if (v.d.open) answered(v, res);
    return;
  }
  answered(v, res);
  const c = confirmOf(res);
  if (c) {
    v.confirm(c, { path: req.path, body: req.body }, (p) => change(v, p, what, done, kept), !!req.token);
    return;
  }
  if (res.status === 409 && wordOf(res) === 'confirm') {
    v.error(`${what}: the server asked to confirm, but its question cannot be shown.`);
    return;
  }
  v.error(kept && wordOf(res) === 'server-refused' ? KEPT : `${what}: ${refusalText(res, ROOM_WORDS)}.`);
}

function check(labelText, value, hint) {
  const l = make('label', 'dlgcheck');
  const box = make('input', '');
  box.type = 'checkbox';
  box.value = value;
  l.append(box, document.createTextNode(labelText));
  if (hint) l.append(make('span', 'dlghint', hint));
  return { l, box };
}

function field(labelText, control, id) {
  const wrap = make('div', 'dlgfield');
  const l = make('label', '', labelText);
  control.id = id;
  l.htmlFor = id;
  wrap.append(l, control);
  return wrap;
}

function option(value, text) {
  const o = make('option', '', text);
  o.value = value;
  return o;
}

// + New room: a name and who joins. The operator is its first member.
async function newRoom(opener) {
  const v = dialog('New room', opener);
  const name = make('input', '');
  name.type = 'text';
  name.autocomplete = 'off';
  name.spellcheck = false;
  name.maxLength = 63;
  name.required = true;
  const hint = make('p', 'dlghint', 'Lowercase letters, digits and dashes. You are its first member.');
  hint.id = `dlg-namehint-${dialogs}`;
  name.setAttribute('aria-describedby', hint.id);
  const agentsBox = make('fieldset', 'dlgset');
  agentsBox.append(make('legend', '', 'Agents'));
  const peopleBox = make('fieldset', 'dlgset');
  peopleBox.append(make('legend', '', 'People'));
  const loading = make('p', 'dlghint', 'Loading who may join…');
  // Agents of other instances (a hub only): shown once the list reads.
  const remoteBox = make('div', 'dlgbody');
  remoteBox.hidden = true;
  v.body.append(field('Name', name, `dlg-name-${dialogs}`), hint, loading, agentsBox, peopleBox, remoteBox);
  v.row.append(button('Make room', 'primary', () => void submit()), button('Cancel', '', v.close));
  v.d.showModal();
  name.focus();
  const boxes = { agents: [], people: [], contacts: [] };
  let chosen = () => []; // the other instances picked: {x, agents}
  const submit = async () => {
    const n = name.value.trim();
    if (!NAME.test(n)) {
      v.error(`The room was not made: ${ROOM_WORDS['bad-name']}.`);
      return;
    }
    const agents = boxes.agents.filter((b) => b.checked).map((b) => b.value);
    const people = boxes.people.filter((b) => b.checked).map((b) => b.value);
    const body = { name: n, agents, people };
    const far = chosen();
    const over = far.find((c) => c.agents.length > AGENTS_MAX);
    if (over || far.length > INSTANCES_MAX) {
      v.error(over ? `The room was not made: it may hold at most ${AGENTS_MAX} agents of ${over.x.name || 'one instance'}.` : `The room was not made: it may hold agents of at most ${INSTANCES_MAX} other instances.`);
      return;
    }
    if (far.length) body.shared = far.map((c) => ({ instance: c.x.id, agents: c.agents }));
    await change(v, { path: '/lever/api/rooms', body }, 'The room was not made', (r) => {
      v.close();
      askOpen(r && ROOM_ID.test(str(r.id)) ? { room: r.id } : {});
    });
  };
  v.form.addEventListener('submit', () => void submit());
  const [res, ires] = await Promise.all([api('/lever/api/rooms/candidates'), api('/lever/api/rooms/instances')]);
  const c = res.ok ? candidatesOf(res.body) : null;
  if (!v.d.open) return;
  loading.remove();
  if (!c) {
    v.error(`Who may join cannot be read: ${refusalText(res, ROOM_WORDS)}.`);
    return;
  }
  for (const a of c.agents) {
    const { l, box } = check(a.name, a.name, a.label);
    boxes.agents.push(box);
    agentsBox.append(l);
  }
  for (const p of c.people.filter((x) => !isMe(x))) {
    const { l, box } = check(`${personName(p)}${contactMark(p)}`, p.login, p.handle && p.handle !== p.login ? p.login : '');
    boxes.people.push(box);
    if (p.tier === 'contact') boxes.contacts.push(box);
    peopleBox.append(l);
  }
  if (!c.agents.length) agentsBox.append(make('p', 'dlghint', 'No agent may be added.'));
  if (!boxes.people.length) peopleBox.append(make('p', 'dlghint', 'Nobody else may be added.'));
  const xs = ires.ok ? instancesOf(ires.body) : null;
  // No other instance pinned: nothing to pick, and the form stays as it was.
  if (xs && !xs.length) return;
  remoteBox.hidden = false;
  if (!xs) {
    remoteBox.append(make('p', 'dlghint', `The other instances cannot be read: ${refusalText(ires, ROOM_WORDS)}.`));
    return;
  }
  chosen = sharedPicker(v, remoteBox, xs, (any) => {
    // A room shared with other instances holds people of this instance
    // only: no agent of it, and no contact.
    for (const b of [...boxes.agents, ...boxes.contacts]) {
      b.disabled = any;
      if (b.disabled) b.checked = false;
    }
  });
}

// sharedPicker fills box with a list for each other instance: the agents it
// offers, each with a box to tick and Chat, which opens the direct chat with
// it. changed runs after each tick, with whether any is on. It returns a
// function that gives the picked ones, by instance.
function sharedPicker(v, box, xs, changed) {
  const lists = xs.map((x) => ({ x, boxes: [] }));
  const chosen = () => lists.map(({ x, boxes }) => ({ x, agents: boxes.filter((b) => b.checked).map((b) => b.value) })).filter((c) => c.agents.length);
  const only = make('p', 'dlghint', 'A room shared with other instances holds people of this instance only: no agent of it and no contact. Its messages are kept on the chat server.');
  only.hidden = true;
  for (const { x, boxes } of lists) {
    const set = make('fieldset', 'dlgset');
    const ul = make('ul', 'dlglist');
    for (const a of x.pinned && x.agents ? x.agents : []) {
      const state = a.state && !x.fresh ? `was ${a.state}` : a.state;
      const hint = [state, a.label && a.name].filter(Boolean).join(' · ');
      const { l, box: b } = check(a.label || a.name, a.name, hint);
      b.addEventListener('change', () => {
        only.hidden = !chosen().length;
        changed(!only.hidden);
      });
      boxes.push(b);
      const chat = button('Chat', '', () => {
        if (askOpen({ agent: a.name, instance: x.id })) v.close();
        else v.error(`${x.name || 'That instance'} has opened no direct chat with ${a.name}. Its lever.yaml says who gets one (operators, in its join for this instance).`);
      });
      chat.setAttribute('aria-label', `Chat with ${a.label || a.name}`);
      const li = make('li', '');
      li.append(l, chat);
      ul.append(li);
    }
    set.append(make('legend', '', `Agents of ${x.name || 'an unnamed instance'}`), make('p', 'dlghint', offerLine(x, Date.now())), ul);
    // Its key tells an instance with no name, or one not pinned, from others.
    if (!x.name || !x.pinned) set.append(make('p', 'dlghint', `Key fingerprint ${fingerprintText(x.fingerprint)}.`));
    box.append(set);
  }
  box.append(only);
  return chosen;
}

// Manage room: the page room's name, with Rename; its members, each with
// Remove; who may be added; and Delete room.
async function members(opener) {
  const r = room;
  if (!r) return;
  let name = r.name; // the room's name, as a rename leaves it
  const v = dialog(`# ${name}`, opener);
  let list = membersOf(r.members);
  const nameBox = make('input', '');
  nameBox.type = 'text';
  nameBox.autocomplete = 'off';
  nameBox.spellcheck = false;
  nameBox.maxLength = 63;
  nameBox.value = name;
  const renameBtn = button('Rename', '', () => void rename());
  const renameRow = make('div', 'dlgadd');
  renameRow.append(field('Name', nameBox, `dlg-rename-${dialogs}`), renameBtn);
  const ul = make('ul', 'dlglist');
  ul.setAttribute('aria-label', 'Members');
  const pick = make('select', '');
  const addBtn = button('Add', '', () => void add());
  const addRow = make('div', 'dlgadd');
  addRow.append(field('Add to this room', pick, `dlg-add-${dialogs}`), addBtn);
  const none = make('p', 'dlghint', '');
  none.hidden = true;
  const sure = make('div', 'dlgask');
  sure.hidden = true;
  const sureText = make('p', 'dlgnote', '');
  const sureSay = () => {
    sureText.textContent = `Delete # ${name}? Its members lose it and its messages are not shown again. A new room with this name starts empty.`;
  };
  sureSay();
  const sureYes = button('Delete', 'danger', () => void del(false));
  const sureNo = button('Keep it', '', () => {
    sure.hidden = true;
    delBtn.focus();
  });
  const sureRow = make('div', 'dlgrow');
  sureRow.append(sureYes, sureNo);
  sure.append(sureText, sureRow);
  // Delete anyway: asked only once the chat server said it holds a newer
  // version of the room; it deletes that too (force).
  const force = make('div', 'dlgask');
  force.hidden = true;
  const forceYes = button('Delete anyway', 'danger', () => void del(true));
  const forceNo = button('Keep it', '', () => {
    force.hidden = true;
    delBtn.focus();
  });
  const forceRow = make('div', 'dlgrow');
  forceRow.append(forceYes, forceNo);
  force.append(make('p', 'dlgnote', AHEAD), forceRow);
  // Remove and Leave ask first too, naming who goes.
  const out = make('div', 'dlgask');
  out.hidden = true;
  const outText = make('p', 'dlgnote', '');
  let outParty = null; // {party, text, me, key}: the member the question is about
  const outYes = button('Remove', 'danger', () => {
    const o = outParty;
    if (o) void remove(o.party, o.text);
  });
  const outNo = button('Keep', '', () => dropOut(true));
  const outRow = make('div', 'dlgrow');
  outRow.append(outYes, outNo);
  out.append(outText, outRow);
  const dropOut = (refocus) => {
    const o = outParty;
    outParty = null;
    out.hidden = true;
    const b = o && removeBtns.find((x) => parties.get(x) === o.key);
    if (refocus && b) b.focus();
  };
  const askOut = (party, text, me, key) => {
    sure.hidden = true;
    force.hidden = true;
    v.error('');
    outParty = { party, text, me, key };
    outText.textContent = me ? `Leave # ${name}? You are no longer one of its members.` : `Remove ${text} from # ${name}?`;
    outYes.textContent = me ? 'Leave' : `Remove ${text}`;
    outNo.textContent = me ? 'Stay' : 'Keep';
    out.hidden = false;
    outNo.focus();
  };
  v.body.append(renameRow, make('h3', '', 'Members'), ul, out, addRow, none, sure, force);
  const delBtn = button('Delete room', 'danger', () => {
    dropOut(false);
    force.hidden = true;
    sure.hidden = false;
    sureNo.focus();
  });
  v.row.append(button('Close', '', v.close), delBtn);
  let cands = null;
  const removeBtns = [];
  v.extra = () => [renameBtn, addBtn, sureYes, sureNo, forceYes, forceNo, outYes, outNo, delBtn, ...removeBtns];
  const parties = new WeakMap(); // a Remove button's member
  const render = () => {
    // What the operator chose, and where the focus was, survive a redraw.
    const picked = pick.value;
    const focused = removeBtns.find((b) => document.activeElement === b);
    const focusKey = focused ? parties.get(focused) : '';
    removeBtns.length = 0;
    ul.replaceChildren(...list.map((m) => {
      const li = make('li', '');
      // An agent of another instance: read-only, named with its instance.
      if (m.kind === 'remote') {
        li.append(make('span', 'dlgname', `${m.name} · ${m.instanceName || 'another instance'}`), make('span', 'dlghint', notJoinedText(m) || 'other instance'));
        return li;
      }
      const text = m.kind === 'agent' ? m.name : isMe(m) ? 'you' : `${personName(m)}${contactMark(m)}`;
      li.append(make('span', 'dlgname', text));
      const party = m.kind === 'agent' ? { agent: m.name } : { person: m.login };
      if (m.kind === 'agent' || m.login) {
        const key = m.kind === 'agent' ? `agent:${m.name}` : `person:${m.login}`;
        const b = button(isMe(m) ? 'Leave' : 'Remove', '', () => askOut(party, text, isMe(m), key));
        b.setAttribute('aria-label', isMe(m) ? `Leave # ${name}` : `Remove ${text} from # ${name}`);
        b.disabled = v.busy;
        parties.set(b, key);
        removeBtns.push(b);
        li.append(b);
      }
      return li;
    }));
    const inRoom = (c) => list.some((m) => (c.kind === 'agent' ? m.kind === 'agent' && m.name === c.name : m.kind === 'user' && m.login && m.login.toLowerCase() === c.login.toLowerCase()));
    const opts = [];
    if (cands) {
      // A shared room takes people of this instance only, no contact.
      if (!r.shared) for (const a of cands.agents) if (!inRoom({ kind: 'agent', ...a })) opts.push(option(`agent:${a.name}`, a.label ? `${a.name} · ${a.label}` : a.name));
      for (const p of cands.people) if (!inRoom({ kind: 'user', ...p }) && !(r.shared && p.tier === 'contact')) opts.push(option(`person:${p.login}`, `${personName(p)}${contactMark(p)}${p.handle && p.handle !== p.login ? ` · ${p.login}` : ''}`));
    }
    pick.replaceChildren(...opts);
    if (opts.some((o) => o.value === picked)) pick.value = picked;
    const refocus = focusKey && removeBtns.find((b) => parties.get(b) === focusKey);
    if (refocus) refocus.focus();
    else if (focused) pick.focus();
    addRow.hidden = !opts.length;
    shown(none, cands && !opts.length ? 'Everyone who may be added is in this room.' : '');
  };
  // A room change elsewhere shows here, unless a request is under way. It
  // waits while a pointer is down in the dialog and for HOLD_MS after, so a
  // row never moves under a press; the newest waits, and is drawn then.
  let pointerDown = false;
  let pointerAt = 0;
  let waiting = null; // the members a redraw waits to show
  let later = 0;
  v.d.addEventListener('pointerdown', () => {
    pointerDown = true;
    pointerAt = Date.now();
  });
  for (const t of ['pointerup', 'pointercancel']) {
    v.d.addEventListener(t, () => {
      pointerDown = false;
      pointerAt = Date.now();
    });
  }
  // A pointer let go outside the page sends no pointerup here: a press is
  // held for 10 s at most.
  const holding = () => Date.now() - pointerAt < (pointerDown ? 10000 : HOLD_MS);
  const redraw = () => {
    later = 0;
    if (!waiting || !v.d.open) return;
    if (holding()) {
      later = setTimeout(redraw, HOLD_MS);
      return;
    }
    const next = waiting;
    waiting = null;
    if (!v.busy && JSON.stringify(next) !== JSON.stringify(list)) {
      list = next;
      render();
    }
  };
  roomDialog = { id: r.id, update: (m) => {
    waiting = membersOf(m);
    if (!later) redraw();
  }, close: v.close };
  v.d.addEventListener('close', () => {
    if (roomDialog && roomDialog.id === r.id) roomDialog = null;
  });
  const done = (answer) => {
    if (answer && Array.isArray(answer.members)) list = membersOf(answer.members);
    render();
    askOpen({});
  };
  const add = async () => {
    const [kind, ...rest] = pick.value.split(':');
    const value = rest.join(':');
    if (!value) return;
    const body = kind === 'agent' ? { agent: value } : { person: value };
    await change(v, { path: `${roomPath(r.id)}/members`, body }, 'Not added', done, true);
  };
  // A rename gives no reach: no token. The id stays; the lists follow.
  const rename = async () => {
    const n = nameBox.value.trim();
    if (n === name) {
      v.error('Not renamed: that is already its name.');
      return;
    }
    if (!NAME.test(n)) {
      v.error(`Not renamed: ${ROOM_WORDS['bad-name']}.`);
      return;
    }
    dropOut(false);
    sure.hidden = true;
    force.hidden = true;
    await change(v, { path: `${roomPath(r.id)}/name`, body: { name: n } }, 'Not renamed', (answer) => {
      name = answer && NAME.test(str(answer.name)) ? answer.name : n;
      nameBox.value = name;
      v.title(`# ${name}`);
      sureSay();
      done(answer);
    }, true);
  };
  // A remove takes no token: it gives nobody reach.
  const remove = async (party, text) => {
    if (v.busy) return;
    dropOut(false);
    v.dropConfirm();
    setBusy(v, true);
    for (const b of removeBtns) b.disabled = true;
    v.error('');
    v.note('');
    const res = await post(`${roomPath(r.id)}/members/remove`, party);
    setBusy(v, false);
    if (!v.d.open) return;
    answered(v, res);
    if (res.ok) done(res.body);
    else {
      render();
      v.error(wordOf(res) === 'server-refused' ? KEPT : `${text} was not removed: ${refusalText(res, ROOM_WORDS)}.`);
    }
  };
  // DELETE has no body and no content type, but with force: the operator's
  // answer to AHEAD, the only delete that carries one.
  const del = async (forced) => {
    if (v.busy) return;
    v.dropConfirm();
    setBusy(v, true);
    v.error('');
    v.note('');
    const res = await api(roomPath(r.id), forced ? { method: 'DELETE', headers: { Accept: 'application/json', 'Content-Type': 'application/json' }, body: JSON.stringify({ force: true }) } : { method: 'DELETE' });
    setBusy(v, false);
    if (!v.d.open) return;
    if (res.ok && res.body && res.body.deleted === true) {
      v.close();
      askOpen({});
      return;
    }
    sure.hidden = true;
    force.hidden = true;
    if (!forced && res.status === 409 && wordOf(res) === 'server-ahead') {
      // The chat server is ahead: the operator may delete it anyway.
      force.hidden = false;
      forceNo.focus();
      return;
    }
    v.error(`The room was not deleted: ${res.ok ? 'the server did not say it was' : refusalText(res, ROOM_WORDS)}.`);
  };
  render();
  v.d.showModal();
  addBtn.focus();
  const res = await api('/lever/api/rooms/candidates');
  if (!v.d.open) return;
  cands = res.ok ? candidatesOf(res.body) : null;
  if (!cands) v.error(`Who may be added cannot be read: ${refusalText(res, ROOM_WORDS)}.`);
  render();
}

// Clear history: asks first, for any room lever says this login may clear.
function clearHistory(opener) {
  const r = room;
  if (!r || !r.canClear) return;
  const v = dialog('Clear history', opener);
  const what = r.agent ? `your chat with ${r.agent}` : r.shape === 'group' && r.name ? `# ${r.name}` : 'this room';
  const ul = make('ul', 'dlgfacts');
  ul.append(...CLEAR_FACTS.map((t) => make('li', '', t)));
  v.body.append(make('p', 'dlgnote', `Remove every message in ${what}, for everyone in it? This cannot be undone.`), ul);
  const no = button('Keep it', '', v.close);
  const yes = button('Clear history', 'danger', () => void change(v, { path: `${roomPath(r.id)}/clear`, body: {} }, 'Not cleared', (answer) => {
    askOpen({});
    if (answer && answer.pending === true) {
      yes.hidden = true;
      no.textContent = 'Close';
    } else v.close();
  }, true));
  v.row.append(no, yes);
  v.d.showModal();
  no.focus();
}

// + Start an agent: a template, a task, a label and a memory size; and,
// opened from a page room, whether to add the agent to it as well.
async function startAgent(opener) {
  const from = room && room.source === 'page' && room.canChange ? room : null;
  const v = dialog('Start an agent', opener);
  const tpl = make('select', '');
  const mem = make('select', '');
  const memField = field('Memory', mem, `dlg-mem-${dialogs}`);
  memField.hidden = true;
  const label = make('input', '');
  label.type = 'text';
  label.autocomplete = 'off';
  label.maxLength = LABEL_MAX;
  const task = make('textarea', '');
  task.rows = 5;
  const loading = make('p', 'dlghint', 'Loading the templates…');
  v.body.append(loading, field('Template', tpl, `dlg-tpl-${dialogs}`), memField, field('Label (optional)', label, `dlg-label-${dialogs}`),
    field('Task: its first prompt (optional)', task, `dlg-task-${dialogs}`));
  let also = null;
  if (from) {
    also = check(`Also add it to # ${from.name}`, 'add', '');
    v.body.append(also.l);
  }
  const startBtn = button('Start', 'primary', () => void submit());
  startBtn.disabled = true;
  v.held.add(startBtn); // until the templates are read
  const cancelBtn = button('Cancel', '', () => v.close());
  v.row.append(startBtn, cancelBtn);
  v.d.showModal();
  tpl.focus();
  let templates = [];
  let started = ''; // the agent this dialog started: it starts no other
  // However the dialog closes once the agent runs, its room opens.
  v.d.addEventListener('close', () => {
    if (started) askOpen({ agent: started });
  });
  const syncMemory = () => {
    const t = templates.find((x) => x.name === tpl.value);
    const sizes = t ? t.sizes : [];
    // No default named: the broker picks, unless the operator does.
    const first = sizes.length && !(t && t.def) ? [option('', 'Default')] : [];
    mem.replaceChildren(...first, ...sizes.map((m) => option(m.name, m.bytes ? `${m.name} (${bytesText(m.bytes)})` : m.name)));
    mem.value = t && t.def ? t.def : '';
    memField.hidden = !sizes.length;
  };
  tpl.addEventListener('change', syncMemory);
  const submit = async () => {
    if (v.busy || started) return;
    const t = templates.find((x) => x.name === tpl.value);
    if (!t) {
      v.error('Not started: choose a template.');
      return;
    }
    const text = task.value;
    const body = { template: t.name };
    if (text.trim()) body.task = text;
    if (label.value.trim()) body.label = label.value.trim();
    if (t.sizes.length && mem.value) body.memory = mem.value;
    const enc = new TextEncoder();
    if (enc.encode(text).length > TASK_MAX) {
      v.error(`Not started: ${SPAWN_WORDS['task-too-long']} (at most 96 KiB).`);
      return;
    }
    // Within 96 KiB, a task of quotes, backslashes or control characters can
    // still pass the request's cap once JSON escapes it.
    if (enc.encode(JSON.stringify(body)).length > BODY_MAX) {
      v.error(`Not started: ${SPAWN_WORDS['task-too-long']}: as sent, escaped, it is over the request's 128 KiB cap.`);
      return;
    }
    setBusy(v, true);
    v.error('');
    const res = await post('/lever/api/agents', body);
    setBusy(v, false);
    const name = res.ok && res.body && NAME.test(str(res.body.name)) ? res.body.name : '';
    if (!res.ok || !name) {
      if (v.d.open) v.error(`Not started: ${res.ok ? 'the server did not name the agent' : refusalText(res, SPAWN_WORDS)}.`);
      return;
    }
    if (!v.d.open) {
      askOpen({ agent: name });
      return;
    }
    started = name;
    if (!also || !also.box.checked) {
      v.close();
      return;
    }
    // The agent runs: the dialog now only adds it to the room, or closes.
    for (const n of [tpl, mem, label, task, also.box]) n.disabled = true;
    startBtn.remove();
    cancelBtn.textContent = 'Close';
    await change(v, { path: `${roomPath(from.id)}/members`, body: { agent: started } }, `${started} started, but was not added to # ${from.name}`, () => v.close());
  };
  v.form.addEventListener('submit', () => void submit());
  const res = await api('/lever/api/templates');
  if (!v.d.open) return;
  loading.remove();
  const list = res.ok ? templatesOf(res.body) : null;
  if (!list) {
    v.error(`The templates cannot be read: ${refusalText(res, SPAWN_WORDS)}.`);
    return;
  }
  templates = list;
  v.held.delete(startBtn);
  if (!list.length) {
    v.held.add(startBtn);
    v.error('No template may be started from: lever.yaml declares none.');
    return;
  }
  tpl.replaceChildren(...list.map((t) => {
    const o = option(t.name, templateText(t));
    o.disabled = t.max > 0 && t.instances >= t.max;
    return o;
  }));
  const first = list.find((t) => !(t.max > 0 && t.instances >= t.max));
  if (first) tpl.value = first.name;
  syncMemory();
  if (!first) v.held.add(startBtn);
  startBtn.disabled = !first;
  if (!first) v.error('Every template already has as many agents as it allows.');
}

// The controls, under the room list and in the room's header. Each sits in
// its own box in the slot, which other scripts share.
let listBox = null;
let roomBox = null;

function place(box, slotId, kids) {
  box.replaceChildren(...kids);
  const slot = document.getElementById(slotId);
  if (!kids.length) box.remove();
  else if (slot && box.parentNode !== slot) slot.append(box);
}

function renderList() {
  listBox ||= make('div', 'adminbox');
  if (!isOperator()) {
    place(listBox, 'listslot', []);
    return;
  }
  if (listBox.children.length) return;
  const nr = button('+ New room', 'dashed', () => void newRoom(nr));
  const sa = button('+ Start an agent', 'dashed', () => void startAgent(sa));
  place(listBox, 'listslot', [nr, sa]);
}

// roomKey is what the header's controls depend on: they are built again
// only when it changes, so a list read does not take the focus away.
let roomKey = '';

function renderRoom() {
  const key = isOperator() && room ? `${room.id} ${room.source} ${room.canChange} ${room.canClear}` : '';
  if (key === roomKey) return;
  roomKey = key;
  roomBox ||= make('div', 'adminbox');
  const kids = [];
  if (isOperator() && room) {
    if (room.source === 'page' && room.canChange) {
      const b = button('Manage room', 'slotbtn', () => void members(b));
      kids.push(b);
    } else if (room.source === 'config') {
      kids.push(make('span', 'slotnote', 'Set in lever.yaml'));
    } else if (room.source === 'retired') {
      kids.push(make('span', 'slotnote', 'Retired: read only'));
    }
    // A room of two has no members panel: agentpanel.js offers it there.
    if (room.canClear) {
      const b = button('Clear history', 'slotbtn', () => clearHistory(b));
      kids.push(b);
    }
  }
  place(roomBox, 'roomslot', kids);
}

// Imported without a page (the tests of the readers above), it listens to
// nothing.
const page = typeof document === 'object' && document !== null;

if (page) document.addEventListener('lever:agents', (ev) => {
  const d = ev && ev.detail;
  who = { login: d ? oneLine(d.login, 200) : '', tier: d && TIERS.has(str(d.tier)) ? d.tier : '' };
  renderList();
});

// Agent details of a room of two asks for its Clear history.
if (page) document.addEventListener('lever:clear-history', (ev) => {
  if (isOperator()) clearHistory(ev && ev.detail ? ev.detail.opener : null);
});

if (page) document.addEventListener('lever:room', (ev) => {
  const d = ev && ev.detail;
  room = d && typeof d === 'object' && ROOM_ID.test(str(d.id)) ? d : null;
  if (room) who = { login: oneLine(room.login, 200) || who.login, tier: TIERS.has(str(room.tier)) ? room.tier : who.tier };
  if (!isOperator()) {
    room = null;
    renderList();
  }
  renderRoom();
  // The open members dialog follows its room, and closes when it is gone.
  if (roomDialog) {
    if (room && room.id === roomDialog.id && room.source === 'page') roomDialog.update(room.members);
    else roomDialog.close();
  }
});
