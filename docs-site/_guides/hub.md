---
title: "A hub"
nav_order: 5.815
permalink: /hub/
---
# A hub

A **hub** is an instance with no jail: a `lever.yaml` with a top-level `hub: {}` runs as one
foreground service, `lever hub serve` (with `chat.serve`, it starts its chat server as a child
process), on a host with no VM, no podman, no image, no manager, no
agents and no Claude credential. It does two things:

- **It runs the central chat server** (`chat.serve`) that several instances share, so their rooms
  can hold agents and people of more than one instance ([the chat system](/chat-server/#central)).
- **It serves a chat page for its operators**, where they make rooms with agents of the instances it
  serves and talk to those agents.

Nothing an agent controls runs on that host. An instance with agents never runs a chat server for
others: `chat.serve` needs `hub:`.

An agent's terminal, activity and lifecycle stay on its own instance's page. The hub's page
links to them: see [Links to an instance's own page](#links-to-an-instances-own-page). Showing them
inside the hub's page is planned and not built yet.

## What runs

One service, `lever hub serve [CONFIG]`, in the foreground, for a service manager (with `chat.serve`,
the chat server runs as its child process):

- **The hub's broker**: the hub's identity and signing key, the records of the rooms made on its
  page, and the feed of the rooms it shares with other instances. It listens only on
  `.lever-state/operator.sock` (0600, in the 0700 state directory), with the routes of the chat
  page's rooms and nothing else.
- **The chat server child**, with `chat.serve`: the same child an instance's broker runs
  (`lever broker chat`, a hidden command), with the same [sandbox](/chat-server/#the-sandbox-of-the-chat-server-child).
  `lever hub serve` binds its two listeners and hands them over: `.lever-state/chat.sock`, through
  which the hub's own broker reaches it, and the TCP address of `chat.serve.listen`, for the instances
  it serves. It restarts the child with a backoff of 1 s to 30 s. Where the child's seccomp filter is
  in force the listeners outlive a restart; without it, each start gets new listeners.
- **The chat page**: one TCP listener on `127.0.0.1:<remote.port>` (default 8445), for the
  authenticating front. The address is loopback in code, whatever the config says. The page has no
  agents of its own: every agent, terminal, voice, spawn and lifecycle route answers 404. The files of messages work
  as on an instance's page, with `remote.files`. The
  notification routes answer 404 unless `remote.push` is on.
- **With `remote.push`, outgoing connections** to the push services of the browsers
  ([Notifications](#notifications)). Without it the hub connects out to nothing but, with a central
  `chat.server`, that server.

There is no backend, no jail or admin listener, no `/llm` proxy, no capability or tool surface, no
tool supervisor, no usage meter, and no CA or broker key.

The process exits non-zero on any failure, for the service manager to restart it:

- chat is off: `hub: chat is off: <reason>; a hub serves nothing without it` (the identity is held
  by another command, the state directory was moved or copied, the server's card did not load);
- the chat state is of another format: refused before chat starts, with a line that names
  what to move out of the state directory;
- the broker or the page's listener stops;
- another `lever hub serve` holds the directory (one hub runs per directory);
- the state directory is a symbolic link, is open to other users, or holds anything a hub does not
  write (an instance's `ca.key`, `broker.key`, `runtime/`, `directive.sock`);
- the config is not a hub, or fails to load.

SIGTERM stops every part and exits 0.

## The config

```yaml
name: relay
hub: {}
chat:
  serve:
    listen: 100.64.0.5:7443              # one literal address of this host and a port
    instances:
      - instance: "<an agent instance's id>"
        card: lab.card.json              # lever identity card, on that instance
        fingerprint: "<its fingerprint, from its operator by another channel>"
        name: lab
        url: https://lab.example.com     # optional: that instance's own page
        frames: true                     # optional: show its agents' terminals in place
remote:
  enabled: true
  base_url: https://relay.example.com
  allowed_users: [you@example.com, {login: other@example.com, handle: other}]
```

- **Only `name`, `description`, `hub`, `chat` and `remote`.** Any other top-level key fails the load,
  naming it and its line (`manager:`, `backend:`, `tree:`, `workers:`, `broker:` and every key added
  later). The file itself may not be a symbolic link. `hub:` takes no settings: write `hub: {}`; `hub:` with no value, `hub: true` or a key under it
  fails.
- **`chat`** sets exactly one of `serve` (this hub runs the central chat server) and a central
  `server` (url, card, fingerprint: the hub's page on another hub's server). With `serve`,
  `chat.serve.instances` are the hub's pins and `chat.instances` is refused; with a central `server`,
  `chat.instances` pins the instances whose rooms the page shows. `join` is refused: a hub has no
  agents. The cards are absolute after resolution (relative to `lever.yaml`), with no `..`, and not
  symbolic links.
- **`chat.serve.listen`** is one literal IP address of the host and a port: no unspecified address,
  no host name, and not the page's own address. Use the address the served instances reach the hub
  by (a tailnet or LAN address). On a loopback address `lever doctor` warns: the agent containers of
  an instance on the same host may reach it (they still fail the handshake without a pinned key).
- **`chat.serve.instances`**: at least 1 and at most 64 (an empty list fails the load), each with its card and fingerprint, an optional `name` (the
  hub's label for it on its page), an optional `url` (its own page, below), an optional `frames` (below), an optional `wake` ([below](#waking-an-instance-that-sleeps)) and an optional `quota`
  ([quotas](/chat-server/#on-the-hub)). This list is the only way in: there are no connection requests.
- **`remote`** must be enabled. Only `enabled`, `port`, `base_url`, `allowed_users`,
  `identity_header`, `bind`, `push` and [`files`](/remote-access/#files-in-the-chat) are allowed; every other key (`voice`,
  `room_contacts`, `labels_file`, `agent_messages`, `allow_wildcard_bind`, `trust_forwarded_host`) is
  refused. `bind` must be a loopback address. Every `allowed_users` entry is an operator login, with an
  optional `handle`: a hub has no agents, so it has no contacts.
- **`lever.yaml` may belong to you or to root**, and must not be writable by group or others: it
  names the logins that act as the hub's operators. Root-owned and read-only to the hub is the
  layout below.

The full key list is in the [config reference](/reference/config/#hub).

### An instance that uses the hub

On each instance the hub serves:

```yaml
chat:
  server:
    url: https://relay.example.com:7443
    card: pins/relay-server.card.json     # lever identity card --server, on the hub
    fingerprint: "<the server card's fingerprint>"
  instances:
    - instance: "<the hub's id>"
      fingerprint: "<the hub's own fingerprint: lever identity show, on the hub>"
      name: relay
      join:
        agents: [lab]                     # the agents the hub's operators may talk to (lab: this instance's name, for its manager)
        operators: [you@example.com]      # the hub's logins that count here as an operator
        max_rooms: 16
        wake: false
```

The hub has two cards: its **server card** (`lever identity card --server` writes it, `lever identity
show --server` prints it with its fingerprint), which every instance pins as `chat.server`, and its
**own card** (`lever identity show` prints it with its fingerprint), which an instance pins in
`chat.instances` to take part in the rooms the hub's operators make. `lever identity show --hub` on the
hub prints the `chat.instances` entry above, with `agents` empty for the instance's operator to fill
in: the instance's own `name` for its manager, the names of its workers, `template:<name>` for every
agent spawned from a template, or `"*"` for every agent, those spawned later included
([patterns](/chat-server/#joining-another-instances-rooms)). For each agent
`join.agents` lists the instance owns a `remote` room with that agent and the
`join.operators` logins, which the hub's page lists
([operators of another instance](/chat-server/#operators-of-another-instance)).

### Naming an agent

A hub has no agent of its own, so every agent in its rooms is of another instance. `@planner` reaches the
one agent of that name in the room; when two instances have a `planner` there, write `@planner@acme`, with
the pin's `name` (or the first 16 hex digits of the instance's id). The page's list after `@` offers the form
that works ([the rule](/chat-server/#rooms-with-other-instances)).

### Links to an instance's own page

Give a pinned instance a `url` (`chat.serve.instances[].url`, or `chat.instances[].url` with a central
`server`): the `https://<host>[:<port>]` its own chat page is served on, with no path. In a room's
**Members**, an operator then finds **Open page** beside that instance's name, to `<url>/lever/chat`, and
under each of its agents (click the agent) **Terminal**, to `<url>/lever/go/<agent>/terminal`, and
**Open on** followed by the instance's name (its id's first 16 hex digits when the pin has no `name`), to
`<url>/lever/go/<agent>/chat`. When you have a chat with that agent alone on this page, **Chat** opens it
instead, and its Terminal tab holds the same link to the terminal. A click on a link
opens the "This link leaves Lever" dialog, which names the address and the instance; its Open goes
to a new tab with no opener and no referrer. You sign in there with your login on that instance, and
its page offers the terminal, activity and lifecycle buttons as usual.

- The address comes from this hub's `lever.yaml` only, never from a room, a record or a message. The
  agent list gives it to operators only.
- A member whose instance has no `url` shows the note "no address configured for this instance"; an
  unverified member shows no link.
- The hub never calls the instance: it does not know whether the instance is up or whether you can
  sign in there. An agent's state on the hub's page is only what its messages' delivery states say.
- An agent instance's own page does the same for the agents of other instances in its rooms with other instances,
  with `chat.instances[].url`.

`lever doctor` adds a `peer addresses` row that lists the addresses and the pins with none.

### An agent's terminal in place

With `frames: true` on a pin that has a `url`, the page also shows that instance's agents in place. In a
chat with one agent of it, a wide screen has the agent's terminal in a column
[beside the chat](/remote-access/#the-chat-page), and the **Terminal** tab shows it full size, where
**Details** adds its state, model, context, tokens today and restarts.
In a room with more members, **Watch here** under the agent's name does the same.

It is **watch only** unless the instance also sets `hub_typing` ([below](#typing-from-the-hubs-page)). A
link beside it leads to the instance's own page, where you can always type.

Both sides must agree, and both are off by default:

```yaml
# the hub's lever.yaml
chat:
  serve:
    instances:
      - {instance: "<id>", card: lab.card.json, fingerprint: "<fp>", name: lab, url: "https://lab.example.com", frames: true}
```

```yaml
# the instance's lever.yaml
remote:
  hub_origins: ["https://relay.example.com"]   # the hub's page, exactly
  # hub_typing: true                           # also type from there; read the risk below first
```

- The browser loads the frame from the instance itself, with **your login there**. The hub carries none of
  it, reads none of it, and gains no access to the instance.
- Sign in at the instance once if the frame is empty or refused: the page cannot tell why a frame shows
  nothing. A front that signs people in with a cookie often does not send it inside another site's page
  (a `SameSite` cookie, or a browser that blocks third-party cookies). Then only the link works. A front
  that knows you by your network, as `tailscale serve` does, needs nothing.
- With the hub's page on a public address and the instance on a private one, the browser may refuse the
  frame too (a page on the internet that reaches into a local network).
- The instance must be served at the root of its host name: `url` has no path. Its `lever doctor` has a
  `remote frames` row that lists the origins and warns about a path.
- An agent instance's page does the same with `chat.instances[].frames`. A hub has no agents, so
  `remote.hub_origins` and `remote.hub_typing` are refused on it.
- What a frame can and cannot do: [the security model](/security-model-chat-and-web/).

#### Typing from the hub's page

`remote.hub_typing: true` in the **instance's** `lever.yaml` lets you type in its terminals from the pages
in `hub_origins`. The hub cannot turn it on. Press **Start typing**; the first click after you come from the
chat only selects the terminal, so press it twice. Click anywhere else and the keyboard is given back.

**The risk.** Whoever controls the hub's page decides what is drawn around and over the frame. They cannot
read the terminal or send a key to it themselves, but they could trick you into clicking and typing in it
when you think you are doing something else. A key in an agent's terminal can run anything in its
container. Turn it on only if you trust the hub's host as much as the instance's own.

### The chat inside another page

A page of your own, such as a dashboard, can show the chat beside its own content. Name its address on the
instance or the hub whose chat it shows:

```yaml
remote:
  chat_origins: ["https://work.example.com"]   # the other page's address, exactly
  # chat_writing: true                         # also write from there; read the risk below first
```

| Frame this address | It shows |
|---|---|
| `<base_url>/lever/embed/chat` | The list and the rooms |
| `<base_url>/lever/embed/chat/<instance id>/<agent>` | Your chat with that agent alone, with no list |

- `<instance id>` is the agent's instance (`lever identity show`). On a hub's page it may be any instance the hub
  serves. Only a room of you two counts: a room anyone else reads never shows here. With no chat yet,
  the frame says so and shows it when it comes.
- The frame is for operators, with **your own login** at the chat, not the other page's. A contact is refused. The
  other page gets no message out of it: it cannot read the frame.
- It is the chat without notifications, dictation, files to send, and the controls for rooms and
  agents. A file opens in a new tab.
- **Terminals:** the list and the rooms show the terminal of another instance's agent in place, as
  [the hub's own page does](#an-agents-terminal-in-place). The browser asks that instance about every page
  around the terminal, so its `remote.hub_origins` must list **both** the chat's page and the other page. Both may then also
  type in it if that instance has `remote.hub_typing`. The terminal of an agent of the chat's own instance, or of an instance
  without `frames`, opens in a new tab, while that agent waits for an answer.
- The frame of one agent's chat shows no terminal. For one beside it, let the other page frame it from the agent's own
  instance (`remote.hub_origins`).
- A link to one of the `chat_origins` opens in the whole window, any other in a new tab.
- The frame stays empty when your login does not reach it: see the notes on sign-in
  [above](#an-agents-terminal-in-place). Give the other page an ordinary link to `<base_url>/lever/chat` too.
- `lever doctor` has a *chat frames* row with the addresses.

#### A mark for unread messages

The other page can show a mark of its own while you have unread messages. It holds `<base_url>/lever/embed/unread`, an
empty page, in a hidden frame, and gets a message from it:

```js
// For <iframe id="lever-unread" hidden src="https://chat.example.com/lever/embed/unread"></iframe>,
// in a script that stands before it.
addEventListener('message', (e) => {
  const frame = document.getElementById('lever-unread');
  if (e.origin !== 'https://chat.example.com' || !frame || e.source !== frame.contentWindow) return;
  if (e.data.type === 'lever-unread') showMark(e.data.unread); // true or false
});
```

- The message is `{type: "lever-unread", unread: true}`, or `false`. It comes when the frame has loaded, within about two seconds
  of a change, and again every 30 seconds while the page shows, so the same value can come twice.
- **It says nothing else:** no number, room, name or text. Only the `chat_origins` get it.
- With no login at the chat, or while the chat cannot be reached, no message comes. Show no mark before the first one, and keep the last
  value after it.
- It is for operators, as the framed chat is. The unread messages are those the chat page itself counts for you.

#### Writing from the other page

By default you can only read in the frame. With `remote.chat_writing: true` the message box is there too.

**The risk.** Whoever controls the other page decides what is drawn around and over the frame. They cannot read
the chat or send a message themselves, but they could trick you into typing and pressing Send when you think you
are doing something else, and an agent acts on what you send. Turn it on only if you trust that page's host as
much as the chat's own.

### Waking an instance that sleeps

An instance on a host that suspends gets no messages until something wakes that host. Give its entry a
`wake` command, and the hub runs it when a message waits:

```yaml
# the hub's lever.yaml
chat:
  serve:
    instances:
      - instance: "<id>"
        card: lab.card.json
        fingerprint: "<fp>"
        name: lab
        wake:
          command: [/usr/local/bin/wake-host, lab]
          min_interval: 5m          # the default; 1m to 24h
```

- **When it runs.** A message for an agent of that instance has waited 15 seconds, unread, and the instance
  has not called the chat server for a minute. A running instance calls at least every 30 seconds. So the
  command runs about 20 seconds after a message to a host that has been asleep, and up to a minute later
  when the host has only just gone to sleep. A message to people only, or to agents of other instances,
  wakes nothing.
- **How often.** At most once per `min_interval`, counted from the start of the last run (over a restart of
  the hub too), and never while a run is still going. If the message still waits after that, the command
  runs again, until the last message is 10 minutes old. So with a `min_interval` above 10 minutes, a
  message that comes soon after a run may expire with no other run. A restart of the hub forgets which
  messages wait: one stored just before it wakes nothing until the next message.
- **What it is.** One program by its absolute path, and its arguments, as `lever.yaml` has them. No shell
  runs it and nothing is filled in, so write the instance's name yourself. It learns nothing of the message,
  the room or who wrote. It runs as the hub's user in `/`, with `PATH`, `HOME`, `USER`, `LOGNAME`, `LANG`,
  `TMPDIR` and `TZ` of the hub's environment, and is stopped after 30 seconds.
  What it leaves in the background is ended with it.
- **Who can cause it.** Anyone who can post to an agent of that instance, so make the command harmless to
  repeat.
- **Delivery does not change.** The message waits on the server, and an instance that first sees it more
  than 10 minutes late marks it expired and does not deliver it. The host must be up by then.

Let the command ask a service that may wake the host, rather than have the hub do it. For example, a
script, owned by root and not writable by the hub:

```sh
#!/bin/sh
# /usr/local/bin/wake-host <name>
exec /usr/bin/curl -fsS --max-time 20 -X POST "http://127.0.0.1:9120/wake/$1"
```

The [systemd unit](#the-unit) below confines this command as it does the hub: it cannot gain rights (no
`sudo`), write outside the state directory or see `/home`.

Each run and how it ended is in `broker.log`, without the command's output. `lever doctor` has a `wake
commands` row with the last run of each, and warns when it failed.

### Notifications

`remote.push` works as on an instance, off by default ([Notifications](/remote-access/#notifications)
has the rules, and what the push services learn):

```yaml
remote:
  push:
    enabled: true
    subject: mailto:you@example.com
```

Restart the service after a change. A hub's page tells a login about messages in its rooms, and about an
agent there that waits for an answer in its terminal or whose Claude login is refused. There is no "waiting for you" notification, since a hub has no
agents of its own. Most rooms on a hub belong to another
instance, and such a room notifies once before the login first opens it.

A person who uses both the hub's page and an instance's page has a login on each, and each page notifies
for its own. In a room the person is in under both logins, a device with both turned on gets two. Turn
notifications on, on each device, on the page you use for that room, normally the hub's.

The notification store holds at most 1 MiB: enough for five logins that each follow about 500 rooms, and
for many more with fewer. When it is full, turning on another device is refused.

To turn push off, set `enabled: false`, remove `.lever-state/push/` and restart the service: `lever hub
serve` refuses the directory while push is off. Every device must then turn notifications on again if
you turn push back on.

## The state directory

`.lever-state/` beside `lever.yaml`, 0700, the hub's user's:

| Entry | What it is |
|---|---|
| `conversation.lock` | Held by the running hub for its whole life. |
| `operator.sock` | The broker's socket for the page (0600). |
| `broker.pid`, `remote.pid` | The hub's process id. |
| `broker.log` | The broker's log. `lever hub serve` itself logs to standard error (the journal, under systemd). |
| `remote-audit.jsonl` | One line per page request: login, route, decision. |
| `remote-grants.json` | The logins `lever hub serve` admitted at its start. |
| `identity/`, `instance-id.json` | The hub's identity (key 0600), its `retired.json` and `pins.json`, and with `chat.serve` the server key in `identity/server/`; the id of this directory. |
| `chat-records/` | The records of the rooms made on the page, and of other owners' rooms it reads. |
| `chat-operator-seen.json`, `chat-server-used` | The operator record; the chat server last used. |
| `push/` | With `remote.push` only, 0700: the push key (`vapid.key`), the devices (`subscriptions.json`) and the last send result (`status.json`), each 0600. |
| `chat/`, `chat.sock`, `chat.sock.lock` | With `chat.serve`: the chat server's store, format file, log and state; its socket and the socket's lock. |

Anything else in it is refused at start, with the entry named. Back it up as a whole: the store holds
the messages of every instance the hub serves.

## Deploying on a host with no VM

### The user and the layout

**Run the hub as its own system user**, `lever-hub` below, never root (`lever hub serve` refuses
root, and `lever doctor` fails its `hub state` row as root):

```sh
sudo useradd --system --home-dir /var/lib/lever-hub --shell /usr/sbin/nologin lever-hub
sudo install -d -o root -g root -m 0755 /var/lib/lever-hub
sudo install -d -o lever-hub -g lever-hub -m 0700 /var/lib/lever-hub/.lever-state
sudo install -o root -g root -m 0644 lever.yaml /var/lib/lever-hub/lever.yaml
sudo install -o root -g root -m 0644 lab.card.json /var/lib/lever-hub/lab.card.json
```

`lever.yaml` and the cards are root's and read-only to the hub, so a compromised hub cannot add itself
a login or a served instance. Only `.lever-state/` is the hub's.

### The unit

This unit has **not been run on a real systemd host by lever's own tests**: `make test-hub-e2e` runs
the hub as a plain process. Run it once on your host before you rely on it: start it, make a room on
the page with an agent of a served instance, post, restart the service, and check that the room and
its messages are still there and `lever doctor` passes. If a setting is refused by your systemd
version, remove only that setting and say so in your notes.

```ini
# /etc/systemd/system/lever-hub.service
[Unit]
Description=lever hub (central chat server and chat page, no agents)
After=network-online.target
Wants=network-online.target

[Service]
User=lever-hub
Group=lever-hub
ExecStart=/usr/local/bin/lever hub serve /var/lib/lever-hub/lever.yaml
Restart=always
RestartSec=5
UMask=0077
NoNewPrivileges=yes
CapabilityBoundingSet=
AmbientCapabilities=
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ProtectProc=invisible
RestrictNamespaces=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
ReadWritePaths=/var/lib/lever-hub/.lever-state
MemoryMax=256M

[Install]
WantedBy=multi-user.target
```

`ProtectSystem=strict` makes the whole file system read-only to the hub but its state directory, so
the config and the cards stay as root wrote them. The chat server child runs in the same unit, under
the same user, with its own sandbox inside it. `MemoryMax` covers both processes; the hub alone was
measured at about 33 MiB, the child was not: watch the journal for a kill at the limit, and raise it
for a busy hub. If the journal shows a kill after you turn push on, raise it too: lever's tests send to a
push service with no TLS, so its cost is not in that number. Read `VmHWM` in the hub's
`/proc/<pid>/status` once after a real notification.

`remote.push` needs no change to the unit: it already allows `AF_INET` and `AF_INET6`, the DNS settings
and CA certificates are readable, and `push/` is under `ReadWritePaths`. An egress firewall must let the
hub's user look up names and reach `fcm.googleapis.com`, `*.push.apple.com`,
`updates.push.services.mozilla.com` and `*.notify.windows.com` on port 443.

### First start

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now lever-hub
cd /var/lib/lever-hub
sudo -u lever-hub lever identity show --server   # the server card's fingerprint: every instance pins it
sudo -u lever-hub lever identity card --server > ~/relay-server.card.json   # into your own home directory
sudo -u lever-hub lever identity show --hub      # the chat.instances entry for the instances
```

The hub makes its identity and its server key at its first start. Send the server card and both
fingerprints to the operators of the instances by another channel. An instance in
`chat.serve.instances` is served from its first connection: there is no approval step. To add or
remove an instance, edit `chat.serve.instances` and restart the service; a removed instance's
connection ends with the restart.

### The front

Publish the page with the authenticating front, on the same host. `lever remote status` prints the
command, for Tailscale:

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8445
```

The front must **overwrite** the identity header (`Tailscale-User-Login` by default), never append to
a value the client sent ([non-Tailscale fronts](/remote-access/#non-tailscale-fronts)). The chat
server's own TCP listener needs no front: it speaks TLS with pinned keys.

### Only the front reaches the port

**A loopback port is reachable by every local user and process** of the hub's host. Whoever
connects to it and sets the identity header is that login: it reads and posts in every room the hub's
operators read, and makes and deletes the hub's rooms. **Any process that can send the login header to
the hub's loopback proxy speaks as operator to every agent in every instance's `join.agents`; its
messages are queued, appear in `chat_history`, and wake the agent where `wake` is on.** On Linux, limit
the port to the front's user with nftables. With `tailscaled` running as root, and the hub's own user
allowed so that `lever doctor` can load the page:

```
# /etc/nftables.d/lever-hub.nft, included from /etc/nftables.conf
table inet lever_hub {
  chain output {
    type filter hook output priority filter; policy accept;
    # Only root (tailscaled) and lever-hub may connect to the hub's page.
    oif "lo" tcp dport 8445 meta skuid != { 0, 990 } counter drop
  }
}
```

Put the hub user's id (`id -u lever-hub`) in place of `990`, the port of `remote.port` in place of
8445, and the front's user id in place of 0 if your front is not root. Load it (`sudo nft -f
/etc/nftables.d/lever-hub.nft`) and check it: `sudo -u nobody curl -s -m 5 -o /dev/null -w
'%{http_code}\n' http://127.0.0.1:8445/lever/chat` must print `000` (no connection within 5 s), and
the page must still load through the front. Like the unit, **this rule is not run by lever's tests**: check it once on your host.
Without it, run nothing untrusted on the hub's host. A page listener on a Unix socket, which only
the front's user can reach, is the lasting fix and is not built yet.

### Check it

```sh
cd /var/lib/lever-hub && sudo -u lever-hub lever doctor
```

`lever doctor` in a hub's directory needs no `limactl` or `podman`. Its rows: `hub config` (the
config is yours or root's, not writable by others), `hub state` (the state directory is 0700 and
yours, the identity key 0600, nothing a hub does not write, not root), `chat state` (the chat state's
format, or the refusal of another format), `hub` (the process runs and its operator socket is
0600), `remote access` (the page loads through the listener with the first login), `remote exposure` (a
loopback listener; it fails on anything else), `push` (off, or on with its key, the devices per login and
the last send result), `chat server` (with `chat.serve`: the listener and the
instances served), `peer addresses` (when a pin has a `url`), `chat sandbox`, `chat server child`, `chat keys` and `chat` (the broker has chat on,
and what it dropped). `lever remote status` shows the process, the listener and the front command.

### Upgrade

Replace the binary, `sudo systemctl restart lever-hub`, then `lever doctor` as above. There is no
image and no `lever init` or `reload` step. The rooms, the identity and the server key survive a
restart. **Upgrade the hub and every instance it serves together** when the chat protocol changes:
the changelog says so, and a server and a client of different protocols refuse each other.

## Commands on a hub

| Command | On a hub |
|---|---|
| `lever hub serve [CONFIG]` | Runs it. |
| `lever doctor` | The hub's rows (above), with no backend. |
| `lever identity show [--hub \| --server]`, `card [--server]`, `check` | As on any instance; `--server` is the chat server card. |
| `lever identity rotate [--forget \| --server]`, `new`, `keep`, `records`, `pins --forget` | With the service stopped: the running hub holds the identity's lock, and they refuse with "the hub is running: stop its service first". `lever identity pins` without `--forget` only prints, and works while the hub runs. |
| `lever remote status` | The process, the listener, the front command. |
| `lever start`, `apply`, `reload`, `stop`, `destroy`, `health`, and every other command that reads `lever.yaml` as an instance | Refused in one line: a hub has no jail, manager or agents. Nothing reaches a backend. Stop or restart the service instead. |

## Security

- **The identity header is the login.** See [the front](#only-the-front-reaches-the-port): whoever
  reaches the listener without the front is any login, on the hub and, as operator, to every agent in
  every instance's `join.agents` (queued, in `chat_history`, and woken where `wake` is on). The
  listener is loopback in config and again in code; the firewall rule is what keeps other local users
  off it.
- **Every login of a hub is an operator**, and every operator may make and delete the hub's rooms and
  read every room the hub owns or is shown. There is no narrower tier on a hub. List only the people
  who should have that.
- **The hub reads every served instance's messages.** Its chat server stores them, and there is no
  end-to-end encryption. It cannot forge a message of an instance a reader pins, add a member to
  another owner's room, or bring back a deleted room ([what a central server can
  do](/chat-server/#what-a-central-servers-operator-can-see-and-do)).
- **A compromised hub** (its process, its state directory or its key) speaks for every login the agent
  instances list in their pin's `join.operators`, to the agents in `join.agents`, and with `wake: true`
  can start them. An entry `template:<name>` or `"*"` includes agents that do not exist yet. List few
  operators and few agents, and keep `wake` off unless needed.
- **The chat server child is sandboxed** apart from the hub: it holds the server key and the store,
  not the hub's identity key. On a host without Landlock its file access is not confined (the seccomp
  filter, on Linux amd64 and arm64, still refuses new sockets and processes), so a fault in it reaches
  every file the hub's user can reach, the hub's identity key and the push key and devices included ([the sandbox](/chat-server/#the-sandbox-of-the-chat-server-child)).
- **With `remote.push` the hub connects out**, only to the four push services, on 443, at public
  addresses; a device's address is checked when it subscribes and again at each send. A push carries a
  room id, encrypted for the device. An instance that floods its rooms gets at most 10 notifications a day
  to a login from rooms the login has not opened, and a login at most 6 a minute in all. Whoever takes
  `push/` can make the devices in it show "New message", also with the name of a room or agent the login
  can see, but no text of their own: remove `vapid.key` and restart,
  and every device turns notifications on again. A local process that reaches the page's port can add
  or push out a login's devices, as it can do everything else that login can.
- **What a hub refuses** is in its config (every key that could start, mount, feed or give a credential
  to an agent) and in its code (no jail, admin or `/llm` listener, no runtime, no tool supervisor), so
  "nothing agent-controlled runs on this host" holds of the process itself.

See [the chat server and the web side](/security-model/chat-and-web/) for the rest of the model.
