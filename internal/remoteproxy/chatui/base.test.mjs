import test from 'node:test';
import assert from 'node:assert/strict';
import { pageAt, under } from './base.js';

test('the prefix is what stands before /lever/ in the page\'s own path', () => {
  assert.deepEqual(pageAt('/lever/chat'), { prefix: '', page: 'chat', agent: '' });
  assert.deepEqual(pageAt('/s/a-1/lever/chat'), { prefix: '/s/a-1', page: 'chat', agent: '' });
  assert.deepEqual(pageAt('/s/a.b_c~d/lever/terminal/w1'), { prefix: '/s/a.b_c~d', page: 'terminal', agent: 'w1' });
  assert.deepEqual(pageAt('/lever/embed/terminal/w1'), { prefix: '', page: 'embed/terminal', agent: 'w1' });
  assert.deepEqual(pageAt('/s/a/lever/own/terminal/w1'), { prefix: '/s/a', page: 'own/terminal', agent: 'w1' });
  assert.deepEqual(pageAt('/s/a/lever/embed/panel/w1'), { prefix: '/s/a', page: 'embed/panel', agent: 'w1' });
  assert.deepEqual(pageAt('/s/a/lever/embed/chat'), { prefix: '/s/a', page: 'embed/chat', instance: '', agent: '' });
  assert.deepEqual(pageAt('/lever/embed/chat/i-1/w1'), { prefix: '', page: 'embed/chat', instance: 'i-1', agent: 'w1' });
  assert.equal(pageAt('/lever/embed/chat/w1'), null);
  assert.deepEqual(pageAt('/s/a/lever/embed/unread'), { prefix: '/s/a', page: 'embed/unread', agent: '' });
  assert.deepEqual(pageAt('/s/a/lever/file/r1/m1/7'), { prefix: '/s/a', page: 'file', agent: '', file: 'r1/m1/7' });
  assert.deepEqual(pageAt('/lever/x/lever/chat'), { prefix: '/lever/x', page: 'chat', agent: '' }, 'the last /lever/ is the page\'s');
  assert.deepEqual(pageAt('/..a/lever/chat'), { prefix: '/..a', page: 'chat', agent: '' });
});

// Read as a URL, each of these would send a prefixed path to another host,
// or to a path other than the one it shows.
const BAD = ['//evil.test/lever/chat', '///evil.test/lever/chat', '/s//evil.test/lever/chat', '/s//lever/chat', '//lever/chat',
  '/\\evil.test/lever/chat', '\\\\evil.test/lever/chat', '/%2Fevil.test/lever/chat', '/%2f%2fevil.test/lever/chat', '/%5Cevil.test/lever/chat',
  '/./lever/chat', '/../lever/chat', '/s/../lever/chat', '/.//evil.test/lever/chat', '/%2e%2e/lever/chat', '/s/%2E/lever/chat',
  '/s/a b/lever/chat', '/s/\t/lever/chat', '/s/@evil.test/lever/chat', '/s:80/lever/chat', '/s/é/lever/chat', '/a?b/lever/chat', '/a#b/lever/chat',
  'https://evil.test/lever/chat', 'evil.test/lever/chat', 's/lever/chat', '/lever/chat\n',
  '/lever/chat/', '/lever/chatx', '/s/xlever/chat', '/lever/terminal/', '/lever/embed/w1', '/lever/embed/unread/w1', '/lever/embed/chat/w1', '/lever/terminal/a/b', '/lever/go/w1/chat', '/lever/file/r1/m1', '/lever/file/r1/m1/8', '/', ''];

test('a crafted address has no prefix, and no request is built from it', () => {
  for (const p of BAD) assert.equal(pageAt(p), null, JSON.stringify(p));
  try {
    for (const pathname of BAD) {
      globalThis.location = { origin: 'https://mac.ts.net', pathname };
      assert.throws(() => under('/lever/api/rooms'), /not a page of lever/, JSON.stringify(pathname));
    }
    // What the URL parser makes of an address stays on the origin: it is
    // refused, or its prefix leads back to the same host.
    for (const p of BAD.filter((b) => b.startsWith('/'))) {
      const u = new URL('https://mac.ts.net' + p.replace(/^\/\\/, '/.\\'));
      globalThis.location = u;
      let out;
      try {
        out = under('/lever/api/rooms');
      } catch {
        continue;
      }
      assert.equal(new URL(out, u).origin, 'https://mac.ts.net', p);
      assert.equal(new URL(out, u).pathname, out, p);
    }
  } finally {
    delete globalThis.location;
  }
});
