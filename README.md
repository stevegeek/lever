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

The threat model assumes the agent is hostile. The operating system, not the agent's good
behaviour, bounds it to one directory subtree and to the host ports you allow. The public internet is
open by default, so an agent can still send out what it can read; `egress: closed` leaves it only the
broker. The [security model](docs-site/_guides/security-model.md) says what is and is not covered.

## The model

A **project is a directory**, bind-mounted in place: no clones, no sync. The **manager**'s workspace
is the whole tree; each **worker** sees only its own subdirectory. The manager dispatches work to
workers, watches their events for progress and questions, and is the agent you mainly talk to; on
the web page you can also talk to any agent you share a room with.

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
    FW -->|"allowlisted host ports only"| BK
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

- **The jail**: a [Lima](https://lima-vm.io) VM (macOS or Linux) or an [OrbStack](https://orbstack.dev)
  isolated machine (macOS), chosen with `backend:`. It holds rootless podman and every agent
  container, sees only the project tree of the host's files, and cannot reach the LAN. See
  [containment backends](docs-site/_reference/backends.md).
- **The broker**: a host process outside the jail. It holds the credentials, gates every tool call
  and relays every message.
- **The chat server**: keeps every message as a post in a room. By default it is a child of the
  broker on the host, with nothing to set up; several instances can share one central server, run by
  a [hub](docs-site/_guides/hub.md), so that a room can hold agents of more than one. See
  [the chat system](docs-site/_guides/chat-server.md).
- **The web page**, with `remote.enabled`: a chat page served from the host, behind Tailscale or
  another authenticating HTTPS front. You talk in rooms with people and agents, watch live output,
  open a terminal (on Lima), and start and stop agents. See
  [remote access](docs-site/_guides/remote-access.md).

## Core and instance

This repository is the generic **core**. Your own setup is an **instance**: a directory with one
`lever.yaml` at its root, describing the manager and its workers, and your knowledge base, tools and
prompts. Only its `tree:` subdirectory is mounted into the jail. See
[core vs instance](docs-site/_guides/core-vs-instance.md) and the
[config reference](docs-site/_reference/config.md).

## Build & run

You need a jail backend (Lima 2.0.0 or later, or OrbStack on an Apple Silicon Mac), and Docker and
Go 1.26.9+ to build the agent image.

```bash
git clone https://github.com/stevegeek/lever && cd lever
make install        # lever and the lever-tool-* host tools → ~/.local/bin (must be on PATH)
make lever-image    # the agent image, lever.local/lever-claude:<arch>

cp -r examples/hello-worker ~/hello-worker && cd ~/hello-worker
# put a Claude token in ~/.config/lever/oauth-token; on Linux set `backend: lima`
lever init          # scaffold the agents' skills
lever start         # bring up the jail, broker and manager, and attach to the manager
```

[Getting started](docs-site/_guides/getting-started.md) has each step in full, with the other ways to
install (Homebrew, release archives). Commands read `./lever.yaml` in the current directory unless
you name a config.

More examples: [assistant-demo](examples/assistant-demo) (two brokered tools),
[multi-project](examples/multi-project), [two-agents-comms](examples/two-agents-comms) and
[lever-dev](examples/lever-dev) (Lever developed inside Lever). To work on Lever itself, see
[CONTRIBUTING.md](CONTRIBUTING.md).

## Commands

| Command | What it does |
|---|---|
| `lever start` | Bring everything up and attach to the manager |
| `lever apply` | The same without attaching; `--dry-run` prints the plan only |
| `lever reload` | Apply config changes to a running instance |
| `lever attach [NAME]` | Attach to the manager or a worker |
| `lever msg send "…" --to NAME` | Send an agent a note |
| `lever stop` | Suspend the agents and power the jail off |
| `lever destroy` | Delete the jail; your tree stays |
| `lever init` | Scaffold or refresh the agents' skills |
| `lever doctor` | Check everything, with a fix for each failure |

Inside the manager's container, `lever-manager agent|msg|watch` dispatches and steers workers. Every
command and flag is in the [CLI reference](docs-site/_reference/cli.md).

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

## Licence

[MIT](LICENSE) © Stephen Ierodiaconou.
