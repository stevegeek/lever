---
title: Architecture
nav_order: 4
---
# Architecture

Every agent, the manager included, is a plain rootless podman container that Lever starts in the jail,
with its record on the host and `lever-agent init` as its first process. Around that runtime Lever has a
**project model** (a project is a directory), a **jail** that contains every agent, a **capability
broker** on the host for credentials, tools and messages, a **chat server** that stores every message, and
one operator command, `lever`.

## 1. Layers

{% raw %}
```mermaid
flowchart TB
    subgraph host["HOST · macOS or Linux"]
        direction LR
        L(["<b>lever</b><br/>operator CLI"])
        BK["<b>Capability broker</b><br/>holds the real credentials<br/>mints capability tokens<br/>/llm · /mcp/&lt;tool&gt; · /msg/*"]
        MCP[("<b>Broker tools</b><br/>MCP servers<br/>on 127.0.0.1")]
        L -. spawns .-> BK
        BK --- MCP
    end

    subgraph vm["LINUX VM · OrbStack or Lima · the hardware-virtualization boundary"]
        subgraph jail["THE JAIL · an OrbStack isolated machine, or the Lima VM itself"]
            RD["<b>rootless podman</b><br/>runs every agent"]
            MGR(["Manager"])
            WA(["Worker A"])
            WB(["Worker B"])
            FW{{"<b>Egress allowlist</b><br/>iptables / ip6tables<br/>in the jail's netns"}}
        end
    end

    LAN["LAN · other hosts"]

    L ==>|"manager lifecycle, attach<br/>podman create / exec"| RD
    BK ==>|"worker dispatch<br/>podman create / exec"| RD
    RD --> MGR & WA & WB
    MGR --> FW
    WA -->|all egress| FW
    WB --> FW
    FW ==>|"allowlisted host ports only:<br/>the broker, allow_ports"| BK
    FW -. dropped .-x LAN

    classDef hostNode fill:#3b82f61f,stroke:#3b82f6,stroke-width:1.5px
    classDef jailNode fill:#f59e0b1f,stroke:#d97706,stroke-width:1.5px
    classDef agentNode fill:#10b9811f,stroke:#059669,stroke-width:1.5px
    classDef guard fill:#ef44441f,stroke:#dc2626,stroke-width:2px
    classDef outside fill:none,stroke:#9ca3af,stroke-dasharray:4 3,color:#9ca3af
    class L,BK,MCP hostNode
    class RD jailNode
    class MGR,WA,WB agentNode
    class FW guard
    class LAN outside

    style host fill:#3b82f60d,stroke:#3b82f6,stroke-width:2px
    style vm fill:#8b5cf60d,stroke:#8b5cf6,stroke-width:2px,stroke-dasharray:6 4
    style jail fill:#f59e0b0d,stroke:#d97706,stroke-width:2.5px
```
{% endraw %}

- **The host** is macOS or Linux. `lever`, the capability broker and the broker tools run there,
  outside the jail.
- **The Linux VM is the only hardware-virtualization boundary.** With the `orbstack` backend
  (macOS) the jail is an OrbStack *isolated machine* inside OrbStack's VM; with the `lima` backend
  (macOS or Linux) the jail is the Lima VM itself, with its own kernel. The jail and the containers
  inside it are kernel namespaces, so nesting adds no per-level CPU cost, and on either backend a
  single kernel is shared across the manager and all workers — a security trade noted in
  [the security model](/security-model/compromise/).
- **The jail is the containment boundary.** The egress allowlist is enforced in the
  jail's network namespace, outside the agent containers. It drops the LAN and every host port but the
  broker's and those in `manager.allow_ports`; the public internet is open unless `egress: closed`.
  Agents reach the host by the backend's alias: `host.orb.internal` on OrbStack, `host.lima.internal`
  on Lima.
- **The jail is a contract, not a product.** OrbStack and Lima both implement it; see
  [containment backends](/reference/backends/).

## 2. The project model: a project is a directory

A Lever **instance is one tree**. Each agent works in place on it: the manager in the whole tree, a worker
in one subdirectory. There are no clones, no git worktrees and no sync. Each agent is a podman container named
`<project>--<name>`, with its home in the jail (`~/.lever/agents/<project>/<name>/home`) and its record in
the host's `.lever-state/runtime/agents.json`.

{% raw %}
```mermaid
graph TD
    root["project tree root = MANAGER workspace (whole tree, rw)<br/>- the jail's only mounted host dir<br/>- ONE instance"]
    root --> kb["instance content: knowledge base + tools<br/>(instance convention, not required by the core)"]
    root --> workers["workers/"]
    workers --> a["workers/app-a/ → worker A workspace (repo inside)"]
    workers --> b["workers/app-b/ → worker B workspace (repo inside)"]
```
{% endraw %}

- **The manager** sees everything, the worker directories included, so edits are live to all. Nothing but
  convention keeps it out of a worker's files. `manager.read_only` makes chosen directories read-only to it.
- **A worker** gets only its own subdirectory as a mount, so a sibling's files are absent from its
  container, not hidden. Lever checks every container's mounts against the guest kernel's mount table before
  anything in it runs, and removes one that differs
  ([worker isolation](/security-model/worker-isolation/)).
- **The tree root must not be a git repository**: that would defeat the isolation between workers, and the
  config is refused. A worker's subdirectory may hold repositories.
- **The manager can start only what the config declares**, and only through the broker
  ([config trust](/security-model/config-trust/)).

## 3. Components

On the host:

| Component | Role |
|---|---|
| `lever` | The operator's command. It provisions the jail and drives the manager's lifecycle. |
| Agent runtime | The code in `lever` and the broker that starts, suspends and stops agents with podman. Each agent's wanted state is one host record; its phase is computed from the record and `podman ps`, never stored. `lever start` and `lever apply` write the config into the manager's record before each start. |
| Capability broker | Holds the model credential and adds it to each model call (`/llm`), mints capability tokens bound to an agent's certificate, gates tool calls, decides and signs every message, starts and stops workers and spawned agents, and keeps their event log (`.lever-state/runtime/events.jsonl`). It also runs the [operator directives](/operator-directives/) channel. |
| Chat server | Stores every room's record, messages, read marks and delivery states. By default it is a sandboxed child of the broker, on a Unix socket; or one central server, run by a [hub](/hub/), serves several instances. The broker is its only client. See [the chat system](/chat-server/). |
| Broker tools | MCP servers the broker supervises or fronts ([tools](/tools/)). The jail holds none of their credentials. |
| Remote proxy | Optional (`remote:`). Serves the chat page on loopback, behind a front that says who the visitor is. It reaches rooms, agents and terminals only through the broker's operator socket. See [remote access](/remote-access/). |

In the jail:

| Component | Role |
|---|---|
| Rootless podman | Runs every agent container. |
| `lever-agent init` | The first process of every agent: it enrols with the broker, starts the gateway and renewal sidecars and runs Claude in tmux. Claude's hooks and the `report_status` tool tell the broker what the agent does. |
| `lever-manager` | The manager's command for workers, messages and events, a client of the broker. |
| The agent image | Claude Code and lever's in-jail binaries; an instance may [extend it](/getting-started/install/#extend-the-image). |

What belongs to Lever and what to your setup is in [core vs instance](/core-vs-instance/).

## 4. The dispatch / notification loop

The manager dispatches work to a worker, then watches a stream of events instead of asking. Every agent's
events, the manager's included, come from the broker's event log:

| Event | Source |
|---|---|
| `COMPLETED`, `WAITING_FOR_INPUT`, `BLOCKED`, `IDLE` | the agent's own word, from `report_status` and its hooks |
| `ERROR` | Lever: the agent's container died |
| `DELETED` | Lever: its record was removed |
| `DELIVERY_FAILED` | Lever: a message to it could not be pasted |

{% raw %}
```mermaid
sequenceDiagram
    participant Hu as Human
    participant Mg as Manager
    participant Br as Broker
    participant Pd as podman (jail)
    participant Wk as Worker agent
    Hu->>Mg: "do X in app-a"
    Mg->>Br: start worker (POST /worker/start, mTLS)
    Br->>Pd: podman create, init, mount check, start (task in the start file)
    Pd->>Wk: lever-agent init, then Claude in tmux
    Wk-->>Br: report_status ask_user ("which DB?") (POST /agent/status, mTLS)
    Br-->>Mg: WAITING_FOR_INPUT (POST /msg/list, mTLS)
    Mg->>Hu: relay question
    Hu->>Mg: answer
    Mg->>Br: message worker (POST /msg/send, mTLS)
    Br->>Pd: podman exec: paste into the worker's tmux pane
    Wk-->>Br: report_status task_completed (POST /agent/status, mTLS)
    Br-->>Mg: COMPLETED (POST /msg/list, mTLS)
    Mg->>Hu: report done
```
{% endraw %}

No agent can reach podman or another agent's container. Dispatch and messages both go through the broker, and
only it can put text in an agent's terminal.

### Rooms

Two parties may message each other only if one room holds both. A party is an agent or a login in
`remote.allowed_users`. An instance has:

- a room of two for each login and each agent it may message;
- a room for the manager and each worker, and each agent the manager spawned from a template that
  still lists it;
- the rooms of `rooms:` in `lever.yaml`, and those an operator makes on the chat page;
- on a central server, the rooms of other instances that its own config lets its agents join.

A sealed agent is in no room, and no agent or contact can make a room or join one. Each room has a record
that its owner signs. The rules are in
[rooms](/security-model/worker-isolation/#47-rooms-who-may-message-whom).

### The path of a message

Every message is a post in a room, stored on the chat server before anything is delivered. For every sender
the broker takes the same steps:

1. Check that the sender may post in the room, and the limits.
2. Choose the recipients: the agents mentioned, or with no mention every other agent in the room.
3. Sign the message with the instance's key and store it on the chat server.
4. For each recipient agent, record the delivery in the sent ledger under a fresh ref, and paste the
   message into the agent's tmux pane. An agent that is not running gets it from the broker's disk queue when it
   next runs, after a second room check.

The recipient passes the ref to `message_verify`, which answers who wrote the message and its true text
([verified web chat](/remote-access/#verified-web-chat)).

**Agent to agent.** `lever-manager msg send` posts to one agent in a room both share; `chat_send` posts in a
room the agent names. The room's other members can read either.

**A person to an agent.** The chat page posts to the remote proxy, which passes the front's verified
login to the broker. The page shows each recipient's delivery state.

**An agent to a person.** The agent calls `chat_send` in a room the person is in. The open pages of that room's
readers show it and, with push on, their devices.

**Between instances.** On a [central chat server](/chat-server/#central) a room may hold agents and people
of several instances. The owner signs the room's record; the server checks that each member posts as itself
and serves each only what it may read; and every other instance decides from its own config which owners'
rooms its agents join, and checks each record and message against the keys it pinned. Its broker reads the
server every 5 seconds. See [rooms with other instances](/chat-server/#rooms-with-other-instances).

```
agent ──msg send / chat_send──▶ broker ──▶ chat server ──▶ sent ledger ──podman exec (paste)──▶ agent pane
page ──▶ proxy ──operator socket──▶ broker ──▶ (as above)
broker ──events──▶ proxy ──▶ page
hub page ──▶ hub proxy ──▶ hub broker ──▶ hub's chat server ◀──read every 5 s── other broker ──checks, paste──▶ agent pane
```

Lever keeps no task records: see [track tasks yourself](/conventions/#track-tasks-yourself).

## 5. Entry point

`lever start`, on the host:

1. brings up the jail, with rootless podman and the egress rules, and the broker with its chat
   server;
2. writes the config into the manager's record, then creates the manager, resumes it on its
   conversation, or leaves it alone when it runs;
3. attaches your terminal to the manager's tmux session. After you detach, the manager keeps running.

[Detach, stop, or destroy](/getting-started/first-run/#7-detach-stop-or-destroy) says what each way out keeps.

## 6. Agent image & runtime provisioning

Lever ships a minimal image with Claude Code; an instance extends it with the runtimes its workers need
([extend the image](/getting-started/install/#extend-the-image)).

**Images are tagged by architecture** (`lever.local/lever-claude:arm64`, `:amd64`), never `:latest`. An
image name without a tag in the config gets the jail's architecture, so one config works on an arm64
laptop and an amd64 server. A name with a tag or digest is used as written.

**One image serves every agent.** Lever starts each with `--entrypoint /usr/local/bin/lever-agent` and the
argument `init`, so the image's own entrypoint never runs, and with `--pull=never`. A
[command run](/operations/#command-runs) is the exception: it runs its template's `command` with no
`lever-agent`.

**Filesystem performance:** the project tree crosses the VM's shared-folder mount, which is slow for
operations on many small files, such as large dependency installs.

## 7. Agent identity & the cert path

Every call an agent makes to the capability broker is mTLS, authenticated by a short-lived (24h)
per-agent certificate whose CN every capability token is bound to. Enrolment, the renewal
sidecars, the per-handshake re-read invariant, and the two long-lived in-container clients (the
agent gateway and the capability server) are described in
[Agent identity & certificates](/agent-identity/).
