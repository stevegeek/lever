---
title: "Example: a personal AI assistant"
nav_order: 3
---

# Example: a personal AI assistant

A small personal assistant: a **manager** that dispatches two long-running workers, each trusted with a
different slice of your data and tools. The two tools (`lever-tool-notes` and `lever-tool-web`) are
illustrative: you would write them ([give agents MCP tools](/getting-started/mcp-tools/)), and until they
exist the config does not load. For an example you can run, see
[`assistant-demo`](https://github.com/stevegeek/lever/tree/main/examples/assistant-demo).

```
manager  ── dispatches ──▶  archivist   (reads & writes your notes)
                            researcher  (web search only, no notes)
```

- **`archivist`** is trusted: it may read and write the `notes` tool.
- **`researcher`** reads untrusted web content, a prime way in for prompt injection, so it gets
  **only** web search.
- The model key stays in the broker on the host, and `egress: closed` means that neither can reach
  anything but the broker.

## The config

```yaml
name: assistant
backend: orbstack
tree: workspace
egress: closed                            # seal the jail: agents reach only the broker (and manager.allow_ports)
manager:
  image: lever.local/lever-claude
  prompt_file: manager.md

broker:
  api_key_file: ~/.secrets/anthropic-key  # 0600; read host-side by the /llm proxy only
  tools:
    - name: notes
      command: [lever-tool-notes]         # the supervised subprocess the broker proxies to
      backend: 127.0.0.1:3201             # loopback address it listens on (injected as -backend)
      operations:
        - { name: read }
        - { name: write }
      allowed_values:
        folder: [journal, reference]      # a notes capability may only be pinned to these
    - name: web
      command: [lever-tool-web]
      backend: 127.0.0.1:3202
      operations:
        - { name: search }

workers:
  - name: archivist                       # trusted: read + write notes
    dir: workers/archivist
    obtain:
      - { tool: notes, op: read }
      - { tool: notes, op: write }
  - name: researcher                      # less trusted: web search only
    dir: workers/researcher
    obtain:
      - { tool: web, op: search }
```

The security work is done by the broker, which holds the credential, and by the **`obtain`** grants,
which say what each worker may ask for. Every field is in the
[configuration reference](/reference/config/).

## What happens at run time

Bring it up with `lever init` and `lever start`, and ask the manager to summarise the week's journal. It
dispatches a worker:

```sh
lever-manager agent start archivist \
  --task "Summarise this week's journal entries into reference/weekly.md"
```

The boundary is then enforced at three points:

1. **Identity.** At its start, `archivist` makes a key pair *inside its container* and enrols with the
   broker. From then on the broker knows it by its certificate.
2. **Mint.** To write a note, it asks the broker for a `notes/write` capability, pinned to
   `folder: reference`. The broker checks `archivist`'s grants and that `folder` may have that value, then
   mints a short-lived token **bound to `archivist`**.
3. **Call.** It calls the `notes` tool through the broker with the token. The broker checks the
   signature, that the caller is the agent the token is bound to, and that the call matches the pinned
   folder, then forwards it.

Now suppose `researcher` reads a malicious page that tells it to read your private notes:

- It has no `notes` grant, so the broker refuses to mint a capability (403).
- A token minted for `archivist` is refused when `researcher` presents it.
- It cannot reach the internet, your host or the LAN directly: the broker is its only way out.

The blast radius of a compromised `researcher` is web search, and what it can send out in a search
query.

## Delegation (optional)

The manager can hand a worker one narrow capability for one job. Grant it the right to:

```yaml
manager:
  delegate:
    - { tool: notes, op: read, to: [researcher] }
```

The manager can then have the broker mint a `notes/read` token **bound to `researcher`**, and narrow it,
for example to `folder: reference`. A delegated token can never be wider than this grant. It does let
the less trusted worker read what the token allows, so delegate with care.
