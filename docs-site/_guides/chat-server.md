---
title: "The chat system"
nav_order: 5.81
permalink: /chat-server/
---
# The chat system

Every message between parties of an instance is a post in a room: web chat, an agent's `chat_send`,
and `lever-manager msg send` from one agent to another. Lever has one chat system:

- **Every chat is a room.** A 1:1 chat of an agent and a person, a manager and its worker, a room
  configured in `lever.yaml`, a room made on the chat page and a room with agents of other instances
  differ only in their members.
- **Every room has a record**, signed by its **owner**: the instance whose id starts the room's id.
  The record lists the member instances and, under each, its keys, agents and logins, each with the
  time span of its membership.
- **Every room is kept on a chat server**, which stores the records and the messages. A server is
  **local** (a child process of the broker, on a Unix socket; the default) or **central** (the same
  child, run by a [hub](/hub/), with one TCP listener, for several instances).
- **Each reader decides for itself** which messages it trusts. The server checks who may write, and
  every broker checks every record and every message it reads again, against its own keys and pins.

The broker is the server's only client on an instance. Agents and the chat page never talk to the
server: they go through the broker, which decides who may post and read, signs each message and
delivers it.

## Rooms and their records

### Which rooms an instance has

The rooms an instance wants come from its config and its registry of spawned agents. They are
called **standing rooms**, and their ids are derived from a slot name, so the same config always
gives the same ids:

| Room | Members | From |
|---|---|---|
| direct | an agent and one person (an operator, or a contact of that agent) | every agent and every login that may reach it |
| agents | the manager and a worker it may reach | every worker |
| named | the agents and `people:` of a `rooms[]` entry | `lever.yaml` |
| remote | one agent of this instance and the operators of another instance that may talk to it | [`chat.instances[].join`](#operators-of-another-instance) |

Besides them, an operator makes rooms on the chat page ([rooms made on the
page](/remote-access/#rooms-made-on-the-page)), with agents and people of this instance and, on a
central server, agents of other instances ([below](#rooms-with-other-instances)). Agents never make
rooms.

**A record is written when it is needed.** A standing room's record is written just before its first
post that is not a lifecycle line; a line such as "worker started" is written only where a record
exists, and a read mark in a room with no record writes nothing. A `remote` room's record is written
when config wants it. A room made on the page is written when it is made. The record is on disk
first (`.lever-state/chat-records/own/`, 0600), then on the server: **the local file is the truth**
and the server holds a copy. At every start and after each reconnect the broker writes again every
record the server lacks or holds at a lower revision.

**Questions about standing rooms are answered from config**, not from the server: who may message
whom, who is in a room, which room two parties share. They hold while the server is down.

The server refuses to read, post or mark in a room that has no record.

### Retired, deleted and reopened rooms

- **Retired.** A standing room config no longer wants (a `rooms[]` entry removed, a worker
  destroyed, a login removed) is retired: its agents' and contacts' spans are closed, and the
  operators can still read it. A retired room with no message becomes a deleted room at once. An
  agent or a person taken out of a room config still wants only has its span closed: the room stays.
- **At most 256 retired rooms.** Past that, the room retired longest ago is deleted, with an audit
  line: **its history is then gone**. `lever doctor`'s `chat rooms` row shows the live and retired
  counts and warns at 80 percent.
- **Deleted.** Deleting a room (on the page, or by the cap above) writes a **tombstone** record. The
  server then drops the room's messages for good: they are not kept anywhere.
- **Reopened.** When config wants a retired or deleted room again, its record is opened again with
  new spans. Every record carries a signed **cut** time, and no message from before it is shown to
  anyone, so no old message of a deleted room ever comes back.
- **Joining again.** A party added again to a room gets a new span, and reads from its new start.

### Which messages a reader trusts

The record says which key signed in which span, but it is never a reader's reason to trust a key.
A reader trusts its own key (and its own retired keys) and the keys its config pins for other
instances (and the keys it pinned before, kept in its [pin history](#pin-history)). Every message
falls in one of these classes, decided by each reader:

| The sender's key, as the record places it | Class | People see it | Agents |
|---|---|---|---|
| this instance's own key, in an open span | **current** | yes | delivered and in `chat_history`, by the room's rules |
| another instance's key that this reader pins now, in an open span, in a record not older than 72 hours | **current** | yes | as an operator's word or as information ([below](#operators-of-another-instance)) |
| an own retired key; a key of another instance this reader pinned before but not now; any closed span of a trusted key | **past** | yes, in history | **never**: not delivered, not in `chat_history`, not counted unread |
| a key of another instance this reader never pinned | **unverified** | yes, marked as from a sender not pinned here, named by its instance's id digits | never; no unread count, no push, no mention |
| an own key marked forgotten; a bad signature; no span; a time before the room's cut | dropped, counted | no | never |

`lever doctor`'s `chat messages` row counts each class.

**A system line** (a lifecycle line such as "worker started") is valid only from the room's owner,
and only in a room with no other member instance. A room with other instances has no system lines.

**Imported 1.x history** ([upgrading from 1.x](/upgrade-from-1x/)) is class past: shown on the page
with the imported mark, never to an agent.

## Local

```yaml
chat:
  server: local        # the default; the block can be left out
```

The broker starts the chat server as its own child, `lever broker chat --instance <uuid>` (a hidden
command for lever's own use), before it binds its own listeners, and restarts it with a backoff of
1 s doubling to 30 s. The child exits when the broker does: it watches its standard input. `lever
stop` stops both.

- **The socket** is `.lever-state/chat.sock`, mode 0600, in the 0700 state directory, outside the
  tree and every agent mount. The broker binds it and hands it to the child, so a restart of the
  child keeps the address. The server reads the user of each peer and refuses any user but its own.
  A socket path over 103 bytes cannot be bound: then there is no chat.
- **TLS on the socket.** The broker makes a new server key at each start of the child and hands it
  over through a pipe that is read once; nothing secret is in an argument or the environment. The
  broker and the child then speak TLS 1.3 with pinned keys over the socket, both ways, so a process
  of the same user that holds the socket without the key completes no handshake.
- **The store** is `.lever-state/chat/store/`: one directory per room, named by a hash of the room's
  id, with the room's log and one rotation. Each room keeps 4 to 8 MiB; what goes first is below,
  under [what a room keeps](#what-a-room-keeps). Directories are
  0700 and files 0600. `.lever-state/chat/format` says which format the store has, `chat/chat.log` is
  the child's log, and `chat/child.json` is its last state, which `lever doctor` reads. Back them up
  with the state directory, together with `.lever-state/chat-records/`.
- **While the child is down** every chat route answers 503, nothing is posted and nothing is
  delivered, the manager's messages to its workers included.

There is no chat at all, and `msg send` between agents is refused ("chat is unavailable"), when:

- the state directory is inside the tree;
- the socket path is too long;
- the state directory was moved or copied ([below](#a-moved-or-copied-state-directory));
- the state directory holds chat state of an earlier pre-release
  ([below](#upgrading-from-an-earlier-pre-release)).

The broker log says why in a line that starts `no chat:`, and `lever doctor`'s `chat` row fails. A
child in mode `require` whose sandbox fails to apply or fails its self-test
([below](#the-sandbox-of-the-chat-server-child)) exits at each start instead: chat answers 503 as while the child is down, and `lever doctor`'s `chat
server child` row says why.

### The sandbox of the chat server child

The child holds the server's key, its store and two or three descriptors, and nothing else: it gets
no identity file, no lock and no path outside its store, and of the environment only the Go
runtime's limits (`GOGC`, `GOMEMLIMIT`, `GOMAXPROCS`) and the time zone (`TZ`), where they are set. It
then confines itself, on Linux:

- **no new privileges, and not dumpable** (the broker and `lever hub serve` are not dumpable either);
- **Landlock**: files read and written in the store only (the metadata of any path, such as whether
  it exists, its size, mode and times, stays readable); with Landlock ABI 4 or later, every TCP bind
  and connect denied; with ABI 6 or later, no signal to a process outside the sandbox and no abstract
  Unix socket;
- **a seccomp filter**, on amd64 and arm64: no new socket, bind, connect or send call, no
  `io_uring`, no keyring, no process creation, no program run, no other process reached.

A self-test at each start checks each layer in force: with Landlock, opening paths outside the store,
the identity file among them, must fail; with the filter, a TCP bind must fail; with either, a TCP
connect must fail. The child refuses to serve when a layer it applied lets one through. **Mode
`require`** (the child serves only with a Landlock domain) is used where this lever and kernel give
Landlock; elsewhere the child runs in **mode `best`**: it applies what there is and serves either
way. `lever doctor`'s `chat sandbox` row shows what holds, for example `landlock 6: the store only,
no TCP bind or connect, no new sockets or processes, signals scoped (mode require)`, and warns when
there is no sandbox.

What the sandbox does not cover:

- **Landlock needs kernel support** (5.13 or later, enabled in the `lsm=` boot list) and either a
  release build of lever (or one built with `CGO_ENABLED=0`, as `make install` does) or a kernel
  whose Landlock is ABI 8 or later. The network rule needs ABI 4; without it the seccomp filter still
  stops new sockets.
- **The seccomp filter exists on amd64 and arm64 only.** On another architecture the child has
  Landlock alone, and its listeners are bound again at each start.
- **macOS has no sandbox.** The child runs with none, and says so at each start and in doctor.
- **Without Landlock, a fault in the child can reach the instance key** through the identity file, or
  through the broker, which runs as the same user. On Linux with `kernel.yama.ptrace_scope` 0, not
  being dumpable is what stands in the way of the second.

## The instance's identity

Each instance has a UUID and an Ed25519 key, made by the broker at its first start, in
`.lever-state/identity/identity.json` (0600, in a 0700 directory, outside the tree). The UUID starts
every message id, room id and agent id on the chat server. The key signs every message and every
room record the broker writes, and makes the TLS certificate for a central server. The private key
is never an argument, an environment value or a log field. Only the broker holds it: no agent, and
not the chat server.

**The broker checks every record and every message it reads from the server**, local mode included:
the record's signature, shape, spans and revision; the message's ids, room, text, kind, recipients,
time, and its signature by a key it trusts in a span that holds the message's time. A message that
fails is dropped and counted. So a server, or anything that changes its files, cannot forge or
change a message, add a member to a room of this instance, or cause a delivery.

### The identity card

```sh
lever identity show                 # the card and its fingerprint
lever identity card > home-lab.card.json
lever identity check other.card.json   # a card's fingerprint, changing nothing
```

A card is a small signed JSON file: `kind` (`instance`, or `server` for a hub's chat server), the
UUID, `name` (the top-level `name:` of `lever.yaml`), `description` (the top-level `description:`),
the public key and a signature by that key. It holds no secret and can be sent by any channel. The
signature proves only that the card is whole and that its maker held the key. Its name and
description are text the other side wrote. Trust is the **fingerprint**, eight groups of four hex
digits, which the operators compare by another channel.

### Rotation

`lever identity rotate` makes a new key; the UUID stays. **The old private key is not kept.** Its
public key is written to `.lever-state/identity/retired.json` (0600), with its first use and the
rotation time, and at the next start the broker closes the old key's span in every record this
instance owns and signs them again. The messages the old key signed stay readable on the page as
past messages, and **no agent ever reads them**.

- **`lever identity rotate --forget`** is for a leaked key: the old key is recorded as forgotten,
  and every message it signed is dropped from this instance's page too. An instance that pinned the
  old key still shows those messages as past (never to an agent), and as unverified once its operator
  runs `lever identity pins --forget`. Choose it at the rotation: a key already retired cannot be
  marked later.
- **Other instances that pin this one** must pin the new fingerprint (or card). Until they do, they
  still trust the old key as this instance's current one, and refuse the records signed by the new
  one.
- **A hub that serves this instance** must pin the new card in `chat.serve.instances`. The
  instance's own store on that server is bound to the old key: the server refuses to start until the
  hub's operator moves that store away, and its error names the two paths to move. The instance's
  store on that server then starts empty.
- **In rooms other instances own**, the server admits an open member only under the key that
  member's entry in the record lists. While the record still lists the old key, the record, history, posts and
  marks answer not found (404) for the instance, and the room list and the summary leave the room
  out, until the owner signs a record that lists the new key. A known limit: in a room
  where the instance's span is closed, the server still serves it the read-only past view, whatever
  its key.
- **A hub's chat server key** is rotated with `lever identity rotate --server`; every instance it
  serves must then pin the new server card (`lever identity card --server`).

`rotate`, `new` and `keep` take the identity's lock, which the broker holds for its whole life, so
they refuse with "a broker is running: run `lever stop` first". Run them with the instance stopped,
then `lever up`. A rotation that stopped midway leaves the current key listed in `retired.json`:
`lever doctor`'s `chat keys` row says so, and running it again finishes it.

### Pin history

`.lever-state/identity/pins.json` (0600) keeps every key this instance's config ever pinned for
another instance, with since when and until when it was the pin: at most 4 keys per instance, the
current pin included, the oldest out. A message signed by an old pin's key is class past: shown, never for an agent.

```sh
lever identity pins                        # the history
lever identity pins --forget <instance>    # remove that instance's old keys
```

After `--forget`, the messages of those keys are still shown on the page, marked as from a sender
not pinned here (unverified): no agent reads them, and they neither push nor count as unread. The
current pin stays, since config pins it. Run it with the broker stopped.

### A moved or copied state directory

The identity records the instance id of the state directory it was made in. When the two differ,
the broker turns chat off: "This state directory was moved or copied. Chat and agent messages are
off. Run `lever identity keep` if you moved it, or `lever identity new` if it is a copy."

- `lever identity keep` binds the identity to this directory (a move or a restore).
- `lever identity new` makes a new UUID and key (a copy). Its rooms are new rooms: history of the
  old identity is not shown.

This catches a copy to another path on the same machine. **It does not catch a copy to the same
path on another host**: two copies then sign as one instance.

### Records after a restore

A state directory restored from a backup, or rolled back, may hold older records than the chat
server. The broker never takes the server's word for this instance's own rooms: a room whose record
on the server is newer than the local one, or that the server holds with no local record, refuses
posts, and `lever doctor`'s `chat rooms` row fails and names it. With the broker stopped:

```sh
lever identity records                         # what differs, and what each choice does
lever identity records --room <id> --accept-server
lever identity records --all --keep-local      # asks for confirmation; --yes answers it
```

- **`--diff`** (the default) prints, for each room, both revisions, the instances, agents and logins
  that taking the server's record would add or remove, and what each choice does.
- **A choice names its rooms**: `--room <id>` (repeatable) or `--all`. `--all` asks for confirmation;
  `--yes` answers it, and without a terminal it is required. A plan is printed before anything is
  written.
- **`--accept-server`** takes the server's record as the local one, only one that verifies as this
  instance's own at or above the local revision (a lower revision, or the same revision with other
  content, is refused). A live room the server holds with no local record also needs `--force`: it
  may be a room deleted here more than 30 days ago, and taking it brings the room and its messages
  back.
- **`--keep-local`** signs the local record again above the server's revision, but only above a
  revision this instance signed (its key, or a retired key not forgotten). A room the server lists
  with a record that does not verify as this instance's own is left as it is. A live room the server
  holds with no local record is deleted (a tombstone, cut now) only with `--force`, at most 16 in one
  run and none once 64 were signed in 24 hours.

The broker puts the local records on the server at its next start.

## Central

A central server keeps the chat of several instances, so their rooms can hold agents and people of
more than one instance. **A [hub](/hub/) runs it**: a `lever.yaml` with `hub: {}` and `chat.serve`,
started by `lever hub serve`, which runs the same chat server child as the broker does, with the
same sandbox, and gives it one TCP listener besides its socket.

### On the hub

```yaml
name: relay
hub: {}
chat:
  serve:
    listen: 100.64.0.5:7443              # one literal address of this host and a port
    instances:
      - instance: "<an agent instance's id>"
        card: cards/lab.card.json        # lever identity card, on that instance
        fingerprint: "<its fingerprint, from its operator by another channel>"
        name: lab                        # the hub's own label for it
        quota: { posts: 2000 }           # optional; see below
remote:
  enabled: true
  base_url: https://relay.example.com
  allowed_users: [you@example.com]
```

- **`chat.serve` needs `hub:`**: "config: chat.serve needs hub: (an instance with agents never
  listens for chat)". An instance with agents never has a chat listener.
- **`chat.serve.listen`** is one literal IP address of the host and a port. An unspecified address in
  any form (`0.0.0.0`, `::`, `::ffff:0.0.0.0`, an empty host) or a host name is refused ("config:
  chat.serve.listen ...: name one address of this host"), and so is the hub page's own address.
  Listen on the address the served instances reach the hub by, such as a tailnet or LAN address: a
  loopback address is reachable by every agent container on the same host, and doctor warns of it.
- **`chat.serve.instances`** are the hub's pins, and the only way in: at least 1 and at most 64
  entries (an empty list fails the load), each with the
  instance's card file and the fingerprint its operator sent by another channel. A key no entry pins
  fails the TLS handshake before any HTTP byte; the server keeps the last 16 refused fingerprints with
  their counts. There are no connection requests and no approval step. On such a hub `chat.instances`
  is refused: `chat.serve.instances` are its pins.
- **The server's key** is stable, in `.lever-state/identity/server/` (0600), separate from the hub's
  own identity key. `lever identity show --server` prints the server card and its fingerprint, which
  every served instance pins; `lever identity card --server` writes the card alone.
- **Quotas**, per instance: `posts` (2,000 an hour), `bytes_mib` (16 MiB an hour), `store_mib`
  (a 256 MiB store) and `rooms` (512). A value of 0, or one left out, is the default. Posts and
  bytes are charged to the poster. Past the posts or bytes the server answers 429; a store at its
  bytes refuses new posts (507) until rooms are deleted. `rooms` bounds the instance's own rooms
  that are not deleted (live and retired; deleted ones do not count): a record that would add one
  more is refused (507 `full`, "the instance's quota of N rooms is used"), while a new revision of
  a room it has is accepted, and deleting a room frees a place. Retired rooms count, so the default
  equals the cap of 512 below: a broker keeps up to 256 retired rooms on top of its live ones.
  The hub's own rooms on its own server have no quota, and a local server has none.
  A room is kept in its owner's store; another instance's messages there are bounded to 32 MiB per
  poster instance and 128 MiB for all of them together (with a smaller `store_mib`, an eighth and a
  half of that store), so an owner always keeps half of its store
  for its own posts ("quota: your share of this owner's store is full"). An owner keeps at most 512
  live and retired rooms and 1,024 deleted ones (each removed 30 days after its deletion), and writes
  at most 600 records an hour. Reads in other owners' rooms are bounded to 3,000 a minute per
  instance.
- **Quotas of files**, apart from those of messages ([files](#files-on-the-server)):
  `files_store_mib` (2,048: the files in the instance's rooms, whoever sent them) and
  `files_bytes_mib` (1,024 an hour: the files the instance sends, in anyone's rooms).

The hub itself is an instance too: its operators make rooms on its page with agents of the instances
it serves, and its broker is a client of its own server over the socket.

### What a room keeps

When a room's log passes 4 MiB, the server keeps at most 4 MiB of the room's messages and drops the
rest. The space is shared between the instances that posted in the room, the owner included:

- An instance that holds no more than an equal share keeps every message. The rest is taken from the
  instances that hold more, their oldest messages first. All agents and people of one instance have
  one share.
- So a member that floods a room pushes out its own messages, not another's below that share. At the
  default of 16 MiB an hour it can fill a room in minutes, and from then on it only replaces its own.
- The equal share is 4 MiB divided by the number of instances with messages in the room: 2 MiB with
  two, 256 KiB with sixteen. An instance that holds more than the equal share can be pushed down to
  it, by one member or by several together, within those minutes.
- Read marks and delivery states push out no message.

A room only one instance posts in keeps its newest messages. The room's owner can still remove
messages of anyone: it can raise the room's cut or delete the room.

A central server keeps the rooms in use in memory, at most 32 MiB of them for all instances
together; other rooms are read from disk when asked for. Past the bound, the instance whose rooms
take the most loses its least recently used one. The process sets a Go memory limit of 48 MiB, to stay
under 64 MiB while it reads full rooms; `GOMEMLIMIT` in the hub's environment sets another.

### Files on the server

A message can name up to 8 files: each one's name, size and SHA-256, all covered by the message's
signature. The bytes are kept by the chat server, local or central, in the store of the room's owner
and apart from the room's log (`files/<room>/<instance>.<sha256>` in that store). An instance puts the
bytes in the room first and then posts the message that names them.

- **Who may put a file**: an instance that may post in the room, checked when the bytes start and
  again when they end. The server keeps the bytes only when they have the size and the SHA-256 they
  were announced with. A message that names a file its instance has not put in that room is refused
  (409 `no-file`).
- **Who may fetch one**: an instance that may read a message that names it, by the same rule as the
  history. Every other request gets the same 404, so nobody learns from an answer whether a room, a
  message or a file exists. An instance that left a room can still fetch the files of the messages it
  can still read.
- **How long**: 30 days after the message; then the answer is 410 `gone`. A file sent again in a later
  message is kept for that message's 30 days. A file no message names goes an hour after it was put.
  When a message goes (the room is cleared or deleted, or its log is full), so do the files only it
  named.
- **How large**: a file is at most 100 MiB. The files in one owner's rooms take at most
  `files_store_mib` (2 GiB). Other instances hold at most an eighth of that each, and half of it all
  together. Each instance puts at most `files_bytes_mib` (1 GiB) an hour. A file counts as at least
  64 KiB in each of these. Past the hour's bytes the server answers 429 `quota`; past a store's bound
  507 `full`. A local server, and a hub's own rooms, have the 2 GiB bound and no hourly one.
- **Files never push out messages**: they do not count against `store_mib` or `bytes_mib`. The server
  takes no file that would leave less than 1 GiB free on its disk (507 `full`).
- **At once**: an instance has at most 4 file transfers under way (429 `busy` past that), and each must
  end within a minute and the time its bytes take at 128 KiB a second.

A reader checks the size and the SHA-256 of what it fetches against the signed message, so a server
cannot give it other bytes. The server can read every file, as it can every message.

### On an instance that uses it

```yaml
chat:
  server:
    url: https://relay.example.com:7443      # https://host[:port], no path
    card: pins/relay.card.json               # the hub's server card: lever identity card --server
    fingerprint: "9b07 1c2e 4d5f 6a7b 8c9d 0e1f 2a3b 4c5d"
```

At load, config reads the card (it may not be in the tree, and the file itself may not be a
symbolic link),
checks its signature, requires `kind: server`, and requires its fingerprint to equal the one in
`lever.yaml`: the fingerprint in the config is the pin. The broker refuses chat when the pinned card
carries this instance's own UUID or key, and `lever doctor`'s `chat server` row names it. Such an
instance runs no chat server child of its own.

**The transport.** TLS 1.3 only, with a self-signed certificate on both sides made from each side's
key. The server accepts a client only if its key is pinned; the instance accepts the server only if
its key is the pinned server card's. There is no certificate authority and no trust in host names.
The handshake must finish in 10 s, and each address (an IPv4 address or an IPv6 /64) may hold at most
8 handshakes that have not proved a key yet. Every call carries the protocol version; a server and a
client of another version refuse each other on every call with "chat: this server speaks protocol 3
and the caller N: run the chat server on a hub of this version, and upgrade every instance of that
hub together".

**The broker never falls back.** While the central server cannot be reached, nothing is posted or
delivered, and the broker tries again with a backoff of 1 s to 30 s. It never uses a local server
instead.

### What a central server's operator can see and do

The hub that runs the server, its host and anyone with its server key:

- **Read** every message and every file of every room of every instance it serves, and the logins of the people who
  post, read or are addressed. There is no end-to-end encryption.
- **Drop, delay or reorder** messages, withhold files, and **stop all chat** for an instance, the manager's messages
  to its workers included. Chat fails closed.
- **Withhold a change**: keep serving the last record a reader saw. A removal can be delayed this way
  for that reader for at most 72 hours, since an owner signs its rooms with other instances again
  every 24 hours
  and a reader refuses an older record.
- **Lie about delivery states, read marks and unread counts**, which are the server's own records and
  carry no signature. Nothing in a broker decides a delivery, a permission or a wake by them.
- **Learn** when an instance is online.

It **cannot** forge or change a message, or a file it names, of an instance a reader pins, add a member to a room or change
a key in a record, serve two records at one revision, bring back a deleted room, or cause a delivery.
It **can** answer in the name of an instance a reader does not pin: such messages are unverified,
shown to people with a mark and never given to an agent.

`lever doctor`'s `chat server` row says this for a central server, with its host and fingerprint.
Keep the server's address out of every agent's egress.

## Rooms with other instances

On a central server a room may hold agents and people of several instances. Nothing is shared by
default: each instance decides, in its own config, which other instances it trusts and in which way.

### Pinning other instances

```yaml
chat:
  server: { url: "https://relay.example.com:7443", card: pins/relay.card.json, fingerprint: "..." }
  instances:
    - instance: "<the other instance's id: lever identity show, on it>"
      fingerprint: "<its fingerprint, from its operator by another channel>"
      card: pins/peer.card.json      # optional: the key at once
      name: peer                     # optional: this instance's label for it
```

A pin is an id and a fingerprint. **A pin by fingerprint alone** learns the key from that instance's
own entry in a record it owns that lists this instance, on a full fingerprint match. Until then its
records do not verify, no `remote` room with it is written, and `lever doctor`'s `chat` row says "its
key is not known yet". Give the pin a `card:` to avoid the wait, or have that instance make a room
with this one. After the other instance rotates its key, update the fingerprint (or the card) here:
at the next start the new key is learnt the same way, and the `remote` rooms are signed again with it.

At most 64 pins, each id once. Two pins whose ids share their first 16 hex digits are refused, since
they would share a name in rooms. A `name` of exactly 16 hex digits is refused, since it would read as an
id's digits. `name` is shown on pages in place of the id's digits; it is never
text another instance wrote. On a hub that serves chat, its pins are `chat.serve.instances` instead.

### Making a room with other instances

Any instance on a central server may own a room with other instances. Its operators make it on its
chat page (**New room**), and may add the agents that the instances it pins offer it.
Each connected instance tells the instances it pins, through the server and every 15 seconds, which of
its agents its `join` for that one admits: their names, labels, states, and which of that one's rooms
they are in. It says nothing of its other agents, and the server gives an offer only to the instance it
is made to. The owner signs the record, so the room is the owner's: add, remove, rename and
delete are each one new revision, written locally first. Every instance with an open span in the
record must be one the server serves. A contact is never in a room with another instance: a record
that lists a contact has no other member instance, which the owner enforces and every reader checks.

What "taking part" means then is each member's own word:

### Joining another instance's rooms

An instance's agents take part in a room another instance owns only when its pin of the owner has a
`join` block:

```yaml
chat:
  instances:
    - instance: "<the owner's id>"
      fingerprint: "..."
      name: relay
      join:
        agents: [lab, reviewer]       # required: agents of this instance that may take part
                                      # (its manager by this instance's name, lab here; its workers;
                                      # template:<name> or "*" for spawned agents: see below)
        operators: [you@example.com]  # logins of that instance that count here as an operator
        max_rooms: 16                 # the default; 1 to 64
        wake: false                   # true: those operators may start a stopped agent
```

`lever identity show --hub` on the owner prints this entry, with `agents` empty for the operator of
the joining instance to fill in. A `join` block is refused on a hub, which has no agents.

**Agents spawned from templates.** A spawned agent has a random name (`review-6xszri`), so
`join.agents` names it by a pattern:

| Entry | Agents |
|---|---|
| `lab`, `reviewer` | the manager or a declared worker, by name |
| `template:review` | every live agent spawned from the template `review` |
| `"*"` (quoted: YAML reads a bare `*` as an alias) | every agent of this instance: the manager, the declared workers and every live spawned agent |

- The broker matches a pattern against its own spawn records at every check, never against anything
  another instance or the chat server says. An agent spawned later takes part with no config change or
  restart: its `remote` room is on the other instance's page within about two minutes (longer when many
  rooms change at once: a pass fetches at most 64 records of one owner). A suspended or stopped agent
  stays in.
- A destroyed agent is out at once: its `remote` room is no longer offered, its spans in the record
  close, and a message queued for it fails. A later agent never takes over its place in a room or reads
  its history, even under the same name.
- **`"*"` includes short-lived agents.** Where some templates are for jobs, list the templates people
  talk to (`template:review`) instead of `"*"`: each spawned agent with a `remote` room leaves a deleted
  or retired room behind, and retired rooms past 256 are deleted with their messages, the oldest first.
- `template:<name>` must name a template of this `lever.yaml` that is not `kind: command` or
  `messaging: none`; otherwise the config is refused. So a template is removed together with its entry. Its
  agents still alive then match nothing, `"*"` included, until the template is back. Command runs and
  sealed agents are never matched.
- A spawned agent gets a `remote` room only while this instance has fewer than 32 live ones with that
  other instance, fewer than 128 for spawned agents in all, and fewer than 512 deleted rooms, kept (30
  days each) or still to come: a spawned agent's live `remote` room and every retired one count. Past
  a bound the agent is still spawned, with no such room, and its own post there is refused with the
  bound named; a live room is never taken away. A later spawn or destroy, the removal of an expired
  deleted room, or a restart tries again. The 128 are first come, first served, not shared out between
  the instances: with five or more joins that match many agents, one can be left with none. A chat
  server that is down, or a hub key not known yet, does not stop a spawn either.
- `lever doctor`'s `chat` row lists what each pattern matches now, with the agents that have no `remote`
  room, the bound that holds each back, and when the next deleted room is freed; the audit log names
  each such room once. A pattern that matches nothing is information, not a fault.

The broker reads the room list of each pinned owner once a minute and takes part in a room only when
all of these hold, checked again at every read:

- the owner is pinned with `join`;
- the record verifies, with the owner's pinned key, and is not older than 72 hours;
- every member instance with an open span is the owner, this instance, or an instance this one pins
  with the pinned key;
- the record lists agents of this instance that `join.agents` lists (only those take part; a spawned
  agent only by a listing this instance first saw after its spawn);
- it lists no contact of this instance;
- `join.max_rooms` is not exceeded, counting by room id.

A room that stops passing is left at once, with an audit line; each join is audited too. At most 64
live rooms of one owner are kept, by id. A room this instance has left takes no place among them; at most
512 of those are read, and past that the owner's later rooms are refused (`left cap`). A joined room's
agents read it from the time this instance first saw them listed in it, never earlier, and an agent is
told nothing when a room is joined.
**The name agents see** is `hub-`, the owner's first 16 id digits and the room id's hex; the name the
owner gave the room reaches pages only.

**Showing a room to people.** A room of another owner is listed on this instance's page to a login
when the owner is pinned (with or without `join`; on a hub, served), the record verifies and is fresh,
and it lists that login under this instance. Member instances this one does not pin are allowed here:
their messages are unverified. At most 32 such rooms per owner are shown, the first by id. The label is
the pin's `name`, else the owner's id digits, never text of the record.

**A quiet owner.** An owner signs every room it shares again every 24 hours. A room whose owner is
away for 72 hours goes stale: it is not joined, nothing is delivered from it, and it leaves the page
and the agents' rooms (the `chat` doctor row counts it as refused, `stale`) until the owner's next
record brings it back.

**The join pass's bounds.** Each pinned owner is read once a minute: at most 64 record fetches of one
owner a pass, and 30 s per owner. A refused record is not fetched again until it changes. An owner
whose list or a fetch failed is read again after 2 minutes, doubling to 32, and its rooms are kept
meanwhile (still checked for the 72 hour age). `lever doctor`'s `chat` row shows, per owner, the rooms
listed, joined and shown, the refusals by reason (`span before spawn`: the record lists an earlier agent
of that name), the fetch budget, and what each pattern of `join.agents` matches.

### Operators of another instance

A login of another instance counts as **this instance's operator** only when all hold:

- this instance's pin of that instance lists the login in `join.operators`;
- the message is class current (signed with that instance's pinned key, in an open span);
- the room is one that instance owns and this instance joined, or this instance's `remote` room with
  that instance.

Any other message of another instance is **information**: delivered only to a running agent it names,
never queued, never a wake, with a first line that names the room, the sender and the first 16 hex
digits of its instance, and a second line that says it is not an instruction. `message_verify` answers
it as `remote` (never `lever`), naming the instance and the sender, with `tier: "operator"` only for a
listed operator.

**`remote` rooms.** For every agent a pin's `join.agents` lists now, this instance owns a room
`remote/<agent>/<instance>` with that agent and that pin's `join.operators` logins. It is how an
operator of the other instance (such as a hub) talks to one agent here: the room appears on that
instance's page, and agents see it named `remote` and the pin's name.

| In a `remote` room | Rule |
|---|---|
| a message to a stopped agent | queued, as a local operator's is; the sent ledger records it as `remote:<instance>/<login>` |
| wake | off by default; `join.wake: true` gives those operators a local operator's wake |
| delivery state | written by the agent's instance; the other page shows delivered, queued or failed, with a retry |
| a message this instance first sees more than 10 minutes old | marked `expired`; the sender's page offers a retry, which is a new message |
| `chat_history` | shows a message of another instance only when the sent ledger records its delivery to that agent, with the tier used |

**The operator record.** Each message counted as an operator's is written to
`.lever-state/chat-operator-seen.json` (0600) before it is delivered, so a server that serves it
again, after a broker restart too, gets it dropped as a repeat. A record that cannot be read or
written, or that is full of ids still inside their 20 minutes, makes no message an operator's: it
arrives as information, and `lever doctor`'s `operator record` row says why.

### Messages between instances

The broker reads every room with another member instance every 5 seconds. A message of another
instance reaches an agent here only when it is class current, its sender's span is open, it is a plain
message addressed to an agent of this instance that is open in the record and allowed here, its signed
time is within 10 minutes of this broker's clock, its id was not seen before, and its sender is under
its rate:

- a pinned operator: 30 deliveries and 64 KiB a minute, per login, on a window of its own;
- everyone else of one instance shares that instance's window, and at most 16 people of one instance
  are delivered an hour.

A message to several agents of this instance counts once for each, in messages and in bytes. One that
is over the rate on its own (a long text, or a room with many agents here) is delivered when nothing
else of its sender was in that minute.

**Missed messages.** A room keeps 4 to 8 MiB, shared between its posters. When messages leave it before the broker reads
them, or the server holds them back, their numbers are missing: the broker counts them for each room
since it started, and `lever doctor`'s `chat` row shows the counts.

**After a restart, or for a room new to the broker**, the first look reads back at most 4 pages (200
rows) and 72 hours. A message to an agent still within 10 minutes is delivered; an older one is marked
`expired` and the sender's page offers a retry; one from before the agent's read bound in the room is
marked `expired` and never delivered. Older messages get no state. The audit lines for messages not
delivered (over a rate, the agent not running or not ready, the operator record full) are written once
per room and reason each 10 minutes, with a count.

A message an agent or a person posts without an `@` mention goes to the whole room. To address one agent
of another instance, name it: `@planner`. When another member of the room has that name too, name it with
its instance: `@planner@acme`, where `acme` is the `name` this instance's pin gives that instance (or the
first 16 hex digits of its id), never a name the other instance gives itself. Only the agents named are
addressees, here and there.

- **A plain name is first another member of this instance in the room**: a local agent, or a person's
  handle. An agent of another instance with the same name changes nothing; it is reached by the long form.
  An instance chooses its agents' names, so it can neither take nor block the mentions of those members.
- **A name no other member of this instance in the room has** goes to the one agent of another instance
  that has it. That includes the sender's own name (`@manager` from one manager is the other instance's),
  and the name of a local agent that is not in the room. An agent's `chat_send` answer says so in its
  `note`, and the page shows the addressee.
- **`all`, `channel`, `contact`, `everyone`, `here`, `lever`, `operator`, `room` and `you`** never name an
  agent of another instance without its instance.
- **A plain name that agents of two other instances have**, and nobody here, is refused wherever it stands
  in the text, with the long forms to choose from.
- **A person of another instance** is named the same way: `@alice`, or `@alice@acme`. The name is the part
  of their login before the `@`, with `-` for each `.`, `_` and `+`, whatever handle their own instance gives them. A name an agent has is the
  agent's, and a person whose login gives no name, or the same one as another member of their instance, has
  none. A post that names only people is delivered to no agent. An agent that answers with `reply_to`
  needs no name: the answer is addressed to the sender either way.
- **A long form nobody has** is refused, with the names that can be used. A plain name nobody has is
  refused at the start of the text and is text later in it, as in [every room](/remote-access/#rooms-and-mentions).
- While the record of a room another instance owns is not known here, a text with a name no member of this
  instance has is refused as `unavailable`; send it again in a moment. In a room of this instance only a
  long form, or such a name at the start, is refused then; the file of the record is damaged.

### What each agent is doing

Every 5 seconds, and within about 2 seconds of a change of an agent's activity, each instance tells the chat server one word
for each of its agents in a room with other instances: `working` (a turn runs), `idle`, `question`
(it waits for an answer in its terminal; the question itself is never sent), `asleep` (suspended) or `stopped`. The server passes it on to the other member instances of a room that agent is in,
by the room's record, keeps it in memory for a minute, and refuses any other word: what an agent does never
leaves its instance. An instance the server has not heard from for a minute reads as `unreachable`, with when it
was last heard from.

The page shows the word in the members list, counts them in a group room's header, names the agents at work
above the message box, and says under your newest message who has it, who answered, and who will not get
it. **Working** says that the agent is busy, not that it is answering this room. The words are what the
other instance and the server say; no access rule reads them. With an older hub or instance no state
shows.

### Limits

- A record names at most 8 instances with an open span, 16 in all; 64 open agents and logins, 128 in
  all; 4 keys per instance. When a list is full the owner drops the oldest closed span, with an audit
  line: the messages of that span are then hidden, not removed.
- A whole-room post with more addressees than a message may hold (64) is refused, never cut.
- Every room with other instances is read once every 5 seconds, one after another, so many rooms add latency.

## Changing the server

`chat.server` can be changed at any time, and `lever apply` restarts the broker. **No message is
moved.** History stays on the server that held it. The broker writes the records of this instance's
own rooms to the new server, so its rooms are there, empty. `lever up` and `lever apply` print "the
chat server changed (was X, now Y): history stays on the old server, and the rooms start empty on this
one", and `lever doctor`'s `chat server` row shows the change for 7 days. There is no tool to move
history.

## Upgrading from an earlier pre-release

This version keeps no chat state of an earlier 2.0 pre-release, and moves none of it: it refuses to
start on it. **The operator moves the old state away and starts again**, and the rooms begin empty.

- **Chat state.** A store with no format file, or one of another format, or a `rooms/` directory in
  the state directory: `lever up`, `apply`, `reload` and `lever hub serve` refuse before anything
  starts, with one line that names what to move and how many queued chat messages will be dropped:

  ```
  .lever-state holds chat state of an earlier 2.0 pre-release (chat/store, rooms/), which this version does not read; 2 queued chat messages will be dropped: move both away (for example to chat.old and rooms.old) and run again
  ```

  `lever doctor`'s `chat state` row says the same, with the paths.
- **Queued messages.** At the first start, a queued message for a room that no longer exists is
  dropped, with an audit line (agent, sender and time, never the text); `lever doctor`'s `message
  queue` row counts them. Queued notes with no room are kept.
- **Config.** The keys of the earlier shared rooms, the earlier hub form and the standalone server's
  admin socket are refused at load, each in one line with its replacement. The commands of the
  standalone chat server are refused in one line that names their replacement. Both lists are in the
  [changelog](https://github.com/stevegeek/lever/blob/main/CHANGELOG.md).
- **A standalone chat server** is not read by this version: stop its service and remove its unit and
  state. Run the server on a hub instead ([central](#central)), pin the hub's server card on every
  instance (`lever identity card --server` writes it), and give each instance's card to the hub
  (`chat.serve.instances`). **Upgrade every instance and the hub together**: the protocol changed.
- **Rooms with other instances** are made again on their owner's page, and each instance that takes
  part gives the owner's pin a `join` block.
- **What stays**: the instance's identity and key, push
  subscriptions (a push carries the new room id), the sent ledger and the operator record. Read marks
  were in the old store: unread counts start at zero. The chat page clears what it kept in the browser
  (open room, drafts, unsent messages) once.

## Doctor

| Row | What it checks |
|---|---|
| `chat server` | local, with the store's path; or central, with the host, the fingerprint and what its operator can see and do; on a hub with `chat.serve`, the listener and the number of instances (a warning on a loopback address); a recent change of server; a pinned card with this instance's own UUID or key (a failure) |
| `chat sandbox` | what confines the chat server child here, the mode, and what the running child reported; warns when there is no sandbox, when the seccomp filter is missing, or when the running child reports something other than what this lever and kernel give; the row never fails |
| `chat server child` | up with its process and starts, or why it is down |
| `chat keys` | the identity key, `retired.json`, `pins.json` and, on a hub with `chat.serve`, the server key: proved by size and mode only, each 0600 or tighter and yours; a rotation that did not finish |
| `message store` | the store directory is yours and not writable by group or others |
| `chat state` | the format of the chat state, or the refusal line of an earlier pre-release's state |
| `chat rooms` | own rooms: live, retired, made on the page, deleted, not on the server yet; an own record that does not read, or a server ahead of the local records, fails; a warning at 80 percent of the retired cap |
| `chat messages` | of the newest rows of each room: current, past (imported), unverified and dropped |
| `message queue` | what waits; messages an earlier pre-release queued; messages for a room this instance does not have |
| `chat` | whether the running broker has chat on, when the server last answered, messages that failed their checks by room, and per pinned owner the rooms listed, joined and shown, refusals by reason, the fetch budget and an owner whose key is not known yet |
| `operator record` | `.lever-state/chat-operator-seen.json` is a regular 0600 file of yours |

## See also

- [A hub](/hub/): `lever hub serve`, `chat.serve`, its unit and its firewall rule.
- [Remote access](/remote-access/): rooms, mentions and the chat page.
- [Contacts in rooms](/contacts-in-rooms/).
- [Security model: the chat server and the web side](/security-model/chat-and-web/).
- [CLI reference](/reference/cli/): `lever identity`, `lever hub serve`.
