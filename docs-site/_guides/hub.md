---
title: "A hub with no jail"
nav_order: 5.815
permalink: /hub/
---
# A hub with no jail

A [hub](/chat-server/#a-hub-rooms-made-on-the-page-with-other-instances) is the instance whose chat
page makes shared rooms with agents of other instances of the same central chat server. A hub need
not have a jail: a `lever.yaml` with a top-level `hub: {}` runs as one foreground process, `lever hub
serve`, on a host with no VM, no podman, no image, no manager, no agents and no Claude credential.
It serves the chat page of its operators and the rooms they make with other instances' agents.
Nothing an agent controls runs on that host.

An instance with agents can still be a hub as before, by setting `chat.server.admin_socket` in its
`lever.yaml`. The page, the rooms and the rules of [the chat server
guide](/chat-server/#a-hub-rooms-made-on-the-page-with-other-instances) are the same for both forms.
This page covers the form with no jail.

## What runs

One process, `lever hub serve [CONFIG]`, in the foreground, for a service manager:

- **The hub's broker**: the hub's identity and signing key, the room book, the shared rooms' feed,
  and the client of the chat server's admin socket. It listens only on `.lever-state/operator.sock`
  (0600, in the 0700 state directory), with the routes of the chat page's rooms and nothing else.
- **The chat page**: one TCP listener on `127.0.0.1:<remote.port>` (default 8445), for the
  authenticating front. The address is loopback in code, whatever the config says. The page has no
  agent rows: the agent list is empty, and every agent, terminal, file, voice, push, spawn and
  lifecycle route answers 404.

There is no backend, no jail or admin listener, no `/llm` proxy, no capability or tool surface, no
tool supervisor, no usage meter, and no CA or broker key.

The process exits non-zero on any failure, for the service manager to restart it:

- chat is off: `hub: chat is off: <reason>` (the identity is held by another command, the state
  directory was moved or copied, the server's card did not load);
- the broker or the page's listener stops;
- another `lever hub serve` holds the directory (one hub runs per directory);
- the state directory is a symbolic link, is open to other users, or holds what an instance with
  agents leaves (`ca.key`, `broker.key`, `runtime/agents.json`, `directive.sock`);
- the config is not a hub, or fails to load.

A chat server that is only down or has not approved the hub yet is not a failure: the hub keeps
serving and tries again (1 s to 30 s), and the page's rooms answer 503 until it answers. SIGTERM
stops both parts and exits 0.

**Footprint.** `make test-hub-e2e` measures the hub's peak resident memory (`VmHWM`) after 200
messages in 3 rooms with 3 event streams open, and fails over 64 MiB. It measured about 33 MiB on
linux/amd64.

## The config

```yaml
name: hub
hub: {}
chat:
  server:
    url: https://relay.example.com:7443
    card: relay.card.json
    fingerprint: "<the server's fingerprint>"
    admin_socket: /var/lib/lever-chat/admin/admin.sock   # optional; without it the hub makes no rooms
  instances:                                             # optional: pins of member instances
    - {instance: "<id>", fingerprint: "<fp>"}
remote:
  enabled: true
  base_url: https://hub.example.ts.net
  allowed_users: [you@example.com, {login: other@example.com, handle: other}]
```

- **Only `name`, `description`, `hub`, `chat` and `remote`.** Any other top-level key fails the load,
  naming it and its line (`manager:`, `backend:`, `tree:`, `workers:`, `broker:` and every key added
  later). `hub:` takes no settings: write `hub: {}`; `hub:` with no value, `hub: true` or a key under it
  fails.
- **`chat`** needs a central `server` (url, card, fingerprint). `chat.hub` is refused: it is how an
  agent instance joins a hub's rooms. `chat.instances` pins the member instances, as on any
  instance. The card and `admin_socket` are absolute after resolution (the card relative to
  `lever.yaml`), with no `..`, and not symbolic links.
- **`remote`** must be enabled. Only `enabled`, `port`, `base_url`, `allowed_users`,
  `identity_header` and `bind` are allowed; every other key (`files`, `voice`, `push`,
  `room_contacts`, `labels_file`, `agent_messages`, `allow_wildcard_bind`, `trust_forwarded_host`) is
  refused. `bind` must be a loopback address. Every `allowed_users` entry is an operator login, with an
  optional `handle`: a hub has no agents, so it has no contacts.
- **`lever.yaml` may belong to you or to root**, and must not be writable by group or others: it
  names the logins that act as the hub's operators. Root-owned and read-only to the hub is the
  layout below.

The full key list is in the [config reference](/reference/config/#hub).

## The state directory

`.lever-state/` beside `lever.yaml`, 0700, the hub's user's:

| File | What it is |
|---|---|
| `conversation.lock` | Held by the running hub for its whole life. |
| `operator.sock` | The broker's socket for the page (0600). |
| `broker.pid`, `remote.pid` | The hub's process id. |
| `broker.log` | The broker's log. `lever hub serve` itself logs to standard error (the journal, under systemd). |
| `remote-audit.jsonl` | One line per page request: login, route, decision. |
| `remote-grants.json` | The logins `lever hub serve` admitted at its start. |
| `identity/`, `instance-id.json` | The hub's identity (key 0600) and the id of this directory. |
| `rooms/` | The room book: the rooms made on the page. |

Back it up as a whole. There is no `ca.key`, `broker.key`, `runtime/`, `usage-ledger/` or
`message-queue/`.

## Deploying on a host with no VM

The example host runs the central chat server as the user `lever-chat`, with its state in
`/var/lib/lever-chat` ([the chat server](/chat-server/#central)), and the hub beside it.

### The user, and the admin socket

**Run the hub as its own system user**, `lever-hub` below: never root (`lever doctor` fails as
root), and not the chat server's user. The chat server's user owns the server's key, its registry and
every instance's message store, and the hub is the process that answers HTTP from the front.

**The admin socket answers only the chat server's own user.** The server checks the user id of each
connection's peer and closes any other ("refused a connection from another user" in its log), and
doctor's `room admin` row requires the socket's directory to be the hub user's. So a hub under its
own user cannot use `chat.server.admin_socket` today, and **a hub without it makes no rooms**: it
serves the page of its operators and nothing more. Until the admin socket can admit a second user,
a hub that makes rooms has two choices:

1. **The server's user, with its state hidden** (the second form of the unit, below). The unit runs
   the hub as `lever-chat`, and a mount namespace hides `/var/lib/lever-chat` from it except the
   admin socket's directory. That hides the server's files, not the server: the hub then has the
   server's user id, so it can signal the server's process and reach its files through that
   process's `/proc/<pid>/root`. Treat a compromise of the hub as a compromise of the chat server.
   On systemd 257 or later, `PrivatePIDs=yes` in the hub's unit gives it a `/proc` of its own, with
   no other process in it.
2. **An instance with agents as the hub**, as before (`chat.server.admin_socket` on an ordinary
   instance, run as the server's user). The same stake, and a jail beside it.

Either way, any process that reaches the admin socket is the server's full admin: it approves and
revokes instances and reads every shared message. The hub's broker uses only five of its calls
(open, member, leave, delete, state), but that limit is in the hub's code, not in the socket.

### The layout

```sh
sudo useradd --system --home-dir /var/lib/lever-hub --shell /usr/sbin/nologin lever-hub
sudo install -d -o root -g root -m 0755 /var/lib/lever-hub
sudo install -d -o lever-hub -g lever-hub -m 0700 /var/lib/lever-hub/.lever-state
sudo install -o root -g root -m 0644 relay.card.json /var/lib/lever-hub/relay.card.json
sudo install -o root -g root -m 0644 lever.yaml /var/lib/lever-hub/lever.yaml
```

`lever.yaml` and the card are root's and read-only to the hub, so a compromised hub cannot add itself
a login. Only `.lever-state/` is the hub's. (With the unit's second form, make `.lever-state/` the
chat server user's instead.)

### The unit

This unit has **not been run on a real systemd host by lever's own tests**: `make test-hub-e2e`
runs the hub as a plain process. Run it once on your host before you rely on it: start it, approve
the hub, make a room on the page, post, restart the service, and check that the room and its
messages are still there and `lever doctor` passes. If a setting is refused by your systemd version,
remove only that setting and say so in your notes.

```ini
# /etc/systemd/system/lever-hub.service
[Unit]
Description=lever hub (chat page and rooms, no agents)
After=network-online.target lever-chat.service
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
# The chat server's state is not the hub's.
InaccessiblePaths=-/var/lib/lever-chat
MemoryMax=128M

[Install]
WantedBy=multi-user.target
```

`ProtectSystem=strict` makes the whole file system read-only to the hub but its state directory, so
the config and the card stay as root wrote them. `MemoryMax=128M` is about four times the measured
peak.

**The second form** (a hub that makes rooms, as the server's user; read the stake above first).
Replace the user and the last block:

```ini
User=lever-chat
Group=lever-chat
# Hide the chat server's key and stores; leave only its admin socket's directory.
TemporaryFileSystem=/var/lib/lever-chat:ro
BindReadOnlyPaths=/var/lib/lever-chat/admin
```

and set `chat.server.admin_socket: /var/lib/lever-chat/admin/admin.sock` in `lever.yaml`. A
connection to a socket on a read-only mount still works. If the bind or the namespace does not work
on your host, the hub runs with the server's whole state in reach: know that before you rely on it.

### First start and approval

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now lever-hub
cd /var/lib/lever-hub && sudo -u lever-hub lever identity show   # the hub's id and fingerprint
```

The hub makes its identity at its first start, connects to the chat server and asks to be served.
Send its fingerprint to the server's operator by another channel; they approve it by that
fingerprint (`lever chat admin approve ID FINGERPRINT`), as for any instance. The hub is served from
its next request, with no restart.

`lever identity show --hub` prints the `chat.instances` entry and the `chat.hub` block an agent
instance merges into its `lever.yaml` to join the hub's rooms. Pin each member instance in the
hub's own `chat.instances`, and restart the hub's service after a change to `lever.yaml`.

### The front

Publish the page with the authenticating front, on the same host. `lever remote status` prints the
command, for Tailscale:

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8445
```

The front must **overwrite** the identity header (`Tailscale-User-Login` by default), never append to
a value the client sent ([non-Tailscale fronts](/remote-access/#non-tailscale-fronts)).

### Only the front reaches the port

**A loopback port is reachable by every local user and process** of the hub's host. Whoever
connects to it and sets the identity header is that login: it reads and posts in every hub room,
and makes and deletes rooms on the chat server. Any process that can send the login header to the
hub's loopback proxy speaks as operator to every agent in every instance's `join.agents`; its
messages are queued, appear in `chat_history`, and wake the agent where `wake` is on. On Linux,
limit the port to the
front's user with nftables. With `tailscaled` running as root, and the hub's own user allowed so
that `lever doctor` can load the page:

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
/etc/nftables.d/lever-hub.nft`) and check it: `curl -s -o /dev/null -w '%{http_code}\n'
http://127.0.0.1:8445/lever/chat` as another user must time out, and the page must still load through
the front. Like the unit, **this rule is not run by lever's tests**: check it once on your host.
Without it, run nothing untrusted on the hub's host. A page listener on a Unix socket, which only
the front's user can reach, is the lasting fix and is not built yet.

### Check it

```sh
cd /var/lib/lever-hub && sudo -u lever-hub lever doctor
```

`lever doctor` in a hub's directory needs no `limactl` or `podman`. Its rows: `hub config` (the
config is yours or root's, not writable by others), `hub state` (the state directory is 0700 and
yours, the identity key 0600, no agent state, not root), `hub` (the process runs and its operator
socket is 0600), `remote access` (the page loads through the listener with the first login),
`remote exposure` (a loopback listener; it fails on anything else), `chat server`, `chat` (the
broker has chat on, and what it dropped), `room admin` (the admin socket answers as the pinned
server and every room this hub made is in its room book; a warning when `admin_socket` is unset) and
`room book`. `lever remote status` shows the process, the listener and the front command.

### Upgrade

Replace the binary, `sudo systemctl restart lever-hub`, then `lever doctor` as above. There is no
image and no `lever init` or `reload` step. The rooms, the identity and the approval survive a
restart.

### Moving a hub that has a jail

A hub that is an instance with agents (`chat.server.admin_socket` without `hub:`) keeps working. To
move it to the form with no jail and keep its identity (the pins the agent instances hold, and the
server's approval):

1. `lever stop` the old instance.
2. Write the hub's `lever.yaml` in the new directory (its `chat.server` and `chat.instances` as
   before).
3. Copy only `.lever-state/identity/` and `.lever-state/instance-id.json` into the new hub's
   `.lever-state/` (owner the hub's user, the key 0600). Do not copy `ca.key`, `broker.key`,
   `runtime/` or `directive.sock`: the hub refuses to start with them.
4. As the hub's user, in the new directory, `lever identity keep`: the identity belongs to the old
   directory until then, and chat stays off.
5. Start the service. The rooms the old instance made are not in the new room book: `lever
   doctor`'s `room admin` row names them, to delete with `lever chat admin room delete` and make
   again on the hub's page.

## Commands on a hub

| Command | On a hub |
|---|---|
| `lever hub serve [CONFIG]` | Runs it. |
| `lever doctor` | The hub's rows (above), with no backend. |
| `lever identity show [--hub]`, `card`, `check` | As on any instance. |
| `lever identity rotate`, `new`, `keep` | With the service stopped: the running hub holds the identity's lock, and they refuse with "stop its service first". |
| `lever remote status` | The process, the listener, the front command. |
| `lever up`, `apply`, `reload`, `stop`, `destroy`, `health`, and every other command | Refused in one line: a hub has no jail, manager or agents. Nothing reaches a backend. Stop or restart the service instead. |

## Security

- **The identity header is the login.** See [the front](#only-the-front-reaches-the-port): whoever
  reaches the listener without the front is any login, on the hub and, as operator, to every agent
  in every instance's `join.agents` (queued, in `chat_history`, and woken where `wake` is on). The
  listener is loopback in config and again in
  code; the firewall rule is what keeps other local users off it.
- **Every login of a hub is an operator**, and every operator may make and delete rooms on the chat
  server and read every room the hub made. There is no narrower tier on a hub. List only the people
  who should have that.
- **A compromised hub** (its process, its state directory or its key) speaks for every operator the
  agent instances list for it, to the agents they list. With the admin socket it is also the chat
  server's admin ([the user](#the-user-and-the-admin-socket)). List few operators and few agents.
- **One process loses no boundary.** The broker and the page ran as one user before; the key is a
  0600 file of that user, which a compromised page process could read from disk even with the two
  in separate processes.
- **What a hub refuses** is in its config (every key that could start, mount, feed or give a
  credential to an agent) and in its code (no jail, admin or `/llm` listener, no runtime, no tool
  supervisor), so "nothing agent-controlled runs on this host" holds of the process itself.

See [the chat server and the web side](/security-model/chat-and-web/) for the rest of the model.
