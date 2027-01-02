---
title: "A hub"
nav_order: 5.815
permalink: /hub/
---
# A hub

A **hub** is an instance with no jail: no VM, no agents and no Claude credential, only one service,
`lever hub serve`. Use one when you have several instances. It does two things:

- **It runs the central chat server** that they share, so a room can hold agents and people of more than
  one instance ([the chat system](/chat-server/#central)).
- **It serves one chat page** where its operators talk to the agents of all of them.

Nothing an agent controls runs on that host. An agent's live output, buttons and lifecycle stay on its own
instance's page. The hub's page [links to them](#links-to-an-instances-own-page), and can show an
agent's [terminal in place](#an-agents-terminal-in-place).

To set one up: write [the config](#the-config), [deploy it](#deploying-on-a-host-with-no-vm), then
[connect each instance](#an-instance-that-uses-the-hub).

## What runs

`lever hub serve [CONFIG]` runs in the foreground, for a service manager. It holds the hub's own broker (on a
Unix socket), the chat page on `127.0.0.1:<remote.port>` (8445 by default) and, with `chat.serve`, the chat
server as a [sandboxed](/chat-server/#the-sandbox-of-the-chat-server-child) child on `chat.serve.listen`. It
connects out only to the [push services](#notifications), when those are on, and to a central
`chat.server`, when it uses another hub's.

It exits non-zero on any failure, so that the service manager restarts it. The last line on standard error says why.
The ones that a restart does not cure:

- `hub: chat is off: <reason>`: for example, the state directory was moved or copied
  ([after a copy](/chat-server/#a-moved-or-copied-state-directory));
- the state directory is a symbolic link, is open to other users, or holds something a hub does not write. The
  line names the entry;
- another `lever hub serve` runs on the directory;
- it runs as root.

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

- **Only `name`, `description`, `hub`, `chat` and `remote`** may be set. `hub:` takes no settings: write `hub: {}`.
- **`chat.serve.listen`** is one IP address of the host and a port: the address the instances reach the hub by, such
  as a tailnet or LAN address.
- **`chat.serve.instances`** are the only instances that can connect. `lever identity card`, on the instance, writes
  its card. Get the fingerprint from its operator by another channel.
- **To use another hub's server instead**, set `chat.server` and `chat.instances` in place of `chat.serve`.
- **Every login is an operator.** A hub has no contacts.
- **`remote`** takes `enabled`, `port`, `base_url`, `allowed_users`, `identity_header`, a loopback `bind`, `push`,
  [`files`](/remote-access/#files-in-the-chat), `chat_origins` and `chat_writing`.
- **`lever.yaml` and its directory** must be yours or root's, and not writable by others.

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

The hub has two cards. Every instance pins the **server card** as `chat.server`. An instance pins the hub's **own card** in
`chat.instances` to take part in rooms made on the hub's page. `lever identity show --hub`, on the hub, prints that
`chat.instances` entry, with `agents` empty for the instance's operator to fill in
([what it may hold](/chat-server/#joining-another-instances-rooms)).

Run `lever apply` on the instance. Each agent in `join.agents` then shows on the hub's page as a direct chat for the logins
in `join.operators` ([what they may do](/chat-server/#operators-of-another-instance)).

### Naming an agent

Write `@planner`, or `@planner@lab` when two instances have a `planner` in the room: `lab` is the pin's `name`. The
page's list after `@` offers the form that works ([the rule](/chat-server/#rooms-with-other-instances)).

### Links to an instance's own page

Give a pinned instance a `url`: the `https://<host>[:<port>]` of its own chat page, with no path. In a room's
**Members**, an operator then has **Open page** beside the instance's name, and **Terminal** and **Open on** the
instance under each of its agents. They open in a new tab, after a question that names the address. You sign in there with
your login on that instance.

The hub never calls that address, so it cannot tell whether you can sign in. The states it shows for agents are what
each instance reports through the chat server. "no address configured for this instance" means that the pin has no
`url`. The `peer addresses` row of `lever doctor` lists them.

On an agent instance, `chat.instances[].url` does the same for the other instances it pins.

### An agent's terminal in place

With `frames: true` on a pin that has a `url`, the hub's page shows the terminals of that instance's agents. In a chat with
one agent, it is a column [beside the chat](/remote-access/#the-chat-page) on a wide screen, and full size on the
**Terminal** tab, where **Details** adds its state, model, context and tokens. In a room with more members, use **Watch
here** under the agent's name.

It is **watch only** unless the instance also sets `hub_typing` ([below](#typing-from-the-hubs-page)).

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

The browser loads the terminal from the instance itself, with **your login there**. The hub reads none of it and gains no
access to the instance ([what a frame can do](/security-model/chat-and-web/)).

**When the frame is empty or refused**, the page cannot tell why. Look at these:

- You are not signed in at the instance: open its page once.
- Its front signs people in with a cookie, and the browser does not send it inside another site's page. Then only the
  link works. `tailscale serve` needs no cookie.
- The hub's page is on a public address and the instance on a private one: the browser may refuse that.
- The instance is served under a path: `url` has none. See the `remote frames` row of its `lever doctor`.

An agent instance's page does the same with `chat.instances[].frames`.

#### Typing from the hub's page

`remote.hub_typing: true` in the **instance's** `lever.yaml` lets you type in its terminals from the pages in
`hub_origins`. The hub cannot turn it on. Press **Start typing** twice when you come from the chat: the first click only
selects the terminal. A click anywhere else gives the keyboard back.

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

- `<instance id>` is the agent's instance (`lever identity show`). On a hub it may be any instance it serves. The frame
  shows only a chat of you two.
- The frame is for operators, with **your own login** at the chat. The other page cannot read it.
- It has no notifications, no dictation, no files to send, and no controls for rooms and agents. A file opens in a new
  tab.
- **Terminals of another instance** show in place, as [on the hub's own page](#an-agents-terminal-in-place), if that
  instance's `remote.hub_origins` lists **both** the chat's page and the other page. With `remote.hub_typing`, both can
  then type. Other terminals open in a new tab.
- The frame of one agent's chat shows no terminal. The other page can frame that from the agent's own instance
  (`remote.hub_origins`).
- **An empty frame** has the same causes as [above](#an-agents-terminal-in-place). Give the other page an ordinary link
  to `<base_url>/lever/chat` too.

The `chat frames` row of `lever doctor` lists the addresses.

#### A mark for unread messages

The other page can show a mark of its own while you have unread messages. It holds `<base_url>/lever/embed/unread` in a
hidden frame, and gets a message from it:

```js
// For <iframe id="lever-unread" hidden src="https://chat.example.com/lever/embed/unread"></iframe>,
// in a script that stands before it.
addEventListener('message', (e) => {
  const frame = document.getElementById('lever-unread');
  if (e.origin !== 'https://chat.example.com' || !frame || e.source !== frame.contentWindow) return;
  if (e.data.type === 'lever-unread') showMark(e.data.unread); // true or false
});
```

The message comes when the frame has loaded, within about 2 seconds of a change, and every 30 seconds while the page
shows. It says only true or false: no number, room or text. When you are not signed in at the chat, or it cannot be
reached, no message comes: show no mark before the first one, and keep the last value after it.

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

- **When it runs.** When a message for an agent there has waited 15 seconds and the instance has been silent for a
  minute: about 20 seconds after a message to a host that sleeps, up to a minute later when it has only just gone to
  sleep. A message to people only wakes nothing.
- **How often.** At most once per `min_interval`, and again while a message still waits, until the last one is 10 minutes
  old. **The host must be up by then**: an instance that first sees a message more than 10 minutes late does not deliver
  it. A hub that restarts forgets which messages wait.
- **How it runs.** One program by its absolute path, with the arguments as written: no shell, and nothing filled in from
  the message. It runs as the hub's user in `/`, with a small environment, and is stopped after 30 seconds, with what it
  left in the background.
- **Who can cause it.** Anyone who can post to an agent of that instance. Make it harmless to repeat.

Let the command ask a service that may wake the host, rather than have the hub do it. For example, a script, owned
by root and not writable by the hub:

```sh
#!/bin/sh
# /usr/local/bin/wake-host <name>
exec /usr/bin/curl -fsS --max-time 20 -X POST "http://127.0.0.1:9120/wake/$1"
```

The [systemd unit](#the-unit) confines this command as it does the hub: no `sudo`, no writes outside the state
directory, no `/home`. The `wake commands` row of `lever doctor` has the last run of each, and `broker.log` every run.

### Notifications

`remote.push` works [as on an instance](/remote-access/#notifications), with the same two keys:

```yaml
remote:
  push:
    enabled: true
    subject: mailto:you@example.com
```

Restart the service after a change. An egress firewall must let the hub's user look up names and reach the
[push services](/remote-access/#notifications).

- **If you use both the hub's page and an instance's**, each notifies for its own login. In a room you are in under both,
  a device with both turned on gets two. Turn them on, on each device, on one page, normally the hub's.
- **To turn push off**, set `enabled: false`, remove `.lever-state/push/` and restart: the hub refuses to start while that
  directory is there. Every device must turn notifications on again if you turn push back on.

## The state directory

`.lever-state/` beside `lever.yaml`, 0700, belongs to the hub's user. Back it up as a whole: it holds the hub's keys and
the messages of every instance the hub serves. Useful in it:

| Entry | What it is |
|---|---|
| `broker.log` | The broker's log. The service itself logs to standard error (the journal, under systemd). |
| `remote-audit.jsonl` | One line per page request ([what it says](/remote-access/#audit-log)). |
| `identity/` | The hub's identity key and, with `chat.serve`, the server's key. |
| `chat/` | The chat server's store and log. |
| `push/` | With `remote.push`: the push key and the devices. |

A hub refuses to start when the directory holds anything it does not write, so keep your own files out of it.

## Deploying on a host with no VM

### The user and the layout

Run the hub as its own system user, `lever-hub` below, never root:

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

This unit has **not been tested on a real systemd host**. Before you rely on it, start it, post in a room with an
agent of a served instance, restart the service, and check that the messages are still there and `lever doctor` passes.
If your systemd refuses a setting, remove only that one.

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

`MemoryMax` covers the hub and the chat server. The hub alone used about 33 MiB in a test; the chat server, and push to a
real service, were not measured. Watch the journal for a kill at the limit, and raise it for a busy hub.

### First start

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now lever-hub
cd /var/lib/lever-hub
sudo -u lever-hub lever identity show --server   # the server card's fingerprint: every instance pins it
sudo -u lever-hub lever identity card --server > ~/relay-server.card.json   # into your own home directory
sudo -u lever-hub lever identity show --hub      # the chat.instances entry for the instances
```

The hub makes its keys at its first start. Send the server card and both fingerprints to the operators of the instances by
another channel. To add or remove an instance, edit `chat.serve.instances` and restart the service.

### The front

Publish the page with an authenticating front on the same host:

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8445
```

The front must **overwrite** the identity header (`Tailscale-User-Login` by default), never append to
a value the client sent ([non-Tailscale fronts](/remote-access/#non-tailscale-fronts)). The chat
server's own TCP listener needs no front: it speaks TLS with pinned keys.

### Only the front reaches the port

**Every local user and process of the host can reach a loopback port.** Whoever connects to it and sets the identity
header is that login: it reads and posts in every room of the hub, and speaks **as operator to every agent in every
instance's `join.agents`**, waking it where `wake` is on. On Linux, limit the port to the front's user with nftables.
This rule is for a `tailscaled` that runs as root, and lets in the hub's own user so that `lever doctor` can load the page:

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

Put `id -u lever-hub` in place of `990`, your `remote.port` in place of `8445`, and the front's user id in place of `0`
if it is not root. Load it and check that another user gets no answer:

```sh
sudo nft -f /etc/nftables.d/lever-hub.nft
sudo -u nobody curl -s -m 5 -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8445/lever/chat   # must print 000
```

The page must still load through the front. This rule is not part of lever's tests. Without it, run nothing untrusted on
the hub's host.

### Check it

```sh
cd /var/lib/lever-hub && sudo -u lever-hub lever doctor
```

Every row should pass. The ones to know:

| Row | What it checks |
|---|---|
| `hub config`, `hub state` | who owns and can write the config, its directory and the state directory |
| `hub` | the service runs and its socket answers |
| `remote access`, `remote exposure` | the page loads as the first login; the listener is on loopback |
| `chat server` | the address it listens on and the instances it serves |
| `chat`, `chat keys`, `chat state`, `chat sandbox`, `chat server child` | the chat system ([the chat server](/chat-server/)) |
| `peer addresses`, `wake commands`, `chat frames`, `chat hooks`, `files`, `push` | the features you turned on |

### Upgrade

Replace the binary, `sudo systemctl restart lever-hub`, then run `lever doctor` as above. **Upgrade the hub and every
instance it serves together** when the changelog says that the chat protocol changed: different versions refuse each
other.

## Commands on a hub

| Command | On a hub |
|---|---|
| `lever hub serve` | Runs it. |
| `lever doctor`, `lever remote status` | As on an instance. |
| `lever identity show`, `card`, `check`, `pins` | Work while it runs. `--server` is the chat server's card. |
| `lever identity rotate`, `new`, `keep`, `records`, `pins --forget` | Stop the service first. |
| `lever start`, `apply`, `reload`, `stop` and every other command for a jail | Refused. Use the service manager. |

## Security

- **The identity header is the login**: see [only the front reaches the port](#only-the-front-reaches-the-port).
- **Every login of a hub is an operator.** Each may make and delete the hub's rooms and read every room the hub owns or
  is shown. List only people who should have that.
- **The hub can read every message of every instance it serves.** There is no end-to-end encryption. It cannot forge a
  message of an instance that a reader pins ([what it can and cannot do](/chat-server/#what-a-central-servers-operator-can-see-and-do)).
- **A compromised hub speaks for every login in `join.operators`** to the agents in `join.agents`, and can wake them with
  `wake: true`. `template:<name>` and `"*"` include agents that do not exist yet. List few of both, and keep `wake` off
  unless you need it.
- **On a host without Landlock**, a fault in the chat server child reaches every file the hub's user can, its identity
  key and the push key included ([the sandbox](/chat-server/#the-sandbox-of-the-chat-server-child)).
- **Whoever takes `push/`** can make the devices in it show a notification, with the name of a room or agent but no text
  of their own. Remove `vapid.key` and restart: every device must then turn notifications on again.

The rest is in the [security model](/security-model/chat-and-web/).
