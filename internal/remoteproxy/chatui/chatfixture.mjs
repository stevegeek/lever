// The chat page tests' server answers, in the proxy's JSON names. Test
// support only; it is not embedded in the binary. A Go test
// (TestChatFixtureUsesTheProxysNames) checks every field name here against
// the proxy's types, so the fake cannot drift from what the server sends.

// Room ids as the server makes them (ids.Room).
const UUID = '11111111-2222-4333-8444-555555555555';
export const rid = (n) => `${UUID}.r${n.toString(16).padStart(32, '0')}`;
export const CORE = rid(20);

// A message as the proxy answers it (ChatMessage): boss's by default;
// ...MINE makes it the reader's own.
export const MINE = { fromKind: 'user', from: 'op', tier: 'operator', mine: true };
export const msg = (i, over = {}) => ({ id: `m${String(i).padStart(3, '0')}`, seq: i, kind: 'msg', fromKind: 'agent', from: 'boss', text: `msg ${i}`,
  time: new Date(1.7e12 + i * 1000).toISOString(), ...over });
// own is a stored post's answer body (ChatSent) holding the reader's message.
export const own = (over) => ({ message: { kind: 'msg', seq: 900, ...MINE, ...over } });

// The reader as a room member (ChatMember), and an agent member.
export const ME = (over = {}) => ({ kind: 'user', handle: 'op', tier: 'operator', login: 'op@x', ...over });
export const AG = (name, state = 'running') => ({ kind: 'agent', name, state });

// A configured room (ChatRoom) with the manager, w1, the reader and a contact.
export const core = (over = {}) => ({ id: CORE, name: 'core', shape: 'group', source: 'config', canPost: true,
  members: [AG('boss'), AG('w1', 'suspended'), ME(), { kind: 'user', handle: 'alice', tier: 'contact', login: 'alice@x' }], contacts: true, ...over });

// A stored post's answer (ChatSent) for text.
export const sent = (text, over = {}) => ({ status: 201, body: { message: { id: 'sent1', seq: 900, kind: 'msg', fromKind: 'user', from: 'op', mine: true, text, to: [],
  time: new Date(1.8e12).toISOString(), states: { boss: 'pending' }, ...over } } });

// samples is one of each answer, every field set, for the Go test.
export function samples() {
  return {
    room: core({ canChange: true, unread: 3, shared: true, label: 'Joint', pending: true, failed: 'server-refused', last: msg(1, { to: ['w1'], states: { w1: 'queued' }, imported: true, ...MINE }),
      members: [...core().members, { kind: 'agent', name: 'w9', instance: UUID, instanceName: 'Lab two' }] }),
    page: { messages: [msg(1), msg(2, { fromKind: 'remote', from: 'w9', instance: 'Lab two', unverified: true })], more: true, read: 'm001', unread: 1 },
    sent: { ...sent('hi').body, unresolved: ['x'], replay: true },
    refusal: { error: 'unknown_mention', handles: ['boss'], first: 'ci-fixr' },
  };
}
