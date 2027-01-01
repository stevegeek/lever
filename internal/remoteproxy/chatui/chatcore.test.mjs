import test from 'node:test';
import assert from 'node:assert/strict';
import {
  chatWith,
  inFrame,
  ofSite,
  ASLEEP_MS,
  RETRY_WINDOW_MS,
  connectionState,
  connectionText,
  hiddenParts,
  leftover,
  nextRetry,
  retryAfterMs,
  MAX_MESSAGE,
  SPEECH_FIRST,
  pickServerVoice,
  speakErrorText,
  speechConfig,
  speechParts,
  filesConfig,
  sizeText,
  fileCheck,
  downloadPath,
  classify,
  errorText,
  historyItems,
  historyPath,
  roomPath,
  roomList,
  messageItem,
  elsewhere,
  externalLink,
  linkParts,
  deliveryMarks,
  fromName,
  toMe,
  roomTitle,
  twoAgent,
  memberName,
  isMe,
  contactMark,
  roomHandles,
  fullHandles,
  placeholder,
  pairPlace,
  toHint,
  preview,
  askingIn,
  askingText,
  presence,
  presenceText,
  mergeNotes,
  noteParts,
  notesAnswer,
  notesPath,
  receipts,
  segments,
  stateSummary,
  workingLine,
  toMark,
  completeAt,
  completions,
  pickCompletion,
  wholeRoomAsk,
  unresolvedNote,
  hiddenNote,
  hashRoom,
  ROOM_ID,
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
  peerList,
  peerFrame,
  peerLink,
  peerLabel,
  peerFor,
  NO_PEER_ADDRESS,
  chipText,
  badgeText,
  inputView,
  askDraft,
  wakeText,
  WAKE_POLL_MS,
  WAKE_POLLS,
  LIST_MS,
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
  UNVERIFIED,
  unverifiedMark,
  roomStateMark,
  roomStateNote,
  csvTable,
  fileMeta,
  filePagePath,
  fileTag,
  filesOf,
  framePath,
  pageNotice,
  sendBlock,
  uploadName,
  uploadRefusal,
  viewErrorText,
  viewPath,
} from './chatcore.js';

const UUID = '11111111-2222-4333-8444-555555555555';
const rid = (n) => `${UUID}.r${n.toString(16).padStart(32, '0')}`;
const ME = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
const roster = { login: 'op@x', handle: 'op', tier: 'operator' };
const room = (over = {}) => roomList({ rooms: [{ id: rid(1), name: 'core', shape: 'group', canPost: true, members: [{ kind: 'agent', name: 'boss', state: 'running' }, ME], ...over }] })[0];
const m = (over = {}) => messageItem({ id: 'm1', seq: 1, kind: 'msg', fromKind: 'agent', from: 'boss', text: 'hi', time: '2026-12-12T10:00:00Z', ...over });

test('roomList keeps well-formed rooms only, and reads every field as data of unknown shape', () => {
  for (const junk of [null, 'x', 7, {}, { rooms: 'x' }]) assert.equal(roomList(junk), null);
  const l = roomList({ rooms: [
    { id: rid(1), name: 'core\n‮x', shape: 'group', source: 'config', canPost: true, canChange: 'yes', contacts: true, unread: 250,
      members: [{ kind: 'agent', name: 'boss', state: 'running' }, { kind: 'agent', name: 'Bad Name', state: 'running' }, { kind: 'agent', name: 'w1', state: '<b>' },
        { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' }, { kind: 'user', handle: 'Not A Handle', tier: 'root', login: 7 }, { kind: 'robot' }, null],
      last: { id: 'l', seq: 3, fromKind: 'agent', from: 'boss', text: 'last' } },
    { id: rid(1), name: 'again', shape: 'group', members: [] },
    { id: '../x', name: 'bad id', shape: 'group', members: [] },
    { id: rid(2), kind: 'weird', canPost: 1, unread: -3, members: 'x' },
    null, 7,
  ] });
  assert.equal(l.length, 2, 'a repeated or malformed id goes');
  assert.deepEqual(l[0].members, [
    { kind: 'agent', name: 'boss', state: 'running' },
    { kind: 'agent', name: 'w1', state: 'unknown' },
    { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' },
    { kind: 'user', handle: '', tier: '', login: '' },
  ]);
  assert.deepEqual([l[0].name, l[0].shape, l[0].source, l[0].canPost, l[0].canChange, l[0].contacts, l[0].unread], ['core x', 'group', 'config', true, false, true, 100]);
  assert.equal(l[0].last.text, 'last');
  assert.deepEqual([l[1].shape, l[1].source, l[1].canPost, l[1].unread, l[1].members, l[1].last], ['group', '', false, 0, [], null]);
  assert.equal(ROOM_ID.test(rid(9)), true);
  for (const bad of [`${rid(9)}x`, rid(9).toUpperCase(), 'room:core', `${UUID}.r${'0'.repeat(31)}`]) assert.equal(ROOM_ID.test(bad), false, bad);
});

test('roomPath and historyPath: a room id, and paging back by sequence number', () => {
  assert.equal(roomPath(rid(1)), `/lever/api/rooms/${rid(1)}`);
  assert.equal(historyPath(rid(1), 0, 50), `/lever/api/rooms/${rid(1)}/messages?limit=50`);
  assert.equal(historyPath(rid(1), 251, 50), `/lever/api/rooms/${rid(1)}/messages?limit=50&before=251`);
  for (const junk of [-1, 1.5, '3', null]) assert.equal(historyPath(rid(1), junk, 50), `/lever/api/rooms/${rid(1)}/messages?limit=50`, String(junk));
  assert.equal(roomPath('a/../b'), '/lever/api/rooms/a%2F..%2Fb');
});

test('messageItem reads a message as data of unknown shape', () => {
  assert.equal(messageItem(null), null);
  assert.equal(messageItem({ text: 'no id' }), null);
  assert.equal(messageItem({ id: 7 }), null);
  const x = messageItem({ id: 'a', seq: 4, kind: 'system', fromKind: 'agent', from: 'boss', tier: 'contact', mine: 'true', to: ['w1', 'Bad', 'w1', 7, 'op'],
    text: 'hi', time: 't', states: { w1: 'queued', w2: 'odd', 'Bad Name': 'failed', w3: 'skipped' } });
  assert.deepEqual(x, { id: 'a', seq: 4, kind: 'system', fromKind: 'agent', from: 'boss', tier: 'contact', mine: false, to: ['w1', 'op'], text: 'hi', time: 't',
    states: { w1: 'queued', w3: 'skipped' } });
  const y = messageItem({ id: 'b', seq: -1, fromKind: 'root', from: '<b>', tier: 'admin', to: 'w1', states: ['failed'], text: 7 });
  assert.deepEqual([y.seq, y.kind, y.fromKind, y.from, y.tier, y.to, y.states, y.text], [0, '', '', '', '', [], {}, '']);
  assert.deepEqual(historyItems({ messages: [{ id: 'a' }, null, 'x', 7, { text: 'no id' }], more: true }).map((i) => i.id), ['a']);
  for (const junk of [null, undefined, 'x', 3, {}, { messages: 'x' }]) assert.deepEqual(historyItems(junk), []);
});

test('pageMore is true only for exactly true', () => {
  assert.equal(pageMore({ messages: [], more: true }), true);
  for (const junk of [null, undefined, 'x', 3, {}, { more: 'true' }, { more: 1 }, { more: false }]) assert.equal(pageMore(junk), false);
});

test('messageText reads text, and only a string', () => {
  assert.equal(messageText({ text: 'hi' }), 'hi');
  assert.equal(messageText({ msg: 'other field' }), '');
  assert.equal(messageText({ text: { html: '<b>' } }), '');
  assert.equal(messageText(null), '');
});

test('mergeMessages dedupes by id and reports a change of text, number or states', () => {
  const map = new Map();
  assert.equal(mergeMessages(map, [m(), m(), null, { text: 'no id' }]), true);
  assert.equal(map.size, 1);
  assert.equal(mergeMessages(map, [m()]), false);
  assert.equal(mergeMessages(map, [m({ text: 'edited' })]), true);
  assert.equal(mergeMessages(map, [m({ text: 'edited', states: { w1: 'queued' } })]), true);
  assert.equal(mergeMessages(map, [m({ text: 'edited', states: { w1: 'queued' } })]), false);
  assert.equal(mergeMessages(map, [m({ text: 'edited', states: { w1: 'delivered' } })]), true);
  assert.equal(mergeMessages(map, [m({ text: 'edited', states: { w1: 'delivered' }, seq: 2 })]), true);
});

test('messageLength counts characters, not UTF-16 units', () => {
  assert.equal(messageLength('abc'), 3);
  assert.equal(messageLength('a😀b'), 3);
  assert.equal('a😀b'.length, 4);
  assert.equal(messageLength(''), 0);
});

test('sortedMessages orders by sequence number, whatever the time or the arrival order', () => {
  const map = new Map();
  mergeMessages(map, [
    m({ id: 'c', seq: 3, time: '2026-10-02T10:00:00Z' }),
    m({ id: 'b', seq: 2, time: '2026-10-02T10:00:09Z' }),
    m({ id: 'a', seq: 1, time: '2026-10-02T10:00:05Z' }),
    m({ id: 'z', seq: 0, time: '2026-10-01T10:00:00Z' }),
  ]);
  assert.deepEqual(sortedMessages(map).map((x) => x.id), ['z', 'a', 'b', 'c'], 'a row without a number is older than any with one');
});

test('pageRestarts: a newest page past everything held, with more before it, restarts', () => {
  const held = new Map([['a', m({ id: 'a', seq: 100 })]]);
  const page = (from, n) => Array.from({ length: n }, (_, i) => m({ id: `m${from + i}`, seq: from + i }));
  assert.equal(pageRestarts(page(150, 50), held, true), true);
  assert.equal(pageRestarts(page(101, 50), held, true), false, 'it follows on');
  assert.equal(pageRestarts(page(150, 50), held, false), false, 'nothing before it: no hole');
  assert.equal(pageRestarts([], held, true), false);
  // The login's own message, merged from its post's answer, does not cover
  // the hole below it.
  held.set('sent', m({ id: 'sent', seq: 160 }));
  assert.equal(pageRestarts(page(130, 31), held, true), true);
  assert.equal(pageRestarts(page(101, 60), held, true), false);
});

test('classify by who wrote it', () => {
  assert.equal(classify(m()), 'agent');
  assert.equal(classify(m({ fromKind: 'user', mine: true })), 'mine');
  assert.equal(classify(m({ fromKind: 'user' })), 'user');
  assert.equal(classify(m({ fromKind: 'system' })), 'system');
  assert.equal(classify(m({ kind: 'system', fromKind: 'agent' })), 'system');
  assert.equal(classify(m({ fromKind: 'robot' })), 'hidden');
  assert.equal(classify(m({ text: '' })), 'hidden');
  assert.equal(classify(null), 'hidden');
});

test('fromName and toMe', () => {
  assert.equal(fromName(m(), roster), 'boss');
  assert.equal(fromName(m({ from: '' }), roster), 'agent');
  assert.equal(fromName(m({ fromKind: 'user', mine: true }), roster), 'You');
  // R4: a contact reads its own messages under its handle.
  assert.equal(fromName(m({ fromKind: 'user', mine: true }), { ...roster, tier: 'contact', handle: 'alice' }), 'alice (you)');
  assert.equal(fromName(m({ fromKind: 'user', mine: true }), { ...roster, tier: 'contact', handle: '' }), 'You');
  assert.equal(fromName(m({ fromKind: 'system' }), roster), 'Lever');
  assert.equal(fromName(m({ fromKind: 'user', from: 'alice', tier: 'contact' }), roster), 'alice (contact)');
  assert.equal(fromName(m({ fromKind: 'user', from: 'alice', tier: 'contact' }), { ...roster, tier: 'contact' }), 'alice', 'the mark is an operator\'s');
  assert.equal(fromName(m({ fromKind: 'user', from: '', tier: 'contact' }), roster), 'contact (contact)');
  assert.equal(fromName(m({ fromKind: 'user', from: '', tier: 'operator' }), roster), 'operator');
  assert.equal(toMe(m({ to: ['w1', 'op'] }), 'op'), true);
  assert.equal(toMe(m({ to: ['w1'] }), 'op'), false);
  assert.equal(toMe(m({ to: ['op'] }), ''), false, 'no handle, nothing names it');
});

test('deliveryMarks: the person\'s own message, each recipient not reached now', () => {
  const t0 = Date.parse('2026-12-12T10:00:00Z');
  const own = (states) => m({ fromKind: 'user', mine: true, states });
  assert.equal(PENDING_MS, 120000);
  assert.deepEqual(deliveryMarks(own({ w1: 'failed' }), t0, true), [{ text: NOT_DELIVERED, bad: true, late: false }]);
  assert.equal(NOT_DELIVERED, 'not delivered');
  assert.deepEqual(deliveryMarks(own({ w1: 'pending' }), t0 + PENDING_MS, true), [], 'not yet late');
  assert.deepEqual(deliveryMarks(own({ w1: 'pending' }), t0 + PENDING_MS + 1, true), [{ text: NOT_CONFIRMED, bad: false, late: true }]);
  assert.equal(NOT_CONFIRMED, 'delivery not confirmed');
  assert.deepEqual(deliveryMarks(own({ w1: 'delivered' }), t0 + 1e9, true), []);
  assert.deepEqual(deliveryMarks(own({ w2: 'queued', w1: 'skipped' }), t0, false).map((d) => d.text),
    ['w1: not delivered: not running with a fresh session', 'w2: waits until it runs'], 'named, in name order, in a room of more');
  assert.deepEqual(deliveryMarks(own({ w1: 'expired' }), t0, true).map((d) => d.text), ['not delivered: it waited too long']);
  assert.deepEqual(deliveryMarks(m({ states: { w1: 'failed' } }), t0, true), [], 'an agent\'s message carries none');
  assert.deepEqual(deliveryMarks(m({ fromKind: 'user', mine: true, time: 'nope', states: { w1: 'pending' } }), t0 + 1e9, true), [], 'no time, no age');
});

test('room names: a room of more by name, a room of two by its agent, another\'s by agent and person', () => {
  assert.equal(roomTitle(room(), roster), '# core');
  assert.equal(roomTitle(room({ shape: 'group', name: 'plans' }), roster), '# plans');
  const dm = room({ shape: 'direct', name: 'direct', members: [{ kind: 'agent', name: 'w1', state: 'running' }, ME] });
  assert.equal(roomTitle(dm, roster), 'w1');
  assert.equal(twoAgent(dm), 'w1');
  const theirs = room({ shape: 'direct', name: 'direct', canPost: false, members: [{ kind: 'agent', name: 'w1', state: 'running' }, { kind: 'user', handle: 'alice', tier: 'contact', login: 'a@x' }] });
  assert.equal(roomTitle(theirs, roster), 'w1 · alice (contact)');
  assert.equal(twoAgent(theirs), '', 'files, voice and wake are for the login\'s own rooms of two');
  assert.equal(twoAgent(room()), '');
  const mgr = room({ shape: 'agents', name: 'manager room', canPost: false, members: [{ kind: 'agent', name: 'boss', state: 'running' }, { kind: 'agent', name: 'w1', state: 'running' }] });
  assert.equal(roomTitle(mgr, roster), 'boss · w1');
  assert.equal(placeholder(room(), roster), 'Message # core');
  assert.equal(placeholder(dm, roster), 'Message w1');
});

test('toHint: an @ is said first in a room with other people, and another instance\'s agent never reads as one here', () => {
  const reader = { kind: 'user', handle: 'op', tier: 'operator', login: 'op@x' };
  const who = { login: 'op@x', handle: 'op', tier: 'operator', agents: [] };
  const one = { shape: 'group', name: 'lunch', canPost: true, members: [{ kind: 'agent', name: 'boss' }, reader, { kind: 'user', handle: 'alice', tier: 'contact' }] };
  assert.equal(toHint(one, who, 'hello'), 'Goes to boss.');
  assert.match(toHint(one, who, '@alice lunch?'), /^With @name, only the agents you name get it/);
  const pair = (instanceName) => ({ id: 'i.r1', shape: 'group', name: 'hub-0123456789abcdef-0123456789abcdef0123456789abcdef', canPost: true,
    members: [{ kind: 'user', handle: 'op', tier: 'operator', login: 'op@x', me: true }, { kind: 'remote', name: 'boss', instance: 'i', instanceName }] });
  for (const [given, said] of [['lab', 'lab'], ['', 'another instance']]) {
    assert.equal(pairPlace(pair(given), who), said);
    assert.equal(toHint(pair(given), who, ''), `Goes to boss on ${said}. No other agent gets it.`);
    assert.equal(placeholder(pair(given), who), `Message boss on ${said}`);
  }
  assert.equal(toHint(pair('boss'), who, ''), 'Goes to boss. No other agent gets it.', 'an instance named as its agent is said once');
  assert.equal(placeholder(pair('boss'), who), 'Message boss');
  assert.equal(pairPlace({ ...pair('lab'), id: 'c.r1' }, who), '', 'a room a third instance owns is no chat with the agent alone');
});

test('members: "you", agents by name, people by handle or tier, contacts marked', () => {
  assert.equal(isMe(ME, roster), true);
  assert.equal(isMe({ ...ME, login: 'OP@X' }, roster), true, 'a login compares in any case');
  assert.equal(isMe({ ...ME, login: 'other@x' }, roster), false, 'a login decides before a handle');
  assert.equal(isMe({ kind: 'user', handle: 'op', tier: 'operator', login: '' }, roster), true);
  assert.equal(isMe({ kind: 'user', handle: '', tier: 'contact', login: '' }, { login: 'c@x', handle: '', tier: 'contact' }), false);
  assert.equal(memberName(ME, roster), 'you');
  assert.equal(memberName({ kind: 'agent', name: 'w1' }, roster), 'w1');
  assert.equal(memberName({ kind: 'user', handle: 'alice', tier: 'contact' }, roster), 'alice (contact)');
  assert.equal(memberName({ kind: 'user', handle: '', tier: 'contact' }, roster), 'contact (contact)');
  assert.equal(memberName({ kind: 'user', handle: '', tier: 'operator' }, roster), 'operator');
  const r = room({ contacts: true, members: [{ kind: 'agent', name: 'boss', state: 'running' }, ME, { kind: 'user', handle: 'alice', tier: 'contact' }, { kind: 'user', handle: 'bob', tier: 'contact' }, { kind: 'user', handle: '', tier: 'operator' }] });
  assert.equal(contactMark(r), 'alice, bob (contact) read this room.');
  assert.equal(contactMark(room({ contacts: true, members: [ME, { kind: 'user', handle: 'alice', tier: 'contact' }] })), 'alice (contact) reads this room.');
  assert.equal(contactMark(room({ contacts: true, members: [ME] })), 'A contact reads this room.', 'the flag is enough');
  assert.equal(contactMark(room({ contacts: false, members: [ME, { kind: 'user', handle: 'alice', tier: 'contact' }] })), '');
  assert.deepEqual(roomHandles(r, roster), ['boss', 'alice', 'bob'], 'not the reader, not a person without a handle');
});

test('preview: who and the last line, one line', () => {
  assert.equal(preview(room({ last: { id: 'l', fromKind: 'agent', from: 'boss', text: 'a\nb‮c' } }), roster), 'boss: a b c');
  assert.equal(preview(room({ last: { id: 'l', fromKind: 'user', mine: true, text: 'x'.repeat(200) } }), roster).length, 80);
  assert.equal(preview(room(), roster), '');
});

test('segments: chips only for names in to, code as the server skips it, and escapes', () => {
  const seg = (text, to = []) => segments(text, new Set(to)).map((s) => `${s.kind}:${s.text}`);
  assert.deepEqual(seg('hi @bob and @carl', ['bob']), ['text:hi ', 'mention:@bob', 'text: and @carl']);
  assert.deepEqual(seg('@Bob', ['bob']), ['mention:@Bob'], 'to is compared in lower case, the text kept as written');
  assert.deepEqual(seg('a `@bob` b', ['bob']), ['text:a ', 'code:@bob', 'text: b']);
  assert.deepEqual(seg('a ``x`y`` b'), ['text:a ', 'code:x`y', 'text: b']);
  assert.deepEqual(seg('`unpaired @bob', ['bob']), ['text:`unpaired ', 'mention:@bob']);
  assert.deepEqual(seg('x\n```js\n@bob\n```\n@bob', ['bob']), ['text:x', 'block:@bob', 'mention:@bob']);
  assert.deepEqual(seg('```\nnever closed\n@bob', ['bob']), ['block:never closed\n@bob']);
  assert.deepEqual(seg('```\n```'), ['block:']);
  assert.deepEqual(seg('\\@bob is not one', ['bob']), ['text:@bob is not one'], 'the backslash is not shown');
  assert.deepEqual(seg('`\\@bob`'), ['code:\\@bob'], 'code is shown as written');
  assert.deepEqual(seg('mail a@bob.com', ['bob']), ['text:mail a@bob.com']);
  assert.deepEqual(seg('@ci-fixer-, go', ['ci-fixer']), ['mention:@ci-fixer', 'text:-, go']);
  assert.deepEqual(seg(''), []);
});

test('agents of other instances: the plain name when nobody else has it, else the full one', () => {
  const A = '22222222-2222-4222-8222-222222222222';
  const B = '33333333-3333-4333-8333-333333333333';
  const remote = (name, instance, instanceName) => ({ kind: 'agent', name, instance, instanceName });
  const r = room({ members: [ME, { kind: 'agent', name: 'boss' }, { kind: 'user', handle: 'alice', tier: 'operator' },
    remote('boss', A, 'lab'), remote('alice', A, 'lab'), remote('coder', A, 'lab'), remote('dev', A, 'lab'), remote('dev', B, ''), remote('w', B, 'Not a name')] });
  assert.deepEqual(roomHandles(r, roster), ['boss', 'alice', 'boss@lab', 'alice@lab', 'coder', 'dev@lab', 'dev@3333333333334333', 'w']);
  assert.deepEqual(fullHandles(r), ['boss@lab', 'alice@lab', 'coder@lab', 'dev@lab', 'dev@3333333333334333', 'w@3333333333334333']);
  const words = room({ members: [ME, remote('operator', A, 'lab'), remote('all', A, 'lab'), remote('bot', A, 'lab')] });
  assert.deepEqual(roomHandles(words, roster), ['operator@lab', 'all@lab', 'bot'], 'a word for someone here never names one alone');
  // The long form completes from the second "@" on.
  assert.deepEqual(completeAt('ask @coder@', 11), { start: 4, prefix: 'coder@' });
  assert.deepEqual(completeAt('@coder@la', 9), { start: 0, prefix: 'coder@la' });
  assert.deepEqual(completions(fullHandles(r), 'coder@'), ['coder@lab']);
  assert.deepEqual(completions(fullHandles(r), 'dev@3'), ['dev@3333333333334333']);
  assert.deepEqual(pickCompletion('ask @coder@l now', 12, { start: 4, prefix: 'coder@l' }, 'coder@lab'), { value: 'ask @coder@lab now', cursor: 14 });
  for (const v of ['x@coder@la', '@a@b@c', '@@b', '@a@@b', '`@coder@la']) assert.equal(completeAt(v, v.length), null, v);
  // A message's addressees keep both forms, nothing else.
  assert.deepEqual(messageItem({ id: 'x', to: ['boss', 'dev@lab', 'a@b@c', 'x@y.org', 7] }).to, ['boss', 'dev@lab']);
});

test('segments: a chip for an agent of another instance, in either form, only when addressed', () => {
  const seg = (text, to = []) => segments(text, new Set(to)).map((s) => (s.kind === 'mention' ? `${s.text}=${s.name}` : s.text));
  assert.deepEqual(seg('@dev hi', ['dev@lab']), ['@dev=dev@lab', ' hi']);
  assert.deepEqual(seg('hi @Dev@Lab.', ['dev@lab']), ['hi ', '@Dev@Lab=dev@lab', '.']);
  assert.deepEqual(seg('@dev and @dev@lab', ['dev', 'dev@lab']), ['@dev=dev', ' and ', '@dev@lab=dev@lab']);
  // Never claimed: not addressed, another instance, one of two, a longer run, code.
  for (const [text, to] of [['@dev@lab', []], ['@dev@far', ['dev@lab']], ['@dev@far', ['dev']], ['@dev', ['dev@lab', 'dev@far']],
    ['@dev@lab-', ['dev@lab']], ['@dev@lab@x', ['dev@lab']], ['a@dev@lab', ['dev@lab']], ['@de', ['dev@lab']]]) assert.deepEqual(seg(text, to), [text], text);
  assert.equal(segments('`@dev@lab`', new Set(['dev@lab']))[0].kind, 'code');
});

test('segments: someone here named in full by another instance gets a chip', () => {
  const A = '22222222-2222-4222-8222-222222222222';
  const r = room({ members: [ME, { kind: 'agent', name: 'boss' }, { kind: 'agent', name: 'dev', instance: A, instanceName: 'Lab' }] });
  const far = { fromKind: 'remote', instance: 'Other' };
  const seg = (m, text, to) => segments(text, new Set(to), elsewhere(m, r)).map((s) => (s.kind === 'mention' ? `${s.text}=${s.name}` : s.text));
  assert.deepEqual(seg(far, '@Me@hub and @boss@hub: hi', ['me', 'boss']), ['@Me@hub=me', ' and ', '@boss@hub=boss', ': hi']);
  // Not one that was not addressed, nor one of another instance by any of its names.
  for (const [text, to] of [['@me@hub', ['boss']], ['@me@lab', ['me']], ['@me@2222222222224222', ['me']]]) assert.deepEqual(seg(far, text, to), [text]);
  // A message written here names only others in full.
  assert.deepEqual(seg({ fromKind: 'agent', from: 'boss' }, '@me@hub', ['me']), ['@me@hub']);
  // The two instances may call each other the same.
  assert.deepEqual(seg({ fromKind: 'remote', instance: 'Lab' }, '@me@lab', ['me']), ['@me@lab=me']);
  assert.equal(elsewhere({ fromKind: 'remote', instance: '' }, null).size, 0);
});

test('the completer: where a name may start, which names, and the pick', () => {
  assert.deepEqual(completeAt('ask @', 5), { start: 4, prefix: '' });
  assert.deepEqual(completeAt('ask @bo', 7), { start: 4, prefix: 'bo' });
  assert.deepEqual(completeAt('@bo', 3), { start: 0, prefix: 'bo' });
  assert.deepEqual(completeAt('ask @bo later', 7), { start: 4, prefix: 'bo' });
  for (const [v, c] of [['a@bo', 4], ['x_@b', 4], ['\\@b', 3], ['ask @bo ', 8], ['ask', 3], ['é@b', 3]]) assert.equal(completeAt(v, c), null, v);
  assert.deepEqual(completions(['boss', 'w1', 'Bob', 'bobby'], 'bo'), ['boss', 'Bob', 'bobby']);
  // R1: a name typed in full stays, first, so Enter keeps it.
  assert.deepEqual(completions(['boss', 'w1'], 'boss'), ['boss']);
  assert.deepEqual(completions(['bench-12', 'bench-1', 'bench-10'], 'bench-1'), ['bench-1', 'bench-12', 'bench-10']);
  assert.deepEqual(completions(['Bench-1', 'bench-12'], 'bench-1'), ['Bench-1', 'bench-12'], 'compared in lower case');
  // No names inside code: a code span or fenced block, closed or still open.
  for (const [v, c] of [['`@bo', 4], ['see `x @bo', 10], ['```\n@bo', 7], ['~~~\nx\n@bo', 9], ['```@bo', 6]]) assert.equal(completeAt(v, c), null, v);
  for (const [v, c, start] of [['`x` @bo', 7, 4], ['```\ncode\n```\n@bo', 16, 13], ['``a`b`` @b', 10, 8]]) assert.deepEqual(completeAt(v, c), { start, prefix: v.slice(start + 1, c) }, v);
  assert.equal(completions(Array.from({ length: 20 }, (_, i) => `a${i}`), '').length, 8);
  assert.deepEqual(pickCompletion('ask @bo', 7, { start: 4, prefix: 'bo' }, 'boss'), { value: 'ask @boss ', cursor: 10 });
  assert.deepEqual(pickCompletion('ask @bo now', 7, { start: 4, prefix: 'bo' }, 'boss'), { value: 'ask @boss now', cursor: 9 });
});

test('the words around a post: the whole-room question, unresolved names, the hidden line', () => {
  // S1/R6: from the server's refusal, never from the page's reading of the text.
  assert.equal(wholeRoomAsk({ error: 'unknown_mention', first: 'ci-fixr', handles: ['boss', 'ci-fixer'] }),
    'No member is called ci-fixr. Members here: boss, ci-fixer. Send to the whole room?');
  assert.equal(wholeRoomAsk({ first: 'Dev', handles: ['boss', 'dev@lab', 'dev@far'] }), 'More than one agent here is called Dev: write @dev@lab or @dev@far. Send to the whole room?');
  assert.equal(wholeRoomAsk({ first: 'dev@x', handles: ['dev@lab'] }), 'No member is called dev@x. Members here: dev@lab. Send to the whole room?');
  assert.equal(wholeRoomAsk({ first: 'ci-fixr\u202e\u202d x', handles: [] }), 'No member is called ci-fixr x. Send to the whole room?', 'the name is one line of text');
  assert.equal(wholeRoomAsk({ first: 'x'.repeat(100) }), `No member is called ${'x'.repeat(64)}. Send to the whole room?`);
  assert.equal(wholeRoomAsk({ handles: ['<b>', 7, 'w1'] }), 'The message starts with a name that is no member here. Members here: w1. Send to the whole room?');
  for (const junk of [null, 'text', {}, { first: 7, handles: 'x' }]) assert.equal(wholeRoomAsk(junk), 'The message starts with a name that is no member here. Send to the whole room?');
  assert.equal(unresolvedNote({ unresolved: ['property'] }), 'No member is called property: it was sent as plain text.');
  assert.equal(unresolvedNote({ unresolved: ['a', 'b'] }), 'No member is called a, b: they were sent as plain text.');
  for (const junk of [null, {}, { unresolved: 'x' }, { unresolved: [7, ''] }]) assert.equal(unresolvedNote(junk), '');
  assert.match(hiddenNote('operator'), /^Older messages are hidden: they are from before the history was cleared or the room was last reopened, were signed with a key this instance has forgotten/);
  assert.match(hiddenNote('contact'), /before you joined/);
  for (const tier of ['operator', 'contact']) assert.doesNotMatch(hiddenNote(tier), /no longer uses/);
});

test('hashRoom takes only a room id', () => {
  assert.equal(hashRoom(`#room=${rid(3)}`), rid(3));
  for (const bad of ['', '#room=', '#room=../x', `#room=${rid(3)}&x`, `#agent=${rid(3)}`, null, 7]) assert.equal(hashRoom(bad), '', String(bad));
});

test("thinkingShown: only after the user's own delivered message, while working or pending", () => {
  const mine = m({ id: '1', fromKind: 'user', mine: true, text: 'hi' });
  const reply = m({ id: '2', text: 'yo' });
  const odd = m({ id: '3', fromKind: 'system', text: 'boss is working' });
  assert.equal(thinkingShown([mine], 'working', false), true);
  assert.equal(thinkingShown([mine], 'idle', true), true, 'pending');
  assert.equal(thinkingShown([mine], 'idle', false), false);
  assert.equal(thinkingShown([mine, reply], 'working', true), false, 'answered');
  assert.equal(thinkingShown([mine, odd], 'working', false), true, 'a system line is not an answer');
  for (const st of ['failed', 'expired', 'skipped']) assert.equal(thinkingShown([{ ...mine, states: { boss: st } }], 'working', true), false, st);
  assert.equal(thinkingShown([{ ...mine, states: { boss: 'pending' } }], 'working', false), true);
  assert.equal(thinkingShown([], 'working', true), false);
});

test('agentList keeps only what the page may show', () => {
  const l = agentList({ login: 'c', handle: 'cee', tier: 'contact', userId: 'u', console: '/agents', agents: [
    { name: 'w1', role: 'worker', access: 'message', canMessage: true, state: 'running', activity: 'working', id: 'a1', unread: 3, label: 'x‮y', terminal: '/t' },
    { name: 'w2', role: 'worker', access: 'see', state: 'weird', id: 'leak', activity: 'working' },
    { name: 7, access: 'message', state: 'running' },
    { name: '', access: 'message', state: 'running' },
    { name: 'w4', access: 'admin', state: 'running' },
    null,
    'w5',
    { name: 'w1', access: 'message', state: 'error' },
  ] });
  assert.equal(l.agents.length, 2, 'junk rows and a repeated name go');
  assert.deepEqual(l.agents[0], { name: 'w1', role: 'worker', access: 'message', state: 'running', label: 'x y', activity: 'working' });
  assert.deepEqual(l.agents[1], { name: 'w2', role: 'worker', access: 'see', state: 'unknown', label: '' });
  assert.deepEqual([l.login, l.handle, l.tier], ['c', 'cee', 'contact']);
  assert.equal('userId' in l || 'console' in l, false);
  assert.equal(agentList({ handle: 'Not A Handle', agents: [] }).handle, '');
  for (const junk of ['nope', null, 7, {}, { agents: 'x' }]) assert.equal(agentList(junk), null);
});

test('agentList reads every field as data of unknown shape', () => {
  const row = (over) => agentList({ tier: 'operator', agents: [{ name: 'w', access: 'message', state: 'running', ...over }] }).agents[0];
  assert.equal(row({ role: 'manager' }).role, 'manager');
  assert.equal(row({ role: 'admin' }).role, 'worker');
  assert.equal(row({ activity: 'thinking' }).activity, '', 'only the page\'s three activity words');
  assert.equal(row({ state: 'stopped', activity: 'working' }).activity, '', 'activity belongs to a running agent');
  assert.equal(row({ label: 'a'.repeat(80) }).label.length, 60);
  assert.equal(row({ label: { x: 1 } }).label, '');
  assert.equal(agentList({ tier: 'root', agents: [] }).tier, 'contact', 'only "operator" earns the operator view');
  for (const s of ['running', 'starting', 'suspended', 'stopped', 'error', 'no-record', 'not-fresh', 'unknown']) assert.equal(row({ state: s }).state, s);
});

test('sendErrorText: fixed words, else the answer as text', () => {
  assert.match(sendErrorText(409, { error: 'key-reused' }), /Send again/);
  assert.match(sendErrorText(409, { error: 'conflict' }), /room changed/);
  assert.match(sendErrorText(403, { error: 'not-allowed' }), /may not post in this room/);
  assert.match(sendErrorText(429, { error: 'rate' }), /too many messages this hour/);
  assert.equal(sendErrorText(409, { error: 'not-fresh' }), 'not-fresh (HTTP 409)', 'a word the proxy never sends now');
  assert.equal(sendErrorText(400, { error: 'bad-text' }), 'the message holds an invisible or control character');
  assert.equal(sendErrorText(400, { error: 'empty' }), 'the message is empty');
  assert.match(sendErrorText(400, { error: 'bad-key' }), /message key/);
  assert.equal(sendErrorText(403, { error: 'forbidden' }), 'forbidden (HTTP 403)', 'no word the broker never sends');
  assert.equal(sendErrorText(400, { error: 'weird' }), 'weird (HTTP 400)');
  assert.equal(sendErrorText(500, { error: 'constructor' }), 'constructor (HTTP 500)', 'no word from the prototype');
  assert.equal(sendErrorText(0, 'no answer in time'), 'no answer in time');
});

test('errorText prefers the hub message and bounds it', () => {
  // The hub's error shapes; a 401 is always a front's.
  assert.equal(errorText(400, { error: { code: 'validation', message: 'too long' } }), 'too long (HTTP 400)');
  assert.equal(errorText(401, { error: 'authentication required' }), 'sign-in is needed again: reload the page (HTTP 401)');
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
  const w = (state) => ({ name: 'deal-3', role: 'worker', access: 'message', state });
  assert.deepEqual(inputView(w('stopped'), true, 'contact'), { input: false, note: '', ask: true, wake: false });
  assert.equal(inputView(w('stopped'), false, 'contact').ask, false);
  assert.deepEqual(inputView(w('suspended'), true, 'contact'), { input: true, note: 'asleep – your message wakes it', ask: false, wake: true });
  assert.deepEqual(inputView(w('stopped'), true, 'operator'), { input: true, note: 'asleep – your message wakes it', ask: false, wake: true });
  // An agent the list does not hold is never woken from the page: no promise of it.
  assert.deepEqual(inputView({ ...w('suspended'), unlisted: true }, true, 'operator'), { input: true, note: 'asleep – your message waits until it runs', ask: false, wake: false });
  // No tier given reads as a contact: the narrower view.
  assert.equal(inputView(w('stopped'), true).wake, false);
});

test('inputView follows the spec table', () => {
  const w = (state, extra = {}) => ({ name: 'deal-3', role: 'worker', access: 'message', state, ...extra });
  assert.deepEqual(inputView(w('running'), true), { input: true, note: '', ask: false, wake: false });
  assert.deepEqual(inputView(w('starting'), true), { input: true, note: 'starting – your message waits until it runs', ask: false, wake: false });
  for (const s of ['suspended', 'stopped']) {
    assert.deepEqual(inputView(w(s), true, 'operator'), { input: true, note: 'asleep – your message wakes it', ask: false, wake: true });
  }
  for (const s of ['error', 'no-record', 'not-fresh']) {
    assert.deepEqual(inputView(w(s), true), { input: false, note: '', ask: true, wake: false });
    // A contact who may not message the manager gets no button.
    assert.equal(inputView(w(s), false).ask, false);
  }
  for (const s of ['suspended', 'stopped', 'error', 'no-record', 'not-fresh']) {
    assert.deepEqual(inputView({ name: 'boss', role: 'manager', access: 'message', state: s }, true),
      { input: false, note: 'the assistant is offline', ask: false, wake: false });
  }
  assert.deepEqual(inputView({ name: 'boss', role: 'manager', access: 'message', state: 'running' }, true).input, true);
  for (const s of ['unknown', 'weird', undefined]) {
    assert.deepEqual(inputView(w(s), true), { input: false, note: 'state unknown – retrying', ask: false, wake: false });
  }
  assert.deepEqual(inputView(null, true), { input: false, note: 'state unknown – retrying', ask: false, wake: false });
});

test('badges, titles, chips, drafts', () => {
  assert.equal(badgeText(0), '');
  assert.equal(badgeText(1), '1');
  assert.equal(badgeText(98), '98');
  assert.equal(badgeText(99), '99');
  assert.equal(badgeText(100), '99+');
  assert.equal(badgeText(undefined), '');
  assert.equal(badgeText('5'), '');
  assert.equal(chipText({ state: 'running', activity: 'waiting' }), 'waiting');
  assert.equal(chipText({ state: 'running', activity: 'question' }), 'waiting for an answer in its terminal');
  assert.equal(chipText({ state: 'running', activity: 'refused' }), 'Claude login refused');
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

test('filesConfig: only a well-formed object turns files on; each switch only by true', () => {
  assert.deepEqual(filesConfig({ files: { maxBytes: 100, extensions: ['pdf', 'BAD', '.x', 'xlsm', 7], uploads: true, scripts: 'yes' } }), { maxBytes: 100, extensions: ['pdf', 'xlsm'], uploads: true, scripts: false });
  for (const body of [{}, { files: null }, { files: { maxBytes: 0, extensions: [] } }, { files: { maxBytes: '5', extensions: [] } }, { files: { maxBytes: 5 } }]) {
    assert.equal(filesConfig(body), null, JSON.stringify(body));
  }
  assert.equal(agentList({ agents: [] }).files, null);
});

test('messageItem keeps a message\'s well-formed files, and what may be opened', () => {
  const m = (files, over = {}) => messageItem({ id: 'm1', kind: 'msg', fromKind: 'agent', from: 'boss', text: '', files, ...over });
  assert.deepEqual(filesOf(m([
    { n: 0, name: 'a\n\u202eb.html', size: 5, kind: 'page', preview: true }, { n: 0, name: 'twice' }, { n: 8, name: 'x' }, { n: '1' }, null,
    { n: 2, name: '', size: -1, kind: 'constructor', preview: true }, { n: 3, name: 'c.pdf', size: 1, kind: 'pdf', preview: true }, { n: 4, name: 'd.csv', size: 1, kind: 'csv', preview: 'true' },
  ])), [
    { n: 0, name: 'a b.html', size: 5, kind: 'page', open: true }, { n: 2, name: 'file', size: 0, kind: 'other', open: false },
    { n: 3, name: 'c.pdf', size: 1, kind: 'pdf', open: false }, { n: 4, name: 'd.csv', size: 1, kind: 'csv', open: false },
  ]);
  const one = [{ n: 0, name: 'a.png', size: 1, kind: 'image', preview: true }];
  assert.equal(filesOf(m(one, { previewsOff: true }))[0].open, false);
  assert.equal(classify(m(one)), 'agent', 'files alone are a message');
  assert.equal(classify(m([])), 'hidden');
  assert.equal(preview({ last: m(one) }, null), 'boss: a.png');
  const map = new Map();
  mergeMessages(map, [m(one)]);
  assert.equal(mergeMessages(map, [m(one)]), false);
  assert.equal(mergeMessages(map, [m([{ ...one[0], preview: false }])]), true);
});

test('the addresses of a file are built from its room, message and number', () => {
  const room = rid(1);
  const m = { id: 'a/../b', seq: 7 };
  assert.equal(downloadPath(room, m, 2), `/lever/api/rooms/${room}/messages/a%2F..%2Fb/files/2`);
  assert.equal(viewPath(room, m, 2), `/lever/api/rooms/${room}/messages/a%2F..%2Fb/files/2/view`);
  assert.equal(framePath(room, m, 2), `/lever/view/${room}/a%2F..%2Fb/2`);
  assert.equal(filePagePath(room, m, 2), `/lever/file/${room}/a%2F..%2Fb/2#7`);
});

test('sizeText, fileMeta and fileTag', () => {
  assert.deepEqual([512, 2048, 25 * 1048576, 1.55 * 1048576].map(sizeText), ['512 B', '2 KB', '25 MB', '1.6 MB']);
  assert.equal(fileMeta({ kind: 'csv', size: 2048 }), 'Table · 2 KB');
  assert.equal(fileMeta({ kind: 'other', size: 1 }), '1 B');
  assert.deepEqual(['a.html', 'a.tar.gz', 'noext', 'a.numbers'].map(fileTag), ['HTML', 'GZ', 'FILE', 'FILE']);
});

test('uploadName: the server\'s letters, and no name twice', () => {
  assert.equal(uploadName('image.png', []), 'image.png');
  assert.equal(uploadName('image.png', ['image.png', 'image-2.png']), 'image-3.png');
  assert.equal(uploadName('\u00fcber uns (1).pdf', []), '_ber uns _1_.pdf');
  assert.equal(uploadName('.env', []), '_env');
  assert.equal(uploadName('\u{1f600}', []), '_');
  assert.equal(uploadName('...', []), '_');
  const long = uploadName(`${'a'.repeat(300)}.pdf`, []);
  assert.equal(long.length, 120);
  assert.equal(uploadName(`${'a'.repeat(300)}.pdf`, [long]), `${'a'.repeat(114)}-2.pdf`);
});

test('fileCheck refuses a file before any request', () => {
  const cfg = { maxBytes: 25 * 1048576, extensions: ['pdf', 'xlsm'] };
  assert.equal(fileCheck({ name: 'a.PDF', size: 10 }, cfg), '');
  assert.equal(fileCheck({ name: 'a.pdf', size: 61 * 1048576 }, cfg), 'Too big: 61 MB, the limit is 25 MB');
  assert.equal(fileCheck({ name: 'a.exe', size: 1 }, cfg), "Can't send .exe files");
  assert.match(fileCheck({ name: 'noext', size: 1 }, cfg), /no type/);
  assert.match(fileCheck({ name: 'a.pdf', size: 0 }, cfg), /empty/);
});

test('uploadRefusal: fixed words, and whether another try can help', () => {
  assert.deepEqual(uploadRefusal(413, { error: 'too-large' }), { why: 'This file is too big', final: true });
  assert.equal(uploadRefusal(429, { error: 'rate' }).final, false);
  assert.deepEqual(uploadRefusal(0, 'cannot reach the server'), { why: 'Not uploaded: cannot reach the server', final: false });
  for (const word of ['constructor', '__proto__', 'toString']) assert.equal(uploadRefusal(400, { error: word }).why, `Not uploaded: ${word} (HTTP 400)`);
});

test('sendBlock: an upload under way or failed holds the message, a refused file does not', () => {
  assert.equal(sendBlock([]), '');
  assert.equal(sendBlock(['ready', 'refused']), '');
  assert.match(sendBlock(['up', 'failed']), /when the file is uploaded/);
  assert.match(sendBlock(['up', 'queued', 'ready']), /the 2 files are/);
  assert.match(sendBlock(['failed', 'ready']), /A file did not upload/);
  assert.match(sendBlock(['failed', 'failed']), /^2 files did not/);
});

test('csvTable: quotes, line ends, the separator, and the limits', () => {
  assert.deepEqual(csvTable('a,b\r\n"x, ""y""\nz",2\n\n,\n', 10, 10), { rows: [['a', 'b'], ['x, "y"\nz', '2'], ['', '']], total: 3, cols: 2, wide: false });
  assert.deepEqual(csvTable('"a;b";c\n1,5;2', 10, 10).rows, [['a;b', 'c'], ['1,5', '2']]);
  assert.deepEqual(csvTable('a\tb', 10, 10).rows, [['a', 'b']]);
  assert.deepEqual(csvTable('1,2,3\n4\n5', 2, 2), { rows: [['1', '2'], ['4']], total: 3, cols: 2, wide: true });
  assert.deepEqual(csvTable('', 2, 2), { rows: [], total: 0, cols: 0, wide: false });
  assert.deepEqual(csvTable('"open', 2, 2).rows, [['open']]);
});

test('pageNotice and viewErrorText', () => {
  assert.equal(pageNotice('w1', true), "This page was made by w1 and can run scripts. It can't see your login or this chat. Don't type passwords into it.");
  assert.doesNotMatch(pageNotice('w1', false), /script/);
  assert.match(viewErrorText(410, { error: 'gone' }), /30 days/);
  assert.match(viewErrorText(413, { error: 'too-large' }), /Download/);
  assert.match(viewErrorText(0, 'cannot reach the server'), /cannot reach/);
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

test('the agent list keeps the new conversation flag for the operator only', () => {
  const l = (over) => agentList({ tier: 'operator', newConversation: true, agents: [], ...over });
  assert.equal(l({}).newConversation, true);
  assert.equal(l({ tier: 'contact' }).newConversation, false, 'only the operator');
  assert.equal(l({ newConversation: 'yes' }).newConversation, false, 'only true');
});


test('toMark: the server\'s recipients when the page drew no chip for one (S1)', () => {
  const core = { members: [{ kind: 'agent', name: 'boss' }, { kind: 'agent', name: 'w1' }, { kind: 'agent', name: 'ci-fixer' }, { kind: 'user', handle: 'op' }] };
  const m = (to) => ({ to });
  assert.equal(toMark(m(['w1']), core, new Set()), 'to: w1', 'addressed, no chip: named');
  assert.equal(toMark(m(['w1']), core, new Set(['w1'])), '', 'the chip says it');
  assert.equal(toMark(m(['w1', 'ci-fixer']), core, new Set(['w1'])), 'to: w1, ci-fixer');
  assert.equal(toMark(m(['boss', 'w1', 'ci-fixer']), core, new Set()), '', 'every agent: the whole room needs no mark');
  assert.equal(toMark(m([]), core, new Set()), '');
  assert.equal(toMark(m(['op']), core, new Set()), '', 'a person addressed is not an agent left without a chip');
  assert.equal(toMark(m(['w1']), null, new Set()), '');
  const joint = { members: [...core.members, { kind: 'remote', name: 'dev', instance: '22222222-2222-4222-8222-222222222222', instanceName: 'lab' }] };
  assert.equal(toMark(m(['dev@lab']), joint, new Set()), 'to: dev@lab', 'an agent of another instance with no chip is named');
  assert.equal(toMark(m(['dev@lab']), joint, new Set(['dev@lab'])), '');
});

test('a remote message (an agent of another instance) shows with its instance, as plain text', () => {
  const r = (over = {}) => m({ fromKind: 'remote', from: 'planner', instance: 'acme', ...over });
  assert.equal(classify(r()), 'remote');
  assert.equal(fromName(r(), null), 'planner (acme)');
  assert.equal(r().instance, 'acme');
  // Without an agent name or an instance name it is not shown.
  assert.equal(classify(r({ instance: '' })), 'hidden');
  assert.equal(classify(r({ instance: 'ac‮me' })), 'hidden');
  assert.equal(classify(r({ instance: '<b>x</b>' })), 'hidden');
  assert.equal(classify(r({ from: 'Not A Name' })), 'hidden');
  // The instance is read for a remote message only: another kind of
  // message carries none, so a local agent cannot pass as one.
  assert.equal(m({ fromKind: 'agent', from: 'planner', instance: 'acme' }).instance, undefined);
  assert.equal(classify(m({ fromKind: 'agent', from: 'planner', instance: 'acme' })), 'agent');
  // A remote message never counts as the reader's own.
  assert.notEqual(classify(r({ mine: true })), 'mine');
});

test('a remote message from a person shows its login and instance; the operator mark comes from the tier only', () => {
  const p = (over = {}) => m({ fromKind: 'remote', from: '', person: 'boss@x.org', instance: 'acme', ...over });
  assert.equal(classify(p()), 'remote');
  assert.equal(fromName(p(), null), 'boss@x.org (acme)');
  assert.equal(p().person, 'boss@x.org');
  // Both an agent and a person, or neither, is not shown.
  assert.equal(classify(p({ from: 'planner' })), 'hidden');
  assert.equal(classify(p({ person: '' })), 'hidden');
  // A login with white space, control or format characters is not shown.
  for (const bad of ['a b@x', 'a\u202eb@x', 'a\nb@x', 'a\u200db@x']) assert.equal(classify(p({ person: bad })), 'hidden', bad);
  // A long login is cut, so the instance's name stays on the line; a blank
  // character in one is made visible.
  const long = 'b'.repeat(240) + '@x.org';
  assert.equal(fromName(p({ person: long }), null), 'b'.repeat(63) + '\u2026 (acme)');
  assert.equal(p({ person: long }).person, long);
  assert.equal(fromName(p({ person: 'b'.repeat(64) }), null), 'b'.repeat(64) + ' (acme)');
  assert.equal(fromName(p({ person: 'boss\u2800@x.org' }), null), 'boss_@x.org (acme)');
});

test('externalLink: only http(s) with a host; an international host in its ASCII form; credentials noted', () => {
  assert.deepEqual(externalLink('https://example.com/a?b=1#c'), { href: 'https://example.com/a?b=1#c', host: 'example.com', creds: false, idn: false });
  assert.equal(externalLink('HTTP://EXAMPLE.COM').href, 'http://example.com/');
  for (const bad of ['javascript:alert(1)', 'data:text/html,x', 'ftp://x.org', 'mailto:a@b.c', 'file:///etc/passwd', '//example.com', 'http://', 'https:// example.com', 'https://exa\u202emple.com', 'https://a.com/\u200d', '', null, undefined, 5, 'https://' + 'a'.repeat(2100)]) {
    assert.equal(externalLink(bad), null, String(bad).slice(0, 40));
  }
  const idn = externalLink('https://\u0430pple.com/x');
  assert.equal(idn.idn, true);
  assert.equal(idn.host, 'xn--pple-43d.com');
  assert.equal(idn.href, 'https://xn--pple-43d.com/x');
  // Backslashes and a lookalike after an at sign: the address shown is the one the browser opens.
  assert.equal(externalLink('https:\\\\evil.example/x'), null);
  assert.equal(externalLink('https://b\u00fccher.de\\@evil.example/').idn, true);
  assert.equal(externalLink('https://xn--pple-43d.com/').idn, true);
  assert.equal(externalLink('https://example.com/').idn, false);
  const creds = externalLink('https://user:pw@evil.test/x');
  assert.equal(creds.creds, true);
  assert.equal(creds.host, 'evil.test');
});

test('linkParts finds addresses in text, without the sentence marks around them', () => {
  const kinds = (t) => linkParts(t).map((p) => (p.kind === 'link' ? ['link', p.text] : ['text', p.text]));
  assert.deepEqual(kinds('see https://example.com/a, ok'), [['text', 'see '], ['link', 'https://example.com/a'], ['text', ', ok']]);
  assert.deepEqual(kinds('(https://example.com/x)'), [['text', '('], ['link', 'https://example.com/x'], ['text', ')']]);
  assert.deepEqual(kinds('https://en.wikipedia.org/wiki/Go_(game)'), [['link', 'https://en.wikipedia.org/wiki/Go_(game)']]);
  assert.deepEqual(kinds('no links: javascript:alert(1) and ftp://x.org'), [['text', 'no links: javascript:alert(1) and ftp://x.org']]);
  assert.deepEqual(kinds('two https://a.example/1 and http://b.example/2.'), [['text', 'two '], ['link', 'https://a.example/1'], ['text', ' and '], ['link', 'http://b.example/2'], ['text', '.']]);
  assert.deepEqual(kinds(''), []);
});

test('segments: a link is drawn from plain text only, not code, a block or a mention', () => {
  const kinds = (t) => segments(t, new Set(['boss'])).map((p) => `${p.kind}:${p.text}`);
  assert.deepEqual(kinds('go to https://example.com/x now'), ['text:go to ', 'link:https://example.com/x', 'text: now']);
  assert.deepEqual(kinds('`https://example.com/x`'), ['code:https://example.com/x']);
  assert.deepEqual(kinds('```\nhttps://example.com/x\n```'), ['block:https://example.com/x']);
  assert.deepEqual(kinds('@boss see https://example.com/y'), ['mention:@boss', 'text: see ', 'link:https://example.com/y']);
  assert.deepEqual(kinds('mail a@b.example.com'), ['text:mail a@b.example.com']);
});

// ---- rooms shared with other instances ------------------------------------

const OTHER = '22222222-3333-4444-8555-666666666666';

test('a shared room: its flag, its label as text, the hub source, other instances\' agents read as remote', () => {
  const r = room({ source: 'hub', shared: true, label: 'Joint plans', members: [ME,
    { kind: 'agent', name: 'w1', instance: OTHER, instanceName: 'Lab two', state: 'working' },
    { kind: 'agent', name: 'w2', instance: OTHER, state: 'on fire', seen: 'x', instanceName: '<b>x</b>‮' },
    { kind: 'agent', name: 'w3', instance: 'not-an-id', instanceName: 'x' },
    { kind: 'agent', name: 'Bad', instance: OTHER }] });
  assert.deepEqual([r.source, r.shared, r.label], ['hub', true, 'Joint plans']);
  assert.deepEqual(r.members.slice(1), [
    { kind: 'remote', name: 'w1', instance: OTHER, instanceName: 'Lab two', state: 'working', seen: '', notJoined: '' },
    { kind: 'remote', name: 'w2', instance: OTHER, instanceName: '', state: '', seen: '', notJoined: '' },
  ]);
  assert.deepEqual(r.members.slice(1).map((x) => memberName(x, roster)), ['w1 (Lab two)', 'w2 (another instance)']);
  // Not an agent of this page: no room of two, no wake, no state.
  assert.equal(twoAgent(room({ shape: 'direct', members: [ME, { kind: 'agent', name: 'w1', instance: OTHER }] })), '');
  assert.deepEqual(roomHandles(r, roster), ['w1', 'w2']);
  const odd = room({ source: 'other', shared: 'yes', label: 'a\nb' });
  assert.deepEqual([odd.source, odd.shared, odd.label], ['', false, '']);
});

test('the unverified mark: only on another instance\'s message, only for exactly true', () => {
  const remote = (over) => m({ fromKind: 'remote', from: 'w1', instance: 'Lab two', ...over });
  assert.equal(remote({ unverified: true }).unverified, true);
  assert.equal(unverifiedMark(remote({ unverified: true })), UNVERIFIED);
  assert.equal(UNVERIFIED, 'unverified: the sender is not pinned here, so this message may not be from who it names');
  assert.equal(unverifiedMark(remote({ unverified: 'true' })), '');
  assert.equal(unverifiedMark(remote({})), '');
  assert.equal(m({ unverified: true }).unverified, undefined, 'a local message carries none');
  assert.equal(unverifiedMark(m({ unverified: true })), '');
  // A change of the mark is a change to draw.
  const held = new Map();
  mergeMessages(held, [remote({})]);
  assert.equal(mergeMessages(held, [remote({ unverified: true })]), true);
});


test('a room\'s state: pending and failed read as data; retired is a source; each in words', () => {
  assert.deepEqual([room().pending, room().failed, room().source], [false, '', '']);
  assert.equal(room({ pending: true }).pending, true);
  assert.equal(room({ pending: 'true' }).pending, false);
  assert.equal(room({ failed: 'server-refused' }).failed, 'server-refused');
  assert.equal(room({ failed: 'server-ahead' }).failed, 'server-ahead');
  assert.equal(room({ failed: 'orphan' }).failed, '');
  assert.equal(room({ failed: 7 }).failed, '');
  assert.equal(room({ source: 'retired' }).source, 'retired');
  assert.equal(room({ source: 'book' }).source, '');
  assert.equal(roomStateMark(room()), '');
  assert.equal(roomStateNote(room(), 'operator'), '');
  assert.equal(roomStateMark(room({ pending: true })), 'waiting for the chat server');
  assert.equal(roomStateMark(room({ source: 'retired' })), 'retired');
  // A refusal wins over a pending change.
  assert.equal(roomStateMark(room({ pending: true, failed: 'server-refused' })), 'refused by the chat server');
  assert.equal(roomStateMark(room({ failed: 'server-ahead' })), 'out of step with the chat server');
  // What to do is for an operator.
  assert.match(roomStateNote(room({ failed: 'server-refused' }), 'operator'), /lever doctor/);
  assert.doesNotMatch(roomStateNote(room({ failed: 'server-refused' }), 'contact'), /lever/);
  assert.match(roomStateNote(room({ failed: 'server-ahead' }), 'operator'), /lever identity records/);
  assert.doesNotMatch(roomStateNote(room({ failed: 'server-ahead' }), ''), /lever/);
});

// Links to another instance's own page.
const LAB = '22222222-3333-4444-8555-666666666666';
const FAR = '33333333-3333-4444-8555-666666666666';
const opRoster = (peers) => agentList({ login: 'op@x', tier: 'operator', agents: [], peers });

test('agentList keeps the peers for an operator only, each well formed', () => {
  const peers = [
    { instance: LAB, name: 'lab', url: 'https://lab.example.com:8445', frames: true, fingerprint: 'leak' },
    { instance: FAR, name: 'Not A Name', url: 'https://far.example.com' },
    { instance: LAB, name: 'again', url: 'https://other.example.com' },
    { instance: 'nope', url: 'https://x.example.com' },
    { instance: '44444444-3333-4444-8555-666666666666', url: 'http://plain.example.com' },
    { instance: '55555555-3333-4444-8555-666666666666', url: 'https://x.example.com/path' },
    { instance: '66666666-3333-4444-8555-666666666666', url: 'https://u@x.example.com' },
    { instance: '77777777-3333-4444-8555-666666666666', url: 'javascript:alert(1)//https://x' },
    { instance: '88888888-3333-4444-8555-666666666666', url: 'https://x.example.com\n' },
    null, 'x',
  ];
  assert.deepEqual(opRoster(peers).peers, [
    { instance: LAB, name: 'lab', url: 'https://lab.example.com:8445', frames: true },
    { instance: FAR, name: '', url: 'https://far.example.com', frames: false },
  ]);
  assert.deepEqual(agentList({ login: 'c', tier: 'contact', agents: [], peers }).peers, [], 'a contact gets none');
  for (const junk of [undefined, null, 'x', {}, 7]) assert.deepEqual(peerList(junk), []);
});

test('peerLink: links only for a pinned instance with an address, a verified row, an operator', () => {
  const roster = opRoster([{ instance: LAB, name: 'lab', url: 'https://lab.example.com:8445' }, { instance: FAR, url: 'https://far.example.com' }]);
  const w9 = { kind: 'remote', name: 'w9', instance: LAB, instanceName: 'Evil <b>' };
  assert.deepEqual(peerLink(w9, roster), { label: 'lab', chat: 'https://lab.example.com:8445/lever/go/w9/chat', terminal: 'https://lab.example.com:8445/lever/go/w9/terminal' });
  // No name in config: the id's first 16 hex digits, never the name the instance gives itself.
  assert.equal(peerLink({ ...w9, instance: FAR }, roster).label, '3333333333334444');
  assert.equal(peerLabel({ instance: FAR, name: '' }), '3333333333334444');
  // Not pinned with an address: a note, no link.
  assert.deepEqual(peerLink({ ...w9, instance: '99999999-3333-4444-8555-666666666666' }, roster), { note: NO_PEER_ADDRESS });
  assert.equal(NO_PEER_ADDRESS, 'no address configured for this instance');
  // An unverified row, a contact, this instance's own agent, a person: nothing.
  assert.equal(peerLink({ ...w9, unverified: true }, roster), null);
  assert.equal(peerLink(w9, agentList({ login: 'c', tier: 'contact', agents: [], peers: roster.peers })), null);
  assert.equal(peerLink(w9, null), null);
  assert.equal(peerLink({ kind: 'agent', name: 'w1', state: 'running' }, roster), null);
  assert.equal(peerLink({ kind: 'user', handle: 'op' }, roster), null);
  // Hostile names never reach an address.
  for (const name of ['../x', 'W9', 'a/b', 'x?y', 'x#y', '<b>', '', 'javascript:x']) assert.equal(peerLink({ ...w9, name }, roster), null, name);
  assert.equal(peerLink({ ...w9, instance: 'lab.example.com' }, roster), null);
});

test('peerFrame: a watch-only page only of an instance the config frames', () => {
  const roster = opRoster([{ instance: LAB, name: 'lab', url: 'https://lab.example.com:8445', frames: true }, { instance: FAR, url: 'https://far.example.com', frames: 'yes' }]);
  const w9 = { kind: 'remote', name: 'w9', instance: LAB };
  assert.equal(peerFrame(w9, roster, 'terminal'), 'https://lab.example.com:8445/lever/embed/terminal/w9');
  assert.equal(peerFrame(w9, roster, 'panel'), 'https://lab.example.com:8445/lever/embed/panel/w9');
  assert.equal(peerFrame(w9, roster, '../chat'), '');
  assert.equal(peerFrame({ ...w9, instance: FAR }, roster, 'terminal'), '');
  assert.equal(peerFrame({ ...w9, unverified: true }, roster, 'terminal'), '');
  assert.equal(peerFrame({ ...w9, name: '../x' }, roster, 'terminal'), '');
  assert.equal(peerFrame(w9, agentList({ login: 'c', tier: 'contact', agents: [], peers: roster.peers }), 'terminal'), '');
});

test('roomList carries a remote member\'s unverified mark, and no link is made for it', () => {
  const [r] = roomList({ rooms: [{ id: '11111111-2222-4333-8444-555555555555.r' + '0'.repeat(31) + '1', name: 'j', shape: 'group', canPost: true,
    members: [{ kind: 'agent', name: 'w9', instance: LAB, instanceName: 'Lab', unverified: true }, { kind: 'agent', name: 'w8', instance: LAB, unverified: 'yes' }] }] });
  assert.equal(r.members[0].unverified, true);
  assert.equal('unverified' in r.members[1], false);
  const roster = opRoster([{ instance: LAB, url: 'https://lab.example.com' }]);
  assert.equal(peerLink(r.members[0], roster), null);
  assert.equal(peerLink(r.members[1], roster).chat, 'https://lab.example.com/lever/go/w8/chat');
});

test('peerFor names the pinned instance an address is on', () => {
  const roster = opRoster([{ instance: LAB, name: 'lab', url: 'https://LAB.example.com:443' }]);
  assert.equal(peerFor('https://lab.example.com/lever/go/w9/chat', roster).name, 'lab');
  assert.equal(peerFor('https://lab.example.com:8445/x', roster), null);
  assert.equal(peerFor('http://lab.example.com/x', roster), null);
  assert.equal(peerFor('not a url', roster), null);
  assert.equal(peerFor('https://lab.example.com/', null), null);
});

test('connectionState: only no answer and a gateway\'s 502, 503, 504 are a lost connection', () => {
  for (const status of [0, 502, 503, 504]) assert.equal(connectionState({ status }), 'lost', String(status));
  for (const status of [200, 201, 400, 403, 404, 409, 429, 500, 505]) assert.equal(connectionState({ status }), '', String(status));
  assert.equal(connectionState({ status: 0, redirect: true }), 'signin');
  assert.equal(connectionState({ status: 401 }), 'signin');
});

test('retryAfterMs reads seconds and dates, and nothing else', () => {
  const now = Date.parse('2026-01-01T00:00:00Z');
  assert.equal(retryAfterMs('20', now), 20000);
  assert.equal(retryAfterMs('Thu, 01 Jan 2026 00:00:30 GMT', now), 30000);
  assert.equal(retryAfterMs('Thu, 01 Jan 2025 00:00:30 GMT', now), 0);
  for (const h of ['', 'soon', '-5', undefined, null, 7]) assert.equal(retryAfterMs(h, now), 0, String(h));
});

test('nextRetry backs off with jitter and stops 3 minutes after the first loss', () => {
  for (const random of [0, 0.5, 1]) {
    let now = 1e12;
    let plan = null;
    const steps = [];
    for (;;) {
      const next = nextRetry(plan, now, now, 0, random);
      if (!next) break;
      steps.push(next.at - now);
      plan = next;
      now = next.at;
    }
    assert.equal(now, 1e12 + RETRY_WINDOW_MS, 'the last attempt is at the end');
    assert.ok(steps.length >= 8 && steps.length <= 16, String(steps.length));
    assert.ok(Math.max(...steps) <= 30000);
    assert.ok(steps[1] > steps[0] && steps[2] > steps[1]);
  }
  assert.notEqual(nextRetry(null, 0, 0, 0, 0).at, nextRetry(null, 0, 0, 0, 1).at, 'many tabs spread out');
});

test('nextRetry never goes before a Retry-After, and gives up on one past the window', () => {
  const plan = nextRetry(null, 0, 0, 20000, 0);
  assert.equal(plan.notBefore, 20000);
  assert.ok(plan.at >= 20000);
  assert.ok(nextRetry(null, 0, 0, RETRY_WINDOW_MS, 1).at === RETRY_WINDOW_MS);
  assert.equal(nextRetry(null, 0, 0, RETRY_WINDOW_MS + 1), null);
});

test('nextRetry goes by the wall clock: a sleep starts the window again, a slow timer does not', () => {
  const plan = { since: 0, attempt: 5, at: 170000, notBefore: 0 };
  assert.equal(nextRetry(plan, 185000, 185000), null, 'late, but awake');
  const woke = 170000 + ASLEEP_MS + 1;
  assert.deepEqual([nextRetry(plan, woke, woke).since, nextRetry(plan, woke, woke).attempt], [woke, 1]);
  assert.equal(nextRetry(plan, 170000, 9e6).since, 9e6, 'slept during the attempt');
  assert.equal(nextRetry({ ...plan, since: 5000, at: 6000 }, 1000, 1000).since, 1000, 'the clock was set back');
});

test('hiddenParts finds what the server refuses in a message, and nothing else', () => {
  const said = 'Il totale è €1.250,00, venerdì? 👩‍👩‍👧 ❤️ नमस्ते\n\tfine';
  assert.deepEqual(hiddenParts(said), { parts: [said], count: 0, clean: said });
  assert.deepEqual(hiddenParts('a \u202a€5\u202c b'), { parts: ['a ', null, '€5', null, ' b'], count: 2, clean: 'a €5 b' });
  assert.deepEqual(hiddenParts('\u200ehi'), { parts: [null, 'hi'], count: 1, clean: 'hi' });
  for (const c of ['\u00ad', '\u061c', '\u200b', '\u200f', '\u2028', '\u2066', '\ufeff', '\u3164', '\u0007', '\u0085', '\u{e0041}']) {
    assert.equal(hiddenParts(`x${c}y`).clean, 'xy', c.codePointAt(0).toString(16));
  }
  // Fine inside a message, not at its start.
  for (const c of ['\u200d', '\ufe0f', '\u0301', '\u034f']) {
    assert.equal(hiddenParts(`x${c}y`).count, 0, c.codePointAt(0).toString(16));
    assert.equal(hiddenParts(`${c} y`).clean, 'y', c.codePointAt(0).toString(16));
  }
  assert.equal(hiddenParts('\u200b\u200b').clean, '');
  // What is left can be sent as it is.
  for (const s of ['\u0007\u0301x', '\u0085\u200dhi', '\u200b\u0007\ufe0fok', '\ufeffHello', ' \n\u2028a']) assert.equal(hiddenParts(hiddenParts(s).clean).count, 0, escape(s));
  assert.equal(hiddenParts('\ufeffHello').count, 1);
  assert.equal(hiddenParts('\u0007\ufe0f').clean, '');
});

test('leftover keeps what was typed after the sent text', () => {
  assert.equal(leftover('  hello ', 'hello'), '');
  assert.equal(leftover('hello\nmore ', 'hello'), 'more ');
  assert.equal(leftover('hello]', 'hello'), ']', 'a key hit with Enter');
  assert.equal(leftover('well, hello', 'hello'), 'well, hello', 'an edit, not an addition');
  assert.equal(leftover('other', 'hello'), 'other');
  assert.equal(leftover('', 'hello'), '');
});

test('connectionText: the room\'s message before the page\'s own reads; another party\'s text on one line', () => {
  assert.deepEqual(connectionText(null, ''), { text: '', retry: false });
  assert.deepEqual(connectionText({ waiting: true }, 'failed'), { text: 'Reconnecting… Your message is kept and will be sent.', retry: false });
  assert.deepEqual(connectionText({ failed: true, lead: '', text: '' }, 'waiting'), { text: 'Couldn’t reach the session. Your message is kept.', retry: true });
  assert.equal(connectionText({ failed: true, lead: '', text: `a\nb${'x'.repeat(80)}` }, '').text, `Couldn’t reach the session. Not sent: “a b${'x'.repeat(57)}…”`);
  assert.deepEqual(connectionText(null, 'waiting'), { text: 'Reconnecting…', retry: false });
  assert.equal(connectionText(null, 'signin').retry, false);
});

test('presence: the counts, who is at work, and what became of the newest message', () => {
  const NOW = Date.parse('2026-01-15T08:10:00Z');
  const far = (name, state, seen) => ({ kind: 'agent', name, instance: OTHER, instanceName: 'lab', state, seen });
  const r = room({ shared: true, members: [ME, { kind: 'agent', name: 'boss', state: 'running' }, { kind: 'agent', name: 'dev', state: 'running' },
    far('w1', 'working'), far('w2', 'asleep'), far('w3', 'unreachable', '2026-01-15T08:04:00Z'), far('w4', '')] });
  const act = (m) => ({ boss: 'working', dev: 'idle' })[m.kind === 'agent' ? m.name : ''] || '';
  assert.equal(stateSummary(r, act), '2 working · 1 idle · 1 asleep · 1 unreachable');
  assert.equal(stateSummary(r, () => ''), '', 'not for a login that may not see it');
  assert.equal(workingLine(r, act), 'boss and w1 are working');
  assert.equal(workingLine(room({ members: [ME] }), act), '');
  assert.equal(presenceText(r.members[5], NOW), 'unreachable, last seen 6 min ago');
  assert.equal(presenceText({ state: 'unreachable', seen: '' }, NOW), 'unreachable');
  assert.equal(presenceText({ state: 'question' }, NOW), 'waiting for an answer');
  assert.equal(presence({ kind: 'remote', state: 'question' }, ''), 'waiting for an answer');
  assert.equal(presenceText({ state: 'refused' }, NOW), 'Claude login refused');
  assert.equal(presence({ kind: 'remote', state: 'refused' }, ''), 'Claude login refused');
  assert.equal(presence({ kind: 'agent', state: 'running' }, 'refused'), 'Claude login refused');
  assert.equal(presenceText({ state: '', notJoined: 'no-agent', instanceName: 'lab' }, NOW), 'not joined: lab offers no agent with this name');
  assert.equal(presenceText({ state: 'idle', notJoined: 'not-joined', instanceName: 'lab' }, NOW), 'not joined: lab has not let it in');
  assert.equal(presenceText({ state: 'unreachable', notJoined: 'no-agent', instanceName: 'lab' }, NOW), 'not joined when lab was last connected');
  const mine = (states) => messageItem({ id: 'm1', seq: 1, kind: 'msg', fromKind: 'user', from: 'op', mine: true, text: 'x', time: '2026-01-15T08:09:30Z', states });
  const said = (x) => messageItem({ id: 'm2', seq: 2, kind: 'msg', text: 'y', time: '2026-01-15T08:09:40Z', ...x });
  const lines = (ordered) => receipts(ordered, r, act, NOW, 'op').lines.map((l) => `${l.state}: ${l.text}`);
  const sent = mine({ boss: 'delivered', dev: 'delivered', 'w1@lab': 'delivered', 'w2@lab': 'skipped', 'w3@lab': 'pending', 'w4@lab': 'pending' });
  assert.deepEqual(lines([sent]), ['working: boss and w1 are working', 'idle: dev has it', 'error: w2 is asleep and won’t get it',
    'unreachable: w3 can’t be reached: lab last seen 6 min ago', 'starting: w4 gets it in a moment']);
  // An agent here of the same name has not answered for the other's.
  assert.ok(lines([sent, said({ fromKind: 'agent', from: 'w1' })]).includes('working: boss and w1 are working'));
  assert.ok(lines([sent, said({ fromKind: 'remote', from: 'w1', instance: 'lab' })]).includes('idle: w1 answered'));
  // Not by a post to somebody else, and not by one that never got it.
  assert.ok(!lines([sent, said({ fromKind: 'remote', from: 'w1', instance: 'lab', to: ['boss'] })]).includes('idle: w1 answered'));
  assert.ok(lines([sent, said({ fromKind: 'remote', from: 'w2', instance: 'lab', to: ['op'] })]).includes('error: w2 is asleep and won’t get it'));
  // All answered, nobody addressed, or nothing of the reader's: no line.
  assert.deepEqual(lines([mine({ boss: 'delivered' }), said({ fromKind: 'agent', from: 'boss' })]), []);
  assert.deepEqual(lines([mine({})]), []);
  // A question in the agent's terminal holds the message.
  const asks = (m) => (m.name === 'dev' ? 'question' : 'working');
  assert.deepEqual(receipts([mine({ dev: 'queued' })], r, asks, NOW, 'op').lines, [{ state: 'asleep', text: 'dev gets it once the question in its terminal is answered' }]);
  assert.ok(stateSummary(r, asks).includes('1 waiting for an answer'));
  assert.deepEqual(askingIn(r, asks).map((m) => m.name), ['dev']);
  assert.equal(askingText([{ name: 'dev' }]).title, 'dev is waiting for an answer');
  assert.deepEqual(askingText([{ name: 'dev' }, { name: 'w1' }]), { title: 'dev and w1 are waiting for an answer', text: 'A question is open in their terminal. Messages wait until it is answered.' });
  assert.equal(askingText([{ name: 'w2', kind: 'remote', instance: 'lab' }]).text, 'A question is open in its terminal. A message may not get there until it is answered.');
  assert.deepEqual(lines([said({ fromKind: 'agent', from: 'boss' })]), []);
});

test('externalLink: no link to the API of the page itself, however it is written', (t) => {
  const had = globalThis.location;
  globalThis.location = new URL('https://lever.test/s/one/lever/chat');
  t.after(() => (globalThis.location = had));
  for (const p of ['/lever/api/rooms/r/messages/m/files/0', '/s/one/lever/api/x', '/lever/%61pi/x', '/lever//api/x', '/x/../lever/api/x', '/lever/%zz']) {
    assert.equal(externalLink(`https://lever.test${p}`), null, p);
  }
  for (const u of ['https://lever.test/lever/chat', 'https://other.test/lever/api/x']) assert.ok(externalLink(u), u);
});

test('noteParts: a note is a link on whole words of plain text only', () => {
  const N = (match, title = '') => ({ match, href: `https://work.example/t/${match}`, title });
  const draw = (text, notes, to = []) => noteParts(segments(text, new Set(to)), notes).map((p) => (p.kind === 'text' ? p.text : `[${p.kind} ${p.text}]`)).join('');
  assert.equal(draw('T12, (T12) and T12.', [N('T12')]), '[note T12], ([note T12]) and [note T12].');
  assert.equal(draw('T123 aT12 T12a T12_ _T12 éT12 T12é \u{1D7D8}T12 T12\u{1D7D8}', [N('T12')]), 'T123 aT12 T12a T12_ _T12 éT12 T12é \u{1D7D8}T12 T12\u{1D7D8}');
  assert.equal(draw('T12-3 and T12', [N('T12'), N('T12-3')]), '[note T12-3] and [note T12]');
  assert.equal(draw('`T12` T12\n```\nT12\n```', [N('T12')]), '[code T12] [note T12][block T12]');
  assert.equal(draw('https://x.example/T12 @t12 T12', [N('T12'), N('@t12')], ['t12']), '[link https://x.example/T12] [mention @t12] [note T12]');
  assert.equal(draw('a <b>T12</b>', [N('T12')]), 'a <b>[note T12]</b>');
  assert.deepEqual(noteParts([{ kind: 'text', text: 'see T12' }], [N('T12', 'Fix it')]), [{ kind: 'text', text: 'see ' },
    { kind: 'note', text: 'T12', href: 'https://work.example/t/T12', title: 'Fix it' }]);
  assert.equal(draw('a.b axb C++ (C++)', [N('a.b'), N('C++')]), '[note a.b] axb [note C++] ([note C++])');
  assert.equal(draw('a😀1 😀1 a\u{1D7D8} \u{1D7D8}', [N('😀1'), N('\u{1D7D8}')]), 'a😀1 [note 😀1] a\u{1D7D8} [note \u{1D7D8}]');
  const parts = [{ kind: 'text', text: 'x' }];
  assert.equal(noteParts(parts, undefined), parts);
});

test('notesAnswer and mergeNotes: only links to the web, and what changed', () => {
  const ok = { match: 'T1', href: 'https://work.example/t/1', title: 'a\nb' };
  const a = notesAnswer({ notes: { m1: [ok, { match: 'T2', href: 'javascript:alert(1)' }, { match: '', href: ok.href }, null], m2: 'x' }, next: 60 });
  assert.equal(a.next, 60000);
  assert.deepEqual([...a.notes.keys()], ['m1', 'm2']);
  assert.equal(a.notes.get('m1').length, 1);
  assert.ok(!a.notes.get('m1')[0].title.includes('\n'));
  assert.deepEqual(a.notes.get('m2'), []);
  assert.equal(notesAnswer(null), null);
  assert.equal(notesAnswer({ notes: {}, next: 'x' }).next, 300000);
  const held = new Map();
  assert.equal(mergeNotes(held, a.notes), true);
  assert.equal(mergeNotes(held, a.notes), false);
  assert.equal(mergeNotes(held, new Map([['m1', []]])), true);
  assert.equal(mergeNotes(held, new Map()), false);
  assert.equal(notesPath('i.r1', 7, 50), '/lever/api/rooms/i.r1/notes?limit=50&before=7');
});

// An agent writes the text: words that nearly match, thousands of times, must
// not hold up the page.
test('noteParts: a hostile message is cut in a moment', () => {
  const notes = [{ match: 'T1', href: 'https://w.example/1', title: '' }];
  let text = 'T1 '.repeat(2500);
  for (let i = 20; i < 39; i++) {
    notes.push({ match: `T${i}`, href: 'https://w.example/2', title: '' });
    text += `aT${i} `.repeat(70);
  }
  text += notes.map((n) => n.match).join(' ');
  const parts = segments(text, new Set());
  const start = performance.now();
  let out;
  for (let i = 0; i < 50; i++) out = noteParts(parts, notes);
  assert.ok(performance.now() - start < 2000, `${performance.now() - start} ms for a page of 50`);
  assert.equal(out.filter((p) => p.kind === 'note').length, 200);
  assert.equal(out.map((p) => p.text).join(''), text);
});

test('frame: an operator\'s sites and writing, checked; a contact has none', () => {
  const read = (over) => agentList({ login: 'o@x', tier: 'operator', agents: [], ...over }).frame;
  assert.deepEqual(read({}), { sites: [], write: false });
  assert.deepEqual(read({ frame: { sites: ['https://a.example', 'http://b.example', 'javascript:1', 7, 'https://c.example/x'], write: 1 } }), { sites: ['https://a.example'], write: false });
  assert.deepEqual(read({ frame: { sites: ['https://a.example:8445'], write: true } }), { sites: ['https://a.example:8445'], write: true });
  assert.deepEqual(read({ tier: 'contact', frame: { sites: ['https://a.example'], write: true } }), { sites: [], write: false });
});

test('ofSite: only an address of a listed site', () => {
  const sites = ['https://Work.example', 'https://b.example:8445', 'https://c.example:443'];
  for (const [href, want] of [['https://work.example/t/1', true], ['https://b.example:8445/', true], ['https://b.example/', false],
    ['http://work.example/', false], ['https://c.example/x', true], ['https://work.example.evil/', false], ['https://u:p@work.example/', false], ['javascript:alert(1)', false], ['', false]]) {
    assert.equal(ofSite(href, sites), want, href);
  }
});

test('inFrame: nothing to send but words', () => {
  const r = inFrame({ tier: 'operator', newConversation: true, files: { uploads: true, extensions: ['txt'] }, voice: {}, readAloud: true, speech: {}, terminal: true });
  assert.deepEqual(r, { tier: 'operator', newConversation: false, files: { uploads: false, extensions: ['txt'] }, voice: null, readAloud: false, speech: null, terminal: true });
  assert.equal(inFrame({ files: null }).files, null);
});

test('chatWith: a room of two with that agent, never one that others read', () => {
  const inst = '22222222-2222-4222-8222-222222222222';
  const own = '11111111-2222-4333-8444-555555555555';
  const roster = { login: 'o@x', handle: 'op', tier: 'operator', agents: [] };
  const me = { kind: 'user', handle: 'op', login: 'o@x', tier: 'operator' };
  const ann = { kind: 'user', handle: 'ann', login: 'a@x', tier: 'operator' };
  const room = (n, i, shape, members) => ({ id: `${i}.r${String(n).padStart(32, '0')}`, name: shape === 'direct' ? 'd' : `hub-${'0'.repeat(16)}-${String(n).padStart(32, '0')}`, shape, source: shape === 'direct' ? '' : 'hub', canPost: true, members });
  const w3 = { kind: 'remote', name: 'w3', instance: inst };
  const shared = room(1, inst, 'group', [me, ann, w3]);
  const pair = room(2, inst, 'group', [me, w3]);
  const mine = room(3, own, 'direct', [{ kind: 'agent', name: 'w3' }, me]);
  assert.equal(chatWith([shared, mine, pair], inst, 'w3', roster), pair);
  assert.equal(chatWith([shared, pair, mine], own, 'w3', roster), mine);
  assert.equal(chatWith([shared, mine], inst, 'w3', roster), null);
  assert.equal(chatWith([shared, mine, pair], inst, 'w4', roster), null);
});
