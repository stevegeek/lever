// The page of one file of a message (/lever/file/{room}/{id}/{n}): the chat
// page's preview in a tab of its own. It reads the message as the chat does,
// with the person's own login; a page someone made stays in the same locked
// frame, and its own address is never opened as a tab.

import { pageAt } from './base.js';
import { PAGE_WARNING, PREVIEWS_OFF, agentList, api, canReachOut, errorText, filesOf, fromName, historyItems, historyPath, sizeText, when } from './chatcore.js';
import { downloadLink, make, showFile } from './fileview.js';

const PAGE = 50;
const $ = (id) => document.getElementById(id);

function say(...texts) {
  $('filebody').replaceChildren(...texts.map((t) => make('p', 'notice', t)));
}

async function start() {
  const at = pageAt(location.pathname);
  let room;
  let id;
  let n;
  try {
    [room, id, n] = (at ? at.file : '').split('/').map(decodeURIComponent);
  } catch {
    say('There is no file at this address.');
    return;
  }
  // The link's fragment is the message's number: its page of one ends there.
  // Without it only the newest messages are looked through.
  const seq = /^#[1-9][0-9]{0,15}$/.test(location.hash) ? Number(location.hash.slice(1)) : 0;
  const [agents, history] = await Promise.all([api('/lever/api/agents'), api(historyPath(room, seq && seq + 1, seq ? 1 : PAGE))]);
  const roster = agents.ok ? agentList(agents.body) : null;
  if (!roster || !history.ok) {
    const bad = roster ? history : agents;
    say(`This file cannot be shown: ${errorText(bad.status, bad.body)}`);
    return;
  }
  const m = historyItems(history.body).find((x) => x.id === id);
  const f = filesOf(m).find((x) => String(x.n) === n);
  if (!f) {
    say('This file was not found. Open it from its chat.');
    return;
  }
  document.title = f.name;
  $('filename').textContent = f.name;
  const sub = (more) => {
    $('filesub').textContent = [fromName(m, roster), more, sizeText(f.size), when(m)].filter(Boolean).join(' · ');
  };
  sub('');
  downloadLink($('fileget'), room, m, f);
  $('fileget').hidden = false;
  if (f.open) void showFile($('filebody'), { room, m, f, roster, links: false, rows: sub, ready: () => $('fileget').focus() });
  else if (m.previewsOff) say(PREVIEWS_OFF, ...(canReachOut(f) ? [PAGE_WARNING] : []));
  else say('This type of file cannot be shown here. Download it to open it.');
}

void start();
