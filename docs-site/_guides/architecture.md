---
title: Architecture
nav_order: 4
---
# Architecture

Every agent's events (`COMPLETED`, `WAITING_FOR_INPUT`, `BLOCKED`, `IDLE`, `ERROR`, `DELETED`,
`DELIVERY_FAILED`), the manager's included, come from the broker's event log; the operator skill
relies on these names (internal/skills/lever-operator/SKILL.md).

Lever is an orchestration-and-interface layer. Every agent, the manager included, runs on
**Lever's own runtime**: a plain rootless podman container that Lever starts in the jail, with its
record on the host and `lever-agent init` as its first process. One runtime serves every agent:
the broker drives workers and spawned agents, and `lever up` and `lever apply` drive the manager.
Around that runtime Lever has an **opinionated project model** (a project is a directory), a
**security jail** that contains every agent, a **capability broker** (Lever's own host-side
credential and tool-access broker), a **chat server** that stores every message, and a **single
operator surface** (`lever`).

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
    FW ==>|"allowlisted only:<br/>broker + model API<br/>via the host alias"| BK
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
  [security-model.md §8](/security-model/compromise/).
- **The jail is the containment boundary.** The egress allowlist is enforced in the
  jail's network namespace, outside the agent containers. Allowlisted traffic reaches the broker
  through the backend's host alias: `host.orb.internal` on OrbStack, `host.lima.internal` on Lima.
- **The jail is a contract, not a product.** OrbStack and Lima both implement it; see
  [containment backends](/reference/backends/).

## 2. The project model: a project is a directory

A Lever **instance is one tree**. Each agent, the manager included,
is a podman container named `<project>--<name>`, with its home in the jail user's
`~/.lever/agents/<project>/<name>/home` and its record in the host's
`.lever-state/runtime/agents.json`. The manager's record is of kind `manager`, and a file holds at
most one. Each agent is bound to an explicit, in-place workspace: the
manager's workspace is the whole tree root; a worker's is one subdirectory of it. There are no clones, no git worktrees, and no sync loop — an agent
edits the real files. A worker's subdirectory may itself contain a git repository (to the runtime
it is just files), but the **tree root itself must be non-git**, see below.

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

- **Manager** — workspace is the whole tree root: the instance's knowledge base and tools, plus a
  live view of every worker. Its `manager.read_only` entries are read-only binds over their own
  place in the tree, and their parents and the worker directories are pinned (bind-mounted over
  themselves). Lever checks those paths three times: on the host before every start (each must be
  a real directory reached through no symbolic link), in the guest before `podman run` (each must
  resolve to exactly its place in the tree), and after the start, against the guest kernel's mount
  table; a mismatch removes the container and fails the start.
- **Workers** — each an agent in the *same* project, bound to its own subdirectory. Isolation
  between workers is **"defense by absence"**: a worker's container bind-mounts only its own
  configured subdirectory, so a sibling's directory is never a mount source for it — not merely
  hidden by convention. Lever resolves the subdirectory in the jail, refuses one that leaves the
  tree, mounts the resolved path, and checks every mount of the created container against the
  guest kernel's mount table before anything in it runs (create, init, check, start). This holds only on a **non-git tree root** (config validation
  enforces it at load time); see [security-model.md §4](/security-model/worker-isolation/) for the full guarantee and its
  residual.
- **The manager's mounts overlap the workers' by design** — its workspace physically contains
  every worker directory, so edits are live to all parties. File-level isolation between the
  manager and a worker's subdirectory is convention, not enforcement: the manager is trusted with
  whole-tree oversight. This is not an access control against a hostile *worker* — a worker cannot
  reach outside its own subdirectory at all (previous bullet). The *dispatch* boundary is enforced
  separately: the manager can start only workers declared in the config, and only via the broker
  ([security-model.md §5.4](/security-model/config-trust/)).
- The core requires only a tree root plus configured worker subdirectories; the `knowledge base +
  tools` layout and the `workers/` nesting above are instance conventions.

**The tree root is never a git repository.** A git tree root would defeat the defense-by-absence
guarantee above. Config validation enforces a non-git tree root.

## 3. Components

| Component | Role | Core or instance |
|---|---|---|
| `lever` (Go binary) | operator CLI + entry point; drives the manager's lifecycle on the agent runtime; provisions the jail | **core** (runs on host) |
| rootless podman | the container runtime of every agent (rootless, see security-model.md) | core (inside the jail) |
| Agent runtime (`internal/podmanrt`) | one runtime for every agent, used by the capability broker and by `lever up`, `apply`, `stop`, `attach`, doctor and the conversation commands: one `podman create`, `podman init` and `podman start` per start, with the mount check, and a closed agent's network rules, between init and start, `podman stop` and `podman rm` for suspend and stop, a paste into the agent's tmux pane for a message. Each agent's desired state is one record in `.lever-state/runtime/agents.json`; phases are computed from the record and `podman ps`, never stored. The manager's record follows the config: `lever up` and `lever apply` write it before every start of a manager that is not running; the broker never writes its shape | **core** (runs on host, drives the jail) |
| `lever-agent init` | PID 1 of every agent container, the manager's included: enrols with the broker, writes Claude's first-run state, starts the gateway and renewal sidecars, runs Claude in tmux, reaps children. Claude's hooks and the `report_status` tool post the agent's activity to the broker's `/agent/status` | **core** (inside each agent) |
| Lever capability broker | host-side: holds the real model key (api-key mode), mints CN-bound capability tokens, proxies `/llm` (api-key mode) and gated MCP tool calls, decides and relays every message by [rooms](#rooms) (`/msg/send`, `/msg/list`, `chat_send`), signs every message with the instance's key and posts it to the chat server before it delivers it, signs the record of every room it owns (`.lever-state/chat-records/`), starts and stops workers and spawned agents, keeps their event log (`.lever-state/runtime/events.jsonl`), and runs the [operator-directive](/operator-directives/) channel (a 0600 UDS admin socket + agent-facing `directive_consume` over mTLS; see [security-model](/security-model/operator-directives/)) | **core** (runs on host) |
| Chat server (`lever broker chat`, a hidden command) | the store of every room's record, messages, read marks and delivery states. Local by default: a sandboxed child of the broker on the host, on the Unix socket `.lever-state/chat.sock` (TLS with a key made at each start), with its store in `.lever-state/chat/store/`. The broker is its only client. Or central: the same child run by a [hub](/hub/) (`chat.serve`) with one TCP listener, for several instances whose rooms may hold agents of more than one. See [the chat system](/chat-server/) | **core** (runs on host) |
| First-party broker tools | MCP servers the broker supervises on the host (`command:` in `broker.tools`): `lever-tool-github` ([github](/github-tool/)), `lever-tool-whisper` ([whisper](/whisper-tool/)), `lever-tool-tts` ([tts](/tts-tool/)); the jail holds none of their credentials | **core** (runs on host) |
| Remote proxy (`lever remote serve`) | optional (`remote:`): the web front for the chat page, on loopback (default port 8445). It answers every request itself and forwards nothing. The front's verified header is the identity, and `lever.yaml` decides what each login may do. It reaches rooms, agent states, the live output, the terminal and the buttons only through the broker's operator socket | **core** (runs on host) |
| Manager **runtime/role** | a singleton agent with the whole-tree workspace that dispatches work and watches events | **core role** |
| Manager **prompt / skills / tool (MCP) config** | what makes it *this* manager | **instance-supplied config** |
| Worker agents | podman containers on Lever's own runtime, each bound to its own subdirectory workspace; isolated from siblings by defense-by-absence (§2) | core lifecycle; instance defines the workers |
| Agent base image | the coding-agent harness container | **core ships a generic minimal base; the instance extends/bakes its own** (see §6) |
| Notification bridge | turns the broker's event stream into a file/sink the operator watches | core mechanism; **sink path is instance-configured** |

The core knows the *manager* as a first-class role (singleton, whole-tree workspace, event-watcher),
but everything that makes it a *particular* manager, its boot prompt, its skills, which tool/MCP
ports it may reach, is configuration the instance supplies.

## 4. The dispatch / notification loop

The manager dispatches a unit of work to a worker and then watches a typed event stream rather than
polling. Two events matter most: `WAITING_FOR_INPUT` (the worker is waiting on a decision) and
`COMPLETED`. The worker reports both itself with the `report_status` tool; the broker records them
in its event log, marked as the worker's word. The manager reports the same way. Lever adds
`ERROR` when an agent's container dies,
`DELETED` when its record is removed, and `DELIVERY_FAILED` when a message could not be pasted.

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

Messaging follows the same broker-mediated shape as dispatch: `lever-manager msg send`/`msg
list`/`watch` are thin mTLS clients of the broker's `/msg/send` and `/msg/list`, never of
podman directly. No agent can reach podman or another agent's container, so only the broker can
address an agent's inbox: it runs the
`podman exec` that pastes a message into an agent's pane (see
[security-model.md §4](/security-model/worker-isolation/)). The broker records each send in a host-side sent ledger first, and a
recipient learns who wrote a message only by asking the broker (`message_verify` with the
message's ref); see [verified web chat](/remote-access/#verified-web-chat).

### Rooms

Two parties may message each other only if one room holds both. A party is an agent or a login in
`remote.allowed_users`. Rooms come from four places: `lever.yaml`, the broker's record of each
spawned agent, the rooms an operator made on the chat page, and, on a central server, the signed
records of other instances that this instance's config lets its agents join. Each room has a record its owner
signs, which lists its members and the time span of each; the room's id starts with the owner's
instance id. There is a
room of two for each login and agent it may message, a room for the manager and each worker (and
each agent the manager spawned from a template that still lists it), the rooms of `rooms:` (agents
and people), which templates may name, the page rooms, and, on a central server, the rooms of other instances this instance's config lets
its agents join. A sealed agent is in no room. One broker
function decides every send and every read; no agent and no contact can make a room or join one.
See
[rooms](/security-model/worker-isolation/#47-rooms-who-may-message-whom).

### The path of a message

Every message is a post in a room, and every post is stored on the chat server before anything is
delivered. The broker takes the same steps for every sender: it checks that the sender may post in
the room, reads the mentions to choose the recipients (no mention: every agent in the room but the
sender), checks the limits, signs the message with the instance's key and posts it to the chat
server. Then, for each recipient agent, it records a delivery in the sent ledger with a fresh ref and
puts the message in the agent's tmux pane with one `podman exec`, for the manager as for every
other agent. A recipient that is not running gets it from the broker's disk queue when it next
runs, after a second room check. The recipient verifies the ref with `message_verify`.

**Agent to agent.** `lever-manager msg send` (the broker's `/msg/send`) is a post addressed to the
target, in a room both share. `chat_send` posts in a room the agent names, to the members it
mentions. Either way the text is stored in the room, and the room's other members can read it.

**A person to an agent.** The chat page posts to the remote proxy, which passes the front's
verified login to the broker over the operator socket. The broker posts it as above (the ledger
kind is `web:<tier>:<login>`) and answers the page with each recipient's delivery state. The agent
verifies the ref and gets back `web`, the tier and the text.

**An agent to a person.** The agent calls `chat_send` in a room the person is in. The broker's
event stream tells the proxy, which tells the open pages of that room's readers and, with push on,
their devices.

**Between instances.** On a [central chat server](/chat-server/#central), run by a [hub](/hub/), a
room may hold agents and people of several instances. There are no special room kinds: such a room
is a room whose record names more than one member instance.

- **The owner** (any instance on the server, such as the hub) makes the room on its page and signs
  its record.
- **The chat server** stores it, checks that only the owner writes the record and that each member
  posts as itself, and serves each member only what its own span allows.
- **Each other member instance** decides for itself, from its own config: it pins the instances it
  trusts (`chat.instances`), and its agents take part only in rooms of an owner whose pin has a `join`
  block, under the join rule. It checks every record and every message against its own pins.

One post from a hub's operator to an agent of another instance: the page posts to the hub's proxy,
its broker signs the message with the hub's key and posts it to the server. The agent instance's
broker reads the room every 5 seconds, checks the record, the pinned key, the signature, the rate and
the age, decides from its own config whether the person counts as its operator, and pastes the
message to the running agent (or queues it, in that agent's `remote` room with the hub) with a first
line that names the room and the sender's instance. The agent verifies the ref with `message_verify`
(result `remote`) and answers with `chat_send` in the same room, with the ref
as `reply_to`, so that the answer is addressed to the sender alone.

```
agent ──msg send / chat_send──▶ broker ──▶ chat server ──▶ sent ledger ──podman exec (paste)──▶ agent pane
page ──▶ proxy ──operator socket──▶ broker ──▶ (as above)
broker ──events──▶ proxy ──▶ page
hub page ──▶ hub proxy ──▶ hub broker ──▶ hub's chat server ◀──read every 5 s── other broker ──checks, paste──▶ agent pane
```

**The task ↔ agent contract.** The core knows nothing about an instance's task records and carries
no correlation id. The bridge relays agent messages verbatim; an instance that needs correlation
instructs its workers to echo a task id in their messages (see [conventions](/conventions/)). The
instance's records remain the authority on what was asked and whether it is done.

## 5. Entry point

`lever up` is the everyday command an operator runs on the host. It:

1. Ensures the jail (the OrbStack isolated machine or the Lima VM) is up, with rootless podman
   and the egress allowlist applied, and the broker (with its chat server) running on the host.
2. Ensures the manager agent is up: it writes the config into the manager's record, then resumes
   the prior conversation if the manager was suspended or died, creates it if absent, and keeps it
   if already running.
3. Hands the terminal to the manager session (`podman exec … tmux attach -t lever` in the jail, from the
   host). On detach, the manager keeps **running**; the next `lever up` or
   `lever attach` re-attaches to the same conversation.

Three lifecycle verbs, at increasing cost:

- **detach** (`Ctrl-b d`) — leave the TTY. The manager keeps running (lever suspends nothing on
  detach); the jail machine keeps running.
- **`lever stop`** — suspend the manager and every running worker and spawned agent, and stop
  every running command run (through podman; best-effort), stop the host broker, power the jail machine off. Disk and session are preserved; `lever up` powers back on and resumes the same
  conversation.
- **`lever destroy`** — delete the jail machine, with every agent home, and remove the agent
  records (`.lever-state/runtime/agents.json`) and the manager's instructions file; `lever up` fully
  re-provisions. (`lever down` is a deprecated alias.)

## 6. Agent image & runtime provisioning

The **core ships a generic, minimal base image** carrying only the coding-agent harness;
it is deliberately language-agnostic. An **instance extends it** (or bakes its own) for whatever
its workers need. Two patterns, both instance choices:

- **Per-worker on demand:** agents install language runtimes inside their containers as needed (a
  Ruby version manager, Node, Python). Keeps the image small; pays a cold-start.
- **Baked:** the instance builds an image with its common runtimes pre-installed. Faster start; less
  generic. (A baked toolchain is an *instance* artifact, not part of the core.)

**Images are tagged by architecture.** Agent images carry an arch tag
(`lever.local/lever-claude:arm64` / `:amd64`), never a shared `:latest`, so a host that cross-builds
both — an arm64 laptop producing an amd64 server image — never clobbers one arch with the other. A
**tagless** `manager.image` in the config auto-resolves to the jail's arch at apply time (the jail's
arch equals its host's), so **one config is portable** across an arm64 laptop and an amd64 server; an
explicitly-tagged or digest-pinned ref is honored verbatim as an escape hatch. `make lever-image
LEVER_IMAGE_ARCH=<arch>` builds on Lever's base image (`image/lever-agent`) for that arch and tags
the output to match.

**One image serves every agent.** Every agent, the manager included, starts with
`--entrypoint /usr/local/bin/lever-agent` and the argument `init`, so it does not depend on the
image's entrypoint or command, and an instance image that extends Lever's needs no change. Lever runs the image the
apply loaded, with `--pull=never`. A [command run](/operations/#command-runs) is the exception: it
runs its template's `command` under podman's init (`--init`, the guest's catatonit) with the
entrypoint cleared, and no `lever-agent` at all.

**Filesystem performance note:** compute nesting is near-native, but files served from the host via
the project-tree mount cross the VM's shared-folder mount (virtiofs on OrbStack and on Lima's
`vz`), which is slow for metadata-heavy operations (large
dependency installs). A worker that runs its *own* Docker compounds overlay filesystems; prefer
sibling containers (sharing the jail's rootless podman) over a nested daemon. See
[security-model.md §2.3](/security-model/jail/) for the rootless requirement.

## 7. Agent identity & the cert path

Every call an agent makes to the capability broker is mTLS, authenticated by a short-lived (24h)
per-agent certificate whose CN every capability token is bound to. Enrolment, the renewal
sidecars, the per-handshake re-read invariant, and the two long-lived in-container clients (the
agent gateway and the capability server) are described in
[Agent identity & certificates](/agent-identity/).
