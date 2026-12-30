// How a file of a message is drawn, for the chat page (chat.js) and the page
// of one file (file.js): its card, and what the preview shows. Everything
// a file holds is written as text; a page someone made runs only in a frame
// with no origin of its own, whose document the server gives its own policy.

import { under } from './base.js';
import { api, csvTable, downloadPath, fileMeta, fileTag, framePath, fromName, pageNotice, segments, viewErrorText, viewPath } from './chatcore.js';

const ROWS_MAX = 1000;
const COLS_MAX = 100;
const PARTS_MAX = 20000; // more pieces than this would hold the page up

// The only addresses given to an image or a frame.
const OWN = /^(?:\/(?!\.{1,2}\/)[A-Za-z0-9._~-]+)*\/lever\/(?:api\/rooms\/[^/?#]+\/messages\/[^/?#]+\/files\/[0-7]\/view|view\/[^/?#]+\/[^/?#]+\/[0-7])$/;
function load(node, path) {
  const url = under(path);
  if (OWN.test(url)) node.setAttribute('src', url);
}

export function make(tag, className, text) {
  const n = document.createElement(tag);
  if (className) n.className = className;
  if (text) n.textContent = text;
  return n;
}

// drawParts writes the parts of a text (segments) into box: chips, code and
// blocks as elements, an address as a link when links is true, the rest as
// text. A note's link is one this instance's own config allows (chat.hooks),
// so it opens at once, in a new tab, or where says (the target of an address).
export function drawParts(box, parts, links, where = () => '_blank') {
  for (const p of parts) {
    if (p.kind === 'text' || (p.kind === 'link' && !links)) {
      box.append(document.createTextNode(p.text));
      continue;
    }
    if (p.kind === 'link') {
      // The address itself is not the link's href: a click, a middle click
      // and "open in a new tab" all reach the "leaving Lever" dialog first.
      const a = make('a', 'extlink', p.text);
      a.setAttribute('href', '#');
      a.setAttribute('data-ext', p.text);
      box.append(a);
      continue;
    }
    if (p.kind === 'note') {
      const a = make('a', 'notelink', p.text);
      a.setAttribute('href', p.href);
      a.setAttribute('target', where(p.href));
      a.setAttribute('rel', 'noopener noreferrer');
      if (p.title) a.setAttribute('title', p.title);
      box.append(a);
      continue;
    }
    box.append(make(p.kind === 'block' ? 'pre' : p.kind === 'code' ? 'code' : 'span', p.kind, p.text));
  }
}

// picture is a file that is an image, at its own address.
export function picture(room, m, f, lazy) {
  const img = make('img', '');
  if (lazy) img.loading = 'lazy';
  img.decoding = 'async';
  img.alt = f.name;
  load(img, viewPath(room, m, f.n));
  return img;
}

// fileCard is a file as a card. icon is the download sign to copy; show and
// save are what its buttons do, show null when the file cannot be shown.
// save returns true to take the download's place. none says why the file can
// be neither shown nor downloaded here, '' when it can.
export function fileCard(room, m, f, { icon, none, show, save }) {
  const card = make('div', 'fcard');
  const tag = make('span', 'fic', fileTag(f.name));
  tag.setAttribute('aria-hidden', 'true');
  const text = make('span', 'fn');
  const name = make('b', '', f.name);
  name.title = f.name;
  text.append(name, make('span', '', none ? `${fileMeta(f)} · ${none}` : fileMeta(f)));
  card.append(tag, text);
  if (none) return card;
  if (show) {
    const b = make('button', 'fbtn', 'Open');
    b.type = 'button';
    b.setAttribute('aria-label', `Open ${f.name}`);
    b.addEventListener('click', () => show(b));
    card.append(b);
  }
  const get = make('a', 'dl');
  downloadLink(get, room, m, f);
  get.append(icon.cloneNode(true));
  get.addEventListener('click', (ev) => {
    if (save && save(get)) ev.preventDefault();
  });
  card.append(get);
  return card;
}

// downloadLink points a at the file's download. The name is the server's
// Content-Disposition's.
export function downloadLink(a, room, m, f) {
  a.setAttribute('href', under(downloadPath(room, m, f.n)));
  a.setAttribute('download', '');
  a.setAttribute('aria-label', `Download ${f.name}`);
  a.title = 'Download';
}

function table(t, name) {
  const wrap = make('div', 'csvbox');
  wrap.setAttribute('role', 'region');
  wrap.setAttribute('aria-label', `Table of ${name}`);
  wrap.setAttribute('tabindex', '0');
  const notes = [];
  if (t.total > t.rows.length) notes.push(`the first ${t.rows.length.toLocaleString()} of ${t.total.toLocaleString()} rows`);
  if (t.wide) notes.push(`the first ${t.cols} columns`);
  if (notes.length) wrap.append(make('p', 'pvnote', `This shows ${notes.join(' and ')}. Download the file for all of it.`));
  // A column of numbers lines up on the right.
  const number = /^[-+(]?[$€£]?[\d.,\s]*\d[\d.,\s]*[%)]?$/;
  const right = Array.from({ length: t.cols }, (_, i) => t.rows.length > 1 && t.rows.slice(1).some((r) => r[i]) && t.rows.slice(1).every((r) => !r[i] || number.test(r[i])));
  const tab = make('table', 'csv');
  const head = make('thead');
  const body = make('tbody');
  t.rows.forEach((r, y) => {
    const tr = make('tr');
    for (let i = 0; i < t.cols; i++) {
      const cell = make(y ? 'td' : 'th', right[i] ? 'num' : '', r[i]);
      if (!y) cell.setAttribute('scope', 'col');
      tr.append(cell);
    }
    (y ? body : head).append(tr);
  });
  tab.append(head, body);
  wrap.append(tab);
  return wrap;
}

// showFile draws file f of message m into box, in place of what is there.
// scripts: this instance lets a page's scripts run. rows(text) is told how
// long a table is. ready() runs once a press of Open took that button away.
export async function showFile(box, { room, m, f, roster, links, rows, ready }) {
  // A later file replaces view, so an answer that comes late writes into a
  // node no longer shown.
  const view = make('div', `pvview ${f.kind}`);
  box.replaceChildren(view);
  const say = (text) => {
    const p = make('p', 'notice', text);
    p.setAttribute('role', 'status');
    view.replaceChildren(p);
  };
  if (f.kind === 'page') {
    const scripts = !!(roster && roster.files && roster.files.scripts);
    const from = fromName(m, roster);
    const line = make('p', 'pvsafe', pageNotice(from === 'You' ? 'you' : from, scripts));
    const b = make('button', 'fbtn', 'Open');
    b.type = 'button';
    const ask = make('div', 'pvask');
    ask.append(line, b);
    b.addEventListener('click', () => {
      const frame = make('iframe', '');
      frame.setAttribute('sandbox', scripts ? 'allow-scripts' : '');
      frame.setAttribute('referrerpolicy', 'no-referrer');
      frame.setAttribute('allow', '');
      frame.title = f.name;
      load(frame, framePath(room, m, f.n));
      view.replaceChildren(line, frame);
      ready();
    });
    view.append(ask);
    return;
  }
  if (f.kind === 'image') {
    const img = picture(room, m, f, false);
    img.addEventListener('error', () => say('This picture cannot be shown. Files are kept for 30 days.'));
    view.append(img);
    return;
  }
  say('Loading…');
  const res = await api(viewPath(room, m, f.n));
  if (!res.ok) {
    say(viewErrorText(res.status, res.body));
    return;
  }
  if (f.kind === 'csv') {
    const t = csvTable(res.text, ROWS_MAX, COLS_MAX);
    if (!t.total) {
      say('This table is empty.');
      return;
    }
    rows(`${t.total.toLocaleString()} ${t.total === 1 ? 'row' : 'rows'}`);
    view.replaceChildren(table(t, f.name));
    return;
  }
  const text = make('div', f.kind === 'markdown' ? 'pvtext body' : 'pvtext plain');
  text.setAttribute('tabindex', '0');
  text.setAttribute('role', 'region');
  text.setAttribute('aria-label', f.name);
  const parts = f.kind === 'markdown' ? segments(res.text, new Set()) : [];
  if (parts.length && parts.length <= PARTS_MAX) drawParts(text, parts, links);
  else text.textContent = res.text;
  view.replaceChildren(text);
}
