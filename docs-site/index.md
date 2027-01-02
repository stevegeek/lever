---
layout: home
title: Lever
hero:
  name: Lever
  text: Autonomous AI agents in a sealed jail.
  image:
    src: /assets/logo.png
    alt: Lever
  tagline: >-
    Lever seals your agents inside a jail with no path to your secrets or your
    local network. A broker on the host then grants and gates what they get:
    which tools, and which operations.
  actions:
    - theme: brand
      text: Get started
      link: /getting-started/
    - theme: alt
      text: Why Lever
      link: /introduction/
features:
  - title: Containment, not trust
    details: >-
      The container runtime and every agent run inside one VM. Host secrets and
      the LAN are not reachable from it, and of the host's ports only those you
      allow. The broker stays outside the jail.
  - title: The key never lands in the container
    details: >-
      The broker holds the real model key and adds it to each call on the host.
      An agent carries only a token bound to its own identity, which you can
      revoke and nobody else can use.
  - title: Per-agent capability gating
    details: >-
      Each agent reaches MCP tools through a broker that enforces, per verified
      identity, which tools and operations it may use, with request constraints
      pinned at mint time.
---

Lever runs coding agents under containment. Each is a rootless podman container
inside one VM that sees only your project tree of the host's files. A
**capability broker** on the host, outside the jail, mediates the agents'
credentials, tool calls and messages. The public internet is open to agents by
default; `egress: closed` leaves them only the broker.

You talk mainly to a **manager** agent, which works in the whole project tree and
dispatches **workers**, each confined to one subdirectory and to its own tool
grants. A web page gives you rooms with all of them and with other people, each
agent's live output, a terminal, and buttons to start and stop agents; see
[what Lever is](/introduction/#what-you-can-do-from-the-web-page).

**Platforms:** macOS on Apple Silicon with [OrbStack](https://orbstack.dev), or
macOS and Linux with [Lima](https://lima-vm.io) 2.0.0 or later. Start with
[what you need](/getting-started/#prerequisites), then
[install](/getting-started/install/).
