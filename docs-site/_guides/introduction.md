---
title: Introduction
nav_order: 1
---

# What Lever is

Lever runs LLM coding agents on your own machine, each in a rootless podman
container inside a jail, and relays every message through its own broker. Its
parts are:

- a **jail** (a VM) that contains every agent,
- a **capability broker** on the host that keeps real credentials out of every
  container and gates every tool call,
- a **chat server** that keeps every message as a post in a room: local to
  the host by default, or one central server for several instances
  ([the chat system](/chat-server/)),
- a **web page**, opt-in with `remote.enabled`, that serves the rooms to you
  behind Tailscale or another authenticating front
  ([remote access](/remote-access/)),
- and a small **operator surface**: one config file, `lever.yaml`, and one
  command, `lever`.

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
issue text, tool output) can be steered into running arbitrary code. If that
agent also holds your model API key and has open internet access, a single
prompt injection can send out the key and impersonate you.

A plain container orchestrator contains its agents but not *itself*: it runs on
your host, and it usually injects credentials into the containers in cleartext.

| | A plain orchestrator | With Lever |
|---|---|---|
| **Containment** | runs on your host | the whole stack runs in a VM (an OrbStack isolated machine, or a Lima VM); agents run in rootless podman |
| **Network egress** | open by default | the LAN and every host port you did not allow are dropped; the public internet is open by default, or `egress: closed` leaves one worker or one template's agents only the broker, and the whole jail only the broker and `manager.allow_ports` |
| **Model credential** | injected into every container in cleartext | held on the host; the broker adds it to each model call and no agent sees it |
| **Tool access** | a coarse, shared token | per agent, each MCP call gated by a capability that can pin its arguments |
| **Operator's instructions to an agent** | unauthenticated: any text can claim to be "the operator" | SSH-signed, host-verified [operator directives](/operator-directives/), delivered as pointers, never raw content |

Open egress has a cost: an agent can send out whatever it can read. See
[what a compromised agent can do](/security-model/compromise/).

## Where to go next

- **[Getting started](/getting-started/)**: install, configure, and run your
  first jailed agent.
- **[Security model](/security-model/)**: the threat model and exactly what the
  jail and broker do (and don't) guarantee.
- **[Configuration reference](/reference/config/)**: every `lever.yaml` field.
