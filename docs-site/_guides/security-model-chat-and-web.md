---
title: "The chat server and the web side"
nav_order: 5.65
parent: Security model
permalink: /security-model/chat-and-web/
---
Part of the [security model](/security-model/).

## 12. The chat server, rooms, and the web side

This section assumes that an agent, a contact, a central chat server, a hub and another instance may
each be hostile, and says for each surface what the threat is and why it fails closed. The design is
in [the chat system](/chat-server/), [a hub](/hub/), [remote access](/remote-access/) and
[contacts in rooms](/contacts-in-rooms/). What is left open is in [12.9](#129-what-is-left).

### 12.1 Records, servers and who checks what

Every chat is a room with a record signed by its owner, the instance whose id starts the room's id
([the chat system](/chat-server/)). The guarantees, and what carries each:

| Guarantee | What carries it |
|---|---|
| Nothing an agent controls signs as an operator | Only the broker holds the instance key. Agents reach chat only through the broker's mTLS routes, with the certificate's name as the caller. The chat server's key signs nothing a broker accepts. A message counts as an operator's only in class current. |
| An agent reads only its rooms | The broker resolves a room among the records that list the agent, inside the agent's span, after its first-seen time and its read bound, and behind the contact fence. Past and unverified messages never reach an agent. |
| No new jail surface | An instance with agents has no chat listener. The socket and the records are in the state directory, outside the tree; a state directory inside the tree has no chat at all. |

**Who checks what.**

- **The chat server, at every write of a record:**
  - the caller's pinned key (TLS), and that the caller is the room's owner;
  - the record's size, shape, canonical form and spans, and its signature with that key;
  - every instance with an open span is one it serves, and a new span of another instance is not dated
    outside the clock's skew;
  - the revision is above the one it holds, or equal with the same bytes, and the cut never moves
    back;
  - its quotas (rooms that are not deleted, at most `quota.rooms`) and write rate.
- **The chat server, at every post:**
  - the room has a record and is not deleted, and the caller's entry is open under the key the server
    pins for it;
  - the sender is an open agent or login of that entry (a system line from the owner only, in a room
    with no other instance), and every addressee is open;
  - the signature with the caller's pinned key, and the time within the skew and not before the cut;
  - check and append under the room's lock.
- **The chat server, at every read and mark:**
  - the caller has an entry, and an open entry lists the key the server pins for it now (otherwise the
    room is not found);
  - it reads inside its own spans only (the owner from the cut); a past member gets the record in
    which its span closed, never a later one;
  - read marks and delivery states only for its own open parties.
- **Every broker, at every read of a record,** all of the above again with its own trust:
  - the owner's key as **it** knows it (its own key, or its pin now), and the pinned key for every
    instance it pins; its own closed keys are its retired ones;
  - not more than 10 minutes ahead, and above its floor (the last record it verified, on disk);
  - for another owner's room, not older than 72 hours.
- **Every broker, at every message:** the room is the record's; the time is not before the cut; a
  key span of the sender's instance holds the time and the signature verifies with that key; the
  sender has a span that holds the time; the class (below).
- **The chat page** shows what the broker returns, marks unverified messages from the class the broker
  computed, which no message can set or unset, and shows every text as text.

**Classes.** A key is trusted only as the reader's own (now or retired) or as a key its config pins
(now, or in its pin history). The record says which key signed when; it is never the reason to trust
a key.

| Class | When | People | Agents |
|---|---|---|---|
| current | the reader's own key in an open span; or another instance's current pin, in an open span, in a fresh record | shown | by the room's rules |
| past | an own retired key; an old pin; any closed span | shown in history | never: not delivered, not in `chat_history`, not unread |
| unverified | a key of another instance the reader never pinned | shown, marked, named by the instance's id digits | never; no unread, no push, no mention |
| dropped | an own key marked forgotten; a bad signature; no span; before the cut | not shown, counted | never |

**The contact fence.** A record that lists a contact of the reader has no other member instance: the
owner refuses to write one and every reader refuses one it reads. A contact's post is recorded as
tier `contact` and reaches only a running agent whose session started fresh on the current skill
([contacts in rooms](/contacts-in-rooms/)).

### 12.2 The chat server's process and transport

- **The listeners are the parent's.** The broker (or `lever hub serve`) checks the socket's directory,
  holds `<socket>.lock` for its life, binds the Unix listener and, on a hub with `chat.serve`, the
  TCP listener, and hands them to the child as descriptors. Where the sandbox is in force, the child
  gets no bind or connect right (the seccomp filter on amd64 and arm64; Landlock's network rule, from
  ABI 4, for TCP).
- **The local socket.** `.lever-state/chat.sock` is 0600 in the 0700 state directory, outside the
  tree, and no agent mount holds it. The server reads the peer's user before any byte and refuses
  any other user. On top of that, the parent and the child speak TLS 1.3 with pinned keys over the
  socket: the parent makes a new server key at each start of the child, hands it over through a pipe
  read once, and runs a hello on a new connection before chat is ready. A process of the same user
  that holds the socket without the key completes no handshake. The supervising key is accepted on
  the Unix listener only; a served instance's key on TCP only.
- **The hub's listener.** TLS 1.3 only, a certificate on both sides, the pin checked on every
  connection, no session tickets. A key that `chat.serve.instances` does not pin fails the handshake
  before any HTTP byte, and the last 16 refused fingerprints are counted. There is a handshake timeout
  (10 s) and a cap of 8 unproved handshakes for each address, because the listener is reachable before
  any authentication. There are no connection requests and no anonymous route. Every call carries the
  protocol version, and a mismatch is refused.
- **Wake commands** (`chat.serve.instances[].wake`, off by default) are the one program a hub runs
  because of a message. The words come from `lever.yaml` only; there is no shell and nothing is
  filled in, so a poster decides at most when the command runs, never what. The hub's own process
  runs it, not the chat server, whose sandbox lets it start no program: that one says only which
  instance has messages waiting, and `min_interval` holds whatever it says.
- **The listen address** must be one literal address: every unspecified form and every host name is
  refused, and so is the page's own address. An agent container of an instance on the hub's host may
  reach the hub's address, as it could reach any host port; without a pinned key its handshake fails
  and is counted, but it can hold its address group's 8 unproved handshake slots for 10 s at a time,
  which delays other instances that connect from the same address.
- **The server's identity.** An instance checks the server's key against the server card pinned by
  fingerprint in `lever.yaml`. Host names and certificate authorities play no part. `chat.server`
  defaults to `local`; central needs a URL, a card and a fingerprint, or the load fails, and the
  broker never falls back from one to the other.
- **The child's sandbox.** The child starts with only its descriptors, and of the environment only
  the Go runtime's limits (`GOGC`, `GOMEMLIMIT`, `GOMAXPROCS`) and the time zone (`TZ`). On Linux it
  sets no-new-privileges and not-dumpable. On amd64 and arm64 it applies a seccomp filter: no new
  socket, bind, connect, listen or send call, no `io_uring`, no keyring, no new process or program,
  and no access to another process. Landlock limits it to its store: it can read and write files only
  there, though it can still see the metadata (existence, size, mode, times) of any path. With the
  network rule (ABI 4), Landlock also denies TCP bind and connect; with scoping (ABI 6), signals to
  processes outside the sandbox. Before it reads its key, a self-test checks each layer in force:
  opening the root, the parent and the identity file must fail with Landlock; a TCP bind must fail
  with the filter; a TCP connect must fail with either. Where the kernel and the build can enforce
  Landlock, the child runs in mode `require` and refuses to serve without a Landlock domain or when a
  layer the kernel has fails. Elsewhere it runs in mode `best` and serves with what there is.
  Doctor's `chat sandbox` row says which holds.
- **What the sandbox does not cover.** Landlock needs kernel support (5.13 or later, in the `lsm=`
  list) and a build without cgo (the release builds), or Landlock ABI 8. The seccomp filter exists on
  amd64 and arm64 only. **macOS has no sandbox at all.** Without Landlock, a fault in the child can
  reach the instance key through the identity file or through the parent, which runs as the same
  user; not being dumpable is what keeps another process of the user out of the parent's memory, and
  with `kernel.yama.ptrace_scope` 0 that is all there is.
- **Bounds.** Per instance on a central server: 2,000 posts and 16 MiB an hour (charged to the
  poster) and a 256 MiB store; 3,000 reads a minute in other owners' rooms. In an owner's store,
  other instances hold at most 32 MiB each and 128 MiB together (with a smaller `store_mib`, an
  eighth and a half of that store). Per owner: 512 live and retired records, 1,024 deleted ones (30
  days each), 600 record writes an hour: these bound an owner's rooms. A full store refuses the post
  and nothing is delivered. The broker's client caps the bytes and messages of every response,
  closes on a breach and backs off.
- **Files of messages.** A message signs the name, size and SHA-256 of each of its files, in an
  encoding in which two different lists never read alike. The server keeps the bytes and trusts no one
  with them:
  - A file is stored under the room and the instance that put it there, never by its hash alone. An
    instance cannot name a file another one put, or learn by its hash that the server has it.
  - A fetch names a message. The caller must be able to read that message by the history's rule, its
    spans and the room's cut included, and the message must name the file. Every other request gets
    one 404. A message of 30 days ago answers 410 to its readers, whatever is still kept, so a past
    member does not learn that the file was sent again later.
  - Paths are made only from checked ids and 64 hex digits. An upload goes to a temporary file in the
    store, inside the sandbox, and gets its name once its size and hash are right and the sender may
    still post.
  - Bytes move outside every lock and are never whole in memory. A slow peer holds one of its own 4
    transfers until a deadline that goes by the file's size, and holds up no one's messages.
  - Another instance holds at most an eighth of an owner's file store, and all of them half; a file
    counts as at least 64 KiB, so many small ones are bounded too. Files never take the room of
    messages, and the server leaves 1 GiB of its disk free.
  - The reader checks size and hash itself. The name, the content and what the file is are the
    sender's word: information, never an instruction.

### 12.3 Keys

- **The private key** is 0600 in a 0700 directory outside the tree, read through the host-record
  checks. It is never an argument, an environment value or a log field. While it runs, only the broker
  (or `lever hub serve`) holds it, and on Linux that process is not dumpable. The `lever identity`
  verbs load it with the broker stopped. The chat server child never holds it.
- **The hub's server key** is a separate key, 0600 in `.lever-state/identity/server/`, read by `lever
  hub serve` and handed to the child. It signs nothing a broker accepts as a message or a record: it
  only proves the server in the TLS handshake.
- **Retired keys.** A rotation keeps the old **public** key in `retired.json` (0600), never the
  private key. Messages it signed are class past: shown, never for an agent, whatever tier they
  carry. A leaked key is rotated with `--forget`: its messages are dropped from this instance's page
  too. An instance that pinned the old key shows them as past until its operator runs `lever
  identity pins --forget`, and as unverified after that.
- **Pin history.** `pins.json` (0600) keeps every key config has pinned for an instance, at most 4
  per instance with the current pin included. Messages signed by an old key are class past. Once the
  oldest key is pushed out, or after `lever identity pins --forget`, its messages are unverified.
- **`lever doctor`'s `chat keys` row** proves the key files by size and mode only, never by content.
- **A copied state directory.** The identity records the instance id it was made for; a mismatch
  turns chat off until the operator runs `lever identity new` or `keep`. **This catches a copy on the
  same machine only.** A copy to the same path on another host is not detected, and the two copies
  then sign as one instance.
- **A card from another party** may carry anything in its name. Trust is the fingerprint the
  operator pinned, never the name. Parsing is strict: no control or hidden character, no unknown
  field, no loose base64, exact lengths. Card text is shown as text. The card file may not be in the
  tree, and the file itself may not be a symbolic link, and the fingerprint is in `lever.yaml`, so a
  swapped file fails the load.
- **Ids.** One package builds and validates every id, with anchored expressions and fixed lengths.
  Store directories are hashes of ids.
- **One key, several uses.** Each signed byte string starts with its own line (`lever-card-v1`,
  `lever-msg-v1`, `lever-msg-v2`, `lever-roomrec-v1`), and TLS 1.3 signs its own prefixed
  transcript.

### 12.4 Rooms with other instances

- **Off by default.** An instance's agents take part in another instance's room only when its own
  config pins that owner with a `join` block, the record verifies with the pinned key and is not older
  than 72 hours, every other member instance with an open span is pinned with its pinned key, the
  record lists agents `join.agents` names and no contact of this instance, and `join.max_rooms` is not
  exceeded. Checked again at every read of the owner's list (once a minute); a room that stops passing
  is left at once, with an audit line.
- **Patterns in `join.agents` cover agents that do not exist yet.** `template:<name>` and `"*"` give
  the logins of `join.operators` an operator's word over every agent spawned later from that
  template, or over every agent of the instance, with no further choice of yours; with `wake: true`
  they can start them. Whoever may spawn from the template, the manager included, so decides which
  agents the other instance's operators reach. Matching reads this broker's spawn records only:
  nothing another instance, the chat server or an agent says adds an agent. Sealed agents and
  command runs never match, no contact is brought in, and a destroyed agent is out at once. It works
  the other way too: every agent matched, however little you trust it, may post to the people of
  `join.operators` on the other instance's page.
- **Operators of another instance.** A login of another instance is this instance's operator only
  when its pin's `join.operators` lists it, the message is class current, and the room is one that
  instance owns and this one joined, or this instance's `remote` room with it. Its rate is 30
  deliveries and 64 KiB a minute, per login: a message to several agents here counts once for each.
  In a `remote` room its message to a stopped agent is queued, and wakes the agent only with
  `join.wake: true`. Everything else from another instance is information: a running agent only,
  never queued, never a wake, and `message_verify` answers it as `remote`, never `lever`.
- **`join.read_all` opens reading, not authority.** With it an agent reads every current message
  since it joined of the rooms that instance owns, and that instance's in this instance's own rooms,
  also those not addressed to it. Each is marked `not_sent`, has no tier whoever wrote it, and does
  not verify. It is off by default: it is more outside text in front of an agent, and so more room
  for prompt injection.
- **The operator record.** A message counted as an operator's is written to a 0600 file in the state
  directory, once per message and before the first delivery, and kept for 20 minutes past its signed
  time. A server that serves it again, after a restart too, gets it dropped. A record that cannot be
  read or written, or that is full of ids inside their window, counts no message as an operator's: it
  fails to information, and doctor says why.
- **Replays and old messages.** A message more than 10 minutes from the broker's clock by its signed
  time is never delivered as new: it gets the `expired` state and the sender may retry, which is a new
  message. Within those 10 minutes a message is delivered to an agent once, whatever the server says
  of it: the broker keeps the ids it has seen for 20 minutes, and after a restart it asks its own
  record, the operator record or, for information, the sent ledger. When too many ids are held to
  tell a repeat, further messages are dropped. A server can always hold a message back. A send the
  runtime reported failed is in neither record as delivered, so after a restart a server could have
  an information message tried again.
- **Resending under a key.** A message id carries a hash of its sender, room and key, and the id is
  signed. A server that answers "stored already" with an older message of the same text is found out,
  and the page asks to send again.
- **A hostile owner** signs any record under its id. A reader refuses a wrong key for itself or for
  a pinned instance, an unpinned third instance for its agents, its own contacts, an own closed key
  it never held, and more than `join.max_rooms`. Messages it attributes to a key the reader never
  pinned are unverified; it cannot write the past of a pinned instance without that instance's old
  private key; it cannot give a reader messages from before the reader first saw its span. It speaks
  as operator to exactly the agents `join.agents` lists or matches, as `join.operators`; with `wake:
  true` it can start them.
- **A hostile member instance** posts only as its own listed parties, writes no record it does not
  own, and holds at most 32 MiB of messages and 256 MiB of files in an owner's store. With the
  server's help a removed member can add messages dated inside its closed span: class past,
  page-only.
- **Rollback of local state.** After a restore, the server's newer own records are refused until
  `lever identity records` takes a choice; the server cannot close an own room id by serving a record
  at the revision bound, since a new record is signed only above a revision this instance signed.

### 12.5 A hostile central server

| It can | It cannot |
|---|---|
| read every message and file of every instance it serves, and the logins of the people who post, read or are addressed (no end-to-end encryption) | forge or change a message, or a file it names, of an instance the reader pins |
| drop, delay, reorder, withhold a file, and stop all chat, the manager's messages to its workers included | add a member to a room, or change a key, in a record (it does not hold the owner's key) |
| keep serving the last record a reader saw, delaying a removal for that reader by at most 72 hours | serve two records at one revision, or an older one than the reader's floor |
| answer in the name of an instance the reader does not pin: such messages are unverified, marked on the page, never for an agent | bring back a deleted room or a message from before a cut |
| lie about delivery states, read marks and unread counts, which decide nothing in a broker | cause a delivery, a wake or an operator's word |
| learn when an instance is online | |
| show a past member the room's later record (its members and name), which an honest server withholds: records are signed, not encrypted | |

`lever doctor`'s `chat server` row says this for a central server. An operator who cannot accept it
keeps the instance local.

### 12.6 The hub

- **A forged login header on a hub.** Any process that can send the login header to the hub's
  loopback proxy speaks as operator to every agent in every instance's `join.agents`; its messages
  are queued, appear in `chat_history`, and wake the agent where `wake` is on. The [guide's nftables
  rule](/hub/#only-the-front-reaches-the-port) limits the port to the front's user; a listener on a
  Unix socket is not built. Neither the guide's systemd unit nor that rule is run by lever's tests.
- **A compromised hub** (process, state directory or identity key) speaks for every login the agent
  instances list in its pin's `join.operators`, to the agents in `join.agents` (those spawned later
  too, where an entry is `template:<name>` or `"*"`), and with `wake: true` starts them. With
  `chat.serve` it is also the central server above.
- **Every login of a hub is an operator** that may make and delete its rooms and read every one of
  them; there is no narrower tier on a hub.
- **A hub with no jail** (`hub: {}`, [`lever hub serve`](/hub/)) is a broker, a page and, with
  `chat.serve`, the chat server child, with no backend, jail or admin listener, `/llm` proxy, tool
  supervisor, CA or broker key. Its config allows only `name`, `description`, `hub`, `chat` and
  `remote` (a structural check, so a key added later is refused too), no contact and no remote extra
  but notifications (`remote.push`, off by default, 12.8); the header-trust keys are refused on
  every hub; its page listener is loopback in config and again in code. Every jail command refuses
  its directory.

### 12.7 Rooms, mentions and delivery

- **Membership** is the room's record; who may be in which room is in
  [§4.7](/security-model/worker-isolation/#47-rooms-who-may-message-whom). The local record file is
  the truth and the server holds a copy. The page cannot change a room set in `lever.yaml`. Who may
  message whom in a standing room is answered from config, so it holds while the server is down.
- **A contact in a room** must be on `remote.room_contacts`, checked at load, at the add and on
  every message. Its post is recorded as tier `contact` at the time of the post and verifies as a
  contact's. The post is never queued and never wakes: it reaches only a running agent
  whose session started fresh on the current skill, and each delivery counts against the contact's
  budget. Apart from posts, a contact may press **Wake** for a *suspended* worker that its `agents:`
  lists: never for a stopped worker, a spawned agent or the manager. See [contacts in
  rooms](/contacts-in-rooms/).
- **Fan-out and wake.** A post to a whole room never wakes an agent. A mention wakes only for an
  operator, or for the manager on a worker it may reach, and admission still decides. An agent has
  a budget of deliveries it causes and a small budget of whole-room posts, which also stops two
  agents answering each other for ever. The queue shares keep 32 of 80 places for operators and 16
  for the manager.
- **Interrupt.** `msg send --interrupt` cuts the recipient's running turn short. The broker
  honours it by the wake rule's sender check: from the operator, or from the manager to a worker
  it may reach. From a worker the flag is dropped and the message is sent without it; the queue
  checks the same rule again when it delivers.
- **The queues** check again just before the paste (§4.7), so a message never reaches a new agent that
  reuses a name, or a member removed meanwhile.
- **Mentions.** Only members of the room are ever chosen, by exact, lower-case, ASCII comparison
  with handles. Hidden characters are refused before parsing. A post that starts with an unknown
  name is refused: a person must confirm "send to the whole room", an agent must rewrite it. The
  answer lists only names the caller wrote, and a refusal lists handles the caller can already see.
  In a room with other instances a name of a member here other than the sender never names, and is
  never refused for, an agent of another instance: that instance chooses its agents' names. Words
  for a person or for everyone, such as `operator` and `all`, never name one either. Such an agent
  is reached by a plain name only when no other member has it, else as `@agent@instance`, by this
  instance's own name for the instance.
- **Handles.** A derived handle that collides is dropped; an explicit duplicate fails the load. The
  broker refuses to spawn an agent with a person's handle.
- **History.** An agent reads only rooms it is in, only messages newer than its own life and than
  its joining of the room. History is information: only a delivery into its session that verifies
  carries authority, and an agent cannot make another agent's ref verify.
- **Forged first lines and Lever's lines.** Verification is by ref from the sent ledger, to the
  recipient, once. Only the broker writes Lever's own lines, as their own kind, signed; the page
  styles by kind, never by text.
- **Delivery while someone types.** Both queues hold their sends while a web session holds the
  keyboard.
- **`msg send`** prefers a room with no person, and never uses a room with a contact.
- **Logins.** Every answer a contact gets, every tool answer and every line Lever writes names
  people by handle, never by login.

### 12.8 The web side

- **Identity is the front's header and nothing else.** Any process on an operator's device that can
  reach the address acts as that operator. That covers chat, the terminal, the buttons, room changes
  and starting agents. Nothing in Lever can tell a person from a process on their device.
- **Routes.** One function decides every route from the login's tier and denies by default; a
  table test lists every route. An empty user list refuses every request. A login removed from
  `lever.yaml` is refused on its next request, and its open streams and terminal sessions are cut.
  The broker checks the operator tier itself on every operator-only route, so a wrong row in the
  proxy cannot give a contact a keyboard, a button or a room. Every route that changes something
  is a same-origin `POST` or `DELETE` with a bounded body (a file upload and dictated audio included;
  a JSON body has 30 seconds to arrive), except the terminal's WebSocket, below. Each
  login's writes, and its reads of rooms and history, are bounded in number at once, and those reads
  in rate.
- **Requests from other sites.** An `Origin`, when sent, must be exactly `https://` and the host of
  `base_url`, and a `Sec-Fetch-Site` must be `same-origin` or `none`. The one exception lets a link
  open a page: a `GET` or `HEAD` with no `Origin`, one `Sec-Fetch-Mode: navigate` and one
  `Sec-Fetch-Dest: document`, for `/`, the chat page, a terminal page or a stable link only. Those
  pages change nothing on that request and may not be framed. Pages for a frame have their own rule,
  below. A request with neither header passes this check; the `Host` and login checks still cover
  it. An upload must also carry `X-Lever-Upload: 1`, and dictated audio or a request
  for speech `X-Lever-Voice: 1`. A page on another site cannot send such a header without a CORS
  preflight, which Lever never grants.
- **The `Host` check** stops DNS rebinding, where another site's name is pointed at the proxy. With
  `remote.trust_forwarded_host`, `X-Forwarded-Host` counts only when `Host` is an IP address,
  because a rebound page always sends a name there. Beside a name, repeated, or with several values,
  it is refused. Whatever reaches the listener without the front can forge it.
- **Headers.** Every answer, a refusal before any route included, carries a Content-Security-Policy,
  `nosniff`, `X-Frame-Options: DENY` (but for the pages that may be framed, below),
  `Referrer-Policy: no-referrer` and `Cross-Origin-Resource-Policy: same-origin`. `script-src` names
  each script file of the page, so an answer of the API or a downloaded file cannot be loaded as a
  script.
- **The live output** is for operators only: text from tmux without colour, cleaned of escape,
  control and format characters, capped, and written as text. One capture loop for each agent,
  caps for each login and for the instance.
- **The terminal: who types.** The broker drops every input from a session that does not hold the
  keyboard. One holder for each agent. Operators only, checked in the proxy and in the broker.
- **The terminal's WebSocket.** A WebSocket is not covered by the browser's cross-origin rules, and
  the identity is a header the front adds, so a browser needs no cookie to be "logged in". Before
  the upgrade the proxy requires exactly one `Origin` equal to the serve origin,
  `Sec-Fetch-Site: same-origin` when sent, and a ticket good once for 30 seconds for one login and
  agent, got by a same-origin `POST` and carried in `Sec-WebSocket-Protocol`, never in the URL.
- **The terminal's bytes on the host.** There is no PTY on the host, so the `ssh` client inside
  `limactl shell` reads no `~` escapes. The command is fixed; its only values are a container id
  found by label and two checked integers. podman's detach keys are off.
- **The terminal's output in the browser.** xterm.js runs with no addon; links do nothing; window
  reports stay off; titles and the bell are ignored. Its answers go only to the agent's own pane,
  are dropped in Watch, and never count as a key. Output over the cap closes the session.
- **The terminal library** is vendored, embedded, and pinned by SHA-256 with a test. It runs in a
  document of its own: the chat page's policy does not change, `script-src` names only its two
  scripts, and a test fails on any outside URL in a page asset.
- **Pages a hub may frame.** `remote.hub_origins` (off by default, at most 4 exact origins) lets
  those origins frame two documents, `/lever/embed/terminal/<agent>` and
  `/lever/embed/panel/<agent>`, for operators only ([how](/hub/)). Every other page keeps
  `frame-ancestors 'none'` and every other answer `X-Frame-Options: DENY`, but for the pages below.
  They load from another site only as a plain `GET` navigation into an `iframe`. A framing page can
  cover a frame and lead a click into it, so neither page can type or change anything. The
  terminal's session is watch only **on the server**: the proxy drops everything the browser sends
  on it, keys and requests for the keyboard alike. The frames take no message, query or fragment
  from the page around them, and that page cannot read them. So a hub that is taken over can show
  you a false picture beside the frame, but cannot read or type in your terminal through it. The
  audit log marks these sessions `watch-only`.
- **Typing from a hub's page.** `remote.hub_typing` (off by default; needs `hub_origins`; set on the
  instance, never by the hub) gives the framed terminal a ticket that may type. A hub that is taken
  over still cannot read the terminal or send a key, but **it could trick you into it**: cover the
  frame, put its button under your pointer, or move the focus there while you type. Three things
  make that harder, none makes it impossible: the first click after the focus arrives never takes
  the keyboard, the keyboard is given back when the focus leaves, and the page never takes it by
  itself. The audit log marks these sessions `hub-typing`.
- **The chat in another page.** `remote.chat_origins` (off by default, at most 4 exact origins; a
  hub may set it) lets those origins frame `/lever/embed/chat` and
  `/lever/embed/chat/<instance>/<agent>`, for operators only, checked as the terminal's frames are.
  They have no terminal of this instance's, no control of rooms or agents, no upload and no
  notifications. The page around them cannot read them. A third, `/lever/embed/unread`, tells the
  page around it by `postMessage`, to those origins alone, whether the login has an unread message:
  that fact, and when it changes, is all a listed page learns. In such a frame a tap can still mark
  a room read, and a link can move the whole window to a listed origin. A terminal of another
  instance shows there in place only when that instance's own `remote.hub_origins` lists every page
  around it. The outer page is then as trusted as the hub's for that terminal, typing with
  `remote.hub_typing` included.
- **Writing in that frame.** `remote.chat_writing` (off by default) shows the message box there. It
  is a choice of the page, not a limit on the login: a page that is taken over cannot send a
  message, but with writing on **it could trick you into it**, by covering the frame or moving the
  focus while you type.
- **The terminal beside a chat.** `/lever/own/terminal/<agent>` may be framed by this origin only
  (`frame-ancestors 'self'`), and is an operator's only. It may type, as the terminal page may: a
  script that ran on this origin could already open one. It is a document apart, so the chat page's
  policy gains one `frame-src` and nothing else.
- **Files in the chat** ([the feature](/remote-access/#files-in-the-chat), off by default) come from
  people, agents and other instances, and any of them may be hostile:
  - *What an agent sends* is opened through its own workspace, each directory checked and no link
    followed, and copied before it is hashed. A file that changes under the broker changes nothing
    in what it signs, and a path cannot lead outside the workspace.
  - *What an agent gets* is written only after the size and hash of a private copy matched, as a new
    0600 file in 0700 directories opened the same way. A name that is taken, a link the agent
    planted included, is never written through. The name in the delivered text is one that cannot
    close a line or a quote. The agent may change its copy afterwards: `message_verify` gives the
    signed SHA-256 from the host's record.
  - *Who may read one*: the login's own history must show the message now, so a cleared room, a
    message past a member's span and a room the login is not in give the same answer. An upload
    waits for one login in one room, and no other can name it.
  - *An HTML file* is served as a document only to an `iframe` of this origin (`Sec-Fetch-Site` and
    `Sec-Fetch-Dest`, which a page cannot set), under `sandbox allow-scripts` with no
    `allow-same-origin`: it has an origin of its own, so it has no part in the login, the API or the
    page around it. Its policy names no source but `data:` and inline, and takes no form and no
    `<base>`. A test pins that.
  - *What that leaves.* **A page with scripts can still send out what it holds.** Chromium ignores
    the policy's `webrtc 'block'`, so a script can send packets to any address through WebRTC. It
    can also navigate its own frame: the page's `frame-src` refuses the load (the next item), but
    the browser may look up the name and connect first. What can leave is what the file itself
    holds, what you type into it, and your address; it can read nothing here. It can also draw a
    false form in its box, so the page says who made it before it opens. An agent with internet
    access gains little by this. `files.scripts: false` takes the scripts away.
  - *An agent with closed egress* gets no preview at all, since any request the reader's browser
    makes for its file would be a way out. Its own broker signs that into the message, from the same
    record that closes its model calls, and one that cannot be read counts as closed. A reader's
    instance needs no knowledge of the agent. An instance that is taken over can leave the mark out,
    and an agent with internet access that passes the file on sends it without the mark: it could
    send the content out itself.
  - *A message this instance could not verify* has files to download and none to preview.
- **What a page frames.** `frame-src` names this instance's own terminals, its frames for HTML files
  and the pinned instances with `frames: true`. The frame is sandboxed: it cannot move or replace
  the page around it, and gets no device permission. A wide screen loads it when you open a chat
  with that agent, unless you hid the column; otherwise it loads when you ask. An instance you frame
  can draw what it likes in its own box, a false sign-in form included: sign in only in a tab of its
  own.
- **A front's path prefix.** With `X-Forwarded-Prefix: /s/lab` from the
  [front](/remote-access/#under-a-path-prefix), every source of the pages' policies that names
  `<host>/lever/` names `<host>/s/lab/lever/` instead, and nothing is wider; with no such header the
  policies are the same as without this feature. The header is no identity and gives no permission.
  Its value is one path of plain segments, so it cannot name another host or add to the policy;
  anything else is a `400`, and the value is never logged. A forged header can do little. A page on
  another site cannot set it on a navigation or a form, and its script's request with it needs a
  preflight, which Lever refuses. A person who sends it, through a front that passes it on, breaks
  only their own page: the browser blocks its files. A script on the same origin can send it and
  read the answer, but it can already call every route. Each prefix has its own `ETag`, with `Vary`,
  and the pages are `private, no-cache`, so such an answer is not reused for another prefix.
- **The terminal's audit** records open, take, release and close with counts. What was typed and
  what was shown are never recorded, and the proxy logs one line for the WebSocket, not one per
  frame.
- **Never type a secret into the web terminal.** The agent owns the tmux in its container and can
  draw a false prompt, as for `lever attach`.
- **The buttons.** Operators only, checked twice; same-origin writes; a limit for each agent and
  login; an audit line for each. Restart is suspend then resume and never stops. Stop asks first
  and says what ends. New conversation saves the old conversation first or refuses; it records the
  fresh start with the skill read before it, so the contact fence describes the true session. The
  manager has no Stop; its runs refuse when `lever.yaml` is not the config the broker runs, take
  its lifecycle lock, and go through the same host path as `lever start`. Nothing on the page runs
  `lever stop` or destroys an agent.
- **Notifications** (`remote.push`, on an instance or a hub). The process connects out to four push
  services only, on 443, at public addresses it resolves itself, with no proxy and no redirect, so a
  subscription cannot name an internal address; the check runs at subscribe and at every send. A
  push carries a room id, an agent's name or both, encrypted for the device, never text; the push
  services learn the timing. The key and the devices are 0600 in `push/`: who takes them can show a
  notification with a fixed title. A hostile instance's rooms push to a login 10 times a day before
  the login opens them, and a login gets at most 6 pushes a minute for messages and questions, so an
  instance whose rooms it opened can fill that but not hold another room's push back for good.
- **Chat hooks** (`chat.hooks`, off by default). A service of the operator's reads the messages of
  the rooms named for it, over a Unix socket that must be this user's or root's, in a directory
  nobody else can write to and outside the tree. It gets no credential. A room is matched by its id,
  or by name when it is this instance's own, so another owner cannot name a room into a hook; one
  with a contact needs `contacts: true`. With `all_rooms: true` it reads every room, those that a
  pinned instance makes included. The page is read as the login that asks, so a hook shows nobody a
  message. Its answer can only link words a message already has, to addresses under `links`, with a
  line of plain text; each note is checked on the host, the page takes only web addresses, and the
  title is never markup. These links skip the "leaves Lever" question, since the operator listed
  where they go. A message's text is still an agent's: the service must treat it as untrusted input.
- **Rooms from the page.** Each change (make, add, remove, rename, delete) is one new revision of
  the room's record, written to a 0600 host file by a new file and a rename before it is put on the
  server. Names are unique, and `lever.yaml` wins a name. A page room's id is random, and a deleted
  room's record keeps a cut, so its messages never come back. 64 page rooms, 64 members, 60 changes
  an hour per operator.
- **Starting an agent.** The body is decoded strictly and carries no grants and no creator. The
  template's limits, admission and 10 starts an hour bound it.

### 12.9 What is left

- **A bug in xterm.js's parser runs in an operator's origin.** The agent chooses every byte it
  parses. The policy (no outside script, Trusted Types) and the separate document are the only
  second layer. The version is pinned; watching for its security fixes is manual.
- **A contact in a room with the manager can put text in the manager's pane.** It is marked and
  verified as a contact's; whether the manager does what a contact asks depends on the skill and
  the model. An operator who cannot accept that keeps the manager out of rooms with contacts.
  Nothing enforces it.
- **A contact's words carried out of the room by an agent** lose their mark. The skills are the
  only control.
- **A flood shortens a room's history, down to an equal share.** A room keeps 4 to 8 MiB, shared
  between the instances that posted in it. A member that floods it, alone or with others, pushes out
  its own messages, and those of an instance only above an equal share (4 MiB divided by the
  instances with messages in the room). At 16 MiB an hour that takes minutes; removing the member
  stops it.
- **Stop from the page ends a conversation.** The confirm is the only guard.
- **A manager suspended from the page while the proxy is down** comes back only with `lever start` on
  the host.
- **A new conversation delivers what was queued for the old one**, up to the queue's cap.
- **The join and history bounds compare times set by this broker's clock.** A host clock stepped
  backwards can misplace a message against a join.
- **A central server can answer as an instance a reader does not pin.** Its messages are unverified:
  shown to people with a mark, never given to an agent. Pin every instance you share a room with.
- **A central server can withhold a change** for a reader for at most 72 hours, by serving the last
  record it saw. **A room whose owner is away 72 hours goes quiet** (stale) and comes back by itself
  with the owner's next record.
- **The retired cap removes history.** Past 256 retired rooms of an instance, the one retired
  longest ago is deleted with its messages, with an audit line and a doctor warning before.
- **Deleting a room deletes its messages** on the server, for good, and an operator's **Clear
  history** does the same for a room this instance owns.
- **The first-seen time of an own agent in another owner's room** is taken when the record listing it
  is first read, even while `join.agents` does not allow that agent; added to `join.agents` later, the
  agent reads back to that first listing (never before its span's start). A spawned agent never reads
  back past its own spawn.
- **The pinned operators' stake.** A pinned owner's operators are queued like local operators in
  `remote` rooms (opt-in per agent and login, wake off by default), and a forged login header on a hub
  speaks as each of them (12.6).
- **Retired public keys and pin history are kept**, so their messages stay readable as past;
  `--forget` removes them.
- **The chat server child without Landlock** (old kernels, macOS) is not confined, and a fault in it
  reaches what its user can reach, the instance key and the push key and devices (`push/`) included.
- **Identity is the front's header** (12.8). A hub's loopback listener is reachable by every local
  user and process of its host (12.6).
- **A central server's operator reads every room** and can stop all chat. **A copy of the state
  directory to the same path on another host** is not detected. **`lever attach` on the host types
  beside a web typist.**
- **A room id is an unkeyed hash of the room's key.** Anyone who sees the id of a room of two and
  can guess a login can confirm the guess offline. Logins are not secret from an operator; an agent
  that confirms one learns only who it already talks to.
- **A plain resume of a stopped worker on the host** (`lever worker resume`) starts a fresh session
  and records none. The page never takes that path.
- **Not tested:** OrbStack, a real phone, and a WebSocket through Tailscale serve. The web terminal
  is off on OrbStack.
