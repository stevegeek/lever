---
title: "Give agents MCP tools"
nav_order: 2.3
parent: Getting started
permalink: /getting-started/mcp-tools/
---
# Give agents MCP tools

Part of [getting started](/getting-started/).

An MCP server runs on the host, which the jail cannot reach by default. Expose it to an agent as a
**broker tool**: the broker fronts it, and an agent can call it only with a capability that your config
grants it. You write no `.mcp.json`; each agent registers the tools at its start. Or open its port to
the whole jail, with no check at all ([below](#the-other-way-open-a-port)).

## Register the tool

There are **two kinds** of broker tool:

**External tool** (`external: true`) — front a server that is *already running*; the broker does
not spawn it. Use this for third-party or desktop-app servers. It must listen on host loopback; the
rules are under [External MCP servers](/reference/config/#external-mcp-servers-external-true). Pick how
fine the capabilities are:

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

- `gate: fine` (the default): a token authorises one of the listed `operations`. A token can also pin
  an argument to a value, and `allowed_values` lists the values it may pin
  ([tokens](/capabilities/#tokens-minting)). Use this for anything sensitive.
- `gate: coarse`: one wildcard grant (`op: "*"`) admits every call the server exposes.

**First-party (captool) tool** — a tool the broker starts and **supervises** (you give it a
`command`), written in Go with the captool SDK, so that it verifies the capability again itself. Use
this when you write the tool. In your own Go module, get the SDK with
`go get github.com/stevegeek/lever/v2@<tag>` and import `github.com/stevegeek/lever/v2/captool`;
[`examples/assistant-demo`](https://github.com/stevegeek/lever/tree/main/examples/assistant-demo) has a
complete one. lever looks a bare command up in `/usr/local/bin:/usr/bin:/bin` only, so give an absolute
path for a tool installed elsewhere:

```yaml
broker:
  tools:
    - name: db
      command: [/path/to/my-db-tool] # the broker launches + supervises this
      backend: 127.0.0.1:3201       # the loopback address it listens on
      operations:
        - {name: read}
      allowed_values: {table: [users, orders]}
```

## Grant it

A registered tool is of no use to an agent without a grant:

```yaml
manager:
  obtain:
    - {tool: tasks, op: "*"}                         # the manager may use tasks itself
  delegate:
    - {tool: docs-search, op: search, to: [worker]}  # ...and may hand worker this one
workers:
  - name: worker
    dir: workers/worker
    obtain:
      - {tool: db, op: read}                         # worker may use db.read, nothing else
```

- **`obtain`**: the agent may mint a capability for this tool and operation itself.
- **`delegate`**: the manager may mint one for a named worker.
- No grant means no access, and a token minted for one agent is refused from another
  ([capabilities](/capabilities/)).

An agent registers its tools when it starts, so after you add a tool run `lever stop && lever start` and
resume the workers that need it. For a changed grant alone `lever reload` is enough. Check the
*tool backends* row of `lever doctor`. Ask an agent to use the
tool: its skill (from `lever init`) tells it how to mint and attach the capability. If a call is refused,
the reason is in `.lever-state/broker.log`.

## The other way: open a port

`manager.allow_ports` opens a host loopback port to the jail, and a `.mcp.json` in the tree points the agents
at it:

```yaml
manager:
  allow_ports: [3200]
```

```json
{ "mcpServers": { "mytool": { "type": "http", "url": "http://host.orb.internal:3200" } } }
```

On Lima the host is `host.lima.internal`.

Every agent in the jail can then use that port for as long as it is listed, with no grant, no
check per call and no audit. Use it only for a quick trial of a trusted, read-only server. `lever doctor` fails its
*no stray .mcp.json in tree* row while the file exists.

| | Broker tool, external | Broker tool, first-party | Open port |
|---|---|---|---|
| Best for | an existing or third-party server | a tool you write | a quick trial |
| Who runs it | you | the broker | you |
| Scoped per agent, and audited | yes | yes | no |

## Tools you get with lever

Every agent has lever's own MCP server, `lever-capability`, which mints capabilities, verifies messages,
reports status and posts in rooms ([the tools every agent has](/tools/#the-tools-every-agent-has)). Lever also ships
broker tools you can turn on: [github](/github-tool/), [whisper](/whisper-tool/) (speech to text) and
[tts](/tts-tool/) (text to speech).
