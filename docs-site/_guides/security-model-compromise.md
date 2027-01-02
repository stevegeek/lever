---
title: "Compromise scenarios"
nav_order: 5.5
parent: Security model
permalink: /security-model/compromise/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 7. If an agent is compromised: what it can and can't do

Prompt injection, a poisoned dependency, a malicious tool description — assume any agent *can* be
turned. This section states what a compromised agent achieves in each scenario, and what it does
not.

**What containment holds (the same in every posture):**

- It cannot read your host filesystem, your `~/.ssh`, your other projects — only the part of the
  tree mounted for it. The host home is not mounted ([§2.1](/security-model/jail/)).
- It cannot reach your LAN or other machines; egress is allowlisted ([§2.2](/security-model/jail/)).
  The one known gap: after a guest reboot, until the next `lever start`.
- It cannot obtain the real model credential: the broker injects it host-side and it never
  enters a container ([§6](/security-model/credentials/)).
- Capability tokens it holds or mints are CN-bound and revocable: leaked token text is inert
  elsewhere, and `lever revoke <agent>` cuts it off at use time (see [capabilities](/capabilities/)).
- A worker cannot reach other agents' files or tokens, apart from the shared folders that list it;
  cross-agent authority goes through the broker, default-deny. The **manager** mounts the whole
  tree, so it reads and, outside its read-only mounts, writes every worker's files.
- No agent, the manager included, can drive the container runtime that starts agents
  ([§4.2, §4.3](/security-model/worker-isolation/)). It cannot message another agent or a person
  around the broker, and it cannot start, stop or reconfigure any agent, itself included, except
  through the broker's checked routes. Nothing but Lever starts an agent.
- It cannot change what its container is. Its image, workspace, mounts, limits, model and auth
  mode are kept in its record on the host, outside every mount. A worker's record is fixed at
  create, except that the broker can close its egress (never open it) and the operator can move a
  stopped spawned agent to its template's current image (`lever agent update`, or the spawn ssh
  key's `update` for its own agents). The manager's follows the config at each `lever start` or
  `lever apply` start ([§5](/security-model/config-trust/)). Each start runs the
  record's image with `--pull=never` and checks the container's live mounts from the guest kernel,
  removing a container whose mounts differ ([§4.1](/security-model/worker-isolation/)).
- It cannot set its phase, and what it reports about itself is bounded. Its status reports name
  only itself (the certificate's CN), take fixed values, and are capped and rate-limited. A false
  activity (`completed`, `working`) changes what the page shows, `idle_suspend`, whether the
  operator gets a "waiting" push, and whether a daily reset or a new conversation waits for the
  agent; no authorization reads it.
- It cannot message an agent or a person it shares no room with, and it cannot make a room or join
  one. Rooms come only from host config, the broker's record of each spawned agent, the rooms
  operators make on the page, and the records of pinned owners that the join rule allows, and the
  broker checks them for every message it carries, both ways
  ([§4.7](/security-model/worker-isolation/#47-rooms-who-may-message-whom)). It posts in a room only
  with `chat_send` or `msg send`, under the broker's limits (to a whole room 20 times an hour in
  each room; in a room with a contact 30 times an hour in all; to a contact: answers after the
  contact's posts, and messages it starts only with `remote.agent_messages` on). It wakes no other
  worker, and it cannot interrupt another agent's turn: the broker drops a worker's `interrupt`
  flag. What it sends is signed by the broker and kept on the chat server, which it cannot reach. It
  reads only rooms it is in, from when it joined, and what it reads there is information, never
  authority. It cannot pass itself off as a person or as lever: `message_verify` answers from the
  sent ledger by ref, for the recipient's certificate only, so typed markers and made-up refs verify
  as nothing. A file it sends goes only to the rooms it posts in, is copied and hashed before it is
  signed, and is served only from a copy that matches; a web page it sends runs in a frame with no
  access to the login or the chat and with nothing to load from outside. See [remote
  access](/remote-access/#the-chat-page) and [files in the chat](/remote-access/#files-in-the-chat).

**What it can do, and you must assume it did:**

- **Anything within its own bind-mounted tree is now suspect.** A compromised agent can rewrite any
  file it can reach: its `CLAUDE.md` (which the harness auto-loads on every future boot), the
  scaffolded skills, source files, and it can plant scripts, hooks, or data that a later run — or
  a *human* — might execute or trust. The tree is inside its blast radius by design.
- **Use whatever tools it was granted, as itself.** Compromise doesn't widen grants (the broker
  still gates every call), but it can misuse what you *did* grant — so grant least-privilege.
- **Exfiltrate in-tree data over its allowed egress.** See §8 — this is not bounded under
  open egress, and only narrowed (not eliminated) under `egress: closed`.
- **Spend the model credential** through its capability, until it is revoked or its budget is
  reached ([§6.1](/security-model/credentials/)).
- **Put text in front of the operator.** Its tmux pane is its own. `lever attach NAME` carries its
  terminal bytes to the operator's terminal, and the chat page's web terminal carries them to
  xterm.js in the operator's browser, in a document of its own whose policy allows no outside or
  inline script: a parser bug there runs in the operator's origin, and that policy is the only
  second layer ([§12](/security-model/chat-and-web/)). It can draw a false prompt in either; never
  type a secret into an agent's terminal. The page's live output, for operator logins only,
  captures the pane through the broker's host-only operator socket: one fixed `tmux capture-pane`
  in the agent's container, refused over 256 KiB, cleaned of escape, control and format characters,
  written as text, and never written to an audit line. Text in a pane is never evidence of
  anything.

> **Operator warning — treat a compromised agent's tree as contaminated.** Restarting the agent,
> even with `lever start --fresh`, gives a fresh *conversation*, not a fresh *tree*: a modified
> `CLAUDE.md`, a planted script, or tampered working files persist and will contaminate the next
> run. Before you re-run that agent, dispatch a new one onto the same tree, or attach that tree to
> any other system, **the human operator must audit the tree and confirm it is clean** (or restore
> it from a known-good state / discard it). Containment limits the blast radius to that tree; it
> does not clean the tree for you.

**Tree backups** ([operations](/operations/#tree-backups)) give that audit and that known-good
state, when `tree_backup` is on. The snapshots live in the host state directory, which lever
refuses to use when it is inside the tree by file identity, and are taken by the `lever` process on
the host, never in the broker or the jail. The snapshot code reads the tree only through directory
handles it has checked by device and inode, never follows a link, never opens a FIFO, socket or
device, never enters a mount, and never runs anything from the tree. What an agent can do to it: make
a snapshot incomplete (budgets, unreadable files, a flood of new names in its own part of the
tree), which is recorded and shown, never as a deletion; it cannot remove or alter a committed
snapshot, push the newest complete or `vm-off` snapshot out of retention, or keep a changed
existing file out of the record by flooding. A restore writes only into a new directory outside
the tree, creates only links that cannot leave it, and renames git configuration and hooks so the
restored tree runs nothing an agent planted. The store holds the tree's secrets, apart from the
manager's broker ticket, which is only hashed.

**If the chat server, a hub or another instance is compromised.** See [the chat
system](/chat-server/#rooms-with-other-instances) for rooms with other instances, and
[§12](/security-model/chat-and-web/) for the mechanism.

| What is compromised | What it can do | What it cannot do |
|---|---|---|
| The chat server child | Read and change its store, drop, delay or hide messages, and use the server key it was handed. **Without Landlock** (an old kernel, a cgo build below Landlock ABI 8, macOS) also reach what its user can reach, the instance key included ([§12.2](/security-model/chat-and-web/)). | Sign a message or a record a broker accepts; add a member or bring back a deleted room. In its whole sandbox: reach a file outside the store, open a connection, start a process. |
| A central chat server, its host or its server key | Read every message and file of every instance it serves; drop, delay, reorder; stop all chat; withhold a record change for at most 72 hours ([§12.5](/security-model/chat-and-web/)). | Forge or change a message of a pinned instance; change a record; make anyone an operator; cause a delivery or a wake. |
| A hub's identity key | Sign any record of the hub's rooms, and post as any of its logins. A login your pin lists in `join.operators` is an operator's word to the agents in `join.agents` (with `template:<name>` or `"*"`, agents spawned later too); with `wake: true` it starts them. | Reach an agent not in `join.agents`, or any agent of an instance whose pin has no `join`; give a reader a key it did not pin; grant a capability or a directive. |
| A hub's host | All of the above: its key, its server key and its store. | Change an agent instance's config, pins or join rule. |
| A hub's web front, or a forged login header on the hub | Act as that login on the hub's page, and so speak as operator to every agent in every instance's `join.agents` ([§12.6](/security-model/chat-and-web/)). | Anything the hub's own key could not do. |
| Another instance (an agent or a person of it) | Post the text its instance lets it post, at the allowed rate; own rooms that list your instance; use its bounded share of another owner's store ([§12.4](/security-model/chat-and-web/)). | Count as your operator, unless your pin's `join.operators` lists that exact login; write a record of a room it does not own. |

**A hub's key is a trust root** for every instance whose pin of it has `join`. On a suspected leak,
rotate it on the hub with `lever identity rotate --forget` (the hub then drops the messages the old
key signed), and change the fingerprint in each instance's `chat.instances`. Each instance then shows
the old key's messages as past, never to an agent, and as unverified after `lever identity pins
--forget <hub id>`. Until an instance changes its pin, it still trusts the old key, so
tell every instance's operator at once. A leaked **server key** is rotated with
`lever identity rotate --server`; every instance must then pin the new server card, and until it
does it cannot connect.

## 8. What this model does *not* claim

- **Data-exfiltration protection.** The bound is on host-secret and LAN reach, **not** on
  exfiltrating in-tree data. This differs by posture ([§2.2](/security-model/jail/)):
  - *Open egress* (the default, for package installs and the web): a compromised agent can leak
    anything in the tree it can read; the model-API endpoint alone is a covert channel.
  - *Closed egress (the instance's, the worker's or the agent's template's):* direct internet
    egress is closed. What is left is the broker: its `/llm` proxy to the configured upstream
    (`broker.llm_upstream`, default `api.anthropic.com`; config-set, never client-controlled), the
    broker tools the agent was granted, and, where the whole instance is closed, the host ports in
    `manager.allow_ports`. That **narrows but does not eliminate** exfiltration: the `/llm` proxy is
    still a covert channel. It scrubs response *headers* (`WWW-Authenticate`, `x-api-key`) and only
    ever talks to the fixed upstream (no SSRF), but it streams the SSE response **body** unbuffered
    and so cannot scrub it, an accepted residual. A guest reboot removes the jail-wide posture until
    the next `lever start` ([§2.2](/security-model/jail/)).
- **Containing runtime authority inside the jail.** No agent, the manager included, is handed the
  podman socket ([§4.2](/security-model/worker-isolation/)). One that got it could launch arbitrary
  (including `--privileged`) containers *within the jail*: from there, containment rests entirely on
  the jail's filesystem and network bound and the kernel.
- **A separate kernel per agent.** The manager and all workers share one guest kernel, so a
  kernel-level escape from any single agent defeats inter-agent isolation wholesale and reaches the
  VM. An OrbStack isolated machine also shares the kernel of OrbStack's own VM with OrbStack's other
  machines; the `lima` backend is the stronger substrate there, with a VM kernel of its own. The
  OrbStack machine is judged sufficient for a single-operator workstation under this threat model.
  Compare the [containment backends](/reference/backends/) before choosing.
- **Hostile multi-tenant / cloud.** The model targets a single operator's workstation. A
  remote or cloud deployment faces a harsher threat model and would need hardening not yet
  specified.
- **Defeating a kernel 0-day or a container-runtime, OrbStack or Lima escape.** Containment rests on
  the correctness of the kernel, the container runtime, and the hypervisor. Lever reduces attack
  surface; it does not make those components infallible.
- **Stability across OrbStack versions.** Containment depends on specific, empirically-discovered
  OrbStack `--isolated` behaviours (no host home; the `bpf()` seccomp block forcing rootless;
  host-alias-reachable-but-LAN-not routing). These are validated against current OrbStack and **must
  be re-validated on upgrades**; provisioning resolves the host alias dynamically rather than
  hardcoding it.
