// The framed agent details (embed.go): state, usage and file names, read with
// the person's own login at this instance. No control, and nothing is taken
// from the page that frames it.

import { pageAt, under } from './base.js';

const NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;
const EVERY_MS = 15000;
const FILES_MAX = 50;

const str = (v) => (typeof v === 'string' ? v.slice(0, 200) : '');
const count = (v) => (Number.isFinite(v) && v >= 0 ? v.toLocaleString() : '');

// facts are the rows shown of an info answer: [name, text], empty ones left out.
export function facts(i) {
  const used = count(i.contextTokens);
  const of = count(i.contextWindow);
  return [
    ['State', [str(i.state), str(i.activity)].filter(Boolean).join(', ')],
    ['Model', str(i.model)],
    ['Context', used && of ? `${used} of ${of} tokens` : used && `${used} tokens`],
    ['Tokens today', count(i.todayTokens)],
    ['Restarts', count(i.restarts)],
  ].filter(([, v]) => v);
}

export function bytes(n) {
  if (!Number.isFinite(n) || n < 0) return '';
  return n < 1024 ? `${n} B` : n < 1048576 ? `${Math.round(n / 1024)} KB` : `${(n / 1048576).toFixed(1)} MB`;
}

function start() {
  const $ = (id) => document.getElementById(id);
  const at = pageAt(location.pathname);
  const agent = at && NAME.test(at.agent) ? at.agent : '';
  const say = (text) => {
    $('note').textContent = text;
    $('note').hidden = !text;
  };
  if (!agent) {
    say('There is no agent here you can open.');
    return;
  }
  $('status').textContent = agent;
  const link = $('open');
  link.textContent = 'Open on this instance';
  link.setAttribute('href', under(`/lever/go/${agent}/chat`));
  link.hidden = false;
  const make = (tag, text) => {
    const n = document.createElement(tag);
    n.textContent = text;
    return n;
  };
  const get = async (path) => {
    const r = await fetch(under(path), { credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(EVERY_MS) });
    return r.ok ? r.json() : r.status;
  };
  const load = async () => {
    if (document.visibilityState !== 'visible') return;
    try {
      const i = await get(`/lever/api/agents/${agent}/info`);
      if (typeof i === 'number') {
        say(i === 401 ? 'Sign in on this instance, then open this again.' : i === 403 || i === 404 ? 'There is no agent here you can open.' : 'The details did not load.');
        return;
      }
      say('');
      $('facts').replaceChildren(...facts(i).flatMap(([k, v]) => [make('dt', k), make('dd', v)]));
      // Off on this instance, or refused: no list.
      const f = await get(`/lever/api/files/${agent}`);
      const files = f && Array.isArray(f.files) ? f.files.slice(0, FILES_MAX).filter((x) => x && str(x.name)) : [];
      $('filebox').hidden = !files.length;
      $('files').replaceChildren(...files.map((x) => make('li', [str(x.name), bytes(x.size)].filter(Boolean).join(' · '))));
    } catch {
      say('The details did not load.');
    }
  };
  void load();
  setInterval(load, EVERY_MS);
  document.addEventListener('visibilitychange', load);
}

if (typeof document !== 'undefined') start();
