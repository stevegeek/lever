---
title: Core vs instance
nav_order: 7
---
# Core vs instance

Lever separates the reusable framework from your own setup.

- The **core** is this project: the `lever` binary, the agent runtime, the jail, the broker, the chat
  server, a minimal agent image and the docs. It knows how to run agents and nothing about your subject
  matter.
- An **instance** is a private setup on top of it: a knowledge base, your tools, your workers, and the
  config that makes the manager *this* manager. It uses the `lever` binary and does not fork the core.

{% raw %}
```mermaid
graph TD
    subgraph core["CORE (Go, open source)"]
        ENG[agent runtime<br/>lifecycle, messages, events]
        MGR[manager role<br/>one per instance, whole-tree workspace]
        BR[capability broker and chat server]
        JAIL[jail provisioning<br/>VM + rootless podman + egress rules]
        IMG[minimal agent image]
        BIN[lever binary]
    end
    subgraph inst["INSTANCE, your setup (private)"]
        CFG[lever.yaml]
        KB[knowledge base / content]
        TOOLS[your own tools]
        WORKERS[your workers]
        MCFG[manager prompt, instructions and skills]
        EXTIMG[extended agent image]
    end
    inst -->|depends on| core
```
{% endraw %}

## What lives where

| Area | Core | Instance (yours) |
|---|---|---|
| Orchestration | lifecycle, messages, events | - |
| Manager | the *role*: one per instance, sees the whole tree, dispatches workers | its **prompt, instructions, skills and grants** |
| Agent image | a minimal image with Claude Code | an **extended image**, when your agents need more ([how](/getting-started/install/#extend-the-image)) |
| Jail | provisioning and the egress rules | the values: backend, size, `egress`, `allow_ports` |
| Events | `lever-manager watch` | the file it writes to (`--events-file`), and what reads it |
| Tools | generic broker tools (`lever-tool-github`, `lever-tool-whisper`, `lever-tool-tts`, and `lever-tool-db` as a reference) | your own: task tracking, content, domain logic |
| Tree layout | [conventions](/conventions/), not enforced | how you organise it |
| Knowledge base | none | all of it |

An instance tells the core about itself only through [`lever.yaml`](/reference/config/).

## Building an instance

1. Work through [getting started](/getting-started/) once.
2. Make a directory for the instance, and in it a tree (such as `workspace/`) with your content and a
   `workers/` directory. Keep the tree root itself out of git: lever refuses a tree that is a git
   repository. A worker's directory may hold repositories.
3. Write `lever.yaml` beside the tree: `name`, `backend`, `tree`, the model credential, `manager.image`,
   `manager.prompt_file` and `workers` ([full example](/reference/config/#full-example)).
4. Run `lever init`, then `lever start`.
5. Add your own tools as [broker tools](/getting-started/mcp-tools/).
