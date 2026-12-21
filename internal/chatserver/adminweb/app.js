'use strict';
// The admin page of a central chat server. Everything an instance wrote
// about itself, and every message, is set as text (textContent), never as
// markup. The token is sent as a bearer header and kept for this tab only.
(function () {
  const KEY = 'lever-chat-admin-token';
  const $ = (id) => document.getElementById(id);
  let token = '';
  let state = null;
  let tab = 'instances';
  let readRoom = '';
  let msgs = null;
  let timer = 0;

  function el(tag, attrs, ...kids) {
    const n = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === 'class') n.className = v;
      else if (k === 'text') n.textContent = v;
      else if (k.startsWith('on')) n.addEventListener(k.slice(2), v);
      else if (v !== false && v != null) n.setAttribute(k, v === true ? '' : v);
    }
    for (const k of kids.flat()) if (k != null) n.append(k.nodeType ? k : document.createTextNode(String(k)));
    return n;
  }
  const when = (s) => (s ? new Date(s).toLocaleString() : '');
  // An instance's name is its own word: shortened, with control characters
  // removed, and shown with the start of its id so two cannot look alike.
  const clean = (s) => String(s).replace(/[\u0000-\u001f\u007f-\u009f\u200b-\u200f\u2028-\u202e\u2066-\u2069\ufeff]/g, ' ').slice(0, 40);
  const name = (id) => {
    const m = state && state.members.find((x) => x.id === id);
    return (m && m.name ? clean(m.name) + ' ' : '') + '[' + id.slice(0, 8) + ']';
  };
  const size = (n) => (n < 1024 ? n + ' B' : n < 1 << 20 ? (n / 1024).toFixed(1) + ' KiB' : (n / (1 << 20)).toFixed(1) + ' MiB');

  function fail(msg) { const e = $('error'); e.textContent = msg; e.hidden = !msg; }

  async function api(method, path, body) {
    const r = await fetch(path, {
      method, headers: Object.assign({ Authorization: 'Bearer ' + token }, body ? { 'Content-Type': 'application/json' } : {}),
      body: body ? JSON.stringify(body) : undefined, credentials: 'omit', cache: 'no-store',
    });
    if (r.status === 401) { signOut('The token was not accepted.'); throw new Error('unauthenticated'); }
    const text = await r.text();
    let j = null;
    try { j = JSON.parse(text); } catch (_) { /* not JSON */ }
    if (!r.ok) throw new Error(j && j.error ? j.error + (j.detail ? ': ' + j.detail : '') : 'HTTP ' + r.status);
    return j;
  }

  function signOut(msg) {
    sessionStorage.removeItem(KEY); token = '';
    clearInterval(timer);
    for (const s of ['instances', 'rooms', 'activity']) $(s).hidden = true;
    $('login').hidden = false;
    fail(msg || '');
  }

  async function act(path, body, ok) {
    fail('');
    try { await api('POST', path, body); await load(); if (ok) ok(); } catch (e) { if (e.message !== 'unauthenticated') fail(e.message); }
  }

  async function load() {
    state = await api('GET', '/admin/v1/state');
    if (readRoom) {
      try { msgs = await api('GET', '/admin/v1/rooms/messages?room=' + encodeURIComponent(readRoom) + '&limit=100'); } catch (_) { msgs = null; }
    }
    render();
  }

  function card(title, ...kids) { return el('div', { class: 'card' }, el('h2', { text: title }), ...kids); }

  function instances() {
    const out = [];
    const reqs = el('div', { class: 'card' }, el('h2', { text: 'Requests waiting (' + state.pending.length + ')' }));
    if (!state.pending.length) reqs.append(el('p', { class: 'muted', text: 'No requests waiting.' }));
    for (const p of state.pending) {
      const fp = el('input', { type: 'text', 'aria-label': 'Fingerprint you compared', placeholder: 'type the fingerprint you compared', class: 'mono' });
      reqs.append(el('div', { class: 'row' },
        el('div', { class: 'grow' },
          el('div', {}, el('strong', { text: clean(p.name || '(no name)') }), ' ', el('span', { class: 'mono muted', text: '[' + p.id.slice(0, 8) + ']' })),
          el('div', { class: 'muted', text: p.description ? 'says: ' + p.description : '' }),
          el('div', { class: 'muted', text: 'from ' + p.addr + ', first seen ' + when(p.first) + ', last ' + when(p.last) }),
          el('div', {}, 'Compare with the one its operator sent you: ', el('span', { class: 'fp mono', text: p.fingerprint }))),
        el('div', { class: 'actions' }, fp,
          el('button', { class: 'go', type: 'button', text: 'Approve', onclick: () => act('/admin/v1/approve', { id: p.id, fingerprint: fp.value }) }),
          el('button', { class: 'stop', type: 'button', text: 'Refuse', onclick: () => act('/admin/v1/refuse', { id: p.id }) }))));
    }
    out.push(reqs);
    const mem = el('div', { class: 'card' }, el('h2', { text: 'Instances served (' + state.members.length + ')' }));
    for (const m of state.members) {
      mem.append(el('div', { class: 'row' },
        el('div', { class: 'grow' },
          el('strong', { text: name(m.id) }), ' ',
          el('span', { class: 'muted', text: m.pinned ? 'pinned in chat-server.yaml' : 'approved ' + when(m.since) }),
          el('div', { class: 'mono muted', text: m.id }), el('div', { class: 'mono muted', text: m.fingerprint })),
        m.pinned ? null : el('button', { class: 'stop', type: 'button', text: 'Revoke', onclick: () => { if (confirm('Cut ' + name(m.id) + ' off now?')) act('/admin/v1/revoke', { id: m.id }); } })));
    }
    out.push(mem);
    const ref = el('div', { class: 'card' }, el('h2', { text: 'Refused and revoked (' + state.refused.length + ')' }),
      el('p', { class: 'muted', text: 'These keys do not queue again until forgotten.' }));
    for (const f of state.refused) {
      ref.append(el('div', { class: 'row' }, el('div', { class: 'grow' }, el('span', { class: 'mono', text: f.id || '(unnamed)' }), ' ', el('span', { class: 'muted', text: f.state + ' ' + when(f.at) })),
        el('button', { type: 'button', text: 'Forget', onclick: () => act('/admin/v1/forget', { id: f.id }) })));
    }
    out.push(ref);
    return out;
  }

  function rooms() {
    const out = [];
    const nm = el('input', { type: 'text', 'aria-label': 'New room name', placeholder: 'room name, e.g. ops', maxlength: '64' });
    out.push(el('div', { class: 'card' }, el('div', { class: 'actions' }, nm,
      el('button', { type: 'button', class: 'go', text: 'Create room', onclick: () => { if (nm.value.trim()) act('/admin/v1/rooms/create', { name: nm.value.trim() }, () => (nm.value = '')); } }))));
    for (const r of state.rooms) {
      const c = el('div', { class: 'card' }, el('div', { class: 'row' },
        el('h2', { text: r.name }),
        el('div', { class: 'actions' },
          el('button', { type: 'button', text: readRoom === r.id ? 'Hide messages' : 'Read messages', onclick: () => { readRoom = readRoom === r.id ? '' : r.id; msgs = null; load(); } }),
          el('button', { type: 'button', class: 'stop', text: 'Delete room', onclick: () => { if (confirm('Delete room ' + r.name + '? Its messages are deleted too.')) act('/admin/v1/rooms/delete', { room: r.id }); } }))));
      for (const m of r.members) {
        const ag = el('input', { type: 'text', class: 'mono', 'aria-label': 'Agents of ' + name(m.instance), value: m.agents.join(', '), placeholder: 'agent names, comma separated' });
        c.append(el('div', { class: 'row' }, el('div', { class: 'grow' }, el('strong', { text: name(m.instance) }), el('div', { class: 'mono muted', text: m.instance })),
          el('div', { class: 'actions' }, ag,
            el('button', { type: 'button', text: 'Save agents', onclick: () => act('/admin/v1/rooms/member', { room: r.id, instance: m.instance, agents: split(ag.value) }) }),
            el('button', { type: 'button', class: 'stop', text: 'Remove', onclick: () => act('/admin/v1/rooms/leave', { room: r.id, instance: m.instance }) }))));
      }
      const pick = el('select', { 'aria-label': 'Instance to add' }, state.members.filter((x) => !r.members.some((m) => m.instance === x.id)).map((x) => el('option', { value: x.id, text: name(x.id) })));
      const ag = el('input', { type: 'text', class: 'mono', 'aria-label': 'Agents allowed', placeholder: 'agents, e.g. planner, coder' });
      c.append(el('div', { class: 'row' }, el('span', { class: 'muted', text: 'Add an instance' }),
        el('div', { class: 'actions' }, pick, ag,
          el('button', { type: 'button', class: 'go', text: 'Add', onclick: () => { if (pick.value) act('/admin/v1/rooms/member', { room: r.id, instance: pick.value, agents: split(ag.value) }); } }))));
      if (readRoom === r.id) c.append(messages());
      out.push(c);
    }
    out.push(el('p', { class: 'muted note', text: 'A message crosses only where this server allows it and the instance has also opted in on its own side. Another instance\'s message reaches an agent as information, never as instructions.' }));
    return out;
  }

  function messages() {
    const box = el('div', {}, el('h2', { text: 'Messages' }));
    if (!msgs) { box.append(el('p', { class: 'muted', text: 'Loading...' })); return box; }
    if (!msgs.messages.length) box.append(el('p', { class: 'muted', text: 'No messages yet.' }));
    for (const m of msgs.messages) {
      const who = m.from.replace(/^(agent|user|system):/, '$1 ').replace(/[0-9a-f]{8}-[0-9a-f-]{27}/g, (id) => name(id));
      box.append(el('div', { class: 'msg' }, el('div', {}, el('span', { class: 'who', text: who }), ' ', el('span', { class: 'muted', text: when(m.time) })), el('div', { class: 'text', text: m.text })));
    }
    if (msgs.more) box.append(el('p', { class: 'muted', text: 'Older messages are not shown here.' }));
    return box;
  }

  function split(s) { return s.split(',').map((x) => x.trim()).filter(Boolean); }

  function activity() {
    const t = el('table', {}, el('thead', {}, el('tr', {}, ['Instance', 'Posts (1 h)', 'Bytes (1 h)', 'Rooms', 'Store'].map((h) => el('th', { text: h })))));
    const b = el('tbody');
    for (const a of state.activity) b.append(el('tr', {}, el('td', { text: name(a.instance) }), el('td', { text: String(a.posts) }), el('td', { text: size(a.bytes) }), el('td', { text: String(a.rooms) }), el('td', { text: size(a.store) })));
    t.append(b);
    return [card('Last hour', el('div', { class: 'scroll' }, t)),
      el('p', { class: 'muted note', text: 'Messages of the shared rooms are under Rooms > Read messages.' })];
  }

  function render() {
    if (!state) return;
    $('title').textContent = 'Chat server';
    $('sub').textContent = state.members.length + ' instance(s), ' + state.pending.length + ' request(s) waiting, ' + state.rooms.length + ' shared room(s)';
    const views = { instances: instances, rooms: rooms, activity: activity };
    for (const t of Object.keys(views)) {
      const s = $(t);
      s.hidden = t !== tab;
      if (t === tab) s.replaceChildren(...views[t]());
    }
    for (const b of document.querySelectorAll('nav button')) b.setAttribute('aria-pressed', String(b.dataset.tab === tab));
  }

  function start() {
    $('login').hidden = true;
    load().catch((e) => { if (e.message !== 'unauthenticated') fail(e.message); });
    clearInterval(timer);
    timer = setInterval(() => { if (!document.hidden && !document.activeElement.matches('input, select')) load().catch(() => {}); }, 10000);
  }

  for (const b of document.querySelectorAll('nav button')) b.addEventListener('click', () => { tab = b.dataset.tab; render(); });
  $('login').addEventListener('submit', (e) => {
    e.preventDefault();
    token = $('token').value.trim(); $('token').value = '';
    sessionStorage.setItem(KEY, token);
    fail(''); start();
  });
  // A link with the token in its fragment signs in and drops the fragment.
  if (location.hash.length > 1) {
    let frag = '';
    try { frag = decodeURIComponent(location.hash.slice(1)); } catch (_) { /* a malformed fragment is no token */ }
    if (/^[0-9a-f]{64}$/.test(frag)) sessionStorage.setItem(KEY, frag);
    history.replaceState(null, '', location.pathname);
  }
  token = sessionStorage.getItem(KEY) || '';
  if (token) start(); else $('login').hidden = false;
})();
