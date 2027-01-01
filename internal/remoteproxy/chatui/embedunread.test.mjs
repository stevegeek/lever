import test from 'node:test';
import assert from 'node:assert/strict';
import { anyUnread } from './embedunread.js';

test('anyUnread: one yes or no, and nothing for an answer that is no list', () => {
  assert.equal(anyUnread({ rooms: [] }), false);
  assert.equal(anyUnread({ rooms: [{ unread: 0 }, {}, null, { unread: '3' }, { unread: -1 }] }), false);
  assert.equal(anyUnread({ rooms: [{}, { unread: 1 }] }), true);
  for (const b of [null, 7, 'x', {}, { rooms: {} }]) assert.equal(anyUnread(b), null);
});
