// The files waiting in the message box, each with its own chat: a file
// uploads as soon as it is chosen, and the message then names it by the id
// the server gave. They last while the page is open; one the login is
// sending again after a reload comes back by its id (restore).
//
// A file's state: 'queued', 'up' (uploading), 'ready', 'failed' (can be tried
// again) or 'refused' (never sent).

import { under } from './base.js';
import { FILES_MAX, UPLOAD_MS, api, fileCheck, fileTag, oneLine, roomPath, sendBlock, sizeText, str, uploadName, uploadRefusal } from './chatcore.js';

const AT_ONCE = 2; // uploads: the server takes few of one login at a time
const THUMB_PX = 128; // twice the size shown, for sharp screens
const PICTURE = /\.(?:png|jpe?g|gif|webp)$/i;

// waitingFiles draws the open chat's files into list. locked(room, id): the
// file goes with a message under way, so it stays. changed(room) follows a
// state, edited(room) a file the person added or removed. say(text) is read
// out. after takes the focus once no file is left.
export function waitingFiles({ list, after, locked, changed, edited, say }) {
  const rooms = new Map(); // room id → its files
  let open = '';
  let active = 0;
  let thumbs = Promise.resolve(); // pictures are decoded one at a time
  const of = (room) => rooms.get(room) || [];

  function make(tag, className, text) {
    const n = document.createElement(tag);
    n.className = className;
    if (text) n.textContent = text;
    return n;
  }

  function item(room, over) {
    const f = { room, file: null, name: '', size: 0, state: 'ready', pct: 0, id: '', why: '', picture: null, bar: null, xhr: null, gone: false, ...over };
    f.node = document.createElement('li');
    f.body = make('div', 'pbody');
    f.x = make('button', 'pdrop', '✕');
    f.x.type = 'button';
    f.x.addEventListener('click', () => remove(f));
    f.node.append(f.body, f.x);
    draw(f);
    return f;
  }

  // draw rebuilds what f shows, but never its remove button, which may have
  // the focus.
  function draw(f) {
    const bad = f.state === 'failed' || f.state === 'refused';
    const thumb = f.picture && !bad;
    f.node.className = `${thumb ? 'pthumb' : 'pfile'}${bad ? ' bad' : ''}`;
    f.node.title = f.name;
    f.x.setAttribute('aria-label', `Remove ${f.name}`);
    f.x.hidden = locked(f.room, f.id);
    f.bar = null;
    const parts = [];
    if (thumb) {
      parts.push(f.picture, make('span', 'sr', f.name));
    } else {
      const tag = make('span', 'fic', fileTag(f.name));
      tag.setAttribute('aria-hidden', 'true');
      const text = make('span', 'fn');
      text.append(make('b', '', f.name), make('span', '', bad ? f.why : sizeText(f.size)));
      parts.push(tag, text);
    }
    if (f.state === 'queued' || f.state === 'up') {
      f.bar = make('progress', '');
      f.bar.max = 100;
      f.bar.value = f.pct;
      f.bar.setAttribute('aria-label', `Uploading ${f.name}`);
      parts.push(f.bar);
    }
    if (f.state === 'failed') {
      const again = make('button', 'pagain', 'Try again');
      again.type = 'button';
      again.setAttribute('aria-label', `Try ${f.name} again`);
      again.addEventListener('click', () => {
        set(f, { state: 'queued', pct: 0, why: '' });
        f.x.focus();
        pump();
      });
      parts.push(again);
    }
    f.body.replaceChildren(...parts);
  }

  function set(f, over) {
    Object.assign(f, over);
    draw(f);
    changed(f.room);
  }

  function show(room) {
    open = room;
    const items = of(room);
    list.hidden = !items.length;
    list.replaceChildren(...items.map((f) => f.node));
  }

  function keep(room, items) {
    rooms.set(room, items);
    if (room === open) show(room);
    changed(room);
  }

  // The thumbnail is drawn from the file itself on a canvas: the page's
  // policy loads no picture but lever's own.
  async function picture(f) {
    if (f.gone || !PICTURE.test(f.name) || typeof createImageBitmap !== 'function') return;
    try {
      const b = await createImageBitmap(f.file);
      const c = document.createElement('canvas');
      c.width = THUMB_PX;
      c.height = THUMB_PX;
      const side = Math.min(b.width, b.height);
      c.getContext('2d').drawImage(b, (b.width - side) / 2, 0, side, side, 0, 0, THUMB_PX, THUMB_PX);
      b.close();
      c.setAttribute('aria-hidden', 'true');
      f.picture = c;
      draw(f);
    } catch {
      // not a picture the browser reads: its name does
    }
  }

  // add takes files from the person: the picker, a paste or a drop.
  function add(room, files, cfg) {
    const items = [...of(room)];
    const said = [];
    let over = 0;
    for (const file of files) {
      const same = (f) => f.file && f.state !== 'refused' && f.file.name === file.name && f.file.size === file.size && f.file.lastModified === file.lastModified;
      if (items.some(same)) continue;
      const why = fileCheck(file, cfg);
      if (why) {
        const f = item(room, { file, name: oneLine(file.name, 120) || 'file', size: file.size, state: 'refused', why });
        items.push(f);
        said.push(`${f.name} is not sent. ${why}.`);
        continue;
      }
      const sent = items.filter((f) => f.state !== 'refused');
      if (sent.length >= FILES_MAX) {
        over++;
        continue;
      }
      const f = item(room, { file, name: uploadName(file.name, sent.map((x) => x.name)), size: file.size, state: 'queued' });
      items.push(f);
      said.push(`${f.name} added.`);
      thumbs = thumbs.then(() => picture(f));
    }
    keep(room, items);
    edited(room);
    pump();
    say(said.join(' '));
    return over;
  }

  function discard(f) {
    f.gone = true;
    if (f.xhr) f.xhr.abort();
    // Dropped there at once; what this misses, the server drops in an hour.
    if (f.id) void api(`${roomPath(f.room)}/files/${encodeURIComponent(f.id)}`, { method: 'DELETE' });
  }

  function remove(f) {
    const items = of(f.room);
    const at = items.indexOf(f);
    if (at < 0 || locked(f.room, f.id)) return;
    discard(f);
    const left = items.filter((x) => x !== f);
    keep(f.room, left);
    edited(f.room);
    say(`${f.name} removed.`);
    if (f.room !== open) return;
    const next = left[Math.min(at, left.length - 1)];
    (next ? next.x : after).focus();
  }

  function pump() {
    for (const items of rooms.values()) {
      for (const f of items) {
        if (active >= AT_ONCE) return;
        if (f.state === 'queued') void upload(f);
      }
    }
  }

  async function upload(f) {
    active++;
    set(f, { state: 'up' });
    const res = await sendFile(f);
    active--;
    f.xhr = null;
    const id = res.status === 201 && res.body && typeof res.body === 'object' ? str(res.body.id) : '';
    if (id) f.id = id;
    if (f.gone) {
      if (id) discard(f);
    } else if (id) {
      set(f, { state: 'ready', name: oneLine(res.body.name, 120) || f.name });
    } else {
      const { why, final } = uploadRefusal(res.status, res.body);
      set(f, { state: final ? 'refused' : 'failed', why });
      say(`${f.name}: ${why}.`);
    }
    pump();
  }

  // XMLHttpRequest, not fetch: only it reports upload progress.
  function sendFile(f) {
    return new Promise((resolve) => {
      const xhr = new XMLHttpRequest();
      f.xhr = xhr;
      const done = (status, text) => {
        let body = text;
        try {
          body = JSON.parse(text);
        } catch {
          // not JSON: keep the text
        }
        resolve({ status, body });
      };
      xhr.open('POST', under(`${roomPath(f.room)}/files`));
      xhr.timeout = UPLOAD_MS;
      xhr.setRequestHeader('Accept', 'application/json');
      // The proxy refuses an upload without it: a custom header needs a CORS
      // preflight across origins, so a resend elsewhere cannot carry it.
      xhr.setRequestHeader('X-Lever-Upload', '1');
      xhr.upload.addEventListener('progress', (ev) => {
        if (!ev.lengthComputable || !(ev.total > 0)) return;
        f.pct = Math.floor((ev.loaded * 100) / ev.total);
        if (f.bar) f.bar.value = f.pct;
      });
      xhr.addEventListener('load', () => done(xhr.status, xhr.responseText));
      xhr.addEventListener('error', () => done(0, 'cannot reach the server'));
      xhr.addEventListener('timeout', () => done(0, 'no answer in time'));
      xhr.addEventListener('abort', () => done(0, 'stopped'));
      const form = new FormData();
      form.append('file', f.file, f.name);
      xhr.send(form);
    });
  }

  return {
    add,
    show,
    any: (room) => of(room).length > 0,
    block: (room) => sendBlock(of(room).map((f) => f.state)),
    // ready is what a message sent now carries.
    ready: (room) => of(room).filter((f) => f.state === 'ready').map(({ id, name, size }) => ({ id, name, size })),
    // sync shows or hides the remove buttons, as locked says now.
    sync: (room) => {
      for (const f of of(room)) f.x.hidden = locked(room, f.id);
    },
    // restore brings back the files of a message kept over a reload.
    restore(room, files) {
      if (!rooms.has(room) && files.length) keep(room, files.map((f) => item(room, f)));
    },
    // sent takes a stored message's files out, and the refused ones, which
    // the person has seen left behind.
    sent(room, files) {
      if (files.length || of(room).some((f) => f.state === 'refused')) {
        keep(room, of(room).filter((f) => f.state !== 'refused' && !files.some((x) => x.id === f.id)));
      }
    },
    // drop removes the files of a message the person discards.
    drop(room, files) {
      for (const f of of(room)) if (files.some((x) => x.id === f.id)) discard(f);
      this.sent(room, files);
    },
    // lapsed: the server no longer holds these for a message.
    lapsed(room, files) {
      for (const f of of(room)) {
        if (!files.some((x) => x.id === f.id)) continue;
        set(f, f.file ? { id: '', state: 'queued', pct: 0 } : { id: '', state: 'refused', why: 'It waited too long. Attach it again' });
      }
      pump();
    },
    // clear ends everything: another login has the page.
    clear() {
      for (const items of rooms.values()) for (const f of items) Object.assign(f, { gone: true }).xhr?.abort();
      rooms.clear();
      show(open);
    },
  };
}
