// lever's push-only service worker (remote.push). It has NO fetch handler
// and keeps no cache, so the page's requests never pass through it and it
// cannot serve a stale page. A push carries only {"v":1,"room":"<id>"} for
// a message in a room, or {"v":1,"agent":"<name>","kind":"waiting"} when an
// agent waits at its prompt, or {"v":1,"room":"<id>","agent":"<name>",
// "kind":"question"} when an agent of the room waits for an answer in its
// terminal, or the same with "kind":"refused" when the model API refuses the
// credential of the agent's instance; "new":true marks a room this login never opened,
// whose name another instance chose: it is not shown. A name is shown only if this login's own room
// list (or agent list) holds that room (or lets it message that agent).

const NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;
const ROOM = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\.r[0-9a-f]{32}$/;
const ROOM_NAME = /^[a-z0-9][a-z0-9 -]{0,80}$/;
const LIST_MS = 5000;
// What a push of a room's agent says after its name, by kind.
const ABOUT = {
  question: 'is waiting for an answer in its terminal',
  refused: 'can’t work: its Claude login was refused',
};

function parsePush(data) {
  let v = null;
  try {
    v = data ? data.json() : null;
  } catch {
    v = null;
  }
  const ok = !!v && v.v === 1;
  const room = ok && typeof v.room === 'string' && ROOM.test(v.room) ? v.room : '';
  const agent = ok && typeof v.agent === 'string' && NAME.test(v.agent) ? v.agent : '';
  return { room, unopened: v !== null && v.new === true, agent, waiting: !room && !!agent && v.kind === 'waiting', about: room && agent && Object.hasOwn(ABOUT, v.kind) ? v.kind : '' };
}

async function getList(path) {
  const limit = new AbortController();
  const timer = setTimeout(() => limit.abort(), LIST_MS);
  try {
    const res = await fetch(path, { credentials: 'same-origin', redirect: 'error', signal: limit.signal, headers: { Accept: 'application/json' } });
    return res.ok ? await res.json() : null;
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}

async function listed(agent) {
  const body = await getList('/lever/api/agents');
  return Array.isArray(body && body.agents) && body.agents.some((a) => a && a.name === agent && a.access === 'message');
}

async function listedRoom(room) {
  const body = await getList('/lever/api/rooms');
  return (Array.isArray(body && body.rooms) && body.rooms.find((x) => x && x.id === room)) || null;
}

// roomTitle is the title for a message in room: the agent of a room of
// two, or the room's name, when the login's room list holds the room.
async function roomTitle(room) {
  const r = await listedRoom(room);
  if (!r) return 'New message';
  if (r.shape === 'direct' && Array.isArray(r.members)) {
    const a = r.members.find((m) => m && m.kind === 'agent' && typeof m.name === 'string' && NAME.test(m.name));
    if (a) return `New message from ${a.name}`;
  }
  return typeof r.name === 'string' && ROOM_NAME.test(r.name) ? `New message in ${r.name}` : 'New message';
}

// aboutTitle names the agent when the login's room list holds it in room.
async function aboutTitle(room, agent, kind) {
  const r = await listedRoom(room);
  const known = !!r && Array.isArray(r.members) && r.members.some((m) => m && m.kind === 'agent' && m.name === agent);
  return `${known ? agent : 'An agent'} ${ABOUT[kind]}`;
}

self.addEventListener('push', (event) => {
  event.waitUntil((async () => {
    const p = parsePush(event.data);
    let title = 'New message';
    let data = {};
    let tag = '';
    if (p.about) {
      title = await aboutTitle(p.room, p.agent, p.about);
      data = { room: p.room };
      tag = `${p.room}?${p.agent}?${p.about}`; // beside a message's, not in its place
    } else if (p.room) {
      title = p.unopened ? 'New message in a room you have not opened' : await roomTitle(p.room);
      data = { room: p.room };
    } else if (p.waiting) {
      const agent = (await listed(p.agent)) ? p.agent : '';
      title = agent ? `${agent} is waiting for you` : 'An agent is waiting for you';
      data = { agent };
    }
    await self.registration.showNotification(title, {
      tag: tag || p.room || data.agent || 'lever',
      data,
      icon: '/lever/icon-192.png',
    });
  })());
});

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const d = event.notification.data;
  const room = d && typeof d.room === 'string' && ROOM.test(d.room) ? d.room : '';
  const agent = !room && d && typeof d.agent === 'string' && NAME.test(d.agent) ? d.agent : '';
  event.waitUntil((async () => {
    const wins = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    const open = wins.find((c) => {
      try {
        return new URL(c.url).pathname === '/lever/chat';
      } catch {
        return false;
      }
    });
    if (open) {
      if (room) open.postMessage({ room });
      else if (agent) open.postMessage({ agent });
      return open.focus();
    }
    let url = '/lever/chat';
    if (room) url = `/lever/chat#room=${room}`;
    else if (agent) url = `/lever/chat#agent=${agent}`;
    return self.clients.openWindow(url);
  })());
});
