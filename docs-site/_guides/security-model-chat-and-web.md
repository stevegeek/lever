---
title: "The chat server and the web side"
nav_order: 5.65
parent: Security model
permalink: /security-model/chat-and-web/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 12. The chat server, rooms, and the web side

Agents are hostile. A contact may be hostile. A central chat server may be hostile. This section
says, for each surface added in 2.0, what the threat is and why it fails closed. The design is in
[the chat server](/chat-server/), [remote access](/remote-access/) and [contacts in
rooms](/contacts-in-rooms/).

### 12.1 The chat server and its transport

- **The local socket.** `.lever-state/chat.sock` is 0600 in the 0700 state directory, outside the
  tree, and no agent mount holds it. The server also checks the peer's user on every connection.
  A state directory inside the tree gets no chat server at all.
- **The local child.** It exits when its stdin closes, so it never outlives the broker, and the
  store's cross-process lock stays. While it is down, chat refuses.
- **The central listener.** TLS 1.3 only, with a certificate on both sides. The pin is checked on
  every connection, resumed ones too, and session tickets are off. There is a handshake timeout
  and a cap on unproved handshakes for each address, because the listener is reachable before any
  authentication. Without `requests: true` there is no anonymous route. With it, any key that
  completes the handshake reaches the request routes (`/v1/hello` and `/v1/connect`), which write
  its card to the registry as a request; every other route answers `403 pending` until the
  operator approves it.
- **The server's identity.** The instance checks the server's key against the card pinned by
  fingerprint in `lever.yaml`. Host names and certificate authorities play no part.
- **Central mode by accident.** `chat.server` defaults to `local`. Central needs a URL, a card and
  a fingerprint, or the load fails. The broker never falls back from one to the other.
- **Tenants on a central server.** The caller is the pinned pair of UUID and key, taken from the
  TLS handshake only. Two cards with one UUID or one key fail the server's load. A room id starts
  with its owner's UUID, and only the owner may touch it. A tenant's store is bound to the key it
  was first pinned with.
- **A hostile central server: forged, changed or planted messages.** The broker checks every
  message it reads, in local mode too: the ids, the room, the text, the kind, the tier, the
  recipients, and a signature by this instance's own key over all of them. Imported rows are signed
  too; no unsigned row is ever accepted. The room list's last message comes from checked messages.
  A failure drops the message and counts it.
- **A hostile central server: replay.** The read path never delivers. The broker delivers only what
  it posted itself, in the same call, except the shared rooms below. A delivery found pending after a restart is marked failed,
  never sent. Showing an old message again changes only the page.
- **Shared rooms (other instances' agents and people).** The one place a broker delivers a message it
  did not post. A shared room comes from one of three sources, all off by default: a room the
  instance's own `lever.yaml` marks `shared:`, a room a hub instance made on its page (on the hub,
  a page room of the hub's people), or a room of the hub that `chat.hub` lets an agent instance join.
  A message is delivered only if the pinned server's directory lists its sender instance as a member
  of that room, the sender is an agent the server allowed for that instance there or a person of it,
  the signature verifies with that member's key, the text, tier and import rules hold, the sender is
  under its budget (30 messages and 64 KiB a minute for an instance; the same again for each person
  this instance counts as its operator, on a window of its own), the message is no more than ten
  minutes old by its signed time and its id was not seen before, and it names an agent of this
  instance that both the local room and the server's list for this instance allow. It reaches only
  a running agent, is never queued and never wakes one, and arrives as information: its first line
  names the room, the sender and the first 16 hex digits of its instance's id, the second says it is
  not an instruction, and `message_verify` answers it from the broker's record as result `remote`
  (never `lever`), naming the instance and the sender. A compromised agent at another instance can
  send text its instance lets it post: the receiving agent treats it as information. Do not share a
  room with an instance you do not trust to that degree. Not prevented: a member that fills the
  room's store, or sends the allowed rate of persuasive text.
- **Who checks what in a shared room.**

  | Who | Checks |
  |---|---|
  | The chat server | the caller's pinned key (TLS); that it is a member of the room; that it signs as itself; that it names only agents the room lists; no tier, system message or import; the shapes and budgets of the room book |
  | The sending broker | its own rooms and members, its limits, and that a whole-room post names no more addressees than a message may hold |
  | The receiving broker | the directory's member and key, the signature, the sender, the rate, the age and repeats; the pin of the sender's instance (`chat.instances`); for a hub room the join rule; for a person, its own config's word on whether it is an operator, and the operator record |
  | The chat page | shows a message of another instance only after the same checks, and marks it "unverified" when its instance's key is not the pinned one |

- **A hostile central server: members and keys.** The server's operator is the trust root for who
  is in a room, and the server alone vouches for a member's key. It **can** list a member under an
  instance id that `chat.instances` does not pin, with a key of its own, and post as that member:
  in a configured room the message then reaches the agents as information, with its first line
  ending `(remote, key not pinned)`, and the page marks it "unverified". It **cannot** make an
  operator: a person counts as one only for the exact pair config lists, and only while the server
  gives that instance the key whose fingerprint config pins. It cannot join an agent instance to a
  hub room that does not pass the join rule. And it cannot forge a message of a member whose key is
  pinned.
- **Hub rooms: the join rule.** An agent instance joins a room of the hub only when the room's id is
  the pinned server's, the hub is a member with its pinned key, the only members are the hub and
  this instance, and the server lists one of the agents `chat.hub.agents` names; at most
  `chat.hub.max_rooms` (16, at most 48) in id order. The rule is checked again at every read of the
  directory (once a minute), so a room that gains a third member, or whose hub key changes, is left
  at once; a message of a hub whose key does not match is dropped. Each join and leave is audited.
  The rooms come from the directory, not from config, so they are not in the config hash. A joined
  room is read from the moment of the join. Its local name is derived from its id (`hub-` and 12
  hex digits): the server's name for it reaches pages only, as text, and never an agent, a first
  line, the sent ledger or the audit.
- **Hub rooms: the operator record.** A message counted as an operator's is written to a 0600 file in
  the state directory, once per message and before the first delivery, and kept for 20 minutes past
  its signed time. A server that serves it again, after a restart too, gets it dropped. A record
  that cannot be read or written, or that is full of ids inside their window, counts no message as
  an operator's: it fails to information, and doctor says why. Nothing is evicted inside the window.
- **Hub rooms are not private from the hub's operators.** On the hub a shared room holds the hub's
  operators only, and every operator of the hub reads every room. A contact is never in a shared
  room. What a person of the hub is to an agent instance is that instance's config: only a login
  `chat.hub.operators` lists counts as its operator.
- **The hub's listener and admin socket.** A hub reaches the server's admin socket through its broker,
  for the rooms its own book holds only, through a client with five calls (open, member, leave,
  delete, state) and none of the server's other admin calls; it checks that the socket answers as
  the pinned server first. That limit is in the broker's code only: the socket itself serves every
  admin route (approve, refuse, revoke, forget, any shared room, and reading every shared message)
  to any process of the hub's user that reaches it. Its chat page's identity is the front's header, and on a hub that header
  is worth more: whoever sets it is every pinned operator of the hub on every agent instance that
  lists the login. With `chat.server.admin_socket` set, config refuses `remote.allow_wildcard_bind`
  and `remote.trust_forwarded_host`, and doctor fails on any exposure warning. A second service on
  the hub's host that reaches the proxy's listener is every operator. The admin socket's path must
  lie outside the tree and every jail mount.
- **A hub with no jail** (`hub: {}`, [`lever hub serve`](/hub/)) is the same broker and page in
  one process with no backend, jail or admin listener, `/llm` proxy, tool supervisor, CA or broker
  key. Its config allows only `name`, `description`, `hub`, `chat` and `remote` (a structural
  check, so a key added later is refused too), no contact and no remote extra; its listener is
  loopback in config and again in code. Every jail command refuses its directory. The admin
  socket answers only the chat server's own user, so a hub with no jail that makes rooms runs as
  that user: the guide's unit hides the server's state from it with a mount namespace, which hides
  files, not the server's process. A hub under its own user makes no rooms.
- **Room shapes.** A room a hub makes holds at most 8 member instances of 8 agents each (enforced by
  the hub's broker and by the server, at the make and at every change), so a whole-room post names
  at most 56 agents of other instances; a post past the 64 addressees a message may hold is refused,
  never cut. The server's room book holds at most 256 member entries and 1,024 agent names, which
  keeps its directory answer under the client's 1 MiB cap; the client treats an answer past them as
  a breach. Deleting a room deletes its messages.
- **A hostile central server: silence, hiding, order, false states.** Not prevented. It can drop,
  delay, hide and reorder messages, stop all chat (the manager's messages to its workers included),
  and lie about delivery states, read marks and unread counts. Nothing in the broker decides
  anything by them. Doctor shows when it last answered.
- **A hostile central server: reading.** Not prevented: there is no end-to-end encryption. Its
  operator reads every room of the instance and the logins of the people who post, read or are
  addressed. `lever doctor` says so. An operator who cannot accept it stays local.
- **Store growth.** Message, body and room caps; hourly budgets for each sender in the broker; on a
  central server, post, byte, room and store quotas for each instance. A full store refuses the
  post and nothing is delivered.
- **What the client accepts.** The broker's client caps the bytes and messages of every response,
  closes on a breach and backs off.

### 12.2 Identity and ids

- **The private key** is 0600 in a 0700 directory outside the tree, read through the host-record
  checks. It is never an argument, an environment value or a log field.
- **A copied state directory.** The identity records the instance id it was made for; a mismatch
  turns chat off until the operator runs `lever identity new` or `keep`. **This catches a copy on
  the same machine only.** A copy to the same path on another host is not detected, and the two
  copies then sign as one instance. A central server lets an instance connect from one address at
  a time.
- **A card from another party** may carry anything in its name. Trust is the fingerprint the
  operator pinned, never the name. Parsing is strict: no control or hidden character, no unknown
  field, no loose base64, exact lengths. Card text is shown as text.
- **The card file on disk.** It may not be in the tree or behind a symbolic link, and the
  fingerprint is in `lever.yaml`, so a swapped file fails the load.
- **Rotation.** A rotated card is not trusted by itself: a central server pins it by hand. The old
  key is not kept anywhere, so nothing signed by it is shown or returned to an agent.
- **Ids.** One package builds and validates every id, with anchored expressions and fixed lengths.
  Store directories are hashes of ids. Every key lookup is by the pinned pair, never by UUID alone.
- **One key, several uses.** Each signed byte string starts with its own line (`lever-card-v1`,
  `lever-msg-v1`, `lever-import-v1`), and TLS 1.3 signs its own prefixed transcript.

### 12.3 Rooms, mentions and delivery

- **Membership** has four inputs: `lever.yaml`, the broker's registry of spawned agents, the room
  book, and the hub rooms this instance joined by the join rule above (with `chat.hub` only). The book is a host file only the broker writes, and only operator-only routes change
  it. No agent tool takes a member, and the page cannot change a room set in `lever.yaml`.
- **People in rooms.** A person is in a configured room only if `people:` lists the login. An
  operator may read every room and posts only where it is a member.
- **A contact in a room** must be on `remote.room_contacts`, checked at load, at the add and on
  every message. Its post is recorded as tier `contact` at the time of the post and verifies as a
  contact's. It is never queued and never wakes: it reaches only a running agent whose session
  started fresh on the current skill. Each delivery counts against its budget. See [contacts in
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
- **The queues** check again just before the paste: the sender and the recipient are still members
  of the room, and the recipient is the same agent (its record and its certificate cutoff), so a
  message never reaches a new agent that reuses a name, or a member removed meanwhile.
- **Mentions.** Only members of the room are ever chosen, by exact, lower-case, ASCII comparison
  with handles. Hidden characters are refused before parsing. A post that starts with an unknown
  name is refused: a person must confirm "send to the whole room", an agent must rewrite it. The
  answer lists only names the caller wrote, and a refusal lists handles the caller can already
  see.
- **Handles.** A derived handle that collides is dropped; an explicit duplicate fails the load. The
  broker refuses to spawn an agent with a person's handle.
- **History.** An agent reads only rooms it is in, only messages newer than its own life and than
  its joining of the room, and never an imported row. History is information: only a delivery into
  its session that verifies carries authority, and an agent cannot make another agent's ref verify.
- **Forged first lines and Lever's lines.** Verification is by ref from the sent ledger, to the
  recipient, once. Only the broker writes Lever's own lines, as their own kind, signed; the page
  styles by kind, never by text.
- **Delivery while someone types.** Both queues hold their sends while a web session holds the
  keyboard.
- **`msg send` in a shared room** prefers a room with no person, and never uses a room with a
  contact.
- **Logins.** Every answer a contact gets, every tool answer and every line Lever writes names
  people by handle, never by login.

### 12.4 The web side

- **Identity is the front's header and nothing else.** Any process on an operator's device that
  can reach the address acts as that operator. That was true of chat before; the terminal, the
  buttons, room changes and starting agents raise what it is worth. Nothing in Lever can tell a
  person from a process on their device.
- **Routes.** One function decides every route from the login's tier and denies by default; a
  table test lists every route. An empty user list refuses every request. A login removed from
  `lever.yaml` is refused on its next request, and its open streams and terminal sessions are cut.
  The broker checks the operator tier itself on every operator-only route, so a wrong row in the
  proxy cannot give a contact a keyboard, a button or a room. Every route that changes something
  is a same-origin `POST` or `DELETE` with a bounded JSON body.
- **No forwarding.** The proxy answers every request itself and has no forwarding code.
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
  document of its own: the chat page's policy does not change, `script-src` is never widened, and
  a test fails on any outside URL in a page asset.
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
  its lifecycle lock, and go through the same host path as `lever up`. Nothing on the page runs
  `lever stop` or destroys an agent.
- **Rooms from the page.** The book is a 0600 host file written as a new file and a rename. Every
  member is checked again on every message and pruned at every start. Names are unique, and
  `lever.yaml` wins a name. A page room's id comes from a random key, so a deleted room never comes
  back. 64 page rooms, 64 members, 60 changes an hour.
- **Starting an agent.** The body is decoded strictly and carries no grants and no creator. The
  template's limits, admission and 10 starts an hour bound it.

### 12.5 Imported history

- **Rows from a 1.x upgrade** (written by `lever-upgrade-1x`, see the
  [upgrade guide](/upgrade-from-1x/)) are signed as imports: they never verify as a delivery,
  never reach a pane or a tool, and never count as unread.

### 12.6 What is left

- **A bug in xterm.js's parser runs in an operator's origin.** The agent chooses every byte it
  parses. The policy (no outside script, Trusted Types) and the separate document are the only
  second layer. The version is pinned; watching for its security fixes is manual.
- **Identity is the front's header** (above).
- **A contact in a room with the manager can put text in the manager's pane.** It is marked and
  verified as a contact's; whether the manager does what a contact asks depends on the skill and
  the model. An operator who cannot accept that keeps the manager out of rooms with contacts.
  Nothing enforces it.
- **A contact's words carried out of the room by an agent** lose their mark. The skills are the
  only control.
- **A room's history can be pushed out by volume.** A room keeps its newest 4 to 8 MiB; the hourly
  limits slow a flood, removing the member stops it.
- **Stop from the page ends a conversation.** The confirm is the only guard.
- **A manager suspended from the page while the proxy is down** comes back only with `lever up` on
  the host.
- **A new conversation delivers what was queued for the old one**, up to the queue's cap.
- **The join and history bounds compare times set by this broker's clock.** A host clock stepped
  backwards can misplace a message against a join.
- **A central server can answer as an instance `chat.instances` does not pin**, and its messages
  then reach a configured shared room's agents as information, marked. Pin every instance you share
  a room with.
- **A forged login header on a hub.** Any process that can send the login header to the hub's
  loopback proxy speaks as operator to every agent in every instance's `join.agents`; its messages
  are queued, appear in `chat_history`, and wake the agent where `wake` is on. **A compromised hub**
  speaks for every login the agent instances list in that pin's `join.operators`.
- **A hub's loopback listener is reachable by every local user and process** of its host, and
  whoever reaches it is any login. The [guide's nftables rule](/hub/#only-the-front-reaches-the-port)
  limits it to the front's user; a listener on a Unix socket is not built. Neither the guide's
  systemd unit nor that rule is run by lever's tests.
- **Every login of a hub is an operator** that may make and delete its rooms on the server and read
  every one of them; there is no narrower tier on a hub.
- **Showing another instance's pages inside a hub's page, and a hub that runs the chat server
  itself** are not built.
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
