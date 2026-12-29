// The two-pane layout is chat.css's cascade, which no fake browser runs. This
// applies its display rules the way a browser does (media query,
// specificity, order, !important): a wide screen with a chat open must not
// hide the list, Back included.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const css = readFileSync(new URL('./chat.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');

// One level of @media nesting, as chat.css has.
function rules(text) {
  const out = [];
  let order = 0;
  const walk = (body, media) => {
    let i = 0;
    while (i < body.length) {
      const open = body.indexOf('{', i);
      if (open < 0) break;
      const prelude = body.slice(i, open).trim();
      let depth = 1;
      let j = open + 1;
      while (depth > 0 && j < body.length) {
        if (body[j] === '{') depth++;
        else if (body[j] === '}') depth--;
        j++;
      }
      const inner = body.slice(open + 1, j - 1);
      if (prelude.startsWith('@media')) walk(inner, prelude.slice(6).trim());
      else {
        const m = /(?:^|;)\s*display\s*:\s*([^;!]+?)\s*(!important)?\s*(?:;|$)/.exec(inner);
        if (m) for (const sel of prelude.split(',')) out.push({ sel: sel.trim(), media, display: m[1], important: !!m[2], order: order++ });
      }
      i = j;
    }
  };
  walk(text, '');
  return out;
}

// Only the conditions chat.css uses.
function mediaMatches(media, width) {
  if (!media) return true;
  return media.split(/\band\b/).every((part) => {
    const c = /\(\s*(min|max)-width\s*:\s*([\d.]+)px\s*\)/.exec(part);
    if (c) return c[1] === 'min' ? width >= Number(c[2]) : width <= Number(c[2]);
    if (/prefers-color-scheme/.test(part)) return true;
    throw new Error(`chatcss.test: unknown media condition ${part}`);
  });
}

function compound(s) {
  const c = { tag: '', id: '', classes: [], not: [], attrs: [], other: false };
  const re = /(#[\w-]+)|(\.[\w-]+)|(:not\(\.([\w-]+)\))|(\[([\w-]+)\])|([a-z][\w-]*)|(\*)|(::?[\w-]+)/g;
  let m;
  let seen = '';
  while ((m = re.exec(s))) {
    seen += m[0];
    if (m[1]) c.id = m[1].slice(1);
    else if (m[2]) c.classes.push(m[2].slice(1));
    else if (m[3]) c.not.push(m[4]);
    else if (m[5]) c.attrs.push(m[6]);
    else if (m[7]) c.tag = m[7];
    else if (m[9]) c.other = true; // :empty, ::before, ...: never one of the three elements below
  }
  if (seen !== s) throw new Error(`chatcss.test: cannot read selector part ${s}`);
  return c;
}

const specificity = (parts) => parts.reduce((a, c) => [a[0] + (c.id ? 1 : 0), a[1] + c.classes.length + c.not.length + c.attrs.length, a[2] + (c.tag ? 1 : 0)], [0, 0, 0]);

function matchesEl(c, el) {
  if (c.other) return false;
  if (c.tag && c.tag !== el.tag) return false;
  if (c.id && c.id !== el.id) return false;
  if (c.classes.some((k) => !el.classes.includes(k))) return false;
  if (c.not.some((k) => el.classes.includes(k))) return false;
  if (c.attrs.some((a) => !(el.attrs || []).includes(a))) return false;
  return true;
}

// Importance, then specificity, then source order.
function later(a, b) {
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return a[i] > b[i];
  return false;
}

function display(all, el, ancestors, width) {
  let best = null;
  for (const r of all) {
    if (!mediaMatches(r.media, width)) continue;
    const parts = r.sel.split(/\s+/).map(compound);
    if (!matchesEl(parts[parts.length - 1], el)) continue;
    // Descendant combinators: each earlier part matches some ancestor, in order.
    let k = parts.length - 2;
    for (const a of ancestors) if (k >= 0 && matchesEl(parts[k], a)) k--;
    if (k >= 0) continue;
    const key = [r.important ? 1 : 0, ...specificity(parts), r.order];
    if (!best || later(key, best.key)) {
      best = { key, display: r.display };
    }
  }
  return best ? best.display : 'block';
}

function layout(width, chatting) {
  const all = rules(css);
  const body = { tag: 'body', id: '', classes: chatting ? ['chatting'] : [] };
  const app = { tag: 'div', id: 'app', classes: ['app'] };
  const list = { tag: 'section', id: 'pane-list', classes: ['pane'] };
  const chat = { tag: 'section', id: 'pane-chat', classes: ['pane'] };
  const header = { tag: 'header', id: '', classes: [] };
  const back = { tag: 'button', id: 'back', classes: [] };
  const more = { tag: 'button', id: 'more', classes: ['iconbtn'] };
  const tools = (open) => ({ tag: 'nav', id: 'tools', classes: open ? ['tools', 'open'] : ['tools'] });
  return {
    list: display(all, list, [app, body], width),
    chat: display(all, chat, [app, body], width),
    back: display(all, back, [header, chat, app, body], width),
    more: display(all, more, [header, chat, app, body], width),
    tools: display(all, tools(false), [header, chat, app, body], width),
    toolsOpen: display(all, tools(true), [header, chat, app, body], width),
  };
}

test('the cascade reader works on a known case', () => {
  const all = rules('a{display:block} @media (min-width: 10px){ #x{display:flex} } body.c #x{display:none}');
  const x = { tag: 'a', id: 'x', classes: [] };
  assert.equal(display(all, x, [{ tag: 'body', id: '', classes: ['c'] }], 20), 'none', 'more specific wins over a media rule');
  assert.equal(display(all, x, [{ tag: 'body', id: '', classes: [] }], 20), 'flex');
  assert.equal(display(all, x, [{ tag: 'body', id: '', classes: [] }], 5), 'block');
});

test('a wide screen always shows the list beside the chat, with no Back', () => {
  for (const width of [720, 1280]) {
    for (const chatting of [false, true]) {
      const l = layout(width, chatting);
      assert.notEqual(l.list, 'none', `list at ${width}px, chatting=${chatting}`);
      assert.notEqual(l.chat, 'none', `chat pane at ${width}px, chatting=${chatting}`);
      assert.equal(l.back, 'none', `Back at ${width}px, chatting=${chatting}`);
    }
  }
});

test('a phone shows one pane, and Back whenever the list is hidden', () => {
  for (const width of [360, 719]) {
    const list = layout(width, false);
    assert.notEqual(list.list, 'none', `list at ${width}px`);
    assert.equal(list.chat, 'none', `chat pane hidden at ${width}px with no chat`);
    const chat = layout(width, true);
    assert.equal(chat.list, 'none', `list hidden at ${width}px with a chat open`);
    assert.notEqual(chat.chat, 'none', `chat pane at ${width}px`);
    assert.notEqual(chat.back, 'none', `Back at ${width}px with a chat open`);
  }
});

// The top bar never squeezes the agent's name: on a phone the actions are a
// menu behind More, shown only when open; from 720px they are a row and
// More is gone.
test('a phone folds the chat actions into the More menu', () => {
  for (const width of [320, 375, 719]) {
    const l = layout(width, true);
    assert.notEqual(l.more, 'none', `More at ${width}px`);
    assert.equal(l.tools, 'none', `the actions are folded at ${width}px`);
    assert.equal(l.toolsOpen, 'flex', `an open menu shows them at ${width}px`);
  }
  for (const width of [720, 1280]) {
    const l = layout(width, true);
    assert.equal(l.more, 'none', `no More at ${width}px`);
    assert.notEqual(l.tools, 'none', `the actions are a row at ${width}px`);
    assert.notEqual(l.toolsOpen, 'none', `a menu left open is a row at ${width}px`);
  }
  assert.match(css, /nav\.tools \.iconbtn::after \{ content: attr\(aria-label\);/, 'each row shows its name');
});

// The chat header is icons, so it fits on a phone: each control is named by
// aria-label and title, its SVG is hidden from assistive technology, and no
// visible text label comes back to push the controls off the screen.
test('the chat header controls are named icons', () => {
  const html = readFileSync(new URL('./chat.html', import.meta.url), 'utf8');
  const header = /<section id="pane-chat"[\s\S]*?<header>([\s\S]*?)<\/header>/.exec(html)[1];
  for (const [id, tag, name] of [['back', 'button', 'Back to the chats'], ['files', 'button', 'Files'], ['settings', 'button', 'Settings'], ['showme', 'button', 'Only messages to me'], ['about', 'button', 'Agent details']]) {
    const m = new RegExp(`<${tag} id="${id}"([^>]*)>([\\s\\S]*?)</${tag}>`).exec(header);
    assert.ok(m, id);
    assert.match(m[1], new RegExp(`aria-label="${name}"`), `${id} aria-label`);
    assert.match(m[1], new RegExp(`title="${name}"`), `${id} title`);
    assert.match(m[1], /class="iconbtn"/, id);
    assert.match(m[2], /^<svg class="ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false">(<path d="[^"<>]+"\/>)+<\/svg>$/, `${id}: one hidden icon, no text`);
  }
  assert.match(header, /<button id="files"[^>]*aria-controls="filespanel" aria-expanded="false"/);
  assert.match(header, /<button id="settings"[^>]*aria-controls="settingspanel" aria-expanded="false"/);
  assert.match(header, /<button id="more" class="iconbtn" type="button" aria-label="More" title="More" aria-controls="tools" aria-expanded="false" hidden><svg class="ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false">(<path d="[^"<>]+"\/>)+<\/svg><\/button>\n {4}<nav id="tools" class="tools"/,
    'More, hidden at first, comes just before the menu it opens');
  assert.match(css, /nav\.tools \{ flex: none;/, 'the controls never shrink; the name gives way');
});

// The settings panel: each control has a visible label tied to it, each
// option its help text, and no control sits outside the panel.
test('the settings panel labels its controls', () => {
  const html = readFileSync(new URL('./chat.html', import.meta.url), 'utf8');
  const panel = /<div id="settingspanel" class="settings" role="group" aria-label="[^"]+" hidden>([\s\S]*?)\n {4}<\/div>\n {2}<\/header>/.exec(html);
  assert.ok(panel, 'the panel sits in the chat header, hidden at first');
  assert.match(panel[1], /<div id="readvoicerow" class="setrow" hidden><label for="readvoice">[^<]+<\/label><select id="readvoice"><\/select><\/div>/);
  for (const id of ['autosend', 'autoread']) {
    assert.match(panel[1], new RegExp(`<div id="${id}row" class="setrow check" hidden><input id="${id}" type="checkbox" aria-describedby="${id}help"><label for="${id}">[^<]+</label><p id="${id}help" class="help">[^<]+</p></div>`), id);
  }
  assert.match(panel[1], /background tab may not play/);
  assert.equal((html.match(/id="readvoice"/g) || []).length, 1);
  assert.match(css, /\.settings \{\n {2}position: absolute;/);
  assert.match(css, /#mic\.autosend::after/);
});

// A phone shows the live panel's output only: its buttons are in the info
// modal (Details), which keeps them at every width.
test('a phone hides the live panel\'s buttons, not the info modal\'s', () => {
  const all = rules(css);
  const acts = { tag: 'div', id: '', classes: ['acts'] };
  const live = { tag: 'aside', id: 'live', classes: ['live'] };
  const info = { tag: 'dialog', id: 'agentinfo', classes: ['agentinfo'] };
  for (const width of [320, 719]) {
    assert.equal(display(all, acts, [live], width), 'none', `live at ${width}px`);
    assert.equal(display(all, acts, [info], width), 'flex', `info at ${width}px`);
  }
  for (const width of [720, 1280]) assert.equal(display(all, acts, [live], width), 'flex', `live at ${width}px`);
  assert.equal((css.match(/::backdrop/g) || []).length, 5, 'one backdrop rule for the dialogs, one for the members sheet');
  assert.match(css, /\.memberpanel::backdrop \{/);
  assert.match(css, /\.agentinfo::backdrop, \.dlg::backdrop, \.extdlg::backdrop, \.fileview::backdrop \{/);
});
