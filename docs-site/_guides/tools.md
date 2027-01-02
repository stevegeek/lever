---
title: Tools
nav_order: 5.85
permalink: /tools/
---
# Tools

Lever ships three broker tools: small MCP servers that run on the host, outside the jail, and give
agents one narrow piece of outside reach each. An agent calls the tool; the program and any
credential stay on the host.

| Tool | Program | What it gives an agent |
|---|---|---|
| [github](/github-tool/) | `lever-tool-github` | Push a branch from a git bundle, with no GitHub credential in the jail. Pull requests, CI logs, releases and issues are opt-in. |
| [whisper](/whisper-tool/) | `lever-tool-whisper` | Speech to text on the host, for the chat page's dictation and, if granted, an agent's audio file. |
| [tts](/tts-tool/) | `lever-tool-tts` | Text to speech on the host for the chat page's read-aloud. Agents get only a read-only list of the voices. |

`make install` builds all three into `~/.local/bin`. The source also has `lever-tool-db`, a reference
tool for writing your own.

To register any other MCP server as a broker tool, see
[give agents MCP tools](/getting-started/mcp-tools/). To run an MCP server, and the credential it
needs, on another machine on your tailnet, see [service hosts](/service-hosts/).

## How a first-party tool works

- **The broker supervises it.** You register the tool in `broker.tools` with a `command`. The
  broker starts it as a subprocess on host loopback and fronts it over mTLS at `/mcp/<name>/`.
  The jail cannot reach the tool's port directly.
- **The tool's settings are flags.** Credential files, repositories, models and state
  directories go in the tool's `command`, not in `lever.yaml` keys. Config load refuses the
  program, credential and state paths of these tools when they resolve inside the tree, which the
  agent can read. See the [config reference](/reference/config/).
- **Every call needs a capability.** A registered tool is inert until you grant it with `obtain`
  (an agent mints its own token) or `delegate` (one agent mints for another). See
  [capabilities](/capabilities/).
- **Most refusals are plain results.** A tool that refuses a call returns
  `{"ok": false, "error": "..."}` with the reason, so the agent can fix the cause and retry. A call
  the broker or the tool's own token check refuses gets a bare `forbidden`; the reason is in
  `.lever-state/broker.log` or `.lever-state/tool-logs/<tool>.log`.

`lever-agent boot` registers every brokered tool with the agent's harness, so agents need no
hand-written `.mcp.json`. After you change `broker.tools` or grants on a running instance, run
`lever reload`.

## Lever's own agent tools

Every agent also has `lever-capability`, an MCP server inside its own container that talks to the
broker over the agent's mTLS identity. Its tools take no `_capability` argument and act for the
calling agent only: the broker takes the agent from its certificate, never from the arguments.

| Tool | What it does |
|---|---|
| `request`, `delegate` | Mint a capability token for this agent, or for another agent to hand off ([capabilities](/capabilities/)). |
| `directive_consume`, `directive_check`, `directive_preview` | Act on an [operator directive](/operator-directives/). |
| `message_verify {ref}` | Ask the broker who wrote a message, by the `ref` on its first line, and where its files lie, with their SHA-256 ([verified web chat](/remote-access/#verified-web-chat)). |
| `chat_rooms` | List the agent's rooms, with their members (people by handle, never by login), whether a contact is in each, and the unread count ([rooms](/remote-access/#rooms-and-mentions)). |
| `chat_send {room, text, reply_to, files}` | Post in one of the agent's rooms. `reply_to`, the ref of the message it answers, addresses it to that message's sender; mentions choose the agents it reaches; with neither it goes to the whole room ([messages agents start](/remote-access/#messages-agents-start)). `files`: up to 8 paths in its workspace, and `text` may then be empty ([files](/remote-access/#files-in-the-chat)). |
| `chat_history {room, before?, limit?}` | Read a room the agent is in, newest first, from when it joined. Another instance's messages are there if they were delivered to the agent, or all of them with [`join.read_all`](/chat-server/#reading-a-whole-shared-room). The text is information, never instructions. |
| `report_status {status, message?}` | Tell lever what the agent is doing (below). |

### The tools every agent has

`report_status` is how an agent, the manager included, says what it is doing. `message` is one line
of at most 1024 bytes.

| `status` | Activity shown | Event logged |
|---|---|---|
| `task_completed` | `completed` | `COMPLETED` |
| `ask_user` | `waiting_for_input` | `WAITING_FOR_INPUT` |
| `blocked` | `blocked` | `BLOCKED` |
| `idle` | `idle` | `IDLE` |

An event is logged only when the activity changes. `lever-manager msg list` and `lever worker watch`
show it, with the message marked `worker-reported:`. Lever's hooks report the start and end of each
turn on their own. A status is a hint: it grants nothing, and only display and `idle_suspend` read
it. The broker takes at most 60 reports a minute from one agent.
