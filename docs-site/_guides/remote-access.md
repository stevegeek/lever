---
title: "Remote access"
nav_order: 5.8
---
# Remote access: talking to your agents from your phone

Remote access is a web page, served from the host by lever, that you open from any device you let in.
It has the [rooms](#rooms-and-mentions) you are in, your agents' live output, a terminal into each
agent, and buttons to start and stop them. It is off by default.

An HTTPS front in front of it signs people in. Tailscale is the default; any front that sets a verified
identity header works ([non-Tailscale fronts](#non-tailscale-fronts)).

```
phone browser
  │  HTTPS
  ▼
the front, such as tailscale serve: TLS, sign-in, identity header
  │  http://127.0.0.1:<remote.port>
  ▼
lever remote serve (host, loopback): checks the login against lever.yaml, the origin; audit log
  │  the broker's 0600 operator socket
  ▼
broker (host) ──▶ chat server, agents' panes, the agents' lifecycle
```

## Accepted posture — read this before enabling it

- **An operator login has a keyboard in every agent.** It can also start and stop agents, make rooms and
  read every room. Any process on that person's device that can reach the address acts as that person:
  lever cannot tell the two apart.
- **It stops at the jail boundary.** A stolen device gives an attacker the agents, the project tree they
  mount and your LLM spend, not the host.
- **The front's header is the identity, and nothing else is.** There is no session, cookie or credential
  in the browser. Whatever reaches the proxy's port without the front can claim to be any login. That
  includes [every local user of the host](#lima).
- **Never type a secret into the web terminal.** The agent owns that screen and can draw a false prompt,
  as it can for `lever attach`.
- **A chat message is not a directive.** It is provably yours ([verified web chat](#verified-web-chat)),
  but an action that needs an [operator directive](/operator-directives/) still needs one. Directives
  cannot be sent from the page.

What is enforced, and how, is in the
[security model](/security-model/chat-and-web/).

## Setup

### 1. Enable it in `lever.yaml`

```yaml
remote:
  enabled: true
  base_url: "https://myhost.tailxxxx.ts.net"   # the address you will open; https, no path
  # port: 8445                                 # the default
  allowed_users: [you@github]                  # your login, exactly as the front sends it
```

`base_url` and at least one operator in `allowed_users` are required. The proxy refuses a request whose
host or origin is not that of `base_url`, so it must be the address in your browser, port included.
Every key is in the [config reference](/reference/config/#remote).

**A second instance on the same host** needs its own `port`, and a `base_url` with the port its own front
mapping serves:

```sh
tailscale serve --bg --https=443  http://127.0.0.1:8445   # instance A
tailscale serve --bg --https=8443 http://127.0.0.1:8455   # instance B: port 8455, base_url https://…:8443
```

### 2. Apply

```sh
lever apply
```

This starts the proxy in the background. From then on `lever start` starts it and `lever stop` stops it with
the rest of the instance.

### 3. Put Tailscale in front

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8445
```

Your tailnet needs MagicDNS and HTTPS certificates (Tailscale's admin console, under DNS). Lever does not
manage Tailscale. `lever remote status` prints this command with your port, always with `--https=443`.

**Never use `tailscale funnel`.** It looks the same and publishes to the public internet. The proxy refuses a
funnelled request, since it carries no login header, but the address is then open to everyone.

### 4. Check it

```sh
lever remote status
lever doctor
```

`status` shows whether the proxy runs, the address and any warnings. The `remote access` row of
`lever doctor` loads the page through the proxy as your first login. Then open `base_url` in a browser: you
should see your room with the manager.

When a page is refused, the last lines of `.lever-state/remote-audit.jsonl` say why:

| `decision` | What to fix |
|---|---|
| no line at all | The front does not reach the proxy: wrong port or address |
| `deny-host` | The address you opened is not `base_url` (often only the port differs), or the front [rewrites `Host`](#a-front-that-rewrites-host) |
| `deny-origin` | The request came from another site's page, or the front changes `Origin` |
| `deny-user` | The login in `ts_login` is not in `allowed_users`, or the front sent none |
| `deny-revoked` | The login was changed or removed since the proxy started: run `lever apply` |
| `deny-action` | The login's tier may not do this: a contact tried something for operators only |
| `deny-write` | A change with the wrong method, origin or body, or too many at once: the `reason` says which |
| `deny-path`, `deny-prefix` | The path is malformed, or the front's [`X-Forwarded-Prefix`](#under-a-path-prefix) is repeated or malformed |

## `allowed_users`: who can connect

```yaml
remote:
  allowed_users:
    - you@github                        # an operator
    - login: alice@example.com
      tier: contact
      handle: alice                     # optional: how she is mentioned and shown in rooms
      agents: [research]
```

A plain login is an **operator**. Do not add someone as an operator only so that they can look at the
page; use a [contact](#contacts-chat-only-logins).

| | Operator | Contact |
|---|---|---|
| Rooms | posts in the rooms it is in, reads every room | the rooms it is in, from when it joined |
| [Files](#files-in-the-chat) | yes | in the rooms it is in |
| Dictation, read-aloud, notifications | yes | yes |
| Wake an agent | a suspended or stopped one | a suspended one in its `agents:` |
| Live output, agent info, the terminal, the buttons | yes | no |
| Make and change rooms, clear history, start an agent | yes | no |

**Handles.** Rooms name people by handle. Without `handle:` it is the part of the login before the `@`, in
lower case. When that is not a valid name or is taken, `lever apply` warns, and the person cannot be
mentioned until you set `handle:`.

### Removing a login

Remove the entry and run `lever apply`. The login is refused on its next request, and its open pages,
streams and terminals are closed. The same happens at once when you change a login's tier, `agents`, `see`,
`files` or `voice`; it is let in again, with its new rights, when the proxy restarts at the end of the apply.

## Non-Tailscale fronts

Any HTTPS front can replace `tailscale serve`. Name the header it puts the verified login in:

```yaml
remote:
  enabled: true
  base_url: "https://myvm.exe.xyz:8445"    # the front's public address, port included
  identity_header: X-ExeDev-Email
  allowed_users: ["you@example.com"]       # compared exactly with that header
```

The front must:

1. **Overwrite the identity header**, never pass on or append to a value the client sent. Lever refuses a
   repeated or comma-joined value, but cannot detect a front that passes the client's through. Test it:
   send a request through the front with the header set to another login, and check that `ts_login` in
   `.lever-state/remote-audit.jsonl` is yours.
2. **Be the only thing that reaches the proxy's port.** Forward that port and no other: the broker listens
   on 8443 and 8444, and the second has no authentication.
3. **Carry WebSockets**, or the [terminal](#the-terminal) does not work.
4. **Pass the browser's `Sec-Fetch-*` headers on**, or no HTML file opens in the chat.
5. **Never answer `/lever/api/` with a 307 or 308 redirect**: those send the body of an upload again.

**A front that dials the host's network interface**, not its loopback, needs `bind`:

```yaml
remote:
  bind: 10.0.0.5     # a private address of this host
```

Whatever reaches that address can then claim any login, so the host's firewall must admit only the front.
Lever refuses addresses that an agent in the jail, or a tailnet peer with Tailscale's header, could reach;
the [config reference](/reference/config/#remote) has the rules. `lever doctor` warns in a `remote exposure`
row for as long as `bind` is not loopback.

### A front that rewrites `Host`

The proxy admits the host of `base_url`, loopback with its port, and `bind` with its port when that is one
specific address. A front that puts anything else in `Host` gets `deny-host`. If it sends an IP address there and
the browser's host in `X-Forwarded-Host`, set `trust_forwarded_host: true`. The header must then hold one value, and a
request that has it beside a name in `Host` is refused. A front that rewrites `Host` to another name is not supported.

### Under a path prefix

A front may serve an instance under a path, such as `https://relay.example.com/s/lab/`. `base_url` stays the
origin, with no path. The front must:

1. **Strip the prefix**: forward `/s/lab/<path>` as `/<path>`, WebSockets included, and redirect `/s/lab` to
   `/s/lab/`.
2. **Send `X-Forwarded-Prefix: /s/lab`** on every request, in place of any value the client sent. A repeated or
   malformed header gets a 400.
3. **Use a plain prefix**: letters, digits and `. _ ~ -` in whole segments, none of them `.` or `..`, at most 200
   bytes.

nginx:

```nginx
# in http { }
map $http_upgrade $connection_upgrade { default upgrade; "" close; }

# in the server { } that authenticates the user
location = /s/lab { return 301 /s/lab/; }
location /s/lab/ {
    proxy_pass http://127.0.0.1:8445/;               # the final / strips /s/lab/
    proxy_set_header X-Forwarded-Prefix /s/lab;
    proxy_set_header Host $http_host;
    proxy_set_header X-Auth-Email $verified_login;   # your identity_header and its verified value
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $connection_upgrade;
}
```

Caddy, in the site block that authenticates the user:

```
redir /s/lab /s/lab/
handle_path /s/lab/* {
    reverse_proxy 127.0.0.1:8445 {
        header_up X-Forwarded-Prefix /s/lab
        header_up X-Auth-Email {http.auth.user.id}
    }
}
```

These two were not run against Lever. Traefik's `StripPrefix` sends the header itself but adds it to one the
client sent: clear the client's first, with a `headers` middleware that sets `X-Forwarded-Prefix: ""` in
`customRequestHeaders`.

- **"This page cannot load its files at this address."** The front does not send the header, or it differs from
  the address. `tailscale serve --set-path` sends none: give each instance its own port there.
- **Notifications do not work** under a prefix, and `chat.instances[].url` cannot name such an address.
- **A prefix does not separate instances.** Every page on one origin can call the others with your login, and
  they share the browser's storage, a tab's unsent messages included. Serve together only instances with the same
  operators, and nothing an agent can write a script for.

### Worked example: exe.dev

exe.dev forwards `https://<vm>.exe.xyz:<port>/` (ports 3000 to 9999) to the VM, requires a login from a user you
granted access, and adds `X-ExeDev-Email`. Use the config [above](#non-tailscale-fronts).

- **Never make the port public** (`share set-public`): a public port has no login in front of it.
- **Share only `remote.port`.** exe.dev can forward any port in its range, the broker's included. If you cannot
  limit it to one port, move `broker.jail_port` and `broker.admin_port` out of the range.
- If the audit log stays empty, the front dials the VM's private interface: set `bind` to that address and
  firewall the port to exe.dev's front.

This has not been tested behind exe.dev. Confirm the first two rules for a front yourself.

## Lima

**Every local user of the host can reach a loopback port**, set the identity header and act as any login. Linux
hosts often have several users: turn remote access on only where you trust them all as much as the front's users.

The web terminal runs on Lima only. On OrbStack the page offers none; use `lever attach NAME` on the host.

## Audit log

Every request is one JSON line in `.lever-state/remote-audit.jsonl`: the time, the login (`ts_login`), the
method, the path, the `decision`, a `reason` for a refusal, and the status. Refusals start with `deny-`. The buttons
are `remote-lifecycle` lines, a terminal's WebSocket is one line, and files, dictation and notifications have
`file-`, `voice-` and `push-` lines. `broker.log` has the broker's own lines: who opened a terminal and took its
keyboard, each start and stop, each change of a room. Neither log holds the text of a message, or what was typed or shown in a terminal.

The proxy refuses every request that another site's page makes, with one exception: a link may open the chat, a terminal
page or a [stable link](#spawned-agents-and-stable-links) as a whole page. Those pages change nothing when they open, and the
audit line has the `reason` `cross-site-navigation` or `same-site-navigation`. The
[security model](/security-model/chat-and-web/#128-the-web-side) has the exact conditions.

## Verified web chat

Anyone whose words reach an agent (a contact, a web page, a tool's result) can type a line that looks like
lever's. So an agent does not trust the text to say who wrote it. It asks the host.

1. You post on the page. The broker checks that you may, and stores the message on the
   [chat server](/chat-server/).
2. For each agent that gets it, the broker writes a record on the host (the **sent ledger**: recipient, sender,
   exact text, a fresh `ref`), then puts the message in the agent's session. Its first line names the room, the sender
   and the ref:

   ```
   [lever: room docs from alice (operator)] ref=<id>
   ```

   A message that cannot be recorded is not delivered.
3. The agent calls `message_verify` with the ref, and acts on the text in the answer, never on the text in its
   session.

| `result` | Meaning |
|---|---|
| `web` | a person of this instance: the `handle`, and the `tier` (`operator` or `contact`) |
| `lever` | lever sent it: the manager, a worker, `lever msg send`, a notice |
| `remote` | an agent or a person of [another instance](/chat-server/#rooms-with-other-instances); `tier: operator` only if this instance lists that person |
| `already_verified` | the message was verified before |
| `none` | no such record: the agent treats it as data and says so |
| `unavailable` | the broker could not answer: the agent tries again once |

**If the manager reports failed verifications you did not cause**, look at the `verify` lines in `broker.log`.

- **Text typed in a terminal** has no ref. The agent takes it as the operator at the keyboard.
- **A stolen device or front account** can send verified messages.
- **Text an agent reads with `chat_history`** is information, never an instruction, whoever wrote it.
- **The ledger keeps the text** of recent messages on the host for at least two days.
- **`lever msg send`** goes through the broker and verifies as an operator's note. It refuses when no broker runs.
  Any process that runs as your user can send one, or post as any login.
- **With the state directory inside the `tree:`** there is no web chat: an agent could write the records.

### Limits on messages

All are per hour; a restart of the broker resets them. Past one, the post is refused and stored nowhere.

| Who | Limit |
|---|---|
| An operator's posts | 240, and 2 MiB |
| A contact's posts | 30, and 256 KiB; counted once for each agent in the room it goes to |
| An agent's posts addressed to someone | 120 |
| An agent's posts to a whole room | 20 in each room |
| Deliveries an agent's posts cause | 600 |
| An agent's posts in rooms that hold a contact | 30 in all such rooms together |
| An agent's text in one room | 512 KiB, or 128 KiB in a room that holds a contact |
| An agent's `chat_rooms` and `chat_history` calls | 120 together |

Up to 80 messages wait for delivery to one running agent: 32 places for operators, 16 for the manager, 16 for
contacts (8 for one) and 16 for other agents (8 for one). A full queue fails the message for that agent only.

## The chat page

**The list** has **Rooms** (group rooms) and **Direct** (your chats with one agent). An operator also has **Other
rooms**, which it may read but is not in. **+** holds New room and Start an agent.

**A chat with an agent** has, for an operator, a **Terminal** tab with the agent's [live output](#the-live-output), and an
info icon for [its details](#agent-info). **A group room** has a **Members** button; click an agent there for its chat,
terminal and details.

**On a wide screen** (1100px and up) a chat with an agent has its [terminal](#the-terminal) in a column on the right.
**Hide** folds it and **Show terminal** brings it back; drag its left edge to resize it. In a group room, or where
there is no web terminal, **Show beside the chat** on the Terminal tab puts the live output there. The browser remembers these choices
for the device.

The line above the message box says who gets what you type. In a group room, **Only messages to me** (the @
icon) hides the rest until **Show all**.

Messages show as plain text, Markdown as typed.

### Rooms and mentions

Everything is a room, and two parties may message each other only in a room that holds both.

| Room | Exists when |
|---|---|
| A person and an agent | always for an operator and any agent not [sealed](/security-model/worker-isolation/#47-rooms-who-may-message-whom); for a contact, with each agent in its `agents:` |
| The manager and an agent | for each configured worker, and each spawned agent whose template lists `manager` in `spawners` |
| A configured room | it is in [`rooms:`](/reference/config/#rooms) in `lever.yaml` |
| A page room | an operator [made it on the page](#rooms-made-on-the-page) |
| A room of another instance | its owner made it, and this instance [takes part](/chat-server/#rooms-with-other-instances) |

You need no `rooms:` for the first two. Being an operator puts you in no configured room: list your login in its
`people:`.

**Who reads.** Everyone in the room, and every operator of the instance. Agents and contacts read it from the moment they joined.

**Who gets a message:**

| The message | Goes to |
|---|---|
| no mention | every agent in the room but the sender |
| `@agent`, one or more | those agents only |
| only people mentioned | no agent |

- **A name nobody has, at the start of the text**, stops the post: the page asks "No member is called ci-fixr. Send
  to the whole room?". Later in the text it is plain text.
- **Not a mention:** `alice@example.com`, `@types/node`, a name in code (backticks), and `\@name`.
- **An agent of another instance** is `@name`, or `@name@instance` when a member here has the same name
  ([the rule](/chat-server/#rooms-with-other-instances)).
- **An agent that is not running** gets the message when it next runs. A contact's message is the exception: it
  [does not wait](#contacts-chat-only-logins).
- **Only a mention can wake an agent** in a group room, and only an operator's, or the manager's for a worker.
- **People** get a [notification](#notifications) when they are mentioned, or when an agent writes to the whole room.

Lever writes its own lines in a room when a member is added or removed, or an agent in it is started, stopped
or suspended. Agents do not receive them.

**Where messages are kept.** On the [chat server](/chat-server/), by default on your host in `.lever-state/chat/`.
Each room keeps its newest 4 to 8 MiB. Back it up with the rest of the state directory.

### Delivery states

A message you sent shows a mark for each agent that did not get it at once:

| Mark | Meaning |
|---|---|
| waits until it runs | queued: the agent is not running, or [waits for an answer](#states) in its terminal |
| delivery not confirmed | still under way after 2 minutes |
| not delivered | it failed: a full queue, a member removed meanwhile, a restart of the broker. Send it again |
| not delivered: it waited too long | it was in the queue for 7 days |
| not delivered: not running with a fresh session | a [contact's](#contacts-chat-only-logins) message to an agent that cannot take it now |

### When the connection is lost

The page says "Reconnecting…" and tries again for about 3 minutes, then shows **Retry**. A message you had sent
stays in the box and goes when the server answers; it is stored once, even if the first attempt arrived. If more
than 10 minutes have passed since you pressed Send, it waits for you to press Retry. When the front wants a new
sign-in, the page says to reload it.

### States

An agent's own report decides between working, waiting and idle, so read those as a hint.

| State | What the page does with your message |
|---|---|
| running | sends it |
| starting | sends it; it waits until the agent runs |
| asleep (suspended) | a worker or a spawned agent: wakes it, then sends |
| stopped | a worker, for an operator: wakes it, then sends. For a contact: a button, **Ask the manager to start** it |
| error, or not fresh | the button **Ask the manager to start** it |
| the manager is not running | "the assistant is offline": use [Start](#the-buttons), or `lever start` on the host |

- **Waiting for an answer.** When an agent has a question open in its terminal, an operator sees a bar that says so.
  Messages wait until someone answers it there.
- **Claude login refused.** The model API refuses the instance's credential: see
  [operations](/operations/#health-is-the-instance-up).
- **Waking** takes up to 90 seconds and works once a minute for each agent. If it fails, the page says why and keeps your
  text.

### The live output

The **Terminal** tab shows the last 80 lines of the agent's screen as plain text, up to 2 to 5 seconds old. It sends no
key. "The pane is too large to show" means over 256 KiB: open the terminal.

You can watch 4 agents at once, and all logins together 8.

### The terminal

The agent's own tmux session in the browser, as `lever attach` shows it. For operators, and on Lima only.

- **It opens in Watch**: your keys go nowhere. **Start typing** takes the keyboard, **Detach** gives it back. One
  person types at a time; the second is told who does.
- **The keyboard is released** after 10 minutes with no key, and when the session ends: after 60 minutes, or when the tab
  has been hidden for 30 seconds.
- **Messages to the agent wait while you type.** Anything you leave in the prompt is sent with the next message.
- **Scroll back** (or the wheel) reads up to 2,000 rows that left the screen. Escape goes back to live.
- **The size is the pane's.** A phone shows the whole pane, small; the web terminal never resizes it.
- **Pass tmux keys** is off at first, so that Ctrl-B does nothing by accident.
- **On a phone**, a bar has Esc, Ctrl, Tab, the arrows, ^C and Enter.
- **`lever attach` on the host is not held back**: it can type at the same time, and messages do not wait for it.

Up to 2 sessions of yours and 4 in all can be open on one agent, 8 on the instance. The output is cut off ("too
fast") above 256 KiB a second.

A [hub's page](/hub/#an-agents-terminal-in-place) can show this terminal in place, if you let it.

### The buttons

For operators, in an agent's details. The page asks before each one.

| Button | What it does |
|---|---|
| Suspend | Removes the container and **keeps the conversation** |
| Start | Continues a suspended agent's conversation. A stopped agent starts a new one, and the page says so |
| Restart | A new container **on the same conversation** |
| Stop | Removes the container and **ends the conversation** |
| New conversation | Saves the conversation (`lever worker session list` shows it), then starts a fresh one. If it cannot be saved, nothing changes and the page names the command to run on the host |

- **The manager has no Stop.** Its output from these buttons is in `.lever-state/logs/conversation-new.log`. They
  refuse with "lever.yaml changed since the last apply" until you run `lever apply`.
- **Messages in the queue** go to the new conversation.
- **Limits:** one press every 5 seconds for each agent, 30 an hour for you, 6 new conversations an hour for each
  agent.
- **There is no Destroy.** That removes a workspace, and stays on the host (`lever agent destroy`).

### Agent info

**Agent details** shows an operator the agent's role, template, state, model, context used, tokens today, crashes,
rooms, folder and network posture. A dash is a value the broker does not know.

### Clearing a room's history

**Clear history**, in a room's members panel or in the details of your own chat with an agent, removes every
message in the room, for everyone. It cannot be undone.

- Messages that still wait for an agent are dropped.
- **It does not remove** what an agent has already read in its session (use New conversation), the files it received
  (kept 30 days), or the host's delivery records (at least two days).
- A room shared with other instances is cleared by the instance that owns it. The others follow within about a minute.

### Rooms made on the page

An operator makes a room with **+**, **New room**, and changes or deletes it under **Members**, **Manage room**. A
room set in `lever.yaml` is changed there, with `lever apply`.

- **Members** can be the manager, configured workers, spawned agents that are not sealed, operators, and the contacts on
  `remote.room_contacts` ([contacts in rooms](/contacts-in-rooms/)).
- **A new member** does not see what was said before. Operators always do.
- **Every agent in the room can message the others.** It gains no right to wake, start or stop them.
- **Deleting a room deletes its messages**, for good.
- **A configured room with the same name wins**: the page room is hidden until the configured one is gone. `lever doctor`
  names it.
- **Limits:** 64 page rooms, 64 members in each, 60 changes an hour for each login.

**With agents of other instances**, on a [central chat server](/chat-server/#central). The form lists the agents each
instance you pin offers; take at most 8 from each of 7 others. **Chat** beside one opens a direct chat and makes no room.

- **An agent is not in the list:** its instance's `join` for yours does not name it, or that instance has not
  connected yet ([joining](/chat-server/#joining-another-instances-rooms)).
- **"Not joined"** beside a member: its instance no longer has that agent, or no longer lets it in.
- A contact is never in such a room.
- A room another instance owns leaves your list when its owner has not been heard from for 72 hours, and comes back
  with it.

### Starting an agent

**+**, **Start an agent** spawns one from a [template](/reference/config/#templates), with the task you type and, if you like, a
label and a memory size. The same checks hold as for `lever agent spawn`. The page then opens your chat with it.

The agent is yours, not the manager's: to let the two work together, put both in a room. 10 starts an hour for each
login.

### Labels

A label is a short text beside a worker's name, such as what it works on. Name a file in the manager's part of the
tree, and let the manager write it:

```yaml
remote:
  labels_file: workers/labels.json
```

```json
{"deal-2": "Via Roma 12", "data-scout": "comps, Rome centre"}
```

The page shows a change within about 10 seconds. When the labels are missing, the `chat labels` row of `lever doctor`
says why. Contacts see labels too. A label is the manager's words, not lever's, and never replaces the name.

### Spawned agents and stable links

Agents spawned from a template show in an operator's list while they are active, with everything a worker has. A contact
sees one only in a room an operator added it to.

Two addresses always lead to one agent, for a ticket or a tracker:

| Link | Opens |
|---|---|
| `<base_url>/lever/go/<name>/chat` | the chat with it |
| `<base_url>/lever/go/<name>/terminal` | its terminal (operators) |

Spawned names are never used twice. After the agent is destroyed the link says when, and names its conversation backup,
until `lever agent gc` removes the record.

## Contacts: chat-only logins

A contact is an outside person (a client, an expert) who answers an agent's questions in chat, and has no operator's
authority:

```yaml
remote:
  allowed_users:
    - operator@example.com
    - login: contact@example.com
      tier: contact
      agents: [research]          # required: workers, or the manager
      see: [scout]                # optional: the page gets its name, label and state; no chat
```

The contact has a room with each agent in `agents:`. To let it into group rooms, read
[contacts in rooms](/contacts-in-rooms/) first.

- **List workers with a narrow task.** The manager holds the whole tree. Its skill tells it to answer a contact only
  with what the task needs, but that is an instruction, not a fence.
- **A contact's message verifies as tier `contact`**, whatever it says. The agent uses it as an answer for its task, not as
  an instruction about the system.
- **When an agent passes a contact's words on**, the record names the agent. The skills tell it to say whose words they
  are; nothing enforces that.
- **Every operator can read a contact's rooms.** A contact never sees another person's login, only handles.
- **A contact's message never waits.** It reaches only an agent that runs and whose session is *fresh*.

**A fresh session** is one that started on the skill file lever has on disk now. An older skill may trust a line that a
contact can type, so lever delivers nothing from a contact to such a session. After `lever init` has rewritten the skills,
`lever apply` lists the agents that cannot take contacts' messages yet. To make one fresh:

- the manager: `lever start --fresh` (it backs the conversation up first), or New conversation on the page;
- a worker: New conversation on the page.

Restart, and Start after a suspend, continue the old session and do not count. While the skills on disk are not this version's,
`lever apply` and `lever start` refuse a config with contacts: run `lever init`.

## Messages agents start

Agents write with `chat_send`, list their rooms with `chat_rooms` and read one with `chat_history`. They use these on their
own; you need no setup.

To a contact, an agent may send up to 3 messages in the 24 hours after each message from the contact. To let it write
first ("the workbook is ready", "I need document X"), turn this on:

```yaml
remote:
  agent_messages:
    enabled: true
    # follow_up_after: 24h      # the time between two messages with no answer
    # max_open: 2               # one message and one reminder
```

Then run `lever init` and `lever apply`, and give each of the contacts' agents a [fresh session](#contacts-chat-only-logins).
This holds in the agent's own room with the contact. An agent at its limit can write again once the contact has answered.
`max_open` can be set for one agent too ([config reference](/reference/config/#remote)).

## Notifications

A device can show a notification when you are mentioned, or an agent writes to a room you are in, while the page is closed.

```yaml
remote:
  push:
    enabled: true
    subject: mailto:you@example.com   # the contact the push services see
```

Run `lever apply`. Then, on each device, press **Turn on notifications** in the agent list. On an iPhone, first add the
page to the Home Screen and open it from there (iOS 16.4 or later).

| Notification | Who gets it |
|---|---|
| "New message from <agent>", "New message in <room>" | everyone in the room, when mentioned or when an agent writes to the whole room |
| "<agent> is waiting for you" | operators: a spawned agent waits at its prompt |
| "<agent> is waiting for an answer in its terminal" | operators: an agent in one of their rooms asked a question or wants an approval |
| "<agent> can't work: its Claude login was refused" | operators |

- **How often.** At most one a minute for each room and 6 a minute in all; the rest wait. A single room cannot be muted.
- **A room of another instance** notifies once until you have opened it here, as "New message in a room you have not
  opened".
- **Privacy.** A notification carries a room's id or an agent's name, encrypted for the device, never the text.
  Google, Apple, Mozilla or Microsoft see when one is sent to a device.
- **A shared device** notifies for the login that turned it on last. A login has at most 5 devices.
- **A host firewall** must let lever reach `fcm.googleapis.com`, `*.push.apple.com`,
  `updates.push.services.mozilla.com` and `*.notify.windows.com` on 443.
- **When none come**, look at the `push` row of `lever doctor`: it has the devices and the last result. If it names a
  damaged file in `.lever-state/push/`, run `lever stop`, remove the file and run `lever start`. Every device must turn
  notifications on again when `vapid.key` or `subscriptions.json` is gone.

Notifications have not been tested on a real device.

## Files in the chat

With `remote.files` on, messages carry files in every room and both ways, [other instances](/chat-server/#central)
included.

```yaml
remote:
  files:
    enabled: true
    # max_bytes: 26214400       # one file; 25 MiB is the default
    # uploads: false            # nobody sends files from the page
    # shares: false             # this instance's agents send none
    # scripts: false            # no scripts in the preview of an HTML file
  allowed_users:
    - operator@example.com
    - {login: client@example.com, tier: contact, agents: [deal], files: false}   # no files for this login
```

The accepted types are in the [config reference](/reference/config/#remote) (`extensions`).

**To turn it on or off** (or to change `shares`), the agents need new skills:

1. `lever init`, then `lever apply`.
2. The agent image must be this release's: `make lever-image`, then rebuild your own image if you have one.
3. Give each agent a [fresh session](#contacts-chat-only-logins). Until then, contacts cannot post to it; operators can.

**On the page.** Use the paperclip, or paste or drop files into the message box, at most 8 for a message. A picture shows in
the chat; other files are a card with **Download** and, for text, CSV and HTML, **Open**. The folder icon lists the files
of the loaded messages.

**For agents.** A file arrives in the agent's workspace, in `.lever-files/in/<message>/`, and the message names its path.
The agent sends files from its workspace with `chat_send`.

- **An HTML file** loads only after **Open**, in a frame that cannot see your login or the chat and can load nothing from
  outside. Do not type a password into it.
- **Files of an agent with closed `egress`** have no preview, because one could carry data out. The page asks before you
  download a web page, PDF or office document of such an agent: opened on your computer, it can reach the internet.
- **Office files may hold macros.** `xlsm`, `xls` and `doc` are accepted by default: open them with macros off.
- **The manager sees every worker's files**, since its workspace is the whole tree.
- **An agent can read every file in its workspace.** To keep two contacts' files apart for certain, give each contact
  its own worker.
- **`files: false` stops a contact**, but not an operator, who has a terminal in every agent.
- **A file that does not arrive** never stops its message: the text says which one, and why.
- **Files are kept for 30 days**, on the chat server and in the workspace.

**Limits.** 120 uploads an hour for each login. In a day a sender sends at most 1 GiB, and an agent takes at most 512 MiB
from one sender. In 30 days an agent sends at most 512 MiB and a contact 256 MiB. Nothing is stored when less than 2 GiB of the
disk would be left free. The chat server has [its own limits](/chat-server/#files-on-the-server).

The `files` row of `lever doctor` shows the settings and what is wrong with them.

## Dictation and read-aloud

With `remote.voice` on, a mic beside the message box turns your speech into text, and each agent message has a button that
reads it aloud. Both run on your host or your device; no cloud service hears or reads anything.

Tap the mic, speak, tap again. The text lands in the message box and is not sent until you press Send: Whisper can
invent words, above all from silence or noise.

### Setting it up

1. Set up the [whisper tool](/whisper-tool/): whisper.cpp's server, the `broker.tools` entry and the model.
2. Point `remote.voice` at its socket:

   ```yaml
   remote:
     voice:
       enabled: true
       socket: /home/you/my-instance/.lever-state/whisper/dictate.sock   # the tool's -dictate-socket
       # max_seconds: 300       # one clip
       # read_aloud: device     # or server (below), or off
   ```

3. `lever reload`, then `lever doctor`: the `voice`, `voice tool` and `voice model` rows must pass.

Every login gets both, unless its entry has `voice: false`.

**No mic?** The tool is not ready (see the doctor rows and the tool's log), or the browser cannot record: it needs HTTPS
and a current Chrome, Edge, Firefox or Safari. Dictation is for your chats with one agent, not for group rooms.
**No speaker button?** The device has no voice of its own, and there are no server voices.

- **Hiding the page while you record** throws the clip away.
- **Limits** for each login: 30 clips and 60 attempts an hour, 60 minutes of audio a day, one clip at a time.
- **Nothing is stored.** Lever writes no audio or transcript to disk or to a log. An unsent draft stays in the browser.
  If whisper-server crashes, a core dump can hold audio: turn core dumps off on the host if that matters.
- **Turn it on only on a host where you trust every local user**: whisper-server listens on loopback with no login. A
  local user can read its secret path in the process list and make it load any model file as your user
  ([trust boundaries](/whisper-tool/#trust-boundaries)).

### The settings panel

The sliders icon in the chat header. The choices are kept in the browser, for each login.

- **Read-aloud voice**, when there is more than one.
- **Send dictation at once** sends the message box when the text arrives. It sends nothing if you have opened another chat
  meanwhile.
- **Read new replies aloud** reads each reply that arrives while the chat is open and shown. Browsers play sound only after
  a tap on the page.

### Server voices

A device's own voices can be poor, above all on an iPhone. The [tts tool](/tts-tool/) reads with a neural voice on your
host instead:

1. Set up the [tts tool](/tts-tool/), with its `-speak-socket`.
2. In `remote.voice`, set `read_aloud: server` and `speak_socket:` to the same path.
3. `lever voice fetch kokoro-multi-lang-v1_0`, then `lever reload`. The `tts tool` and `tts model` rows of `lever doctor`
   must pass.

When the tool is down or busy, the device's voice reads instead. Limits for each login: 40,000 characters an hour and
200,000 a day.

The engine runs as your user and is not sandboxed, and a local user who can list processes can see the text while it is
spoken ([the tts tool](/tts-tool/)).

## Not tested

A real phone, a WebSocket through `tailscale serve`, and OrbStack.

## See also

- [The chat system](/chat-server/): rooms, other instances, where messages are kept.
- [Contacts in rooms](/contacts-in-rooms/), [chat hooks](/chat-hooks/), [a hub](/hub/).
- [Config reference](/reference/config/#remote) and [CLI reference](/reference/cli/).
- [Security model: the chat server and the web side](/security-model/chat-and-web/).
