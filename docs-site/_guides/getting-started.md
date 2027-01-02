---
title: Getting started
nav_order: 2
---
# Getting started

This walks you from nothing to a running instance: a **manager** agent that dispatches work to a
**worker** (an agent that sees only its own subdirectory), both inside a jail. It uses the bundled
[`examples/hello-worker`](https://github.com/stevegeek/lever/tree/main/examples/hello-worker).

1. Check [what you need](#prerequisites).
2. [Install `lever` and build the agent image](/getting-started/install/).
3. Do the [first run](/getting-started/first-run/): configure, start, watch the worker, stop.
4. Then [give your agents tools](/getting-started/mcp-tools/).

## What you'll end up with

```
your machine
├── lever's broker               ← holds your Claude token
└── "lever-hello-worker"         ← the jail: an OrbStack machine or a Lima VM
    └── rootless podman
        ├── manager container    ← edits your tree in place, dispatches workers
        └── worker container     ← runs the dispatched task
```

Your project tree is bind-mounted **in place**, so agents edit the real files. See the
[security model](/security-model/) for what the jail does and does not protect.

## Prerequisites

- **A host** with at least 2 cores, 8 GB of RAM and 30 GB of free SSD space
  ([requirements & sizing](/getting-started/requirements/)).
- **A jail backend**, one of (see [backends](/reference/backends/)):
  - [OrbStack](https://orbstack.dev), running, on an Apple Silicon Mac (`backend: orbstack`);
  - [Lima](https://lima-vm.io) 2.0.0 or later, on macOS or on Linux with QEMU and KVM
    (`backend: lima`).
- **Docker**, to build the agent image. OrbStack provides it. A host that only *runs* an instance
  needs none: see [deploying an image as an archive](/operations/#deploying-an-image-as-an-archive).
- **Go 1.26.9+**, to build the agent image's binaries and, if you like, `lever` itself. Go 1.21 or
  later downloads that version by itself, unless `GOTOOLCHAIN=local`.
- **A model credential.** The walkthrough uses a Claude subscription's token, which the
  `claude setup-token` command of [Claude Code](https://code.claude.com) prints. An Anthropic Console
  key works too ([providing the Console key](/reference/config/#providing-the-console-key)). Either
  stays on the host.

## After the walkthrough

- The [configuration reference](/reference/config/): every key and its default.
- [`two-agents-comms`](https://github.com/stevegeek/lever/tree/main/examples/two-agents-comms) and
  [`multi-project`](https://github.com/stevegeek/lever/tree/main/examples/multi-project): more
  workers. [`assistant-demo`](https://github.com/stevegeek/lever/tree/main/examples/assistant-demo):
  brokered tools.
- [Remote access](/remote-access/): the web page, with rooms, live output and the agents' buttons.
- [Operations](/operations/): recipes for an instance in daily use.
