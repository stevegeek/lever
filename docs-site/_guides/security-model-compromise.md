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

- It cannot read your host filesystem, your `~/.ssh`, your other projects — only its own mounted
  tree. The host home is not mounted ([§2.1](/security-model/jail/)).
- It cannot reach your LAN or other machines; egress is allowlisted ([§2.2](/security-model/jail/)).
- It cannot obtain the real model key: in api-key mode the key is injected host-side and never
  enters the container ([§6](/security-model/credentials/)). (In subscription mode the projected OAuth token *is* exposed — see
  below.)
- Capability tokens it holds or mints are CN-bound and revocable: leaked token text is inert
  elsewhere, and `lever revoke <agent>` cuts it off at use time (see [capabilities](/capabilities/)).
- Other agents' trees and tokens are not reachable — cross-agent authority goes through the broker,
  default-deny.
- No agent, the manager included, can drive the container runtime that starts agents
  ([§4.2, §4.3](/security-model/worker-isolation/)). It cannot message another agent or a person
  around the broker, and it cannot start, stop or reconfigure any agent, itself included, except
  through the broker's checked routes. Nothing but Lever starts an agent.
- It cannot change what its container is. Its image, workspace, mounts, limits, model and auth
  mode are kept in its record on the host, outside every mount. A worker's record is fixed at
  create. The manager's follows the config at each `lever up` or `lever apply` start; the broker
  never writes it ([§5](/security-model/config-trust/)). Each start runs the
  record's image with `--pull=never` and checks the container's live mounts from the guest kernel,
  removing a container whose mounts differ ([§4.1](/security-model/worker-isolation/)).
- It cannot set its phase, and what it reports about itself is bounded. Its status reports name
  only itself (the certificate's CN), take fixed values, and are capped and rate-limited. A false
  activity (`completed`, `working`) changes display and `idle_suspend` for that agent only; no
  authorization reads it.
- It cannot message an agent or a person it shares no room with, and it cannot make a room or
  join one. Rooms come only from host config, the broker's record of each spawned agent, the
  rooms operators make on the page, and the records of pinned owners that the join rule allows, and
  the broker checks them for every message it carries, both ways
  ([§4.7](/security-model/worker-isolation/#47-rooms-who-may-message-whom)). It posts in a room
  only with `chat_send` or `msg send`, under the broker's limits (to a whole room 20 times an hour
  in each room; in a room with a contact 30 times an hour in all; to a contact: answers after the
  contact's posts, and messages it starts only with `remote.agent_messages` on). It wakes no other
  worker, and it cannot interrupt another agent's turn: the broker drops a worker's `interrupt`
  flag. What it sends is signed by the broker and kept on the chat server, which it cannot
  reach. It reads only rooms it is in, from when it joined, and what it reads there is
  information, never authority. It cannot pass
  itself off as a person or as lever: `message_verify` answers from the sent ledger by ref, for
  the recipient's certificate only, so typed markers and made-up refs verify as nothing. A file
  reaches a login only through `share_file`, to a login that may message that agent, and is
  downloaded only from a host-side copy that still matches its recorded sha256. See
  [remote access](/remote-access/#the-chat-page) and [files in the chat](/remote-access/#files-in-the-chat).

**What it can do, and you must assume it did:**

- **Anything within its own bind-mounted tree is now suspect.** A compromised agent can rewrite any
  file it can reach: its `CLAUDE.md` (which the harness auto-loads on every future boot), the
  scaffolded skills, source files, and it can plant scripts, hooks, or data that a later run — or
  a *human* — might execute or trust. The tree is inside its blast radius by design.
- **Use whatever tools it was granted, as itself.** Compromise doesn't widen grants (the broker
  still gates every call), but it can misuse what you *did* grant — so grant least-privilege, and
  in subscription mode treat the projected OAuth token as exposed.
- **Exfiltrate in-tree data over its allowed egress.** See §8 — this is not bounded in
  subscription mode, and only narrowed (not eliminated) in api-key mode.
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
> even with `lever up --fresh`, gives a fresh *conversation*, not a fresh *tree*: a modified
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

**If the chat server, a hub or another instance is compromised** (rooms with other instances; see
[the chat system](/chat-server/#rooms-with-other-instances) and [§12](/security-model/chat-and-web/)):

| What is compromised | What it can do | What it cannot do |
|---|---|---|
| The chat server child (a fault in it) | read and change its store: every message and record it keeps; drop, delay or hide messages; use the server key it was handed (on a hub the stable one, so what the central-server row lists). With its whole sandbox (Landlock and, on amd64 and arm64, the seccomp filter) nothing else: no file outside the store, no new socket, bind or connect, no new process | sign a message or a record a broker accepts (it never holds an instance key); add a member or bring back a deleted room. **Without Landlock** (an old kernel, a cgo build below Landlock ABI 8, macOS) a fault in it reaches what its user can reach, including the instance key, through the identity file or the parent |
| A central chat server (the hub that runs it, its host, or its server key) | read every message of every instance it serves and who posts and reads; drop, delay, reorder; stop all chat; withhold a record change from a reader for at most 72 hours; answer in the name of an instance a reader does not pin (unverified: marked on the page, never for an agent); lie about delivery states and unread counts | forge or change a message of a pinned instance; add a member or change a key in a record; serve two records at one revision; bring back a deleted room; make anyone an operator; cause a delivery or a wake |
| A hub's identity key | sign any record of the rooms the hub owns, and post as any of its logins: a post as a login an instance's pin lists in `join.operators` is that instance's operator's word to the agents in `join.agents` (with `template:<name>` or `"*"`, agents spawned later too), queued for a stopped agent in a `remote` room, and with `wake: true` it starts it | reach an agent not in `join.agents`, or any agent of an instance whose pin has no `join`; give a reader a key it did not pin; grant a capability or a directive |
| A hub's host | all of the above: the hub's key, its server key and its store | change an agent instance's config, pins or join rule |
| A hub's web front, or a forged login header on the hub | act as that login on the hub's page; any process that can send the login header to the hub's loopback proxy speaks as operator to every agent in every instance's `join.agents`; its messages are queued, appear in `chat_history`, and wake the agent where `wake` is on | anything the hub's own key could not do |
| Another instance (an agent or a person of it) | post the text its instance lets it post, at the allowed rate; to your agents it is information; own rooms that list your instance; hold at most 32 MiB in another owner's store | count as your operator, unless your config lists that exact login in its pin's `join.operators`; write a record of a room it does not own |

**A hub's key is a trust root** for every instance whose pin of it has `join`. On a suspected leak,
rotate it on the hub with `lever identity rotate --forget` (the hub then drops the messages the old
key signed), and change the fingerprint in each instance's `chat.instances`. Each instance then shows
the old key's messages as past, never to an agent, and as unverified after `lever identity pins
--forget <hub id>`. Until an instance changes its pin, it still trusts the old key, so tell every instance's operator at once. A leaked **server key** is
rotated with `lever identity rotate --server`; every instance must then pin the new server card, and
until it does it cannot connect.

## 8. What this model does *not* claim

- **Data-exfiltration protection.** The bound is on host-secret and LAN reach, **not** on
  exfiltrating in-tree data. This differs by posture ([§2.2](/security-model/jail/)):
  - *Subscription:* with open internet egress (allowed, for the model API and package installs), a
    compromised agent can leak anything in the tree, the model-API endpoint alone is a covert
    channel. Tightening this would require an egress proxy / data-loss controls not yet specified.
  - *api-key (closed egress, the instance's, the worker's or the agent's template's):* arbitrary internet egress is closed, so the only outbound path is the
    broker → the configured upstream (`broker.llm_upstream`, default `api.anthropic.com`; config-set, never client-controlled). That **narrows but does not eliminate** exfiltration: the
    `/llm` proxy is still a covert channel. The proxy scrubs response *headers*
    (`WWW-Authenticate`, `x-api-key`) and only ever talks to the fixed trusted upstream (no SSRF), but
    it streams the SSE response **body** unbuffered and so cannot scrub it, an accepted residual.
  - **Closed by failing closed:** the design anticipated a possible fallback where `/llm` would
    authorize on the token alone if Claude Code presented no client cert. The shipped code does the
    opposite, `ca.RequireAgent` runs first and returns 403 with no cert, so the `capability(llm)`
    token is always CN-bound; there is no non-bound path.
- **Containing runtime authority inside the jail.** The architecture depends on Lever's own
  runtime driving the container runtime for every agent, the manager included. Any agent that holds the rootless podman socket directly can launch
  arbitrary (including `--privileged`) containers *within the jail*. (No agent, manager included,
  is handed the podman socket: only `lever` and the broker on the host run `podman` in the jail,
  [§4.2](/security-model/worker-isolation/).) Containment of direct
  runtime-socket access rests entirely on the jail's filesystem/network bound and the kernel, not on
  denying runtime access.
- **A separate kernel.** An isolated machine shares the host VM's kernel, and the manager and all
  workers share that one kernel *with each other*. So a kernel-level escape from any single agent
  defeats inter-agent isolation wholesale and reaches the VM, not merely host-secret protection.
  For a hypervisor-hard boundary between the agent workload and the *host* kernel, the `lima`
  backend is the stronger substrate (its own VM kernel, not shared with the host); the manager and
  its workers still share *that* kernel with each other, the same inter-agent trade one level up.
  The OrbStack isolated machine is judged sufficient for a single-operator workstation under this
  threat model. This is an explicit, documented trade — see the
  [containment backends](/reference/backends/) matrix to compare before choosing.
- **Hostile multi-tenant / cloud.** The model targets a single operator's workstation. A
  remote/cloud deployment faces a harsher threat model and would need the inner layer ([§4](/security-model/worker-isolation/)), egress
  controls (above), and hardening not yet specified.
- **Defeating a kernel 0-day or a Docker/OrbStack escape.** Containment rests on the correctness of
  the kernel, the container runtime, and the hypervisor. Lever reduces attack surface; it does not
  make those components infallible.
- **Stability across OrbStack versions.** Containment depends on specific, empirically-discovered
  OrbStack `--isolated` behaviours (no host home; the `bpf()` seccomp block forcing rootless;
  host-alias-reachable-but-LAN-not routing). These are validated against current OrbStack and **must
  be re-validated on upgrades**; provisioning resolves the host alias dynamically rather than
  hardcoding it.
