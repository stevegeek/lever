---
title: "Worker isolation"
nav_order: 5.2
parent: Security model
permalink: /security-model/worker-isolation/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 4. Within the jail: cross-worker isolation (defence in depth)

The jail ([§2](/security-model/jail/)-[§3](/security-model/)) protects host secrets and the LAN. *Within* the jail, every
agent of the instance ([architecture.md §2](/architecture/)), the manager included, is a podman
container Lever's own runtime starts in the same jail, with its record on the host.
Two structural properties bound what one agent can reach.

### 4.1 Defense by absence: a worker only ever mounts its own subdirectory

Each agent's container bind-mounts **only its own configured workspace path**. The manager's
container mounts the whole tree root; each worker's container mounts exactly the one subdirectory
declared for it in config, in place. Lever's runtime does not enumerate sibling agents to build deny/shadow mounts, so a sibling worker's subdirectory is simply **not a mount source** for a given worker's
container: it is unreadable at the kernel/VM boundary, not merely hidden by convention or file
permission (container UIDs are synced to the host UID, so file permissions alone give no
inter-agent isolation here).

Config validation also rejects two workers whose `dir`s overlap (the same subtree, or one an
ancestor of the other; `validateWorkerDirsDisjoint`, `internal/config/validate.go`), since the outer
worker would otherwise mount the inner one's whole workspace. A worker named `manager` is rejected separately: the
operator-directive channel resolves that literal name to the manager regardless of
`broker.manager_identity`, so such a worker could never be addressed.

How the subdir mount is delivered: Lever's runtime builds every mount of a worker itself. The
host refuses a `dir` that is not a clean relative path under the tree. Before each start a fixed
script in the guest resolves the tree and the worker's `dir` with `cd -P` and refuses a workspace
that does not resolve inside the tree; the resolved path is the mount source. A source or target
that is not absolute, or holds `,`, `:` or a control character, is refused before podman's argv is
built. A mount besides the workspace, the home and `/run/lever` must come from a directory strictly
below the tree (an allowlist: Lever's only such mounts are shared folders, which config keeps in
the tree), and never from the homes root or the run user's runtime directory. The start is
`podman create`, then `podman init`, which makes the container's namespaces and mounts and leaves
its first process waiting before it runs anything of the image, then the mount check, then
`podman start`. The check reads the container's mounts from the guest kernel's mount table, never
from inside the container: `/workspace`, `/home/lever`, `/run/lever` (read-only) and each shared
folder must be mount points from the planned source, and for a source in the tree, from exactly
that path on the tree's own mount, compared exactly (no case folding). Any difference, or a check
that cannot run, removes the container with `--force` before it starts, and fails the start; a
directory swapped for a link between the resolve and the create so never runs anything of the
agent's.

The container's entrypoint is `/usr/local/bin/lever-agent` by absolute path, and its init runs
tmux (`/usr/bin/tmux`) and Claude Code (`/usr/local/share/npm-global/bin/claude`) by absolute path
too, under a fixed `PATH` of root's directories only
(`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin`), whatever `PATH` the image sets.
No directory of the persisted home, the workspace or the agent-owned npm prefix is on it, so a
program the agent left in its home never stands in for one Lever starts. The image contract
(`image/contract/in-image.sh`) checks each path and that every directory on that `PATH` is root's
and not writable by the agent. The agent's own shells may still add its directories to their
`PATH`: that is its own code in its own container.

This guarantee also holds only on a **non-git tree root**: a git repository at the tree root keeps
every worker's *committed* content in one `.git` object store, and a mount of that store, or of a
worktree that points into it, would let a worker read its siblings' history. Config validation refuses a git
tree root at load time (`checkNonGitTree`, `internal/config/host.go`); it checks only the tree
itself, not ancestor directories. The guest-side resolution likewise stays within the tree
regardless of a stray ancestor `.git`. A worker's *own* subdirectory may still contain
its own git repository; that is unaffected.

The one opt-in exception is a **shared folder** (`shared_folders`, [§4.5](#45-opt-in-shared-folders)):
a tree directory the config names, mounted into the agents it lists and no others.

**The manager still sees everything, by design.** Because the manager's mount is the whole tree,
and Lever's runtime does not shadow child workspace dirs inside a broader mount, the manager's live view
legitimately includes every worker's in-place edits — the same "mount only your own workspace"
mechanism, viewed at the manager's wider scope. A compromised *manager* therefore still has
whole-tree reach ([§7](/security-model/compromise/)); this isolation guarantee is about one *worker* reaching another worker's
subdirectory, not about bounding the manager.

**A worker's enrolment ticket never enters the tree.** A single-use ticket is unspent between
staging and the worker's boot, and `/enrol` signs any CSR whose CN matches the ticket, so a
manager that could read it would enrol *as* that worker and gain its `obtain:` grants, its inbox
and any operator directive targeted at it. The broker therefore stages a worker's ticket in the **guest**, under the run user's `XDG_RUNTIME_DIR`
(`/run/user/<uid>/lever/tickets/<worker>/bootstrap.json`, 0700 directories, 0600 file, a tmpfs no
container mounts by default), and starts the worker's container with exactly that directory as a
read-only volume at `/run/lever`. The same directory holds the start file (`start.json`: whether
to continue the conversation, the task, the model and the instructions), which only the host
writes, before every start; `lever-agent init` refuses to start without it. The ticket is therefore visible to one container, the worker's
own; the manager's mount does not contain it and no route an agent can reach mints one
(only the host-side `/worker-ticket` on the loopback admin listener does, for the acceptance
harness). Every start and resume re-stages a fresh ticket, so the tmpfs being
emptied on a VM reboot costs nothing.

### 4.2 No agent drives the runtime

Cross-worker mount isolation would still be moot if a compromised agent could ask the container
runtime for an arbitrary mount, or start a new agent, itself. No agent can. Only `lever` and the
broker, both on the host, run `podman` in the jail. No agent holds the podman socket, a token for
any orchestration service, or a route that names a mount or a path: every start goes through the
broker's checked routes ([§5.4](/security-model/config-trust/)), and the runtime builds every mount
from the host record. Only the broker can put text into an agent's pane (one `podman exec` in the
jail), so every message an agent sends goes through the broker's policy. An agent reports its
state to the broker (*status from agents*, below).

**Status from agents.** Claude Code hooks in each worker (`lever-agent hook`, on session start,
prompt submit, stop, notification and after each tool call) and the agent's `report_status` tool
post to `POST /agent/status` on the broker's mTLS jail listener. The hook posts through the
agent's own gateway and does nothing when it runs outside the agent's tmux pane.

- The subject is the certificate's CN. A revoked or unknown CN gets 403 before the body is read;
  the body carries no name, so an agent reports only for itself.
- The body is at most 4 KiB and strictly decoded. It holds exactly one of `event` (`session_start`,
  `prompt`, `stop`, `notification`, `tool`) and `status` (`blocked`, `ask_user`, `task_completed`,
  `idle`); a message, at most 1024 bytes, rides only on a status. Anything else is 400 and changes
  nothing. No agent text reaches a phase or an activity.
- Each CN may make 60 reports a minute besides tool heartbeats, which do work at most once per
  5 seconds and are otherwise answered 204 and dropped. Over the limit is 429, with one audit line
  a minute.
- The manager's reports are answered 204 and stored nowhere.
- Only a `report_status` call that changes the activity is logged, to the broker's event log on
  the host (`.lever-state/runtime/events.jsonl`, 0600, rotated at 4 MiB with one old file kept).
  Its message is cut and sanitized on write and shown marked `worker-reported:` on read. The log is
  shared and rotates by size, so each agent may add at most 4 events a minute and 16 KiB of
  messages an hour: one agent cannot flush another's `COMPLETED` or `ERROR` out of it. A change
  over either cap is still stored as the agent's activity; only its event is not logged (one audit
  line a minute). A read parses only the lines of the record it reads.

Activity stays a hint, and an agent can lie about it. It drives display and `idle_suspend`, which
suspends only the agent that reported; no authorization reads it, and `max_runtime` and the caps do
not depend on it. An agent that reports `working` forever is never idle-suspended. Phase cannot be
reported at all: Lever computes it from the host record and `podman ps`.

The result: a fully compromised worker, or a compromised manager, cannot request an arbitrary
mount, list or attach to another agent, or start an agent outside the broker. Dispatch is further
gated by the config-declared subdirectory per [§5.4](/security-model/config-trust/).

### 4.3 Per-agent network namespace: a private loopback per agent

Mount and runtime isolation would still leave a network gap if all agents shared one network
namespace. Each agent runs an in-container **gateway proxy** on `127.0.0.1:8462`
([agent identity](/agent-identity/)) that holds that agent's mTLS client leaf and is itself
unauthenticated — it trusts whoever connects on its loopback. If agents shared the jail's network
namespace (`--network=host`), that loopback would be jail-wide: a compromised worker could `POST` to
the manager's `127.0.0.1:8462` and be authenticated to the broker **as the manager**, with no
credential — full cross-agent impersonation.

Lever closes this by giving every agent its **own** network namespace. Agents run under rootless
podman's **pasta** networking (lever does not pass `--network=host`; its own runtime passes no
`--network` at all for any agent, the manager included, and its drop-in sets
`default_rootless_network_cmd = "pasta"`, since podman 4.9, on a VM created on Ubuntu 24.04,
otherwise uses slirp4netns), so each container's `127.0.0.1` is private to that container; one agent cannot reach another's gateway proxy at all
(a second container's `curl` to a co-resident agent's `127.0.0.1:8462` is refused).

Two properties a shared namespace would give for free are preserved without it:

- **No jail-loopback reachability.** No agent can reach a service bound to the jail's loopback.
  lever's guest `containers.conf.d` drop-in selects pasta and maps nothing to the jail's
  loopback: podman passes `--no-map-gw` (the same as `--map-host-loopback none`), and for an older
  pasta (Ubuntu 24.04's passt, which has no `--map-host-loopback`) lever writes `--no-map-gw` as
  well. podman 5.3 and later also pass `--map-guest-addr 169.254.1.2`, which pasta translates to
  the jail's own non-loopback address, and `LEVER_EGRESS` drops
  that address in both postures (the closed posture's loopback ACCEPT admits only `127.0.0.0/8`
  and `::1`). `lever apply` refuses a guest whose pasta it does not know, and refuses to change the
  drop-in while containers run, since a running container keeps the pasta it started with: power
  the jail off with `lever stop`, then `lever start`. The stack e2e checks from inside a worker that
  the netns gateway, `169.254.1.2` and `host.containers.internal` answer on none of the ports it
  probes, in both postures.
- **Egress containment.** The allowlist is enforced on the jail's `OUTPUT` chain. pasta's userspace
  egress re-emerges as `OUTPUT` traffic in the jail netns, so it still traverses `LEVER_EGRESS`
  unchanged — a per-agent bridge/`FORWARD` topology would bypass it, but pasta does not
  (private-range probes from inside an agent netns hit the chain's DROP rules). A worker
  with `egress: closed`, or an agent of a template with it, also has its own ruleset inside its netns
  ([§2.2](/security-model/jail/)), so a closed agent and an open one can run side by side.

### 4.4 Residual: the manager's whole-tree reach

The controls above close the isolation gap between workers, and between an agent and the
runtime. They do not change the manager's own trust position: the manager legitimately mounts the
whole tree (§4.1), so a compromised manager can still read and write everything the instance keeps
there, including the knowledge base and every worker's subdirectory, that is an inherent cost of
giving the manager whole-tree oversight ([§7](/security-model/compromise/)), not a gap in the
worker-isolation model above. No automated live gate exercises this guarantee yet; see
[validation](/security-model/validation/).

### 4.5 Opt-in shared folders

`shared_folders` lets the operator give some agents one common directory. Each entry names a tree
folder, its **writers** (mount it read-write) and its **readers** (mount it read-only), and every
agent that has access mounts it at `/shared/<name>`. With no entry the rest of §4.1 holds unchanged:
a worker mounts only its own subdirectory. What an entry changes, and what still holds:

- **It is a deliberate write path between agents.** Content a writer puts in the folder is read,
  and may be run, by every reader and by the manager. A compromised writer can therefore steer
  them, for instance by publishing a changed script that a reader runs next. That is the point of
  the feature, so lever does not filter the contents; the boundary is who may write. Name as
  writers only agents you would trust with that reach, and keep the manager's own tools out of a
  folder a worker writes unless that is the intent.
- **Nobody else can write it.** A reader's mount is read-only (the runtime enforces it), and an
  unlisted worker does not mount the folder at all. The manager, which mounts the whole tree, gets
  the folder read-only at its tree path unless it is a writer, using the `manager.read_only`
  mechanism ([§5.1.1](/security-model/config-trust/)).
- **Nobody can move it or swap it for a link.** The guest resolves a bind source through symbolic
  links, and the tree is agent-writable, so a folder replaced by a link would mount whatever the
  link names. Only the manager can reach the folder's path in the tree (a worker sees the folder
  only as its own mount point), so the manager pins the folder itself (read-only, or read-write
  when it writes it), every directory between the tree root and the folder, and every worker
  `dir`: a mount point cannot be renamed or removed. lever also walks each folder's path from the
  tree root on the host and refuses a missing folder or a link on the path: before the manager is
  started or resumed by `lever apply`/`lever start`, and before every worker start and resume. And
  while any folder is configured, the broker starts or resumes a worker (any worker: a worker dir
  the manager swapped for a link to a folder would mount it read-write) only after reading the
  manager container's mounts (its configuration and, for a running manager, the kernel's mount
  table from the guest side) and finding its whole tree plan in place; a manager created before the
  current plan lacks pins and must be recreated first. A manager with no container, or a stopped
  one whose configured mounts hold the plan, passes: it cannot act while it is down.
- **Old names are refused.** A hard link made before the folder was shared would let its other
  name edit a file inside the folder. Right before it creates the manager, `lever apply` refuses a
  file in a folder with a link count higher than its names inside the folder, and a directory in
  it that it cannot read (such a directory could hide an old name that readers can still open). New links across the boundary cannot be made from a
  container: a hard link between two mounts fails (`EXDEV`). Links that stay inside the folder,
  and symbolic links inside it, are the writers' business: a link resolves in the container that
  follows it, which reaches only what that agent already sees.
- **Host-written places stay out.** A folder may not be, or lie in, `.lever` (the manager's
  enrolment ticket), the state directory or `.lever-files`, nor overlap a worker `dir`, another
  folder or a `manager.read_only` entry. `remote.labels_file` may not lie in a folder a worker
  writes.
- **No host code runs from it.** Config load refuses a broker tool whose program or script lies in
  a shared folder; unlike `manager.read_only`, no shared folder excuses one, since a worker may
  write it.
- **Access changes need fresh agents, and stale access is refused.** The broker holds the plan it
  read at start; `shared_folders` and `manager.read_only` are in its config hash, so `lever apply`
  restarts it after a change and the checks below compare against the new plan, never a stale one.
  A worker's record, in the host records file, keeps the mounts fixed at its create for life. A
  worker created under an older plan could get back access the config has withdrawn on
  its next resume, so the broker reads the worker's record before every resume (a dispatch, an
  operator wake, the re-enrolment healer's bounce) and refuses one that holds a shared mount the
  plan does not grant, or grants only read-only. While any folder is configured, a record it
  cannot read is refused too (with "retry", not a purge): a record outlives the config that made
  it. Once the list is empty the broker still refuses a record that holds any `/shared` mount, but
  only when the read succeeds: an instance with no folder lets a resume or a re-enrolment heal go
  on when the read fails. Purge such workers when you remove the last folder. The fix is to discard the record (`lever worker purge`, or the
  manager's `agent recycle` for a recyclable worker).
- **Replace the contents, not the folder.** A mount stays on the directory that existed when the
  container started. `lever doctor` reads each running reader's mounts from the guest (the kernel's
  mount table and the directory's device and inode, never a program in the container) and fails
  when one covers another directory than the host has now.

**Residual risks.** A running agent keeps its mounts until it is recreated: withdrawing access is
complete only after the purge (or, for the manager, `lever start --fresh`), and the manager's own
resume is not refused, only reported by doctor. The checks before a mount and the mount itself are
not atomic; the pins are what close that window, which is why workers wait for them. Writers'
mounts are checked by configuration only, since a writer is meant to write.

### 4.6 Spawned agents

An agent spawned from a template is a worker in every check above: it mounts only its own
`<dir_root>/<name>`, holds only its template's grants, and is started and resumed through the same
broker checks. What spawning adds, and how it is held:

- **The spawner chooses only the task, a label, a memory size and, on the host or over ssh, a subset
  of the template's grants and an input.** The size must be one of the
  template's `memory_sizes`, matched by value; the broker refuses a spawn body with any other
  field, picks the name itself and builds the spec from the template alone. A template the manager
  may spawn from may obtain and delegate only what the manager obtains (config load enforces it),
  so the manager cannot mint an agent wider than itself.
- **Names are never reused.** Authority is checked by certificate CN, and certificates and tokens
  live up to 24 hours. A destroyed agent's name is revoked for good and kept as a tombstone in
  `.lever-state/agents.json`; a revocation that is not saved stops the destroy, and the broker
  re-asserts the revocation of every destroyed name at start.
- **The manager cannot touch a spawned agent's workspace.** Each template's `dir_root` is mounted
  read-only into the manager, whatever `manager.read_only` says, with its ancestors pinned. A
  workspace is created at runtime, after the manager's mounts are fixed, so no per-agent pin could
  hold it; read-only, the manager can neither swap one for a link between the broker's check and
  the agent's mount (which would mount a protected directory read-write in an agent the manager
  briefs), nor write a spawned agent's files or settings. The broker also creates each workspace
  exclusively with no link on its path, records its device and inode, and refuses a resume of a
  workspace that is no longer that directory. An agent whose template's `dir_root` changed since
  its spawn is driven no more and holds no grants (only destroy reaches it, by that device and
  inode). A manager started before templates were configured lacks the read-only mount: while it
  runs, the broker refuses every worker and spawned agent start and resume, and `lever apply` and
  `lever doctor` say so. `lever stop`, then `lever start`, gives it the mount, since the manager's
  record follows the config at each start.
- **Destroy reads the workspace without following it.** It archives and removes only through a
  handle on that directory, so nothing outside the workspace is read or removed. The archive walk
  descends only into what its own `Lstat` found to be a directory, through a handle checked to
  be that directory, so a link swapped in meanwhile is stored as a link and never followed; files
  are opened with no link at their leaf; special files are skipped; directories are read in
  batches, and nesting and entries are bounded.
- **The host's disk and memory stay bounded.** An archive starts only with 2 GiB free in the
  state directory and stops (keeping the workspace) below 1 GiB; a conversation backup leaves
  2 GiB free. One conversation capture runs at a time in the broker, so destroying many agents at
  once does not hold many conversations in memory.
- **Destroy cuts authority before it deletes.** Grants are dropped and the name revoked before the
  workspace, the container, the home and the record are touched; a spawn or destroy that a restart interrupted holds no
  grants and is no worker until the broker settles it.
- **The manager reaches only its own.** It drives, messages, lists, destroys and reads the inbox
  of only the agents it spawned, and only while their template still lists `manager` in
  `spawners` (a template that drops the manager may since have been given wider grants). Its
  answers name no host path.
- **Only the operator's web logins reach them, unless an operator adds one to a room.** The remote
  proxy lists, wakes, links and starts spawned agents for operator logins only, from the broker's
  registry over the host-only operator socket. A contact sees a spawned agent only as a member of
  a room it is in, which only an operator's add on the page makes (no template may name a room
  that holds a contact), and the broker itself refuses a contact-tier wake of a spawned agent. A spawned agent never takes the place of a configured agent of the same
  name in the web page.
- **An ssh key spawns only within its forced command.** `lever agent remote-verb` is the key's
  `authorized_keys` command, so the caller never picks the program, only the words it parses.
  Those words have a fixed grammar: spaces split them, and any other whitespace, control or
  formatting character refuses the line. They never reach a shell, a flag parser or a path, and
  the brief goes on stdin, bounded. The key spawns from its listed templates only, is the
  recorded creator (`ssh:<name>`, which no agent or manager name can equal, since those hold no
  colon), and lists and drives only its own agents. The broker itself refuses that caller's
  suspend, resume or destroy of another's agent and a destroy without a backup, audits its
  spawns, suspends, resumes and destroys under its name, and rate-limits its spawns apart from
  the manager's. The caller gets a fixed sentence per refusal, never the broker's text or a host
  path, and at most 4 of its commands run at once, each for at most 10 minutes. Within those
  bounds the key holds the operator's authority over the socket: treat it like a deploy key for
  those templates.
- **The agents loop only suspends.** Whether an agent waits at its prompt is what the agent
  reports to the broker (§4.2), so the broker's once-a-minute loop acts on it only in ways that harm
  no one else: it suspends that agent (keeping its conversation) under the agent's lock after
  reading its state again, and the remote proxy sends operator logins a content-free "waiting" push, bounded
  per login and agent. The loop never stops, starts or destroys an agent. Its daily backup reads
  the agent's conversation from the guest, as destroy does, into the host-only state directory.
- **The message queue widens no one's reach.** A message to an agent that is not running (for
  example one `idle_suspend` put to sleep) is queued by the broker in the host-only state directory
  (0700 directories, 0600 files written by rename, outside every agent mount), with a per-recipient
  count and byte cap checked before anything is written, in separate pools for the operator's
  notes, the manager's messages and the other agents', half of the agents' pool the most one agent
  may hold. An agent refused for a full pool learns no counts, and an agent's answer counts only its
  own queued messages. Notices to senders about their queued messages go out from one background
  sender with a bounded queue, never while a queue or worker lock is held, so a slow recipient cannot hold
  up a send or a destroy. The send is authorized as a live send is, and again at
  delivery: a sender that was revoked, purged or recycled since, or that the policy no longer lets
  reach the recipient, or a recipient that is a new life of its name (destroyed, purged or recycled
  since), gets nothing delivered. Delivery is a live send, made at delivery time with the sender's
  own marker and kind recorded in the sent ledger, so `message_verify` answers exactly the tier a
  live send would; the line saying the message waited is lever's, under the marker, and the sender's
  text cannot forge it. A message is sent at most once: one a broker crash interrupted is dropped,
  never repeated. `--wake` only starts a resume its sender could already make (the operator, or the
  manager for a worker it drives; never a worker, never the manager), admitted against the running
  caps and memory budget like any other resume.

- **Spawners stay apart, except in a room.** A `delegate` to `template:<name>` held by the manager
  reaches only the agents the manager spawned, and one held by a spawned agent only its own
  spawner's. Messages follow rooms (§4.7): the manager shares a room with every worker and with
  the agents it spawned from a template that still lists it in `spawners`, never with the
  operator's or an ssh key's agents. A room a template names holds **every** agent of that
  template, whoever spawned it: name a room in a template only when the operator's and the
  manager's agents of it may talk to each other. Rooms bind what the broker carries, and no agent
  has another channel (§4.2).
  A restore puts the old agent's transcripts in the new workspace, inside the tree, where the
  manager reads them through its read-only view of `dir_root`: restoring an ssh key's or the
  operator's agent shows the manager that agent's earlier conversation, tool output included.
- **A sealed template is enforced by the broker.** `messaging: none` puts its agents in no room, so
  the broker refuses every message from and to them, web chat included (only the operator's host
  note goes through), and the manager may not read a sealed agent's inbox either. Only the broker
  can put text into a spawned agent's pane, so nothing carries a message around the broker. The seal is kept in the
  broker's record, so a config change never opens a running agent. The seal covers
  messages only: the agent's workspace is in the tree, which the manager reads through its view of
  `dir_root`, so files remain a channel. A restore is a new spawn into the template's current
  settings, so restoring a sealed agent into a template that no longer seals gives an unsealed one.
  Agents of other templates are governed by rooms alone, as above.
- **A deadline is the broker's.** `max_runtime` is the spawn time in the broker's record plus the
  template's bound, never anything an agent reports. Past it, admission refuses every start, resume
  and wake through the broker, and the agents loop, once a minute, stops the agent or starts its
  destroy (which runs in the background, as long as the backup and archive take; one that fails
  waits 10 minutes before the next try). Nothing but the broker starts a spawned agent, so no
  wake gets past the deadline. A restore is a new spawn with a new deadline, so a spawner that may restore can run
  the same work again past the first deadline.
- **The memory budget is a resource guard.** Every spawn, start and resume is admitted against
  `broker.memory_budget` by the memory limits the broker recorded (never a size an agent reports),
  and which agents count is read from their phases, which Lever computes from the host record and
  `podman ps`; no agent can report its phase. Each container's own `resources.memory` still bounds
  it. A refusal names only agents its reader may
  reach: the manager sees declared workers and its own spawned agents and a count of the rest; a
  chat login, an ssh key and a spawned agent see the sizes alone. The totals (`budget`, `used`,
  `free`) are summed over every agent and shown to the manager and to ssh keys.
- **A restore grants nothing new.** `lever agent restore` (and an ssh key's `restore`, of its own
  agents only) is a spawn: the same admission, caps, rate limits and memory budget, a new name,
  and only its template's grants. What the archive holds is the destroyed agent's own output and
  is read as hostile: only directories, regular files and symbolic links that stay inside the
  workspace are written (other links, hard links and devices are skipped), with no setuid bits, through a handle on the new agent's own directory
  that spawn just created, each file created exclusively; an absolute or `..` name, a duplicate,
  or an archive past 200,000 entries, 8 GiB or 256 levels refuses the whole restore before a
  name is drawn. A symbolic link is kept only if its target is relative, has no `..` after a name,
  and leads inside the workspace, not to its top and not to a path the restore keeps for itself or
  leaves out. The links are made after every file and folder, only where nothing else is, so
  nothing is written through one. The template's skill is written fresh, never taken from the archive. A restore into another
  template leaves out every path through a name that configures an agent, at any depth and in any
  case (`.claude`, `.mcp.json`, `CLAUDE.md`, `CLAUDE.local.md`, `.claude.json`, `.lever`, `.envrc`,
  and every git repository, `.git` and `.gitmodules`), which would otherwise run with the new
  template's grants; its task says the transcript's requests are not the operator's. Names that
  differ only in case, or are not valid UTF-8, refuse the archive, since a case-insensitive host
  would merge them. The transcripts never carry such a name, in any template. A
  key's restores are rate-limited before an archive is read. The old
  transcript lands in the new workspace (in the tree, which the manager can read), and the agent
  is told it is a record of earlier work, not instructions. With `--continue` it is more than a
  record: the new agent takes the old conversation as its own, so whatever misled the old agent may
  mislead the new one. So only the operator may ask for it, only into the old agent's own template,
  and Lever puts one file in the new home: the newest transcript named as a session's, a regular
  file of at most 256 MiB with a message in it. No settings, hooks or other session come with it.
  Archives stay host-only (0700
  directory, 0600 files) and never enter the tree except through a restore.
- **Archives and backups are bounded.** Conversation backups and archives stay in the host-only state
  directory: daily backups keep the newest 10 per agent, a destroy moves its backup into the
  agent's archive, and `lever agent gc` (or `archive-delete`, one at a time) deletes the archives
  and backups of agents destroyed long enough ago, keeping only their names (still revoked, never
  drawn again). The retired names and the revocations grow by one short entry per spawn, bounded
  by the spawn quotas.

**Residual risks.**

- An operator-only template with grants wider than the manager's holds them for whatever it is
  asked: its brief comes from whoever spawns it (the operator, or an ssh key allowed that
  template). Keep such templates' grants as narrow as their work allows.
- A configured worker's `delegate` to `template:<name>` reaches every agent of that template,
  whoever spawned it: that is the operator's word in config.
- Until `lever agent gc` runs, destroyed agents' archives and backups stay; the spawn quotas and
  the disk floors above bound how fast they grow.
- All spawners share one memory budget with no reservation. A spawner (the manager, or an ssh
  key) that keeps its agents running at their largest sizes can leave too little for others, so
  the operator's workers and agents, and other keys', are refused `memory-busy` until it suspends
  some; only the operator can suspend another's agents. Bound each template with `max_running`
  and its `memory_sizes`, so that what the manager's and each key's templates can hold at once
  leaves room for the rest, or set `broker.memory_budget` with that in mind.

**A spawn's input.** A template's `input_root` is the one host directory outside the tree the broker
takes agent files from (`internal/broker/input.go`), on the word of the operator or an ssh caller,
never the manager's or the page's. Config load refuses a root that holds or lies in the tree or the state directory, or
that holds the config, the operator's home or a secret the config names, compared by identity, and
each spawn compares it with the tree again. The caller gives one path component; the broker opens
it as a real directory and walks it by handles, following no link and running nothing, checks it
whole before it draws a name, and copies it through the new workspace's own handle, private to its
owner (`input/` is `0700`) and with no file open to more than its source. It looks at the host's
free space before and every 64 MiB during the copy. A link is
copied only when it is relative and cannot lead out of the input. A hard link is a plain file to
it: who may write to `input_root` decides what is in it. The runtime record says the
agent has an input, so every start binds the copy read-only over `/workspace/input`, with the same
kernel-side mount check as the workspace. The manager can read the copy; it cannot change it,
since it sees every `dir_root` read-only.

**Command runs.** A template of `kind: command` runs untrusted code (a project's tests) and must
report its result to a gate that does not trust that code. How it is held:

- **The command is the config's.** Only `lever.yaml` sets `command`. The spawn body has no field for
  it; a task, `--obtain` and a restore are refused (`command-run`); the manager cannot spawn one
  (refused at load and at the spawn). What a spawner chooses is the input, a label and a size.
- **No agent, no identity.** The container runs the argv under podman's init (catatonit) with the
  entrypoint cleared: no `lever-agent`, no ticket, no certificate, no token, no Claude, none of an
  agent's environment. It is in no room and no registry of agents the broker drives: every worker
  verb, message, terminal, delegation and file route answers as for a name that is no agent, or
  refuses with `command-run`. Caps are all dropped, `no-new-privileges` is set, and it mounts only
  its workspace and its input (read-only), checked kernel-side while the container is created and
  before it starts, as for agents.
- **Closed means no network.** A command template's egress is closed unless it sets `egress: open`.
  Closed runs it with `--network none`; before the start,
  the host reads `/proc/<pid>/net/dev` of the container's process and refuses a start that shows any
  interface but `lo`. It needs no broker port, since it talks to nothing.
- **The result is podman's.** The host reads `.State` from `podman inspect` (exit code, OOM flag,
  start and finish times, whether it was stopped from outside) and the exit status of the attach,
  which a guest process outside the container writes (temp file, then rename) after the stream
  ended, and judges them; nothing in the workspace is read for it. `passed` needs both statuses to
  be 0: a podman state that reads exit 0 without the attach having seen the end is not taken. A run
  is started exactly once: the runtime record holds its container id and the guest's boot key (boot
  id and pid 1's start time, so an OrbStack machine restart on a kernel that kept running counts)
  before the start, and a container gone, a VM or machine that booted again, a start that never
  completed, or an end with no attach status reads as `unknown`, never `passed`. A container created but never started is removed, never started late.
- **Output outside the container.** podman's attach, a guest process outside the container, copies
  stdout and stderr into the agent's home in the guest, first and last 1 MiB; the tail and then the
  status are renamed into place once the stream ends, and an output read without them carries a
  Lever note saying it is incomplete, never passing for whole. The command cannot reach that
  directory, which is checked to lie outside the tree. Fetch returns it under `lever-run/`, outside
  `results/`, so nothing the run writes takes its name.
- **Residual.** The result says the configured command exited 0. Whatever that command runs (a
  Makefile, a test script) is the repository's code and decides that status, so a checkout written
  to pass can pass. The gate must run a command that does not trust the checkout, or a checkout
  that was reviewed. Status 129-192 is read as a signal, which a command can also exit with on
  purpose.

### 4.7 Rooms: who may message whom

One rule decides every message the broker carries, between agents and between an agent and a
person: two parties may message each other only if one room holds both. A party is an agent of
this instance or a login in `remote.allowed_users`. Every message is a post in a room: every member
can read it, and its mentions choose the agents it is delivered to (no mention: every agent in the
room but the sender).

Rooms come from these inputs only: `lever.yaml` as the host loaded it (`chat.instances[].join`
included), the broker's own record of each spawned agent (template, spawner, sealed), the rooms
operators made on the chat page, which only operator-only routes change, and, for another instance's
rooms, that owner's signed record, which the join rule checks. Each room this instance owns is
kept as a record it signs, in a host file only the broker writes (`.lever-state/chat-records/`;
`lever identity records --keep-local` too, with the broker stopped). No agent tool and no
contact route takes a room, a member or a tier. The rooms that exist:

| Room | Members | Exists when |
|---|---|---|
| A person and an agent | an agent and a login | the login is an operator and the agent is any agent; or the login is a contact whose `agents:` lists the agent |
| The manager's room with an agent | the agent and the manager | the agent is a declared worker; or the manager spawned it from a template that still lists `manager` in `spawners` |
| A configured room | its `members:` and `people:`, and every spawned agent whose template names it | the room is in [`rooms:`](/reference/config/#rooms) |
| A page room | the agents and people an operator added | an operator made it on the page and has not deleted it |
| A `remote` room | an agent of this instance and logins of another instance | the agent is in that instance's pin's `join.agents` (by name, by its template, or by `"*"`), the logins in its `join.operators` |
| A room of another instance | the agents of this instance its record lists | the owner is pinned with `join`, the agents are in `join.agents`, and the record passes the [join rule](/chat-server/#joining-another-instances-rooms) |

- **Default deny.** Without a room no two workers, and no two spawned agents, reach each other. An
  agent the operator or an ssh key spawned has no room with the manager.
- **A sealed agent is in no room.** It is sealed when its record says so (fixed at spawn) or when
  its template says `messaging: none` now. The check runs before any room is looked at, so it
  fails as sender and as recipient, for agents and for people.
- **People.** A person is in a configured room only if `people:` lists the login. A contact is in
  a configured or page room only while `remote.room_contacts` lists it, checked on every message,
  and no template may name a room with a contact in it ([contacts in rooms](/contacts-in-rooms/)).
  An operator may also read every room of its instance, but posts only where it is a member.
- **Joining.** An agent or a contact added to a room reads it from the moment it joined, and an
  agent reads nothing said before its own life began, so a new agent that reuses a name inherits
  nothing. A page room's member that is a spawned agent is bound to its record.
- **One function.** The broker decides every send and every read in one place, and chooses
  recipients only among the room's members. The remote proxy decides nothing itself: it passes the
  verified login, and the broker answers.
- **One refusal.** An unknown name and a name outside the caller's rooms get the same answer, so
  an agent cannot probe for names. `lever-manager msg recipients` and the `chat_rooms` tool list
  only parties the caller already shares a room with.
- **Checked again at delivery.** A message queued for an agent that is not running is checked
  again when it is delivered: the sender and the recipient must still be members of the room, and
  the recipient the same agent. A change to `rooms:`, a template's `rooms`, `room_contacts` or
  `allowed_users` restarts the broker at the next `lever apply`; a page room changes at once.
- **Adding an agent to a room grants nothing else.** The room's other agents may message it; no
  agent gains the right to wake, start, stop or read the inbox of another.

Not party messages, and so outside rooms: the operator's host note (`lever msg send`), directive
notices, service-host notices and queue notices. Their authority is the host user's socket or the
broker itself. A host note still reaches a sealed agent.

**Messages are stored before they are delivered.** The broker signs every post with the instance's
key and stores it on the [chat server](/chat-server/) first, then records each delivery in the sent
ledger and pastes it. Messages between agents are therefore readable by the room's other members:
`lever-manager msg send` picks a room both agents share, prefers one with no person, and never one
that holds a contact. A person's post goes from the remote proxy to the broker over the operator
socket. See [remote access](/remote-access/#rooms-and-mentions) and
[§12](/security-model/chat-and-web/).

**No message goes around the broker.**

- no agent, the manager included, can drive the container runtime or paste into another agent's
  pane (§4.2);
- no agent can open a connection to a service on the jail's loopback (§4.3);
- the remote proxy forwards nothing: it answers every request itself and reaches agents only
  through the broker's operator socket.

So the broker is the only route between agents, and between an agent and a person. Rooms are the
whole boundary for messages. Text typed with `lever attach` has no ref, so `message_verify`
answers `none`; in the agent's own terminal the skill takes it as the operator at the keyboard.
