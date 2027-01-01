// Where the page is served. A front may publish an instance under a path
// prefix (/s/<name>/) and strip it before it forwards. The page reads it
// from its own address, here and nowhere else.
// Every request, stream and link the scripts build goes through under().

// A prefix is whole segments of letters, digits and "._~-", none of them "."
// or "..". So one with an empty segment ("//evil.test"), an escape ("%2f") or
// a backslash is refused, and prefix + "/lever/..." always reads as a path on
// the page's own origin, never as another host.
const PAGE = /^((?:\/(?!\.{1,2}\/)[A-Za-z0-9._~-]+)*)\/lever\/(?:(chat)|(terminal|own\/terminal|embed\/terminal|embed\/panel)\/([^/]+)|(file)\/([^/]+\/[^/]+\/[0-7])|(embed\/chat)(?:\/([^/]+)\/([^/]+))?|(embed\/unread))$/;

// pageAt reads a page's path: {prefix, page, agent}, prefix '' with none, page
// its name ('chat', 'terminal', ...) and agent as a page of one agent names it
// (unchecked), or null for any other path. The page of one file has file
// instead: its room, message and number, as the path writes them. A framed
// chat has instance too, '' with agent '' for the one of every room.
export function pageAt(path) {
  const m = PAGE.exec(String(path));
  if (m && m[5]) return { prefix: m[1], page: 'file', agent: '', file: m[6] };
  if (m && m[7]) return { prefix: m[1], page: 'embed/chat', instance: m[8] || '', agent: m[9] || '' };
  return m ? { prefix: m[1], page: m[2] || m[3] || m[10], agent: m[4] || '' } : null;
}

// under puts path, an absolute /lever/ path, under the page's prefix. It
// throws on an address pageAt refuses: without the prefix the path could be
// another instance's on the same origin.
export function under(path) {
  if (typeof location === 'undefined') return path; // no page: a unit test
  const at = pageAt(location.pathname);
  if (!at) throw new TypeError('lever: this address is not a page of lever');
  return at.prefix + path;
}
