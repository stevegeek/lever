---
title: Introduction
nav_order: 1
---

# What Lever is

Lever runs LLM coding agents on your own machine, each in a rootless podman
container inside a jail, and relays every message through its own broker. It
is what it takes to run agents safely:

- a **jail** that contains the whole stack,
- a **capability broker** that keeps real credentials out of every container,
- a **chat server** that keeps every message as a post in a room: local to
  the host by default, or one central server that a hub runs for several
  instances, pinned by its card ([the chat system](/chat-server/)),
- a **web page**, opt-in with `remote.enabled`, that serves the rooms to you
  behind Tailscale or another authenticating front
  ([remote access](/remote-access/)),
- and a small **operator surface** (`lever.yaml`, `lever apply`, `lever up`).

## What you can do from the web page

- Talk in [rooms](/remote-access/#rooms-and-mentions) with people and agents;
  `@mentions` choose which agents get a message.
- Watch an agent's [live output](/remote-access/#the-live-output), or open a
  [terminal](/remote-access/#the-terminal) into it (on Lima).
- [Start, suspend, restart or stop](/remote-access/#the-buttons) an agent, or
  start it on a new conversation.
- [Make rooms](/remote-access/#rooms-made-on-the-page) and choose their
  members, contacts included when `remote.room_contacts` lets them in
  ([contacts in rooms](/contacts-in-rooms/)).
- [Start an agent](/remote-access/#starting-an-agent) from a template.

Agents use the same rooms with the `chat_rooms`, `chat_send` and
`chat_history` [tools](/tools/#levers-own-agent-tools). What this side does
and does not protect is in
[the chat server, rooms, and the web side](/security-model/chat-and-web/).

## The problem it solves

An autonomous agent that reads untrusted content (web pages, dependencies,
issue text, tool output) can be steered into running arbitrary code. The
moment that agent also holds your model API key and has open internet access,
a single prompt injection can exfiltrate the key and impersonate you.

A plain container orchestrator contains agents in containers, but not
*itself*: it runs on your host, and it usually injects credentials into the
container in cleartext. Lever closes that gap.

## What Lever adds over a plain container orchestrator

| | A plain orchestrator | With Lever |
|---|---|---|
| **Containment** | runs on your host | the whole stack runs in an isolated VM (OrbStack isolated machine, or a Lima VM on Linux/non-OrbStack macOS); agents run in rootless podman |
| **Network egress** | open by default | LAN and non-allowlisted host ports dropped; public internet open by default, or `egress: closed` to seal the jail, one worker or one template's agents to the broker alone |
| **Model credential** | injected into every container in cleartext | held host-side, the broker injects it, agents never see it (api-key, the default). The `subscription` opt-in hands the agent the OAuth token instead |
| **Tool access** | a coarse, shared token | per-agent, capability-gated MCP calls with pinned constraints |
| **Operator→agent instructions** | unauthenticated — any text claiming to be "the operator" | SSH-signed, host-verified [operator directives](/operator-directives/), delivered to agents as pointers, never raw content |

Orchestration itself (starting and attaching agents, the directory-project
model, messaging) is Lever's own: one agent runtime on rootless podman, and the
capability broker for every message.

## Where to go next

- **[Getting started](/getting-started/)**, install, configure, and run your
  first jailed agent.
- **[Security model](/security-model/)**, the threat model and exactly what the
  jail and broker do (and don't) guarantee.
- **[Configuration reference](/reference/config/)**, every `lever.yaml` field.
- **[Upgrading from 1.x](/upgrade-from-1x/)**, moving a 1.x install to 2.0.
