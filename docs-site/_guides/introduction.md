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
- and a small **operator surface** (`lever.yaml`, `lever apply`, `lever up`).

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
| **Network egress** | open by default | LAN and non-allowlisted host ports dropped; public internet open by default, or `egress: closed` to seal the jail to the broker alone |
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
