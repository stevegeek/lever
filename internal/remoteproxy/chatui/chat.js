// lever's chat page: the rooms the login may read, and each room's messages.
// Everyone in a room sees every message; a message with no @name goes to
// every agent in the room, @name only to that agent (the broker decides).
// The page holds no credential: the proxy knows the login, and the broker
// keeps the rooms (/lever/api/rooms).
//
// SECURITY: everything read from the network is agent- or person-chosen
// text on the login's origin. It is only ever written as text (textContent
// and text nodes): no markup sink, no code evaluation, no URL built from
// message text. A test in the proxy package enforces this.
//
// HOOKS for the page's other scripts (agentpanel.js: the live panel, the
// info modal and the buttons; roomadmin.js: the room and agent dialogs).
// This block is the one list of them.
//
//   Slots: #roomslot (in the members panel) and #listslot (the menu of the
//   list's + button) are theirs to fill; chat.js never touches their children.
//
//   data-agent="<name>": every element naming an agent carries it, so an
//   agent's info can open from it: Details under an agent in the member list
//   (#members), the sender of each agent message (the .who span of its
//   .meta line), the room title (#room) of a room of two with an agent, and
//   the header's Agent details (#about). The value is a config name.
//
//   Events chat.js sends, on document:
//     lever:room     detail: the open room ({id, name, shape, source,
//                    shared, canPost, canChange, canClear, contacts, pending,
//                    failed, members, agent, view, side, sideTerminal}, plus
//                    the viewer's login and tier) or null. view is the tab
//                    shown, 'chat' or 'terminal'; side: the members panel
//                    or an open file holds the right-hand column; sideTerminal: that
//                    column is the agent's web terminal. Sent when a room
//                    opens or closes, AGAIN ON EVERY LIST READ (so its
//                    members and states stay current), and on
//                    lever:room-request.
//     lever:agents   detail: {login, tier, newConversation, agents: [{name,
//                    role, access, state, activity}]}, the agent list. Sent
//                    after every list read and on lever:room-request.
//
//   Events chat.js listens for, on document:
//     lever:open-room     detail: {room: <room id>} or {agent: <name>} (the
//                         login's room of two with that agent). Opens that
//                         room; one not in the list yet (just made, or an
//                         agent just started) opens once a list read holds
//                         it, unless the person opens another room first.
//                         {agent, instance} is another instance's agent: with
//                         no direct chat with it, the event is cancelled.
//     lever:reload        no detail. Reads the room and agent lists now.
//     lever:view          detail: {view: 'chat' or 'terminal', beside}. Shows
//                         that tab of the open room, where it has tabs;
//                         beside true opens the terminal beside the chat.
//     lever:room-request  no detail. Sends lever:room and lever:agents
//                         again (a script that loaded late asks).

import { pageAt, under } from './base.js';
import {
  VOICE_MIN_SAMPLES,
  VOICE_RATE,
  clockText,
  encodeWAV,
  insertText,
  localVoices,
  pickServerVoice,
  pickVoice,
  resampledLength,
  speakErrorText,
  speechParts,
  speechText,
  transcriptOf,
  voiceErrorText,
  voiceRequestMs,
  FILES_MAX,
  PAGE_WARNING,
  canReachOut,
  PREVIEWS_OFF,
  filePagePath,
  filesOf,
  sizeText,
  when,
  LIST_MS,
  THINKING_MS,
  thinkingShown,
  MAX_MESSAGE,
  elsewhere,
  initials,
  isDirect,
  memberLine,
  directWith,
  pairAgent,
  pairPlace,
  peerPage,
  toHint,
  writer,
  agentsOf,
  classify,
  completeAt,
  completions,
  contactMark,
  deliveryMarks,
  fromName,
  fullHandles,
  AGENT_NAME,
  ROOM_ID,
  api,
  POST_FILES_MS,
  noFileText,
  postJSON,
  shown,
  hashRoom,
  hiddenNote,
  memberName,
  messageItem,
  pageMore,
  pickCompletion,
  placeholder,
  preview,
  roomHandles,
  roomList,
  roomPath,
  roomStateMark,
  roomStateNote,
  roomTitle,
  segments,
  toMark,
  toMe,
  twoAgent,
  unresolvedNote,
  unverifiedMark,
  wholeRoomAsk,
  sendErrorText,
  ASLEEP_MS,
  connectionState,
  connectionText,
  hiddenParts,
  leftover,
  nextRetry,
  retryAfterMs,
  WAKE_POLLS,
  WAKE_POLL_MS,
  agentList,
  askDraft,
  badgeText,
  chipText,
  presence,
  presenceText,
  receipts,
  stateSummary,
  askingIn,
  askingText,
  chatWith,
  inFrame,
  ofSite,
  QUESTION,
  REFUSED,
  workingLine,
  errorText,
  hashAgent,
  historyItems,
  historyPath as roomHistoryPath,
  inputView,
  makeCoalescer,
  dropBefore,
  mergeMessages,
  mergeNotes,
  noteParts,
  notesAnswer,
  notesPath,
  messageLength,
  externalLink,
  peerFor,
  peerLabel,
  peerFrame,
  peerLink,
  messageText,
  oneLine,
  pushKeyBytes,
  pushView,
  sortedMessages,
  pageRestarts,
  wakeText,
} from './chatcore.js';
import { showFrame } from './farview.js';
import { columnWidth } from './sidecol.js';
import { waitingFiles } from './attach.js';
import { downloadLink, drawParts, fileCard, picture, showFile } from './fileview.js';

const PAGE = 50; // messages per history request
const NOTES_AGAIN_MS = 30 * 1000; // after a request for notes that failed
const REFRESH_GAP_MS = 1500; // at most one read per gap on a burst
const RETRY_MS = 5000; // between attempts to start while the broker is away
const STATE_MS = 3000;
let stateTimer = 0;
const SPREAD_MS = 1000; // what many tabs that reconnect at once are spread over
// Per-tab storage (sessionStorage), every key "lever-chat-…". Drafts and
// unsent records are kept by login and room, and all of them are cleared
// when the tab's stored login is another (claimStorage): what one login
// typed never shows to the next.
const OPEN_KEY = 'lever-chat-open'; // the id of the open room
const LOGIN_KEY = 'lever-chat-login'; // the login the keys belong to
const who = () => encodeURIComponent(roster ? roster.login : '');
const draftKey = (id) => `lever-chat-draft:${who()}:${id}`;
const unsentKey = (id) => `lever-chat-unsent:${who()}:${id}`;
// An unsent record lasts UNSENT_MS at most: a later message with the same
// text gets a key of its own.
const UNSENT_MS = 10 * 60000;
// One the page is sending again, or gave up on and shows (held), lasts
// longer; past UNSENT_MS the page does not send it by itself.
const HELD_MS = 24 * 3600000;
const TOO_OLD = { stale: true, blocked: 'it waited for more than 10 minutes' };
const SIDE_KEY = 'lever.termside'; // localStorage: '0' when the terminal beside the chat is hidden
// A chat stays open this long before its terminal opens beside it: going
// through the list opens no session.
const SIDE_WAIT_MS = 500;
const MEMBERS_KEY = 'lever.members'; // localStorage: '0' when the members column is closed
const STALE_NOTE = 'Not sent by itself after more than 10 minutes.';

const $ = (id) => document.getElementById(id);
const el = {
  rooms: $('rooms'),
  roomsTitle: $('rooms-title'),
  direct: $('direct'),
  directTitle: $('direct-title'),
  newmenu: $('newmenu'),
  listslot: $('listslot'),
  avatar: $('avatar'),
  about: $('about'),
  tabs: $('tabs'),
  tabchat: $('tabchat'),
  tabterm: $('tabterm'),
  fardetails: $('fardetails'),
  farhelp: $('farhelp'),
  farframes: $('farframes'),
  farterm: $('farterm'),
  farpanel: $('farpanel'),
  tabnew: $('tabnew'),
  termaway: $('termaway'),
  termside: $('termside'),
  termsideTitle: $('termside-title'),
  termsideNote: $('termside-note'),
  termsideHide: $('termside-hide'),
  termsideOpen: $('termside-open'),
  sideterm: $('sideterm'),
  showterm: $('showterm'),
  showtermLabel: $('showterm-label'),
  termstrip: $('termstrip'),
  termawayTitle: $('termaway-title'),
  termawayNote: $('termaway-note'),
  termawayOpen: $('termaway-open'),
  showmembers: $('showmembers'),
  membercount: $('membercount'),
  memberpanel: $('memberpanel'),
  memberclose: $('memberclose'),
  membernote: $('membernote'),
  tohint: $('tohint'),
  others: $('others'),
  othersTitle: $('others-title'),
  members: $('members'),
  membersTitle: $('members-title'),
  whoami: $('whoami'),
  chathost: $('chathost'),
  contactnote: $('contactnote'),
  contactroom: $('contactroom'),
  listnote: $('listnote'),
  back: $('back'),
  room: $('room'),
  label: $('label'),
  state: $('state'),
  memberline: $('memberline'),
  nowline: $('nowline'),
  askbar: $('askbar'),
  askbarTitle: $('askbar-title'),
  askbarText: $('askbar-text'),
  askbarOpen: $('askbar-open'),
  roomnote: $('roomnote'),
  roombar: $('roombar'),
  showall: $('showall'),
  showme: $('showme'),
  contactmark: $('contactmark'),
  composemark: $('composemark'),
  scroll: $('scroll'),
  older: $('older'),
  hiddennote: $('hiddennote'),
  notice: $('notice'),
  readonly: $('readonly'),
  framedread: $('framedread'),
  opentab: $('opentab'),
  list: $('list'),
  form: $('composer'),
  error: $('error'),
  conn: $('conn'),
  retry: $('retry'),
  discard: $('discard'),
  note: $('note'),
  ask: $('ask'),
  text: $('text'),
  send: $('send'),
  complete: $('complete'),
  push: $('push'),
  pushnote: $('pushnote'),
  attach: $('attach'),
  file: $('file'),
  upload: $('upload'),
  box: $('box'),
  pending: $('pending'),
  filesaid: $('filesaid'),
  files: $('files'),
  filespanel: $('filespanel'),
  filelist: $('filelist'),
  filesnote: $('filesnote'),
  fileview: $('fileview'),
  filename: $('filename'),
  filesub: $('filesub'),
  filetab: $('filetab'),
  fileget: $('fileget'),
  fileclose: $('fileclose'),
  filebody: $('filebody'),
  filewarn: $('filewarn'),
  warntext: $('warntext'),
  warnget: $('warnget'),
  warncancel: $('warncancel'),
  mic: $('mic'),
  voice: $('voice'),
  readvoice: $('readvoice'),
  readvoicerow: $('readvoicerow'),
  settings: $('settings'),
  settingspanel: $('settingspanel'),
  more: $('more'),
  tools: $('tools'),
  autosend: $('autosend'),
  autosendrow: $('autosendrow'),
  autoread: $('autoread'),
  autoreadrow: $('autoreadrow'),
  readhint: $('readhint'),
};

let roster = null; // the agent list as last applied (agentList shape)
let rooms = []; // the room list as last applied (roomList shape)
let listSeq = 0; // counts list requests
let appliedSeq = 0; // the request whose answer the page shows
let listing = false; // a list read is under way
let listAgain = false; // something asked for one while it was
// openWant: what lever:open-room named that the list did not hold yet,
// {room} or {agent}, with when it was asked (at) and the list reads since
// (reads). It lapses after OPEN_WANT_MS or OPEN_WANT_READS reads, and on a
// close or a send: a room that turns up much later never takes the page
// from what the person is doing.
let openWant = null;
const OPEN_WANT_MS = 60000;
const OPEN_WANT_READS = 3;
// framed: the page in another site's frame (remote.chat_origins), {instance,
// agent} of the one chat it shows, '' for every room; null for the chat page.
const framed = (() => {
  const at = pageAt(location.pathname);
  return at && at.page === 'embed/chat' ? at : null;
})();
const onlyOne = !!framed && !!framed.agent;
if (onlyOne) document.body.classList.add('one');
const mayWrite = () => !framed || !!(roster && roster.frame.write);
// target is where a link outside Lever opens.
const target = (href) => (framed && roster && ofSite(href, roster.frame.sites) ? '_top' : '_blank');

let current = ''; // the id of the open room ('' = none)
let menuOpen = false; // the More menu of the chat's actions (a phone's top bar)
// The open room: {id, room, agent, unsent, view, sent}; null for
// none. room is the list's row, renewed by every list read; agent is the
// agent of a room of two the login is in ('' otherwise: voice, wake
// and the thinking dots are for those only). A request answers only the
// room it was made for.
let chat = null;
const lastMarked = new Map(); // room id → message id marked read

const messages = new Map();
// notes: message id → what the chat hooks add to it, for the room shown.
// They come after the messages, and never hold them up.
const notes = new Map();
const notesAsked = new Set(); // the messages of the newest page asked about
let notesDue = 0; // when to ask about them again
let notesFor = null; // the open room (chat) a request for notes is under way for
let notesMissed = false; // a message came during it
let generation = 0; // counts restarts of the message list
// chat.unsent: {text, files, key, at} for a send under way or without an answer
// that it was stored, written before the post and kept per login and room
// in sessionStorage. The same text and files reuse the key, so the broker stores it
// once however late the retry. Only the answer to the same key clears the
// draft. The record (not the draft) ends when the room shows the login's
// own message with that text, newer than the record, or after UNSENT_MS:
// a later message with the same words is never taken for a retry.
let loaded = false; // a history read has succeeded
let reading = false; // a history read is under way
let readAgain = false; // something changed while it was
let olderMore = false; // the broker holds messages older than the oldest shown
let emptyMore = false; // the newest page came back empty, yet said there was more
let lateShown = 0; // the messages shown with "delivery not confirmed"
let toMeOnly = false; // the To me filter
// The agent of another instance watched from a room of more (memberActs),
// or null; its details beside the terminal.
let farMember = null;
let farDetails = false;
let farHelp = false; // what to do about an empty frame, folded until asked for
let sideTerm = kept(SIDE_KEY) !== '0'; // the terminal beside the chat shows, kept on the device
let sideUrl = ''; // the page beside the chat, or on its way there
let sideTimer = 0;
const sideWidth = columnWidth(el.termside, $('termgrip'));
let view = 'chat'; // the tab shown in a room with an agent: 'chat' or 'terminal'
let sideOpen = kept(MEMBERS_KEY) !== '0'; // a wide screen's members column, kept on the device
let sheetOpen = false; // the members sheet of a narrower screen, for the open room only
let panelMode = ''; // how the members panel shows now: 'side', 'sheet' or ''
let memberOpen = ''; // the member whose actions show
let membersDrawn = ''; // what the member list was last built from
// outbox: room id → the room's one send that is not settled: {c, text, files,
// key, at, login, reused, whole, phase, plan, trying, timer, apart, next, lead}.
// phase is 'sending', 'waiting' (the connection was lost; plan says when it
// goes again) or 'failed' (given up on; Retry). trying: an attempt was lost.
// apart: the box holds another text, so the line quotes this one; next: that
// text, to go after it (null: nothing does). A room takes no other send until this one settles,
// so messages stay in order.
const outbox = new Map();
const busy = (c) => !!c && outbox.has(c.id) && outbox.get(c.id).phase !== 'failed';
// link: null while the page's own reads are answered, else {state, plan,
// timer}: 'waiting', 'failed' or 'signin'.
let link = null;
let lastPoll = Date.now();
// The files in the message box, by room (attach.js). One of a message under way,
// or of one the box no longer holds, stays with it.
const box = waitingFiles({
  list: el.pending,
  after: el.attach,
  locked: (room, id) => {
    const job = outbox.get(room);
    return !!job && !!id && (job.phase !== 'failed' || job.apart) && job.files.some((f) => f.id === id);
  },
  changed: (room) => {
    if (chat && chat.id === room) syncSend();
  },
  edited: (room) => boxEdited(room),
  say: (text) => setText(el.filesaid, text),
});
let filesOpen = false; // the Files panel is open
let filesDrawn = ''; // what its list was last built from
// blocks: message id → its files as drawn, kept over a render: a picture
// built again would load again.
const blocks = new Map();
let openFile = null; // {from}: the file shown, and the button that opened it
let warnFrom = null; // the download button the warning is about
let fileMode = ''; // how it shows: 'side' (a column), 'sheet' (over the page) or ''
const fileWidth = columnWidth(el.fileview, $('filegrip'));
const waking = new Set(); // the agents sends are waking
// thinking: {room, seq, saw} from a stored send until THINKING_MS pass, or
// until the agent, having reported working (saw), reports anything else.
// See thinkingShown.
let thinking = null;
let thinkingSeq = 0;
let dotsShown = false; // the list ends in the thinking dots
let dotsNode = null; // their row, while shown
let stream = null;
let streamFailed = false;
// completing: the handle completer while it shows: {at, items, index}.
let completing = null;

function setText(node, text) {
  node.textContent = text;
}

const showError = (text) => shown(el.error, text);
const showNotice = (text) => shown(el.notice, text);
const showNote = (text) => shown(el.note, text);
const showListNote = (text) => shown(el.listnote, text);

function showState(text, ok) {
  setText(el.state, text);
  el.state.className = text ? `state ${ok ? 'ok' : 'bad'}` : 'state';
}

function store(key, value) {
  try {
    if (value === null) sessionStorage.removeItem(key);
    else sessionStorage.setItem(key, value);
  } catch {
    // storage is off: the value just does not survive a reload
  }
}

function stored(key) {
  try {
    return sessionStorage.getItem(key);
  } catch {
    return null; // storage is off
  }
}

function nearBottom() {
  return el.scroll.scrollHeight - el.scroll.scrollTop - el.scroll.clientHeight < 80;
}

// pinned: the chat follows its newest message. Only the person's own
// scrolling unpins it. Measuring at each render would not do: an opening
// keyboard, a growing message box or a note over the composer shortens the
// log without a scroll, which leaves its bottom out of view and the next
// reply hidden under it.
let pinned = true;

function toEnd() {
  el.scroll.scrollTop = el.scroll.scrollHeight;
}

function stickToEnd() {
  if (pinned) toEnd();
}

const agentRow = (name) => (roster && name ? roster.agents.find((x) => x.name === name) : null);
const roomById = (id) => rooms.find((r) => r.id === id) || null;

// twoView is the agent of the open room of two as inputView reads it: the
// agent list's row, or the room's member while the list does not hold it.
function twoView(c) {
  if (!c || !c.agent) return null;
  const a = agentRow(c.agent);
  if (a) return a;
  const m = c.room.members.find((x) => x.kind === 'agent' && x.name === c.agent);
  return m ? { name: m.name, role: 'worker', access: 'message', state: m.state, label: '', activity: '', unlisted: true } : null;
}

// managerRoom is the login's room of two with the manager, if it has one.
function managerRoom() {
  const mgr = roster && roster.agents.find((a) => a.role === 'manager');
  return mgr ? rooms.find((r) => twoAgent(r, roster) === mgr.name) || null : null;
}

// emitRoom tells the page's other scripts what is open. The detail is a copy
// of the list's own words; nothing in it is markup.
function emitRoom() {
  if (typeof document.dispatchEvent !== 'function' || typeof CustomEvent !== 'function') return;
  const r = chat ? chat.room : null;
  const detail = r ? { id: r.id, name: r.name, shape: r.shape, source: r.source, shared: r.shared, canPost: r.canPost, canChange: r.canChange, canClear: r.canClear, contacts: r.contacts,
    pending: r.pending, failed: r.failed, members: r.members.map((m) => ({ ...m })), agent: chat.agent, view, side: panelMode === 'side' || fileMode === 'side', sideTerminal: !!sideTerminal(),
    login: roster ? roster.login : '', tier: roster ? roster.tier : '' } : null;
  document.dispatchEvent(new CustomEvent('lever:room', { detail }));
}

// emitAgents tells the page's other scripts the agent list: its own words,
// already checked (agentList).
function emitAgents() {
  if (!roster || typeof document.dispatchEvent !== 'function' || typeof CustomEvent !== 'function') return;
  const agents = roster.agents.map((a) => ({ name: a.name, role: a.role, access: a.access, state: a.state, activity: a.activity || '' }));
  document.dispatchEvent(new CustomEvent('lever:agents', { detail: { login: roster.login, tier: roster.tier, newConversation: roster.newConversation === true, agents } }));
}


function dotsWanted() {
  if (!chat || !chat.agent || !loaded || toMeOnly) return false;
  const a = twoView(chat);
  const pending = !!thinking && thinking.room === chat.id;
  return thinkingShown(sortedMessages(messages), a ? a.activity : '', pending);
}

// The dots carry no network text: the agent's name only, in its meta line.
function dotsRow() {
  const row = document.createElement('div');
  row.className = `msg agent thinking ${colour('')}`;
  row.setAttribute('data-ini', initials(chat.agent));
  const meta = document.createElement('div');
  meta.className = 'meta';
  setText(meta, chat.agent);
  const body = document.createElement('div');
  body.className = 'body';
  const say = document.createElement('span');
  say.className = 'sr';
  setText(say, 'working on a reply');
  body.append(say);
  for (let i = 0; i < 3; i++) {
    const dot = document.createElement('span');
    dot.className = 'dot';
    dot.setAttribute('aria-hidden', 'true');
    body.append(dot);
  }
  row.append(meta, body);
  return row;
}

// What became of the reader's newest message, in a chat with more than one
// agent, or with one of another instance: a chat with one agent here has
// the dots and the marks.
let receiptFor = { id: '', lines: [] };
let receiptNode = null;
let receiptDrawn = '';
let mineRow = null;

const activityOf = (m) => (m.kind === 'agent' ? (agentRow(m.name) || {}).activity || '' : '');

function receiptsNow() {
  if (!chat || chat.agent || !loaded || toMeOnly) return { id: '', lines: [] };
  return receipts(sortedMessages(messages), chat.room, activityOf, Date.now(), roster ? roster.handle : '');
}

// syncReceipts redraws only that line, as syncDots does the dots.
function syncReceipts() {
  receiptFor = receiptsNow();
  const drawn = JSON.stringify(receiptFor);
  if (!mineRow || drawn === receiptDrawn) return;
  receiptDrawn = drawn;
  if (receiptNode) receiptNode.remove();
  receiptNode = null;
  if (!receiptFor.lines.length) return;
  receiptNode = span('receipts', '');
  for (const l of receiptFor.lines) {
    const line = span('receipt', '');
    line.append(hide(span(`mdot st-${l.state}`, '')), span('', l.text), span('sr', '. '));
    receiptNode.append(line);
  }
  mineRow.append(receiptNode);
  stickToEnd();
}

// syncDots adds or removes only the dots row: a full render would rebuild
// the log, which a screen reader may read again, and drop the focus.
function syncDots() {
  const want = dotsWanted();
  if (want === dotsShown) return;
  dotsShown = want;
  if (dotsNode) dotsNode.remove();
  dotsNode = null;
  if (!want) return;
  dotsNode = dotsRow();
  el.list.append(dotsNode);
  stickToEnd();
}

function startThinking(c) {
  if (!c.agent) return;
  const seq = ++thinkingSeq;
  thinking = { room: c.id, agent: c.agent, seq, saw: false };
  setTimeout(() => {
    if (!thinking || thinking.seq !== seq) return;
    thinking = null;
    syncDots();
  }, THINKING_MS);
}

function noteActivity(a) {
  if (!thinking || thinking.agent !== a.name || a.state === 'unknown') return;
  if (a.activity === 'working') thinking.saw = true;
  else if (thinking.saw) thinking = null;
}

// messageBody draws a message's text: mention chips for the names its to
// holds, code spans and fenced blocks as code, the rest as text nodes; and
// a "to:" mark when an agent the server addressed got no chip (toMark).
function messageBody(m) {
  const body = document.createElement('div');
  body.className = 'body';
  const parts = noteParts(segments(messageText(m), new Set(m.to.map((t) => t.toLowerCase())), elsewhere(m, chat ? chat.room : null)), notes.get(m.id));
  const drawn = new Set(parts.filter((p) => p.kind === 'mention').map((p) => p.name));
  const mark = toMark(m, chat ? chat.room : null, drawn);
  if (parts.length === 1 && parts[0].kind === 'text' && !mark) {
    setText(body, parts[0].text);
    return body;
  }
  drawParts(body, parts, true, target);
  if (mark) body.append(span('tomark', mark));
  return body;
}

// shownHere: the To me filter shows only what names the reader.
function shownHere(m) {
  return !toMeOnly || (classify(m) !== 'system' && toMe(m, roster ? roster.handle : ''));
}

function render(toBottom) {
  if (toBottom) pinned = true;
  const frag = document.createDocumentFragment();
  const focused = document.activeElement;
  const inList = !!focused && el.list.contains(focused);
  speakButtons.clear();
  let count = 0;
  const now = Date.now();
  lateShown = 0;
  const single = !!chat.agent;
  receiptFor = receiptsNow();
  receiptNode = null;
  receiptDrawn = '';
  mineRow = null;
  for (const m of sortedMessages(messages)) {
    const kind = classify(m);
    if (kind === 'hidden' || !shownHere(m)) continue;
    count++;
    const row = document.createElement('div');
    row.className = `msg ${kind}${toMe(m, roster ? roster.handle : '') ? ' tome' : ''}`;
    const meta = document.createElement('div');
    meta.className = 'meta';
    // The sender, its instance when it is another one, then the time:
    // "Lever 08:52" for a system line too. The avatar is chat.css's, drawn
    // from data-ini: it repeats the name, so it is no text of its own.
    const from = writer(m, roster);
    const name = span('who', from.name);
    if (kind === 'agent' && m.from) agentHook(name, m.from);
    meta.append(name);
    if (from.instance) meta.append(document.createTextNode(' '), span('inst', from.instance));
    if (kind === 'agent' || kind === 'user' || kind === 'remote') {
      row.className += ` ${kind === 'user' || m.person ? 'cp' : colour(kind === 'remote' ? instanceOf(m) : '')}`;
      row.setAttribute('data-ini', initials(from.name));
    }
    const at = when(m);
    if (at) meta.append(document.createTextNode(` ${at}`));
    const files = filesOf(m).length ? [fileBlock(m)] : [];
    const text = messageText(m) || !files.length || m.to.length ? [messageBody(m)] : [];
    row.append(meta, ...(kind === 'mine' ? [...files, ...text] : [...text, ...files]));
    if (kind === 'remote') {
      // This instance's own config says whether it counts the person as its
      // operator here (tier). An unverified row is never an operator's,
      // whatever it says. The members panel says what any other message of
      // another instance is worth.
      if (m.person && m.tier === 'operator' && !m.unverified) row.append(span('mark remote', 'this instance counts them as its operator in this room'));
      // Its key is not the one this instance pins for its instance.
      const unverified = unverifiedMark(m);
      if (unverified) row.append(span('mark unverified', unverified));
    }
    if (kind === 'agent' && messageText(m) && readAloudOn()) row.append(speakButton(m));
    const told = !!receiptFor.id && m.id === receiptFor.id;
    if (told) mineRow = row;
    for (const d of deliveryMarks(m, now, single)) {
      if (d.late) lateShown++;
      if (told) continue; // the line under it says so (syncReceipts)
      const mark = document.createElement('div');
      mark.className = d.bad ? 'fail' : 'fail late';
      setText(mark, d.text);
      row.append(mark);
    }
    if (canSendAgain(m)) row.append(sendAgainButton(m));
    frag.append(row);
  }
  syncReceipts();
  dotsShown = dotsWanted();
  dotsNode = dotsShown ? dotsRow() : null;
  if (dotsNode) frag.append(dotsNode);
  el.list.replaceChildren(frag);
  // A file's button is the same one, moved: it keeps the focus.
  if (inList && focused.isConnected) focused.focus({ preventScroll: true });
  if (filesOpen) drawFiles();
  syncHidden();
  showNotice(count ? '' : toMeOnly ? 'No message here names you.' : el.hiddennote.hidden ? 'No messages yet.' : '');
  stickToEnd();
}

// syncHidden shows the hidden-history line once the page holds everything
// it will be given, and the server's first message is not among it.
function syncHidden() {
  const first = sortedMessages(messages)[0];
  const gap = loaded && !olderMore && (first ? first.seq > 1 : emptyMore);
  // A room with other instances takes no line of Lever's: the page says
  // where its history starts. Elsewhere the line that says who cleared it
  // is the first message, and is note enough.
  const starts = chat && chat.room.shared && chat.room.starts;
  const cleared = first && classify(first) === 'system' && / cleared the history$/.test(first.text);
  shown(el.hiddennote, starts && loaded && !olderMore ? `History starts ${when({ time: starts })}.` : gap && !cleared ? hiddenNote(roster ? roster.tier : '') : '');
}

function span(className, text) {
  const s = document.createElement('span');
  s.className = className;
  setText(s, text);
  return s;
}

// agentHook marks node as naming agent (data-agent, a hook). An operator's
// opens the agent's info (agentpanel.js), so it is a control a keyboard
// reaches too: Enter or Space opens it (agentpanel.js listens).
function agentHook(node, agent) {
  node.setAttribute('data-agent', agent);
  if (!framed && roster && roster.tier === 'operator') {
    node.setAttribute('role', 'button');
    node.setAttribute('tabindex', '0');
  }
}

// The avatars' colours: one for each instance, this one's agents first
// (chat.css .c0 to .c5). A colour only repeats what the instance's name says.
const COLOURS = 6;
function colour(instance) {
  if (!instance) return 'c0';
  const own = roster && roster.agents.length ? 1 : 0;
  const ids = [...new Set(rooms.flatMap((r) => r.members).filter((m) => m.kind === 'remote').map((m) => m.instance))].sort();
  return `c${own + (Math.max(0, ids.indexOf(instance)) % (COLOURS - own))}`;
}

// instanceOf is the instance id of a remote message's agent: the open
// room's member of that name and instance name, or its name when none is.
function instanceOf(m) {
  const far = chat && chat.room.members.find((x) => x.kind === 'remote' && x.name === m.from && x.instanceName === m.instance);
  return far ? far.instance : m.instance;
}

// avatar draws a member's, or a group room's "#". The dot is an agent's
// state, a fixed word as its class.
function avatar(m) {
  if (!m) return hide(span('avatar hash', '#'));
  const a = hide(span(`avatar ${m.kind === 'user' ? 'cp' : colour(m.kind === 'remote' ? m.instance : '')}`, initials(m.kind === 'user' ? m.handle || m.tier : m.name)));
  // Working is told apart from idle here too, for one the login may see.
  const p = presence(m, activityOf(m));
  if (p === QUESTION) a.append(span('mdot st-question', ''));
  else if (p === REFUSED) a.append(span('mdot st-refused', ''));
  else if (m.kind === 'agent') a.append(span(`mdot st-${p === 'working' ? p : m.state}`, ''));
  else if (p) a.append(span(`mdot st-${p}`, ''));
  return a;
}

function hide(node) {
  node.setAttribute('aria-hidden', 'true');
  return node;
}

// rowTime is a last message's time in the list: today's clock, else the day.
function rowTime(m) {
  const t = Date.parse(m && typeof m.time === 'string' ? m.time : '');
  if (Number.isNaN(t)) return '';
  const d = new Date(t);
  return d.toDateString() === new Date().toDateString() ? d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : d.toLocaleDateString([], { day: 'numeric', month: 'short' });
}

function roomRow(r) {
  const li = document.createElement('li');
  li.className = r.id === current ? 'current' : '';
  const b = document.createElement('button');
  b.type = 'button';
  if (r.id === current) b.setAttribute('aria-current', 'true');
  const far = pairAgent(r, roster);
  const agents = agentsOf(r);
  const face = r.shape === 'group' ? far : agents[0] || r.members[0] || null;
  const badge = span('badge', badgeText(r.unread));
  if (r.unread) badge.append(span('sr', ' unread'));
  const head = span('rhead', '');
  head.append(span('title', roomTitle(r, roster)), span('rtime', rowTime(r.last)));
  // The other instance: of the agent in a chat with it alone, else the name
  // the server or the hub gives the room (the other side's word, as text).
  const label = far ? pairPlace(r, roster) : r.label;
  if (label) head.append(span('rlabel', label));
  // A change the chat server has not taken, or refused; a retired room.
  const state = roomStateMark(r);
  if (state) head.append(span(`rstate${r.pending && !r.failed ? ' pending' : ''}`, state));
  // An agent that waits for an answer says so in place of the last message.
  const word = face && isDirect(r, roster) ? presence(face, activityOf(face)) : '';
  const asks = word === QUESTION || word === REFUSED;
  b.append(avatar(face), head, asks ? span(word === REFUSED ? 'preview refused' : 'preview asks', word) : span('preview', preview(r, roster)), badge);
  // The dot's state, for a screen reader.
  if (!asks && face && face.kind === 'agent') b.append(span('sr', ` (${chipText(face)})`));
  else if (!asks && face && face.state) b.append(span('sr', ` (${face.state})`));
  if (r.unread) b.className = 'unread';
  b.addEventListener('click', () => {
    openWant = null; // the person's choice wins over a room still to be listed
    openRoom(r.id);
    setView('chat');
    typeHere();
  });
  li.append(b);
  return li;
}

// renderRooms: the group rooms the login is in, its chats with one agent
// (Direct), then (an operator's) the rooms it reads but is not in.
function renderRooms() {
  const mine = rooms.filter((r) => r.canPost);
  const lists = [
    [el.rooms, el.roomsTitle, mine.filter((r) => !isDirect(r, roster))],
    [el.direct, el.directTitle, mine.filter((r) => isDirect(r, roster))],
    [el.others, el.othersTitle, rooms.filter((r) => !r.canPost)],
  ];
  for (const [list, title, rs] of lists) {
    list.replaceChildren(...rs.map(roomRow));
    list.hidden = title.hidden = !rs.length;
  }
  if (!rooms.length) showListNote('You are in no room yet.');
  syncMembers();
}

// ---- the members of a group room -----------------------------------------
// A column on the right of a wide screen (open unless closed there before),
// a sheet over the chat below 1100px (closed until asked for). One <dialog>
// serves both: only the sheet is modal.
const widest = window.matchMedia('(min-width: 1100px)');

function syncMembers() {
  const r = chat && chat.room.shape === 'group' && !pairAgent(chat.room, roster) ? chat.room : null;
  el.showmembers.hidden = !r;
  setText(el.membercount, r ? String(r.members.length) : '');
  el.showmembers.setAttribute('aria-label', r ? `Members, ${r.members.length}` : 'Members');
  if (!r) sheetOpen = false;
  const want = !r ? '' : widest.matches ? (sideOpen && fileMode !== 'side' ? 'side' : '') : sheetOpen ? 'sheet' : '';
  if (r) renderMembers(r);
  if (want !== panelMode) {
    panelMode = want;
    if (el.memberpanel.open) el.memberpanel.close();
    // open, not show(): the column must not take the focus.
    if (want === 'side') el.memberpanel.open = true;
    if (want === 'sheet') el.memberpanel.showModal();
  }
  expanded(el.showmembers, panelMode !== '');
}

function toggleMembers(open) {
  if (widest.matches) {
    sideOpen = open;
    keep(MEMBERS_KEY, open ? '1' : '0');
  } else {
    sheetOpen = open;
  }
  syncMembers();
  emitRoom();
}

const memberKey = (m) => `${m.kind} ${m.instance || ''} ${m.name || m.login || m.handle || m.tier}`;

// renderMembers lists the room's members: this instance's agents, each other
// instance's under its name, then the people. It is built again only when
// something it shows changed, so a list read does not take the focus.
function renderMembers(r) {
  const act = (a) => (agentRow(a.name) || {}).activity || '';
  const shows = (m) => (m.kind === 'agent' ? [chipText({ ...m, activity: act(m) }), (agentRow(m.name) || {}).access] : m.kind === 'remote' ? presenceText(m, Date.now()) : '');
  const drawn = JSON.stringify([memberOpen, roomTitle(r, roster), roster.tier, roster.peers, r.members.map((m) => [m, shows(m)]), rooms.map((x) => [x.id, x.canPost])]);
  if (drawn === membersDrawn) return;
  membersDrawn = drawn;
  const had = document.activeElement && el.members.contains(document.activeElement) ? document.activeElement.getAttribute('data-key') : null;
  setText(el.membersTitle, `Members of ${roomTitle(r, roster)}`);
  const groups = new Map();
  const group = (key, title, m) => {
    if (!groups.has(key)) groups.set(key, { title, members: [] });
    groups.get(key).members.push(m);
  };
  const far = r.members.filter((m) => m.kind === 'remote');
  for (const m of r.members) if (m.kind === 'agent') group('', far.length ? 'This instance' : 'Agents', m);
  for (const m of far) group(m.instance, m.instanceName || 'another instance', m);
  for (const m of r.members) if (m.kind === 'user') group('people', 'People', m);
  el.membernote.hidden = !far.length;
  const items = [];
  for (const g of groups.values()) {
    const head = document.createElement('li');
    head.className = 'mgroup';
    const h = document.createElement('h3');
    setText(h, g.title);
    head.append(h);
    const page = g.members.map((m) => peerPage(m, roster)).find(Boolean);
    if (page) {
      const a = outLink('Open page', page, ` of ${g.title}`);
      a.setAttribute('data-key', `page ${g.title}`);
      head.append(a);
    }
    items.push(head);
    for (const m of g.members) items.push(memberItem(m, act(m)));
  }
  el.members.replaceChildren(...items);
  if (!had) return;
  // The same control, else its member's row.
  const all = items.flatMap((li) => [...li.children].flatMap((n) => [n, ...n.children])).filter((n) => n.getAttribute('data-key'));
  const to = all.find((n) => n.getAttribute('data-key') === had) || all.find((n) => had.startsWith(`${n.getAttribute('data-key')} `)) || el.memberclose;
  to.focus();
}

// outLink is a link to another instance's page, of a message link's kind:
// its href is only "#", the address is data-ext, and a click opens the
// "leaves Lever" dialog, whose Open goes to a new tab with no opener and no
// referrer. The page never calls that instance.
function outLink(text, address, more) {
  const a = document.createElement('a');
  a.className = 'extlink peerlink';
  a.setAttribute('href', '#');
  a.setAttribute('data-ext', address);
  setText(a, text);
  if (more) a.append(span('sr', more));
  return a;
}

// memberItem is one member: a button that shows what can be done with it,
// or a plain row when nothing can.
function memberItem(m, activity) {
  const li = document.createElement('li');
  li.className = 'member';
  const acts = memberActs(m);
  const key = memberKey(m);
  const row = document.createElement(acts.length ? 'button' : 'div');
  row.setAttribute('data-key', key);
  const text = span('mname', memberName(m, roster));
  if (m.kind === 'remote') setText(text, m.name);
  const state = m.kind === 'agent' ? chipText({ ...m, activity }) : m.unverified ? 'unverified' : m.kind === 'remote' ? presenceText(m, Date.now()) : '';
  row.className = state ? 'mrow' : 'mrow one';
  row.append(avatar(m), text, span('mstate', state));
  li.append(row);
  if (acts.length) {
    const open = memberOpen === key;
    row.type = 'button';
    expanded(row, open);
    row.addEventListener('click', () => {
      memberOpen = open ? '' : key;
      syncMembers();
    });
    if (open) {
      const box = span('macts', '');
      for (const n of acts) n.setAttribute('data-key', `${key} ${n.textContent}`);
      box.append(...acts);
      li.append(box);
    }
  }
  return li;
}

// memberActs: Chat (the login's own room with that agent alone), Terminal
// and Details. An agent of another instance has its terminal, and its chat
// when there is no such room here, on its own instance's page: for an
// operator, when this instance pins that one with an address (peerLink).
function memberActs(m) {
  if (m.kind === 'user') return [];
  const button = (text, f) => {
    const b = document.createElement('button');
    b.type = 'button';
    setText(b, text);
    if (f) b.addEventListener('click', f);
    return b;
  };
  const go = (id, tab) => () => {
    openWant = null;
    openRoom(id);
    setView(tab);
    if (typeHere()) return;
    // The pressed button went with the member list.
    const to = tabsFor() ? (view === 'chat' ? el.tabchat : el.tabterm) : el.back.offsetParent !== null ? el.back : el.text;
    to.focus();
  };
  const out = [];
  const watchHere = () => button('Watch here', () => {
    if (!widest.matches) toggleMembers(false); // the sheet would cover it
    farMember = m;
    setView('terminal');
    el.tabterm.focus();
  });
  if (framed) return !onlyOne && m.kind === 'remote' && peerFrame(m, roster, 'terminal') ? [watchHere()] : [];
  if (m.kind === 'agent') {
    const two = rooms.find((x) => twoAgent(x) === m.name);
    if (two) out.push(button('Chat', go(two.id, 'chat')));
    const row = agentRow(m.name);
    if (!row || row.access !== 'message' || roster.tier !== 'operator') return out;
    if (two) out.push(button('Terminal', go(two.id, 'terminal')));
    const about = button('Details');
    about.setAttribute('data-agent', m.name);
    out.push(about);
    return out;
  }
  const two = rooms.find((x) => {
    const p = pairAgent(x, roster);
    return x.canPost && p && p.name === m.name && p.instance === m.instance;
  });
  if (two) out.push(button('Chat', go(two.id, 'chat')));
  const p = peerLink(m, roster);
  if (p && p.note) out.push(span('peernote', p.note));
  if (p && p.chat) {
    if (!two) out.push(outLink(`Open on ${p.label}`, p.chat));
    if (!two && peerFrame(m, roster, 'terminal')) out.push(watchHere());
    out.push(outLink('Terminal', p.terminal, ` of ${m.name} on ${p.label}`));
  }
  return out;
}

// ---- the tabs of a chat with one agent -------------------------------------

// tabsFor: Chat and Terminal, for an operator. The terminal of an agent here
// is the live panel over the whole chat (agentpanel.js); another instance's
// is on its own page (#termaway). A framed chat has only that one, and only
// where it shows in place: this instance's own may not be framed by another
// site. The frame of one chat has none: its site shows the terminal itself.
function tabsFor() {
  if (onlyOne || !chat || !roster || roster.tier !== 'operator') return '';
  if (framed) return peerFrame(awayMember(), roster, 'terminal') ? 'away' : '';
  const a = agentRow(chat.agent);
  if (a) return a.access === 'message' ? 'here' : '';
  return awayMember() ? 'away' : '';
}

// awayMember is the agent of another instance the Terminal tab is of: the
// one watched while it is in the room, else the one of a chat with it alone.
function awayMember() {
  const m = farMember && chat.room.members.find((x) => x.kind === 'remote' && x.name === farMember.name && x.instance === farMember.instance);
  return m || pairAgent(chat.room, roster);
}

// hubOrigins is what a terminal that stays empty in a framed chat may need.
const hubOrigins = (at) => `${at}'s remote.hub_origins must also list the site around this chat.`;

// sideTerminal is the web terminal a wide screen shows beside the open chat:
// {name, at, url, note, open}, url '' while there is none to show, or null
// where there is no such terminal.
function sideTerminal() {
  const where = tabsFor();
  if (where === 'here' && roster.terminal) {
    const a = agentRow(chat.agent);
    const on = a.state === 'running' || a.state === 'unknown';
    return { name: a.name, at: '', url: on ? under(`/lever/own/terminal/${a.name}`) : '', note: on ? '' : `${a.name} is ${chipText(a)}. Its terminal shows here when it runs.`, open: '' };
  }
  const m = where === 'away' ? pairAgent(chat.room, roster) : null;
  const url = m ? peerFrame(m, roster, 'terminal') : '';
  if (!url) return null;
  const p = peerLink(m, roster);
  return { name: m.name, at: p.label, url, note: framed ? `Empty? ${hubOrigins(p.label)}` : '', open: p.terminal };
}

// syncAsk shows an operator the bar over the message box while an agent of
// the room waits for an answer, unless its terminal is open beside it. Only
// a chat with one agent has a terminal to open here.
function syncAsk(beside) {
  const asking = chat && roster && roster.tier === 'operator' && !(beside && tabsFor()) ? askingIn(chat.room, activityOf) : [];
  const was = el.askbar.hidden;
  el.askbar.hidden = !asking.length;
  if (asking.length) {
    const t = askingText(asking);
    // Written only when it changes: it is read out.
    if (el.askbarTitle.textContent !== t.title) setText(el.askbarTitle, t.title);
    if (el.askbarText.textContent !== t.text) setText(el.askbarText, t.text);
    el.askbarOpen.hidden = !tabsFor() && !(framed && askedAt());
  }
  if (was !== el.askbar.hidden) stickToEnd();
}

// openTab opens a page of Lever's in a tab of its own, for a framed chat.
function openTab(href) {
  el.opentab.setAttribute('href', href);
  el.opentab.click();
}

// askedAt is the page of the open chat's terminal, for a framed chat: ''
// for none.
function askedAt() {
  if (chat.agent) return under(`/lever/go/${chat.agent}/terminal`);
  const p = peerLink(awayMember(), roster);
  return (p && p.terminal) || '';
}

function openAsked() {
  if (framed && !tabsFor()) {
    openTab(askedAt());
    return;
  }
  if (widest.matches && sideTerminal()) showSide(true);
  else setView('terminal');
}

function syncSide() {
  const s = view === 'chat' && widest.matches ? sideTerminal() : null;
  const on = !!s && sideTerm && fileMode !== 'side';
  syncAsk(on);
  el.showterm.hidden = !s;
  expanded(el.showterm, on);
  setText(el.showtermLabel, on ? 'Hide terminal' : 'Show terminal');
  el.termstrip.hidden = !s || on || fileMode === 'side';
  // The live output's column may have changed the width since.
  if (on && el.termside.hidden) sideWidth.fit();
  el.termside.hidden = !on;
  const url = on ? s.url : '';
  const title = s ? `${s.name}'s terminal${s.at ? ` on ${s.at}` : ''}` : '';
  if (url !== sideUrl) {
    sideUrl = url;
    clearTimeout(sideTimer);
    showFrame(el.sideterm, '', '');
    if (url) sideTimer = setTimeout(() => showFrame(el.sideterm, url, title), SIDE_WAIT_MS);
  }
  if (!on) return;
  setText(el.termsideTitle, s.at ? `${s.name} on ${s.at}` : s.name);
  shown(el.termsideNote, s.note);
  // The page cannot tell whether that instance's frame loaded, so the link
  // is always there.
  el.termsideOpen.hidden = !s.open;
  setText(el.termsideOpen, `Open on ${s.at}`);
  if (s.open) el.termsideOpen.setAttribute('data-ext', s.open);
  else el.termsideOpen.removeAttribute('data-ext');
}

function showSide(on) {
  if (on) closeFile(false);
  sideTerm = on;
  keep(SIDE_KEY, on ? '1' : '0');
  syncSide();
}

function setView(v) {
  const was = view;
  view = tabsFor() && v === 'terminal' ? 'terminal' : 'chat';
  if (view === 'chat') farMember = null;
  syncView();
  if (was === view) return;
  if (view === 'terminal') {
    closeFile(false);
    stopReading();
    cancelDictation();
    closeSettings(false);
  }
  emitRoom();
  if (view === 'chat') {
    stickToEnd();
    void markRead(chat);
  }
}

function syncView() {
  syncTabs();
  syncSide();
}

function syncTabs() {
  const where = tabsFor();
  if (!where) {
    view = 'chat';
    farMember = null;
  }
  const term = view === 'terminal';
  el.tabs.hidden = !where;
  for (const [tab, on] of [[el.tabchat, !term], [el.tabterm, term]]) {
    tab.setAttribute('aria-selected', on ? 'true' : 'false');
    tab.setAttribute('tabindex', on ? '0' : '-1');
  }
  for (const [name, on] of [['tabbed', !!where], ['termview', term]]) {
    if (on) document.body.classList.add(name);
    else document.body.classList.remove(name);
  }
  // While there are tabs, what they show are their panels (the live panel
  // names itself: agentpanel.js).
  if (where) {
    el.scroll.setAttribute('role', 'tabpanel');
    el.scroll.setAttribute('aria-labelledby', 'tabchat');
    el.tabterm.setAttribute('aria-controls', where === 'away' ? 'termaway' : 'live');
  } else {
    el.scroll.removeAttribute('role');
    el.scroll.removeAttribute('aria-labelledby');
  }
  // Messages that came behind the terminal are not marked read.
  const news = term && chat ? badgeText(chat.room.unread) : '';
  el.tabnew.replaceChildren(...(news ? [span('', news), span('sr', ' unread')] : []));
  el.termaway.hidden = !(term && where === 'away');
  const m = where === 'away' ? awayMember() : null;
  const page = m ? peerFrame(m, roster, 'terminal') : '';
  // A frame out of sight would keep its session.
  if (el.termaway.hidden || !page) {
    showFrame(el.farterm, '', '');
    showFrame(el.farpanel, '', '');
  }
  if (!m) return;
  const p = peerLink(m, roster);
  const at = p && p.chat ? p.label : m.instanceName || 'another instance';
  setText(el.termawayTitle, `${m.name}'s terminal is on ${at}`);
  el.farframes.hidden = !page;
  el.fardetails.hidden = !page;
  el.farhelp.hidden = !page;
  el.farhelp.setAttribute('aria-expanded', farHelp ? 'true' : 'false');
  el.termawayNote.hidden = !!page && !farHelp;
  if (page) el.termaway.classList.add('framed');
  else el.termaway.classList.remove('framed');
  if (page) {
    setText(el.termawayTitle, `${m.name} on ${at}`);
    el.fardetails.setAttribute('aria-pressed', farDetails ? 'true' : 'false');
    el.farpanel.hidden = !farDetails;
    if (term) {
      showFrame(el.farterm, page, `${m.name}'s terminal on ${at}`);
      showFrame(el.farpanel, farDetails ? peerFrame(m, roster, 'panel') : '', `${m.name}'s details on ${at}`);
    }
  }
  // In another site's frame, that site must be listed there as well.
  const listed = framed ? ` ${hubOrigins(at)}` : '';
  setText(el.termawayNote, page ? `Open it on ${at}'s own page: you sign in there.${listed}` : p && p.chat ? `It opens on ${at}'s own page, in a new tab. You may have to sign in there.` : (p && p.note) || '');
  el.termawayOpen.hidden = !(p && p.chat);
  if (p && p.chat) el.termawayOpen.setAttribute('data-ext', p.terminal);
  else el.termawayOpen.removeAttribute('data-ext');
}

function syncWho() {
  if (!roster) return;
  const me = roster.handle || roster.login;
  setText(el.whoami, `${me} · ${roster.tier}`);
  // A central server reads every room: the page says where chat is kept.
  shown(el.chathost, roster.chatServer ? `Chat is kept on ${roster.chatServer}` : '');
  const note = roster.tier === 'contact'
    ? `You are ${roster.handle || 'a contact'} (contact). You see the rooms you are in, and only their agents can hear you.` : '';
  shown(el.contactnote, note);
  el.newmenu.hidden = !!framed || roster.tier !== 'operator';
  // The same in the room view, which a phone shows without the list.
  shown(el.contactroom, note);
}

// clearChatStorage removes every lever-chat-* key of this tab.
function clearChatStorage() {
  try {
    const keys = [];
    for (let i = 0; i < sessionStorage.length; i++) keys.push(sessionStorage.key(i));
    for (const k of keys) if (typeof k === 'string' && k.startsWith('lever-chat-')) sessionStorage.removeItem(k);
  } catch {
    // storage is off: nothing is kept to clear
  }
}

// claimStorage clears every lever-chat-* key of this tab when they belong
// to another login, and records this one.
function claimStorage() {
  if (!roster) return;
  const prev = stored(LOGIN_KEY);
  if (prev !== null && prev !== roster.login) {
    clearChatStorage();
    for (const job of outbox.values()) clearTimeout(job.timer);
    outbox.clear();
    box.clear();
  }
  if (prev !== roster.login) store(LOGIN_KEY, roster.login);
}

let acted = false;

// Until the user acts the page marks nothing read: a link from another site
// can open it (even in a window it closes) and pick the room with #room=.
// A tap on a lever notification, relayed by the worker, counts.
function hasActed() {
  return acted || Boolean(navigator.userActivation && navigator.userActivation.hasBeenActive);
}

function onAct() {
  if (acted) return;
  acted = true;
  if (chat) void markRead(chat);
}
for (const type of ['pointerdown', 'keydown', 'touchstart']) document.addEventListener(type, onAct, { capture: true, passive: true });

// Only a member has a read mark: an operator reading a room it is not in
// moves nobody's.
async function markRead(c) {
  // Behind the Terminal tab a message is not seen.
  if (document.visibilityState !== 'visible' || !hasActed() || !c.room.canPost || view !== 'chat') return;
  const newest = sortedMessages(messages).pop();
  if (!newest || lastMarked.get(c.id) === newest.id) return;
  lastMarked.set(c.id, newest.id);
  const res = await postJSON(`${roomPath(c.id)}/read`, { id: newest.id });
  if (res.ok) {
    listSoon();
    return;
  }
  // A fault may pass: a later read tries again. A refusal will not.
  if (unclear(res) && lastMarked.get(c.id) === newest.id) lastMarked.delete(c.id);
}

// The open room's record too, when the room was opened again (a new chat
// object) while c's send ran.
function setUnsent(c, v) {
  c.unsent = v;
  if (chat && chat.id === c.id) chat.unsent = v;
  store(unsentKey(c.id), v ? JSON.stringify(v) : null);
}

const dropUnsent = (c) => setUnsent(c, null);

// The broker finds a repeat by key and stores it once; the record keeps
// its key for UNSENT_MS.
function loadUnsent(c) {
  try {
    const v = JSON.parse(stored(unsentKey(c.id)) || 'null');
    if (!v || typeof v.text !== 'string' || typeof v.key !== 'string' || !v.key || !Number.isFinite(v.at)) {
      store(unsentKey(c.id), null);
      return;
    }
    c.unsent = { text: v.text, files: sentFiles(v.files), key: v.key, at: v.at, asked: Number.isFinite(v.asked) ? v.asked : v.at, ...(v.held === 'retry' || v.held === 'failed' ? { held: v.held } : {}) };
    liveUnsent(c);
  } catch {
    store(unsentKey(c.id), null); // not a record
  }
}

// sentFiles reads a record's files: {id, name, size} each.
const sentFiles = (v) => (Array.isArray(v) ? v : []).filter((f) => f && typeof f.id === 'string' && f.id && typeof f.name === 'string')
  .map(({ id, name, size }) => ({ id, name, size: Number.isInteger(size) ? size : 0 }));

// liveUnsent is c's unsent record, ended first when it is past UNSENT_MS
// (HELD_MS for a held one), or dated ahead of the clock.
function liveUnsent(c) {
  const u = c.unsent;
  if (u && (Date.now() - u.at > (u.held ? HELD_MS : UNSENT_MS) || u.at - Date.now() > UNSENT_MS)) dropUnsent(c);
  return c.unsent;
}

// seenUnsent ends c's record when items hold the login's own message with
// its text and files, stored after the record was written.
function seenUnsent(c, items) {
  const u = c.unsent;
  if (!u) return;
  const names = (l) => JSON.stringify(l.map((f) => f.name));
  const seen = items.some((m) => classify(m) === 'mine' && m.text === u.text && names(filesOf(m)) === names(u.files || []) && Date.parse(m.time) > u.at);
  if (!seen) return;
  // A send under way is settled by its own answer. One given up on ends
  // here and is not posted: the text may have come from another tab or device,
  // under another key.
  const job = outbox.get(c.id);
  if (job && job.phase !== 'failed') return;
  dropUnsent(c);
  outbox.delete(c.id);
  box.sent(c.id, u.files || []);
  if (!job) return;
  if (!job.apart) setBox(c, leftover(boxText(c), job.text));
  syncSend();
  syncConn();
}

const refreshSoon = makeCoalescer(() => void refresh(), REFRESH_GAP_MS);
const listSoon = makeCoalescer(() => void reloadList(), REFRESH_GAP_MS);

// Every live signal ends in refresh: the page never trusts an event's
// payload, only the room's history. One read at a time, a signal during a
// read asking for one more, so answers apply in order. There is no
// after=: each read is the newest page.
async function refresh() {
  const c = chat;
  if (!c) return;
  if (reading) {
    readAgain = true;
    return;
  }
  reading = true;
  try {
    const res = await api(roomHistoryPath(c.id, 0, PAGE));
    if (chat === c) {
      applyHistory(res);
      if (res.ok) {
        seenUnsent(c, historyItems(res.body));
        void markRead(c);
      }
    } else {
      readAgain = true; // the open room still needs its read
    }
  } finally {
    reading = false;
    if (readAgain) {
      readAgain = false;
      refreshSoon();
    }
  }
}

function applyHistory(res) {
  if (!res.ok) {
    if (!loaded) showNotice(`Cannot read the room: ${errorText(res.status, res.body)}`);
    return;
  }
  const items = historyItems(res.body);
  const more = pageMore(res.body);
  // A newest page that starts after everything held, with more before it,
  // may leave a hole: restart from it.
  const restart = !loaded || pageRestarts(items, messages, more);
  if (restart) {
    messages.clear();
    generation++;
    olderMore = more && items.length > 0;
    emptyMore = more && !items.length;
    el.older.hidden = !olderMore;
  }
  const first = !loaded;
  // New agent replies, for auto read-aloud: never the first page, never a
  // restart, which may be a page of history the room had not shown.
  const fresh = restart ? [] : sortedMessages(new Map(items.filter((m) => !messages.has(m.id) &&
    classify(m) === 'agent').map((m) => [m.id, m])));
  loaded = true;
  // A pending message that has grown late needs its note though nothing
  // in the answer changed.
  const merged = mergeMessages(messages, items);
  // An answer from before a clear may come after the list that says so.
  const dropped = dropBefore(messages, chat.room.starts);
  if (merged || dropped || restart || lateCount() !== lateShown) render(first);
  void readNotes(items);
  queueReplies(chat, fresh);
}

// dropCleared takes the messages of a cleared history off the page, and
// drops an earlier page still on its way.
function dropCleared() {
  if (!chat || !loaded || !dropBefore(messages, chat.room.starts)) return;
  generation++;
  olderMore = false;
  emptyMore = false;
  el.older.hidden = true;
  render(true);
  refreshSoon();
}

// lateCount: the marks that would read "delivery not confirmed" now.
function lateCount() {
  const now = Date.now();
  let n = 0;
  for (const m of messages.values()) n += deliveryMarks(m, now, true).filter((d) => d.late).length;
  return n;
}

// The oldest message held, by the same order the room shows.
function oldestSeq() {
  const first = sortedMessages(messages)[0];
  return first ? first.seq : 0;
}

// readNotes asks for what the hooks add to the newest page of messages,
// when it holds one not asked about, or their notes are due again.
async function readNotes(items) {
  const c = chat;
  if (!c || !c.room.notes || (Date.now() < notesDue && items.every((m) => notesAsked.has(m.id)))) return;
  if (notesFor === c) {
    notesMissed = true;
    return;
  }
  notesFor = c;
  notesMissed = false;
  notesDue = Date.now() + NOTES_AGAIN_MS;
  for (const m of items) notesAsked.add(m.id);
  const got = await askNotes(c, 0);
  if (notesFor !== c) return;
  notesFor = null;
  if (chat !== c) return;
  if (got) notesDue = Date.now() + got.next;
  if (notesMissed) refreshSoon();
}

// readOlderNotes asks for those of an earlier page, and again a few times
// for the messages no answer came for.
async function readOlderNotes(c, before, items, tries) {
  if (chat !== c || !c.room.notes) return;
  const got = await askNotes(c, before);
  const open = items.some((m) => messageText(m) && classify(m) !== 'system' && !notes.has(m.id));
  if (open && tries > 1) setTimeout(() => void readOlderNotes(c, before, items, tries - 1), got ? got.next : NOTES_AGAIN_MS);
}

// askNotes takes the notes of the page before a sequence number into the
// open room c.
async function askNotes(c, before) {
  const res = await api(notesPath(c.id, before, PAGE));
  const got = res.ok ? notesAnswer(res.body) : null;
  if (got && chat === c && mergeNotes(notes, got.notes)) render(false);
  return got;
}

async function loadOlder() {
  const c = chat;
  const before = oldestSeq();
  if (!c || !olderMore || !before) return;
  el.older.disabled = true;
  const asked = generation;
  const res = await api(roomHistoryPath(c.id, before, PAGE));
  el.older.disabled = false;
  // The list restarted meanwhile, or another room opened: this page
  // belongs to the old one.
  if (asked !== generation || chat !== c) return;
  if (!res.ok) {
    showError(`Cannot load earlier messages: ${errorText(res.status, res.body)}`);
    return;
  }
  const items = historyItems(res.body);
  // An empty page has nothing to page on from: what is older is hidden.
  olderMore = pageMore(res.body) && items.length > 0;
  el.older.hidden = !olderMore;
  const height = el.scroll.scrollHeight;
  // Earlier messages go on top, under the reader's eye: the view stays. A
  // log that fitted was at its end and stays there; a scroll fires no event
  // when scrollTop does not change, so pinned is measured here.
  pinned = false;
  mergeMessages(messages, items);
  render(false);
  el.scroll.scrollTop += el.scroll.scrollHeight - height;
  pinned = nearBottom();
  void readOlderNotes(c, before, items, 4);
}

// readList reads the agent list and the room list together: {roster, rooms,
// seq}, or {error, status, seq} when either cannot be read.
async function readList() {
  const seq = ++listSeq;
  const [a, r] = await Promise.all([api('/lever/api/agents'), api('/lever/api/rooms')]);
  const l = a.ok ? agentList(a.body) : null;
  if (!l) return { error: errorText(a.status, a.body), status: a.status, seq, ...lostBy(a) };
  const rs = r.ok ? roomList(r.body) : null;
  if (!rs) return { error: errorText(r.status, r.body), status: r.status, seq, ...lostBy(r) };
  return { roster: framed ? inFrame(l) : l, rooms: rs, seq };
}

const lostBy = (res) => ({ conn: connectionState(res), retryAfter: res.retryAfter });

// An answer older than the one shown is dropped.
function applyLists(l) {
  if (l.seq < appliedSeq) return;
  appliedSeq = l.seq;
  if (!l.degraded) {
    showListNote('');
    linkBack();
  }
  roster = l.roster;
  rooms = l.rooms;
  claimStorage();
  // Every list read counts, the open room's or not.
  const busy = thinking && agentRow(thinking.agent);
  if (busy) noteActivity(busy);
  syncWho();
  // The agent list first: the other scripts read the room against it.
  emitAgents();
  if (openWant && (++openWant.reads > OPEN_WANT_READS || Date.now() - openWant.at > OPEN_WANT_MS)) openWant = null;
  // The one chat of a framed page is picked again at each read: a room that
  // someone else joined since is no longer it.
  if (onlyOne && (!chat || (chatWith(rooms, framed.instance, framed.agent, roster) || { id: '' }).id !== current)) {
    closeChat();
    return;
  }
  if (current) {
    const r = roomById(current);
    if (!r) {
      closeChat();
      return;
    }
    if (chat) {
      const was = chat.room;
      chat.room = r;
      // A room that lets the login post now, or no longer, is opened again.
      if (was.canPost !== r.canPost || chat.write !== mayWrite() || twoAgent(r, roster) !== chat.agent) {
        openRoom(r.id);
        return;
      }
    }
  }
  renderRooms();
  syncAttach();
  if (chat) applyView();
  dropCleared();
  emitRoom();
  // A room a lever:open-room named before the list held it.
  const id = wantedRoom(openWant);
  if (id) {
    openWant = null;
    openRoom(id);
    // It opens late: a field the person went to meanwhile keeps the focus.
    if (!/^(?:INPUT|TEXTAREA|SELECT)$/.test((document.activeElement || {}).tagName || '')) typeHere(false);
  }
}

// Every state goes unknown, so the composer of a room of two stays off until
// a read succeeds.
function degrade(failed) {
  if (!roster) return;
  showListNote(link && link.state === 'waiting' ? 'Reconnecting…' : `The room list cannot be read: ${failed.error}. Trying again.`);
  const unknown = (m) => (m.kind === 'agent' ? { ...m, state: 'unknown' } : m);
  applyLists({
    degraded: true,
    seq: failed.seq,
    roster: { ...roster, agents: roster.agents.map((a) => ({ ...a, state: 'unknown', ...(a.access === 'message' ? { activity: '' } : {}) })) },
    rooms: rooms.map((r) => ({ ...r, members: r.members.map(unknown) })),
  });
}

// One read at a time, like refresh.
async function reloadList() {
  if (listing) {
    listAgain = true;
    return;
  }
  listing = true;
  const began = Date.now();
  try {
    const l = await readList();
    if (l.error) {
      linkFailed(l, began);
      degrade(l);
    } else {
      showListNote('');
      applyLists(l);
    }
  } finally {
    listing = false;
    if (listAgain) {
      listAgain = false;
      listSoon();
    }
  }
}

// applyView: what the open room's header and composer offer now.
function applyView() {
  const c = chat;
  if (!c) return;
  const r = c.room;
  syncDots();
  syncReceipts();
  shown(el.nowline, c.agent ? '' : workingLine(r, activityOf));
  const a = twoView(c);
  let v = { input: r.canPost, note: '', ask: false, wake: false };
  if (c.agent) {
    v = inputView(a, !!managerRoom(), roster && roster.tier);
    showState(chipText(a), v.input);
    if (a && a.activity === 'question') el.state.className = 'state asks';
    if (a && a.activity === 'refused') el.state.className = 'state refused';
  } else if (r.shape === 'direct' || r.shape === 'agents') {
    // A room of two the login reads but is not in: its agents' states.
    const ag = agentsOf(r);
    showState(ag.map((m) => `${m.name} ${chipText(m)}`).join(' · '), ag.every((m) => m.state === 'running'));
  } else {
    showState('', true);
  }
  if (!mayWrite()) v = { ...v, input: false, note: '', ask: false, wake: false };
  el.framedread.hidden = mayWrite() || !r.canPost;
  // While the page reconnects its states are unknown: a box that took a
  // message goes on taking text.
  if (link && r.canPost && mayWrite() && (!c.view || c.view.input)) v = { ...v, input: true, note: '' };
  c.view = v;
  // A room renamed since it opened shows its new name.
  const title = roomTitle(r, roster);
  if (el.room.textContent !== title) {
    document.title = fullTitle(r);
    setText(el.room, title);
  }
  const many = r.shape === 'group';
  const far = pairAgent(r, roster);
  const place = far ? far.instanceName || 'another instance' : '';
  if (far && presence(far, '') === QUESTION) el.memberline.classList.add('asks');
  else el.memberline.classList.remove('asks');
  if (far && presence(far, '') === REFUSED) el.memberline.classList.add('refused');
  else el.memberline.classList.remove('refused');
  shown(el.memberline, far ? [place, presence(far, '')].filter(Boolean).join(' · ') : many ? stateSummary(r, activityOf) || memberLine(r, roster) : '');
  syncAvatar(r);
  // A change the chat server has not taken, or refused, or a retired room:
  // said under the title. A refused or retired room needs no "you are not
  // in this room" line: the note says why nobody posts.
  shown(el.roomnote, roomStateNote(r, roster ? roster.tier : ''));
  el.readonly.hidden = r.canPost || !!r.failed || r.source === 'retired';
  el.showme.hidden = !many || !(roster && roster.handle);
  if (el.showme.hidden && toMeOnly) setFilter(false);
  el.about.hidden = tabsFor() !== 'here';
  if (el.about.hidden) el.about.removeAttribute('data-agent');
  else el.about.setAttribute('data-agent', c.agent);
  syncMore();
  syncView();
  // An operator is told when a contact reads what it types here.
  const mark = roster && roster.tier === 'operator' ? contactMark(r) : '';
  shown(el.contactmark, mark);
  shown(el.composemark, r.canPost ? mark : '');
  el.text.placeholder = placeholder(r, roster);
  syncToHint();
  el.text.disabled = !v.input;
  syncSend();
  showNote(waking.has(c.agent) ? `waking ${c.agent}…` : v.note || c.sent || '');
  el.ask.hidden = !v.ask;
  setText(el.ask, v.ask ? `Ask the manager to start ${c.agent}` : '');
  if (!v.input) closeComplete();
}

// The header's avatar: the agent of a chat with one, none in a group room.
function syncAvatar(r) {
  const m = r && (r.shape === 'group' ? pairAgent(r, roster) : agentsOf(r)[0]);
  el.avatar.hidden = !m;
  el.avatar.className = `avatar ${m ? colour(m.kind === 'remote' ? m.instance : '') : ''}`;
  setText(el.avatar, m ? initials(m.name) : '');
}

function syncToHint() {
  // On a phone the header alone names a chat's one agent (chat.css).
  document.body.classList.toggle('onlytwo', !!chat && isDirect(chat.room, roster));
  setText(el.tohint, chat && chat.room.canPost ? toHint(chat.room, roster, el.text.value) : '');
}

function syncSend() {
  const why = chat ? box.block(chat.id) : '';
  // Only refused files, and no text: nothing would go.
  const nothing = !!chat && box.any(chat.id) && !box.ready(chat.id).length && !el.text.value.trim();
  el.send.disabled = busy(chat) || !!why || nothing || !chat || !chat.view || !chat.view.input;
  // Written only when it changes: a screen reader reads it out.
  if (el.upload.textContent !== why) shown(el.upload, why);
  if (chat) box.sync(chat.id);
  syncAttach();
}

const canAttach = () => !!(roster && roster.files && roster.files.uploads && chat && chat.view && chat.view.input);

function syncAttach() {
  const on = !!(roster && roster.files && chat);
  el.attach.hidden = !on || !roster.files.uploads;
  el.files.hidden = !on;
  el.attach.disabled = !canAttach();
  if (!on && filesOpen) closeFiles();
  syncMic();
  syncReadVoice();
}

// The To me filter: messages whose to names the reader.
function setFilter(on) {
  toMeOnly = on;
  el.roombar.hidden = !on;
  el.showme.setAttribute('aria-pressed', on ? 'true' : 'false');
  if (chat && loaded) render(!on);
}

// The handle completer: the room's handles that start with what follows an
// "@" before the cursor, as a list under the message box.
function syncComplete() {
  const c = chat;
  const at = c && c.room.canPost && !el.text.disabled ? completeAt(el.text.value, el.text.selectionEnd) : null;
  const items = at ? completions(at.prefix.includes('@') ? fullHandles(c.room) : roomHandles(c.room, roster), at.prefix) : [];
  if (!items.length) {
    closeComplete();
    return;
  }
  const keep = completing ? items.indexOf(completing.items[completing.index]) : -1;
  completing = { at, items, index: Math.max(0, keep) };
  renderComplete();
}

// The message box is the completer's combobox (chat.html: role, aria-
// controls); the list's options are picked by a press on the option.
function renderComplete() {
  el.complete.hidden = false;
  el.complete.replaceChildren(...completing.items.map((h, i) => {
    const li = document.createElement('li');
    li.id = `complete-${i}`;
    li.setAttribute('role', 'option');
    li.setAttribute('aria-selected', i === completing.index ? 'true' : 'false');
    li.className = i === completing.index ? 'current' : '';
    setText(li, `@${h}`);
    // The message box keeps its focus and cursor: its blur closes the list.
    li.addEventListener('mousedown', (ev) => ev.preventDefault());
    li.addEventListener('click', () => pickComplete(i));
    tapComplete(li, h);
    return li;
  }));
  el.text.setAttribute('aria-expanded', 'true');
  el.text.setAttribute('aria-activedescendant', `complete-${completing.index}`);
}

// tapComplete picks handle at the end of a tap. A phone may take the focus
// from the message box before the tap's click, and the closed list then gets
// none; preventDefault keeps the focus and stops that click. A finger that
// moved is a swipe, and picks nothing.
const TAP_PX = 10;
function tapComplete(li, handle) {
  let from = null;
  li.addEventListener('touchstart', (ev) => {
    const t = ev.touches.length === 1 ? ev.touches[0] : null;
    from = t && { x: t.clientX, y: t.clientY };
  }, { passive: true });
  li.addEventListener('touchmove', (ev) => {
    const t = ev.touches[0];
    if (from && Math.hypot(t.clientX - from.x, t.clientY - from.y) > TAP_PX) from = null;
  }, { passive: true });
  li.addEventListener('touchcancel', () => {
    from = null;
  });
  li.addEventListener('touchend', (ev) => {
    if (!from) return;
    from = null;
    ev.preventDefault();
    const i = completing ? completing.items.indexOf(handle) : -1;
    if (i >= 0) pickComplete(i);
  });
}

function closeComplete() {
  completing = null;
  el.complete.hidden = true;
  el.complete.replaceChildren();
  el.text.setAttribute('aria-expanded', 'false');
  el.text.removeAttribute('aria-activedescendant');
}

function pickComplete(i) {
  if (!completing) return;
  // The cursor may have moved since (a click, an arrow): pick only where
  // the name being typed still is.
  const at = completeAt(el.text.value, el.text.selectionEnd);
  if (!at || at.start !== completing.at.start) {
    syncComplete();
    return;
  }
  const { value, cursor } = pickCompletion(el.text.value, el.text.selectionEnd, completing.at, completing.items[i]);
  el.text.value = value;
  try {
    el.text.setSelectionRange(cursor, cursor);
  } catch {
    // no selection to set: the text is in all the same
  }
  closeComplete();
  saveDraft();
  grow();
  el.text.focus();
}

// completeKey handles a key in the message box while the completer shows;
// true when it was the completer's.
function completeKey(ev) {
  if (!completing || ev.isComposing || ev.keyCode === 229) return false;
  const n = completing.items.length;
  if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
    completing.index = (completing.index + (ev.key === 'ArrowDown' ? 1 : n - 1)) % n;
    renderComplete();
  } else if ((ev.key === 'Enter' && !ev.shiftKey) || ev.key === 'Tab') {
    pickComplete(completing.index);
  } else if (ev.key === 'Escape') {
    closeComplete();
  } else {
    return false;
  }
  ev.preventDefault();
  return true;
}

// Dictation (remote.voice): the clip is resampled to 16 kHz mono WAV and
// posted to lever; its text goes into the message box for review, or with
// the device's auto-send option on is sent at once through send().
let recording = null; // {recorder, stream, chunks, started, max, agent, chat, autoSend, timer, discard, done}
let transcribing = false;

const micSupported = () => !!(navigator.mediaDevices && typeof navigator.mediaDevices.getUserMedia === 'function') &&
  typeof window.MediaRecorder === 'function' && typeof window.OfflineAudioContext === 'function';

function showVoice(text) {
  setText(el.voice, text);
  el.voice.hidden = !text;
}

// The mic stays shown while recording: it is the stop control.
function syncMic() {
  el.mic.hidden = !recording && !micOffered();
  el.mic.disabled = transcribing || (!recording && (!chat || !chat.view || !chat.view.input));
  const auto = autoSendOn();
  el.mic.className = `${recording ? 'recording' : ''}${auto ? ' autosend' : ''}`.trim();
  const name = auto ? 'Dictate and send: tap to record, tap again to stop and send' : 'Dictate: tap to record, tap again to stop';
  el.mic.setAttribute('aria-label', name);
  el.mic.title = name;
  setText(el.mic, recording ? '■' : '🎤');
}

function stopTracks(stream) {
  for (const t of stream && typeof stream.getTracks === 'function' ? stream.getTracks() : []) t.stop();
}

let micStarting = false; // a getUserMedia prompt is up

async function toggleMic() {
  if (recording) {
    stopDictation();
    return;
  }
  const c = chat;
  const cfg = roster && roster.voice;
  if (!c || !cfg || transcribing || micStarting || !micSupported()) return;
  // The speaker would be recorded.
  stopReading();
  showError('');
  let stream;
  // One permission prompt at a time.
  micStarting = true;
  try {
    stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true } });
  } catch {
    showError('The microphone is not available: allow it for this page in the browser\'s settings.');
    return;
  } finally {
    micStarting = false;
  }
  // A reply that began while the prompt was up would be recorded.
  stopReading();
  // The page or the chat went away while the prompt was up: nothing to
  // record for.
  if (chat !== c || view !== 'chat' || recording || document.visibilityState === 'hidden') {
    stopTracks(stream);
    return;
  }
  let recorder;
  try {
    recorder = new window.MediaRecorder(stream);
  } catch {
    stopTracks(stream);
    showError('This browser cannot record here.');
    return;
  }
  const r = { recorder, stream, chunks: [], started: Date.now(), max: cfg.maxSeconds, room: c.id, chat: c, autoSend: autoSendOn(), timer: 0, discard: false, done: false };
  recorder.addEventListener('dataavailable', (ev) => {
    if (ev.data && ev.data.size) r.chunks.push(ev.data);
  });
  recorder.addEventListener('stop', () => void finishDictation(r));
  try {
    // No timeslice: one chunk at the stop. Safari writes fragmented MP4
    // when asked for chunks, which its own decoder may not take whole.
    recorder.start();
  } catch {
    stopTracks(stream);
    showError('This browser cannot record here.');
    return;
  }
  recording = r;
  r.timer = setInterval(() => tickDictation(r), 500);
  tickDictation(r);
  syncMic();
}

function tickDictation(r) {
  if (recording !== r) return;
  const s = (Date.now() - r.started) / 1000;
  showVoice(`Recording ${clockText(s)} of ${clockText(r.max)}. Tap ■ to stop.`);
  if (s >= r.max) stopDictation();
}

// finishDictation runs on the recorder's stop event and releases the mic.
function stopDictation() {
  const r = recording;
  if (!r) return;
  recording = null;
  clearInterval(r.timer);
  showVoice('');
  try {
    if (r.recorder.state === 'inactive') void finishDictation(r);
    else r.recorder.stop();
  } catch {
    void finishDictation(r);
  }
  syncMic();
}

function cancelDictation() {
  if (recording) recording.discard = true;
  stopDictation();
}

// The microphone must not go on listening while the page is hidden, where
// the tick that stops it at the limit is throttled. The clip is not sent.
function dropHiddenDictation() {
  if (!recording) return;
  cancelDictation();
  showError('Dictation stopped because the page was hidden; nothing was sent.');
}

async function finishDictation(r) {
  if (r.done) return;
  r.done = true;
  stopTracks(r.stream);
  if (r.discard) return;
  transcribing = true;
  showVoice('Transcribing…');
  syncMic();
  try {
    const clip = new Blob(r.chunks, { type: r.recorder.mimeType || '' });
    const wav = await toWAV(await clip.arrayBuffer(), r.max);
    if (!wav) {
      showError('Nothing was recorded.');
      return;
    }
    const res = await api('/lever/api/voice/transcribe', {
      method: 'POST',
      // The proxy refuses a clip without X-Lever-Voice, as an upload without
      // X-Lever-Upload: no other site can send it.
      headers: { Accept: 'application/json', 'Content-Type': 'audio/wav', 'X-Lever-Voice': '1' },
      body: wav,
    }, voiceRequestMs(r.max));
    const text = res.ok ? transcriptOf(res.body) : null;
    if (text === null) {
      showError(`Not transcribed: ${voiceErrorText(res.status, res.body)}`);
      return;
    }
    if (!text) {
      showError('Nothing was heard in the recording.');
      return;
    }
    if (r.autoSend && autoSendOn() && chat === r.chat) {
      sendTranscript(text);
      return;
    }
    placeTranscript(r.room, text);
  } catch {
    showError('The recording could not be read in this browser.');
  } finally {
    transcribing = false;
    showVoice('');
    syncMic();
  }
}

// null for a clip too short to hold a word.
async function toWAV(buf, max) {
  const decoder = new window.OfflineAudioContext(1, 1, VOICE_RATE);
  const audio = await decoder.decodeAudioData(buf);
  const length = Math.min(resampledLength(audio.length, audio.sampleRate), max * VOICE_RATE);
  if (length < VOICE_MIN_SAMPLES) return null;
  const mix = new window.OfflineAudioContext(1, length, VOICE_RATE);
  const source = mix.createBufferSource();
  source.buffer = audio;
  source.connect(mix.destination);
  source.start();
  const out = await mix.startRendering();
  return encodeWAV(out.getChannelData(0));
}

// Auto-send: the transcript goes after what is in the box, and the whole box
// is sent through send(), as a tap on Send would. finishDictation calls it
// only while the chat the recording started in is the one shown, as the same
// chat object: a chat left and opened again is a new one. A transcript never
// goes to another room.
function sendTranscript(text) {
  const v = el.text.value.trimEnd();
  el.text.value = insertText(v, v.length, v.length, text).value;
  saveDraft();
  grow();
  if (busy(chat)) {
    showError('The dictation is in the message box: press Send when the message before it has gone.');
    return;
  }
  // An earlier attempt that was not stored keeps its key only for the same
  // text: sent with the dictation added, it would be a second message.
  if (liveUnsent(chat)) {
    showError('The dictation is in the message box, after a message that was not stored: look at the conversation, then press Send.');
    return;
  }
  if (box.block(chat.id)) {
    showError('The dictation is in the message box; it was not sent, as a file is not uploaded.');
    return;
  }
  if (!chat.view || !chat.view.input) {
    showError('The dictation is in the message box; it was not sent, as the chat cannot take a message now.');
    return;
  }
  send();
}

function placeTranscript(room, text) {
  if (chat && chat.id === room) {
    const { value, cursor } = insertText(el.text.value, el.text.selectionStart, el.text.selectionEnd, text);
    el.text.value = value;
    try {
      el.text.setSelectionRange(cursor, cursor);
    } catch {
      // no selection to set: the text is in all the same
    }
    saveDraft();
    grow();
    el.text.focus();
    return;
  }
  const draft = stored(draftKey(room)) || '';
  store(draftKey(room), insertText(draft, draft.length, draft.length, text).value);
}

// Read-aloud: server voices (lever-tool-tts on the operator's host) or, as
// fallback, the browser's on-device voices only (localService), so the text
// never goes to a speech service. The voice is kept per device and kind.
const READ_VOICE_KEY = 'lever-read-voice';
const SERVER_VOICE_KEY = 'lever-read-server-voice';
const SPEAK_PATH = '/lever/api/voice/speak';
// SPEAK_MS bounds one part: the tool gives a run 2 minutes, and the proxy
// may queue it behind two others.
const SPEAK_MS = 7 * 60000;
let speaking = null; // {id, button, stop}: the message being read
let audioCtx = null; // one per page, made and resumed on a tap
const speakButtons = new Map(); // message id → its speaker in the list shown
const replyQueue = []; // new agent replies waiting to be read aloud by themselves
let audioUnlocked = false; // a tap has let this page play sound
let hintShown = false; // the tap-to-enable hint has been shown once

const speechOn = () => !!(window.speechSynthesis && typeof window.SpeechSynthesisUtterance === 'function');
const serverSpeech = () => (roster && roster.readAloud && roster.speech) || null;
const readAloudOn = () => !!(roster && roster.readAloud) && (speechOn() || !!serverSpeech());
// Voice is for rooms of two: the open room is one the login is in with an
// agent.
const twoOpen = () => !!(chat && chat.agent);

// A voice choice lasts on the device (localStorage), unlike per-tab drafts.
function kept(key) {
  try {
    return localStorage.getItem(key) || '';
  } catch {
    return ''; // storage is off
  }
}

function keep(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch {
    // storage is off: the choice lasts for this page load
  }
}

const savedReadVoice = () => kept(READ_VOICE_KEY);

function speechLang() {
  return (document.documentElement && document.documentElement.lang) || navigator.language || '';
}

function speakButton(m) {
  const b = document.createElement('button');
  b.type = 'button';
  b.className = 'speak';
  b.title = 'Read aloud';
  const on = !!speaking && speaking.id === m.id;
  if (on) speaking.button = b;
  setText(b, on ? '⏹' : '🔊');
  speakButtons.set(m.id, b);
  b.addEventListener('click', () => {
    // A tap on any speaker ends the replies queued to be read by themselves.
    replyQueue.length = 0;
    speak(m, b);
  });
  return b;
}

function stopReading() {
  replyQueue.length = 0;
  stopSpeaking();
}

function stopSpeaking() {
  const s = speaking;
  speaking = null;
  if (s && s.button) setText(s.button, '🔊');
  if (s && s.stop) s.stop();
  if (s && speechOn()) window.speechSynthesis.cancel();
}

function finished(s) {
  if (speaking !== s) return;
  speaking = null;
  setText(s.button, '🔊');
  // A microtask, so a server voice that falls back to the device voice has
  // taken speaking again before the next reply would start.
  if (replyQueue.length) void Promise.resolve().then(readNextReply);
}

// Device options (localStorage, per login, like the push opt-in): on a
// shared device one login's choice never sends or speaks for another.
const autoSendKey = () => `lever-auto-send:${roster ? roster.login : ''}`;
const autoReadKey = () => `lever-auto-read:${roster ? roster.login : ''}`;
const micOffered = () => !!(roster && roster.voice && twoOpen() && micSupported());
// Storage off: the choice lasts for this page load.
const optionMemo = new Map();
function option(key) {
  const v = kept(key);
  return v === '1' || v === '0' ? v === '1' : optionMemo.get(key) === true;
}
function setOption(key, on) {
  optionMemo.set(key, on);
  keep(key, on ? '1' : '0');
}
const autoSendOn = () => micOffered() && option(autoSendKey());
const autoReadOn = () => twoOpen() && readAloudOn() && option(autoReadKey());

// Only replies the open chat's history read brought after the first one
// (refresh, never loadOlder or a restart) reach here.
// The microphone may be open: anything played now could be recorded and,
// with auto-send, sent as the login's own words.
const micBusy = () => !!recording || micStarting || transcribing;

// At most REPLY_QUEUE replies wait, the newest: an agent that floods the chat
// cannot keep the device (and the login's server-voice allowance) busy for
// longer than that without a tap.
const REPLY_QUEUE = 3;
function queueReplies(c, fresh) {
  if (!fresh.length || chat !== c || !autoReadOn() || micBusy() || document.visibilityState !== 'visible') return;
  replyQueue.push(...fresh);
  replyQueue.splice(0, Math.max(0, replyQueue.length - REPLY_QUEUE));
  if (!audioUnlocked) {
    if (!hintShown) {
      hintShown = true;
      el.readhint.hidden = false;
    }
    return;
  }
  readNextReply();
}

function readNextReply() {
  while (!speaking && replyQueue.length && audioUnlocked && !micBusy()) {
    const m = replyQueue.shift();
    const b = speakButtons.get(m.id);
    if (b && chat && messages.has(m.id)) speak(m, b);
  }
}

// Browsers play sound only after a tap. The first tap on the page, with the
// auto-read option on, wakes both read-aloud paths: Web Audio is resumed, and
// an empty utterance is spoken, which iOS needs before it speaks one later.
// A tap on the agent list counts too: it runs before the chat it opens.
function unlockAudio() {
  if (audioUnlocked || !readAloudOn() || !option(autoReadKey())) return;
  audioUnlocked = true;
  el.readhint.hidden = true;
  if (serverSpeech()) {
    const ctx = audioContext();
    if (ctx && typeof ctx.resume === 'function') void ctx.resume().catch(() => {});
  }
  if (speechOn() && !speaking) {
    try {
      window.speechSynthesis.speak(new window.SpeechSynthesisUtterance(''));
    } catch {
      // the device voice stays locked; the server voice may still play
    }
  }
  readNextReply();
}
for (const type of ['click', 'keydown', 'touchend']) document.addEventListener(type, unlockAudio, { capture: true, passive: true });

function speak(m, button) {
  const again = !!speaking && speaking.id === m.id;
  stopSpeaking();
  if (again) return;
  const text = speechText(messageText(m));
  if (!text) return;
  const sv = serverSpeech();
  if (sv && chat && audioContext()) {
    speakServer(m, button, text, sv, m.from);
    return;
  }
  speakDevice(m, button, text);
}

function speakDevice(m, button, text) {
  if (!speechOn()) {
    showError('This device has no on-device voice to read with.');
    return;
  }
  const v = pickVoice(window.speechSynthesis.getVoices(), savedReadVoice(), speechLang());
  if (!v) {
    showError('This device has no on-device voice to read with.');
    return;
  }
  const u = new window.SpeechSynthesisUtterance(text);
  u.voice = v;
  u.lang = v.lang;
  const s = { id: m.id, button };
  u.addEventListener('end', () => finished(s));
  u.addEventListener('error', () => finished(s));
  speaking = s;
  setText(button, '⏹');
  window.speechSynthesis.speak(u);
}

function audioContext() {
  if (audioCtx) return audioCtx;
  const AC = window.AudioContext || window.webkitAudioContext;
  if (typeof AC !== 'function') return null;
  try {
    audioCtx = new AC();
  } catch {
    audioCtx = null;
  }
  return audioCtx;
}

// Never throws.
async function speakPart(s, agent, id, text, voice) {
  const limit = new AbortController();
  s.aborts.add(limit);
  const timer = setTimeout(() => limit.abort(), SPEAK_MS);
  try {
    const res = await fetch(under(SPEAK_PATH), {
      method: 'POST',
      credentials: 'same-origin',
      redirect: 'manual',
      signal: limit.signal,
      // The proxy refuses a request without X-Lever-Voice: a custom header
      // needs a CORS preflight across origins.
      headers: { Accept: 'audio/wav, application/json', 'Content-Type': 'application/json', 'X-Lever-Voice': '1' },
      body: JSON.stringify({ agent, id: String(id), text, voice }),
    });
    if (res.ok && (res.headers.get('Content-Type') || '').startsWith('audio/wav')) {
      return { ok: true, data: await res.arrayBuffer() };
    }
    const raw = await res.text();
    let body = raw;
    try {
      body = JSON.parse(raw);
    } catch {
      // not JSON: keep the text
    }
    return { ok: false, status: res.status, body };
  } catch {
    return { ok: false, status: 0, body: limit.signal.aborted ? 'no answer in time' : 'cannot reach the server' };
  } finally {
    clearTimeout(timer);
    s.aborts.delete(limit);
  }
}

function playBuffer(ctx, buf, s) {
  return new Promise((resolve) => {
    const src = ctx.createBufferSource();
    src.buffer = buf;
    src.connect(ctx.destination);
    src.addEventListener('ended', () => resolve());
    s.source = src;
    src.start();
  });
}

async function decode(ctx, data) {
  try {
    return await ctx.decodeAudioData(data);
  } catch {
    return null;
  }
}

// One request at a time, as the proxy allows: the next part is asked for
// while one plays. A first-part failure falls back to the device voice.
function speakServer(m, button, text, sv, agent) {
  const ctx = audioContext();
  try {
    // iOS: play even with the ring switch on silent, as a media player
    // does (Safari 16.4 and later).
    if (navigator.audioSession) navigator.audioSession.type = 'playback';
  } catch {
    // not settable here: the browser's default applies
  }
  // Resumed within the tap, so the browser lets it play once the audio
  // arrives.
  if (typeof ctx.resume === 'function') void ctx.resume().catch(() => {});
  const parts = speechParts(text, sv.maxChars);
  if (!parts.length) return;
  const voice = pickServerVoice(sv, kept(SERVER_VOICE_KEY));
  const s = { id: m.id, button, aborts: new Set(), source: null };
  s.stop = () => {
    for (const a of s.aborts) a.abort();
    if (s.source) {
      try {
        s.source.stop();
      } catch {
        // not started, or ended already
      }
    }
  };
  speaking = s;
  setText(button, '⏹');
  void (async () => {
    let next = speakPart(s, agent, m.id, parts[0], voice);
    for (let i = 0; i < parts.length; i++) {
      const got = await next;
      if (speaking !== s) return;
      const buf = got.ok ? await decode(ctx, got.data) : null;
      if (speaking !== s) return;
      if (!buf) {
        finished(s);
        if (i === 0 && speechOn()) {
          speakDevice(m, button, text);
          return;
        }
        showError(`Reading aloud stopped: ${got.ok ? 'the audio could not be played' : speakErrorText(got.status, got.body)}`);
        return;
      }
      next = i + 1 < parts.length ? speakPart(s, agent, m.id, parts[i + 1], voice) : null;
      await playBuffer(ctx, buf, s);
      if (speaking !== s) return;
    }
    finished(s);
  })();
}

// The options are rebuilt only when the voices change.
let readVoices = '';
function syncReadVoice() {
  const sv = readAloudOn() ? serverSpeech() : null;
  let options = [];
  let chosen = '';
  if (sv) {
    options = sv.voices.map((v) => ({ value: v.name, label: v.lang ? `${v.name} (${v.lang})` : v.name }));
    chosen = pickServerVoice(sv, kept(SERVER_VOICE_KEY));
  } else if (readAloudOn()) {
    const voices = localVoices(window.speechSynthesis.getVoices());
    options = voices.map((v) => ({ value: v.voiceURI, label: `${oneLine(v.name, 60)} (${oneLine(v.lang, 20)})` }));
    const v = pickVoice(voices, savedReadVoice(), speechLang());
    chosen = v ? v.voiceURI : '';
  }
  el.readvoicerow.hidden = !twoOpen() || options.length < 2;
  syncSettings();
  const key = `${sv ? 'server' : 'device'}\n${options.map((o) => o.value).join('\n')}`;
  if (el.readvoicerow.hidden || key === readVoices) return;
  readVoices = key;
  el.readvoice.replaceChildren(...options.map((o) => {
    const opt = document.createElement('option');
    opt.value = o.value;
    setText(opt, o.label);
    return opt;
  }));
  el.readvoice.value = chosen;
}

function saveReadVoice(value) {
  keep(serverSpeech() ? SERVER_VOICE_KEY : READ_VOICE_KEY, value);
}

// An icon button shows its panel's state with aria-expanded, not a label.
function expanded(button, open) {
  button.setAttribute('aria-expanded', open ? 'true' : 'false');
}

// The settings button shows while any of its options applies to this chat.
function syncSettings() {
  el.autosendrow.hidden = !micOffered();
  el.autoreadrow.hidden = !(twoOpen() && readAloudOn());
  el.autosend.checked = option(autoSendKey());
  el.autoread.checked = option(autoReadKey());
  el.settings.hidden = el.readvoicerow.hidden && el.autosendrow.hidden && el.autoreadrow.hidden;
  syncMore();
  if (!el.settings.hidden) return;
  // Focus inside a panel that goes would fall to the page's body.
  const inside = !!document.activeElement && el.settingspanel.contains(document.activeElement);
  closeSettings(false);
  if (inside) el.back.focus();
}

function openSettings() {
  el.settingspanel.hidden = false;
  expanded(el.settings, true);
  const first = [[el.readvoicerow, el.readvoice], [el.autosendrow, el.autosend], [el.autoreadrow, el.autoread]].find(([row]) => !row.hidden);
  if (first) first[1].focus();
}

function closeSettings(refocus) {
  if (el.settingspanel.hidden) return;
  el.settingspanel.hidden = true;
  expanded(el.settings, false);
  if (refocus) inView(el.settings).focus();
}

// The More menu: on a phone (chat.css) the chat's actions are not in the top
// bar but in a menu that More opens. The same buttons serve both layouts;
// only chat.css moves them. More shows while any action does.
const actions = () => [el.showme, el.files, el.settings, el.about];

function syncMore() {
  el.more.hidden = actions().every((b) => b.hidden);
  if (!el.more.hidden) return;
  // Focus on a row that goes would fall to the page's body.
  const inside = !!document.activeElement && el.tools.contains(document.activeElement);
  closeMenu(false);
  if (inside) el.back.focus();
}

// One overlay at a time: the menu replaces an open settings panel.
function openMenu() {
  closeSettings(false);
  menuOpen = true;
  el.tools.classList.add('open');
  expanded(el.more, true);
  const first = actions().find((b) => !b.hidden);
  if (first) first.focus();
}

function closeMenu(refocus) {
  if (!menuOpen) return;
  menuOpen = false;
  el.tools.classList.remove('open');
  expanded(el.more, false);
  if (refocus) el.more.focus();
}

// An action in a shut menu cannot take focus (it is not displayed): More,
// which shows it, takes it instead.
function inView(button) {
  return !menuOpen && !el.more.hidden && button.offsetParent === null ? el.more : button;
}

function closeFiles() {
  filesOpen = false;
  filesDrawn = '';
  el.filespanel.hidden = true;
  expanded(el.files, false);
  el.filelist.replaceChildren();
}

// drawFiles lists the files of the messages loaded here, the newest first.
function drawFiles() {
  const withFiles = sortedMessages(messages).filter((m) => classify(m) !== 'hidden' && filesOf(m).length).reverse();
  const count = withFiles.length;
  shown(el.filesnote, olderMore ? `${count ? 'Files' : 'No files'} in the messages loaded here. Earlier messages may hold more.` : count ? '' : 'No files yet.');
  const drawn = JSON.stringify(withFiles.map((m) => [m.id, filesOf(m), m.previewsOff]));
  if (drawn === filesDrawn) return;
  filesDrawn = drawn;
  const room = chat.id;
  el.filelist.replaceChildren(...withFiles.flatMap((m) => filesOf(m).map((f) => {
    const li = document.createElement('li');
    li.append(span('meta', `${fromName(m, roster)} · ${when(m)}`), card(room, m, f));
    return li;
  })));
}

function card(room, m, f) {
  return fileCard(room, m, f, {
    icon: el.fileget.children[0],
    none: noFileText(m, f, roster && roster.files),
    show: f.open ? (from) => viewFile(room, m, f, from) : null,
    save: m.previewsOff && canReachOut(f) ? (from) => warnFile(room, m, f, from) : null,
  });
}

// fileBlock is a message's files: pictures shown, others as cards.
function fileBlock(m) {
  const drawn = JSON.stringify([filesOf(m), m.previewsOff, filesOf(m).map((f) => noFileText(m, f, roster && roster.files))]);
  const held = blocks.get(m.id);
  if (held && held.drawn === drawn) return held.node;
  const node = document.createElement('div');
  node.className = 'mfiles';
  const room = chat.id;
  for (const f of filesOf(m)) {
    if (f.kind !== 'image' || !f.open) {
      node.append(card(room, m, f));
      continue;
    }
    const b = document.createElement('button');
    b.type = 'button';
    b.className = 'shot';
    b.setAttribute('aria-label', `Open picture ${f.name}`);
    const img = picture(room, m, f, true);
    // Gone or unreadable: the card still names it.
    img.addEventListener('error', () => b.replaceWith(card(room, m, f)));
    b.append(img);
    b.addEventListener('click', () => viewFile(room, m, f, b));
    node.append(b);
  }
  if (m.previewsOff) node.append(span('filesoff', PREVIEWS_OFF));
  blocks.set(m.id, { drawn, node });
  return node;
}

// viewFile shows file f of message m over the page, or beside the chat on a
// wide screen; from is the button that opened it.
function viewFile(room, m, f, from) {
  if (framed) {
    openTab(under(filePagePath(room, m, f.n)));
    return;
  }
  openFile = { from };
  setText(el.filename, f.name);
  const sub = (more) => setText(el.filesub, [fromName(m, roster), more, sizeText(f.size), when(m)].filter(Boolean).join(' · '));
  sub('');
  el.filetab.setAttribute('href', under(filePagePath(room, m, f.n)));
  downloadLink(el.fileget, room, m, f);
  void showFile(el.filebody, { room, m, f, roster, links: true, rows: sub, ready: () => el.fileclose.focus() });
  syncFile();
  el.fileclose.focus();
}

// syncFile puts the open file where the screen has room for it. One <dialog>
// serves both, as for the members: only the one over the page is modal.
function syncFile() {
  const want = !openFile ? '' : widest.matches ? 'side' : 'sheet';
  if (want === fileMode) return;
  fileMode = want;
  if (el.fileview.open) el.fileview.close();
  syncMembers();
  syncSide();
  if (want === 'side') {
    el.fileview.open = true;
    fileWidth.fit();
  }
  if (want === 'sheet') el.fileview.showModal();
  emitRoom();
}

function closeFile(refocus) {
  if (!openFile) return;
  const { from } = openFile;
  openFile = null;
  el.filebody.replaceChildren();
  syncFile();
  if (refocus) (from.isConnected ? from : inView(el.files)).focus();
}

// warnFile asks before the download of a file whose preview is off and that
// can reach the web: no policy of lever's goes with it.
function warnFile(room, m, f, from) {
  setText(el.warntext, PAGE_WARNING);
  downloadLink(el.warnget, room, m, f);
  warnFrom = from;
  el.filewarn.showModal();
  el.warncancel.focus();
  return true;
}

function resetHistory() {
  stopReading();
  speakButtons.clear();
  el.readhint.hidden = true;
  messages.clear();
  notes.clear();
  notesAsked.clear();
  notesDue = 0;
  blocks.clear();
  generation++;
  olderMore = false;
  emptyMore = false;
  lateShown = 0;
  loaded = false;
  pinned = true;
  el.older.hidden = true;
  el.hiddennote.hidden = true;
  dotsShown = false;
  dotsNode = null;
  el.list.replaceChildren();
}

// fullTitle is the page's title: another instance's agent with its instance.
function fullTitle(r) {
  const place = pairPlace(r, roster);
  return roomTitle(r, roster) + (place ? ` · ${place}` : '');
}

function openRoom(id) {
  if (hid.d.open) hid.d.close();
  cancelDictation();
  const r = roomById(id);
  if (!r) {
    closeChat();
    return;
  }
  closeMenu(false);
  closeComplete();
  if (current !== r.id) {
    view = 'chat';
    farMember = null;
    sheetOpen = false;
    memberOpen = '';
  }
  current = r.id;
  if (!onlyOne) store(OPEN_KEY, r.id);
  document.body.classList.add('chatting');
  const title = roomTitle(r, roster);
  document.title = fullTitle(r);
  setText(el.room, title);
  // A room of two's title names its agent (a hook: data-agent).
  const dmAgent = r.shape === 'direct' ? (agentsOf(r)[0] || {}).name : '';
  if (dmAgent) el.room.setAttribute('data-agent', dmAgent);
  else el.room.removeAttribute('data-agent');
  const agent = twoAgent(r, roster);
  const a = agentRow(agent || (r.shape === 'direct' ? (agentsOf(r)[0] || {}).name : ''));
  const label = a ? a.label : pairAgent(r, roster) ? '' : r.label;
  setText(el.label, label);
  el.label.hidden = !label;
  resetHistory();
  closeFiles();
  closeFile(false);
  setFilter(false);
  showError('');
  chat = { id: r.id, room: r, agent, unsent: null, view: null, sent: '', write: mayWrite() };
  renderRooms();
  el.form.hidden = !r.canPost || !mayWrite();
  el.readonly.hidden = r.canPost;
  loadUnsent(chat);
  loadDraft();
  box.show(r.id);
  if (chat.unsent) box.restore(r.id, chat.unsent.files || []);
  if (mayWrite()) resumeHeld(chat);
  applyView();
  syncAttach();
  grow();
  showNotice('');
  syncConn();
  emitRoom();
  void refresh();
}

// typeHere puts the cursor in the message box of a chat the person chose, and
// says whether it did. On a touch screen a tap that opens the chat brings the
// keyboard up too; iOS does that only inside the tap's own event. Opened by
// anything but a tap in the page (byTap false), a touch screen is left alone.
function typeHere(byTap = true) {
  if (!byTap && framed) return false; // the other site has the focus
  if (!byTap && !window.matchMedia('(pointer: fine)').matches) return false;
  if (!chat || view !== 'chat' || el.form.hidden || el.text.disabled) return false;
  el.text.focus();
  return true;
}

// openAgentRoom opens the login's room of two with agent name (a
// notification, a /lever/go link).
function openAgentRoom(name) {
  const r = rooms.find((x) => twoAgent(x, roster) === name);
  if (r) openRoom(r.id);
  return !!r;
}


// openOne opens the one chat of a framed page, or says that there is none.
function openOne() {
  const r = chatWith(rooms, framed.instance, framed.agent, roster);
  if (r) openRoom(r.id);
  else showNotice(`There is no chat with ${framed.agent} here yet. It shows when there is one.`);
}

function closeChat() {
  if (hid.d.open) hid.d.close();
  openWant = null;
  cancelDictation();
  closeMenu(false);
  closeComplete();
  current = '';
  chat = null;
  if (!onlyOne) store(OPEN_KEY, null);
  document.body.classList.remove('chatting');
  document.title = 'Chat';
  setText(el.room, 'Chat');
  el.room.removeAttribute('data-agent');
  setText(el.label, '');
  el.label.hidden = true;
  view = 'chat';
  farMember = null;
  memberOpen = '';
  syncView();
  syncMembers();
  syncAvatar(null);
  el.showme.hidden = true;
  el.about.hidden = true;
  showState('', true);
  shown(el.memberline, '');
  shown(el.roomnote, '');
  el.roombar.hidden = true;
  shown(el.contactmark, '');
  shown(el.composemark, '');
  setFilter(false);
  resetHistory();
  closeFiles();
  closeFile(false);
  box.show('');
  showError('');
  showNote('');
  el.readonly.hidden = true;
  el.form.hidden = true;
  el.framedread.hidden = true;
  syncAttach();
  syncConn();
  if (onlyOne) openOne();
  else showNotice('Choose a room from the list.');
  if (roster) renderRooms();
  emitRoom();
}

// An event is only a hint to read again: the proxy sends only this login's.
// update names the room that changed; reload says events may have been
// missed. A stream the browser gave up on is replaced by the poll, which
// also reopens it.
function openStream() {
  if (!roster) return;
  if (stream) stream.close();
  stream = new EventSource(under('/lever/api/events'));
  stream.addEventListener('update', (ev) => {
    let room = '';
    try {
      const d = JSON.parse(ev.data);
      room = d && typeof d.room === 'string' ? d.room : '';
    } catch {
      // not ours to read: the list is read all the same
    }
    listSoon();
    if (room && chat && room === chat.id) refreshSoon();
  });
  // An agent's state changed: only the lists show it. Many agents at work
  // read them no more than once in STATE_MS.
  stream.addEventListener('state', () => {
    if (!stateTimer) {
      stateTimer = setTimeout(() => {
        stateTimer = 0;
        listSoon();
      }, STATE_MS);
    }
  });
  stream.addEventListener('reload', () => {
    listSoon();
    refreshSoon();
  });
  stream.addEventListener('open', () => {
    if (streamFailed) {
      streamFailed = false;
      listSoon();
      refreshSoon();
    }
  });
  stream.addEventListener('error', () => {
    // The browser opens it again by itself. The first fault asks at once
    // whether the server answers at all; the stream alone says no more, as
    // the page goes on by polling.
    if (!streamFailed && !link) setTimeout(() => void (link || reloadList()), SPREAD_MS * (1 + Math.random()));
    streamFailed = true;
  });
}

// syncConn shows how the connection is. The text is written only when it
// changes, so a screen reader hears each state once.
function syncConn() {
  const job = chat && outbox.get(chat.id);
  const held = job && job.phase === 'failed' ? { failed: true, lead: job.lead, text: job.apart ? job.text || job.files.map((f) => f.name).join(', ') : '' } : job && job.trying ? { waiting: true } : null;
  const v = connectionText(held, link ? link.state : '');
  if (el.conn.textContent !== v.text) setText(el.conn, v.text);
  el.retry.hidden = !v.retry;
  // One in the box is discarded by editing it.
  el.discard.hidden = !(job && job.phase === 'failed' && job.apart);
}

// linkFailed: a list read that began at began has no list. Only a server
// that is not reached is tried again here; anything else is left to the poll.
function linkFailed(l, began) {
  if (!l.conn) {
    linkBack();
    return;
  }
  if (link) clearTimeout(link.timer);
  if (l.conn === 'signin') {
    link = { state: 'signin', plan: null, timer: 0 };
  } else if (!link || link.state !== 'failed') {
    const now = Date.now();
    const plan = nextRetry(link && link.plan, began, now, retryAfterMs(l.retryAfter, now));
    link = { state: plan ? 'waiting' : 'failed', plan, timer: 0 };
    if (plan) armLink(plan.at - now);
  }
  syncConn();
}

function armLink(ms) {
  clearTimeout(link.timer);
  // Hidden, it waits: wakeUp asks when the page shows again.
  link.timer = setTimeout(() => {
    if (document.visibilityState === 'visible') void reloadList();
  }, ms);
}

function linkBack() {
  if (!link) return;
  clearTimeout(link.timer);
  link = null;
  syncConn();
  if (!stream || stream.readyState === EventSource.CLOSED) openStream();
  refreshSoon();
  for (const job of outbox.values()) soon(job);
}

// wakeUp: the page shows again, or the network is back. Timers stand still
// while a machine sleeps, so what waits goes now, a little spread out, but
// not before a Retry-After.
function wakeUp() {
  if (link && link.state === 'waiting') armLink(Math.max((link.plan ? link.plan.notBefore : 0) - Date.now(), SPREAD_MS * Math.random()));
  for (const job of outbox.values()) soon(job);
}

function poll() {
  // A page that slept may hold a stream that is dead without a fault.
  const slept = Date.now() - lastPoll > ASLEEP_MS;
  lastPoll = Date.now();
  if (slept) openStream();
  if (document.visibilityState !== 'visible' || (link && link.state === 'waiting')) return;
  void reloadList();
  refreshSoon();
  if (!stream || stream.readyState === EventSource.CLOSED) openStream();
}

function newKey() {
  if (crypto.randomUUID) return crypto.randomUUID();
  const b = crypto.getRandomValues(new Uint8Array(16));
  return [...b].map((x) => x.toString(16).padStart(2, '0')).join('');
}

// whole: the person confirmed "send to the whole room" after the server
// refused a first name that is no member.
function post({ c, text, files, key, whole }) {
  return postJSON(`${roomPath(c.id)}/messages`, { text, key, ...(files.length ? { files: files.map((f) => f.id) } : {}), ...(whole ? { wholeRoom: true } : {}) }, files.length ? POST_FILES_MS : undefined);
}

// unclear: no answer, or a fault in between. The broker may have stored the
// message; a press of Send with the same text and key stores it at most once.
// A 4xx refusal is not unclear.
function unclear(res) {
  return !res.status || res.status >= 500;
}

// sentMessage is the stored message a post's answer carries, the login's
// own, or null.
function sentMessage(res) {
  const b = res && res.body;
  const m = b && typeof b === 'object' ? messageItem(b.message) : null;
  return m && m.mine && m.fromKind === 'user' ? m : null;
}

// 201: stored now. 200: stored before under this key (a repeat). Both carry
// the stored message; a success without one came from something in the
// proxy's place (a front, a cache), so the page cannot count it as stored.
function storedNow(res) {
  return (res.status === 201 || res.status === 200) && !!sentMessage(res);
}

// A success without the message is no refusal: the key stays, as for a fault.
function notRefused(res) {
  return unclear(res) || (res.status >= 200 && res.status < 300);
}

// The body of a success that is not a message is not shown: it is another
// party's page.
function reason(res) {
  return res.status >= 200 && res.status < 300 ? `unexpected answer (HTTP ${res.status})` : sendErrorText(res.status, res.body);
}

function errorWord(res) {
  return res && res.body && typeof res.body === 'object' && typeof res.body.error === 'string' ? res.body.error : '';
}

// sameSend: a, a job or a record, is a send of this text and these files. A
// file uploaded again has another id and is the same file: the message then
// keeps its key, and the server compares the content.
const sameSend = (a, text, files) => {
  const names = (l) => JSON.stringify(l.map((f) => [f.name, f.size]));
  return a.text === text && names(a.files || []) === names(files);
};

// newJob is a send of text and files in room c. The same as the room's unsent
// record goes under its key; reused: an earlier attempt may be stored under it.
// asked is when a person last pressed Send or Retry for it.
function newJob(c, text, files, asked = Date.now()) {
  const old = liveUnsent(c);
  const same = !!old && sameSend(old, text, files);
  return { c, text, files, key: same ? old.key : newKey(), at: same ? old.at : Date.now(), asked, login: roster.login, reused: same,
    whole: false, phase: 'sending', plan: null, trying: false, timer: 0, apart: false, next: null, lead: '' };
}

const keepJob = (job, held) => setUnsent(job.c, { text: job.text, ...(job.files.length ? { files: job.files } : {}), key: job.key, at: job.at, asked: job.asked, ...(held ? { held } : {}) });

// stale: a person asked for this send too long ago (the machine slept, say)
// for it to still go by itself.
const stale = (job) => Date.now() - job.asked > UNSENT_MS;

const isOpen = (c) => !!chat && chat.id === c.id;

// boxText and setBox: room c's message box, or its draft while another room
// is open.
const boxText = (c) => (isOpen(c) ? el.text.value : stored(draftKey(c.id)) || '');
function setBox(c, text) {
  if (boxText(c) === text) return;
  if (!isOpen(c)) {
    store(draftKey(c.id), text);
    return;
  }
  el.text.value = text;
  saveDraft();
  grow();
}

// send sends the open room's box. After a message the page gave up on, the
// same text is that message again; one typed besides it goes after it.
function send(asked = Date.now()) {
  const c = chat;
  const text = el.text.value.trim();
  if (!c || busy(c) || box.block(c.id)) return;
  const files = box.ready(c.id);
  if (!text && !files.length) return;
  const found = hiddenParts(el.text.value); // trim takes some of them
  if (found.count) {
    askHidden(c, el.text.value, found);
    return;
  }
  const length = messageLength(text);
  if (length > MAX_MESSAGE) {
    showError(`The message is ${length} characters; the limit is ${MAX_MESSAGE}.`);
    return;
  }
  openWant = null;
  closeComplete();
  const held = outbox.get(c.id);
  if (held && (held.apart || sameSend(held, text, files))) {
    held.next = sameSend(held, text, files) ? null : text;
    held.asked = asked;
    void run(held, true);
    return;
  }
  const job = newJob(c, text, files, asked);
  outbox.set(c.id, job);
  void run(job, true);
}

// The question before a message with characters that cannot be sent: what
// goes without them, and where they were. Nothing is taken out unasked.
const hid = { d: $('hiddenask'), title: $('hiddentitle'), text: $('hiddentext'), show: $('hiddenshow'), send: $('hiddensend'), cancel: $('hiddencancel'), of: null };

function askHidden(c, text, found) {
  if (!found.clean) {
    showError('The message holds only characters that cannot be seen. Clear the box and write it again.');
    return;
  }
  hid.of = { c, text, found };
  setText(hid.title, `This message has ${found.count} hidden character${found.count === 1 ? '' : 's'}`);
  hid.show.checked = false;
  drawHidden();
  if (!hid.d.open) hid.d.showModal();
  hid.cancel.focus(); // an Enter held down, or hit twice, sends nothing unread
}

function drawHidden() {
  const { found } = hid.of;
  if (!hid.show.checked) {
    setText(hid.text, found.clean);
    return;
  }
  hid.text.replaceChildren(...found.parts.map((p) => span(p === null ? 'hiddenmark' : '', p === null ? 'hidden' : p)));
}

hid.show.addEventListener('change', drawHidden);
hid.cancel.addEventListener('click', () => hid.d.close());
hid.send.addEventListener('click', () => {
  const { c, text, found } = hid.of;
  hid.d.close();
  if (chat !== c || el.text.value !== text) {
    showError('Not sent: the message box changed. Press Send again.');
    return;
  }
  setBox(c, found.clean);
  send();
});
hid.d.addEventListener('close', () => el.text.focus());

// soon runs a waiting job again shortly, but not before a Retry-After.
function soon(job) {
  if (job.phase === 'waiting') arm(job, Math.max(job.plan.notBefore - Date.now(), SPREAD_MS * Math.random()));
}

function arm(job, ms) {
  clearTimeout(job.timer);
  job.timer = setTimeout(() => void run(job, false), ms);
}

// giveUp stops trying: Retry (or Send) sends the message again under its
// key. What was typed besides it stays in the box; the line then quotes it.
function giveUp(job, lead) {
  // Once apart, the box is another message, which may start with the same words.
  setBox(job.c, (job.apart ? boxText(job.c).trim() && boxText(job.c) : leftover(boxText(job.c), job.text)) || job.text);
  job.apart = boxText(job.c).trim() !== job.text;
  Object.assign(job, { phase: 'failed', plan: null, next: null, lead });
  keepJob(job, 'failed');
}

// resumeHeld takes up the send a reload cut off, with its full time again;
// an old one, and one given up on, waits for Retry.
function resumeHeld(c) {
  const u = liveUnsent(c);
  if (!u || !u.held || outbox.has(c.id) || !c.room.canPost) return;
  const job = { ...newJob(c, u.text, u.files || [], Number.isFinite(u.asked) ? u.asked : u.at), trying: true };
  outbox.set(c.id, job);
  if (u.held === 'failed' || stale(job)) {
    job.apart = u.held === 'failed' && boxText(c).trim() !== job.text;
    giveUp(job, u.held === 'failed' ? '' : STALE_NOTE);
    return;
  }
  const now = Date.now();
  job.plan = nextRetry(null, now, now);
  job.phase = 'waiting';
  soon(job);
}

// run makes one attempt at job. byHand: a person asked for it just now, so
// the focus and the log follow it. What it shows, it shows only while the
// room is open. A person sees one of three outcomes: stored (the draft
// clears and the message shows), not stored (the draft stays), or no
// connection, tried again until nextRetry gives up.
async function run(job, byHand) {
  const { c, text } = job;
  clearTimeout(job.timer);
  job.phase = 'sending';
  syncSend();
  if (byHand && isOpen(c)) showError('');
  c.sent = '';
  syncConn();
  const began = Date.now();
  const out = await deliver(job);
  // Another login took the page over: nothing here is its own.
  if (outbox.get(c.id) !== job) return;
  const { res } = out;
  if (out.stale) {
    giveUp(job, STALE_NOTE);
    syncSend();
    syncConn();
    return;
  }
  if (out.lost) {
    const now = Date.now();
    job.trying = true;
    job.plan = nextRetry(job.plan, began, now, retryAfterMs(out.lost.retryAfter, now));
    if (job.plan) {
      job.phase = 'waiting';
      keepJob(job, 'retry');
      arm(job, job.plan.at - now);
    } else {
      giveUp(job, '');
    }
    syncSend();
    syncConn();
    return;
  }
  const say = (t) => {
    if (isOpen(c)) showError(t);
  };
  const done = !out.blocked && !out.declined && storedNow(res);
  outbox.delete(c.id);
  if (!done && !boxText(c).includes(text)) {
    // The box took another text meanwhile: this one is not lost.
    if (!out.blocked && !out.declined && notRefused(res)) {
      outbox.set(c.id, job);
      giveUp(job, `Not stored (${reason(res)}).`);
      syncSend();
      syncConn();
      return;
    }
    setBox(c, `${text}\n${boxText(c)}`.trimEnd());
  }
  if (!done && c.unsent && c.unsent.held) keepJob(job);
  syncSend();
  syncConn();
  if (out.blocked) {
    say(`Not sent: ${out.blocked}`);
  } else if (out.declined) {
    // The whole room was not wanted: nothing was stored, and the key is
    // done with unless an earlier attempt may be stored under it.
    if (!job.reused) dropUnsent(c);
    say('Not sent. Your message is kept: name a member, or send it to the whole room.');
  } else if (done) {
    // Stored. Only this answer clears the draft, and only the text that was
    // sent: text typed while the send was under way stays.
    dropUnsent(c);
    if (!job.apart || boxText(c).trim() === text) setBox(c, leftover(boxText(c), text));
    box.sent(c.id, job.files);
    c.sent = unresolvedNote(res.body);
    if (chat === c) applyView();
    startThinking(c);
    // A sent message shows at once, wherever the room was scrolled to; one
    // sent by itself later leaves the reader where they are.
    if (chat === c && byHand) pinned = true;
    if (chat === c && mergeMessages(messages, [sentMessage(res)])) render(byHand);
    else if (chat === c) {
      syncDots();
      stickToEnd();
    }
    refreshSoon();
  } else if (notRefused(res)) {
    // Not stored as far as the page knows. The draft and its key stay, so
    // a later press with the same text is stored at most once.
    say(`Not stored (${reason(res)}). Your message is kept: press Send to try again.`);
    refreshSoon();
    listSoon();
  } else {
    // Refused: this attempt stored nothing. A key no earlier attempt used is
    // done with; one an earlier unanswered attempt used stays, as that
    // attempt may be stored (a later press under it is stored at most once),
    // unless the broker says the key is taken. The draft stays in the box.
    if (!job.reused || errorWord(res) === 'key-reused') dropUnsent(c);
    if (errorWord(res) === 'no-file') box.lapsed(c.id, job.files);
    say(`Not sent: ${reason(res)}`);
    listSoon();
  }
  if (!isOpen(c)) return;
  if (byHand) el.text.focus();
  // The message typed after a held one, and sent with it.
  if (done && job.next !== null && el.text.value.trim() === job.next) send(job.asked);
}

// deliver returns {res}, {declined} when the person said no to the whole
// room, {blocked} when nothing was posted, {stale} when it is too old to go
// by itself, or {lost} (the answer that says
// so) when the server was not reached.
async function deliver(job) {
  const { c, text } = job;
  if (stale(job)) return TOO_OLD;
  const l = await readList();
  if (l.error) return { blocked: l.error, ...(l.conn === 'lost' ? { lost: l } : {}) };
  applyLists(l);
  if (roster.login !== job.login) return { blocked: 'the page is signed in as another login; reload it.' };
  const r = l.rooms.find((x) => x.id === c.id);
  if (!r || !r.canPost || !mayWrite()) return { blocked: 'you can no longer post in this room.' };
  // The room is no longer the one the page opened (its agent changed):
  // nothing is posted or woken for the old one.
  if (twoAgent(r) !== c.agent) return { blocked: 'the room changed; open it again.' };
  if (c.agent) {
    const a = twoView({ ...c, room: r });
    const view = inputView(a, !!managerRoom(), roster && roster.tier);
    // A host that just woke may not know its agents' states yet.
    if (job.trying && (!a || a.state === 'unknown')) return { lost: { retryAfter: '' } };
    if (!view.input) return { blocked: view.note || `${c.agent} cannot take messages now (${chipText(a)}).` };
    // Only an agent the list holds is woken: the room alone does not say
    // whether it is the manager, which the page never wakes.
    if (view.wake && agentRow(c.agent)) {
      const woken = await wake(job);
      if (woken) return woken;
    }
  }
  // Reading the list and waking the agent wait: the machine may have slept,
  // and another login may have taken the page over.
  if (outbox.get(c.id) !== job || roster.login !== job.login) return { blocked: 'the page is signed in as another login; reload it.' };
  if (stale(job)) return TOO_OLD;
  // The record is written BEFORE the post: a reload while the post is under
  // way restores the draft, and must restore its key with it. A retry keeps
  // the record's age.
  keepJob(job, job.trying ? 'retry' : '');
  let res = await post(job);
  // The text starts with a name that is no member here: the server stored
  // nothing. On yes it goes to every agent of the room, under the same key.
  // The question quotes the server's refusal, never the page's reading.
  if (res.status === 400 && errorWord(res) === 'unknown_mention') {
    // A browser may answer no by itself in another site's frame.
    if (framed) return { blocked: 'it starts with a name that is not in this room. Name a member, or send it from the chat in Lever.' };
    if (!window.confirm(wholeRoomAsk(res.body))) return { declined: true };
    job.whole = true;
    res = await post(job);
  }
  // busy: an earlier attempt at this message, whose answer was lost, still
  // stores its files, or other files are on their way.
  if (connectionState(res) !== 'lost' && errorWord(res) !== 'busy') return { res };
  // It may be stored all the same.
  job.reused = true;
  return { res, lost: res };
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// wake returns null once the agent of the job's room runs, or {blocked}, or
// {lost} too. The unsent record is written first, so a reload keeps the
// text's key.
async function wake(job) {
  const { c } = job;
  const name = c.agent;
  keepJob(job, job.trying ? 'retry' : '');
  waking.add(name);
  showWakeView();
  try {
    const res = await api(`/lever/api/agents/${encodeURIComponent(name)}/wake`, { method: 'POST' });
    const word = res.body && typeof res.body === 'object' ? res.body.error : '';
    // Someone else woke it a moment ago: wait for it the same way.
    if (res.status !== 202 && !(res.status === 409 && word === 'not-asleep')) {
      // An answer with a word is lever's own, whatever its status.
      return { blocked: wakeText(res.status, res.body, name), ...(!word && connectionState(res) === 'lost' ? { lost: res } : {}) };
    }
    let lost = null;
    for (let i = 0; i < WAKE_POLLS; i++) {
      await sleep(WAKE_POLL_MS);
      const l = await readList();
      lost = l.conn === 'lost' ? l : null;
      if (l.error) continue;
      applyLists(l);
      if (!l.rooms.some((x) => x.id === c.id && x.canPost)) return { blocked: 'you can no longer post in this room.' };
      const a = l.roster.agents.find((x) => x.name === name);
      const state = a ? a.state : 'unknown';
      if (state === 'unknown') continue;
      if (state === 'running') return null;
      if (!['suspended', 'stopped', 'starting'].includes(state)) return { blocked: `${name} did not wake (${chipText(a)}).` };
    }
    return { blocked: `${name} did not wake in time. Your message is kept; send it again later.`, ...(lost ? { lost } : {}) };
  } finally {
    waking.delete(name);
    showWakeView();
  }
}

function showWakeView() {
  if (chat) applyView();
}

function grow() {
  syncToHint();
  el.text.style.height = 'auto';
  el.text.style.height = `${el.text.scrollHeight + 2}px`;
}

function saveDraft() {
  if (chat) store(draftKey(chat.id), el.text.value);
}

function loadDraft() {
  el.text.value = stored(draftKey(chat.id)) || '';
}

// canSendAgain: m is the reader's own message that waited too long for an
// agent (expired), in a room the reader still posts in.
function canSendAgain(m) {
  return classify(m) === 'mine' && !!messageText(m) && !!chat && chat.room.canPost && mayWrite() && Object.values(m.states).includes('expired');
}

// sendAgainButton puts the message's text back in the message box, after
// what is there. Nothing is sent: the person presses Send, and it goes as a
// new message.
function sendAgainButton(m) {
  const b = document.createElement('button');
  b.type = 'button';
  b.className = 'again';
  setText(b, 'Send again');
  b.addEventListener('click', () => {
    if (!chat || !chat.room.canPost) return;
    const text = messageText(m);
    const now = el.text.value.trimEnd();
    if (!now.includes(text)) el.text.value = now ? `${now}\n${text}` : text;
    if (filesOf(m).length) showError('Only the text is back in the message box: attach its files again.');
    saveDraft();
    grow();
    el.text.focus();
  });
  return b;
}

// Nothing is sent: the draft is the person's to edit.
function askManager() {
  const mgr = managerRoom();
  if (!chat || !chat.agent || !mgr) return;
  const draft = askDraft(chat.agent);
  openRoom(mgr.id);
  if (!chat) return;
  const now = el.text.value.trimEnd();
  if (!now.includes(draft)) el.text.value = now ? `${now}\n${draft}` : draft;
  saveDraft();
  grow();
  el.text.focus();
}

// Notifications (remote.push). The worker is registered only when the login
// turns them on (iOS and Chrome ask permission only on a click). It has no
// fetch handler, so it never stands between the page and its requests.
// Under a front's path prefix there are none: the policy there names no
// worker.
const PUSH_SCOPE = '/lever/';

// serviceWorker.register is a Trusted Types script-URL sink. The CSP allows
// one policy, lever-sw, whose only output is the literal worker URL;
// anything else throws. A browser without Trusted Types takes the string.
let swPolicy = null;
function swScriptURL() {
  const tt = window.trustedTypes;
  if (!tt || typeof tt.createPolicy !== 'function') return '/lever/sw.js';
  if (!swPolicy) {
    swPolicy = tt.createPolicy('lever-sw', { createScriptURL: (u) => { if (u !== '/lever/sw.js') throw new TypeError('lever-sw: refused'); return u; } });
  }
  return swPolicy.createScriptURL('/lever/sw.js');
}
let push = { available: false, permission: 'default', subscribed: false, busy: false, error: '', key: null };
const pushSupported = () => under('/lever/') === PUSH_SCOPE && !!(navigator && navigator.serviceWorker) && typeof window.PushManager !== 'undefined' && typeof Notification !== 'undefined';

function showPush() {
  const v = pushView(push);
  el.push.hidden = v.hidden;
  el.push.disabled = v.disabled;
  setText(el.push, v.text);
  setText(el.pushnote, v.note);
  el.pushnote.hidden = !v.note;
}

function sendSubscription(sub, method) {
  const j = sub.toJSON();
  const body = method === 'DELETE' ? { endpoint: j.endpoint } : { endpoint: j.endpoint, keys: j.keys };
  return api('/lever/api/push/subscriptions', { method, headers: { Accept: 'application/json', 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
}

async function pushRegistration() {
  try {
    return await navigator.serviceWorker.getRegistration(PUSH_SCOPE);
  } catch {
    return undefined;
  }
}

// One push subscription per worker scope whoever is signed in, so on a
// shared device only the login that opted in here re-sends it at load.
const optInKey = () => `lever-push-optin:${roster ? roster.login : ''}`;

function optedIn() {
  try {
    return localStorage.getItem(optInKey()) === '1';
  } catch {
    return false;
  }
}

function setOptIn(on) {
  try {
    if (on) localStorage.setItem(optInKey(), '1');
    else localStorage.removeItem(optInKey());
  } catch {
    // storage is off: the subscription is then not re-sent at load
  }
}

// A notification tap relayed by lever's own worker counts as acting (hasActed).
function onWorkerMessage(ev) {
  const d = ev && ev.data;
  const room = d && typeof d.room === 'string' ? hashRoom(`#room=${d.room}`) : '';
  const name = !room && d && typeof d.agent === 'string' ? hashAgent(`#agent=${d.agent}`) : '';
  if (room && roomById(room)) {
    openRoom(room);
    setView('chat');
    typeHere(false);
  }
  else if (name && roster) openAgentRoom(name);
  onAct();
}

async function setupPush() {
  if (framed || !pushSupported()) return;
  navigator.serviceWorker.addEventListener('message', onWorkerMessage);
  const res = await api('/lever/api/push/key');
  const key = res.ok && res.body ? pushKeyBytes(res.body.key) : null;
  const reg = await pushRegistration();
  if (!key) {
    // Push is off on the server: a worker left from when it was on goes.
    if (reg && res.status === 404) await reg.unregister().catch(() => {});
    return;
  }
  push = { ...push, available: true, key, permission: Notification.permission };
  const sub = reg ? await reg.pushManager.getSubscription().catch(() => null) : null;
  if (sub && optedIn()) {
    push.subscribed = true;
    // lever may have dropped it (the push service said gone): send it again.
    void sendSubscription(sub, 'POST');
  }
  showPush();
}

async function turnOn() {
  let perm = 'denied';
  try {
    perm = await Notification.requestPermission();
  } catch {
    // treated as refused
  }
  push.permission = perm;
  if (perm !== 'granted') return;
  let sub;
  try {
    await navigator.serviceWorker.register(swScriptURL(), { scope: '/lever/' });
    const reg = await navigator.serviceWorker.ready;
    sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: push.key });
  } catch {
    push.error = 'Notifications could not be turned on in this browser.';
    return;
  }
  const res = await sendSubscription(sub, 'POST');
  if (!res.ok) {
    await sub.unsubscribe().catch(() => {});
    push.error = `Notifications could not be turned on: ${errorText(res.status, res.body)}.`;
    return;
  }
  push.subscribed = true;
  setOptIn(true);
}

async function turnOff() {
  const reg = await pushRegistration();
  const sub = reg ? await reg.pushManager.getSubscription().catch(() => null) : null;
  if (sub) {
    await sendSubscription(sub, 'DELETE');
    await sub.unsubscribe().catch(() => {});
  }
  if (reg) await reg.unregister().catch(() => {});
  push.subscribed = false;
  setOptIn(false);
}

async function togglePush() {
  if (push.busy || !push.available) return;
  push.busy = true;
  push.error = '';
  showPush();
  try {
    await (push.subscribed ? turnOff() : turnOn());
  } finally {
    push.busy = false;
    showPush();
  }
}


async function start() {
  // under() refuses every request from such an address: nothing to retry.
  if (!pageAt(location.pathname)) {
    showListNote('This address is not one Lever can use. Open the chat at its usual address.');
    return;
  }
  const l = await readList();
  if (l.error) {
    // A refusal stays one: no retry loop against the gate.
    if (l.status === 403) {
      showListNote(`This login may not use the chat page: ${l.error}.`);
      return;
    }
    // The broker may be starting: keep trying rather than leave a dead page.
    showListNote(`The room list cannot be read yet: ${l.error}. Trying again.`);
    setTimeout(() => void start(), Math.max(RETRY_MS * (0.75 + Math.random() / 2), Math.min(retryAfterMs(l.retryAfter, Date.now()), 60000)));
    return;
  }
  showListNote('');
  applyLists(l);
  setInterval(poll, LIST_MS);
  document.addEventListener('visibilitychange', poll);
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') wakeUp();
  });
  window.addEventListener('online', () => {
    wakeUp();
    setTimeout(poll, SPREAD_MS * Math.random());
  });
  // The stream first, so a message stored while a history is read still
  // raises an event.
  openStream();
  if (onlyOne) return; // applyLists opened it
  const hashedRoom = framed ? '' : hashRoom(location.hash);
  const hashedAgent = framed ? '' : hashAgent(location.hash);
  if (hashedRoom || hashedAgent) history.replaceState(null, '', under('/lever/chat'));
  const want = hashedRoom || stored(OPEN_KEY);
  if (hashedAgent && openAgentRoom(hashedAgent)) {
    // opened
  } else if (want && roomById(want)) {
    openRoom(want);
  } else {
    closeChat();
  }
  typeHere(false);
  void setupPush();
}

// The other scripts' events (see HOOKS at the top).
// wantedRoom is the listed room a lever:open-room detail names, else ''.
function wantedRoom(w) {
  if (!w) return '';
  if (w.room) return roomById(w.room) ? w.room : '';
  const r = rooms.find((x) => twoAgent(x, roster) === w.agent);
  return r ? r.id : '';
}

document.addEventListener('lever:open-room', (ev) => {
  const d = ev && ev.detail;
  const room = d && typeof d.room === 'string' ? d.room : '';
  const agent = d && typeof d.agent === 'string' ? d.agent : '';
  if (d && d.instance !== undefined) {
    const far = roster && directWith(rooms, d.instance, agent, roster);
    if (!far) {
      ev.preventDefault();
      return;
    }
    openWant = null;
    if (far.id !== current) openRoom(far.id);
    setView('chat');
    typeHere();
    return;
  }
  const w = ROOM_ID.test(room) ? { room } : AGENT_NAME.test(agent) ? { agent } : null;
  if (!w || !roster) return;
  const id = wantedRoom(w);
  if (id) {
    openWant = null;
    if (id !== current) openRoom(id);
    setView('chat');
    typeHere();
    return;
  }
  openWant = { ...w, at: Date.now(), reads: 0 };
  void reloadList();
});
document.addEventListener('lever:reload', () => {
  if (roster) void reloadList();
});
document.addEventListener('lever:room-request', () => {
  emitAgents();
  emitRoom();
});

el.form.addEventListener('submit', (ev) => {
  ev.preventDefault();
  send();
});
el.text.addEventListener('input', () => {
  grow();
  saveDraft();
  if (chat) boxEdited(chat.id);
  syncSend();
  syncComplete();
});
// A message given up on that is edited in the box is the person's again: its
// text (the open room's), or its files.
function boxEdited(room) {
  const held = outbox.get(room);
  if (!held || held.phase !== 'failed' || held.apart) return;
  if (!box.block(room) && sameSend(held, boxText(held.c).trim(), box.ready(room))) return;
  outbox.delete(room);
  keepJob(held);
  syncConn();
}
// addFiles puts files in the open chat's message box.
function addFiles(files) {
  const over = box.add(chat.id, files, roster.files);
  showError(over ? `A message takes ${FILES_MAX} files at most: ${over} left out.` : '');
  typeHere(false);
}
// A picture in the clipboard is attached; text that comes with it is pasted.
el.text.addEventListener('paste', (ev) => {
  const files = ev.clipboardData ? [...ev.clipboardData.files] : [];
  if (!files.length || !canAttach()) return;
  if (!ev.clipboardData.getData('text/plain')) ev.preventDefault();
  addFiles(files);
});
// A file dropped on the message box is attached. Dropped anywhere else it does
// nothing: the browser would leave the page for it.
const hasFiles = (ev) => !!ev.dataTransfer && [...ev.dataTransfer.types].includes('Files');
const overBox = (ev) => canAttach() && el.box.contains(ev.target);
document.addEventListener('dragover', (ev) => {
  if (!hasFiles(ev)) return;
  ev.preventDefault();
  ev.dataTransfer.dropEffect = overBox(ev) ? 'copy' : 'none';
  el.box.classList.toggle('dropping', overBox(ev));
});
document.addEventListener('dragleave', (ev) => {
  if (!ev.relatedTarget) el.box.classList.remove('dropping');
});
document.addEventListener('drop', (ev) => {
  if (!hasFiles(ev)) return;
  ev.preventDefault();
  el.box.classList.remove('dropping');
  if (overBox(ev)) addFiles([...ev.dataTransfer.files]);
});
el.retry.addEventListener('click', () => {
  if (link && link.state === 'failed') {
    link = { state: 'waiting', plan: null, timer: 0 };
    void reloadList();
  }
  const held = chat && outbox.get(chat.id);
  if (held && held.phase === 'failed') {
    held.asked = Date.now();
    void run(held, true);
  }
  syncConn();
  // The button goes: the focus goes to the box, where there is one.
  el.text.focus();
});
el.discard.addEventListener('click', () => {
  const held = chat && outbox.get(chat.id);
  if (held && held.phase === 'failed' && held.apart) {
    outbox.delete(chat.id);
    dropUnsent(held.c);
    box.drop(chat.id, held.files);
  }
  syncSend();
  syncConn();
  el.text.focus();
});
el.text.addEventListener('blur', () => closeComplete());
// A cursor moved by a click or a key follows the completer.
el.text.addEventListener('click', () => syncComplete());
el.text.addEventListener('keyup', (ev) => {
  if (!['ArrowDown', 'ArrowUp', 'Enter', 'Tab', 'Escape'].includes(ev.key)) syncComplete();
});
el.text.addEventListener('keydown', (ev) => {
  if (completeKey(ev)) return;
  // Enter sends where there is a keyboard and a mouse; on a touch screen it
  // is a new line, and the button sends. An Enter that confirms an input
  // method's composition is neither (keyCode 229 is how Safari reports it).
  if (ev.key !== 'Enter' || ev.shiftKey || ev.isComposing || ev.keyCode === 229) return;
  if (!window.matchMedia('(pointer: fine)').matches) return;
  ev.preventDefault();
  // A held key repeats: one press, one send (and no new lines from it).
  if (!ev.repeat) send();
});
el.older.addEventListener('click', () => void loadOlder());
el.showall.addEventListener('click', () => {
  setFilter(false);
  el.text.focus();
});
el.showme.addEventListener('click', () => setFilter(!toMeOnly));
el.showmembers.addEventListener('click', () => {
  const show = panelMode === '';
  closeFile(false); // it may hold the members' column
  toggleMembers(show);
});
el.memberclose.addEventListener('click', () => {
  toggleMembers(false);
  el.showmembers.focus();
});
// Escape closes the sheet by itself. The close of a panel that changed
// between column and sheet comes late, when the new one is open.
el.memberpanel.addEventListener('close', () => {
  if (panelMode === 'sheet' && !el.memberpanel.open) toggleMembers(false);
});
// A tap on the sheet's backdrop, which is the dialog itself.
el.memberpanel.addEventListener('click', (ev) => {
  if (panelMode !== 'sheet' || ev.target !== el.memberpanel) return;
  // Its own blank parts have the same target.
  const at = el.memberpanel.getBoundingClientRect();
  if (ev.clientX < at.left || ev.clientX >= at.right || ev.clientY < at.top || ev.clientY >= at.bottom) toggleMembers(false);
});
if (typeof widest.addEventListener === 'function') {
  widest.addEventListener('change', () => {
    sheetOpen = false;
    syncFile();
    syncMembers();
    syncView();
    emitRoom();
  });
}
el.askbarOpen.addEventListener('click', openAsked);
el.showterm.addEventListener('click', () => showSide(!sideTerm || fileMode === 'side'));
el.termsideHide.addEventListener('click', () => {
  showSide(false);
  el.showterm.focus();
});
el.termstrip.addEventListener('click', () => {
  showSide(true);
  el.termsideHide.focus();
});
el.fardetails.addEventListener('click', () => {
  farDetails = !farDetails;
  syncView();
});
el.farhelp.addEventListener('click', () => {
  farHelp = !farHelp;
  syncView();
});
el.tabchat.addEventListener('click', () => setView('chat'));
el.tabterm.addEventListener('click', () => setView('terminal'));
el.tabs.addEventListener('keydown', (ev) => {
  if (ev.key !== 'ArrowLeft' && ev.key !== 'ArrowRight') return;
  ev.preventDefault();
  setView(view === 'chat' ? 'terminal' : 'chat');
  (view === 'chat' ? el.tabchat : el.tabterm).focus();
});
document.addEventListener('lever:view', (ev) => {
  const d = (ev && ev.detail) || {};
  if (d.beside === true) showSide(true);
  setView(d.view);
});
// The + menu of the list: its buttons are roomadmin.js's.
function newMenu(open, refocus) {
  expanded(el.newmenu, open);
  if (open) el.listslot.classList.add('open');
  else el.listslot.classList.remove('open');
  if (refocus) el.newmenu.focus();
}
const newMenuOpen = () => el.newmenu.getAttribute('aria-expanded') === 'true';
el.newmenu.addEventListener('click', () => newMenu(!newMenuOpen()));
el.listslot.addEventListener('click', () => newMenu(false));
document.addEventListener('pointerdown', (ev) => {
  if (newMenuOpen() && ev.target && !el.listslot.contains(ev.target) && !el.newmenu.contains(ev.target)) newMenu(false);
});
el.back.addEventListener('click', closeChat);
el.ask.addEventListener('click', askManager);
el.push.addEventListener('click', () => void togglePush());
el.attach.addEventListener('click', () => {
  el.file.value = '';
  // iOS turns a photo into a type named here.
  el.file.accept = roster.files.extensions.map((e) => `.${e}`).join(',');
  el.file.click();
});
el.file.addEventListener('change', () => {
  if (canAttach() && el.file.files) addFiles([...el.file.files]);
});
el.mic.addEventListener('click', () => void toggleMic());
el.readvoice.addEventListener('change', () => saveReadVoice(el.readvoice.value));
el.settings.addEventListener('click', () => {
  if (el.settingspanel.hidden) openSettings();
  else closeSettings(true);
});
document.addEventListener('keydown', (ev) => {
  // An Escape the completer took is its own.
  if (ev.key !== 'Escape' || ev.defaultPrevented) return;
  // The settings panel first: it may have been opened from the menu.
  if (!el.settingspanel.hidden) {
    ev.preventDefault();
    closeSettings(true);
  } else if (newMenuOpen()) {
    ev.preventDefault();
    newMenu(false, true);
  } else if (menuOpen) {
    ev.preventDefault();
    closeMenu(true);
  } else if (fileMode === 'side') {
    ev.preventDefault();
    closeFile(true);
  }
});
el.fileclose.addEventListener('click', () => closeFile(true));
// Escape closes the one over the page by itself. The close of one that went to
// the column comes late, when it is open there.
el.fileview.addEventListener('close', () => {
  if (fileMode === 'sheet' && !el.fileview.open) closeFile(true);
});
el.warncancel.addEventListener('click', () => el.filewarn.close());
el.warnget.addEventListener('click', () => el.filewarn.close());
el.filewarn.addEventListener('close', () => warnFrom && warnFrom.focus());
el.more.addEventListener('click', () => {
  if (menuOpen) closeMenu(true);
  else openMenu();
});
// A choice closes the menu. Focus that the choice moved (into the settings
// panel) stays there; focus left on the chosen row, now not shown, goes to
// More.
el.tools.addEventListener('click', (ev) => {
  if (!menuOpen || !ev.target || ev.target === el.tools) return;
  closeMenu(!!document.activeElement && el.tools.contains(document.activeElement));
});
// A menu left open as the screen widens (a rotation) would come back open.
const wide = window.matchMedia('(min-width: 720px)');
if (typeof wide.addEventListener === 'function') wide.addEventListener('change', () => closeMenu(false));
// Focus that Tab takes out of the menu closes it. A tap that drops focus to
// nothing (Safari does not focus a tapped button) is left to the handlers
// above and below.
for (const n of [el.more, el.tools]) {
  n.addEventListener('focusout', (ev) => {
    const to = ev.relatedTarget;
    if (!menuOpen || !to || el.tools.contains(to) || el.more.contains(to)) return;
    closeMenu(false);
  });
}
document.addEventListener('pointerdown', (ev) => {
  if (!menuOpen || !ev.target || el.tools.contains(ev.target) || el.more.contains(ev.target)) return;
  closeMenu(false);
});
// A tap outside the panel closes it, as a menu does.
document.addEventListener('pointerdown', (ev) => {
  if (el.settingspanel.hidden || !ev.target || el.settingspanel.contains(ev.target) || el.settings.contains(ev.target)) return;
  closeSettings(false);
});
el.autosend.addEventListener('change', () => {
  setOption(autoSendKey(), el.autosend.checked);
  syncMic();
});
el.autoread.addEventListener('change', () => {
  setOption(autoReadKey(), el.autoread.checked);
  if (el.autoread.checked) {
    unlockAudio();
    return;
  }
  stopReading();
  el.readhint.hidden = true;
});
if (speechOn() && typeof window.speechSynthesis.addEventListener === 'function') {
  // Voices load late in some browsers.
  window.speechSynthesis.addEventListener('voiceschanged', syncReadVoice);
}
el.files.addEventListener('click', () => {
  // The files show in the chat, not over the terminal.
  const away = view !== 'chat';
  if (away) setView('chat');
  if (filesOpen) {
    if (away) return;
    closeFiles();
    return;
  }
  filesOpen = true;
  el.filespanel.hidden = false;
  expanded(el.files, true);
  drawFiles();
});
window.addEventListener('resize', grow);
el.scroll.addEventListener('scroll', () => {
  pinned = nearBottom();
}, { passive: true });
// A pinned chat stays at its end when the log box or anything in it changes
// size: a message, the dots, the Files panel, a notice, the keyboard, the
// message box, a note or panel.
if (typeof ResizeObserver === 'function') {
  const ro = new ResizeObserver(stickToEnd);
  for (const n of [el.scroll, el.older, el.hiddennote, el.notice, el.readonly, el.filespanel, el.list]) ro.observe(n);
}
// The page fills the visible part of the screen. iOS Safari keeps the page
// its full height under an open keyboard and slides it up, header and all,
// to show the message box; interactive-widget=resizes-content (chat.html)
// does this for Chrome on Android only. chat.css sizes .app from --vvh and
// moves it down by --vvtop, so the header stays at the top of what is seen.
// A pinch zoom (scale not 1) leaves the page its own size. With the
// keyboard up the composer drops the home indicator's inset, which iOS still
// reports, and a phone hides the tabs (body.keyboard). The keyboard is up
// when the visible part is much shorter than the window, or, where the
// window shrinks with it, than the tallest seen at this width while a field
// of a touch screen has the focus.
let tallest = { width: 0, height: 0 };
let lastHeight = 0;
function keyboardUp(vv) {
  if (vv.width !== tallest.width) tallest = { width: vv.width, height: 0 };
  // Much taller again: the keyboard went, if there was one, so this is the
  // whole height (a split screen may have taken the rest).
  if (vv.height - lastHeight > 100) tallest.height = 0;
  lastHeight = vv.height;
  tallest.height = Math.max(tallest.height, vv.height, window.innerHeight);
  if (window.innerHeight - vv.height > 150) return true;
  return tallest.height - vv.height > 150 && !window.matchMedia('(pointer: fine)').matches &&
    /^(?:INPUT|TEXTAREA)$/.test((document.activeElement || {}).tagName || '');
}
function fitViewport() {
  const vv = window.visualViewport;
  const root = document.documentElement.style;
  if (!vv || Math.abs(vv.scale - 1) > 0.01) {
    for (const k of ['--vvh', '--vvtop', '--kbinset']) root.removeProperty(k);
    document.body.classList.remove('keyboard');
    return;
  }
  root.setProperty('--vvh', `${Math.floor(vv.height)}px`);
  root.setProperty('--vvtop', `${Math.round(vv.offsetTop)}px`);
  const up = keyboardUp(vv);
  document.body.classList.toggle('keyboard', up);
  if (up) root.setProperty('--kbinset', '0px');
  else root.removeProperty('--kbinset');
  stickToEnd();
}
if (window.visualViewport) {
  window.visualViewport.addEventListener('resize', fitViewport);
  window.visualViewport.addEventListener('scroll', fitViewport);
  // Some iOS releases report a rotation's size late, or only here.
  window.addEventListener('resize', fitViewport);
  // Leaving the field closes the keyboard. Later, so that a tap on Send meets
  // the button where it was.
  document.addEventListener('focusout', () => setTimeout(fitViewport, 400));
  fitViewport();
}
// A web address in a message opens only through this dialog: it names the
// exact address (an international host in its ASCII form, as the browser
// opens it) and says it leads outside Lever. Open is a link to a new tab with
// no opener; Cancel opens nothing.
const ext = { d: $('extlink'), addr: $('extaddr'), note: $('extnote'), open: $('extopen'), cancel: $('extcancel') };
function askExternal(href) {
  const l = externalLink(href);
  if (!l || typeof ext.d.showModal !== 'function') return;
  ext.open.removeAttribute('href');
  setText(ext.addr, l.href);
  // The dialog's Open is a plain link: the browser follows it on the click,
  // in a new tab with no opener, to the address the dialog names.
  ext.open.setAttribute('href', l.href);
  ext.open.setAttribute('target', target(l.href));
  setText(ext.open, target(l.href) === '_top' ? 'Open' : 'Open in a new tab');
  const notes = [];
  if (l.creds) notes.push('This address carries a user name or password.');
  if (l.idn) notes.push('Its name uses letters outside a to z; the address above is the plain form the browser opens, so look it over.');
  // An address on an instance this one pins (config's url): said, with its
  // label from this instance's config.
  const peer = peerFor(l.href, roster);
  if (peer) notes.push(`It is the page of ${peerLabel(peer)}, an instance this one pins: you sign in there.`);
  setText(ext.note, notes.join(' '));
  ext.note.hidden = notes.length === 0;
  if (!ext.d.open) ext.d.showModal();
  ext.cancel.focus();
}
// A click, Enter on the focused link, Ctrl+click and a middle click (auxclick)
// all reach the dialog; the link has no address of its own to open.
// The links to another instance's page (outLink, #termaway, #termside) too.
for (const type of ['click', 'auxclick']) {
  for (const where of [el.list, el.members, el.termaway, el.termside, el.filebody]) {
    where.addEventListener(type, (e) => {
      const a = e.target instanceof Element ? e.target.closest('[data-ext]') : null;
      if (!a) return;
      e.preventDefault();
      askExternal(a.getAttribute('data-ext') || '');
    });
  }
}
ext.cancel.addEventListener('click', () => ext.d.close());
ext.open.addEventListener('click', () => ext.d.close());
ext.d.addEventListener('close', () => ext.open.removeAttribute('href'));
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState !== 'hidden') return;
  dropHiddenDictation();
  replyQueue.length = 0;
  // A server voice stops with the page hidden, as dictation does: its
  // requests would go on in the background.
  if (speaking && speaking.aborts) stopSpeaking();
});
// pagehide also stops reading aloud.
window.addEventListener('pagehide', () => {
  dropHiddenDictation();
  stopReading();
});

void start();
