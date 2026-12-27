// The frame of an agent's terminal or details: another instance's page, whose
// address peerFrame (chatcore.js) builds from this instance's config only, or
// this instance's own terminal document. The frame cannot move this page, gets
// no message from it and none is read from it: this page cannot tell whether
// it loaded, so a link always stays beside it.

const FRAME = /^https[:][/][/][A-Za-z0-9.-]{1,253}(?::[0-9]{1,5})?[/]lever[/]embed[/](?:terminal|panel)[/][a-z0-9][a-z0-9-]{0,62}$/;
const OWN = /^(?:[/](?![.]{1,2}[/])[A-Za-z0-9._~-]+)*[/]lever[/]own[/]terminal[/][a-z0-9][a-z0-9-]{0,62}$/;

// showFrame puts the page at url into box, and leaves one already there
// alone; '' or any other address empties the box.
export function showFrame(box, url, title) {
  const want = FRAME.test(url) || OWN.test(url) ? url : '';
  const now = box.children[0];
  if (now ? now.getAttribute('src') === want : !want) return;
  box.replaceChildren();
  if (!want) return;
  const f = document.createElement('iframe');
  f.setAttribute('sandbox', 'allow-scripts allow-same-origin allow-popups allow-popups-to-escape-sandbox');
  f.setAttribute('referrerpolicy', 'no-referrer');
  f.setAttribute('allow', '');
  f.setAttribute('title', title);
  f.setAttribute('src', want);
  box.append(f);
}
