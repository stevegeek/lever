// The unread signal (embedchat.go): an empty page that another site holds in
// a hidden frame. It tells that site one thing, whether the login has an
// unread message: no number, room, name or text. It takes nothing from the
// site, and the browser hands the message to the listed sites alone.

import { under } from './base.js';

const EVERY_MS = 30000;
const SOON_MS = 1500;
// A browser may slow a hidden page's timers to one a minute: a longer gap is
// a machine that slept, whose stream may be dead without a fault.
const ASLEEP_MS = 150000;

// anyUnread is whether a room of the list (GET /lever/api/rooms) has an
// unread message, or null for an answer that is no list.
export function anyUnread(body) {
  if (!body || typeof body !== 'object' || !Array.isArray(body.rooms)) return null;
  return body.rooms.some((r) => !!r && Number.isInteger(r.unread) && r.unread > 0);
}

function start() {
  const sites = document.querySelector('meta[name=sites]').content.split(' ').filter(Boolean);
  let told = null; // the last word; null: none yet
  let failed = false; // the last read: nothing is said, and the last word stands
  let timer = 0;
  let reading = false;
  let again = false;
  let stream = null;
  let lastTick = Date.now();
  const tell = (unread) => {
    told = unread;
    for (const site of sites) window.parent.postMessage({ type: 'lever-unread', unread }, site);
  };
  // An event tells a site nothing unless the answer changed: else the site
  // would learn when the chat is busy.
  const read = async () => {
    if (reading) {
      again = true;
      return;
    }
    reading = true;
    let unread = null;
    try {
      const r = await fetch(under('/lever/api/rooms'), { credentials: 'same-origin', redirect: 'manual', cache: 'no-store', signal: AbortSignal.timeout(EVERY_MS) });
      if (r.ok) unread = anyUnread(await r.json());
    } catch {
      // the next tick tries again
    }
    reading = false;
    failed = unread === null;
    if (!failed && unread !== told) tell(unread);
    if (again) {
      again = false;
      soon();
    }
  };
  const soon = () => {
    if (!timer) {
      timer = setTimeout(() => {
        timer = 0;
        void read();
      }, SOON_MS);
    }
  };
  const listen = () => {
    if (stream) stream.close();
    stream = new EventSource(under('/lever/api/events'));
    for (const name of ['update', 'reload', 'open']) stream.addEventListener(name, soon);
  };
  // The list is read again, for what no event said; hidden, only after a
  // fault. The word is said again at a fixed pace, for a site that was not
  // listening yet.
  const tick = () => {
    const slept = Date.now() - lastTick > ASLEEP_MS;
    lastTick = Date.now();
    if (slept || stream.readyState === EventSource.CLOSED) listen();
    const visible = document.visibilityState === 'visible';
    if (visible && told !== null && !failed) tell(told);
    if (visible || failed) void read();
  };
  listen();
  void read();
  setInterval(tick, EVERY_MS);
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') soon();
  });
}

// Opened by itself, in a tab, it has nobody to tell.
if (typeof document !== 'undefined' && window.parent !== window) start();
