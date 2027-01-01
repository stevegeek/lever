// The unread signal (embedchat.go): an empty page that another site holds in
// a hidden frame. It tells that site one thing, whether the login has an
// unread message: no number, room, name or text. It takes nothing from the
// site, and the browser hands the message to the listed sites alone.

import { under } from './base.js';

const EVERY_MS = 30000;
const SOON_MS = 300;

// anyUnread is whether a room of the list (GET /lever/api/rooms) has an
// unread message, or null for an answer that is no list.
export function anyUnread(body) {
  if (!body || typeof body !== 'object' || !Array.isArray(body.rooms)) return null;
  return body.rooms.some((r) => !!r && Number.isInteger(r.unread) && r.unread > 0);
}

function start() {
  const sites = document.querySelector('meta[name=sites]').content.split(' ').filter(Boolean);
  let timer = 0;
  let reading = false;
  let again = false;
  let stream = null;
  const tell = (unread) => {
    for (const site of sites) window.parent.postMessage({ type: 'lever-unread', unread }, site);
  };
  // Nothing is said when the list cannot be read: the last word stands.
  const read = async () => {
    if (reading) {
      again = true;
      return;
    }
    reading = true;
    try {
      const r = await fetch(under('/lever/api/rooms'), { credentials: 'same-origin', redirect: 'manual', cache: 'no-store', signal: AbortSignal.timeout(EVERY_MS) });
      const unread = r.ok ? anyUnread(await r.json()) : null;
      if (unread !== null) tell(unread);
    } catch {
      // the next read tries again
    }
    reading = false;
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
    if (stream && stream.readyState !== EventSource.CLOSED) return;
    stream = new EventSource(under('/lever/api/events'));
    for (const name of ['update', 'reload', 'open']) stream.addEventListener(name, soon);
  };
  // A page in the background is left alone: it reads once it shows again.
  const check = () => {
    if (document.visibilityState !== 'visible') return;
    listen();
    soon();
  };
  listen();
  void read();
  setInterval(check, EVERY_MS);
  document.addEventListener('visibilitychange', check);
}

// Opened by itself, in a tab, it has nobody to tell.
if (typeof document !== 'undefined' && window.parent !== window) start();
