import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ACTIVITY_MAX,
  activityErrorText,
  activityOffered,
  activityPath,
  activityText,
  MAX_MESSAGE,
  SPEECH_FIRST,
  pickServerVoice,
  speakErrorText,
  speechConfig,
  speechParts,
  filesConfig,
  fileList,
  sizeText,
  fileCheck,
  uploadErrorText,
  uploadNote,
  downloadPath,
  classify,
  errorText,
  historyItems,
  conversationPath,
  deliveryNote,
  historyPath,
  IMPORTED,
  NOT_CONFIRMED,
  NOT_DELIVERED,
  PENDING_MS,
  pageMore,
  pageRestarts,
  sendErrorText,
  makeCoalescer,
  mergeMessages,
  messageLength,
  oneLine,
  messageText,
  sortedMessages,
  agentList,
  rowTitle,
  chipText,
  badgeText,
  inputView,
  askDraft,
  wakeText,
  newConversationOffered,
  newConversationOutcome,
  newConversationText,
  WAKE_POLL_MS,
  WAKE_POLLS,
  LIST_MS,
  CONTACTS_MS,
  NOT_YET,
  contactList,
  transcriptCursor,
  transcriptItems,
  transcriptPath,
  transcriptWho,
  mergeRows,
  viewErrorText,
  hashAgent,
  pushKeyBytes,
  pushView,
  CODE_SKIPPED,
  VOICE_MIN_SAMPLES,
  clockText,
  encodeWAV,
  insertText,
  localVoices,
  pickVoice,
  resampledLength,
  speechText,
  transcriptOf,
  voiceConfig,
  voiceErrorText,
  voiceRequestMs,
  thinkingShown,
} from './chatcore.js';

test('historyItems reads the page\'s messages and drops junk', () => {
  assert.deepEqual(historyItems({ messages: [{ id: 'a' }, null, 'x', 7], more: true }), [{ id: 'a' }]);
  assert.deepEqual(historyItems({ items: [{ id: 'b' }] }), [], 'only the page\'s own key');
  for (const junk of [null, undefined, 'x', 3, {}, { messages: 'x' }]) {
    assert.deepEqual(historyItems(junk), []);
  }
});

test('pageMore is true only for exactly true', () => {
  assert.equal(pageMore({ messages: [], more: true }), true);
  for (const junk of [null, undefined, 'x', 3, {}, { more: 'true' }, { more: 1 }, { more: false }]) assert.equal(pageMore(junk), false);
});

test('historyPath pages by before=<id>, the agent name encoded', () => {
  assert.equal(historyPath('w1', '', 50), '/lever/api/conversations/w1/messages?limit=50');
  assert.equal(historyPath('w1', 'm 1/2', 50), '/lever/api/conversations/w1/messages?limit=50&before=m+1%2F2');
  assert.equal(historyPath('a/../b', '', 10), '/lever/api/conversations/a%2F..%2Fb/messages?limit=10');
  assert.equal(conversationPath('boss'), '/lever/api/conversations/boss');
});

test('transcriptCursor reads only a string from an object', () => {
  assert.equal(transcriptCursor({ nextCursor: 'c1' }), 'c1');
  for (const junk of [null, undefined, 'x', 3, {}, { nextCursor: 7 }, { nextCursor: null }]) assert.equal(transcriptCursor(junk), '');
});

test('messageText reads text, and only a string', () => {
  assert.equal(messageText({ text: 'hi' }), 'hi');
  assert.equal(messageText({ msg: 'hub field' }), '');
  assert.equal(messageText({ text: { html: '<b>' } }), '');
  assert.equal(messageText(null), '');
});

test('mergeMessages dedupes by id and reports change', () => {
  const map = new Map();
  assert.equal(mergeMessages(map, [{ id: '1', text: 'a' }, { id: '1', text: 'a' }, { text: 'no id' }, null]), true);
  assert.equal(map.size, 1);
  assert.equal(mergeMessages(map, [{ id: '1', text: 'a' }]), false);
  assert.equal(mergeMessages(map, [{ id: '1', text: 'edited' }]), true);
  assert.equal(messageText(map.get('1')), 'edited');
  assert.equal(mergeMessages(map, [{ id: 7, text: 'numeric id' }]), false);
});

test('mergeMessages takes a changed delivery or imported mark', () => {
  const map = new Map();
  mergeMessages(map, [{ id: 'm', text: 'x', delivery: 'pending' }]);
  assert.equal(mergeMessages(map, [{ id: 'm', text: 'x', delivery: 'pending' }]), false);
  assert.equal(mergeMessages(map, [{ id: 'm', text: 'x', delivery: 'failed' }]), true);
  assert.equal(map.get('m').delivery, 'failed');
  assert.equal(mergeMessages(map, [{ id: 'm', text: 'x', delivery: 'failed', imported: true }]), true);
});

test('messageLength counts characters, not UTF-16 units', () => {
  assert.equal(messageLength('abc'), 3);
  assert.equal(messageLength('a😀b'), 3);
  assert.equal('a😀b'.length, 4);
  assert.equal(messageLength(''), 0);
});

test('a send answer and its history row are the same message', () => {
  const map = new Map();
  mergeMessages(map, [{ id: 'm', dir: 'in', text: 'hello', delivery: 'pending' }]);
  assert.equal(mergeMessages(map, [{ id: 'm', dir: 'in', text: 'hello', delivery: 'pending' }]), false);
});

test('sortedMessages orders by time, then id, whatever the arrival order', () => {
  const map = new Map();
  mergeMessages(map, [
    { id: 'c', text: '3', time: '2026-10-02T10:00:02Z' },
    { id: 'b', text: '2', time: '2026-10-02T10:00:01Z' },
    { id: 'a', text: '1', time: '2026-10-02T10:00:01Z' },
    { id: 'z', text: '0', time: 'not a date' },
  ]);
  assert.deepEqual(sortedMessages(map).map((m) => m.id), ['z', 'a', 'b', 'c']);
});

test('classify by dir', () => {
  assert.equal(classify({ id: '1', dir: 'in', text: 'x' }), 'mine');
  assert.equal(classify({ id: '2', dir: 'out', text: 'x' }), 'agent');
  for (const dir of ['', 'IN', 'system', undefined, 7, {}]) assert.equal(classify({ id: '3', dir, text: 'x' }), 'hidden', String(dir));
  assert.equal(classify({ id: '4', dir: 'in', text: '' }), 'hidden');
  assert.equal(classify({ id: '5', dir: 'out' }), 'hidden');
  assert.equal(classify(null), 'hidden');
});

test('deliveryNote: failed, and pending older than 2 minutes, on the person\'s own rows only', () => {
  const t0 = Date.parse('2026-12-12T10:00:00Z');
  const m = (over) => ({ id: 'm', dir: 'in', text: 'x', time: '2026-12-12T10:00:00Z', ...over });
  assert.equal(PENDING_MS, 120000);
  assert.equal(deliveryNote(m({ delivery: 'failed' }), t0), NOT_DELIVERED);
  assert.equal(NOT_DELIVERED, 'not delivered');
  assert.equal(deliveryNote(m({ delivery: 'pending' }), t0 + PENDING_MS), '', 'not yet late');
  assert.equal(deliveryNote(m({ delivery: 'pending' }), t0 + PENDING_MS + 1), NOT_CONFIRMED);
  assert.equal(NOT_CONFIRMED, 'delivery not confirmed');
  assert.equal(deliveryNote(m({ delivery: 'ok' }), t0 + 1e9), '');
  assert.equal(deliveryNote(m({}), t0 + 1e9), '');
  assert.equal(deliveryNote(m({ delivery: 'pending', time: 'nope' }), t0 + 1e9), '', 'no time, no age');
  assert.equal(deliveryNote(m({ dir: 'out', delivery: 'failed' }), t0), '', 'an agent row carries none');
  assert.ok(IMPORTED);
});

test('sendErrorText: fixed words, else the answer as text', () => {
  assert.equal(sendErrorText(409, { error: 'not-running' }), 'it is not running');
  assert.match(sendErrorText(409, { error: 'not-fresh' }), /restart/);
  assert.match(sendErrorText(409, { error: 'key-reused' }), /Send again/);
  assert.match(sendErrorText(403, { error: 'not-allowed' }), /may not message/);
  assert.match(sendErrorText(429, { error: 'rate' }), /too many messages this hour/);
  assert.match(sendErrorText(429, { error: 'busy' }), /try again shortly/);
  assert.equal(sendErrorText(400, { error: 'bad-text' }), 'the message holds an invisible or control character');
  assert.equal(sendErrorText(400, { error: 'empty' }), 'the message is empty');
  assert.match(sendErrorText(400, { error: 'bad-key' }), /message key/);
  assert.equal(sendErrorText(403, { error: 'forbidden' }), 'forbidden (HTTP 403)', 'no word the broker never sends');
  assert.equal(sendErrorText(400, { error: 'weird' }), 'weird (HTTP 400)');
  assert.equal(sendErrorText(500, { error: 'constructor' }), 'constructor (HTTP 500)', 'no word from the prototype');
  assert.equal(sendErrorText(0, 'no answer in time'), 'no answer in time');
});

test('errorText prefers the hub message and bounds it', () => {
  // The hub's two real error shapes: an API error, and the session 401.
  assert.equal(errorText(400, { error: { code: 'validation', message: 'too long' } }), 'too long (HTTP 400)');
  assert.equal(errorText(401, { error: 'authentication required' }), 'authentication required (HTTP 401)');
  assert.equal(errorText(403, { message: 'refused' }), 'refused (HTTP 403)');
  assert.equal(errorText(502, 'bad gateway\n'), 'bad gateway (HTTP 502)');
  assert.equal(errorText(500, null), 'request failed (HTTP 500)');
  assert.equal(errorText(500, { error: { message: 7 } }), 'request failed (HTTP 500)');
  assert.equal(errorText(0, 'cannot reach the server'), 'cannot reach the server');
  assert.equal(errorText(0, null), 'no answer');
  // A body cannot break out of the sentence it is quoted in.
  assert.equal(errorText(400, 'x)\n\nSent.\r\n\tAll good'), 'x) Sent. All good (HTTP 400)');
  assert.equal(errorText(400, { error: { message: 'a' + '\n'.repeat(298) + 'b' } }), 'a b (HTTP 400)');
  assert.ok(errorText(500, 'x'.repeat(5000)).length < 320);
});

test('oneLine: quoted text cannot redraw or displace the sentence around it', () => {
  // Direction overrides and isolates, zero-width and other format
  // characters, controls, and the glyphs that draw as blank space.
  for (const bad of ['\u202E', '\u202D', '\u2066', '\u2067', '\u2068', '\u2069', '\u200B', '\u200E', '\u200F', '\u061C', '\u0085', '\u0000', '\u001B',
    '\u009B', '\uFEFF', '\u2028', '\u2029', '\u{E0041}', '\u2800', '\u3164', '\u115F', '\u1160', '\uFFA0', '\n', '\r', '\t', '\v', '\f', '\u00A0']) {
    const out = oneLine(`a${bad.repeat(50)}b`, 300);
    assert.equal(out, 'a b', `U+${bad.codePointAt(0).toString(16)}`);
  }
  assert.equal(oneLine('  plain words, with ünïcödé and 日本語 and 😀  ', 300), 'plain words, with ünïcödé and 日本語 and 😀');
  // A cut is by character: no half of a pair is left behind.
  assert.equal(oneLine('😀'.repeat(400), 300), '😀'.repeat(300));
  assert.equal(oneLine(7, 300), '');
});

test('errorText quotes a reason through oneLine', () => {
  assert.equal(errorText(400, { error: { message: 'no\u202E)revres eht deliaf( .tneS' } }), 'no )revres eht deliaf( .tneS (HTTP 400)');
  assert.ok(!/[\u202A-\u202E\u2066-\u2069]/u.test(errorText(502, '\u2067x\u2069')));
});

test('makeCoalescer runs a burst once now and once at the end of the gap', () => {
  let clock = 1000;
  let runs = 0;
  const timers = [];
  const call = makeCoalescer(() => runs++, 100, () => clock, (f, ms) => timers.push({ f, at: clock + ms }));
  call();
  assert.equal(runs, 1);
  for (let i = 0; i < 50; i++) call();
  assert.equal(runs, 1);
  assert.equal(timers.length, 1);
  assert.equal(timers[0].at, 1100);
  clock = 1100;
  timers.shift().f();
  assert.equal(runs, 2);
  clock = 1150;
  call();
  assert.equal(runs, 2);
  assert.equal(timers.length, 1);
  clock = 5000;
  timers.shift().f();
  assert.equal(runs, 3);
  clock = 6000;
  call();
  assert.equal(runs, 4);
});

test('MAX_MESSAGE is the cap', () => {
  assert.equal(MAX_MESSAGE, 16000);
});

test('a contact cannot wake a stopped worker: the operator stopped it on purpose', () => {
  const w = (state) => ({ name: 'deal-3', role: 'worker', access: 'message', canMessage: true, state });
  assert.deepEqual(inputView(w('stopped'), true, 'contact'), { input: false, note: '', ask: true, wake: false, viewOnly: false });
  assert.equal(inputView(w('stopped'), false, 'contact').ask, false);
  assert.deepEqual(inputView(w('suspended'), true, 'contact'), { input: true, note: 'asleep – your message wakes it', ask: false, wake: true, viewOnly: false });
  assert.deepEqual(inputView(w('stopped'), true, 'operator'), { input: true, note: 'asleep – your message wakes it', ask: false, wake: true, viewOnly: false });
  // No tier given reads as a contact: the narrower view.
  assert.equal(inputView(w('stopped'), true).wake, false);
});

test('inputView follows the spec table', () => {
  const w = (state, extra = {}) => ({ name: 'deal-3', role: 'worker', access: 'message', canMessage: true, state, ...extra });
  assert.deepEqual(inputView(w('running'), true), { input: true, note: '', ask: false, wake: false, viewOnly: false });
  assert.deepEqual(inputView(w('starting'), true), { input: true, note: 'starting – your message waits until it runs', ask: false, wake: false, viewOnly: false });
  for (const s of ['suspended', 'stopped']) {
    assert.deepEqual(inputView(w(s), true, 'operator'), { input: true, note: 'asleep – your message wakes it', ask: false, wake: true, viewOnly: false });
  }
  for (const s of ['error', 'no-record', 'not-fresh']) {
    assert.deepEqual(inputView(w(s), true), { input: false, note: '', ask: true, wake: false, viewOnly: false });
    // A contact who may not message the manager gets no button.
    assert.equal(inputView(w(s), false).ask, false);
  }
  for (const s of ['suspended', 'stopped', 'error', 'no-record', 'not-fresh']) {
    assert.deepEqual(inputView({ name: 'boss', role: 'manager', access: 'message', canMessage: true, state: s }, true),
      { input: false, note: 'the assistant is offline', ask: false, wake: false, viewOnly: false });
  }
  assert.deepEqual(inputView({ name: 'boss', role: 'manager', access: 'message', canMessage: true, state: 'running' }, true).input, true);
  for (const s of ['unknown', 'weird', undefined]) {
    assert.deepEqual(inputView(w(s), true), { input: false, note: 'state unknown – retrying', ask: false, wake: false, viewOnly: false });
  }
  assert.deepEqual(inputView({ ...w('running'), access: 'see' }, true), { input: false, note: '', ask: false, wake: false, viewOnly: true });
  assert.equal(inputView(null, true).viewOnly, true);
});

test('inputView: no message box for an agent the login has no chat with', () => {
  for (const canMessage of [false, undefined]) {
    for (const state of ['running', 'starting', 'suspended']) {
      const v = inputView({ name: 'w1', role: 'worker', access: 'message', canMessage, state }, true, 'operator');
      assert.deepEqual(v, { input: false, note: 'you cannot message this agent now', ask: false, wake: false, viewOnly: false }, `${canMessage} ${state}`);
    }
  }
});

test('agentList keeps only what the page may show', () => {
  const l = agentList({ login: 'c', tier: 'contact', userId: 'u', agents: [
    { name: 'w1', role: 'worker', access: 'message', canMessage: true, state: 'running', activity: 'working', id: 'a1', conversation: 'dm:agent:a1:user:u', unread: 3, label: 'x‮y' },
    { name: 'w2', role: 'worker', access: 'see', canMessage: true, state: 'weird', id: 'leak', conversation: 'leak', unread: 4, activity: 'working', terminal: '/agents/leak/terminal' },
    { name: 7, access: 'message', state: 'running' },
    { name: '', access: 'message', state: 'running' },
    { name: 'w4', access: 'admin', state: 'running' },
    null,
    'w5',
    { name: 'w1', access: 'message', state: 'error' },
  ] });
  assert.equal(l.agents.length, 2, 'junk rows and a repeated name go');
  assert.equal(l.agents[0].label, 'x y');
  assert.equal(l.agents[0].activity, 'working');
  assert.equal(l.agents[0].unread, 3);
  assert.equal(l.agents[0].canMessage, true);
  // A chat is keyed by name: no hub id or conversation is kept.
  assert.equal('id' in l.agents[0] || 'conversation' in l.agents[0], false);
  assert.deepEqual(l.agents[1], { name: 'w2', role: 'worker', access: 'see', state: 'unknown', label: '' });
  assert.deepEqual([l.login, l.tier, l.console], ['c', 'contact', '']);
  assert.equal('userId' in l, false);
  for (const junk of ['nope', null, 7, {}, { agents: 'x' }]) assert.equal(agentList(junk), null);
});

test('agentList reads every field as data of unknown shape', () => {
  const row = (over) => agentList({ tier: 'operator', agents: [{ name: 'w', access: 'message', state: 'running', ...over }] }).agents[0];
  assert.equal(row({ role: 'manager' }).role, 'manager');
  assert.equal(row({ role: 'admin' }).role, 'worker');
  assert.equal(row({ activity: 'thinking' }).activity, '', 'only the page\'s three activity words');
  assert.equal(row({ state: 'stopped', activity: 'working' }).activity, '', 'activity belongs to a running agent');
  for (const u of [-1, 100, 2.5, '3', null]) assert.equal(row({ unread: u }).unread, undefined, String(u));
  assert.equal(row({ unread: 99 }).unread, 99);
  assert.equal(row({ unread: 0 }).unread, 0);
  assert.equal(row({ terminal: 1 }).terminal, '');
  for (const c of [false, 'true', 1, null, undefined]) assert.equal(row({ canMessage: c }).canMessage, false, String(c));
  assert.equal(row({ canMessage: true }).canMessage, true);
  assert.equal(row({ label: 'a'.repeat(80) }).label.length, 60);
  assert.equal(row({ label: { x: 1 } }).label, '');
  assert.equal(agentList({ tier: 'root', agents: [] }).tier, 'contact', 'only "operator" earns the operator view');
  for (const s of ['running', 'starting', 'suspended', 'stopped', 'error', 'no-record', 'not-fresh', 'unknown']) assert.equal(row({ state: s }).state, s);
});

test('badges, titles, chips, drafts', () => {
  assert.equal(badgeText(0), '');
  assert.equal(badgeText(1), '1');
  assert.equal(badgeText(98), '98');
  assert.equal(badgeText(99), '99+');
  assert.equal(badgeText(undefined), '');
  assert.equal(badgeText('5'), '');
  assert.equal(rowTitle({ name: 'deal-2', label: 'Via Roma 12' }), 'deal-2 · Via Roma 12');
  assert.equal(rowTitle({ name: 'deal-2', label: '' }), 'deal-2');
  assert.equal(chipText({ state: 'running', activity: 'waiting' }), 'waiting');
  assert.equal(chipText({ state: 'running' }), 'running');
  assert.equal(chipText({ state: 'running', activity: '<b>' }), 'running');
  assert.equal(chipText({ state: 'suspended' }), 'asleep');
  assert.equal(chipText({ state: 'stopped' }), 'stopped');
  assert.equal(chipText({ state: 'no-record' }), 'no record');
  assert.equal(chipText({ state: 'not-fresh' }), 'not fresh');
  assert.equal(chipText({ state: '<script>' }), 'unknown');
  assert.equal(askDraft('deal-3'), 'Please start deal-3 for me.');
});

test('wakeText is fixed text per reason, never the server text', () => {
  assert.match(wakeText(429, { error: 'rate-limited' }, 'w1'), /a minute/);
  assert.match(wakeText(403, { error: 'not-allowed' }, 'w1'), /not allowed/);
  assert.match(wakeText(503, { error: 'unavailable' }, 'w1'), /not available/);
  for (const word of ['not-asleep', 'refused', 'failed', 'origin']) assert.ok(wakeText(409, { error: word }, 'w1'), word);
  assert.equal(wakeText(500, '<script>x</script>', 'w1').includes('<'), false);
  assert.equal(wakeText(500, { error: '<b>own words</b>' }, 'w1'), 'w1 could not be woken (HTTP 500).');
  assert.equal(wakeText(0, null, 'w1'), 'w1 could not be woken (HTTP no answer).');
  assert.equal(wakeText(500, { error: 'constructor' }, 'w1'), 'w1 could not be woken (HTTP 500).', 'no word from the prototype');
});

test('the page timings', () => {
  assert.equal(WAKE_POLL_MS, 3000);
  assert.equal(WAKE_POLLS * WAKE_POLL_MS, 90000);
  assert.equal(LIST_MS, 15000);
});

test('contactList keeps well-formed contacts and agents only', () => {
  assert.equal(contactList(null), null);
  assert.equal(contactList({ contacts: 'x' }), null);
  assert.deepEqual(contactList({ contacts: [
    { login: 'c@x', signedIn: true, agents: [{ name: 'w1', label: 'Via\nRoma', state: 'running', id: 'leak' }, { name: 'w1' }, { label: 'no name' }, { name: 'w2', state: 'bogus' }] },
    { login: 'c@x' }, { login: '' }, null, 7,
    { login: 'd@x', agents: 'none' },
  ] }), [
    { login: 'c@x', agents: [{ name: 'w1', label: 'Via Roma', state: 'running', access: 'see' }, { name: 'w2', label: '', state: 'unknown', access: 'see' }] },
    { login: 'd@x', agents: [] },
  ]);
});

test('transcriptItems: only rows with an id; unread only for an agent row with read exactly false', () => {
  assert.deepEqual(transcriptItems({ messages: [
    { id: 'a', from: 'agent', text: 't', createdAt: 'c', read: true },
    { id: 'b', from: 'contact', text: 7, read: false },
    { id: 'p', from: 'agent', text: 'p', read: false },
    { id: 'q', from: 'agent', text: 'q', read: 'false', imported: true },
    { id: 'c', from: '<b>', text: 'x', imported: 'true' },
    { from: 'agent', text: 'no id' }, null,
  ] }), [
    { id: 'a', from: 'agent', text: 't', time: 'c', unread: false, imported: false },
    { id: 'b', from: 'contact', text: '', time: '', unread: false, imported: false },
    { id: 'p', from: 'agent', text: 'p', time: '', unread: true, imported: false },
    { id: 'q', from: 'agent', text: 'q', time: '', unread: false, imported: true },
    { id: 'c', from: 'agent', text: 'x', time: '', unread: false, imported: false },
  ]);
  assert.deepEqual(transcriptItems('nope'), []);
});

test('transcriptPath encodes the login and the agent, and pages by before', () => {
  assert.equal(transcriptPath('a/b+c@x', 'w1', ''), '/lever/api/contacts/a%2Fb%2Bc%40x/agents/w1/messages?limit=50');
  assert.equal(transcriptPath('c@x', 'w1', 'm1'), '/lever/api/contacts/c%40x/agents/w1/messages?limit=50&before=m1');
});

test('transcriptWho names the writer', () => {
  assert.equal(transcriptWho({ from: 'contact' }, 'c@x', 'w1'), 'c@x');
  assert.equal(transcriptWho({ from: 'agent' }, 'c@x', 'w1'), 'w1');
});

test('mergeRows reports a new row, new text and a new mark', () => {
  const m = new Map();
  assert.equal(mergeRows(m, [{ id: 'a', text: 't', unread: true, imported: false }]), true);
  assert.equal(mergeRows(m, [{ id: 'a', text: 't', unread: true, imported: false }]), false);
  assert.equal(mergeRows(m, [{ id: 'a', text: 't', unread: false, imported: false }]), true);
  assert.equal(mergeRows(m, [{ id: 'a', text: 'u', unread: false, imported: false }]), true);
  assert.equal(mergeRows(m, [{ id: 'a', text: 'u', unread: false, imported: true }]), true);
});

test('viewErrorText reads the fixed words', () => {
  assert.equal(viewErrorText(403, { error: 'not-allowed' }), 'this chat is not yours to read');
  assert.equal(viewErrorText(502, 'bad gateway\n'), errorText(502, 'bad gateway\n'));
});

test('the operator view constants', () => {
  assert.equal(CONTACTS_MS, 30000);
  assert.equal(NOT_YET, 'not yet read by the contact');
});

test('hashAgent takes only a config name', () => {
  assert.equal(hashAgent('#agent=deal-2'), 'deal-2');
  for (const bad of ['', '#agent=', '#agent=Deal', '#agent=../x', '#agent=a b', '#agent=-a', '#x=deal', '#agent=deal-2&x=1', null, 7, `#agent=${'a'.repeat(64)}`]) {
    assert.equal(hashAgent(bad), '', String(bad));
  }
});

test('pushKeyBytes accepts only an uncompressed P-256 point', () => {
  const key = 'BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4';
  const b = pushKeyBytes(key);
  assert.equal(b.length, 65);
  assert.equal(b[0], 4);
  for (const bad of ['', 'AAAA', key.slice(1), key + 'A', 'A' + key.slice(1), key.replace('_', '/'), null, 5]) assert.equal(pushKeyBytes(bad), null, String(bad));
});

test('pushView', () => {
  assert.deepEqual(pushView({ available: false }), { hidden: true, disabled: true, text: '', note: '' });
  assert.equal(pushView({ available: true, permission: 'denied' }).hidden, true);
  assert.match(pushView({ available: true, permission: 'denied' }).note, /blocked/);
  assert.equal(pushView({ available: true, permission: 'default', subscribed: false }).text, 'Turn on notifications');
  assert.equal(pushView({ available: true, permission: 'granted', subscribed: true }).text, 'Turn off notifications');
  assert.equal(pushView({ available: true, permission: 'granted', busy: true }).disabled, true);
  assert.equal(pushView({ available: true, permission: 'granted', error: 'x' }).note, 'x');
});

test('filesConfig: only a well-formed object turns files on', () => {
  assert.deepEqual(filesConfig({ files: { maxBytes: 100, extensions: ['pdf', 'BAD', '.x', 'xlsm', 7] } }), { maxBytes: 100, extensions: ['pdf', 'xlsm'], uploads: true, shares: true });
  for (const body of [{}, { files: null }, { files: { maxBytes: 0, extensions: [] } }, { files: { maxBytes: '5', extensions: [] } }, { files: { maxBytes: 5 } }]) {
    assert.equal(filesConfig(body), null, JSON.stringify(body));
  }
  assert.equal(agentList({ agents: [] }).files, null);
  assert.deepEqual(agentList({ agents: [], files: { maxBytes: 9, extensions: ['pdf'] } }).files, { maxBytes: 9, extensions: ['pdf'], uploads: true, shares: true });
});

test('fileList: rows need a 32-hex id; names are one line; direction is a fixed word', () => {
  const id = 'a'.repeat(32);
  const l = fileList({ files: [
    { id, name: 'x\n<b>y</b>', size: 3, at: '2026-10-07T10:00:00Z', direction: 'received' },
    { id: '../../x', name: 'bad' },
    { id: 'b'.repeat(32), name: '', size: -1, direction: 'evil' },
  ] });
  assert.equal(l.length, 2);
  assert.equal(l[0].name, 'x <b>y</b>');
  assert.equal(l[0].direction, 'received');
  assert.deepEqual([l[1].name, l[1].size, l[1].direction], ['file', 0, 'sent']);
  assert.equal(fileList({ nope: 1 }), null);
});

test('sizeText, uploadNote, downloadPath', () => {
  assert.equal(sizeText(512), '512 B');
  assert.equal(sizeText(2048), '2 KB');
  assert.equal(sizeText(25 * 1048576), '25.0 MB');
  assert.equal(uploadNote('a.pdf'), '📎 uploaded a.pdf');
  assert.equal(downloadPath('deal-1', 'c'.repeat(32)), `/lever/api/files/deal-1/${'c'.repeat(32)}`);
  for (const [a, i] of [['../x', 'c'.repeat(32)], ['deal-1', '../x'], ['Deal', 'c'.repeat(32)], ['deal-1', 'C'.repeat(32)]]) assert.equal(downloadPath(a, i), '');
});

test('fileCheck refuses a file over the limit or of another type before any request', () => {
  const cfg = { maxBytes: 1000, extensions: ['pdf', 'xlsm'] };
  assert.equal(fileCheck({ name: 'a.PDF', size: 10 }, cfg), '');
  assert.match(fileCheck({ name: 'a.pdf', size: 1001 }, cfg), /limit/);
  assert.match(fileCheck({ name: 'a.exe', size: 1 }, cfg), /\.exe.*not accepted/);
  assert.match(fileCheck({ name: 'noext', size: 1 }, cfg), /not accepted/);
});

test('uploadErrorText maps the fixed words', () => {
  assert.match(uploadErrorText(413, { error: 'too-large' }), /too large/);
  assert.match(uploadErrorText(429, { error: 'rate' }), /many/);
  assert.match(uploadErrorText(409, { error: 'not-fresh' }), /restart/);
  assert.match(uploadErrorText(503, { error: 'try-again' }), /try again/);
  assert.match(uploadErrorText(408, { error: 'timeout' }), /too long/);
  assert.match(uploadErrorText(0, 'cannot reach the server'), /cannot reach/);
  for (const word of ['constructor', '__proto__', 'toString', 'hasOwnProperty']) {
    assert.equal(uploadErrorText(400, { error: word }), `${word} (HTTP 400)`);
  }
});

test('filesConfig: uploads and shares are on unless the answer says false', () => {
  assert.deepEqual(filesConfig({ files: { maxBytes: 9, extensions: ['pdf'] } }), { maxBytes: 9, extensions: ['pdf'], uploads: true, shares: true });
  assert.deepEqual(filesConfig({ files: { maxBytes: 9, extensions: [], uploads: false, shares: false } }), { maxBytes: 9, extensions: [], uploads: false, shares: false });
  assert.equal(contactList({ contacts: [{ login: 'c@x', agents: [], noFiles: true }, { login: 'd@x', agents: [] }] }).map((c) => !!c.noFiles).join(), 'true,false');
});

test('voiceConfig: only a well-formed object turns the mic on', () => {
  assert.deepEqual(voiceConfig({ voice: { maxSeconds: 300 } }), { maxSeconds: 300 });
  for (const body of [null, {}, { voice: true }, { voice: { maxSeconds: 0 } }, { voice: { maxSeconds: 601 } }, { voice: { maxSeconds: 1.5 } }, { voice: { maxSeconds: '300' } }]) {
    assert.equal(voiceConfig(body), null, JSON.stringify(body));
  }
  assert.deepEqual(agentList({ agents: [], voice: { maxSeconds: 60 } }).voice, { maxSeconds: 60 });
  assert.equal(agentList({ agents: [] }).voice, null);
});

test('resampledLength is the clip at 16 kHz', () => {
  assert.equal(resampledLength(48000, 48000), 16000);
  assert.equal(resampledLength(44100 * 2, 44100), 32000);
  assert.equal(resampledLength(1, 48000), 1, 'never zero for a clip with a sample');
  assert.equal(resampledLength(16000, 16000), 16000);
  assert.equal(resampledLength(100, 44100), 37, 'rounded up');
  assert.equal(resampledLength(0, 48000), 0);
  assert.equal(resampledLength(10, 0), 0);
  assert.equal(VOICE_MIN_SAMPLES, 1600);
});

test('encodeWAV writes the header the proxy checks, then s16le samples', () => {
  const wav = encodeWAV(new Float32Array([0, 1, -1, 0.5, 2, -2, NaN]));
  const v = new DataView(wav.buffer);
  const ascii = (a, b) => String.fromCharCode(...wav.slice(a, b));
  assert.equal(wav.length, 44 + 14);
  assert.equal(ascii(0, 4), 'RIFF');
  assert.equal(v.getUint32(4, true), wav.length - 8);
  assert.equal(ascii(8, 16), 'WAVEfmt ');
  assert.equal(v.getUint32(16, true), 16);
  assert.equal(v.getUint16(20, true), 1, 'PCM');
  assert.equal(v.getUint16(22, true), 1, 'mono');
  assert.equal(v.getUint32(24, true), 16000);
  assert.equal(v.getUint32(28, true), 32000);
  assert.equal(v.getUint16(32, true), 2);
  assert.equal(v.getUint16(34, true), 16);
  assert.equal(ascii(36, 40), 'data');
  assert.equal(v.getUint32(40, true), 14);
  assert.deepEqual([0, 1, 2, 3, 4, 5, 6].map((i) => v.getInt16(44 + 2 * i, true)), [0, 32767, -32768, 16384, 32767, -32768, 0]);
  assert.equal(encodeWAV(new Float32Array(0)).length, 44);
});

test('insertText puts the text at the cursor with spaces where words would run on', () => {
  assert.deepEqual(insertText('', 0, 0, ' hello '), { value: 'hello', cursor: 5 });
  assert.deepEqual(insertText('Before after', 6, 6, 'mid'), { value: 'Before mid after', cursor: 10 });
  assert.deepEqual(insertText('Before after', 7, 7, 'mid'), { value: 'Before mid after', cursor: 11 });
  assert.deepEqual(insertText('abc', 3, 3, 'x'), { value: 'abc x', cursor: 5 });
  assert.deepEqual(insertText('replace THIS now', 8, 12, 'that'), { value: 'replace that now', cursor: 12 });
  assert.deepEqual(insertText('line\n', 5, 5, 'next'), { value: 'line\nnext', cursor: 9 });
  assert.deepEqual(insertText('abc', undefined, undefined, 'x'), { value: 'abc x', cursor: 5 }, 'no cursor: at the end');
  assert.deepEqual(insertText('abc', 1, 1, '  '), { value: 'abc', cursor: 1 });
});

test('voice words, the clock, the answer and the request time limit', () => {
  assert.equal(voiceErrorText(429, { error: 'busy' }), 'other clips are being transcribed; try again in a moment');
  assert.equal(voiceErrorText(503, { error: 'unavailable' }), 'transcription is unavailable right now');
  assert.equal(voiceErrorText(502, 'bad gateway'), 'bad gateway (HTTP 502)');
  assert.equal(voiceErrorText(400, { error: 'toString' }), 'toString (HTTP 400)');
  assert.equal(clockText(0), '0:00');
  assert.equal(clockText(65.9), '1:05');
  assert.equal(clockText(600), '10:00');
  assert.equal(transcriptOf({ text: '  hi  ' }), 'hi');
  assert.equal(transcriptOf({ text: '' }), '');
  assert.equal(transcriptOf({ text: 'x'.repeat(MAX_MESSAGE + 5) }).length, MAX_MESSAGE);
  for (const junk of [null, 'hi', {}, { text: 7 }]) assert.equal(transcriptOf(junk), null);
  assert.ok(voiceRequestMs(300) > 300000 && voiceRequestMs(600) > voiceRequestMs(300));
});

test('speechText reads the words, not the markup', () => {
  const cases = [
    ['# Title\nBody', 'Title\nBody'],
    ['**bold**, __strong__, *it*, _it_ and ~~gone~~', 'bold, strong, it, it and gone'],
    ['run `make test` now', 'run make test now'],
    ['before\n```go\nfunc main() {}\n```\nafter', `before\n${CODE_SKIPPED}.\nafter`],
    ['open\n~~~\ncode', `open\n${CODE_SKIPPED}.`],
    ['para\n\n    indented()\n    more()\n\nafter', `para\n${CODE_SKIPPED}.\nafter`],
    ['see [the docs](https://example.com/a) and ![a chart](x.png)', 'see the docs and a chart'],
    ['bare https://www.example.org/a/b?c=d and <https://sub.example.net/x>', 'bare example.org and sub.example.net'],
    ['> quoted\n- one\n* two\n1. three', 'quoted\none\ntwo\nthree'],
    ['| a | b |\n|---|:-:|\n| 1 | 2 |', 'a, b\n1, 2'],
    ['above\n---\nbelow', 'above\nbelow'],
    ['snake_case and 2*3*4 stay', 'snake_case and 2*3*4 stay'],
    ['tag <b>bold</b> stays text', 'tag bold stays text'],
    ['zero​width\u0007bell', 'zero width bell'],
    ['', ''],
  ];
  for (const [input, want] of cases) assert.equal(speechText(input), want, input);
  assert.equal(speechText(null), '');
  assert.ok(speechText('x'.repeat(50000)).length <= 20000);
});

test('pickVoice uses on-device voices only', () => {
  const net = { voiceURI: 'n', lang: 'en-US', localService: false, default: true };
  const en = { voiceURI: 'en', lang: 'en-GB', localService: true };
  const de = { voiceURI: 'de', lang: 'de-DE', localService: true };
  const dflt = { voiceURI: 'fr', lang: 'fr-FR', localService: true, default: true };
  assert.equal(pickVoice([net], '', 'en'), null);
  assert.equal(pickVoice([], '', 'en'), null);
  assert.equal(pickVoice('junk', '', 'en'), null);
  assert.equal(pickVoice([net, en, de], 'n', 'en'), en, 'a saved network voice is not used');
  assert.equal(pickVoice([net, en, de], 'de', 'en'), de, 'the saved choice first');
  assert.equal(pickVoice([net, en, de, dflt], '', 'en'), dflt, 'then the default');
  assert.equal(pickVoice([net, de, en], '', 'en-US'), en, 'then the page language');
  assert.equal(pickVoice([net, de, en], '', ''), de, 'then the first');
  assert.deepEqual(localVoices([net, en, null, { localService: true }]), [en]);
});

test('speechConfig: the roster server voices, checked', () => {
  const good = { speech: { voice: 'bf_emma', voices: [{ name: 'bf_emma', lang: 'en-GB' }, { name: 'am_adam', lang: 'en-US' }], maxChars: 600 } };
  assert.deepEqual(speechConfig(good), { voice: 'bf_emma', voices: [{ name: 'bf_emma', lang: 'en-GB' }, { name: 'am_adam', lang: 'en-US' }], maxChars: 600 });
  for (const bad of [null, {}, { speech: null }, { speech: { voices: [], maxChars: 600 } }, { speech: { voices: [{ name: 'a' }], maxChars: 50 } },
    { speech: { voices: [{ name: 'a' }], maxChars: 5000 } }, { speech: { voices: [{ name: 'a' }], maxChars: '600' } }, { speech: { voices: 'a', maxChars: 600 } },
    { speech: { voices: [{ name: '<b>' }, { name: 'a b' }, { name: 7 }], maxChars: 600 } }]) {
    assert.equal(speechConfig(bad), null, JSON.stringify(bad));
  }
  // A default the list lacks falls to the first voice; bad entries are dropped.
  const odd = speechConfig({ speech: { voice: 'gone', voices: [{ name: '../x' }, { name: 'ok_1', lang: 'en\nGB' }], maxChars: 100 } });
  assert.deepEqual(odd, { voice: 'ok_1', voices: [{ name: 'ok_1', lang: 'en GB' }], maxChars: 100 });
});

test('pickServerVoice: the saved voice while the tool has it, else the default', () => {
  const cfg = { voice: 'bf_emma', voices: [{ name: 'bf_emma' }, { name: 'am_adam' }], maxChars: 600 };
  assert.equal(pickServerVoice(cfg, 'am_adam'), 'am_adam');
  assert.equal(pickServerVoice(cfg, 'gone'), 'bf_emma');
  assert.equal(pickServerVoice(cfg, ''), 'bf_emma');
  assert.equal(pickServerVoice(null, 'am_adam'), '');
});

test('speechParts: sentences, a short first part, none over the limit', () => {
  assert.deepEqual(speechParts('One. Two! Three?', 600), ['One. Two! Three?']);
  assert.deepEqual(speechParts('', 600), []);
  assert.deepEqual(speechParts('Line one\nline two', 600), ['Line one line two']);
  const s = (n, c) => `${c.repeat(n - 1)}.`;
  const text = [s(150, 'a'), s(100, 'b'), s(300, 'c'), s(250, 'd')].join(' ');
  const parts = speechParts(text, 600);
  assert.deepEqual(parts, [s(150, 'a'), `${s(100, 'b')} ${s(300, 'c')}`, s(250, 'd')]);
  assert.ok([...parts[0]].length <= SPEECH_FIRST);
  // A sentence longer than the limit is cut at a space, or anywhere.
  const long = speechParts(`${'word '.repeat(300)}end.`, 100);
  assert.ok(long.every((p) => [...p].length <= 100 && p === p.trim()), JSON.stringify(long));
  assert.equal(long.join(' '), `${'word '.repeat(300)}end.`.replace(/\s+/g, ' '));
  const solid = speechParts('x'.repeat(250), 100);
  assert.deepEqual(solid.map((p) => p.length), [100, 100, 50]);
  // A long first sentence: the first part is still short.
  const firstLong = speechParts(`${'word '.repeat(100)}end. Next.`, 600);
  assert.ok([...firstLong[0]].length <= SPEECH_FIRST, JSON.stringify(firstLong));
  // A part with nothing to say is dropped.
  assert.deepEqual(speechParts('Hello. --- 😀😀. World.', 600), ['Hello. --- 😀😀. World.']);
  assert.deepEqual(speechParts(`${'a'.repeat(199)}. ${'-'.repeat(150)}`, 200), [`${'a'.repeat(199)}.`]);
  // Code points, not UTF-16 units.
  const emoji = speechParts('𝒜'.repeat(150), 100);
  assert.deepEqual(emoji.map((p) => [...p].length), [100, 50]);
});

test('speakErrorText: the proxy words in the page words', () => {
  assert.match(speakErrorText(429, { error: 'quota' }), /today/);
  assert.match(speakErrorText(503, { error: 'unavailable' }), /server voice is unavailable/);
  assert.match(speakErrorText(403, { error: 'agent' }), /not on your list/);
  assert.equal(speakErrorText(500, { error: 'weird' }), 'weird (HTTP 500)');
});

test('new conversation: the operator\'s manager only, and fixed text', () => {
  const l = (over) => agentList({ tier: 'operator', newConversation: true, agents: [], ...over });
  assert.equal(l({}).newConversation, true);
  assert.equal(l({ tier: 'contact' }).newConversation, false, 'only the operator');
  assert.equal(l({ newConversation: 'yes' }).newConversation, false, 'only true');
  const mgr = { role: 'manager', access: 'message' };
  assert.equal(newConversationOffered(l({}), mgr), true);
  assert.equal(newConversationOffered(l({}), { ...mgr, role: 'worker' }), false);
  assert.equal(newConversationOffered(l({}), { ...mgr, access: 'see' }), false);
  assert.equal(newConversationOffered(l({ tier: 'contact' }), mgr), false);
  assert.equal(newConversationOffered(null, mgr), false);
  assert.equal(newConversationOffered(l({}), null), false);
  for (const w of ['busy', 'in-progress', 'not-running', 'rate-limited', 'not-allowed', 'unavailable', 'failed', 'origin']) {
    assert.ok(!newConversationText(409, { error: w }, 'boss').includes('HTTP'), w);
  }
  assert.equal(newConversationText(500, { error: '<b>own</b>' }, 'boss'), "boss's new conversation could not be started (HTTP 500).");
  assert.equal(newConversationText(500, { error: 'constructor' }, 'boss'), "boss's new conversation could not be started (HTTP 500).");
  assert.match(newConversationText(0, null, 'boss'), /may have started/);
  assert.ok(!newConversationText(200, { error: 'timeout' }, 'boss').includes('HTTP'));
});

test('newConversationOutcome: the change\'s own result, the backup only when it is one', () => {
  assert.equal(newConversationOutcome(200, { state: 'running' }, 'boss'), null);
  assert.equal(newConversationOutcome(0, 'cannot reach the server', 'boss'), null);
  assert.equal(newConversationOutcome(502, 'bad gateway', 'boss'), null);
  assert.equal(newConversationOutcome(200, null, 'boss'), null);
  assert.deepEqual(newConversationOutcome(200, { state: 'ok', backup: '20261019T054104Z-2' }, 'boss'),
    { note: 'boss is on a new conversation. The old one is backup 20261019T054104Z-2: `lever conversation restore 20261019T054104Z-2` on the host puts it back.' });
  for (const backup of [undefined, '', 7, '../x', '20261019T054104Z; rm', '<b>x</b>']) {
    assert.deepEqual(newConversationOutcome(200, { state: 'ok', backup }, 'boss'), { note: 'boss is on a new conversation.' }, String(backup));
  }
  assert.deepEqual(newConversationOutcome(200, { state: 'failed', error: 'failed' }, 'boss'), { error: newConversationText(200, { error: 'failed' }, 'boss') });
  assert.deepEqual(newConversationOutcome(200, { state: 'failed', error: 'in-progress' }, 'boss'), { error: newConversationText(409, { error: 'in-progress' }, 'boss') });
  assert.match(newConversationOutcome(404, { error: 'unknown' }, 'boss').note, /lost track/);
});

test('activityText: text only, controls and bidi gone, the tail kept', () => {
  assert.equal(activityText(null), null);
  assert.equal(activityText({ text: 7 }), null);
  assert.equal(activityText('text'), null);
  assert.deepEqual(activityText({ text: 'a\r\n\tb\u0000c\u001b[0m\u009b\u202ed\u2066e\u200ff' }), { text: 'a\n\tbc[0mdef', truncated: false });
  assert.deepEqual(activityText({ text: 'x', truncated: true }), { text: 'x', truncated: true });
  assert.equal(activityText({ text: 'a\u00adb\u200dc\u{e0041}d' }).text, 'abcd');
  const long = activityText({ text: 'a'.repeat(ACTIVITY_MAX) + 'end' });
  assert.equal(long.text.length, ACTIVITY_MAX);
  assert.ok(long.text.endsWith('end') && long.truncated);
  // A cut never leaves half a surrogate pair at the start.
  const emoji = activityText({ text: '😀'.repeat(ACTIVITY_MAX) });
  assert.ok(!/^[\udc00-\udfff]/.test(emoji.text));
});

test('activityPath and activityOffered', () => {
  assert.equal(activityPath('w-1'), '/lever/api/agents/w-1/activity');
  assert.equal(activityPath('a/../b?c'), '/lever/api/agents/a%2F..%2Fb%3Fc/activity');
  const a = { access: 'message', state: 'running' };
  assert.equal(activityOffered({ tier: 'operator' }, a), true);
  assert.equal(activityOffered({ tier: 'contact' }, a), false);
  assert.equal(activityOffered({ tier: 'operator' }, { ...a, access: 'see' }), false);
  assert.equal(activityOffered({ tier: 'operator' }, { ...a, state: 'no-record' }), false);
  assert.equal(activityOffered(null, a), false);
});

test('activityErrorText: fixed words', () => {
  assert.equal(activityErrorText(409, { error: 'not-running', state: 'stopped' }, 'w1'), 'w1 is not running (stopped)');
  assert.equal(activityErrorText(403, { error: 'not-allowed' }, 'w1'), 'this login may not read the terminal');
  assert.equal(activityErrorText(500, 'boom', 'w1'), 'boom (HTTP 500)');
});

test("thinkingShown: only after the user's own delivered message, while working or pending", () => {
  const mine = { id: '1', dir: 'in', text: 'hi' };
  const reply = { id: '2', dir: 'out', text: 'yo' };
  const odd = { id: '3', dir: 'system', text: 'boss is working' };
  assert.equal(thinkingShown([mine], 'working', false), true);
  assert.equal(thinkingShown([mine], 'idle', true), true, 'pending');
  assert.equal(thinkingShown([mine], 'idle', false), false);
  assert.equal(thinkingShown([mine, reply], 'working', true), false, 'answered');
  assert.equal(thinkingShown([mine, odd], 'working', false), true, 'a row of no known dir is not an answer');
  assert.equal(thinkingShown([{ ...mine, delivery: 'failed' }], 'working', true), false);
  assert.equal(thinkingShown([{ ...mine, delivery: 'pending' }], 'working', false), true);
  assert.equal(thinkingShown([], 'working', true), false);
});

test('pageRestarts: a full page with no id held restarts; a short or overlapping one does not', () => {
  const page = (from, n) => Array.from({ length: n }, (_, i) => ({ id: `m${from + i}` }));
  assert.equal(pageRestarts(page(100, 50), new Set(['m1']), 50), true);
  assert.equal(pageRestarts(page(100, 49), new Set(['m1']), 50), false, 'short: everything new is in it');
  assert.equal(pageRestarts(page(100, 50), new Map([['m149', {}]]), 50), false, 'overlaps a held row');
});
