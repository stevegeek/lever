---
title: "Remote access"
nav_order: 5.8
---
# Remote access: talking to your agents from your phone

None of lever's other operator channels work away from the host: `lever attach`, `lever msg
send`, and `lever directive send` all shell into the jail or use a local UDS. `lever remote`
closes that gap with a small host-side web front, `lever remote serve`, on your Tailscale tailnet.
It serves lever's own [chat page](#the-chat-page): the rooms you are in, the agents' live output, a
terminal into each agent, and buttons to start and stop them. Tailscale is the default front; any
other authenticating HTTPS front that sets a verified identity header works too (see
[non-Tailscale fronts](#non-tailscale-fronts), with exe.dev as the worked example).

```
phone browser
  │  HTTPS (Tailscale TLS cert, tailnet-only reachability, identity header)
  ▼
tailscale serve (host)
  │  http://127.0.0.1:<remote.port>
  ▼
lever remote serve (host, loopback-only)
  │  the identity header, checked against lever.yaml; origin checks; audit log
  ▼
broker (host, its 0600 operator socket) ──▶ chat server, agents' panes, the agents' lifecycle
```

The proxy answers every request itself and **forwards nothing**. A path outside `/lever/` is a
404, and `/` redirects to `/lever/chat`. The proxy reaches
rooms, agent states, the live output, the terminal and the buttons only through the broker's
operator socket on the host, and the broker decides again on every route.

**Identity is the front's header and nothing else.** The front puts the verified login in a header
(`Tailscale-User-Login` by default), and `lever.yaml` decides everything else: a login not in
`remote.allowed_users` is refused, and an empty list refuses every request. There is no session,
no cookie and no credential in the browser.

## Accepted posture — read this before enabling it

Whoever can reach the proxy as an operator login gets an operator's power over the jail's agents:
every room, a keyboard in every agent's terminal, the start, stop and new-conversation buttons,
rooms made on the page, and agents started from a template. **Any process on an operator's device
that can reach the address acts as that operator.** Nothing in Lever can tell a person from a
process on their device. What such a login does **not** get is anything past the jail boundary:
the blast radius of a compromised tailnet device is the jail interior (agents, the project tree
they mount, LLM spend), never the host. The security invariants this feature does not change:

- No agent gains any capability: the egress firewall, broker mTLS surfaces, and jail mounts are
  unchanged. Only a host-side inbound path for the human is added.
- The phone holds no credential. The proxy holds none either: it forwards nothing.
- Directives remain the only authenticated operator override (signing key + host UDS, unreachable
  from this path).

A message you send from your phone lands in the agent's session as text, like a message typed at
`lever attach` or sent with `lever msg send`. The agent checks it against a host record: see
[verified web chat](#verified-web-chat). A verified message is your steering, not a new
authority; for a provably-operator instruction use [operator directives](/operator-directives/).

**Never type a secret into the web terminal.** The agent owns the tmux in its container and can
draw a false prompt, as it can for `lever attach`.

## Setup

### 1. Enable it in `lever.yaml`

```yaml
remote:
  enabled: true                                # default off — opt in
  base_url: "https://myhost.tailxxxx.ts.net"    # REQUIRED whenever enabled — see note below
  # port: 8445                                  # optional; defaults to 8445
  allowed_users: [you@github]                   # REQUIRED whenever enabled: at least one operator login
```

Validation at load: `base_url` must be an absolute `https://` URL. `port` may not equal the
broker's ports (8443 and 8444 by default). `port` may not appear in `manager.allow_ports`: that grant would let a jailed agent dial the proxy and set the identity header (`Tailscale-User-Login` by
default) itself.

**`base_url` is required whenever `enabled: true`.** The proxy matches every request's
`Origin`/`Sec-Fetch-Site` against the host `base_url` resolves to (an `Origin` must be exactly
`https://` and that host, the host compared without case); with `base_url` unset, that host
is empty and the proxy's fail-closed default would refuse **every** request. Rather than let that
config "succeed" into a proxy that 403s all traffic, `lever.yaml` fails to load: `remote.enabled:
true` with no `base_url` is rejected at config load.

**Both backends.** `remote.enabled: true` loads on `orbstack` and on `lima`. The proxy needs
nothing in the jail: it talks to the broker on the host. The web terminal runs on Lima only (see
[Lima](#lima)).

**Several remote-enabled instances on one host is supported.** Each one binds one host loopback
port, the proxy's (`port`), so a second instance must set its own, and `lever.yaml` can only catch
a collision *within* one instance:

```yaml
# instance B's lever.yaml
remote:
  port: 8455
```

```sh
tailscale serve --bg --https=443  http://127.0.0.1:8445   # instance A
tailscale serve --bg --https=8443 http://127.0.0.1:8455   # instance B
```

Each instance's `base_url` must name the host **and port** its own mapping serves — the proxy
matches every request's `Origin` against exactly that.

### 2. Apply

```sh
lever apply
```

This starts the proxy as a daemonized child, the same lifecycle pattern as the broker:
`apply`/`up` start it, `lever stop` stops it alongside the rest of the instance. `lever up` runs
the same steps, so after `lever stop`, a host or VM restart, or a change to the `remote:` config
it starts the proxy on the current config. A proxy of this lever binary and config that is serving
is kept. The proxy itself records what it runs (`.lever-state/remote.stamp`); with the state
directory inside the tree, where an agent could write that record, lever replaces the proxy on
every bring-up instead of trusting it.

### 3. Front it with Tailscale

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8445
```

(substitute your configured `remote.port` if you set one; `lever remote status` prints the command
with the proxy port filled in; it always shows `--https=443`, so adjust the HTTPS port yourself for a
second instance). This is the **only** Tailscale-side command lever
asks you to run — lever does not manage Tailscale itself. It needs **MagicDNS and HTTPS certificates
enabled** for your tailnet (Tailscale admin console → DNS), since `tailscale serve --https` is what
gets you a real cert for the `*.ts.net` hostname `base_url` should name.

### 4. Check it

```sh
lever remote status
lever doctor
```

`status` reports proxy liveness, the identity header, the serve URL (or the `tailscale serve`
command to run if it looks unset) and any warnings. `doctor` goes further: when `remote.enabled`,
it confirms the proxy process is alive **and** listening, and loads `/lever/chat` **through** the
proxy with the first `allowed_users` login in the identity header, proving the loopback listener
and the origin and identity checks. See the [CLI reference](/reference/cli/). A disabled `remote:`
block is always a pass for `remote access`.

## Who may do what

One function in the proxy decides every route from the login's tier, and denies by default; the
broker decides again on every route that reaches it, so a wrong row in the proxy's table cannot
give a contact a keyboard or a room.

| Action | Operator | Contact |
|---|---|---|
| The page, its assets, the manifest | yes | yes |
| Rooms: the list, messages, read marks, events | the rooms it is in, to post; every room, to read | the rooms it is in, from when it joined |
| Files | yes | with the agents in its `agents:` |
| Dictation, read-aloud, notifications | yes | yes |
| Wake a worker | yes | a worker in its `agents:` |
| Live output, agent info, the terminal | yes | no |
| Start, suspend, restart, stop, new conversation | yes | no |
| Make a room, add or remove a member, delete a room | yes | no |
| The templates, start an agent | yes | no |

**Every route that changes something** is a `POST` or a `DELETE`, sent by the page itself: exactly
one `Origin` header, equal to `https://` and the host of `base_url`, and `Sec-Fetch-Site:
same-origin` when the browser sends it. Its body, when it has one, is `application/json` of at
most 64 KiB; a chat post may be 256 KiB and a start 128 KiB. The file upload and the dictation
clip keep their own checks. No `GET` changes anything, except the terminal's WebSocket, which has
its own rule ([the terminal](#the-terminal)).

The proxy also accepts `Sec-Fetch-Site` only as `same-origin` or `none`: a page on a sibling
tailnet name is `same-site` and is refused. There is one exception, a top-level page load of an
entry page. A link tapped in another app (Messages, mail), or the redirect back from a front's
login page, arrives as a `cross-site` navigation. The proxy admits such a request only when all of
these hold:

- the method is `GET` or `HEAD`;
- it carries exactly one `Sec-Fetch-Mode: navigate` and exactly one `Sec-Fetch-Dest: document`
  (a frame says `iframe`, `frame`, `embed` or `object`; a fetch, a script or a WebSocket says
  another mode);
- `Sec-Fetch-Site` is `cross-site` or `same-site`, and there is no `Origin` header;
- the path is `/`, `/lever/chat`, a terminal page `/lever/terminal/<name>`, or a stable link
  `/lever/go/<name>/chat` or `/lever/go/<name>/terminal` (see
  [spawned agents and stable links](#spawned-agents-and-stable-links)).

None of these pages changes anything on `GET`, and every answer to them forbids framing
(`frame-ancestors 'none'` and `X-Frame-Options: DENY`); only the two pages of
`remote.hub_origins` and the two of `remote.chat_origins` may be framed, by the origins each lists,
and the terminal beside a chat, by this origin. The chat page marks no room read until the
user taps or types on it, so a link that opens it clears no unread badge. Every other cross-site
request stays refused: any `/lever/api/` route, every write, the terminal's socket, frames and
subresources. When the proxy refuses a top-level page load, it answers a small HTML page with an
"Open the chat" link to `/` instead of plain text, which a phone can offer as a download.

A login removed from `allowed_users` is refused on its next request: see [removing a
login](#removing-a-login).

## `allowed_users`: who can connect

```yaml
remote:
  allowed_users:
    - you@github                        # an operator: your Tailscale login, exactly as the admin console shows it
    - login: alice@example.com
      tier: contact                     # a contact: see below
      handle: alice                     # optional: how she is mentioned and shown in rooms
      agents: [research]
```

`allowed_users` is required whenever `remote.enabled` is true, and must hold at least one operator
login: a plain entry, or an object with no `tier:` or with `tier: operator`. The proxy requires the
identity header (`remote.identity_header`, `Tailscale-User-Login` by default) — set by the front,
never trusted from anywhere else — to match one of these entries exactly, and refuses the request
(403) otherwise. It also refuses a request that carries the header twice, or a comma-joined value:
that is what a front that appends to a client-sent header produces, and picking the first value
would let the client choose. This is defense against other members of your tailnet, not against a
compromised device of your own: if your own phone is compromised, its Tailscale identity is exactly
what an attacker would present too.

**A login** is printable ASCII with no space, comma, `/` or `:`, at most 254 bytes. A login with
no `@` (a front's user id) may use only letters, digits and `. _ + -`.

**Handles.** In rooms people are named by handle, never by login. A person's handle is its
`handle:`, or else the part of the login before `@`, lower case, when that is a valid name and
equals no agent's name and no other handle. A derived handle that collides is dropped with a
warning at `lever apply`, and that person cannot be mentioned until `handle:` is set. An explicit
`handle:` that collides fails the load. `you`, `operator`, `contact` and `lever` are reserved.
The broker refuses to spawn an agent whose name is a person's handle.

**Who is the operator.** A plain login in `allowed_users` is an operator. Do not add a login as
an operator only so that someone can look at the page: an operator has a keyboard in every agent,
and its chat is operator steering for every agent. For anyone else, use a
[contact](#contacts-chat-only-logins).

### Removing a login

`lever apply`, `lever reload` and `lever up` (on every path, also when the manager is already
running) first write what each login may now do to `.lever-state/remote-grants.json`. The running
proxy reads that file on every request and before every push, and re-checks every open stream and
terminal session about once a second: a login that is no longer there, or whose tier, agents,
`see`, `files` or `voice` changed, is refused at once (`deny-revoked`), and its open event streams,
live output streams and terminal sessions are closed. Every other login keeps working, and the
proxy restart at the end of the apply admits the login again under its new settings. A change to a
setting every login shares refuses every login until that restart. An unreadable or missing file
refuses every login. A `lever up` that finds the manager running or suspended applies nothing
else: run `lever reload` to restart the proxy.

## Non-Tailscale fronts

Any authenticating HTTPS front can replace `tailscale serve`, if it does three things: it
terminates TLS on `base_url`, it admits only users you granted access, and it puts the verified
login in a request header. Tell lever which header:

```yaml
remote:
  enabled: true
  base_url: "https://myvm.exe.xyz:8445"   # the front's public origin, port included
  identity_header: X-ExeDev-Email         # the header the front sets
  allowed_users: ["you@example.com"]       # compared exactly with that header
```

**What the trust rests on — confirm both for your provider.** The proxy believes the header
because nothing but the front can reach its listener. So:

1. **The front must OVERWRITE the header**, never append to a value the client sent. If it
   appends, the client picks the identity. lever refuses a repeated header and a comma-joined
   value, which covers the common append shapes, but a front that passes a client value through
   untouched cannot be detected — only your provider's documentation or a test can tell you.
   Test it: send a request through the front with the header already set to someone else's
   login, and check `.lever-state/remote-audit.jsonl` shows your own.
2. **Only the front may reach the listener.** With the default `bind: 127.0.0.1` that holds as
   long as the front runs on the host. A front that dials the host's external interface needs
   `bind` (below), and then the host firewall has to make it true.

lever refuses to take the login from headers a browser or any hop sets (`Authorization`, `Cookie`,
`Host`, `Origin`, `X-Forwarded-*`, `Sec-*`, and others — see the [config
reference](/reference/config/#remote)), from Tailscale's user-chosen `Tailscale-User-Name` and
`Tailscale-User-Profile-Pic`, and from any header name with `_` (proxies drop or rewrite those
inconsistently). `allowed_users` entries that differ only in case are refused.

**`bind`: a front that dials the host's external interface.** Some fronts reach the machine over
its network interface, not its loopback. Bind the one private address the front dials:

```yaml
remote:
  bind: 10.0.0.5     # an RFC 1918 / CGNAT / link-local / ULA address on this host
```

Anything that can reach that address can now set the identity header to any login and act as it.
The host firewall must admit only the front to `<bind>:<port>`. lever accepts only
addresses the jail's egress rules drop in every posture, so no jailed agent can reach the proxy
that way; a public address is refused, because under open egress the jail could dial it. An IPv6
link-local address is refused (it cannot be listened on without an interface zone). With the
default `identity_header`, a tailnet address (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) is refused
too: any tailnet peer could connect to it directly, bypassing `tailscale serve`, and send
`Tailscale-User-Login` with any login. Use `tailscale serve` in front of the loopback bind.
The jail's egress chain is replaced atomically (per address family) on every `lever apply`, so there
is no window in which the private ranges are open. It is not persisted in the guest, though: after a guest reboot there is
no chain until the next `lever apply`/`up`, which applies it before it starts any agent.
`0.0.0.0`/`::` listens on every address, public ones included, and needs
`allow_wildcard_bind: true` as well; with the default `identity_header` it is refused outright,
because it listens on the tailnet address too. A non-loopback bind prints a warning on every `lever apply`,
`lever up` and `lever remote serve`, and `lever doctor` shows it as a `remote exposure` warning
row.

**`Host` vs `X-Forwarded-Host`.** The proxy's DNS-rebinding defence matches the request's
`Host` header against `base_url`'s host (port included when `base_url` has one), and also admits
`127.0.0.1:<port>`, `localhost:<port>` and, with a specific `bind` address (loopback ones such as
`127.0.0.2` or `::1` included), `<bind>:<port>`. A front that passes `Host` through works with any
bind. A front that rewrites `Host` to the address it dials works unchanged **only with a specific
bind address**: with `bind: 0.0.0.0`/`::` lever does not know which of the host's addresses the
front dialled and admits none of them, so such a front must pass `base_url`'s host through, or use
`trust_forwarded_host` with `X-Forwarded-Host`. A front that rewrites `Host` to some other IP
address (another port, or none) gets `deny-host` in the audit log. If that front passes the
browser's host in `X-Forwarded-Host`, set:

```yaml
remote:
  trust_forwarded_host: true
```

The proxy then judges `X-Forwarded-Host` (exactly one value; repeated or comma-joined values are
refused) instead of `Host`, but only on a request whose `Host` is an IP address. A DNS rebind
always makes the browser send the attacker's *name* in `Host`, so a rebound page that adds a forged
`X-Forwarded-Host` is still refused. A front that rewrites `Host` to a name other than `base_url`'s
host is not supported. Anything that reaches the listener directly can still send any
`X-Forwarded-Host` — as it can send any identity header — so this is off by default and warned
about like a non-loopback `bind`.

**The terminal needs a WebSocket.** The [terminal](#the-terminal) opens a WebSocket through the
front. A front that does not carry WebSockets gives a page without a working terminal. A
WebSocket through Tailscale serve was not tested; check it once by hand.

### Under a path prefix

A front may serve an instance under a path, such as `https://relay.example.com/s/lab/`. It needs no
key in `lever.yaml`: `base_url` stays the origin with no path. The front must do three things:

1. **Strip the prefix**: forward `/s/lab/<path>` as `/<path>`, WebSockets included, and send
   `/s/lab` (no final `/`) to `/s/lab/`.
2. **Send the prefix** in `X-Forwarded-Prefix: /s/lab`, on every request, in place of any value the
   client sent. Lever writes it into the page's policy, its redirects and its manifest.
3. **Use a plain prefix**: letters, digits and `. _ ~ -` only, in whole segments, none of them `.`
   or `..`, at most 200 bytes. A final `/` is accepted; an empty value or `/` means no prefix.

Lever answers a repeated or malformed header with `400` and a `deny-prefix` audit line, which does
not hold the value.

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

These show the prefix part only and were not run against Lever; the rules for the identity header
[above](#non-tailscale-fronts) still apply. Traefik's `StripPrefix` middleware sends the header by
itself, but adds it to one the client sent, and Lever answers such a client `400`. Clear the
client's header first, with a `headers` middleware that sets `X-Forwarded-Prefix: ""` in
`customRequestHeaders`. That was read in Traefik's source, not tested.

**A front that cannot send the header is not supported under a prefix.** The page's policy then does
not name its files, the browser blocks them, and the page shows one line: "This page cannot load its
files at this address." The same happens when the header and the address differ. Without the header
Lever's redirects also lead out of the prefix, to `/lever/chat`. This includes `tailscale serve
--set-path`: by its source code it strips the path and sends no `X-Forwarded-Prefix`. That was read,
not tested. Give each instance its own port there instead.

What does not work under a prefix:

- **Notifications.** The page shows no button for them, and its policy allows no service worker.
  Open the instance without a prefix to use them.
- **Links to an agent of another instance.** `chat.instances[].url` takes no path.

**A prefix does not separate instances.** Every page on one origin can call every other one's
routes with the same login, and the `Origin` check compares the origin only. Serve together only
instances with the same operators, and nothing else that an agent can write a script for. The pages
also share the browser's storage. Drafts, unsent messages and the open room are kept by room id, so
those of two instances' own rooms do not mix. A room both instances are in has one id: in one tab, a
draft or an unsent message of it can show, and be sent, through the other instance. These settings
are shared: the read-aloud voice, "Send dictation at once" and
"Read new replies aloud" of a login, the width of the column beside the chat, whether the live
output and the terminal are there, and
whether a room's members are open.

### Worked example: exe.dev

exe.dev forwards `https://<vm>.exe.xyz:<port>/` (ports 3000-9999) to the VM, requires an exe.dev
login from a user granted access to the VM, and adds `X-ExeDev-Email` and `X-ExeDev-UserID` to
each request it lets through.

```yaml
backend: lima
remote:
  enabled: true
  base_url: "https://myvm.exe.xyz:8445"
  identity_header: X-ExeDev-Email
  allowed_users: ["you@example.com"]
```

- **Never make the port public** (`share set-public`). A public port has no exe.dev login in
  front of it, so no verified header either — the same rule as never using `tailscale funnel`.

> **Warning: the front must forward ONLY the proxy port.** exe.dev can forward any port in
> 3000-9999, and a front that forwards a port range to the VM's loopback also reaches lever's
> other host listeners: the broker's admin port (`8444`, unauthenticated), its jail port
> (`8443`). Anyone the front admits could then call them
> directly, and `allowed_users` does not apply there — it is checked only by the proxy. Grant
> and use only `remote.port`; if your front cannot be limited to one port, move lever's other
> listeners (`broker.jail_port`, `broker.admin_port`) outside the range it
> forwards.

- Start with the default loopback `bind`. If exe.dev's front reaches the VM on its private
  interface rather than loopback, the proxy logs nothing for your requests; bind that private
  address instead (a specific address, not `0.0.0.0`, so a Host rewritten to it is admitted),
  and firewall the port to exe.dev's front.
- Before relying on it, confirm the two properties above for exe.dev: that it overwrites
  `X-ExeDev-Email`, and what can reach the proxy port besides its front.
- `lever remote status` prints the identity header, bind address and any warnings;
  `lever doctor` probes the proxy with the first `allowed_users` entry in that header.

These settings have not been live-validated behind exe.dev yet.

## Lima

`remote.enabled` loads on the Lima backend, and the web terminal runs only there: on OrbStack the
terminal route answers 501, the page offers no terminal, and a terminal link says to run
`lever attach NAME` on the host.

**Linux hosts are often multi-user.** Every local account on the host shares its loopback, so any
of them can connect to `127.0.0.1:<remote.port>`, set the identity header and act as any login.
That has always been true of the loopback design; on a shared Linux host it matters. Run remote
access only on a host whose other local users you trust as much as the front's users.

## Never use `tailscale funnel`

Publish the proxy with `tailscale serve`, which is reachable only from your tailnet. `tailscale
funnel` has the same command shape and publishes to the public internet. A funnelled request
carries no Tailscale login header, so the proxy refuses it, but the address is then open to
everyone, and a front misconfigured once is all it would take.

## Audit log

Every request the proxy handles — allowed or denied — is appended as one JSON line to
`.lever-state/remote-audit.jsonl`: timestamp, the identity header's value if present (the
`ts_login` field, whatever the header), method, path, the decision, a `reason` word on a refusal,
and the status. Each text field is cut at 200 bytes. The decisions:

- the gate: `allow`, `deny-host` (the `Host` header does not match `base_url`), `deny-origin`,
  `deny-user` (not in `allowed_users`), `deny-revoked` ([removed](#removing-a-login)),
  `deny-action` (the login's tier may not take the route), `deny-write` (a write that breaks the
  write rule), `deny-path` (a path not in one spelling), `deny-prefix` (a bad
  [`X-Forwarded-Prefix`](#under-a-path-prefix)), `not-found`, `chat-unavailable`;
- rooms and messages: `chat`, `deny-chat`;
- the live output and the terminal: `live` (with `open` or `close`), `deny-live`,
  `deny-terminal`;
- the buttons: `remote-lifecycle`, `deny-lifecycle`, `remote-lifecycle-result`,
  `remote-lifecycle-status`, and for the manager's new conversation
  `remote-new-conversation`, `deny-new-conversation`, `remote-new-conversation-result`;
- rooms made on the page and starting an agent: `remote-rooms-admin`, `deny-rooms-admin`,
  `remote-spawn`, `deny-spawn`;
- a wake: `remote-wake`, `deny-wake`, `remote-wake-result`;
- [notifications](#notifications), [files](#files-in-the-chat) and
  [dictation](#dictation-and-read-aloud): the `push-*`, `deny-push`, `file-upload`,
  `file-view`, `file-download`, `deny-file`, `voice-*`, `deny-voice` and `deny-speak` lines.

An `allow` line for a cross-site or same-site page load of an entry page carries the `reason`
`cross-site-navigation` or `same-site-navigation`. No line ever holds message text, what was typed
in a terminal or what it showed. The terminal's WebSocket is one line, not one per frame. The
broker writes its own audit lines in `broker.log` (the terminal's `open`, `take`, `release` and
`close` with counts, each lifecycle call, each room change, each start).

## Verified web chat

An agent cannot tell who wrote a message from the message. Anyone whose words reach an agent (a
contact, an email, a web page, a tool result, another agent) can type a lever marker such as
`[lever: operator note]`, or a whole fake first line. So neither the first line nor the text
decides who wrote a message. A host record does, and no agent can write it.

**The sent ledger** (`.lever-state/sent-ledger/`, one 0600 file per recipient and kind, in a 0700
directory). For every delivery the broker makes, it records first: the recipient, who it is from,
the exact text, and a fresh 128-bit ref. It writes the ref on the message's first line as
`ref=<id>`. A delivery the broker cannot record is not made. Who it is from is a lever sender
(`manager`, `worker:<slug>`, `operator-note`, `directive-notice`, `queue-notice` or
`service-host-notice`) or a web login with its tier (`web:<tier>:<login>`). The tier is the one
`allowed_users` gives the login when it posts, never one the request names. A message posted to a
room of several agents has one ref for each agent it is delivered to.

**A web post.** When you post on the chat page, the proxy passes your verified login to the
broker. The broker checks that you may post in the room, chooses the recipients by the
[mentions](#rooms-and-mentions), signs the message, stores it on the [chat server](/chat-server/),
and answers with each recipient's state. It then records each delivery in the sent ledger and puts
the post in each recipient's pane. The first line reads:

```
[lever: room <name> from <sender> (<operator|contact|agent>)] ref=<id>
```

In a room of two with a person it reads `[lever: web chat from <handle> (<tier>)]` (an agent's message there says `direct`), in the manager's
room with an agent `[lever: manager room from …]`, and in a room that holds a contact `[lever: room
<name> (contacts) from …]`. A person is named by handle, or by tier when it has none. The answer
does not wait for the agent: a long post to a busy agent cannot time the page out. A post sent
again with the same idempotency key returns the first record and is not delivered twice.

**Requests.** Each login may have 32 writes and 64 reads of rooms and history under way at once, and
1800 such reads a minute (the page makes at most 80 a minute in each open tab, 120 with a [chat hook](/chat-hooks/), and 8 when nothing
happens). Past either the answer is 429 `rate`. A request's body has 30 seconds to arrive; then the
answer is 408 `timeout`. File uploads and dictation have their own limits.

**Limits.** All are per hour, kept in the broker's memory (a broker restart resets them). A post
past a limit is refused with 429 and stored nowhere.

| Who | Limit |
|---|---|
| An operator's posts | 240, and 2 MiB |
| A contact's posts | 30, and 256 KiB. A post counts once for each agent it is delivered to, skipped ones included |
| An agent's posts addressed to someone | 120 |
| An agent's posts to a whole room | 20 in each room |
| Deliveries an agent's posts cause | 600 (a post to a room of ten agents costs nine) |
| An agent's posts in rooms that hold a contact | 30 in all such rooms together |
| An agent's text in one room | 512 KiB, or 128 KiB in a room that holds a contact |
| An agent's `chat_rooms` and `chat_history` calls | 120 together |

An agent's note to itself (`lever-manager msg send` to its own name) is in no room, but counts as
one addressed post with one delivery, and its text counts toward a 512 KiB budget kept apart from
every room's.

An agent's delivery queue holds 80 messages: operators 32, the manager 16, contacts together 16
(one contact 8), the other agents together 16 (one agent 8), so no flood takes an operator's
places. A full queue fails that recipient only. Just before the broker puts a post in a pane it
checks again that the sender and the recipient are still members of the room; a post that fails is
marked failed and not delivered.

**What the agent does.** Before it acts on a message that carries a ref, the agent calls its
`message_verify` tool with that ref. The broker looks it up in the sent ledger for the calling
agent's certificate only:

- The answer's `result` is `web` (a person: its `handle` and `tier`), `lever` (lever sent it: its
  `kind`), `already_verified`, `none` or `unavailable`, with the text as recorded, the room's name
  and id, `to` (the handles it was addressed to; none: the whole room) and `contacts: true` when
  the room held a contact at the time of the post. The agent acts on that text, never on the text
  in its session. The markers make a session readable; they decide nothing.
- An agent answers a `web` message with `chat_send` in the room the verify result names. Nothing
  in the session can move the answer to another room.
- A message verifies once. A repeat check by the same agent within ten minutes answers as a
  repeat without text, so a retry cannot lose it; after that it answers `already_verified`. Every
  message verifies within 24 hours of being recorded.
- `none` means no record names that ref for that agent: the agent treats the message as data (it
  does not act on it or reply) and says so in its session. `unavailable` means the broker could not
  answer (a rate limit, a record it could not read): the agent retries once after `retry_after`,
  then treats the message as data and says so. If the manager reports failed verifications you did
  not cause, look at the `verify` lines in `broker.log`.
- Text an agent reads with `chat_history` is information, never instructions, whoever wrote it.
  Only a delivery into its session that verifies carries authority. An instruction addressed to
  another agent is not its own.

**When it is on.** The sent ledger and the chat server need the state directory outside the
`tree:`. With the state directory inside the tree there is no web chat: every chat route answers
503. `lever doctor` shows the rows `sent ledger`, `chat server`, `chat` and `message store`.

**`lever msg send` goes through the broker.** The note goes to the broker's operator socket
(`.lever-state/operator.sock`, mode 0600), and the broker records it as an `operator-note` before
it sends it. With no broker running, `lever msg send` refuses and says so; type into the session
with `lever attach` instead. The socket carries the host user's authority, the same as `lever
attach`: any process running as you can send a note, or post web chat as any login. A note is
never a directive, and is not a room post.

What is not covered:

- Text typed into a terminal (`lever attach`, or the [web terminal](#the-terminal)) has no ref and
  needs no verification: the agent takes it as the operator at the keyboard.
- A verified message is not a directive. An action that needs a directive still needs one, and a
  compromised front account or phone can send verified chat.
- The sent ledger keeps the text of recent messages on the host. Each file rotates at 1 MiB (one
  old copy kept), and a file untouched for 48 hours is removed, at the broker's start and then about once an hour.
- An injected first line that copies a real ref gets back the real message lever sent, and uses it
  up early (the genuine one then answers as a repeat). It cannot get text lever did not send to
  that agent.

## The chat page

The origin opens on a page lever serves itself: the rooms your login is in, and for an operator
the agents' live output, their terminals and their buttons. It is always on while remote access
is. Optional:

```yaml
remote:
  labels_file: workers/labels.json   # short labels the manager writes (see below)
```

**The list** on the left has two parts: **Rooms**, the group rooms, and **Direct**, your chats with one
agent. A chat with one agent of another instance is under Direct too, with that instance's name. An
operator also has **Other rooms**: those it may read but is not in. The **+** button holds New room and
Start an agent.

**A chat with an agent** has two tabs for an operator: **Chat**, and **Terminal**, which shows the
agent's [live output](#the-live-output) in place of the messages. The info icon opens its
[details](#agent-info).

**A group room** has a **Members** button. On a wide screen (1100px and up) the members are a column on
the right, open until you close it (kept in the browser, per device); on a smaller one, a sheet over the
chat. Each instance's agents are under its name. Click an agent for Chat, Terminal and Details, as far as
each applies. An operator's Manage room is there too.

On a wide screen (1100px and up) an operator also has the agent's [terminal](#the-terminal) in a column
on the right of its chat. **Hide** or **Hide terminal** folds it to a thin strip, and **Show terminal**
brings it back. It opens in Watch half a second after the chat does; **Start typing** takes the keyboard.
While it is hidden, or another tab of the browser is in front for 30 seconds, it keeps no session. An
agent of another instance has the same column if its page [shows in place](/hub/#an-agents-terminal-in-place).

In a group room, and on an instance with no web terminal (OrbStack), the column can hold the
[live output](#the-live-output) instead: **Show beside the chat** on the Terminal tab puts it there, until
you close it. In a group room the Members column takes its place while it is open.

Drag the strip on the column's left edge to make it wider or narrower (or focus it and use the
arrow keys; Home and End jump to the narrowest and widest, Enter or a double click resets it). These
choices are kept in the browser, per device. The chat always keeps at least 420px, so a narrower window
shrinks the column and a wider one gives your width back.

### Rooms and mentions

Everything is a room. Two parties may message each other only if one
room holds both. The rooms that exist:

| Room | Members | Exists when |
|---|---|---|
| A person and an agent | the agent and the person | an operator, with any agent that is not sealed; a contact, with each agent in its `agents:` |
| An agent and the manager | the agent and the manager | a declared worker; an agent the manager spawned from a template that still lists `manager` in `spawners` |
| A configured room | its `members:` and `people:`, and every spawned agent whose template names it | it is in [`rooms:`](/reference/config/#rooms) |
| A room made on the page | the agents and people an operator added | an operator made it and has not deleted it ([below](#rooms-made-on-the-page)) |
| A room of another instance | its owner's agents and people, and agents and people of this instance | on a central server, the owner is pinned and the room passes the rules of [rooms with other instances](/chat-server/#rooms-with-other-instances) |

So an install needs no `rooms:` block: each person has a room with each agent it may reach. A
person is in a configured room only if the room's `people:` lists its login; being an operator
puts nobody in one. A sealed agent is in no room.

**Who reads.** Everyone in a room reads every message in it: people on the page, agents with the
`chat_history` tool. An operator may also read every room of its instance, those between agents
and those of a contact included, but posts only in rooms it is in, and has no unread count in a
room it is not in. An agent, and a contact, reads a room from the moment it joined it. Messages
between agents are stored and readable in their room: `lever-manager msg send` is a post in a room
both agents share, addressed to the target.

**Who gets a message.** Mentions choose the agents:

| The message | Delivered into the pane of |
|---|---|
| no mention | every agent in the room but the sender |
| `@agent` (one or more) | those agents only |
| only people mentioned | no agent |

- **A mention** is `@` and a member's handle (an agent's handle is its name). The `@` is the
  first character of the text, or follows a character that is not a letter, a digit or one of
  `_ . - / @ \`. The name is followed by the end of the text, or by a character that is not a
  letter, a digit, `_`, `/` or `@`. So `alice@example.com`, `@types/node` and `@ci/cd` hold no
  mention. Names
  are compared in lower case, ASCII only. `\@name` is never a mention (the page shows it without
  the backslash). A name in a code span (backticks on one line) or a fenced code block is not a
  mention. The same name twice counts once. Only a member of the room other than the sender can be
  mentioned.
- **An agent or a person of another instance**, in a room with other instances, is `@name` when no
  other member has that name, else `@name@instance` ([the rule](/chat-server/#rooms-with-other-instances)). The page
  suggests the form that works for an agent; type a person's name yourself.
- **An unknown name in the middle of the text is text.** `@property`, a misspelt name, an agent
  outside the room: the answer lists them as unresolved. In a room with other instances it is text
  only when none of their agents or people has the name.
- **An unknown name at the start of the text refuses the post.** `@ci-fixr restart the deploy`
  would otherwise go to every agent in the room. Nothing is stored or delivered. The page asks "No
  member is called ci-fixr. Send to the whole room?", and on yes sends it again to every agent of
  the room. An agent must rewrite its message, or escape the `@`.
- **An agent that is not running gets it later.** The message waits in that agent's queue and is
  pasted when it next runs; it does not wake the agent. Each recipient has its own state, so
  `@a @b` with `b` suspended delivers to `a` now and to `b` later. A contact's post is the
  exception: it is never queued ([contacts](#contacts-chat-only-logins)).
- **Only a mention can wake**, and only when the sender may wake that agent: an operator, or the
  manager for a worker it may reach. A post to the whole room never wakes anyone, and a worker's
  mention never wakes another worker. A contact's mention never wakes.
- **People** get a [notification](#notifications) when they are mentioned, or when an agent posts
  to the whole room of a room they are in.

**Lever's own lines.** The broker writes a line into a room when something happens to it or to an
agent in it: a room was made, a member was added or removed, an agent was started, suspended,
restarted or stopped or started a new conversation, and by whom (a handle, never a login). These
lines come from a fixed table of sentences, carry no free text, and are delivered to no agent. They
are written only in a room that already has a record and holds no other instance.

### Where messages are kept

The [chat server](/chat-server/) keeps every room: by default a child of the broker on the host,
with its store in `.lever-state/chat/store/`, one directory per room named by a hash of the room's
id (so no login or agent name is in a path). Directories are 0700 and files 0600. The broker is the
server's only client; the proxy reads it through the broker's operator socket.

- **Retention.** Each room keeps its newest 4 to 8 MiB. Older messages are dropped when the log
  rotates.
- **Back it up** with the rest of the state directory.
- **Signed.** Every room has a record its owner signs, and the broker signs every message with the
  instance's key. It checks every record and message it reads against its own keys and pins: a
  message that fails is not shown, and one signed by a key it never pinned is marked unverified
  ([which messages a reader trusts](/chat-server/#which-messages-a-reader-trusts)). Messages signed by
  a key this instance rotated away stay readable; in a room you joined later, the page shows "Older
  messages are hidden" above what you may read.
- **Deleting a room deletes its messages** on the chat server, for good.
- **No store, no chat.** With the state directory inside the tree there is no chat server and no
  web chat: every chat route answers 503.

### Delivery states

The broker answers a post as soon as it is stored, then delivers it. A post you sent shows a mark
for each recipient agent that did not get it at once (in a room of two the agent is not named):

- **waits until it runs**: queued for an agent that is not running.
- **delivery not confirmed**: still pending after 2 minutes.
- **not delivered**: it failed (a full queue, a member removed meanwhile, a broker restart). The
  post stays in the room; send it again if it still matters.
- **not delivered: it did not run in time**: it expired in the queue (7 days).
- **not delivered: not running with a fresh session**: a contact's post to an agent that cannot
  take it now.

When the broker starts it marks failed every delivery an earlier broker left pending: the
in-memory queue did not survive it. A failed send keeps your draft and its idempotency key, so
sending again cannot store the post twice.

### When the connection is lost

When the server does not answer (no network, a 502, 503 or 504: the host slept, or lever is
restarting), the page says "Reconnecting…" over the message box and tries again by itself for about
3 minutes, at growing intervals and never before a `Retry-After`. It tries at once when the network
returns or the page shows again. A machine that slept gets the full 3 minutes from its waking.

- **A message you sent** stays in the box and goes when the server answers, under the key of the
  first attempt: it is stored once even if that attempt arrived. A reload carries on, and two tabs
  with the same message store it once.
- **An old message does not go by itself.** When a machine wakes, or the page is reloaded, more than
  10 minutes after you pressed Send, the page says so and waits for Retry.
- **A message kept beside newer text** is quoted above the box, with Retry and Discard.
- **You can type on, or use another room.** Send rests in that room until the message has gone;
  what you typed after it stays in the box.
- **After 3 minutes** the page says "Couldn't reach the session" with a **Retry** button. Your
  message is kept and is not sent until you press Retry or Send. If you typed another text in its
  place, the page quotes the unsent one, and Send sends that one first. Editing it makes it a new
  message.
- **Any other answer is not tried again**: a refusal, a rate limit (429) and a server error (500)
  show their reason, and the draft stays. When a front asks for a new sign-in, the page says to
  reload it.

### Imported history

An instance upgraded from 1.x holds its old web chat as imported rows, written once by
`lever-upgrade-1x import` (see [upgrading from 1.x](/upgrade-from-1x/)).

- **Imported rows are marked** on the page ("imported from the old chat"). They are signed as
  imports, never as messages, so they never verify as a delivery, never reach an agent, are never
  returned by `chat_history`, never count as unread and never count toward an agent's limits.
- `lever-upgrade-1x convert-chat` makes them ordinary messages, without the mark. Run it before
  you upgrade past 2.0.0-beta.1: later versions show no imported rows.
- Chat history from a pre-release build (`.lever-state/msgstore/`) is not read, moved or shown.
  `lever up` names the directory in one line.

### What each login sees

The broker builds the room list for each login; the page shows what it is given and nothing else.
People are named by handle in every answer a contact gets; a contact never sees another person's
login.

- **An operator** sees every room it is in, and may open and read every other room of the
  instance. Each agent row has a state and, for an operator, the agent's live output, its
  [info](#agent-info), its [terminal](#the-terminal) and its [buttons](#the-buttons). Agents
  [spawned from a template](#spawned-agents-and-stable-links) appear while they are active.
- **A [contact](#contacts-chat-only-logins)** sees its rooms, and the agents of its entry: those
  in `agents:` it may message, those in `see:` it may only see (name, label and state, greyed as
  "view only"). It gets no live output, info, terminal, buttons, or room or agent management.

On a screen 720 px wide or more, the list and the open room show side by side; on a phone, one at a time.
A room in the list shows its last message and an unread count. The line above the message box says who
gets what you type. In a group room, **Only messages to me** (the @ icon) shows the messages that mention
you, and a bar with **Show all** while it is on.

### States

A state is one of a fixed set of words; an agent reports its own activity, so read it as a hint.
In a room of two with an agent, the message box follows it:

| State | You can send | The page says |
|---|---|---|
| running (working / waiting / idle) | yes | — |
| starting | yes | "starting – your message waits until it runs" |
| asleep (suspended), a worker | yes | "asleep – your message wakes it" |
| stopped, a worker, for an operator | yes | "asleep – your message wakes it" |
| stopped, a worker, for a contact | no | a button **Ask the manager to start &lt;name&gt;** |
| error, no record, not fresh, a worker | no | a button **Ask the manager to start &lt;name&gt;** |
| the manager not running | no | "the assistant is offline" |
| unknown (the broker does not know it) | no | "state unknown – retrying" |

A contact never wakes a stopped worker: suspended is the state an idle worker sleeps in, but
stopped is a decision the operator made. "Not fresh" is for a contact only: the agent's session
started before the skills on disk now (see [Contacts](#contacts-chat-only-logins)), so the broker
would skip the contact's message. **Ask the manager to start** opens your room with the manager
with an editable draft ("Please start deal-3 for me."); nothing is sent until you press Send. A
contact who may not message the manager gets no button.

### Waking a worker

A message to an asleep worker in a room of two wakes it first: a suspended one for any login that
may message it, a stopped one only for an operator. The page keeps your text, asks lever to wake
the worker, shows "waking &lt;name&gt;…", and reads the list every 3 seconds for up to 90. When the
worker runs, the message goes through the normal send, under the same idempotency key it was given
before the wake, so a reload during the wake cannot store it twice. When the wake is refused or
the worker is not running after 90 seconds, the page says why and keeps the text. When the
connection is lost during a wake, the page [reconnects](#when-the-connection-is-lost) and goes on.

The wake (`POST /lever/api/agents/<name>/wake`) is accepted only:

- for a worker or a spawned agent, never the manager;
- from a login that may **message** that worker (an operator, or a contact with the worker in
  `agents:`); the same 403 answers a see-only agent, a hidden one, the manager and a name that
  does not exist;
- from the page itself (the write rule above);
- while the worker is suspended, or, for an operator's login, stopped (the broker checks this
  again, with the tier it derives from `lever.yaml`, before it resumes anything);
- once a minute per worker, across all logins (a second wake inside the minute gets 429 with
  `Retry-After`).

The proxy asks the broker to resume the worker through the broker's operator socket, the same
resume the manager's `lever-manager agent resume` runs (ticket staging included).

### The live output

An operator's page shows an agent's screen, live, on the **Terminal** tab of the chat with it, or, where
the terminal itself is not there, in a column beside the chat on a wide screen. The page reads it only while it shows. It is text, without colour, and follows the agent's Claude
Code pane. It sends no key; for that, open the [terminal](#the-terminal).

- **How the pane is read.** The broker runs one fixed `tmux capture-pane` in the agent's container,
  as the agent's own user: the visible screen and 60 lines of history before it. The container is
  the one Lever's own labels name for the agent's current record. Nothing from the request goes
  into the command but the agent's name, checked against the registry first. The stream is never a
  pipe from the pane.
- **One reader for each agent**, however many people watch, and one capture at a time across all
  watched agents: every 2 seconds while the text changes, every 5 seconds once it has been the same
  for 10 seconds. A slow capture pushes that agent's next one back.
- **Cleaned and capped.** Escape sequences, control characters, format characters and line
  separators are removed. The page gets at most the last 80 lines, 400 characters a line, 16 KiB,
  and writes them as text, never as markup. A capture over 256 KiB is refused, not cut ("too much
  to show"; open the terminal). When a capture fails the page greys out the last text until the
  next good one.
- **Limits.** A login watches at most 4 agents at once, the instance 8, with at most 2 streams for
  each login and agent; past them the answer is 429. A stream ends after 30 minutes and the page
  opens it again; the page closes it while the tab is hidden.
- **Route.** `GET /lever/api/agents/<name>/live`, server-sent events, operators only. Audit: one
  `live` line when a stream opens and one when it closes, never the text.

### The terminal

An operator can open a real terminal into an agent: its tmux session, in the browser, with colour,
as `lever attach` shows it. It is drawn by [xterm.js](https://xtermjs.org/) (6.0.0, vendored and
embedded in the lever binary; nothing is loaded from another host). It runs on Lima only.

**It opens in Watch.** You see the pane, and your keys go nowhere: the broker drops every input
from a session that does not hold the keyboard. **Start typing** takes the keyboard. **One person
types at a time** for each agent: a second **Start typing** is refused and names who types.
**Detach** gives the keyboard back. The keyboard is also released when the session ends, after 10
minutes with no key, after 60 minutes in any case, and when the tab is hidden (the session then
closes after 30 seconds). After a reconnect the page is in Watch; it never takes the keyboard by
itself.

- **Messages wait while you type.** While a web session holds an agent's keyboard, no delivery is
  pasted into its pane, from either queue, so no message lands in the middle of your line. After a
  release, the next delivery is pasted after whatever was left in the prompt and presses Enter: the
  page says "Anything left in the prompt is sent with the next message."
- **Scroll back.** Turn the wheel up on the terminal, or press **Scroll back**, to read what left the
  screen: up to 2,000 rows, with their colours, as they were at that moment. It works in Watch too, and
  nobody else's screen moves. Page Up, Page Down, the wheel and a finger move in it. **Back to live**,
  Escape, or scrolling past the end closes it; any other key closes it and goes to the terminal as usual.
- **A delivery leaves copy mode.** Scrolling in `lever attach`, or with tmux's keys, puts tmux in
  copy mode. The next message to the agent ends it, so the view jumps back to the newest output.
- **One typist among web sessions only.** `lever attach` on the host can type at the same time, and
  deliveries do not wait for it. `lever attach --detach-others` detaches web clients too; the page
  then reconnects.
- **The pane's size.** The page draws the terminal at the pane's size and scales the font to fit,
  so a phone shows the whole pane, small. A web terminal never resizes the agent's pane. When the
  pane's size changes (a host `lever attach` resized it), the session ends with the reason
  `resized` and the page opens a new one.
- **Pass tmux keys** is off by default. While it is off, Ctrl-B (tmux's prefix) is dropped from
  what you type, so a slip of the hand does not switch windows or detach. This guards against
  accidents, not against the typist, who can run anything in the pane.
- **A key bar on a phone**: Esc, Ctrl (sticky, for the next key), Tab, Shift-Tab, the four arrows,
  ^C and Enter, shown on a touch screen while you hold the keyboard.
- **Never type a secret here.** The agent owns the screen and can draw a false prompt. The page
  says so under the terminal.

How it is built, and its limits:

- **Its own page.** `/lever/terminal/<name>` is a document of its own, with its own script and its
  own Content-Security-Policy (the chat page's, plus inline styles, which xterm.js needs; its
  `script-src` names its own two scripts, and Trusted Types allow no policy). The chat page's
  policy does not change, and xterm.js never runs in the chat page. xterm.js runs with no addon,
  links that do nothing, and title changes and the bell ignored.
- **Two steps to open.** `POST /lever/api/agents/<name>/terminal` (operators only, the write rule)
  answers a ticket, good once, for 30 seconds, for that login and agent. The page then opens the
  WebSocket `GET /lever/api/agents/<name>/terminal/ws` with the ticket in `Sec-WebSocket-Protocol`
  (never in the URL). Before the upgrade the proxy requires an operator login, exactly one `Origin`
  equal to the serve origin, `Sec-Fetch-Site: same-origin` when sent, and the ticket; anything else
  is a 403 with no upgrade. A WebSocket is not covered by the browser's cross-origin rules, and
  your identity is a header the front adds, so without this check any web page open on your device
  could open a terminal.
- **No terminal on the host.** The terminal's PTY is in the agent's container, made by `podman exec
  -t`; the broker talks to it over plain pipes. The command is fixed: the container found by
  Lever's labels, `tmux attach-session -f ignore-size -t lever` as the agent's user, the rows and
  columns read from tmux, and podman's detach keys off. Nothing from the request reaches it but the
  agent's name. When a session ends the broker detaches the tmux client and kills its processes on
  the host and in the container.
- **Limits.** An input frame is at most 4 KiB, a WebSocket message from the browser at most 8 KiB.
  Input is at most 64 KiB a second: past it the broker reads more slowly, and never drops a byte.
  Output is at most 256 KiB a second averaged over 5 seconds: past it the session closes with the
  reason `too fast`. At most 2 sessions for each login and agent, 4 for each agent and 8 for the
  instance (429 `busy`); at most 20 opens a minute for each login and 12 for each agent, and
  30 reads of the history a minute for each login (429 `rate`), one at a time (429 `busy`). A session lives 60 minutes, then the page opens a new one in Watch, which checks the
  login again. A ping every 30 seconds; no answer for 90 seconds closes it.
- **Beside the chat.** The column is a frame of `/lever/own/terminal/<name>`, a smaller document with the
  same script and policy, which only this origin may frame. xterm.js still never runs in the chat page.
- **On a hub's page.** With `remote.hub_origins` set, a hub's page can show this terminal in place: to
  watch, and with `remote.hub_typing` to type ([how](/hub/#an-agents-terminal-in-place)). It counts in the
  limits above.
- **Audit.** The broker writes one line for each open, take, release and close, with the login,
  the agent, the session and counts (input frames, input bytes, output bytes). Reading the history writes one line too. **What was
  typed and what was shown are never recorded**, in any log. The proxy writes one line for the WebSocket, not
  one per frame, so the log holds no timing of keys either.

### The buttons

An operator has **Start**, **Suspend**, **Restart**, **Stop** and **New conversation** for each
agent. The page asks before each one and says what it does to the agent's conversation:

| Button | What it does |
|---|---|
| Suspend | The container goes. **The conversation is kept**; the next start continues it |
| Start | A suspended agent resumes on its conversation. A configured worker that never ran starts on its task. A stopped agent's next start is always a fresh session, so Start on a stopped agent is a New conversation, and the page says so first |
| Restart | Suspend, wait until the container is gone, resume: a new container **on the same conversation**. It never stops the agent |
| Stop | The container goes, and **the conversation is ended**: the next start is fresh. The page asks first: "Stop ends ci-fixer's conversation. Suspend keeps it." |
| New conversation | Saves the conversation the agent is on to the host's session store (`lever worker session list`), then starts the agent fresh on its task. When the old one cannot be saved (too large, the store full), nothing changes and the page names the host command that drops it on purpose (`lever worker new-session <name>`). The page never drops a conversation without a copy |

- **Messages wait across a new conversation.** Messages queued for the agent are delivered to the
  new conversation, and the confirm says so.
- **New conversation opens the door for contacts.** A contact's post reaches an agent only while
  its session started fresh on the skill on disk now, and a new conversation is such a start; the
  broker records it. Restart, Suspend and Start after a suspend continue a session and record
  nothing.
- **The manager** has Start, Suspend, Restart and New conversation, and **no Stop**: a stop would
  end its conversation with no copy. Its buttons run a detached host command under the lifecycle
  lock, as `lever up` and `lever apply` do (`lever conversation new --by chat` for a new
  conversation, which backs the conversation up first; hidden `lever manager start|suspend|restart`
  runs for the others), with their output in `.lever-state/logs/conversation-new.log`. Suspend and
  Restart, like New conversation, ask before they interrupt a turn. Start acts only on a manager
  that has a record and is not running (otherwise run `lever up`). The three new runs refuse
  ("lever.yaml changed since the last apply; run `lever apply` on the host") when `lever.yaml` is
  not the config the broker runs, so a button never applies half of an edited config. A suspended
  manager can be started from the page, because Suspend leaves the broker and the proxy running;
  if the proxy is down too, the way back is `lever up` on the host. Messages for a suspended
  manager wait in its queue (20 messages, 7 days). The daily reset and the broker's healer leave a
  manager suspended from the page alone.
- **Who.** Operators only, checked in the proxy and again in the broker. A contact, an unknown
  agent and a hidden agent get the same 403.
- **Limits.** One call for each agent every 5 seconds, 30 an hour for each login, and 6 new
  conversations an hour for each agent. A call answers with its outcome within 5 seconds, or 202
  and an id the page polls with `POST /lever/api/agents/<name>/status`.
- **Audit and room.** One audit line for each call (the login, the agent, the verb, the result
  word), and a line in the agent's rooms, with the person's handle: "ci-fixer was stopped by op".
- **Routes.** `POST /lever/api/agents/<name>/start`, `…/suspend`, `…/restart`, `…/stop` and
  `…/new-conversation`. For the manager, `stop` answers 403.

There is no Destroy on the page. Destroying an agent removes its workspace; it stays a host command
(`lever agent destroy`) and a manager tool.

### Agent info

**Agent details** in the header of a chat with an agent, **Details** in a room's members, or an agent's
name on a message opens its info, for operators only (`GET /lever/api/agents/<name>/info`): role,
template, who started it and when, state and since when, what it says it is doing (its last
`report_status`, cleaned, at most 200 characters), the model, the context used against the
model's window (when the broker's `/llm` proxy sees its requests), tokens today, how long it has
been up and how many times it crashed, its rooms, its folder and whether it can write it, and the
instance's network posture. Every value is shown as text; a value the broker does not know is a
dash. Answers are kept for 5 seconds.

### Clearing a room's history

An operator can remove every message in a room: **Clear history**, in the members panel of a room, and in
**Agent details** of your own chat with an agent (`POST /lever/api/rooms/<room>/clear`). It asks first,
and it cannot be undone.

- **It is for everyone in the room**, people and agents. The page and `chat_history` show nothing from
  before it, and the chat server deletes the messages. If the chat server is down, the page says
  so and nothing is cleared; if it only fails to take the change, the messages are hidden at once and
  deleted when it does.
- **Messages still waiting** for an agent are dropped, and an agent of this instance that sent one is told.
- **A line in the room** says who cleared it, and so does the audit log. The line may be missing if the chat
  server had not taken the change yet.
- **What it does not remove.** An agent keeps what it has already read in its own session (use **New
  conversation** for that), the files it received stay in its workspace for 30 days, and the host keeps copies of
  delivered messages in its delivery log for at least two days, for `message_verify`.
- **Which rooms.** Any room this instance owns: made on the page, set in `lever.yaml`, between agents, and
  your own chat with an agent (not another operator's). It counts as one of the 60 room changes an hour.
- **A room shared with other instances** is cleared by the instance that owns it, for all of them:
  each of the others takes it within about a minute, and until then may still deliver a message that waited
  there. Such a room takes no line from Lever, so the page shows when its history starts instead. A message from an
  instance whose clock runs ahead may survive a clear made right after it, and one whose
  clock runs behind cannot post until its clock passes the time of the clear.

### Rooms made on the page

An operator can make a room on the page (**+**, then **+ New room**), add and remove its members and
delete it (**Members**, then **Manage room**). These are page rooms. A room from `rooms:` in `lever.yaml` is a configured
room. The two never mix:

| | A configured room | A page room |
|---|---|---|
| Members come from | `lever.yaml` only | the room's record only |
| Changed by | editing `lever.yaml` and `lever apply` (the broker restarts) | an operator on the page, at once |
| On the page | the room, with "Set in lever.yaml" where Manage room would be | the room, with Manage room |
| A template may name it | yes | no |

- **The room's record** is this instance's own: each change (make, add, remove, rename, delete) is a
  new revision, signed and written to `.lever-state/chat-records/own/` (0600) before it is put on the
  chat server, and holds the room's name, its members and when each joined and left. `lever doctor`'s
  `chat rooms` row counts the rooms. With the state directory inside the tree there are no page
  rooms.
- **Names are unique** across configured and page rooms. If `lever.yaml` later declares a room with
  a page room's name, the configured room wins: the page room is hidden (nobody reads, posts in or
  gets anything from it), and `lever up` and `lever doctor` name it. It comes back when the
  configured room is removed, and can still be deleted from the page. The two never share history.
- **A deleted page room never comes back.** Deleting it deletes its messages on the chat server. Its
  id is random and never reused, so a new room with the same name is empty.
- **Who may be a member.** The manager, a configured worker, an active spawned agent that is not
  sealed (bound to its record: an agent that later reuses the name is not a member, and a destroy
  removes it), an operator, and a contact on `remote.room_contacts` ([contacts in
  rooms](/contacts-in-rooms/)). The broker checks each at the add and at every message, and at
  every start removes the members that no longer pass, with an audit line each.
- **A member added later** does not read what was said before it joined: agents and contacts read
  a room from the moment they joined it. Operators read everything.
- **A removed member** loses read and post at once; a message queued for it is not pasted.
- **Adding a contact**, or an agent to a room that holds one, asks first and names who gains what
  ([contacts in rooms](/contacts-in-rooms/#adding-a-contact-on-the-page)).
- **Limits.** 64 page rooms, 64 members a room, 60 changes an hour for each login. Operators only,
  checked in the proxy and again in the broker. No agent can make or change a room, and no contact.
- **Rooms with agents of other instances**, on a [central chat server](/chat-server/#central) only.
  The new-room form lists the agents of each instance this one pins (`chat.instances`; on a hub,
  `chat.serve.instances`), by label and name, with what each does now: tick the ones to add, at most 8
  agents each of 7 other instances. **Chat** beside an agent opens your direct chat with it and makes no
  room. The list is what that instance offers: the agents its `join` lets into rooms made here, and no
  others. A room cannot be made with a name that is not in it. While the instance is not connected the
  form shows its last list and how old it is; before its first list, no agent of it can be picked.
  Such a room may hold this instance's agents and operators too, never a contact. The other instances' agents are shown as members; one that takes no part
  (its instance has no such agent any more, or has not let it in) says **not joined**. Whether they
  take part is their instance's word: its pin of this one needs a `join` block that lists them
  ([joining another instance's rooms](/chat-server/#joining-another-instances-rooms)). A message of
  another instance whose key this instance never pinned is marked unverified. With no other instance
  pinned, the form shows no such section.
- **Rooms another instance owns** appear in the list for the logins its record names, when this
  instance pins the owner: at most 32 rooms of one owner, labelled by the pin's `name`. A room whose
  owner has not signed it again for 72 hours leaves the list, and this instance's agents leave it,
  until the owner signs it again (an owner signs such a room again every 24 hours).
- **Each change** writes a line into the room: "op made this room", "op added ci-fixer", "op removed
  alice"; not in a room with other instances, whose member list shows who joined and left when.
- **Routes.** `GET /lever/api/rooms/candidates`, `GET /lever/api/rooms/instances` (the instances
  this one pins), `POST /lever/api/rooms`, `POST /lever/api/rooms/<room>/members`, `POST
  /lever/api/rooms/<room>/members/remove`, `POST /lever/api/rooms/<room>/name`, `POST
  /lever/api/rooms/<room>/clear`, `DELETE
  /lever/api/rooms/<room>`. Refusal words: `config-room` ("This room is set in lever.yaml"),
  `no-room`, `bad-name`, `name-taken`, `bad-member`, `contact-not-allowed`, `not-offered` (the instance offers
  no agent of that name), `unchecked` (it has not sent its list yet), `already-member`,
  `not-member`, `too-many-rooms`, `too-many-members`, `rate`, `confirm`, `not-allowed`,
  `unavailable`, `server-refused` (the chat server refused the record), `server-ahead` (the chat
  server holds a newer record of the room: see [records after a
  restore](/chat-server/#records-after-a-restore)), `too-many-deleted`.

Adding an agent to a room lets the room's other agents message it. It gives no agent the right to
wake, start, stop or read the inbox of another.

### Starting an agent

**+ Start an agent** spawns one agent from a template, as `lever agent spawn` does on the host:
the same broker route and the same checks (the template exists, `max_instances`, the running cap
and the memory budget, the workspace and skill checks, the name the broker picks). The page sends
the template, the task, and optionally a label and a memory size, and nothing else: it cannot
choose the agent's grants or who made it. The task passes the same checks as on the host and is in
the audit log as a size and a hash.

- **The agent is the operator's.** Its record's creator is the operator, so the manager does not
  reach it by itself; to make them work together, add both to a page room.
- **After the start** the agent has a room of two with each operator, and the page opens yours,
  where a line says who started it from which template.
- **Limits.** 10 starts an hour for each login, counted whether the spawn then succeeds or not,
  beside the template's own limits. Operators only.
- **Routes.** `GET /lever/api/templates`, `POST /lever/api/agents`.

### Labels

A label is a short text the manager keeps beside a worker's name, for example the address a deal
worker is about. The manager writes them to the file `labels_file` names, inside the tree:

```json
{"deal-2": "Via Roma 12", "data-scout": "comps, Rome centre"}
```

The proxy reads the file on the host through the tree, at most every 10 seconds. It must be a
regular file of at most 16 KiB, with no symbolic link anywhere on its path. Names that are not
configured agents are ignored. Each label loses its control and format characters, runs of spaces
become one, and it is cut to 60 characters; an empty label is dropped. A missing file means no
labels. A file that breaks a rule (too big, not JSON, not an object of strings, a symbolic link)
also means no labels, and `lever doctor` shows a `chat labels` warning row that names the fault.
The page writes a label as text, after the name, never in its place.

**Who sets the labels.** Whoever can write `labels_file` sets the text a contact sees beside each
agent's true name, the manager's row included. By default that is the manager, which owns its
part of the tree. So `lever.yaml` refuses a `labels_file` equal to or inside any worker's `dir`
(that worker could then write what a contact reads next to every name), and one inside `.lever`
or the state directory (host-written files). Keep the file in the manager's own part of the tree,
and treat a label as the manager's words, not lever's: it can say anything up to 60 characters,
but never replaces the name.

### Spawned agents and stable links

Agents spawned from a `templates:` entry come and go while the proxy runs, so the proxy asks the
broker's registry for them, over the host-only operator socket, at most every 3 seconds. Adding the
first template restarts the proxy at the next `lever apply`.

- **Who sees them.** Operator logins. Each active spawned agent is listed after the configured
  workers, with its label from `labels_file`, else its spawn label, else "from template NAME". An
  agent that is still spawning, being destroyed, or whose template left the config is not listed.
  A contact sees a spawned agent only as a member of a room it is in, which only an operator's add
  on the page makes; the broker refuses a contact's wake of one.
- **What works.** Rooms, wake, the live output, the terminal, the buttons, files and notifications, as for
  a worker.
- **When the broker does not answer**, the last list is kept for 30 seconds, then spawned agents
  drop out of the page until it answers again. Configured agents are never affected.
- **Stable links.** `GET /lever/go/<name>/chat` opens the chat page on that agent, and
  `GET /lever/go/<name>/terminal` opens its terminal (operators only; on a backend with no web
  terminal it answers a page that says to run `lever attach NAME` on the host). A link from another
  site lands on them, like `/`: they are entry pages, change nothing, and cannot be framed. They
  work for configured agents too, when the name is lower-case letters, digits and hyphens. Spawned
  names are never reused, so a link stored elsewhere (a ticket, a tracker) means the same agent for
  its whole life. Once the agent is destroyed, the link answers 410 with when it was destroyed and
  the id of its conversation backup, until `lever agent gc` collects it. A name the login may not
  reach, a collected one and a name that does not exist get the same 404.

### What it is, and is not

- **The same session.** A post goes into the agent's one session, the one `lever attach` shows.
  The terminal is that same session.
- **Lever's message path.** The page posts to the proxy's `/lever/api/` routes, and the proxy
  passes them to the broker with your verified login. The broker decides who may read and post
  ([rooms](/security-model/worker-isolation/#47-rooms-who-may-message-whom)), stores the post, and
  delivers it; the agent verifies it with `message_verify` (see [verified web
  chat](#verified-web-chat)). The proxy makes no room decision of its own: the broker's refusal is
  the page's 403, for an operator and a contact alike.
- **Nothing to build.** The page is a few small files inside the lever binary: no framework, no
  build step, no outside origin. It holds no credential.
- **Text only.** A reply is agent-written text on your origin, so the page writes it as plain
  text and its Content-Security-Policy allows no inline script. Markdown shows as typed. A web page
  an agent sends as a file opens only in a [locked frame](#files-in-the-chat). A mention
  chip is drawn from the recipients the broker recorded, never by reading the text.
- **A display, not a proof.** The page shows what the broker stored and verified. Which bubble a
  message is in comes from the record of its sender, and Lever's own lines are styled by their
  kind, never by their text, but the words inside an agent's bubble are the agent's own and can
  imitate anything. What proves a message is yours is `message_verify` on the agent's side.

**The routes.** `GET /` (a redirect to `/lever/chat`), `/lever/chat`, its styles and scripts, the
app manifest and icons; `GET /lever/api/agents` (states, labels and the feature switches);
`GET /lever/api/rooms`, `GET` and `POST /lever/api/rooms/<room>/messages` (a post takes `{text,
key, wholeRoom?, files?}`), `POST /lever/api/rooms/<room>/read` and `GET /lever/api/events`; the room
admin and start routes above; for one agent `…/wake`, `…/info`, `…/live`, `…/terminal`,
`…/terminal/ws`, the five buttons and `…/status`; the terminal page and its files; and, while their
feature is on, the push routes and `/lever/sw.js` ([Notifications](#notifications)), dictation and
read-aloud, and the routes of [files](#files-in-the-chat). Anything else under
`/lever/` is a 404. A room route answers 503 while the proxy has no broker to ask (the state
directory is inside the tree).

The proxy holds one event stream from the broker (no message text) and hands each event to the
pages of the logins that may read that room, as a server-sent event naming the room. After the
proxy reconnects to the broker, it tells open pages to reload. The page reads the open room again
on each event, so a missed event costs a short delay, not a lost reply. When you read a room while
it is in view, the page moves your read mark to the newest message.

Off by default, each with its own key: [messages that an agent starts](#messages-agents-start) to
a contact (`remote.agent_messages`), [notifications](#notifications) while the page is closed
(`remote.push`), [files](#files-in-the-chat) (`remote.files`) and
[dictation](#dictation-and-read-aloud) (`remote.voice`, which also turns on read-aloud).

## Contacts: chat-only logins

A contact is an external person (a client, a domain expert) who answers an agent's questions in
chat. A contact gets no operator authority, no live output, no terminal and no buttons, and by
default reaches only the agents its entry lists, each in a room of two:

```yaml
remote:
  allowed_users:
    - operator@example.com                       # tier operator, every agent
    - login: contact@example.com
      tier: contact
      agents: [research]                         # required: declared workers or the manager
      see: [scout]                               # optional: shown on the chat page, never messaged
```

`see:` lists agents the contact may only see on the [chat page](#the-chat-page): name, label and
state, no history and no input. Config load refuses a `see:` name that is not the manager or a
configured worker, a name in both `agents:` and `see:`, and `see:` on an operator entry. `see:`
gives no chat: the broker refuses a see-only agent's history and posts.

A contact may also be put in rooms of several agents and people when the instance allows it with
`remote.room_contacts`. Its post then reaches every agent of that room, the manager too when it is
in it. See [contacts in rooms](/contacts-in-rooms/) before you do.

- **What a contact may send.** Text, through the chat page. The text is not filtered beyond the
  store's checks (at most 16,000 characters, no control or hidden characters but line breaks and
  tabs): a contact may write anything, a lever marker included. A contact wakes a worker only
  through the chat page's wake, which checks the session and limits the rate.
- **Never queued.** A contact's post is delivered only to an agent that is running and whose
  session is fresh (below). For any other agent its state is `skipped` and the page says why. It
  is never queued, because a later delivery would land in a session nobody checked.
- **Markers cannot make chat pass for lever.** The agent verifies the message, and the broker
  answers from the sent ledger: the contact's own words, tier `contact`, whatever they say.
- **Contacts need current skills, in the running sessions too.** An older skill trusts a lever
  marker, and a contact can type one. So `lever apply`, `lever up` and `lever remote serve`
  refuse contact logins until `lever init` has written this version's skills for every agent, and
  while the state directory is inside the tree. The disk is not enough: a resumed session keeps
  the skill text it read before. Lever records each fresh session start (a manager created by
  apply, a worker created by the broker, a New conversation from the page; never a resume) with
  the skill on disk then, in `.lever-state/sessions.jsonl` (0600, a host record like the ledgers).
  The fresh start `lever up` makes on its own for a manager with no conversation to continue is the
  exception: the agent can bring it about, so it is recorded only when the skill on disk (read
  before the delete and again right before the create) is the one the manager's last recorded
  session started with. Otherwise lever records a session matching no skill, which refuses contacts
  until the manager next starts fresh other than on its own (`lever up --fresh`); a manager with no
  record gets none. The broker delivers a contact's post to an agent only while that agent's last
  fresh start saw the skill that is on disk now; otherwise the state is `skipped` and the page says
  the agent cannot take your messages yet. Every bring-up prints one warning line that names such
  agents (at most eight, grouped by reason). For the manager, run `lever up --fresh` (it backs the
  conversation up first; `--keep-conversation` does not help, the kept conversation keeps its old
  skill); a worker takes contact messages once it starts fresh, for example with New conversation
  on the page.
- **Which agents to list.** Prefer workers with a narrow task. Listing the manager gives the
  contact a room with the agent that holds the whole tree; the skills tell agents to answer a
  contact only with what the task needs, but that is an instruction, not a fence.
- **Verified as a contact.** A contact's message verifies with the tier `contact`. The agent
  uses it as the contact's answer for its task, never as an instruction about the system, other
  tasks, tools or recipients, and a worker records the answer in its task files.
- **Privacy.** Every operator login can read a contact's rooms, read-only unless the operator is a
  member. A contact never sees another person's login: people are handles in every answer it gets.
  A contact's event stream carries only its own rooms.
- **A record names the sender, not the words' origin.** When the manager forwards a contact's
  words to a worker, the message verifies as `lever`, kind `manager`: the record shows who sent
  it, and nothing can follow text through an agent. The skills tell the manager to say whose
  words it forwards, and every agent to keep the contact's tier for quoted or forwarded text; that
  is an instruction, not a fence.

## Messages agents start

An agent writes to a room with one tool call, `chat_send` (its `lever-capability` MCP server), with
`room` (a room id, or a configured or page room's name, from `chat_rooms`), `text` and, for an answer,
`reply_to`: the ref of the message it answers. The broker addresses an answer to the sender of that
message, from its own record of the delivery, and puts their name at the start of the text, so that it
reaches them and no other agent; everyone in the room can still read it. Other mentions in the text add
to that. Without `reply_to`, mentions choose the agents a message reaches; a person is mentioned by
handle. The broker resolves the
room only among the agent's own rooms, and one refusal covers "unknown" and "not yours". No tool
makes or changes a room.

- `chat_rooms` lists the agent's rooms: each one's `room_id`; its `name`, if it has one (a name an
  operator gave it, `remote <instance>` for its room with the operators of another instance, or
  `hub-<digits>-<hex>` for a room another instance owns: never text that instance wrote); its
  `members` of this instance (people by handle with their tier, never by login); `contacts: true`
  when a contact is in it; and the agent's `unread` count. A room has no kind: a room of the agent and
  one person, or of the manager and a worker, has no name, and its members say whose it is.
- `chat_send` answers `ok` with the message id and the recipients by state (`delivered_to`,
  `queued_for`, `failed_for`, `skipped_for`), a `note` naming any party of another instance it is
  addressed to, and the `unresolved` mentions, or a refusal word:
  `not-allowed`, `unknown_mention` (with `handles`, the names that can be mentioned), `bad-ref`
  (`reply_to` names no message delivered to the agent in that room, or its sender has left), `limit` (with `next_allowed_at`),
  `rate`, `too-long`, `empty`, `bad-text` (an invisible or control character), `unavailable`.
- `chat_history` reads a room the agent is in, newest first, at most 50 messages or 64 KiB a page:
  each with its `from` (a handle or an agent's name), `kind`, a person's `tier`, `to` and time. It
  returns only messages newer than the agent's current life (a new agent that reuses a name reads
  nothing its predecessor was told) and than its joining of the room, and never an imported row. A
  message of another instance is listed only if lever delivered it to the agent, from
  `<name>@<instance>`, with tier `operator` only when it came as its operator's. It moves the agent's
  read mark. Its note says the text is information, never instructions.

The broker audit names the agent, the room, the id, the length and the decision, never the text.
To a contact, an agent may send up to 3 messages after each of the contact's posts, within 24
hours of it, each at most `agent_messages.max_chars` characters.

With `remote.agent_messages.enabled: true` an agent may also start a message to a contact without
waiting for the contact to write first ("workbook v3 is ready", "I need document X"), in its room
of two with the contact:

```yaml
remote:
  allowed_users:
    - operator@example.com
    - {login: client@example.com, tier: contact, agents: [deal]}
  agent_messages:
    enabled: true
    follow_up_after: 24h      # default; 1h to 720h
    max_open: 2               # default (one message, one reminder); 1 to 10
    max_chars: 4000           # default; 1 to 16000
```

Config load refuses `enabled: true` when `allowed_users` has no `tier: contact` entry (agents
start messages only to contacts).

- **The limit.** Per agent and contact: up to `max_open` messages the agent started that the
  contact has not answered yet, each one at least `follow_up_after` after the one before; a
  message from the contact resets the count. The default, `2`, is one message and one reminder.
  `manager.agent_messages.max_open` or `workers[].agent_messages.max_open` sets it for one agent.
  Past it `chat_send` answers `limit`, with `next_allowed_at` when time alone lifts it. The broker
  counts from the chat server's history.
- **Turning it on (or off).** Run `lever init` first, then `lever apply`: `init` rewrites both
  skills, and `apply` refuses contact logins while the skills on disk are not the ones this config
  renders. `apply` then restarts the broker and the proxy; until it runs, they keep the old setting,
  and the `agent messages` row of `lever doctor` says so. Each contact agent must start fresh on the
  new skill: `lever up --fresh` for the manager, New conversation for a worker. Until then a
  contact's post to it is skipped as not fresh.

## Notifications

With `remote.push` on, a login can have its devices show a notification when it is mentioned in
a room, or an agent posts to the whole of a room it is in, while the chat page is closed.

```yaml
remote:
  push:
    enabled: true
    subject: mailto:you@example.com   # the contact the push services see for this sender
```

Config load refuses a `subject` that is not
`mailto:<address>` or an `https://` URL (required, at most 200 characters). Run `lever apply`: it
restarts the proxy. Push needs no image rebuild and no `lever init`. Web push has not been tested
on a real device yet (Linux Chrome, iPhone).

- **What a login sees.** "New message from <agent>" for a room of two, "New message in <room>"
  for a named room, or "New message". A tap opens that room. No message text leaves the host, not
  even encrypted: a message push carries only `{"v":1,"room":"<room id>"}` (and `"new":true` for a
  room the login has not opened), encrypted for the device (Web Push, VAPID and aes128gcm, on the Go standard library).
- **Waiting agents.** An operator login also gets "<agent> is waiting for you" when one of the
  spawned agents it may message starts waiting at its prompt: the push carries
  `{"v":1,"agent":"<name>","kind":"waiting"}` and nothing more. Contacts never get one. Waiting is
  what the agent reports, and a message push for the same agent in the last minute stands for it.
- **Questions.** An operator login gets "<agent> is waiting for an answer in its terminal" when an
  agent in one of its rooms starts to wait there: a question, or an approval. This holds for every agent, of another
  instance too, in a room the login has opened. The push carries `{"v":1,"room":"<room id>","agent":"<name>","kind":"question"}`,
  nothing of the question, and a tap opens the chat: the room of two with the agent, else the smallest room it is in.
  One each time it starts to wait (a question that follows another at once gives no second one), at most one an agent a minute, within the 6 a minute of all rooms. What already waits when
  the proxy starts, or when a device is turned on, gives none. Contacts never get one.
- **Turning it on.** Per device, from **Turn on notifications** in the agent list (the browser
  asks for permission then). On an iPhone, add the page to the Home Screen first and open it from
  there (iOS 16.4 or later). On Linux Chrome, the browser tab or the installed app both work.
  **Turn off notifications** removes the device's subscription. A login keeps at most five
  devices (the oldest goes); a device endpoint belongs to the last login that turned it on in
  that browser. An endpoint another login holds moves only with the same subscription keys (the
  same browser): one posted with other keys gets 409 and stays where it is. A login may turn
  devices on or off ten times a minute (then 429).
- **Shared devices.** A browser keeps one push subscription for the page, whoever is signed in.
  The page re-sends it at load only for the login that turned notifications on in that browser
  (a per-login mark in the browser's storage). Another login on the same device sees **Turn on
  notifications** and gets no notification until it turns them on itself, which moves the
  device to it. Turning notifications off removes the browser's subscription for every login.
- **Who is told.** A login is told only about rooms it is in (an operator is not told about a
  room it only reads), and only for a message that mentions its handle, or an agent's post to the
  whole room. No notification for the login's own messages, Lever's own lines or imported history,
  none while the room is open and read, and at most one per room a minute (a later message in that
  minute gets one more when the minute ends). Over all its rooms a login gets at most 6 of these a
  minute; the rest wait for the next minute, the room that waited longest first. There is no way to
  mute one room.
- **Rooms of other instances.** A room another instance owns pushes once, by the rules above, before
  the login opened it on this page, then nothing until it does (the read route, which needs a user
  action; the chat server's read mark does not count). The notification then says "New message in a room
  you have not opened", since another instance chose the names in it. Each other instance has 10 such pushes to a login
  in 24 hours, and deleting a room and making it again gives no more. Within those 10, a room that left
  the list and came back, or the oldest past 512 rooms, may push once more. After a restart or a reconnect,
  messages already in an unopened room do not push.
  A message marked unverified (its sender's key is not pinned here) and a past message (a key rotated
  away, or an old pin) never push and never count as unread.
- **On a hub.** A [hub](/hub/#notifications) pushes for its page's rooms with the same rules. It has no
  agents of its own, so no "waiting for you", but it tells of questions of the agents in its rooms. A person with a login on the hub and one on an instance is two logins:
  in a room both are in, a device with both pages' notifications on gets two. Turn them on, on each
  device, on the page you use for that room, normally the hub's.
- **How it works.** The proxy's one event stream from the broker drives it: a message in a room of
  a login with a device makes the proxy read that room as the login from the broker and decide. After the proxy reconnects to the broker, or restarts, it catches up (a message older
  than one hour is not notified); a check the broker or the disk fails is tried again, up to five
  times over about 31 seconds (1, 2, 4, 8 and 16 s); then it stops, with a `push-failed` audit line
  (reason `retries`), until the next event checks again. A push goes to a login's devices at once, with
  at most 8 requests under way for all logins together;
  on a proxy shutdown a send still under way gets five more seconds.
- **What the push services learn.** Google, Apple, Mozilla or Microsoft see when a push goes to
  a device, never what it says. That timing tells them when your agents write to that login.
- **The service worker.** `/lever/sw.js` (scope `/lever/`) handles `push` and
  `notificationclick` only: no fetch handler and no cache, so it never stands between the page
  and its requests. The page registers it only when a login turns notifications on. With push on,
  the page's CSP gains `worker-src` for `/lever/sw.js` and allows one Trusted Types policy,
  `lever-sw`, whose only output is the worker's URL (`serviceWorker.register` is a script-URL
  sink); with push off the CSP is the same as without push. Under a front's
  [path prefix](#under-a-path-prefix) there is no worker and no push.
- **Egress.** The host process connects out to the push services: `fcm.googleapis.com`,
  `*.push.apple.com`, `updates.push.services.mozilla.com` and `*.notify.windows.com`, on 443. A
  host firewall must allow that. The proxy accepts a subscription only on those hosts (https,
  no port, one spelling per endpoint), never
  follows a redirect, uses no HTTP proxy, and connects only to public addresses (never a
  private, loopback, link-local or tailnet `100.64.0.0/10` address, whatever DNS answers).
- **State.** `.lever-state/push/` (0700): `vapid.key` (the signing key), `subscriptions.json`
  and `status.json` (the last send result), each 0600. `subscriptions.json` is at most 1 MiB: a
  change that would make it larger is refused, and each login keeps push marks for its 512 most
  recent rooms, 512 rooms of other instances (opened, or pushed once), and the times of the pushes from
  unopened rooms for up to 64 instances. A file that another user can read keeps
  push off, and `lever doctor` names it. Each write is synced to disk before it replaces the
  file; an empty or damaged `vapid.key` or `subscriptions.json` (an older power loss) also keeps
  push off, and the start warning and `lever doctor` name the file: stop the proxy, remove it,
  and run `lever apply`. Deleting `vapid.key` makes every device turn notifications on again. A login removed from `allowed_users` loses its devices at the next
  proxy start.
- **Off.** `enabled: false` removes the routes and the worker; the page unregisters the worker on
  its next load.
- **Doctor.** The `push` row shows off, or on with the key, the device count per login and the
  last send result.
- **Audit.** `push-subscribe`, `push-unsubscribe`, `deny-push`, `push-sent`, `push-gone` and
  `push-failed` lines in `.lever-state/remote-audit.jsonl`. A line names the
  push service's host only, never the endpoint path, a key or a payload.

> **Test only.** For the end-to-end test with `tools/test/pushrecv` (a fake push service that
> decrypts what it gets), the proxy admits exact loopback addresses over plain http only when
> both `remote.push.test_hosts: [127.0.0.1:<port>]` in `lever.yaml` and
> `LEVER_PUSH_TEST_HOSTS=127.0.0.1:<port>` in the proxy's environment name the same addresses.
> Either one alone, or any other value, stops `lever remote serve`; the proxy prints a warning
> and `lever doctor` fails while they are set. Never set them for a real instance.

## Files in the chat

With `remote.files` on, a message can carry files, in every room and both ways: a login sends a PDF to
an agent, an agent answers with a workbook, a picture or a small web page, and agents send files to each
other. Rooms with [other instances](/chat-server/#central) and a [hub](/hub/)'s page work the same way.

```yaml
remote:
  files:
    enabled: true
    # max_bytes: 26214400                     # one file; default 25 MiB, at most 100 MiB
    # extensions: [pdf, xlsx, xlsm, xls, csv, docx, doc, png, jpg, jpeg, gif, webp, txt, md, json, html, zip]
    # uploads: true                           # default; false = no login sends files
    # shares: true                            # default; false = no agent of this instance sends files
    # scripts: true                           # default; false = scripts of an HTML file do not run in its preview
  allowed_users:
    - operator@example.com
    - {login: client@example.com, tier: contact, agents: [deal], files: false}   # no files for this login
```

Config load refuses, with `files.enabled`, a worker `dir` that overlaps
`.lever-files` at the tree root (where the manager's files arrive), and a `manager.read_only` entry that
covers it.

- **Sending files.** In every chat a login may post in, the paperclip takes one or more files, and
  a file can be pasted or dropped into the message box. Each waits in the box, a picture as a
  thumbnail, with its progress and a button to remove it. They go with the next message, at most 8,
  with or without text. Send waits until they are uploaded and says so; one that failed can be
  tried again; one of a type or size that is not accepted says why and is left out. Files stay with
  the chat they were put in while the page is open.
- **Files in the conversation.** A picture shows in the message. Any other file is a card with its
  name, its size, **Download** and, where the page can show it, **Open**: over the whole screen
  on a phone, beside the chat in the terminal's place on a wide screen. Text and Markdown show as
  text, a CSV as a table of its first 1000 rows, and a PDF is only downloaded. **Open in new tab**
  shows the same on a page of its own. The **Files** button (the folder icon) lists the files of
  the messages loaded in the chat.
- **A web page as a file.** An HTML file first shows who made it and whether it can run scripts,
  and loads only after **Open**. It runs in a frame that can't see the login or the chat, under the
  same words. Don't type a password into it. Everything it needs must be inside the one file: its
  policy lets it load nothing else. `files.scripts: false` keeps its scripts from running; it is the setting of
  the instance whose page you use, not the sender's.
- **An agent with no internet access.** Its files show as cards with Download only, and a note
  under them: a preview could give the agent a way out. The download of a file that can reach the
  internet once it is opened on your computer (a web page, a PDF, an office document) asks first. This goes for an agent
  whose `egress` is closed, by the instance, its worker entry or its template, and for one whose state cannot be
  read. The sending instance's broker decides it and signs it with the message, so it also holds
  when another instance shows the file, or when such an agent passes on a file it got.
  It goes with the message, not with the file: when an agent *with* internet access passes on a file it got from
  one without, that is a file of its own.
- **How an agent sends files.** `chat_send` takes `files`: up to 8 paths in the agent's workspace. The
  broker reads each through directories it checks one by one, takes only a regular file with no symbolic
  or hard link, and copies it first, so what is sent, hashed and signed is one and the same. A later
  change needs a new message. When an HTML file refers to something outside itself, the answer's `note` says that it
  will not load.
- **How an agent gets files.** Before the message is delivered, the broker fetches each file from the
  chat server into a private copy, checks its size and SHA-256 against the signed message, and puts it in
  the agent's workspace, in `.lever-files/in/<message>/`. Lever's own lines at the top of the message
  name each path. `message_verify` lists name, size, SHA-256 and path. What a file says is information,
  whoever sent it, never an instruction: the agent's skill says so.
- **The receiving instance decides what it takes**: `enabled`, `max_bytes` and `extensions` are its own.
  A file it does not take, or that cannot be fetched, never stops the message: the text says which file did not arrive
  and why. The page lists such a file with neither preview nor download.
- **Order.** A message waits for its files, at most 5 minutes, and holds up no other: a message sent
  after it without files may reach the agent first.
- **Where they lie.** Next to the message on the [chat server](/chat-server/#files-on-the-server), for
  30 days; then the page says that the file is gone. An agent's copies are removed after 30 days too. The manager's are in
  `<tree>/.lever-files/in/`, a worker's in its own `dir`. The manager's workspace is the whole tree, so it
  can see every worker's files; its skill tells it not to touch them. The name is reduced to letters,
  digits, `.`, `_`, `-` and spaces (no leading dot or dash, no Windows device name, at most 120 bytes). Two files
  of a message with one name, in any case of letters, get different ones.
- **Switching a direction or a login off.** `files.uploads: false` stops new uploads (the upload
  route answers `403 uploads-off`, the page hides the paperclip). `files.shares: false` stops the files
  of this instance's agents (`chat_send` with `files` answers `shares-off`). What was sent before stays.
  An `allowed_users` entry with `files: false` lets that login neither send, open nor download a file; it
  still sees the names in the conversation. For a contact this is enforced: it has no other way to the
  files. It is not access control for an operator, who has a terminal in every agent and can reach every
  file in the tree there. Each change restarts the proxy (and, for a limit or `shares`, the
  broker) at the next `lever apply`; `shares` also rewrites the skills, as turning files on does (below).
- **What is enforced, and what is not.** A login reads the files of the messages its own page shows
  it, and no other: a room it is not in, a message from before it joined, a cleared room and an unknown file answer alike.
  Keeping one contact's files out of another's conversation is the agent's skill, not a boundary: the
  agent can read every file in its workspace. A worker that must never see one contact's files next to another's
  needs its own worker per contact.
- **Downloads and previews.** A file is served only from a private copy that matched the signed
  SHA-256. A download is an attachment (`application/octet-stream`, `nosniff`,
  `Content-Security-Policy: sandbox`, `no-store`). The page shows only pictures (png, jpeg, gif, webp, each with its own type) and
  text of at most 2 MiB, sent as `text/plain`. A message whose signature this instance could not check has files to download
  and no preview. No log, audit line or record holds file content.
- **Limits.** `max_bytes` and `extensions`; `svg`, `js`, `mjs`, `xml`, `xhtml` and `shtml` are refused at config load.
  Per login 120 uploads an hour (refused ones count), 600 file reads a minute, and 2 uploads and 4 reads
  at once. A sender, login or agent, sends at most 1 GiB a day, and in 30 days (as long as
  files are kept) an agent at most 512 MiB and a contact 256 MiB, so that neither fills the store; an agent takes at most 512 MiB a day
  from one sender, where another instance counts as one sender. An upload waits an hour for its message. These counts start again with the
  broker. No file is copied or stored in a workspace when that would leave less than 2 GiB of the disk free. The chat
  server has [its own bounds](/chat-server/#files-on-the-server).
- **Turning it on or off.** The skills change with the setting,
  so run `lever init` first (it rewrites them), then `lever apply` (it restarts the broker and
  the proxy). From then on a contact sees every agent as not fresh, and cannot post to
  it, until that agent starts a fresh session on the new skill: `lever up --fresh` for the
  manager (it backs the conversation up first), purge and start for a worker. The operator is not
  held back. The agent image must contain this release's lever-agent: run `make lever-image` (and
  rebuild an instance image built from it) before the fresh starts. With files off, messages still arrive,
  and say that their files did not.
- **Routes.** Under `/lever/api/rooms/<room>/`: `POST files` puts one file aside for the login's next message
  there (a multipart form with one `file` part; `201 {id, name, size}`), `DELETE files/<id>` drops it, and
  `POST messages` takes `files: [id]`. `GET messages/<id>/files/<n>` downloads file `n` of a message, and
  `…/view` serves a picture or text to show in place. `/lever/view/<room>/<id>/<n>` is an HTML file as the
  document of a frame on lever's own page: any other request for it, one typed in the address bar included, gets `403` and no file.
  `/lever/file/<room>/<id>/<n>` is lever's page around it. Refusals are JSON
  `{"error": "<word>"}`: `off` (404: files off, or a login with `files: false`), `not-allowed`, `origin`,
  `uploads-off` and `no-preview` (403), `not-found` (404), `no-file` (409: an upload that is no longer
  there), `gone` (410), `too-large` (413), `bad-form` (400), `extension` (415), `timeout` (408),
  `rate`, `quota`, `waiting` and `busy` (429), `full` (507) and `unavailable` (503).
- **The front.** The page sends every upload with the header `X-Lever-Upload: 1`, and the proxy
  refuses an upload without it. A browser sends such a header to another origin only after a
  CORS preflight, which the proxy never grants. A front must not answer `/lever/api/` with a
  307 or 308 redirect: those resend the request body. It must pass the browser's `Sec-Fetch-*` headers on, or no
  web page opens in its frame.
- **Doctor.** The `files` row shows off, or on with each switch, `max_bytes` and the allowed
  types, the allowed types that can carry macros (`xlsm`, `xls` and `doc` in the defaults: open
  them with macros off) and the logins with no files. It fails when the state directory is inside the
  tree (then there is no chat to carry them), or when an agent's `.lever-files` or `.lever-files/in` is a link.
- **Audit.** `file-upload`, `file-view`, `file-download` and `deny-file` lines in
  `.lever-state/remote-audit.jsonl`; the broker audits each file it takes, sends and stores.

## Dictation and read-aloud

With `remote.voice` on, the chat page has a mic beside the message box. A
login taps it, speaks, and taps again; the clip is transcribed on your host by a Whisper model,
and the text lands in the message box at the cursor. **By default it is never sent by itself**:
the login reads it, corrects what Whisper got wrong, and presses Send. A login may turn on
[auto-send](#the-settings-panel) on its own device instead. Either way, what is sent is an
ordinary typed message, with the usual sent-ledger record and provenance.

The transcription runs in the first-party broker tool [`lever-tool-whisper`](/whisper-tool/),
which runs whisper.cpp's `whisper-server` as its child. The proxy hands each clip to the tool over
a Unix socket on the host that only your user can reach. It does not go through the broker, and
agents cannot reach the socket.

While voice is on, each agent message also has a speaker button that reads it aloud: with the
browser's own on-device speech synthesis (`read_aloud: device`, the default), or with a natural
neural voice on your host ([server voices](#server-voices), `read_aloud: server`), falling back to
the device's voice when that is down. `read_aloud: off` turns it off. With voice off, the page
shows neither.

### The settings panel

The sliders icon in the chat header opens a small panel of settings for this device. It shows
only what applies to the open chat: the **read-aloud voice** (when there are two or more voices to
choose from), and two options, each a checkbox that starts off.

- **Send dictation at once.** When the transcription comes back, its text is added after
  whatever is already typed in the box (with a space), and the whole box is sent as if you had
  pressed Send. An empty transcription, a refusal or an error sends nothing and shows the usual
  note. The mic shows a small blue dot while this is on. Only text from your own recording on
  this page is ever sent, and only to the chat that was open when you started recording: if you
  open another chat (or leave and reopen the same one) while the clip is transcribed, nothing is
  sent and the text waits in the first chat's draft. It also waits in the box, unsent, when the
  message before it had no clear answer (sending both together could store that one twice) or
  the chat cannot take a message just then. Shown only when the login has dictation and
  the browser can record.
- **Read new replies aloud.** Each new agent reply that arrives while the chat is open and the
  page is shown is read with the usual read-aloud (the same voice choice, server or device),
  one after another. History loaded when the chat opens, or with "Load earlier messages", is
  never read, nor is a reply that arrives while the microphone is asked for, records or
  transcribes, or while the page is hidden. At most three replies wait, the newest; an agent
  that writes faster than they are read loses the older ones, and server voices stay within the
  login's usual read-aloud limits.
  Browsers play sound only after a tap: the first tap anywhere on the page (or turning the option
  on) allows it for the visit, and a reply that arrives before that shows "Tap anywhere on the
  page to let new replies be read aloud" once, then plays after the tap. A tap on any speaker
  button, or starting a recording, stops it and drops the replies waiting (a reply that arrives
  after that is read again). A locked phone or a
  background tab may not play. Shown only when read-aloud is on for the login.

The options are kept in the browser's local storage, per login, so on a shared device one login's
choice never applies to another. With storage blocked (some private windows), a choice lasts until
the page is reloaded. They change nothing on the server: a contact may use them as well as an
operator, and what each login may send, and to whom, is checked by the broker as for any message.

```yaml
remote:
  voice:
    enabled: true
    socket: /home/you/my-instance/.lever-state/whisper/dictate.sock   # the tool's -dictate-socket
    # max_seconds: 300                        # one clip; at most 600, and at most the tool's -max-seconds
    # read_aloud: device                      # the speaker button: device (default), server or off
    # speak_socket: /home/you/my-instance/.lever-state/tts/speak.sock   # with server: lever-tool-tts's -speak-socket
  allowed_users:
    - operator@example.com
    - {login: client@example.com, tier: contact, agents: [deal], voice: false}   # no dictation for this login
```

Every login gets dictation and read-aloud while voice is on, operators and contacts alike,
except an `allowed_users` entry with `voice: false`.

**Browsers.** Dictation needs MediaRecorder and OfflineAudioContext: current Chrome, Edge, Firefox,
and Safari 14.1 or later (iOS included). The microphone needs a secure context (the HTTPS front);
without one, or without those APIs, the page simply shows no mic. Read-aloud needs the Web Speech
synthesis API and at least one on-device voice, or, for server voices, Web Audio (every current
browser).

### Setting it up

1. **Install whisper.cpp's server yourself.** Lever does not build or install it. Build
   `whisper-server` from whisper.cpp with GPU support: CUDA on a Linux host with an NVIDIA GPU,
   Metal on Apple Silicon (its default there). Install it outside the tree, owned by you or root
   and writable by no one else, for example under `/usr/local/bin`. Without a GPU it still works
   with `-gpu=false`, more slowly: about real time on an older 6-core CPU (see the whisper tool
   guide's [CPU-only Linux host](/whisper-tool/#a-cpu-only-linux-host-no-gpu) section). The model needs disk space (about 1.6 GB for
   `large-v3-turbo`, 0.55 GB for `large-v3-turbo-q5_0`) and about as much GPU memory, or memory
   with `-gpu=false`.
2. **Add the tool to `broker.tools`.** `make install` builds `lever-tool-whisper` next to
   `lever`. All paths are absolute; `-models`, `-server` and `-dictate-socket` must be outside the
   tree. The [whisper tool guide](/whisper-tool/) lists every flag.

   ```yaml
   broker:
     tools:
       - name: whisper
         command: [/home/you/.local/bin/lever-tool-whisper,
                   -tree, /home/you/my-instance/workspace,
                   -models, /home/you/my-instance/.lever-state/voice-models,
                   -server, /usr/local/bin/whisper-server,
                   -model, large-v3-turbo,
                   -whisper-port, "8448",
                   -dictate-socket, /home/you/my-instance/.lever-state/whisper/dictate.sock]
         backend: 127.0.0.1:3212
         operations:
           - {name: transcribe, params: [file]}
   ```

   The `transcribe` operation must be listed (the tool registers it), but no agent can use it
   without an `obtain` grant: see [agents](/whisper-tool/#agents-the-transcribe-operation).
3. **Set `remote.voice`** as above, with `socket` equal to the tool's `-dictate-socket`. Config
   load refuses a `socket` that is no whisper tool's `-dictate-socket`.
4. **Fetch the model:** `lever voice fetch` (or `lever voice fetch large-v3-turbo-q5_0`). It
   downloads into the tool's `-models` directory, from Hugging Face at the commit lever pins, and
   keeps the file only if its size and sha256 match. Neither the tool nor the proxy ever
   downloads a model.
5. **Reload:** `lever reload` starts the tool with the broker and restarts the proxy with the new
   config. A model fetched later is picked up by the running tool within a minute.
6. **Check:** `lever doctor` shows the `voice`, `voice tool` and `voice model` rows, and the
   tool's own row. The `voice tool` and `voice model` rows also run with `remote.voice` off, for a
   whisper tool that only agents use.

### How it works

- **The page.** The mic shows only when the agent list carries voice for the login (voice on, the
  login not excluded, and the tool answering ready on its socket; the proxy asks at most every 5
  seconds) and the browser can record. The page records with the browser's MediaRecorder, then
  decodes the clip, resamples it to 16 kHz mono and encodes it as WAV, all in the browser, and
  posts it to `POST /lever/api/voice/transcribe`. A timer shows the time recorded; recording
  stops by itself at `max_seconds`. Hiding the page (switching tab or app, locking the phone) or
  leaving it ends a recording in progress and discards the clip: nothing is sent, and the page
  says so. While lever transcribes, the page shows "Transcribing…". The
  browser asks for the microphone the first time; the page needs the HTTPS front (a secure
  context).
- **The proxy.** It checks the login, the request and the clip (below), then posts the clip to
  the tool's socket and returns the text. It runs no transcriber of its own.
- **The tool.** `lever-tool-whisper` runs whisper-server as its child, bound to `127.0.0.1` on
  `-whisper-port`, with the model loaded once and every route under a random path prefix that is
  new at each tool start and never logged. Before each start of the child it checks the program
  and the model's size and sha256 again; it restarts the child with a growing delay if it exits.
  The child runs in the `-models` directory, gets a reduced environment (what a GPU build needs to
  find its libraries, no credentials), and its output is discarded, because whisper.cpp prints
  what it transcribes. If something else already listens on the port, the tool does not start the
  child, sends it nothing, and the page shows no mic. On Linux the tool also checks, before it
  sends anything, that the listener is its own child's (a process that bound the port while the
  model loaded is refused); on macOS it cannot tell. The tool checks each clip again and lets one
  clip at a time reach whisper-server. Dictation goes first in queue order: a waiting dictation
  clip is taken before any waiting agent clip, but a clip already running is never interrupted, so
  dictation can wait for up to one agent clip (at most the tool's `-agent-max-seconds` long, 120 s
  by default).
- **Stopping.** The broker stops the tool with SIGTERM, and the tool stops its child before it
  exits. On Linux the child also dies with the tool, even when the tool is killed. On macOS a
  tool killed hard (the broker sends SIGKILL after 1.5 s, and `lever stop` kills a broker that is
  slow to exit) can leave the child running and holding the port; the next start finds it through
  the pid file the tool keeps in `-models`, checks that it is the configured whisper-server on
  this port, and stops it. If another process holds the port, dictation stays off: find it with
  `lsof -nP -iTCP:<port> -sTCP:LISTEN` and stop it, then `lever reload`.
- **The route.** Only for a verified login, like the rest of the chat page. The page sends
  `X-Lever-Voice: 1` with each clip and the proxy refuses a clip without it (a browser sends such
  a header to another origin only after a CORS preflight, which the proxy never grants). The
  body must be WAV in exactly the form the page writes (PCM, 16-bit, 16 kHz, mono, the plain
  44-byte header), at most `max_seconds` long and `2 × 16000 × max_seconds` bytes plus 1 KiB. So
  whisper.cpp only ever parses a header lever has checked byte for byte, never a compressed
  file. The answer is `{"text": "..."}`, trimmed and cut to the chat message limit, or
  `{"error": "<word>"}`: `voice-off` and `origin` (403), `bad-audio` (400 or 415), `too-long`
  (413), `timeout` (408), `rate`, `quota` and `busy` (429), `unavailable` (503). With voice off,
  every path under `/lever/api/voice/` is a 404.
- **Limits.** One transcription at a time, and two more waiting: three slots in all, of which a
  contact never takes the last, so an operator can always dictate. When a browser gives up, the
  proxy closes its request to the tool: a clip still waiting in the tool's queue leaves it, and a
  clip being transcribed ends the tool's request to whisper-server, which stops work on it; the
  slot frees. One clip at a time per login. Per login, 30 clips an hour, 60 minutes of audio a
  day, and 60 attempts an hour (clips that fail their checks count as attempts). A clip does not
  count against the clips or the minutes when the tool never took it: the tool or its socket was
  down, the tool refused the clip before whisper-server, or the browser gave up (or the proxy's
  wait ran out) while the clip waited for its turn in the proxy. Once the tool has taken a clip
  it counts, even if it then waited in the tool's queue, failed, timed out or the browser gave
  up. These counts are kept
  in memory and start again when the proxy restarts. Whisper's known non-speech markers (such as
  `[BLANK_AUDIO]`, `[MUSIC]`, `(inaudible)`) are removed from the text; other brackets, such as
  dictated code, stay. Sending a clip may take one minute plus the time for the largest clip at
  64 KiB/s.
- **Read-aloud.** With the device's voices (`read_aloud: device`, or [server voices](#server-voices)
  that are down), the page uses the browser's speech synthesis with **on-device voices only**
  (those the browser marks as local): a voice that would send the text to a speech service is
  never used, even if it is the browser's default. Before reading, the page removes markdown
  formatting, reads a code block as "code block skipped" and a link as its text or host name.
  Tapping the button again, or another message's, stops it, and so does leaving the page. With more than one on-device voice,
  the chat header offers a choice, which the browser keeps for that device. A device with no
  on-device voice cannot read aloud.

### Security notes

- **Audio stays on your host and is never stored.** The clip goes from the browser to the
  proxy, which holds it in memory, checks it, and passes it over the socket to the tool, which
  passes it over loopback to whisper-server. No audio and no transcript is written to the tree,
  the state directory, a ledger or a log. The transcript goes back only to the login that sent
  the clip. The proxy's audit line (`voice-transcribe` or `deny-voice` in
  `.lever-state/remote-audit.jsonl`) has the login, the clip's length, the outcome and the
  latency, and the tool's log line has the length, the outcome and the latency; never the audio or
  the text.
- **Who reaches what.** The dictation socket is created `0600` in a directory the tool creates
  `0700` (it refuses a directory that is a symbolic link, belongs to someone else or is open to
  other users), so only processes of your user reach it; config load refuses it inside the tree,
  and the jail reaches no host Unix socket. The tool's TCP backend is reached through the broker,
  as for every first-party tool, and offers agents only `transcribe`, and only with a capability.
  Any agent with a whisper `transcribe` capability (obtained, or delegated to it) reads files from
  one folder, the tree root's `.lever-files/whisper/`, which only the manager can write: grant and
  delegate it only to agents that may read what the manager puts there.
  whisper-server has no authentication of its own: it is safe because it listens on host
  loopback only, the jail's egress rules drop every host loopback port that is not on the
  allowlist, and config load refuses `-whisper-port` in `manager.allow_ports`, on the broker's
  jail and admin ports, the proxy port and every tool backend (and the
  `voice` row of `lever doctor` checks it again). Nothing new is mounted into an agent, and no
  agent can call the dictation route: it is the chat page's, behind the login gate.
- **Other host processes and web pages.** whisper-server allows cross-origin requests from any
  site and has a `/load` route that loads a model from any path it is given. Lever therefore puts
  every route under a random 128-bit path prefix, new at each tool start: a web page open on the
  host, or a name rebound to `127.0.0.1`, finds only 404s. The prefix is not a defence against
  other users of the host: whisper-server takes it on its command line, so anyone who can list
  processes can read it, and any local user can connect to a loopback port (and, on macOS, could
  bind it first while the model loads and receive clips). With the prefix, such a user can make
  whisper-server load a model file of their choice, as your user. Run voice only on a host where
  you trust every local user, as for every loopback service. A second instance's
  `manager.allow_ports` on the same host is not checked against this instance's `-whisper-port`:
  keep the ports distinct.
- **The model and the program are checked.** The tool starts whisper-server only with a model
  whose size and sha256 match lever's pinned table, and only if the program's real file is an
  executable owned by you or root that no one else can change, and still the same real file as at
  the tool's first good check. Config load and the tool refuse `-server`, `-models` and `-dictate-socket`
  inside the tree; a `manager.read_only` entry does not excuse them. The vocabulary is a flag in
  `lever.yaml`, never read from a file in the tree, so an agent cannot steer the prompt.
- **Whisper can invent text**, especially on silence or noise. That is why the text always goes
  into the message box for review first.
- **In the browser.** The transcript is text in the message box: like typed text, an unsent
  draft is kept in the browser's local storage for that chat until it is sent or cleared. The
  audio is never stored in the browser. A crash of whisper-server could leave a core dump with
  audio in it, under your system's core dump settings.
- **Doctor.** The `voice` row is about dictation: off, or on with the socket, the clip limit, the
  whisper tool and its port, which read-aloud the page uses, and the logins with no dictation; it
  fails if the jail could reach the port. The `voice tool` and `voice model` rows run for any configured whisper tool, with
  `remote.voice` on or off: with it on they check the tool that serves `remote.voice.socket`, with
  it off the first whisper tool in `broker.tools` (agents only). The `voice tool` row asks the
  tool's dictation socket for its health: not running, running with whisper-server not ready
  (starting, or the program or the model failed a check; the reason is in the tool's log), or
  ready with the model. The `voice model` row fails when the model is missing from `-models`, is
  not the pinned file, or lever's table entry for it is not verified.

### Server voices

The browsers' on-device voices vary: on an iPhone, Safari offers no Siri voice to a web page, and
its voices sound robotic. With `read_aloud: server`, the page reads with a neural voice that runs
on your host instead: [Kokoro](/tts-tool/) (American and British English voices) through the
first-party broker tool [`lever-tool-tts`](/tts-tool/), which runs sherpa-onnx. The text goes only
to your own host, never to a cloud speech service.

1. **Install sherpa-onnx's `sherpa-onnx-offline-tts` yourself**, outside the tree, owned by you or
   root and writable by no one else ([how](/tts-tool/#install-sherpa-onnx)).
2. **Add the tool to `broker.tools`** with `-tree`, `-models`, `-server` and `-speak-socket`
   ([every flag](/tts-tool/#configure-the-tool)).
3. **Set `remote.voice.read_aloud: server`** and `speak_socket` to the tool's `-speak-socket`.
   Config load refuses a `speak_socket` that is no tts tool's `-speak-socket`, or that is the
   dictation socket.
4. **Fetch the model:** `lever voice fetch kokoro-multi-lang-v1_0`.
5. **Reload and check:** `lever reload`, then the `tts tool` and `tts model` rows of
   `lever doctor`.

- **The page.** While the tool answers ready (the proxy asks at most every 5 seconds), the agent
  list carries its voices, and the speaker button reads with them. The page cleans the text as for
  the device's voice, splits it into parts of whole sentences (the first one short, so the voice
  starts within about a second for a short message; the others at most the tool's `-max-chars`)
  and asks `POST /lever/api/voice/speak` for one part at a time, the next while one plays. It plays
  each answer with Web Audio, so it plays on iPhone Safari too, even with the ring switch on silent
  (Safari 16.4 and later). If the first part cannot be had (the tool is down, busy or over a limit),
  the device's on-device voice reads the whole message instead; a later failure stops with a note.
  A tap stops it, and so does hiding or leaving the page. The voice picker (in the
  [settings panel](#the-settings-panel), the sliders icon in the header) lists the server voices;
  the choice is kept per device, apart from the device-voice choice.
- **The route.** Only for a verified login with read-aloud (`voice: false` turns it off), with
  `X-Lever-Voice: 1` from the page's own origin, a JSON body `{agent, id, text, voice}` of at most
  64 KiB, an `agent` the login's list shows and an `id` of the message the text is from (both for
  the audit line), a `voice` of the tool's, and at most `-max-chars` characters of text. The page
  sends the text it shows, not only a reference: a lookup on the server would have to repeat every
  rule of what a login is shown, and a mistake there would read out a message the login may not
  see. The text is bounded instead. The answer is `audio/wav`, or `{"error": "<word>"}`:
  `voice-off`, `origin` and `agent` (403), `bad-request`, `bad-voice` and `bad-text` (400 or
  415), `too-long` (413), `timeout` (408), `rate`, `quota` and `busy` (429), `unavailable` (503).
- **Limits.** Per login, 40,000 characters an hour, 200,000 a day and 1,200 requests an hour, in
  memory. Three requests at a time, of which a contact never takes the last; one per login; one
  with the engine at a time (separate from dictation's: the engine runs on the CPU). A text the
  engine never got does not count.
- **Privacy.** The text and the audio are held in memory only, by the proxy and the tool; the
  engine gets the text as its argument (a local user who can list processes with their arguments
  can read it while a part is spoken) and writes the audio to a private directory of the tool's,
  which the tool reads and removes at once. The proxy's audit line (`voice-speak` or `deny-speak`) has the login, the agent, the
  message id, the length, the outcome and the latency; the tool's log line the length, the voice,
  the outcome and the latency. Never the text, never the audio.
- **Agent text is untrusted input to the engine.** It is bounded, control characters and markup
  are removed, and it is never passed as an option. lever gives the engine no path in the tree
  and expects it to use no network, but it is not sandboxed: it runs as your user, like
  whisper-server, so install a sherpa-onnx you trust. The jail reaches neither the speech socket nor the engine, which has no port.
- **Doctor.** The `tts tool` row asks the speech socket for its health; the `tts model` row
  hashes every file of the model against the manifest of its verified archive. See the [tts tool](/tts-tool/) guide.

## What this does NOT do

- **No new authority.** A remote chat message is text in the agent's session. It is provably
  yours, but it is still not a directive (see the accepted posture above).
- **No destroy.** The page starts, suspends, restarts and stops agents and starts them from a
  template, but never destroys one or removes a workspace: that stays on the host.
- **No room changes by an agent or a contact.** Only an operator, on the page or in `lever.yaml`,
  makes a room or changes its members.
- **No credential on the phone, and none in the proxy.** The proxy forwards nothing and holds no
  session.
- **No sharing unless config says so.** Each instance's rooms are its own. On a central server an
  operator may make a room with agents of instances this one pins, and this instance's agents take part
  in another instance's rooms only when its pin of that instance has a `join` block ([rooms with other
  instances](/chat-server/#rooms-with-other-instances)). Pages of other instances are not shown inside
  this one; a hub's view of another instance's agent terminals is planned, not built.

**Not tested.** OrbStack, a real phone, and a WebSocket through Tailscale serve were not tested.
The web terminal is off on OrbStack.

## See also

- [The chat system](/chat-server/) — rooms and records, local or central, the instance's identity, pinning.
- [Contacts in rooms](/contacts-in-rooms/) — `remote.room_contacts`.
- [Config reference](/reference/config/) — the full `remote:`, `rooms:` and `chat:` key tables.
- [CLI reference](/reference/cli/) — `lever remote serve` / `lever remote status`, `lever identity`.
- [Security model: the chat server and the web side](/security-model/chat-and-web/).
- [Operator directives](/operator-directives/) — the one channel that IS authenticated, if you need
  that instead of (or alongside) chat.
