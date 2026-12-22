<p align="center">
  <img src="logo.png" alt="Lever" width="140">
</p>

# Lever

Homepage: **[lever.diaconou.com](https://lever.diaconou.com)**

**Containerised, jailed multi-agent orchestration.** A single *manager* agent drives a fleet of
*worker* agents, each in its own container, and the whole stack runs inside a **jail** so that a
compromised or prompt-injected agent cannot read host secrets or reach your local network.

Every agent is a rootless podman container that Lever starts itself; a host-side broker holds the
credentials, relays every message and gates every tool call. You talk to one tool, `lever`.

The threat model assumes the agent is hostile and lets the OS contain it: the bound is a single
directory subtree and an allowlist of network endpoints, enforced by the operating system, not by
the agent behaving. What that bound does and does not cover (e.g. data exfiltration over allowed
internet egress) is in the [security model](docs-site/_guides/security-model.md).

## The model

A **project is a directory.** You register a directory with Lever and every agent working on it
gets that directory bind-mounted in place; no clones, no sync. The **manager**'s workspace is the
whole tree; each **worker** is confined to its own subdirectory, isolated from the manager and from
its siblings. The manager dispatches work to workers, watches a typed event stream for progress and
questions, and is the agent a human mainly talks to; on the web page a person can also talk to
any agent it shares a room with.

```mermaid
graph TB
    Hu([Human])

    subgraph host["Host (macOS or Linux) — outside the jail"]
        CLI[lever CLI]
        BK["Capability broker<br/>holds real credentials<br/>capabilities · /llm · /worker/* · brokered tools (/mcp/&lt;name&gt;/)"]
        TOOLS[first-party tools<br/>host subprocesses]
        TREE[("project tree<br/>on host disk")]
    end

    subgraph jail["Jail — a Lima VM or an OrbStack isolated machine (the containment boundary)"]
        RT["rootless podman<br/>(Lever's agent runtime)"]
        FW{{egress allowlist<br/>in the jail's netns}}
        subgraph cons["Agent containers"]
            CO["Manager<br/>whole-tree workspace"]
            GA["Worker A → workers/a/"]
            GB["Worker B → workers/b/"]
        end
    end

    Hu <-->|converses with| CO
    CLI -->|"brings up · manager lifecycle"| RT
    CO -->|"dispatch · capabilities · LLM · tools<br/>(mTLS via the jail's host alias)"| FW
    GA -->|capabilities · LLM · tools| FW
    GB -->|capabilities · LLM · tools| FW
    FW -->|"allowlisted: broker + model API"| BK
    BK --- TOOLS
    BK -->|"/worker/start → podman"| RT
    RT --> CO
    RT --> GA
    RT --> GB
    TREE -.->|"bind-mount: whole tree"| CO
    TREE -.->|"bind-mount: workers/a only"| GA
    TREE -.->|"bind-mount: workers/b only"| GB
```

## The parts

- **The jail**: a Lima VM or an OrbStack isolated machine that holds rootless podman and every
  agent container.
- **The broker**: a host process outside the jail. It holds the credentials, gates every tool call
  and relays every message.
- **The chat server**: keeps every message as a post in a room, and every room as a record its owner
  signs. By default it is local, a child of the broker on the host (sandboxed on Linux), with nothing to set up.
  Several instances can instead share one central server, run by a hub (`lever hub serve` with
  `chat.serve`) and pinned in `chat.server` by its card and fingerprint, so a room can hold agents of
  more than one instance (`lever identity ...` shows and checks cards). See [the chat
  system](docs-site/_guides/chat-server.md).
- **The web page**: with `remote.enabled`, `lever remote serve` serves a chat page on the host,
  behind Tailscale or another authenticating HTTPS front. See [remote access](docs-site/_guides/remote-access.md).

From the web page an operator can:

- talk in [rooms](docs-site/_guides/remote-access.md#rooms-and-mentions) with people and agents,
  and choose who gets a message with `@mentions`;
- watch an agent's [live output](docs-site/_guides/remote-access.md#the-live-output) and open a
  [terminal](docs-site/_guides/remote-access.md#the-terminal) into it (the terminal runs on Lima);
- [start, suspend, restart, stop](docs-site/_guides/remote-access.md#the-buttons) an agent, or
  start it on a new conversation;
- [make rooms](docs-site/_guides/remote-access.md#rooms-made-on-the-page) and add or remove
  their members;
- [start an agent](docs-site/_guides/remote-access.md#starting-an-agent) from a template.

Agents post and read with the `chat_rooms`, `chat_send` and `chat_history`
[tools](docs-site/_guides/tools.md#levers-own-agent-tools). Contacts, chat-only logins, can be let
into rooms with `remote.room_contacts` ([contacts in rooms](docs-site/_guides/contacts-in-rooms.md)).
What this side does and does not protect is in
[the chat server, rooms, and the web side](docs-site/_guides/security-model-chat-and-web.md).

## How it stays contained

The runtime and every agent run inside **one jail**: a [Lima](https://lima-vm.io) VM (macOS or
Linux) or an [OrbStack](https://orbstack.dev) *isolated machine* (macOS), chosen with `backend:` in
`lever.yaml`. Either way the jail shares none of the host's files and has its own network namespace. The
`lever` binary and the **capability broker** (which holds the real credentials) run on the host;
the container runtime and all agents run inside the jail as rootless containers. The jail mounts
only the project tree you choose and cannot route to the LAN; only an explicit allowlist of host
ports and the model API is reachable. Containment is enforced from outside the agents.

The jail is a contract, not one product: Lima and OrbStack both implement it. See [containment backends](docs-site/_reference/backends.md) and the
[security model](docs-site/_guides/security-model.md).

## Core + instance

`lever.diaconou.com` ships the **generic core**: the orchestration engine, the manager role, jail
provisioning, the project model, and these docs. Your own setup is an **instance** built on top
(knowledge base, tools, workers, the manager's prompt/skills), consuming the `lever` binary as a
dependency. See [core vs instance](docs-site/_guides/core-vs-instance.md).

## Build & run

```bash
brew install stevegeek/tap/lever  # release binaries: lever + the lever-tool-* host tools (macOS)
# — or:
go install github.com/stevegeek/lever/cmd/lever@latest   # host `lever` onto your GOBIN/PATH
# — or from a clone (requires Go 1.26.9+):
make install              # build host `lever` + the host tools lever-tool-github, lever-tool-whisper, lever-tool-tts → ~/.local/bin (must be on PATH)
make lever-image          # build the agent image lever.local/lever-claude:<arch>

cd path/to/my-instance && lever up        # bring up jail + broker + manager, attach the manager TTY
lever up path/to/my-instance/lever.yaml   # or pass an explicit config path
lever apply                               # headless; --dry-run prints the plan only
```

Runnable examples: [hello-worker](examples/hello-worker), [assistant-demo](examples/assistant-demo),
[multi-project](examples/multi-project), [two-agents-comms](examples/two-agents-comms).

Build details for the agent image (the base image, arch tags, extending the image for an
instance) are in [install & build the image](docs-site/_guides/getting-started-install.md).
Repository layout, binaries, and test targets are in [CONTRIBUTING.md](CONTRIBUTING.md).

An **instance** is one `lever.yaml` at the instance **root** describing the manager and its workers.
The root is not mounted; only the `tree:` subdirectory is bind-mounted into the jail. Commands with
no config argument read `./lever.yaml` from the current directory; there is no walk-up discovery.
See [config reference](docs-site/_reference/config.md) for every key.

## Commands

The everyday surface: `lever up` (bring up and attach), `lever apply` (headless), `lever attach`,
`lever msg send`, `lever reload` (apply config changes to a running instance), `lever stop`,
`lever destroy`, `lever init` (scaffold operator skills), `lever doctor`, `lever remote status`
(the web page), `lever identity show` (the instance's identity card). Inside the manager
container, `lever-manager agent|msg|watch` dispatches and steers workers through the broker. Every
command and flag is in the [CLI reference](docs-site/_reference/cli.md).

## Upgrading from 1.x

Lever 2.0 refuses to bring up a 1.x install. The separate `lever-upgrade-1x` tool carries it over;
see [upgrading from 1.x](docs-site/_guides/upgrade-from-1x.md).

## Requirements

- A jail backend: [Lima](https://lima-vm.io) ≥ 2.0.0 (macOS or Linux), or
  [OrbStack](https://orbstack.dev) (macOS on Apple Silicon). See
  [containment backends](docs-site/_reference/backends.md).
- Docker, to build the agent image locally.
- An LLM coding-agent harness (the agent image bakes Claude Code).

## Documentation

- [Getting started](docs-site/_guides/getting-started.md), build and run a working instance from scratch.
- [Config reference](docs-site/_reference/config.md), every `lever.yaml` key, defaults, and conventions.
- [CLI reference](docs-site/_reference/cli.md), every host and in-jail command.
- [Architecture](docs-site/_guides/architecture.md), topology, components, the dispatch/notification loop, the project model.
- [Security model](docs-site/_guides/security-model.md), threat model, the jail, what containment does and does not buy, validation evidence.
- [Containment backends](docs-site/_reference/backends.md), the jail contract and what OrbStack and Lima each guarantee.
- [Capabilities](docs-site/_guides/capabilities.md), how agents get authority.
- [Tools](docs-site/_guides/tools.md), the first-party broker tools (github, whisper and tts) and lever's own agent tools.
- [Agent identity](docs-site/_guides/agent-identity.md), certificates, enrolment, renewal.
- [Core vs instance](docs-site/_guides/core-vs-instance.md), the boundary between the framework and your setup.
- [Conventions](docs-site/_guides/conventions.md), recommended (not enforced) tree patterns.
- [Operations](docs-site/_guides/operations.md), recipes for running an instance day to day.
- [Remote access](docs-site/_guides/remote-access.md), the web page: rooms, live output, the terminal and the buttons.
- [The chat system](docs-site/_guides/chat-server.md): rooms and their records, local or central, and the instance's identity.
- [A hub](docs-site/_guides/hub.md): the central chat server and a chat page with no jail.
- [Contacts in rooms](docs-site/_guides/contacts-in-rooms.md), letting chat-only logins into rooms.
- [Operator directives](docs-site/_guides/operator-directives.md), authenticated directives to running agents.
- [Upgrading from 1.x](docs-site/_guides/upgrade-from-1x.md), moving a 1.x install to 2.0 with `lever-upgrade-1x`.

## Licence

[MIT](LICENSE) © Stephen Ierodiaconou.
