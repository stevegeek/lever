---
title: "Give agents MCP tools"
nav_order: 2.3
parent: Getting started
permalink: /getting-started/mcp-tools/
---
Part of [getting started](/getting-started/). Steps keep their original numbering.

## 7. Give an agent an MCP server (the various ways)

An MCP server runs on the host, which the jail blocks by default. lever offers two ways to expose
one to an agent: an ambient egress hole, or a capability-gated broker route.

### Approach A — ambient (`allow_ports` + `.mcp.json`)

The simplest path: run the server on a host loopback port, open that one port through the jail's
egress allowlist, and hand the agent an `.mcp.json` pointing at it.

```yaml
# lever.yaml
manager:
  allow_ports: [3200]         # open exactly this host-loopback port to the jail
```

```json
// workspace/.mcp.json  (inside the mounted tree, so the agent's harness reads it)
{ "mcpServers": { "mytool": { "type": "http", "url": "http://host.orb.internal:3200" } } }
```

Note: `lever doctor` fails the `no stray .mcp.json in tree` check while this file exists, because
project-scope MCP entries collide with the user-scope tools `lever-agent boot` registers. Approach A
is therefore incompatible with a clean `lever doctor`; prefer Approach B.

The agent now reaches `mytool` directly. This is easy and fine for a **trusted, read-only** server,
but it is an **ambient** grant. Any agent in the jail can hit that port with no per-call check, and
the port is a standing hole in the egress allowlist for as long as it's listed. There is no
capability, no per-agent scoping, and no audit.

### Approach B — brokered (capability-gated, recommended)

Register the server as a **broker tool** instead. The capability broker fronts it over mTLS at
`/mcp/<name>/`; an agent reaches it only with a capability token the broker mints, bound to that
agent's identity. No `allow_ports` hole, no hand-authored `.mcp.json`: `lever-agent boot` (baked
into the image) discovers registered tools via the broker's `/tools` and runs `claude mcp add` for
each. You get per-agent scoping and an audit trail. The model (enrolment, tokens, delegation,
revocation) is in [capabilities](/capabilities/). Boot also registers `lever-capability`, the
agent's own server for minting tokens, verifying messages and reporting its status with
`report_status`; its tools take no capability token ([the tools every agent has](/tools/#the-tools-every-agent-has)).

There are **two kinds** of broker tool:

**External tool** (`external: true`) — front a server that is *already running*; the broker does
not spawn it. Use this for third-party or desktop-app servers (e.g. AppleScript-driven servers,
where Automation permission is tied to your login session). Bind it on host loopback; the rules
are under [External MCP servers](/reference/config/#external-mcp-servers-external-true) in the
config reference. Pick a capability grain:

```yaml
broker:
  tools:
    # fine: only the listed operations are callable; arguments can be pinned.
    - name: docs-search
      external: true
      backend: 127.0.0.1:3302
      operations:
        - {name: search}
      allowed_values: {database: [work, personal]}
    # coarse: one wildcard capability admits the server's WHOLE surface.
    - name: tasks
      external: true
      gate: coarse
      backend: 127.0.0.1:3300
```

- `gate: fine` (the default) — enumerate `operations`; a token authorises one operation, and
  `allowed_values` pins arguments. Use for anything sensitive.
- `gate: coarse` — one wildcard grant (`op: "*"`) admits every call the server exposes.

**First-party (captool) tool** — a tool the broker **supervises** as a subprocess (you give it a
`command`), written with the captool SDK so it re-verifies the capability itself and the broker
forwards the token to it. Use this when you're *writing* the tool and want it capability-aware with
the tightest control. In your own Go module, get the SDK with
`go get github.com/stevegeek/lever/v2@<tag>` and import `github.com/stevegeek/lever/v2/captool`:

```yaml
broker:
  tools:
    - name: db
      command: [lever-tool-db]     # the broker launches + supervises this
      backend: 127.0.0.1:3201       # the loopback address it listens on
      operations:
        - {name: read}
      allowed_values: {table: [users, orders]}
```

### Granting access — who may use which tool

A registered tool is inert until an agent is granted a capability for it. Grants are per-identity
and default-deny:

```yaml
manager:
  obtain:
    - {tool: tasks, op: "*"}                      # the manager may use tasks itself
  delegate:
    - {tool: docs-search, op: search, to: [worker]}  # …and may hand worker this at dispatch
workers:
  - name: worker
    dir: workers/worker
    obtain:
      - {tool: db, op: read}                         # worker may use db.read — nothing else
```

- **`obtain`** — the agent can self-mint a capability for the listed `{tool, op}`.
- **`delegate`** — the manager can mint a token bound to a named recipient worker at dispatch time.
- No grant means no access, and a token minted for one agent is rejected from another
  ([capabilities](/capabilities/)).
- After editing `broker.tools` or grants on a running instance, run `lever reload`
  ([operations](/operations/#changing-config-on-a-running-instance)).

### Which should I use?

| | Ambient (A) | Brokered — external (B) | Brokered — first-party (B) |
|---|---|---|---|
| Best for | quick, trusted, read-only | an existing/third-party server (esp. desktop-app/AppleScript) | a tool you're writing |
| Broker spawns it? | no | no (you run it) | yes (supervised) |
| Per-agent scoping / audit | no | yes | yes |
| Egress hole | standing (`allow_ports`) | none | none |
| Capability required per call | no | yes (token stripped) | yes (token forwarded) |

Start with **A**; move a server to **B** when you want it scoped per agent, audited, and off the
ambient allowlist. See the [config reference](/reference/config/) for every key and
[security model §6.2](/security-model/credentials/) for what the gate does and does not protect.

Every agent also has lever's own MCP server, `lever-capability`, whose tools need no capability token: `request`
and `delegate` (mint capabilities), the directive tools, `message_verify {ref}`, `chat_rooms`,
`chat_send {room, text, files}` and `chat_history`. See [tools](/tools/#levers-own-agent-tools).

See also [tools](/tools/), the section for the first-party broker tools lever ships:
[the github tool](/github-tool/), which pushes agent branches without a GitHub credential in the
jail (and, if you turn them on, opens and merges PRs, tags releases and reads CI), [the whisper tool](/whisper-tool/), which runs speech to text on the host for the chat page's dictation and,
with a grant, for agents, and [the tts tool](/tts-tool/), which reads the chat page's messages aloud with a
voice on the host.
