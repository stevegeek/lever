---
title: "The chat system"
nav_order: 5.81
permalink: /chat-server/
---
# The chat system

Every message between parties of an instance is a post in a room: web chat, an agent's `chat_send`,
and `lever-manager msg send` from one agent to another.

- **Every chat is a room**: a 1:1 chat, a manager and its worker, a room from `lever.yaml`, a room
  made on the chat page, and a room with agents of other instances differ only in their members.
- **Every room has a record**, signed by its **owner**, the instance that made it. The record lists
  the member instances and, under each, its keys, agents and logins, each with the time span of its
  membership.
- **A chat server stores the records and the messages.** It is **local** (a child process of the
  broker; the default) or **central** (run by a [hub](/hub/), for several instances).
- **Each reader decides for itself** which messages it trusts. The server checks who may write, and
  every broker checks every record and every message it reads, against its own keys and pins.

Agents and the chat page never talk to the server: they go through the broker, which decides who may
post and read, signs each message and delivers it.

A single instance needs no chat config at all. Read on from [Central](#central) to connect several.

## Rooms and their records

### Which rooms an instance has

These **standing rooms** come from the config and the spawned agents. The same config always gives
the same rooms:

| Room | Members | From |
|---|---|---|
| direct | an agent and one person (an operator, or a contact of that agent) | every agent and every login that may reach it |
| agents | the manager and a worker it may reach | every worker |
| named | the agents and `people:` of a `rooms[]` entry | `lever.yaml` |
| remote | one agent of this instance and the operators of another instance that may talk to it | [`chat.instances[].join`](#operators-of-another-instance) |

Besides them, an operator makes [rooms on the chat page](/remote-access/#rooms-made-on-the-page), with
agents and people of this instance and, on a central server, agents of other instances. Agents never
make rooms.

The instance keeps its own rooms' records in `.lever-state/chat-records/own/` (0600). **The local file
is the truth** and the server holds a copy: after each reconnect the broker writes again every record
the server lacks or holds at a lower revision. A standing room's record is written just before its
first message, so a room nobody has used is not on the server.

Who may message whom in a standing room is answered from config, also while the server is down.

### Retired, deleted and reopened rooms

- **Retired.** A standing room that config no longer wants (a `rooms[]` entry removed, a worker
  destroyed, a login removed) is closed to its agents and contacts; the operators can still read it.
  One with no message is deleted at once. Taking one member out of a room only ends that member's
  membership.
- **At most 256 retired rooms.** Past that, the room retired longest ago is deleted, with an audit
  line: **its history is then gone**. `lever doctor`'s `chat rooms` row warns at 80 percent.
- **Deleted.** The server drops the room's messages for good.
- **Reopened.** When config wants a retired or deleted room again, it opens with new memberships. No
  message from before a deletion is ever shown again.
- **Joining again.** A party added again to a room reads from its new start.

### Which messages a reader trusts

A reader trusts its own key, its own retired keys, the keys its config pins for other instances, and
the keys it pinned before ([pin history](#pin-history)). The record says which key signed when; it is
never a reason to trust a key.

| The sender's key, as the record places it | Class | People see it | Agents |
|---|---|---|---|
| this instance's own key, in an open span | **current** | yes | delivered and in `chat_history`, by the room's rules |
| another instance's key that this reader pins now, in an open span, in a record not older than 72 hours | **current** | yes | as an operator's word or as information ([below](#operators-of-another-instance)) |
| an own retired key; a key this reader pinned before but not now; any closed span of a trusted key | **past** | yes, in history | **never**: not delivered, not in `chat_history`, not counted unread |
| a key of another instance this reader never pinned | **unverified** | yes, marked, named by its instance's id digits | never; no unread count, no push, no mention |
| an own key marked forgotten; a bad signature; no span; a time before the room's deletion | dropped, counted | no | never |

Lever's own lines, such as "worker started", appear only in rooms with no other member instance.

## Local

```yaml
chat:
  server: local        # the default; the block can be left out
```

The broker starts the chat server as its child, restarts it when it exits (after 1 s, doubling to
30 s), and stops it with itself.

- **The socket** is `.lever-state/chat.sock`, mode 0600, outside the tree and every agent mount.
- **The store** is `.lever-state/chat/store/`, one directory per room (0700, files 0600). Each room
  keeps [4 to 8 MiB](#what-a-room-keeps). Back it up with the state directory, together with
  `.lever-state/chat-records/`.
- **The log** is `.lever-state/chat/chat.log`.
- **While the child is down** every chat route answers 503, and nothing is posted or delivered, the
  manager's messages to its workers included.

There is no chat at all, and `msg send` between agents is refused ("chat is unavailable"), when:

- the state directory is inside the tree;
- the socket path is over 103 bytes;
- the state directory was [moved or copied](#a-moved-or-copied-state-directory);
- the chat store is of [another format](#the-format-of-the-chat-state).

The broker log says why in a line that starts `no chat:`, and `lever doctor`'s `chat` row fails.

How the broker and its child authenticate each other is in the
[security model](/security-model/chat-and-web/).

### The sandbox of the chat server child

The child gets only its key, its store and its listeners, and no identity file. On Linux it then
confines itself: Landlock limits file access to the store, a seccomp filter (amd64 and arm64) stops
new sockets, processes and programs, and it has no new privileges and is not dumpable. A self-test
checks each layer at each start. The
[security model](/security-model/chat-and-web/) says what each layer does and does not stop.

- **Mode `require`**, where this lever and kernel give Landlock: the child serves only inside it. When
  the sandbox fails to apply or fails its self-test, the child exits, chat answers 503, and
  `lever doctor`'s `chat server child` row says why.
- **Mode `best`**, elsewhere: the child applies what there is and serves either way.

`lever doctor`'s `chat sandbox` row shows what holds, and warns when there is no sandbox. To get the
whole sandbox you need:

- **Linux 5.13 or later with Landlock** in the `lsm=` boot list (Landlock ABI 4 or later also denies TCP
  bind and connect), and either a build without cgo (the releases, and `make install`) or Landlock
  ABI 8 or later;
- **amd64 or arm64**, for the seccomp filter.

**macOS has no sandbox.** Without Landlock, a fault in the child can reach the instance key through the
identity file, or through the broker, which runs as the same user.

## The instance's identity

Each instance has a UUID and an Ed25519 key, which the broker makes at its first start in
`.lever-state/identity/identity.json` (0600, outside the tree). The UUID starts every message, room and
agent id. The key signs every message and every record, and proves the instance to a central server.
Only the broker holds it: no agent, and not the chat server.

So a server, or anything that changes its files, cannot forge or change a message, add a member to a
room of this instance, or cause a delivery.

### The identity card

```sh
lever identity show                 # the card and its fingerprint
lever identity card > home-lab.card.json
lever identity check other.card.json   # a card's fingerprint, changing nothing
```

A card is a small signed JSON file: its `kind` (`instance`, or `server` for a hub's chat server), the
UUID, the `name:` and `description:` of `lever.yaml`, and the public key. It holds no secret and can be
sent by any channel. Its name and description are text the other side wrote. Trust is the
**fingerprint**, eight groups of four hex digits: compare it with the other operator by another
channel.

### Rotation

```sh
lever stop
lever identity rotate            # --forget when the key leaked
lever start
```

The UUID stays. **The old private key is not kept.** At the next start the broker signs this instance's
records again. Messages the old key signed stay readable on the page, and **no agent ever reads
them**.

- **`--forget`** is for a leaked key: every message it signed is dropped from this instance's page
  too. Choose it at the rotation: a key already retired cannot be marked later. An instance that
  pinned the old key still shows those messages as past, and as unverified once its operator runs
  `lever identity pins --forget`.
- **Other instances that pin this one** must pin the new fingerprint (or card). Until they do, they
  trust the old key as current, and refuse the records the new one signs.
- **A hub that serves this instance** must pin the new card in `chat.serve.instances`. The instance's
  store on that server is bound to the old key: the hub refuses to start until its operator moves that
  store away, and the error names the two paths. The instance's store there then starts empty.
- **In rooms other instances own**, the instance gets "not found" until the owner signs a record that
  lists the new key. In a room where this instance's membership has ended, the server still serves
  it the past view, whatever its key.
- **A hub's chat server key** is rotated with `lever identity rotate --server`. Every instance it
  serves must then pin the new server card.

If a rotation stopped midway, `lever doctor`'s `chat keys` row says so: run it again. Every command is in
the [CLI reference](/reference/cli/#chat-and-identity).

### Pin history

`.lever-state/identity/pins.json` keeps the keys this config ever pinned for another instance, at most
4 per instance with the current one. A message signed by an old one is past: shown, never for an
agent.

```sh
lever identity pins                        # the history
lever identity pins --forget <instance>    # remove that instance's old keys (broker stopped)
```

After `--forget`, the messages of those keys are still shown, as unverified.

### A moved or copied state directory

When the state directory is not the one the identity was made in, the broker turns chat off. With the
instance stopped, run:

- `lever identity keep` after a move or a restore;
- `lever identity new` for a copy. It makes a new UUID and key, and its rooms are new: history of the
  old identity is not shown.

This catches a copy to another path on the same machine. **It does not catch a copy to the same
path on another host**: two copies then sign as one instance.

### Records after a restore

A restored state directory may hold older records than the chat server. The broker never takes the
server's word for this instance's own rooms: a room whose record on the server is newer than the local
one, or has no local record, refuses posts. With a local server, `lever doctor`'s `chat rooms` row
fails and names it. With the broker stopped:

```sh
lever identity records                         # what differs, and what each choice does
lever identity records --room <id> --accept-server
lever identity records --all --keep-local      # asks for confirmation; --yes answers it
```

- **`--accept-server`** takes the server's record as the local one, if it verifies as this instance's
  own and is not older. A live room with no local record also needs `--force`: it may be a room deleted
  here more than 30 days ago, and taking it brings the room and its messages back.
- **`--keep-local`** signs the local record again above the server's. A record that does not verify as
  this instance's own is left as it is. A live room with no local record is deleted, only with
  `--force`, at most 16 in one run and none once 64 were deleted this way in 24 hours.

The broker puts the local records on the server at its next start.

## Central

A central server keeps the chat of several instances, so a room can hold agents and people of more
than one. A [hub](/hub/) runs it. To connect an instance:

1. On the hub, pin the instance's card in [`chat.serve.instances`](#on-the-hub).
2. On the instance, [pin the hub's server card](#on-an-instance-that-uses-it) as `chat.server`.
3. On the instance, [pin the other instances](#pinning-other-instances) it should trust, and say with
   [`join`](#joining-another-instances-rooms) which agents take part.

### On the hub

The hub's config, its listener and its keys are in [the hub guide](/hub/#the-config).
`chat.serve.instances` is the only way in: a key no entry pins fails the TLS handshake.

**Quotas.** Each served instance has these, set with `chat.serve.instances[].quota`; 0 or left out is
the default:

| Key | Default | Bounds | Past it |
|---|---|---|---|
| `posts` | 2000 an hour | messages the instance posts, in anyone's rooms | 429 |
| `bytes_mib` | 16 an hour | the bytes of those | 429 |
| `store_mib` | 256 | the messages in the instance's own rooms | 507 until rooms are deleted |
| `rooms` | 512 | its own rooms, live and retired | 507 `full` for a new room |
| `files_store_mib` | 2048 | [files](#files-on-the-server) in its own rooms, whoever sent them | 507 `full` |
| `files_bytes_mib` | 1024 an hour | files it sends, in anyone's rooms | 429 `quota` |

These bounds are fixed:

- In one owner's store, each other instance holds at most 32 MiB of messages and all of them 128 MiB
  (with a smaller `store_mib`, an eighth and a half of it): "quota: your share of this owner's store is
  full".
- An owner keeps at most 512 live and retired rooms and 1,024 deleted ones (each for 30 days), and
  writes at most 600 records an hour.
- An instance reads at most 3,000 times a minute in other owners' rooms.

The hub's own rooms on its own server have no quota, and a local server has none.

### What a room keeps

When a room's log passes 4 MiB, the server keeps at most 4 MiB of its messages and drops the oldest.
The space is shared between the instances that posted in the room:

- An instance that holds no more than an equal share keeps every message. The rest is taken from the
  instances that hold more, their oldest messages first. So a member that floods a room pushes out its
  own messages, not another's below that share.
- The equal share is 4 MiB divided by the number of instances with messages in the room: 2 MiB with
  two, 256 KiB with sixteen. An instance that holds more can be pushed down to it within minutes.
- The room's owner can still remove anyone's messages, by deleting the room.

A central server keeps at most 32 MiB of rooms in memory and sets a Go memory limit of 48 MiB;
`GOMEMLIMIT` in the hub's environment sets another.

### Files on the server

A message can name up to 8 files: each one's name, size and SHA-256, covered by the message's
signature. The chat server, local or central, keeps the bytes in the store of the room's owner. Turn
files on with [`remote.files`](/remote-access/#files-in-the-chat).

- **Who may fetch one**: an instance that may read a message that names it. Every other request gets
  the same 404. An instance that left a room can still fetch the files of the messages it can still
  read.
- **How long**: 30 days after the last message that names it; then the answer is 410 `gone`. A file no
  message names goes an hour after it was put. When a message goes, so do the files only it named.
- **How large**: a file is at most 100 MiB, and counts as at least 64 KiB against the quotas above. In
  one owner's file store each other instance holds at most an eighth, and all of them half. A local
  server, and a hub's own rooms, have the 2 GiB bound and no hourly one.
- **Files never push out messages.** The server takes no file that would leave less than 1 GiB free on
  its disk (507 `full`).
- **At once**: an instance has at most 4 file transfers under way (429 `busy`), and each must end
  within a minute and the time its bytes take at 128 KiB a second.

A reader checks size and SHA-256 against the signed message, so a server cannot give it other bytes.
The server can read every file, as it can every message.

### On an instance that uses it

```yaml
chat:
  server:
    url: https://relay.example.com:7443      # https://host[:port], no path
    card: pins/relay.card.json               # the hub's server card: lever identity card --server
    fingerprint: "9b07 1c2e 4d5f 6a7b 8c9d 0e1f 2a3b 4c5d"
```

The fingerprint is the pin: config load refuses a card whose fingerprint differs. Host names and
certificate authorities play no part. Such an instance runs no chat server child of its own.

- **The broker never falls back** to a local server. While the central one cannot be reached, nothing
  is posted or delivered, and the broker tries again every 1 s to 30 s.
- **Upgrade together.** A server and a client of another protocol version refuse each other: "chat: this
  server speaks protocol 3 and the caller N: run the chat server on a hub of this version, and upgrade
  every instance of that hub together".

### What a central server's operator can see and do

The hub that runs the server, its host and anyone with its server key can:

- **Read** every message and every file of every instance it serves, and the logins of the people who
  post, read or are addressed. There is no end-to-end encryption.
- **Drop, delay or reorder** messages, withhold files, and **stop all chat** for an instance, the
  manager's messages to its workers included.
- **Withhold a change**: keep serving the last record a reader saw, which delays a removal for that
  reader by at most 72 hours.
- **Lie about delivery states, read marks and unread counts.** Nothing in a broker decides a delivery,
  a permission or a wake by them.
- **Learn** when an instance is online.

It **cannot** forge or change a message, or a file it names, of an instance a reader pins, add a member
to a room or change a key in a record, serve two records at one revision, bring back a deleted room,
or cause a delivery. It **can** answer in the name of an instance a reader does not pin: such messages
are unverified, shown to people with a mark and never given to an agent.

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

**A pin with no `card`** learns the key from a room that instance owns and that lists this one. Until
then its records do not verify, no `remote` room with it is written, and `lever doctor`'s `chat` row
says "its key is not known yet". Give the pin a `card:` to avoid the wait, or have that instance make a
room with this one. After the other instance rotates its key, update the fingerprint (or the card).

`name` is shown on pages in place of the id's digits. It is never text another instance wrote. The
bounds of each key are in the [config reference](/reference/config/#chat).

### Making a room with other instances

An operator of any instance on a central server makes the room on its chat page (**New room**), and
adds the agents that the instances it pins offer. Each connected instance tells the instances it pins,
every 15 seconds, which of its agents its `join` for that one admits: their names, labels, states, and
which of that one's rooms they are in. It says nothing of its other agents.

The room is its owner's: only the owner adds, removes, renames and deletes. A contact is never in a
room with another instance.

### Joining another instance's rooms

An instance's agents take part in a room another instance owns only when its pin of the owner has a
`join` block. `lever identity show --hub` on the owner prints one to fill in:

```yaml
chat:
  instances:
    - instance: "<the owner's id>"
      fingerprint: "..."
      name: relay
      join:
        agents: [lab, reviewer]       # required: agents of this instance that may take part
        operators: [you@example.com]  # logins of that instance that count here as an operator
        max_rooms: 16                 # the default; 1 to 64
        wake: false                   # true: those operators may start a stopped agent
```

| Entry of `agents` | Agents |
|---|---|
| `lab`, `reviewer` | the manager (by this instance's name) or a declared worker |
| `template:review` | every live agent spawned from the template `review` |
| `"*"` (quoted: YAML reads a bare `*` as an alias) | every agent of this instance: the manager, the declared workers and every live spawned agent |

**Patterns.**

- A pattern covers agents spawned later, with no restart: a new agent's `remote` room is on the other
  instance's page within about two minutes, longer when many rooms change at once. A suspended or
  stopped agent stays in.
- A destroyed agent is out at once, and a message queued for it fails. A later agent never takes over
  its place or reads its history, even under the same name.
- **`"*"` includes short-lived agents.** Each leaves a deleted or retired room behind, and retired
  rooms past 256 are deleted with their messages. Where some templates are for jobs, list the templates
  people talk to instead.
- `template:<name>` must name a template of this `lever.yaml` that is not `kind: command` or
  `messaging: none`, so remove a template together with its entry. Command runs and sealed agents never
  match, and neither do agents whose template is gone.
- A spawned agent gets a `remote` room only while this instance has fewer than 32 live ones with that
  other instance, fewer than 128 for spawned agents in all, and fewer than 512 deleted ones (each kept
  30 days; every live or retired one counts as one to come). Past a bound the agent is still spawned,
  with no such room. A later spawn, destroy or restart tries again. The 128 are first come, first
  served: with many joins that match many agents, one instance can be left with none.
- `lever doctor`'s `chat` row lists what each pattern matches, the agents with no `remote` room and the
  bound that holds each back.

**When a room is joined.** The broker reads the room list of each pinned owner once a minute, and takes
part in a room only while all of these hold:

- the owner is pinned with `join`;
- the record verifies, with the owner's pinned key, and is not older than 72 hours;
- every member instance is the owner, this instance, or an instance this one pins with its key;
- the record lists agents of this instance that `join.agents` admits (only those take part);
- it lists no contact of this instance;
- `join.max_rooms` is not exceeded, counting by room id. At most 64 live rooms of one owner are kept.

A room that stops passing is left at once, with an audit line. A joined room's agents read it from the
time this instance first saw them listed in it, and are told nothing when it is joined. They see it
as `hub-` and digits of its id; the name the owner gave it reaches pages only.

An owner signs every shared room again every 24 hours. A room whose owner is away for 72 hours is
left, and comes back with the owner's next record. A list or record that could not be read is tried
again after 2 minutes, doubling to 32, and the rooms are kept meanwhile.

**Showing a room to people.** A room of another owner is on this instance's page for a login when the
owner is pinned (with or without `join`; on a hub, served), the record verifies and is fresh, and it
lists that login under this instance. Here members this instance does not pin are allowed: their
messages are unverified. At most 32 such rooms per owner are shown.

**When a room is missing**, `lever doctor`'s `chat` row shows per owner the rooms listed, joined and
shown, and the refusals by reason, such as `stale` (older than 72 hours) or `span before spawn` (the
record lists an earlier agent of that name).

### Operators of another instance

A login of another instance counts as **this instance's operator** only when all hold:

- this instance's pin of that instance lists the login in `join.operators`;
- the message is class current (signed with that instance's pinned key, in an open span);
- the room is one that instance owns and this instance joined, or this instance's `remote` room with
  that instance.

Any other message of another instance is **information**: delivered only to a running agent it names,
never queued, never a wake, with first lines that name the room, the sender and its instance and say
that it is not an instruction. `message_verify` answers a message of another instance as `remote`
(never `lever`), with `tier: "operator"` only for a listed operator.

**`remote` rooms.** For every agent a pin's `join.agents` admits, this instance owns a room with that
agent and that pin's `join.operators` logins. It is how an operator of the other instance (such as a
hub) talks to one agent here: the room appears on that instance's page.

| In a `remote` room | Rule |
|---|---|
| a message to a stopped agent | queued, as a local operator's is |
| wake | off by default; `join.wake: true` gives those operators a local operator's wake |
| delivery state | the other page shows delivered, queued or failed, with a retry |
| a message this instance first sees more than 10 minutes old | marked `expired`; the sender's page offers a retry |

**The operator record.** Each message counted as an operator's is written to
`.lever-state/chat-operator-seen.json` (0600) before it is delivered, so a server that serves it
again gets it dropped as a repeat. When the record cannot be read or written, or is full, no message
counts as an operator's: it arrives as information, and `lever doctor`'s `operator record` row says
why.

### Messages between instances

The broker reads every room with another member instance every 5 seconds. A message of another
instance reaches an agent here only when it is class current, it is addressed to that agent, its signed
time is within 10 minutes of this broker's clock, its id was not seen before, and its sender is under
its rate:

- a pinned operator: 30 deliveries and 64 KiB a minute, per login;
- everyone else of one instance together: 30 deliveries and 64 KiB a minute, from at most 16 people an
  hour.

A message to several agents counts once for each. One that is over the rate on its own is delivered
when nothing else of its sender was in that minute.

**An agent that cannot take a message now** (its container is slow to answer, its claude is not ready,
or someone types in its web terminal) gets it later: the broker tries again every 30 seconds for up to
10 minutes, and later messages wait behind it. After that the message is marked failed on the sender's
page, and the agent's next message from another instance in the room says that an earlier one was not
delivered. A delivery that may have arrived is never made again.

**After a restart, or for a room new to the broker**, it looks back at most 200 messages and 72 hours.
A message still within 10 minutes is delivered; an older one is marked `expired`. An operator's message
that was waiting for its agent when the broker stopped is marked failed.

**Missed messages.** When messages leave a full room before the broker reads them, or the server holds
them back, `lever doctor`'s `chat` row counts them.

#### Naming an agent or a person

A message with no `@` mention goes to the whole room. To address one agent of another instance, write
`@planner`, or `@planner@acme`, where `acme` is the `name` *this* instance's pin gives that instance (or
the first 16 hex digits of its id).

- **A plain name is first a member of this instance in the room**, an agent or a person's handle. An
  instance chooses its agents' names, so it can neither take nor block the mentions of those members.
- **A name no other member here has** goes to the one agent of another instance that has it. That
  includes the sender's own name (`@manager` from one manager is the other instance's). An agent's
  `chat_send` answer says so in its `note`, and the page shows the addressee.
- **A name that members of two other instances have**, and nobody here, is refused, with the long forms
  to choose from.
- **`all`, `channel`, `contact`, `everyone`, `here`, `lever`, `operator`, `room` and `you`** never name
  an agent of another instance without its instance.
- **A person of another instance** is named the same way. The name is the part of their login before
  the `@`, with `-` for each `.`, `_` and `+`. A name an agent has is the agent's, and a person with the
  same name as another member of their instance has none. A post that names only people is delivered to
  no agent.
- **A long form nobody has** is refused. A plain name nobody has follows the rule of
  [every room](/remote-access/#rooms-and-mentions).
- While a room's record is not known here, a text with a name no member of this instance has is refused
  as `unavailable`: send it again in a moment. In a room of this instance that means its record file is
  damaged.

An agent that answers with `reply_to` needs no name.

### Reading a whole shared room

With `chat_history` an agent reads every message its own instance's people and agents wrote in a room
since it joined. Of another instance's messages it reads only those Lever delivered to it: not one
addressed to somebody else, and not one that expired while this instance was off.

`join.read_all: true` shows it those too: in the rooms the pinned instance owns, whoever wrote them, and
in this instance's own rooms the messages of the pinned instance.

- Each such message carries `not_sent: true` and no tier, also when one of `join.operators` wrote it.
  It is information: `message_verify` has no record of it.
- Nothing is delivered, queued or woken because of it. They count in the agent's `unread`.
- A message from before the agent joined, and a past or unverified one, stay hidden.

The agents then read more text that people and agents of other instances wrote, with no rate but the
120 reads an hour. Turn it on for an instance you trust that far.

### What each agent is doing

The page shows one word for each agent in a room with other instances: `working` (a turn runs), `idle`,
`question` (it waits for an answer in its terminal; the question itself is never sent), `refused` (the
manager only: the model API refuses its instance's credential), `asleep` (suspended) or `stopped`. An
instance the server has not heard from for a minute reads as `unreachable`.

Only the word leaves an agent's instance, every 5 seconds, and only to the other members of a room the
agent is in. **Working** says that the agent is busy, not that it is answering this room. The words are
what the other instance and the server say; no access rule reads them.

### Limits

- A record names at most 8 instances at a time, 16 in all; 64 open agents and logins, 128 in all;
  4 keys per instance. When a list is full the owner drops the oldest closed membership, with an audit
  line, and its messages are then hidden.
- A whole-room post with more than 64 addressees is refused, never cut.
- Rooms with other instances are read one after another, so many rooms add latency.

## Changing the server

Change `chat.server` and run `lever apply`, which restarts the broker. **No message is moved**: history
stays on the old server, and the rooms start empty on the new one. `lever doctor`'s `chat server` row
shows the change for 7 days. There is no tool to move history.

## The format of the chat state

`.lever-state/chat/format` holds the format of the store, `2`. On a store of another format, or with
no format file, `lever start`, `apply`, `reload` and `lever hub serve` refuse before anything starts.
Run the lever version that wrote it, or move `chat/` away and run again: the rooms then begin empty.

## Doctor

| Row | What it checks |
|---|---|
| `chat server` | local, with the store's path. For a central server it always warns, with the host, the fingerprint and what its operator can see and do. On a hub, the listener (a warning on a loopback address). A recent change of server. Fails on a pinned card with this instance's own UUID or key. |
| `chat sandbox` | what confines the chat server child and the mode. Warns when a layer is missing or the running child reports another one; never fails. |
| `chat server child` | up with its process and starts, or why it is down |
| `chat keys` | the key files: size and mode only, each 0600 or tighter and yours; a rotation that did not finish |
| `message store` | the store directory is yours and not writable by group or others |
| `chat state` | the format of the chat state |
| `chat rooms` | own rooms: live, retired, made on the page, deleted, not on the server yet. Fails on a record that does not read or a server ahead of the local records. Warns at 80 percent of the retired cap and on a room not in line with the server. Local server only. |
| `chat messages` | of the newest 2000 rows of each room: current, past, unverified and dropped. Local server only. |
| `message queue` | what waits; messages for a room this instance does not have |
| `chat` | whether the running broker has chat on, when the server last answered, messages that failed their checks, and per pinned owner the rooms and refusals |
| `operator record` | `.lever-state/chat-operator-seen.json` is a regular 0600 file of yours |
