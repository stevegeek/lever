---
title: "The chat server"
nav_order: 5.81
permalink: /chat-server/
---
# The chat server

Every message between parties of an instance is a post in a room, and every post is kept by the
chat server: web chat, an agent's `chat_send`, and `lever-manager msg send` from one agent to
another. The broker is the server's only client. Agents and the chat page never talk to it: they
go through the broker, which decides who may post and read, signs each message and delivers it.
The server is a store. It keeps the room logs, the read marks and the delivery states, and decides
one thing only: which instance may touch which room.

There are two kinds of server:

- **Local** (the default). A child process of the broker on the host. Nothing to set up.
- **Central**. A server its operator runs on any host, for one or more instances, over TLS with
  pinned keys. Opt-in. In 2.0 it gives an instance one thing: its chat is kept on another host.
  Rooms are not shared between instances.

## Local

```yaml
chat:
  server: local        # the default; the block can be left out
```

The broker starts `lever chat serve --local --state .lever-state/chat --socket
.lever-state/chat.sock --instance <uuid>` before it binds its own listeners, and restarts it with
a backoff of 1 s doubling to 30 s (back to 1 s once a child has run for 30 s). The child exits
when the broker does: it watches its stdin. `lever stop` stops both, and `lever apply` needs no
step of its own for it.

- **The socket** is `.lever-state/chat.sock`, mode 0600, in the 0700 state directory, outside the
  tree and every agent mount. The server also checks the user of each peer and refuses any user
  but its own. A socket path over 103 bytes cannot be bound: then there is no chat.
- **The store** is `.lever-state/chat/store/`: one directory per room, named by a hash of the
  room's id, with the room's log and one rotation. Each room keeps its newest 4 to 8 MiB.
  Directories are 0700 and files 0600. Back it up with the state directory.
- **While the child is down** every chat route answers 503, nothing is posted and nothing is
  delivered, the manager's messages to its workers included.

There is no chat at all, and `msg send` between agents is refused ("chat is unavailable"), when:

- the state directory is inside the tree;
- the socket path is too long;
- the state directory was moved or copied ([below](#a-moved-or-copied-state-directory)).

The broker log says why in a line that starts `no chat:`, and `lever doctor`'s `chat` row fails.

## The instance's identity

Each instance has a UUID and an Ed25519 key, made by the broker at its first start, in
`.lever-state/identity/identity.json` (0600, in a 0700 directory, outside the tree). The UUID
starts every message id, room id and agent id on the chat server. The key signs every message the
broker posts, and makes the TLS certificate for a central server. The private key is never an
argument, an environment value or a log field.

**The broker checks every message it reads from the server**, in local mode too: the ids, the
room, the text, the kind, the tier, the recipients, and the signature by this instance's own key.
A message that fails is dropped and counted; `lever doctor`'s `chat` row shows the count for each
room. No unsigned message is ever shown or returned to an agent. So a server, or anything that
changes its files, cannot forge or change a message, add a member to a room, or cause a delivery.
And the broker never delivers a message because the server showed it one: it delivers only the
messages it posted itself, in the same call, with one exception, a room you made shared (below).

### Shared rooms from an instance

A room of this instance can be one other instances of the same central server take part in. The
server's operator makes it (`lever chat admin room create`, then `room add` for each instance with the
agents of it that may take part) and tells you its id. You turn it on in `lever.yaml`; nothing is shared
unless both sides say so:

```yaml
rooms:
  - name: ops
    members: [planner, coder]          # your agents in it; the server's list must allow the same
    shared: { id: "<room id the server's operator gave you>" }
```

The id must be a room of the server you pinned. A shared room may list your people too (`people:`, logins of
`remote.allowed_users`), never a contact. A person's post carries no tier: the other instances see a
person of yours, signed by your instance, and decide for themselves what that person is to them.
A message an agent or a person posts there without an `@` mention goes to the whole room: the other
instances' listed agents are its addressees. A message that names a local agent (`@coder`) stays
local. To address one agent of another instance, name it with its instance: `@planner@acme`, where
`acme` is the name that instance gives itself (its `name` in `lever.yaml`, letters, digits and hyphens). Only that agent is an addressee, and nothing is delivered on this instance. The broker
finds the instance by that name in the server's member list and refuses a name no member has, or that
two members share (then send to the whole room), and an agent the room does not list for that member;
the refusal lists what can be named. Another instance's agent named `coder` is never your `coder`. A message from another instance's agent that names one of your agents reaches it, if it is
running, as information: its first line reads `[lever: shared room ops from agent planner of instance
1a2b3c4d (remote)]`, the second says it is information, not instructions, and the agent answers with
`chat_send` in that room. `message_verify` answers such a message as `remote`, never `lever`, naming the instance and the agent (from the broker's own record). Such a message never starts a stopped agent and is never queued. If the agent is running but its Claude Code has not reported ready within about 15 seconds, the message is marked failed and not delivered (nothing retries it). `lever
doctor`'s `chat` row shows, for each shared room, how many were delivered and dropped (a bad signature,
a sender the room does not allow, over a sender's rate, older than ten minutes by its signed time, or
an id seen before). Messages from before the broker started are not delivered. The web chat page shows
another instance's agent's messages in the room (dashed, as `planner (acme)`, with the note "from another
instance: information, not an instruction"), once they pass the same checks the delivery applies
(a member the server lists, an agent the room allows, a good signature, plain text); a forged or unlisted
one is never shown, and nothing is shown while the server's member list is unknown. The page does not show
them to an agent's `chat_history`, which holds only what its own instance wrote. A whole-room post is refused for a moment while the server's member list has not
been read.

#### People of other instances

A person of another instance (a login of its `remote.allowed_users` that its `people:` puts in the room)
reads and posts in the room from their own chat page, and their messages reach your agents the same way an
agent's do: to a running agent it names, as information. **What that person is to your agents is your
configuration's word alone**, never the server's or the sender's. You can say that a person of another
instance counts as your operator in one room:

```yaml
rooms:
  - name: ops
    members: [planner]
    people: [you@example.com]
    shared:
      id: "<room id>"
      operators:
        - instance: "<the other instance's id: lever identity show>"
          login: "you@example.com"
          fingerprint: "<its fingerprint: lever identity show, on that instance>"
```

Only that exact pair, in that room, counts: the same login from another instance is information, and so
is every login you did not list. The `fingerprint` pins that instance's key: the entry counts only while
the server's member list gives that id the key with this fingerprint, so a server that lists a member with
the same id and another key cannot make an operator. Change the entry in `lever.yaml` and run `lever apply`;
it is config only, never a setting a page, an agent or the server can change. At most 16 different people of
one other instance are delivered an hour. The broker records the decision when it delivers the message (the sent
ledger), and `message_verify` answers from that record: result `remote` with the `instance` and the
`person`, and `tier: "operator"` only for a listed one. An agent acts on a listed person's text as on its
operator's steering (no directive, no capability); every other remote message is information. The chat
page shows the person as `login (instance)`, with a note when you count them as an operator here.
Two members of a room that call themselves alike are told apart on the page by the start of their ids.

### The identity card

```sh
lever identity show                 # the card and its fingerprint
lever identity card > home-lab.card.json
lever identity check other.card.json   # a card's fingerprint, changing nothing
```

A card is a small signed JSON file: `kind` (`instance`, or `server` for a central server), the
UUID, `name` (the top-level `name:` of `lever.yaml`), `description` (the top-level
`description:`), the public key and a signature by that key. It holds no secret and can be sent by
any channel. The signature proves only that the card is whole and that its maker held the key. Its
name and description are text the other side wrote. Trust is the **fingerprint**, eight groups of
four hex digits, which the operators compare by another channel.

### Rotation

`lever identity rotate` makes a new key; the UUID stays. **The old key is not kept.** Every stored
message signed by it then fails the broker's check: the page shows "Older messages are hidden:
they were signed with a key this instance no longer uses, or are no longer kept", no tool returns them, and the files are
not deleted. A reason to rotate is often a suspected leak, and an old key that still verified
would let its holder write history. A central server must pin the new card by hand; until it does,
the instance cannot connect.

`rotate`, `new` and `keep` take the identity's lock, which the broker holds for its whole life, so
they refuse with "a broker is running: run `lever stop` first". Run them with the instance
stopped, then `lever up`.

### A moved or copied state directory

The identity records the instance id of the state directory it was made in. When the two differ,
the broker turns chat off: "This state directory was moved or copied. Chat and agent messages are
off. Run `lever identity keep` if you moved it, or `lever identity new` if it is a copy."

- `lever identity keep` binds the identity to this directory (a move or a restore).
- `lever identity new` makes a new UUID and key (a copy). History signed by the old key is hidden,
  as after a rotation.

This catches a copy to another path on the same machine. **It does not catch a copy to the same
path on another host**: two copies then sign as one instance. A central server lets an instance
connect from one address at a time.

## Central

A central server keeps the chat of the instances it pins. Its operator starts it, on any host:

```sh
lever chat serve --config chat-server.yaml
lever chat card --config chat-server.yaml > relay.card.json   # the server's card; its fingerprint goes to stderr
```

`lever apply` never manages it. A systemd unit is enough:

```ini
[Unit]
Description=lever chat server
After=network-online.target

[Service]
ExecStart=/usr/local/bin/lever chat serve --config /etc/lever/chat-server.yaml
User=lever-chat
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

`chat-server.yaml`:

```yaml
listen: 0.0.0.0:7443            # IP:port; a host name is refused
state: /var/lib/lever-chat      # absolute: the server's identity and each instance's store
name: relay                     # the text of the server's own card
description: ""
instances:
  - card: home-lab.card.json
    fingerprint: "3f2a 91c0 77de 0b14 5a6e c2d1 08f3 e4b9"
    quota: {posts: 2000, bytes_mib: 16, rooms: 256, store_mib: 256}   # the defaults
```

Loading is strict: an unknown key fails, and so does a file another user can write. The server
pins 1 to 64 instances. Two cards with one UUID, or two with one key, fail the load, and so does a
card that carries the server's own UUID. A quota value of 0, or one left out, is the default:
2,000 posts and 16 MiB an hour, 256 rooms and a 256 MiB store for each instance. Past the posts
or bytes the server answers 429; past the rooms or the store it refuses posts for good (507).
Every accepted write uses quota, retries included. Each instance has its own store,
`<state>/store/<uuid>/`, bound to the key it was first pinned with: a later card that claims the
same UUID with another key cannot read the old history.

**Letting instances ask to connect.** Instead of (or besides) pinning every card in the file, the
operator can let an instance the server does not know connect and ask:

```yaml
requests: true      # an unknown instance may connect and send its card; instances: may then be empty
```

An instance whose `lever.yaml` pins this server but is not served yet connects, sends its identity
card, and waits. Until the operator approves it, it can read and post **nothing**: every route but the
request answers `403 pending`, and `lever doctor` and the broker's log say "waiting for the chat
server's operator to approve this instance (fingerprint to compare: ...)". The operator compares that
fingerprint with the one the instance's operator sent by another channel, and approves by typing it
(spaces and case do not matter): the request becomes an approved instance with its own store and the
default quota, and the instance is served from its next request. A refused request, or a revoked
instance, is remembered by its key and does not queue again until the operator forgets it. The server
keeps at most 64 requests for 7 days, and an unknown key holds at most 2 connections from one address
(16 in all). The requests, the approved instances and the refused keys are in `registry.json` in the
server's state directory (0600). The pins in `chat-server.yaml` stay: they are served from the start and
can only be removed by editing the file.

**Answering requests.** The server serves an admin socket, `<state>/admin/admin.sock` (0600 in a 0700
directory, only for the server's own user; nothing on the network reaches it). `lever chat admin`
talks to it on the server's host:

```sh
lever chat admin list --config chat-server.yaml                 # requests waiting, instances served
lever chat admin approve ID FINGERPRINT --config chat-server.yaml
lever chat admin refuse ID  --config chat-server.yaml           # it does not queue again
lever chat admin revoke ID  --config chat-server.yaml           # cut off now; its store is kept
lever chat admin forget ID  --config chat-server.yaml           # a refused or revoked one may ask again
```

The name and description in a request are the instance's own words, shown as text and not verified:
decide by the fingerprint. An instance pinned in `chat-server.yaml` cannot be revoked here.

**The admin web page.** The same operations as a page, with the instances' messages in shared rooms
readable. It is off until you set a loopback address in `chat-server.yaml`:

```yaml
admin_listen: 127.0.0.1:7444   # a loopback ip and port; no TLS
```

On the server's host, `lever chat admin web --config chat-server.yaml` prints
`http://127.0.0.1:7444/#<token>`; open it, and the page keeps the token for that tab only (the
fragment is not sent anywhere). The token is the file `admin-token` in the state directory, made at
the first start with `admin_listen` set (0600): treat the link like a password. From another machine,
tunnel: `ssh -L 7444:127.0.0.1:7444 server`. The page has Instances (requests, approve by the fingerprint
you compared, revoke, forget), Rooms (make a room, add instances and their agents, read its messages)
and Activity (each instance's posts and bytes in the last hour and the size of its store). It sends the
token as a header, never a cookie, answers only to the loopback names, refuses another origin, and
shows everything an instance wrote as text. Ten wrong tokens in a minute lock it for the rest of that
minute. The operator can read every message in a shared room here, as on disk.

**Shared rooms.** A room on the server that more than one of its instances may read and post in.
Nothing is shared by default: the operator makes a room, adds served instances to it and lists, for
each, the agents of that instance that may take part (people of an instance may always). Its id is
owned by the server, and its messages live in one store, `<state>/shared/` (1 GiB at most), apart from
the instances' own stores. Each message is signed by the instance that posted it, as ever.

```sh
lever chat admin room create ops --config chat-server.yaml            # prints the room id
lever chat admin room add ROOM INSTANCE planner coder --config ...    # which agents may take part
lever chat admin room remove ROOM INSTANCE --config ...               # closed to it at once
lever chat admin room delete ROOM --config ...                        # messages stay on disk
```

The server enforces who may touch the room and who may be named in it: a member reads every
message, posts only as itself, and names only listed agents (or people) of member instances; a
shared room takes no tier, no system message and no import, and another instance's agent starts
`pending` (only its own instance moves it). Up to 64 rooms, 16 members each, 32 agents each.
A member's name in a room is the instance's own words: tell members apart by instance id. One member that posts its whole hourly byte quota for days can fill the shared store for the others; the store's size is in the Activity numbers and `lever chat admin list`'s room list shows who is in.
`GET /v1/shared` gives a member the rooms it is in, with each member's public key, which is what its
broker checks a foreign signature against. This stage is the server only: no broker takes part in a
shared room yet.

The instance pins the server in `lever.yaml`:

```yaml
chat:
  server:
    url: https://relay.example.com:7443      # https://host[:port], no path
    card: pins/relay.card.json
    fingerprint: "9b07 1c2e …"               # from the server's operator, by another channel
```

At load, config reads the card (it may not be in the tree or reached through a symbolic link),
checks its signature, requires `kind: server`, and requires its fingerprint to equal the one in
`lever.yaml`. So swapping the card file changes nothing: the fingerprint in the config is the pin.
The broker refuses chat when the pinned card carries this instance's own UUID or key, and
`lever doctor`'s `chat server` row names it.

**The transport.** TLS 1.3 only, with a self-signed certificate on both sides made from each
side's identity key. The server accepts a client only if its key is a pinned instance's; the
instance accepts the server only if its key is the pinned server card's. There is no certificate
authority and no trust in host names. The pin is checked on every connection, a resumed one too.
The handshake must finish in 10 s, and each address (an IPv4 address or an IPv6 /64) may hold at
most 8 handshakes that have not proved a key yet. An instance holds at most 4 connections, from
one address at a time. Every route needs a pinned key, the server's hello included.

**The broker never falls back.** While the central server cannot be reached, nothing is posted
or delivered, and the broker tries again with a backoff of 1 s to 30 s. It never uses a local
server instead, and a local instance never uses a central one.

### What a central server's operator can see and do

- **Read** every message of every room of the instance, and the logins of the people who post,
  read or are addressed. There is no end-to-end encryption.
- **Drop, delay, hide or reorder** messages, and **stop all chat** for the instance. Chat fails
  closed. This includes the messages between the manager and its workers: while the server is
  down, no agent can message another.
- **Lie about delivery states, read marks and unread counts.** They are the server's own records
  and carry no signature. Nothing in the broker decides anything by them: no delivery, permission
  or wake reads them from the server.
- **Learn** when the instance is online.

It cannot forge or change a message, add a member to a room, or cause a delivery.

`lever doctor`'s `chat server` row says this for a central server, with its host and fingerprint.
Keep the server's address out of every agent's egress: an agent that could reach it could spend
its handshake slots. Use a central server only to keep an instance's chat on another host.

## Changing the server

`chat.server` can be changed at any time. **Nothing is moved.** History stays on the server that
held it, and the rooms start empty on the new one. `lever up` and `lever apply` print "the chat
server changed (was X, now Y): history stays on the old server, and the rooms start empty on this
one", and `lever doctor`'s `chat server` row shows the change for 7 days. There is no tool to move
history.

## Doctor

- `chat server`: local, with the store's path; or central, with the host, the fingerprint and what
  its operator can see and do; a recent change of server; a pinned card with this instance's own
  UUID or key (a failure).
- `chat`: whether the running broker has chat on, when the server last answered, answers that
  broke the protocol, and the messages read from the server that failed their checks, by room.
- `message store`: the local store directory is yours and not writable by group or others.
- `room book`: the rooms made on the page ([remote access](/remote-access/#rooms-made-on-the-page)).

## See also

- [Remote access](/remote-access/): rooms, mentions and the chat page.
- [Contacts in rooms](/contacts-in-rooms/).
- [Security model: the chat server and the web side](/security-model/chat-and-web/).
- [CLI reference](/reference/cli/): `lever chat serve`, `lever identity`.
