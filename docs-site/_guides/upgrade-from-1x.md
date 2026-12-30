---
title: "Upgrading from 1.x"
nav_order: 9.5
permalink: /upgrade-from-1x/
---
# Upgrading from 1.x

Lever 2.0 holds no upgrade code. `lever up` and `lever apply` on a 1.x install
stop with:

```text
this is a Lever 1.x install: upgrade it with lever-upgrade-1x (see the upgrade guide)
```

A separate tool, `lever-upgrade-1x`, carries the install over. It is built
with `make lever-upgrade-1x`, or comes in the 2.0 release archive
(`lever_VERSION_OS_ARCH.tar.gz`); `make install` and Homebrew do not install it.
Run every command from the instance root, the directory of `lever.yaml` (or
pass `--config PATH`).

## Before you start

- Run the latest 1.x release first. An install from before the hub identity
  record (`hub-identity.json`) is refused by export.
- `lever.yaml` must load under 2.0, apart from the `scion:` block and
  `remote.landing`: `lever-upgrade-1x` ignores those two. Leave them in place
  until the import is done, since 1.x needs `landing: chat` while `remote.push`
  is on. Remove any other key 2.0 no longer reads.
- If `lever.yaml` sets `manager.credential_file` (or any `llm_auth`), change it before the export: 1.x
  reads the new form too. Write that same path as `broker.oauth_token_file`, `chmod 600` the
  file, and delete `credential_file` and every `llm_auth`. With 2.0 the token stays on the host and no
  agent holds it ([the model credential](/security-model/credentials/)).
- If `lever.yaml` sets `chat.server` (a central chat server), remove it for
  the upgrade and set it again afterwards. The chat history is imported into
  the instance's local store only.
- The upgrade needs the VM: `lever-upgrade-1x export` leaves it running.

## The flow

1. **Export, with 1.x installed and up.**

   ```sh
   lever-upgrade-1x export
   ```

   It reads the hub once: the agent records of the instance's hub project and
   each login's DMs with the manager and the config workers. Then it stops
   the 1.x instance with `lever stop --keep-vm` (pass `--lever PATH` if the
   1.x `lever` is not first on `PATH`). The agents are suspended, the hub and
   the host daemons stop, and the VM keeps running. Last, it saves each
   agent's conversation, a copy of the hub database and a copy of the 1.x
   hub files of the state directory. The hub's API serves only an agent's
   current chat, and 1.x started a new one at each `lever up --fresh`, so
   export adds the earlier ones from the copy of the hub database. All of it
   goes into `.lever-state/upgrade/1x-bundle/` (mode 0700, files 0600). Its
   `manifest.json` records the format, the instance id, the time and the
   sha256 of every file.

2. **Install Lever 2.0** (`make install`, or the release binary).

3. **Import.**

   ```sh
   lever-upgrade-1x import
   ```

   It checks the bundle against its manifest and this instance. Then:

   - **The agents.** The manager, the config workers and the registered
     spawned agents move from scion's home paths to 2.0's. Each agent's
     conversation from the bundle is saved as a backup first (reason
     `upgrade-1x`, listed by `lever conversation list` for the manager). Each
     agent gets the record its create would build. An agent the hub had
     stopped, or one with no home, starts fresh; every other continues its
     conversation. Every record is held, so no agent can start, until the
     last step. A hub record 2.0 does not know is named and not moved: its
     home goes with `~/.scion`, and its conversation is in the bundle. So
     import **keeps** the manager, the workers in `lever.yaml`, the templates'
     spawned agents the registry holds and their conversations, and **leaves
     out** every other hub record's home and its web chat.
   - **The homes' paths.** 1.x's agent user was `scion`, its home
     `/home/scion`; 2.0's is `lever`, home `/home/lever` (the same uid and
     gid, 1000). In each moved home, import removes scion's hooks, managed
     instruction blocks and skills, and rewrites the absolute `/home/scion`
     paths to `/home/lever` in the files Claude Code and lever read:
     `~/.claude.json`, `~/.claude/settings.json`,
     `~/.claude/settings.local.json`, `~/.claude/CLAUDE.md`, the plugin
     records in `~/.claude/plugins/` and the session records in
     `~/.claude/sessions/`. The transcripts are history and stay as they
     are. A path anywhere else (your own scripts in the home, the tree's
     files) is yours to change.
   - **The chat history** is written into the local chat store, each row
     signed by the instance's identity and marked imported. An imported row
     shows on the chat page, never reaches an agent and never counts as
     unread, until step 5 makes it an ordinary message. Each room keeps its newest 2,000 rows.
     **What it leaves out:** only the web chat with the manager and with the
     config workers is exported. The web chat with a spawned agent (and with
     any other hub record) is not: `export` prints a `chat:` line naming those
     agents, and it stays only in the hub database copy in the bundle
     (`hub.db`), which `import` does not read.
   - **The VM.** The tool checks the hub database copy on the host against the
     VM's file. If the hub changed the file after export, the tool copies it
     again. Then it stops scion's server and removes scion's containers,
     `~/.scion` (with the hub database), `/usr/local/bin/scion` and
     `/usr/local/share/scion`.
   - **Last,** the holds are released, the 1.x hub files are removed from the
     state directory (`controller.pat`, `remote.pat`, `hub-identity.json`,
     `hub-auth.key` and their records), and the bundle is marked imported.

4. **Delete the `scion:` block and `remote.landing` from `lever.yaml`** (2.0
   refuses both), then **run `lever up`.**

5. **Convert the chat history**, once, before you upgrade past 2.0.0-beta.1:

   ```sh
   lever stop
   lever-upgrade-1x convert-chat
   lever up
   ```

   Later versions show no imported rows. This writes each one as an ordinary
   message of the instance, with the same sender, time and text, and signs it
   again. An instance that was upgraded with an earlier 2.0 needs it too.
   - It first copies each room it changes to
     `.lever-state/upgrade/chat-before-convert-*`. Delete that directory once
     the history looks right: it holds chat text.
   - The rows lose their *imported from the old chat* mark, and the agent of
     the room can now read them with `chat_history`. A contact's rows stay
     under the contact rules.
   - If `lever identity rotate` ran after the import, the old key is gone and
     the rows cannot be signed again. The command then says so and changes
     nothing. After `rotate --forget` the rows were hidden already, and it
     leaves them.

Each step is done once. A run that stops anywhere is finished by running the
same command again. Steps out of order are refused:

- `import` with no bundle tells you to export first.
- `import` after an export that did not finish tells you to run export again.
- `import` with a bundle that does not match its manifest, or that came from
  another instance, changes nothing.
- `export` after the import has finished is refused.

`import --skip-chat` goes on without the chat history. The history then stays
only in the bundle's `chat.json` and in the hub database copy.

## Rolling back

Before import, nothing in the VM has changed: reinstall 1.x and run `lever
up`. Once import has started, the agents' homes have moved and there is no
rollback in place.

The bundle keeps what a manual recovery of the 1.x hub needs: the hub
database (`hub.db`, and `hub.db-wal` and `hub.db-shm` when they existed) and
the 1.x hub files of the state directory (`state.NAME`: the controller token,
the hub identity record, the assertion key and their companions), which
import removes from `.lever-state/`.

1. Reinstall Lever 1.x, then run `lever destroy` and `lever up` to get a new
   1.x VM.
2. Run `lever stop --keep-vm`. Copy the `hub.db` files from the bundle to
   `~/.scion/` in the VM, replacing the files there. Copy each `state.NAME`
   from the bundle to `.lever-state/NAME`, mode 0600.
3. Run `lever up`.

This brings back the hub's records and the chat history in it. The agents'
homes do not come back: their conversations are in the bundle
(`conv-NAME.tgz`) and in 2.0's backups. Keep the bundle until you no longer
need it. It holds the chat history, the hub's records and the 1.x tokens, so
delete it as you would delete any backup of them.

## What is not carried over

- The hub's own pages (projects, the graph, settings) and its users and
  roles. Lever 2.0 serves its own web pages.
- Chat history of a contact while `remote.agent_messages` is on, and of any
  agent other than the manager and the config workers.
- Agents 2.0 does not know (named by import): only their conversations are
  kept, in the bundle.
- Hub tokens and hub sessions: 2.0 has no hub.
- Logs and state that only the hub kept, apart from what is in the hub
  database copy.
