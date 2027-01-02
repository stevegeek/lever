---
title: "Worker isolation"
nav_order: 5.2
parent: Security model
permalink: /security-model/worker-isolation/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 4. Within the jail: cross-worker isolation (defence in depth)

The jail ([§2](/security-model/jail/)) protects host secrets and the LAN. *Within* the jail, every
agent of the instance, the manager included, is a podman container that Lever's own runtime starts,
with its record on the host. Two structural properties bound what one agent can reach: its mounts
(§4.1) and its network namespace (§4.3).

### 4.1 Defense by absence: a worker only ever mounts its own subdirectory

The manager's container mounts the whole tree root. Each worker's container mounts exactly the one
subdirectory declared for it in config. Lever does not build deny or shadow mounts for siblings: a
sibling's subdirectory is simply **not a mount source** for a given worker's container, so it is
unreadable at the kernel boundary, not merely hidden by file permission (container UIDs are synced
to the host UID, so file permissions alone give no inter-agent isolation here).

What config load refuses:

- two workers whose `dir`s overlap (the same subtree, or one an ancestor of the other), since the
  outer worker would mount the inner one's whole workspace (`validateWorkerDirsDisjoint`,
  `internal/config/validate.go`);
- a worker named `manager`: the operator-directive channel resolves that name to the manager, so such
  a worker could never be addressed;
- a **git repository at the tree root** (`checkNonGitTree`, `internal/config/host.go`): it would keep
  every worker's *committed* content in one object store, and a mount that reached it would let a
  worker read its siblings' history. Only the tree itself is checked, not ancestor directories; the
  guest-side resolution stays within the tree whatever an ancestor holds. A worker's *own*
  subdirectory may hold its own git repository.

The only other tree directories a worker mounts are the ones the config gives it:

- a **shared folder** that lists it (§4.5);
- its template's **caches** (`templates[].cache`), each a tree directory mounted read-only at
  `/cache/<name>` in every instance of the template. The manager's view of a cache is read-only too,
  so only host code fills it. Config load refuses a cache that overlaps an agent's directory, a
  shared folder or a `manager.read_only` entry, and the host-side path and link checks of shared
  folders apply to it.

**How the mount is delivered.** Lever's runtime builds every mount of a worker itself:

1. The host refuses a `dir` that is not a clean relative path under the tree.
2. Before each start, a fixed script in the guest resolves the tree and the worker's `dir` with
   `cd -P` and refuses a workspace that does not resolve inside the tree. The resolved path is the
   mount source. A source or target that is not absolute, or holds `,`, `:` or a control character, is
   refused. A mount besides the workspace, the home and `/run/lever` must come from a directory
   strictly below the tree, and never from the homes root or the run user's runtime directory.
3. `podman create`, then `podman init`, make the container's namespaces and mounts and leave its
   first process waiting before it runs anything of the image.
4. The check reads the container's mounts from the guest kernel's mount table, never from inside the
   container. `/workspace`, `/home/lever`, `/run/lever` (read-only), each shared folder and each cache
   must be mount points from the planned source, and for a source in the tree, from exactly that path
   on the tree's own mount (no case folding).
5. `podman start`. Any difference, or a check that cannot run, removes the container with `--force`
   before this step and fails the start, so a directory swapped for a link between the resolve and the
   create never runs anything of the agent's.

**Programs by absolute path.** The container's entrypoint is `/usr/local/bin/lever-agent`, and its
init runs tmux (`/usr/bin/tmux`) and Claude Code (`/usr/local/share/npm-global/bin/claude`) by
absolute path too, under a fixed `PATH` of root's directories only
(`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin`), whatever `PATH`
the image sets. So a program the agent left in its home never stands in for one Lever starts. The
image contract (`image/contract/in-image.sh`) checks each path and that every directory on that
`PATH` is root's and not writable by the agent. The agent's own shells may still add its directories
to their `PATH`: that is its own code in its own container.

**A worker's enrolment ticket never enters the tree.** `/enrol` signs any CSR whose CN matches an
unspent ticket, so a manager that could read a worker's ticket would enrol *as* that worker and gain
its `obtain:` grants, its inbox and any operator directive targeted at it. The broker therefore stages
it in the **guest**, under the run user's `XDG_RUNTIME_DIR`
(`/run/user/<uid>/lever/tickets/<worker>/bootstrap.json`, 0700 directories, 0600 file, on a tmpfs),
and mounts exactly that directory read-only at `/run/lever` in the worker's own container. The same
directory holds the start file (`start.json`: whether to continue the conversation, the task, the
model and the instructions), which only the host writes, before every start; `lever-agent init`
refuses to start without it. No route an agent can reach mints a ticket. Every start and resume
stages a fresh one.

### 4.2 No agent drives the runtime

No agent can ask the container runtime for a mount, or start an agent, itself. Only `lever` and the
broker, both on the host, run `podman` in the jail. No agent holds the podman socket, a token for any
orchestration service, or a route that names a mount or a path: every start goes through the broker's
checked routes ([§5.4](/security-model/config-trust/)), and the runtime builds every mount from the
host record. Only the broker can put text into an agent's pane (one `podman exec` in the jail), so
every message an agent sends goes through the broker's policy.

**Status from agents.** Claude Code hooks in each worker (`lever-agent hook`, on session start,
prompt submit, stop, notification and after each tool call) and the agent's `report_status` tool
post to `POST /agent/status` on the broker's mTLS jail listener. The hook posts through the
agent's own gateway and does nothing when it runs outside the agent's tmux pane.

- The subject is the certificate's CN. A revoked or unknown CN gets 403 before the body is read;
  the body carries no name, so an agent reports only for itself.
- The body is at most 4 KiB and strictly decoded. It holds exactly one of `event` (`session_start`,
  `prompt`, `stop`, `notification`, `tool`, `question`) and `status` (`blocked`, `ask_user`,
  `task_completed`, `idle`); a message, at most 1024 bytes, rides only on a status. Anything else is
  400 and changes nothing. No agent text reaches a phase or an activity.
- Each CN may make 60 reports a minute besides tool heartbeats, which do work at most once per
  5 seconds and are otherwise answered 204 and dropped. Over the limit is 429, with one audit line
  a minute.
- The manager reports in the same way, and its activity is kept in its record.
- Only a `report_status` call that changes the activity is logged, to the broker's event log on
  the host (`.lever-state/runtime/events.jsonl`, 0600, rotated at 4 MiB with one old file kept).
  Its message is cut and sanitized on write and shown marked `worker-reported:` on read. The log is
  shared and rotates by size, so each agent may add at most 4 events a minute and 16 KiB of
  messages an hour: one agent cannot flush another's `COMPLETED` or `ERROR` out of it. A change
  over either cap is still stored as the agent's activity; only its event is not logged (one audit
  line a minute).

Activity stays a hint, and an agent can lie about it. It drives display, `idle_suspend` (which
suspends only the agent that reported), the "waiting" push to operators, and whether a daily reset or
a new conversation waits for a busy agent. No authorization reads it, and `max_runtime` and the caps
do not depend on it. So an agent that reports `working` forever is never idle-suspended, and can hold
off its own daily reset. Phase cannot be reported at all: Lever computes it from the host record and
`podman ps`.

### 4.3 Per-agent network namespace: a private loopback per agent

Each agent runs an in-container **gateway proxy** on `127.0.0.1:8462` ([agent
identity](/agent-identity/)) that holds that agent's mTLS client leaf and is itself unauthenticated:
it trusts whoever connects on its loopback. In a shared network namespace (`--network=host`) a
compromised worker could `POST` to the manager's gateway and be authenticated to the broker **as the
manager**, with no credential.

So every agent has its **own** network namespace, under rootless podman's **pasta** networking, and
one agent cannot reach another's gateway proxy at all. Lever passes no `--network` for any agent, and
its guest drop-in sets `default_rootless_network_cmd = "pasta"`. Two properties hold beside it:

- **No jail-loopback reachability.** No agent can reach a service bound to the jail's loopback.
  Lever's guest `containers.conf.d` drop-in maps nothing to it: podman passes `--no-map-gw` (the same
  as `--map-host-loopback none`), and for an older pasta, which has no `--map-host-loopback`, lever
  writes `--no-map-gw` as well. podman 5.3 and later also pass `--map-guest-addr 169.254.1.2`, which
  pasta translates to the jail's own non-loopback address, and `LEVER_EGRESS` drops that address in
  both postures. `lever apply` refuses a guest whose pasta it does not know, and refuses to change the
  drop-in while containers run, since a running container keeps the pasta it started with: power the
  jail off with `lever stop`, then `lever start`. The stack e2e checks from inside a worker that the
  netns gateway, `169.254.1.2` and `host.containers.internal` answer on none of the ports it probes,
  in both postures.
- **Egress containment.** pasta's userspace egress re-emerges as `OUTPUT` traffic in the jail's
  namespace, so it still traverses `LEVER_EGRESS`; a per-agent bridge or `FORWARD` topology would
  bypass it. A worker with `egress: closed`, or an agent of a template with it, also has its own
  ruleset inside its namespace ([§2.2](/security-model/jail/)), so a closed agent and an open one can
  run side by side.

### 4.4 Residual: the manager's whole-tree reach

These controls are about one *worker* reaching another, not about bounding the manager. It mounts the
whole tree, so a compromised manager can read everything the instance keeps there, every worker's
subdirectory included, and can write all of it except its read-only mounts
([§5.1.1](/security-model/config-trust/)) and the spawned agents' directories (§4.6). That is an
inherent cost of whole-tree oversight ([§7](/security-model/compromise/)). See
[validation](/security-model/validation/) for what the live gates exercise.

### 4.5 Opt-in shared folders

`shared_folders` lets the operator give some agents one common directory. Each entry names a tree
folder, its **writers** (mount it read-write) and its **readers** (mount it read-only), and every
agent that has access mounts it at `/shared/<name>`. What an entry changes, and what still holds:

- **It is a deliberate write path between agents.** Content a writer puts in the folder is read,
  and may be run, by every reader and by the manager. A compromised writer can therefore steer
  them, for instance by publishing a changed script that a reader runs next. That is the point of
  the feature, so lever does not filter the contents; the boundary is who may write. Name as
  writers only agents you would trust with that reach, and keep the manager's own tools out of a
  folder a worker writes unless that is the intent.
- **Nobody else can write it.** A reader's mount is read-only (the runtime enforces it), and an
  unlisted worker does not mount the folder at all. The manager gets the folder read-only at its
  tree path unless it is a writer, using the `manager.read_only` mechanism
  ([§5.1.1](/security-model/config-trust/)).
- **Nobody can move it or swap it for a link.** The guest resolves a bind source through symbolic
  links, and the tree is agent-writable, so a folder replaced by a link would mount whatever the
  link names. Only the manager can reach the folder's path in the tree (a worker sees the folder
  only as its own mount point), so the manager pins the folder itself (read-only, or read-write when
  it writes it), every directory between the tree root and the folder, and every worker `dir`: a
  mount point cannot be renamed or removed. lever also walks each folder's path from the tree root
  on the host and refuses a missing folder or a link on the path: before the manager is started or
  resumed by `lever apply`/`lever start`, and before every worker start and resume. While any shared
  folder or template is configured, the broker starts or resumes a worker (any worker: a worker dir
  the manager swapped for a link to a folder would mount it read-write) only after reading the
  manager container's mounts (its configuration and, for a running manager, the kernel's mount table
  from the guest side) and finding its whole tree plan in place; a manager started before the
  current plan lacks pins and must be restarted first (`lever stop`, then `lever start`). A manager
  with no container, or a stopped one whose configured mounts hold the plan, passes: it cannot act
  while it is down.
- **Old names are refused.** A hard link made before the folder was shared would let its other name
  edit a file inside the folder. Right before it creates the manager, `lever apply` refuses a file
  in a folder with a link count higher than its names inside the folder, and a directory in it that
  it cannot read (such a directory could hide an old name that readers can still open). New links
  across the boundary cannot be made from a container: a hard link between two mounts fails
  (`EXDEV`). Links that stay inside the folder, and symbolic links inside it, are the writers'
  business: a link resolves in the container that follows it, which reaches only what that agent
  already sees.
- **Host-written places stay out.** A folder may not be, or lie in, `.lever` (where Lever's own
  acceptance run puts a ticket), the state directory or `.lever-files`, nor overlap a worker `dir`,
  another folder or a `manager.read_only` entry. `remote.labels_file` may not lie in a folder a
  worker writes.
- **No host code runs from it.** Config load refuses a broker tool whose program or script lies in
  a shared folder; unlike `manager.read_only`, no shared folder excuses one, since a worker may
  write it.
- **Access changes need fresh agents, and stale access is refused.** `shared_folders` and
  `manager.read_only` are in the broker's config hash, so `lever apply` restarts it after a change and
  it compares against the new plan. A worker's record keeps the mounts fixed at its create, so the
  broker reads it before every resume (a dispatch, an operator wake, the re-enrolment healer's
  bounce) and refuses one that holds a shared mount or a cache mount the plan does not grant, or
  grants only read-only, also when the config holds no folder any more. A record it cannot read is
  refused too, with "retry". The fix for stale access is to discard the record (`lever worker purge`,
  or the manager's `agent recycle` for a recyclable worker).
- **Replace the contents, not the folder.** A mount stays on the directory that existed when the
  container started. `lever doctor` reads each running reader's mounts from the guest (the kernel's
  mount table and the directory's device and inode, never a program in the container) and fails
  when one covers another directory than the host has now.

**Residual risks.** A running agent keeps its mounts until it is recreated: withdrawing access is
complete only after the purge (or, for the manager, `lever stop` and then `lever start`). The checks
before a mount and the mount itself are not atomic; the pins are what close that window, which is
why workers wait for them. Writers' mounts are checked by configuration only, since a writer is
meant to write.

### 4.6 Spawned agents

An agent spawned from a template is a worker in every check above: it mounts only its own
`<dir_root>/<name>`, holds only its template's grants, and is started and resumed through the same
broker checks. What spawning adds, and how it is held:

**What a spawner can choose, and who may reach the agent**

- **The task, a label, a memory size and, on the host or over ssh, a subset of the template's grants
  and an input.** The size must be one of the template's `memory_sizes`. The broker refuses a spawn
  body with any other field, picks the name itself and builds the spec from the template alone. A
  template the manager may spawn from may obtain and delegate only what the manager obtains (config
  load enforces it), so the manager cannot mint an agent wider than itself. The record is then fixed,
  except that the broker can close its egress and the operator (or an ssh key, for its own agents) can
  move a stopped one to its template's current image.
- **The manager reaches only its own.** It drives, messages, lists, destroys and reads the inbox of
  only the agents it spawned, and only while their template still lists `manager` in `spawners`. Its
  answers name no host path.
- **Operator logins reach them; contacts do not.** The remote proxy lists, wakes, links and starts
  spawned agents for operator logins only. A contact sees one only as a member of a room that an
  operator added it to on the page (no template may name a room that holds a contact), and the broker
  refuses a contact's wake of it. A spawned agent never takes the place of a configured agent of the
  same name in the web page.
- **Spawners stay apart, except in a room.** A `delegate` to `template:<name>` held by the manager
  reaches only the agents the manager spawned, and one held by a spawned agent only its own
  spawner's. Messages follow rooms (§4.7): the manager never shares one with the operator's or an ssh
  key's agents by default. But a room a template names holds **every** agent of that template,
  whoever spawned it: name one only when the operator's and the manager's agents of it may talk to
  each other.
- **A sealed template is enforced by the broker.** `messaging: none` puts its agents in no room, so
  the broker refuses every message from and to them, web chat included (only the operator's host note
  goes through), and the manager may not read a sealed agent's inbox. The seal is kept in the broker's
  record, so a config change never opens a running agent. It covers messages only: the manager reads
  the workspace through its view of `dir_root`, so files remain a channel. Restoring a sealed agent
  into a template that no longer seals gives an unsealed one.

**An ssh key spawns only within its forced command.** `lever agent remote-verb` is the key's
`authorized_keys` command, so the caller never picks the program, only the words it parses. Spaces
split them; any other whitespace, control or formatting character refuses the line. They never reach a
shell, a flag parser or a path, and the brief goes on stdin, bounded. The key spawns from its listed
templates only, is the recorded creator (`ssh:<name>`, which no agent name can equal), and lists and
drives only its own agents. The broker itself refuses it another's agent and a destroy without a
backup, audits what it does under its name, and rate-limits its spawns apart from the manager's. The
caller gets a fixed sentence per refusal, never the broker's text or a host path, and at most 4 of its
commands run at once, each for at most 10 minutes. Within those bounds the key holds the operator's
authority over the socket: treat it like a deploy key for those templates.

**Workspaces and names**

- **The manager cannot touch a spawned agent's workspace.** Each template's `dir_root` is mounted
  read-only into the manager, with its ancestors pinned. A workspace is created at runtime, after
  the manager's mounts are fixed, so no per-agent pin could hold it. Read-only, the manager can
  neither swap one for a link between the broker's check and the agent's mount, nor write a spawned
  agent's files. The broker also creates each workspace exclusively with no link on its path,
  records its device and inode, and refuses a resume of a workspace that is no longer that
  directory. While a manager started before templates were configured runs without that mount, the
  broker refuses every worker and spawned agent start and resume, and `lever apply` and `lever
  doctor` say so. `lever stop`, then `lever start`, gives it the mount.
- **A changed `dir_root` orphans its agents.** An agent whose template's `dir_root` changed since its
  spawn is driven no more and holds no grants; only destroy reaches it, by that device and inode.
- **Names are never reused.** Authority is checked by certificate CN, and certificates and tokens live
  up to 24 hours. A destroyed agent's name is revoked for good and kept as a tombstone in
  `.lever-state/agents.json`. A revocation that is not saved stops the destroy, and the broker
  re-asserts the revocation of every destroyed name at start.

**Destroy, archives and restore**

- **Destroy cuts authority before it deletes.** Grants are dropped and the name revoked before the
  workspace, the container, the home and the record are touched. A spawn or destroy that a restart
  interrupted holds no grants and is no worker until the broker settles it.
- **Destroy reads the workspace without following it.** It archives and removes only through a handle
  on that directory, so nothing outside is read or removed. A link swapped in meanwhile is stored as a
  link and never followed; special files are skipped; nesting and entries are bounded.
- **The host's disk and memory stay bounded.** An archive starts only with 2 GiB free in the state
  directory and stops (keeping the workspace) below 1 GiB; a conversation backup leaves 2 GiB free.
  One conversation capture runs at a time. Daily backups keep the newest 10 per agent; `lever agent
  gc` or `archive-delete` deletes the archives and backups of destroyed agents, keeping only their
  names. Until then they stay. They live in the host-only state directory (0700 directory, 0600
  files) and never enter the tree except through a restore.
- **A restore grants nothing new.** `lever agent restore` (and an ssh key's `restore`, of its own
  agents only) is a spawn: the same admission, caps, rate limits and memory budget, a new name, and
  only its template's grants. What the archive holds is read as hostile:
  - only directories, regular files and symbolic links that stay inside the workspace are written,
    with no setuid bits, through a handle on the new agent's own directory, each file created
    exclusively; other links and devices are skipped;
  - an absolute or `..` name, a duplicate, names that differ only in case or are not valid UTF-8, or
    an archive past 200,000 entries, 8 GiB or 256 levels refuses the whole restore;
  - symbolic links are made last, only where nothing else is, so nothing is written through one; the
    template's skill is written fresh;
  - a restore into **another** template leaves out every path through a name that configures an
    agent, at any depth and in any case (`.claude`, `.mcp.json`, `CLAUDE.md`, `CLAUDE.local.md`,
    `.claude.json`, `.lever`, `.envrc`, and every git repository, `.git` and `.gitmodules`), which
    would otherwise run with the new template's grants.
- **A restore shows the manager the old conversation.** The old transcripts land in the new workspace,
  inside the tree, where the manager reads them, tool output included. The agent is told they are a
  record, not instructions.
- **`--continue` is more than a record.** The new agent takes the old conversation as its own, so
  whatever misled the old agent may mislead the new one. Only the operator may ask for it, only into
  the old agent's own template. Lever puts one file in the new home, the newest session transcript (at
  most 256 MiB), and no settings, hooks or other session.

**Limits the broker keeps**

- **A deadline is the broker's.** `max_runtime` runs from the spawn time in the broker's record,
  never from anything an agent reports. Past it, the broker refuses every start, resume and wake,
  and the agents loop, once a minute, stops the agent or starts its destroy (one that fails waits 10
  minutes before the next try). A restore is a new spawn with a new deadline, so a spawner that may
  restore can run the same work again past the first.
- **The memory budget is a resource guard.** Every spawn, start and resume is admitted against
  `broker.memory_budget` by the memory limits the broker recorded, and the running agents are counted
  from the host record and `podman ps`, never from what an agent reports. A refusal names only agents
  its reader may reach. The totals (`budget`, `used`, `free`) are summed over every agent and shown to
  the manager and to ssh keys.
- **The agents loop only suspends an idle agent.** Whether an agent waits at its prompt is what the
  agent reports (§4.2), so the loop acts on it only in ways that harm no one else: it suspends that
  agent, keeping its conversation, and the remote proxy sends operator logins a content-free "waiting"
  push, bounded per login and agent.
- **The message queue widens no one's reach.** A message to an agent that is not running is queued in
  the host-only state directory, in separate bounded pools for the operator's notes, the manager's
  messages and the other agents'; one agent may hold at most half of the agents' pool, and one refused
  for a full pool learns no counts. The send is authorized as a live send is, **and again at
  delivery**: nothing is delivered from a sender that was revoked, purged or recycled since or that no
  longer shares a room, or to a recipient that is a new life of its name. Delivery is a live send, so
  `message_verify` answers the tier a live send would, and the line saying the message waited is
  lever's: the sender's text cannot forge it. A message is sent at most once: one a broker crash
  interrupted is dropped, never repeated. `--wake` only starts a resume its sender could already make.

**Residual risks.**

- An operator-only template with grants wider than the manager's holds them for whatever it is
  asked: its brief comes from whoever spawns it (the operator, or an ssh key allowed that
  template). Keep such templates' grants as narrow as their work allows.
- A configured worker's `delegate` to `template:<name>` reaches every agent of that template,
  whoever spawned it: that is the operator's word in config.
- All spawners share one memory budget with no reservation. A spawner (the manager, or an ssh
  key) that keeps its agents running at their largest sizes can leave too little for others, so
  the operator's workers and agents, and other keys', are refused `memory-busy` until it suspends
  some; only the operator can suspend another's agents. Bound each template with `max_running`
  and its `memory_sizes`, or set `broker.memory_budget` with that in mind.

**A spawn's input.** A template's `input_root` is the one host directory outside the tree the broker
takes agent files from (`internal/broker/input.go`), on the word of the operator or an ssh caller,
never the manager's or the page's. Config load refuses a root that holds or lies in the tree or the
state directory, or that holds the config, the operator's home or a secret the config names,
compared by identity, and each spawn compares it with the tree again. The caller gives one path
component; the broker opens it as a real directory and walks it by handles, following no link and
running nothing, checks it whole before it draws a name, and copies it through the new workspace's
own handle, private to its owner (`input/` is `0700`) and with no file open to more than its source.
It looks at the host's free space before and every 64 MiB during the copy. A link is copied only
when it is relative and cannot lead out of the input. A hard link is a plain file to it: who may
write to `input_root` decides what is in it. The runtime record says the agent has an input, so
every start binds the copy read-only over `/workspace/input`, with the same kernel-side mount check
as the workspace. The manager can read the copy; it cannot change it, since it sees every `dir_root`
read-only.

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
  its workspace, its input (read-only) and its template's caches (read-only), checked kernel-side
  while the container is created and before it starts, as for agents.
- **Closed means no network.** A command template's egress is closed unless it sets `egress: open`.
  Closed runs it with `--network none`; before the start, the host reads `/proc/<pid>/net/dev` of
  the container's process and refuses a start that shows any interface but `lo`. It needs no broker
  port, since it talks to nothing.
- **The result is podman's.** The host reads `.State` from `podman inspect` (exit code, OOM flag,
  start and finish times, whether it was stopped from outside) and the exit status of the attach,
  which a guest process outside the container writes (temp file, then rename) after the stream
  ended, and judges them; nothing in the workspace is read for it. `passed` needs both statuses to
  be 0: a podman state that reads exit 0 without the attach having seen the end is not taken. A run
  is started exactly once: the runtime record holds its container id and the guest's boot key (boot
  id and pid 1's start time, so an OrbStack machine restart on a kernel that kept running counts)
  before the start, and a container gone, a VM or machine that booted again, a start that never
  completed, or an end with no attach status reads as `unknown`, never `passed`. A container created
  but never started is removed, never started late.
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

**No message goes around the broker.** No agent can paste into another agent's pane (§4.2) or reach
a service on the jail's loopback (§4.3), and the remote proxy reaches agents only through the
broker's operator socket. Shared folders and the manager's view of the tree remain channels for
files. Text typed with `lever attach` has no ref, so `message_verify` answers `none`; in the agent's
own terminal the skill takes it as the operator at the keyboard.
