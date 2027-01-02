---
title: Operations & recipes
nav_order: 9
---
# Operations & recipes

Recipes for running an instance day to day.

## Changing config on a running instance

The broker reads `lever.yaml` **once, when it starts**. `lever apply` and `lever start` compare the
running broker with the config: they restart it when a setting it uses changed (a new worker, tool or
grant) or when the `lever` binary did, and keep it otherwise.

They compare the settings, the template files of `templates_dir` included, not what is in the other
files that `lever.yaml` names. After you change such a file, a tool's secret for example, they keep the
broker, and a tool that read the file at its start goes on with the old content. They also keep it
when only `manager.image` changed, so a worker with no `image` of its own starts on the old one.

`lever reload` always restarts the broker, and its tools with it:

```sh
lever reload   # stops the broker, re-runs apply on the current config, spawns a fresh broker
```

It restarts the broker onto the edited config, re-reads the worker declarations, and re-applies
egress — but leaves the running manager container alone (apply's start-manager sees it already
running), so the **manager's conversation is preserved** and your TTY is not taken. It's the broker
half of a `lever stop` + `lever start` without the VM power cycle or the re-attach. CA, keys, and
enrolments all persist. (A full `lever stop && lever start` still works and additionally power-cycles
the VM if you want that.)

A change to the manager's own settings (`manager.image`, `read_only`, `resources`, `model`,
instructions, `shared_folders`, `nested_virt`) reaches it at its next start, not at a reload of a
running manager: run `lever stop && lever start`. The conversation is kept, and no `--fresh` is needed
([manager settings applied at the next start](#manager-settings-applied-at-the-next-start)).

reload validates the edited config *before* it stops the broker, so a config typo fails with the
old broker still serving. If a later step fails (backend, image load), the broker can be briefly
down until you re-run `lever start` — the same recoverable window as a `stop`+`start` that fails midway.
It is the broker restart that picks up the edited worker list.

> **reload adds and changes; it does not remove.** reload re-reads the config so the fresh broker
> knows the current worker list, but it does not tear down a worker you *deleted* from the config.
> That worker's container (if one was dispatched) keeps running with its already-minted capability
> tokens (valid until `broker.grant_ttl`, default 24h) even though the new broker no longer knows
> it — new mints and messaging to it are denied, but held tokens still work. To actually cut off a
> removed worker, stop it and revoke it before or after the reload: `lever-manager agent stop
> <worker>` (from the manager) and `lever revoke <worker>`, or `lever broker bump-epoch` to kill
> every outstanding token at once.

## Adding a worker to a running instance

1. Create the directory under your tree: `mkdir -p workspace/workers/newworker` (the dir must
   exist; lever won't create it for you — the broker `Stat`s it before dispatch).
2. Declare it in `lever.yaml`:
   ```yaml
   workers:
     - name: newworker
       dir: workers/newworker
   ```
   Add `obtain:` grants if it needs brokered tools (see [capabilities](/capabilities/)).
3. `lever init` — scaffolds the worker's `lever-agent` skill into the new dir.
4. `lever reload` — the broker must restart to learn the new worker (see above).
5. Verify: `lever doctor` (the `operator skills` row covers the new dir), then dispatch it from the manager
   (`lever-manager agent start newworker --task "…"`) or message it from the host
   (`lever msg send "…" --to newworker`).

How many agents run at once is bounded by `broker.max_running_workers`, each template's
`max_running` and, in practice first, the memory budget. Stop idle workers
(`lever-manager agent stop <name>`) rather than keeping many running.

## Worker slots the manager recycles

A worker's task is fixed when its record is created. For fixed worker slots that take one piece of
work after another (`deal-1` … `deal-5`, each reused when its deal ends), the manager needs a fresh
context per piece of work. Mark such a slot recyclable:

```yaml
workers:
  - name: deal-1
    dir: workers/deal-1
    recyclable: true
```

then `lever init` (the manager's skill gains the recycle directions) and `lever reload`. The manager can now run `lever-manager agent stop deal-1` and
`lever-manager agent recycle deal-1 --task "…"`: the broker deletes the worker's record, its home
and its staged ticket (what `lever worker purge` deletes) and starts it fresh with the new task.

**Plan the change with the manager's next start.** Two parts of it reach the manager only when
it starts again:

- **The verb is in the manager image.** `lever-manager agent recycle` exists only in a
  `lever-manager` binary of this release or later. Rebuild the image (`make lever-image`, and
  rebuild an instance image built from it), run `lever apply` to load it, then
  `lever stop && lever start`: the manager gets a new container on the configured image at every
  start, and keeps its conversation.
  Until then the manager's old binary has no `recycle` command.
- **The skill changes on an instance with contact logins.** Setting `recyclable: true` on the
  first worker and running `lever init` changes the manager's `lever-operator` skill. While the
  manager's session was started on the old skill, contacts cannot post to the manager; that ends
  only when the manager starts fresh (plain `lever start --fresh`, which backs the old conversation
  up first; `--keep-conversation` would keep the old skill too). Make the config change and the
  image rebuild together, then run one `lever start --fresh`.

- **What is lost:** the worker's conversation. Nothing can resume it afterwards.
- **What is kept:** the worker's `dir` (its work product). The next piece of work sees the files
  the last one left there; clear them in the task or from the host if it must not.
- **What the broker refuses:** a worker without `recyclable: true` (403), the manager, a worker
  that is running or starting, or whose container is still running whatever its record says
  (409, nothing deleted), a revoked manager, a worker that
  another start, resume, stop, wake or heal holds (503), and a second recycle of the same worker
  within a minute (429).
- **Audit:** each recycle is a `broker.decision` line with `op=worker`, `decision=allow` and a
  `recycle <name>` detail; a refusal is a `deny` (or `error`) line with its reason. The task is
  logged by size and its first 60 bytes only.

Leave `recyclable` off for a worker whose conversation is worth keeping: without it, only you can
discard a record (`lever worker purge NAME --force`, or `lever worker recycle NAME`, which does not
need `recyclable`). `lever doctor`'s *worker recycle* row lists
the recyclable workers.

## A closed worker

`egress: closed` on a worker seals that worker alone, beside open agents in
the same instance:

```yaml
workers:
  - name: reader
    dir: workers/reader
    egress: closed
```

- **What it reaches:** the broker, so the model, its broker tools and its messages. The chat page and its
  terminal work, and so do shared folders, which are mounts. Grant it only tools you want it to reach out
  through: a tool that fetches from the internet is a way out for it.
- **What it loses:** the internet (package installs, `git` over the network), DNS, the LAN, guest services,
  `manager.allow_ports`, and the model API's own web search, web fetch and remote MCP servers. Its container
  has no Linux capability. A dial elsewhere fails at once.
- **Closing a worker that exists:** add the key and run `lever apply`. A worker with `autostart` that is
  running is started again closed, on its conversation. Any other stays as it runs until its next start or
  resume; `lever worker resume NAME` on a running one does it now.
- **Opening it again:** dropping the key does not open the worker. Its record stays closed until it is
  made again: `lever worker recycle NAME` or `lever worker purge NAME`, both of which end its conversation.
- **Checking:** `lever worker list` shows each worker's egress, and doctor's *worker egress* row names the
  workers the config closes. `unproven` is as for [a closed template](#spawned-agents)'s agent.

## Token usage

Every agent's Claude API calls go through the broker, which swaps the agent's capability for the
real key. The broker reads the usage each answer reports and records one line per Messages API
call in `.lever-state/usage-ledger/YYYY-MM-DD.jsonl` (UTC days, `0600` files in a directory no
other user can write, kept 400 days). The counts are the API's own, not the agent's, so an agent cannot hide
or inflate them. A call the API did not answer 2xx carries no counts and costs the agent nothing,
so the ledger writes at most 10 of an agent's in a minute; the rest of that minute's are counted in
one more line (`suppressed`), and `lever usage` still counts every call, so a flood of malformed
requests cannot fill the file or crowd out other agents' records.

```console
$ lever usage --since 7d --by agent,model
token usage 2026-11-23 15:04 to 2026-11-30 15:04 (local time)
    AGENT            MODEL  CALLS   INPUT  OUTPUT  CACHE READ  CACHE WRITE    TOTAL
  manager  claude-opus-5-5   1204  310.2k  402.1k      88.40M        3.10M   92.21M
    alpha  claude-opus-5-5    311   80.5k   99.0k      20.12M        1.02M   21.32M
    total                    1515  390.7k  501.1k     108.52M        4.12M  113.53M
```

- `--by` groups by `agent`, `model` and `day` (comma-separated), or `none` for the total only.
- `--since` and `--until` take `7d`, `24h`, a date (a UTC day), an RFC 3339 time, or `today`.
- `--json` prints the window, the total and the rows as one JSON object, for scripts and reports.
- `lever doctor`'s *token usage* row shows the last 24 hours.

What is counted:

- Input, output, cache reads and cache writes, as the API reports them. The one-hour cache writes
  and server-side web searches are recorded too, when the API breaks them out, and are in the JSON.
- A call the upstream refused (a rate limit, an overload) is counted as a call with no tokens. A
  stream that ended before its last event is counted with the usage reported so far, and marked
  incomplete.
- `count_tokens` and the model list use no tokens and are not counted.
- There are no prices: the ledger holds tokens only.

Nothing is recorded while the state directory is inside `tree`. The ledger lives in the state
directory because an agent that could write it could rewrite what its calls cost.

## Spawned agents

A worker is a fixed slot: its name, directory and task are set when you declare it. For work that
comes and goes (a session per ticket, a reviewer per pull request), declare a **template** instead
and spawn agents from it as needed:

```yaml
templates:
  - name: session
    prefix: s                 # agents are named s-<6 characters>
    dir_root: sessions        # each gets <tree>/sessions/<name>
    resources: {memory: 4GiB, cpu: "2"}
    max_instances: 8          # at most 8 exist at once
    max_running: 2            # at most 2 run at once
    obtain: [{tool: github, op: "*"}]
    on_destroy: {workspace: archive}
    spawners: [operator, manager]   # optional: let the manager spawn too
    idle_suspend: 2h          # optional: suspend one waiting at its prompt for 2 hours
    max_runtime: 30m          # optional: past 30 minutes from its spawn, act as on_deadline says
    on_deadline: destroy      # optional: stop (the default) or destroy
    messaging: none           # optional: it messages no one, and no agent messages it
    egress: closed            # optional: it reaches the broker and nothing else
    input_root: ~/inputs      # optional: a spawn may name a directory here as its input
```

After `lever reload` (the broker reads templates at start):

```console
$ lever agent spawn session --task-file brief.md --label "PR 412" --memory 8GiB
agent s-k3f7qa spawned from template session with 8GiB of memory; it is running.
$ lever msg send "also check the tests" --to s-k3f7qa
$ lever worker suspend s-k3f7qa        # and resume, stop, new-session, watch
$ lever agent list
$ lever agent destroy s-k3f7qa --stop --force
```

What a spawn does: the broker draws a name that was never used, records the agent in
`.lever-state/agents.json` (0600), creates its workspace with its `lever-agent` skill, grants it
exactly the template's capabilities and starts it fresh with your task. What a destroy does: it
backs up the agent's conversation, drops its grants and revokes its name for good, archives (or
removes, or keeps) its workspace, and deletes its container, home and runtime record. The workspace archive and the
conversation backup end up together, in one private directory per agent,
`.lever-state/agent-archives/<name>/`. The record stays as a tombstone, so the name is never drawn again: the agent's certificates
and tokens can never name another agent.

- **Restarts.** Spawned agents survive `lever reload`, `lever stop` (which suspends running ones)
  and `lever start` (which leaves them suspended: resume the ones you need). A broker that stopped in
  the middle of a spawn or a destroy settles it when it starts again: a spawn whose agent has a
  runtime record is kept, one without is undone, and a destroy is finished. Until then the agent holds no
  grants and no verb drives it.
- **Memory sizes and the budget.** A template with `memory_sizes: [4GiB, 8GiB, 14GiB]` lets each
  spawn pick its size (`--memory`, default `resources.memory`). The size is fixed when the agent is
  created: to give an agent more memory, destroy it and spawn a new one. Every spawn, start and
  resume is admitted against the memory budget (`broker.memory_budget`, by default the VM's
  `memory` less the manager's and 1GiB): the limits of the agents running or starting, workers
  included, plus the new one must fit, or it is refused with `memory-busy` and the sizes. Suspend
  an agent to free its share. `lever agent list` shows the budget and every agent's size.
- **Changing a template.** The broker builds every agent's spec from its template as configured
  when it starts, so a change reaches running agents at the next `lever reload` for grants, and at
  their next fresh start for image, model and resources (Lever fixes those in the agent's record
  when it creates it). An agent
  whose template you removed can only be destroyed; `lever doctor`'s *spawned agents* row names it.
- **From the manager.** With `manager` in `spawners`, the manager spawns with
  `lever-manager agent spawn`, and drives and destroys only the agents it spawned. Such a template
  may obtain only capabilities the manager obtains itself, and may delegate nothing. The manager
  messages and reads the inbox of only its own spawned agents.
- **Delegating to spawned agents.** A `delegate` grant's `to` may name `template:<name>`: it holds
  for each active agent of that template, though the manager's holds only for those it spawned,
  and a spawned agent's only for its own spawner's.
- **Messaging between agents.** Two agents may message each other only if they share a room
  ([`rooms`](/reference/config/#rooms)). Every worker shares one with the manager, and so does an
  agent the manager spawned while its template lists `manager` in `spawners`; an agent the operator
  or an ssh key spawned has none. Spawned agents reach each other only through a room their
  template names, and that room holds every agent of the template, whoever spawned it, so the
  operator's and the manager's agents of one template can talk. Workers that should talk need a
  `rooms` entry: nothing is shared by default. A template with `messaging: none` seals its agents:
  they are in no room and message no one, not even the manager, nothing but your own host note (`lever msg send`) reaches them, and the manager cannot
  read their inbox, and the web page cannot chat with a sealed one. Use it for agents that report
  through a tool or a file.
- **A closed template.** `egress: closed` gives each agent of the
  template a container that reaches the broker and nothing else, beside open agents in the same
  instance: no internet, DNS, LAN or guest service, and no `manager.allow_ports`. A dial
  elsewhere fails at once. The model and the broker's tools still work, so grant such a template
  only tools you want it to reach out through. At every start Lever installs the rules and reads them
  back before it starts the image, and checks once more after; when that fails the agent does not
  start (`not-live` or `runtime-error`, and the cause in the broker's log). An existing agent of a template you
  changed to `closed` is sealed at its next resume; one spawned closed stays closed when you drop
  the key, so destroy it and spawn another to open it. `lever agent list` shows each template's and
  agent's egress, and doctor's *spawned agents* row names the closed templates. `unproven` is an
  agent that is to be closed while the container it runs in was not proven to be: resume it, and
  Lever checks the rules there and then, and starts it again when they are missing.
- **A time limit.** `max_runtime: 30m` gives each agent a deadline 30 minutes after its spawn,
  kept in its record. Past it, the broker refuses to start, resume or wake it (`past-deadline`),
  and within a minute stops it (`on_deadline: stop`, the default; stopped again if anything wakes
  it) or starts destroying it as a destroy with `--stop` does (`on_deadline: destroy`; the backup
  and archive take as long as they take, and a destroy that fails is tried again 10 minutes
  later). The audit log has a line for each. `list --json` shows each agent's `deadline`. A
  restore is a new spawn, with a new deadline.
- **Restoring a destroyed agent.** `lever agent archives` lists what destroyed agents left, with
  sizes and whether each can be restored. `lever agent restore s-k3f7qa --memory 16GiB` spawns a
  new agent (a new name) from that archive, with the same admission as any spawn: its workspace
  holds the old files, and the old transcripts are in `.lever/conversation/s-k3f7qa/`, which its
  task tells it to read. This is how to give a session more memory: destroy it, then restore it
  with a bigger `--memory`. The new agent starts a fresh Claude Code conversation and catches up
  from the transcript; with `--continue` it goes on with the old agent's last conversation instead,
  in the same template only. Either way it gets only its template's grants. Relative links that stay
  inside the workspace are kept (`node_modules/.bin`); the rest are skipped and counted. Note that the transcripts are then in
  the tree, where the manager can read them, like the rest of the workspace.
- **An agent refused with "its filesystem's id changed".** A spawned agent's record names the
  directory spawn created for it, by its filesystem's id and its inode, so that a workspace the manager
  swaps for another is refused. A restored snapshot changes that id, and on some filesystems a
  renumbered disk or a new mount does. The agent is then refused although its directory is the same, and
  its destroy keeps the workspace too. Check the directory is the agent's own (a real directory, whose
  birth time, `stat -c %w`, matches its creation in `lever agent list`), then run
  `lever agent rebind NAME --force`. Rebind refuses a link or a directory with another inode.
- **Clearing out destroyed agents.** `lever agent gc --older 30d --force` deletes the archives,
  conversation backups and stored worker sessions of agents destroyed at least 30 days ago and drops their records, keeping
  only their names so they are never used again (`--dry-run` lists what would go);
  `lever agent archive-delete NAME --force` deletes one now. A workspace an
  `on_destroy: keep` template left in the tree is not touched. Run gc from a timer if you like.
- **In the web page.** With remote access on, the operator's logins see each active spawned
  agent after the workers, labelled with its spawn label (or its template), and can chat with it
  and wake it. An operator can open a [web terminal](/remote-access/#the-terminal) into it as into
  the manager or a worker, on Lima; on OrbStack there is no web terminal, and the terminal link opens
  a page that says to run `lever attach NAME` on the host. Every agent has a stable link,
  `https://<host>/lever/go/<name>/chat` or `.../terminal`; because names are never reused, a link
  always means the same agent, and after its destroy it says when and names its conversation backup
  (see [Remote access](/remote-access/#spawned-agents-and-stable-links)). A contact sees
  a spawned agent only in a room an operator put it in.
- **Idle agents and backups.** Once a minute the broker looks at each spawned agent. One that has
  waited at its prompt longer than its template's `idle_suspend` is suspended (its conversation
  is kept; resume it, or wake it from the web page). Operator logins with notifications on get a
  "waiting for you" push when an agent starts waiting. Once a day, the conversation of each agent
  that ran is backed up to `.lever-state/agent-conversations/<name>/` (the newest 10 are kept),
  so a long-lived agent has a recent backup before any destroy. The broker's audit log has a line
  for each idle suspend and each daily backup.
- **From another machine.** A program elsewhere (a scheduler, a script on your laptop) can
  spawn and destroy over ssh with a key that may run nothing else: see
  [Spawning over ssh](#spawning-over-ssh).
- **Not yet.** Doctor's per-agent network row skips spawned agents.

### Giving an agent an input

A template with `input_root` takes an input: a directory you (or the program that spawns) put
directly under it before the spawn, such as a checkout to review.

```console
$ ls ~/inputs
pr-412
$ lever agent spawn reviewer --task-file brief.md --input pr-412
```

- **What the agent gets.** The broker copies `~/inputs/pr-412` into the new workspace as `input/`,
  before the start, and the agent sees it at `/workspace/input`, mounted read-only from outside its
  container. It is a snapshot: a later change to your directory does not reach it, and every
  resume sees the same copy. Say in the task that it is there.
- **What is refused.** The name is one plain directory name (letters, digits, `.`, `_` and `-`, at
  most 128, starting with a letter or digit), and the directory a real one, not a link. The broker
  reads all of it before it creates anything, and refuses the spawn (`bad-input`) when it is
  missing, holds more than 2 GiB, 100,000 entries or 64 levels, holds a device, FIFO or socket, or
  holds a symbolic link that is absolute or may lead out of it. Other links are copied as links.
  The broker follows none, and runs nothing on the files, git included. `bad-input` comes before
  any busy answer, so the same spawn is not worth a retry. A host with less than 1 GiB left beside
  the input, at the start or while it copies, or an I/O error, is a `runtime-error` instead: the
  input is not at fault.
- **Modes.** The copy is its owner's only (`input/` is `0700`), and nothing in it is open to more
  than its source was: a `0600` file stays `0600`. Only write access for group and others is
  dropped, and the owner may always read and write.
- **Yours stays yours.** The broker only reads `input_root`. Destroy archives or removes the copy
  with the workspace; delete your directory when you no longer need it. The copy counts towards the
  workspace archive's size. An agent restored from that archive gets `input/` as ordinary files,
  which it can change.
- **Who can name what.** Anyone who may spawn from the template may name any directory under its
  `input_root`, so give ssh callers that must not read each other's inputs a template and an
  `input_root` each. The manager and the chat page cannot name one. The copy lies in the tree, where
  the manager can read it, but not change it.
- **The content is not trusted.** An agent that reads a checkout reads what its author wrote,
  `CLAUDE.md` files included. Pair an input you do not trust with `egress: closed` and few grants.

### Sharing a cache between jobs

A template's `cache` gives each of its agents and runs a directory of the tree read-only, such as a
module cache that every job of a template `ci` reads instead of downloading again:

```yaml
templates:
  - name: ci
    kind: command
    command: [go, test, ./...]
    max_runtime: 1h
    dir_root: runs
    resources: {memory: 4GiB}
    max_instances: 4
    max_running: 2
    cache:
      - {host: caches/go-mod, path: /cache/go-mod}
```

- **The trust rule.** Only trusted code on the host writes a cache: a job of your own that fills
  `caches/go-mod` in the tree, on a timer or before you spawn. Once the manager holds the cache
  read-only (see *adding one*), no agent, run, worker or manager can write it, so every run reads
  what that job wrote and nothing a run left behind. Do not make it the output of a run, and do not
  fill it from a workspace an agent writes.
- **What a run gets.** The directory at `/cache/go-mod`, mounted read-only from outside the
  container: a write fails (`Read-only file system`). Point the tool at it from the image or the
  command (an environment variable or a flag of the tool), and check the tool can read a cache it
  cannot write; one that cannot needs a copy in the workspace.
- **Adding one.** In this order, so the cache is never filled while the manager can write it:
  1. Add the entry, and create the directory in the tree as a real, empty directory, outside every
     worker `dir` and `dir_root` (the manager does not start without it).
  2. Run `lever apply`. It restarts the broker, which refuses to start a run or agent of a
     template with a cache until the manager holds it read-only.
  3. Restart the manager (`lever stop && lever start`), which then mounts the cache read-only.
  4. Run `lever doctor` and check the *manager read-only paths* row is green.
  5. Only then empty the directory and fill it from the host. Content written in it before the
     manager held it read-only is not trusted: the manager could have written it. An existing
     directory you turn into a cache follows the same steps, and is emptied at step 5.
- **Updating it.** Change the contents in place (write each file under a temporary name and rename
  it in), never the directory itself: a mount stays on the directory that existed at the start, so
  a replaced one leaves the manager on the old one, and doctor's *manager read-only paths* row
  fails until it restarts. Never hard-link a file into a cache; copy it. Lever looks for hard links
  that leave a cache only when it creates the manager (a first `lever start`, or `lever start --fresh`),
  not at each restart, and that walk reads every file, so it is slow on a large cache.
- **Changing or dropping one.** An agent's mounts are fixed when it is spawned, so a changed cache
  reaches new agents and runs only. A dropped cache stays mounted in the agents and runs that hold
  it until they stop; the broker refuses to resume an agent whose record holds a cache mount the
  config no longer has.
- **What is refused.** A cache outside the tree, reached through a symbolic link, or overlapping a
  workspace, a shared folder, `manager.read_only`, lever's own directories or another template's
  cache (the same directory may serve several templates); a missing one, at the manager's start and
  at each spawn or resume; and, when lever creates the manager, a file in it with a hard link
  outside it, through which an agent could change it. See the [reference](/reference/config/#templates).

### Spawning over ssh

Give the caller its own ssh key, and add it to the host user's `~/.ssh/authorized_keys` with a
forced command, so the key runs `lever agent remote-verb` whatever the caller asks for:

```text
restrict,command="/usr/local/bin/lever agent remote-verb --config /srv/lever/lever.yaml --templates session --as scheduler" ssh-ed25519 AAAA... scheduler
```

- `restrict` turns off the terminal, forwarding and the user's `~/.ssh/rc` for this key.
- `--templates` lists the templates this key may spawn from.
- `--as` names the caller. Its agents are recorded as created by `ssh:scheduler`; give each key its
  own name.
- `--config` is the instance's `lever.yaml`, because a forced command starts in the home directory.
- `--allow-attach` (off by default) lets the key attach a terminal to the agents it spawned (below).
  A key for a program, such as a scheduler, never has it.

**Attaching a terminal.** A person at their own machine can work in an agent's own tmux, with typing
and scrollback, as `lever attach` does on the host:

```text
restrict,pty,command="/usr/local/bin/lever agent remote-verb --config /srv/lever/lever.yaml --templates session --as me --allow-attach" ssh-ed25519 AAAA... me
```

```sh
ssh -t lever-host attach s-k3f7qa                  # or: attach s-k3f7qa --detach-others
```

The entry needs the `pty` option next to `restrict` (which turns the terminal off), the flag
`--allow-attach`, and a client that asks for a terminal (`ssh -t`); without one, `attach` is refused. It
joins the same tmux session `lever attach` joins, with the terminal's size, and passes resizes
through. Detach with tmux's detach key or close ssh: the agent keeps running. It works for the agents
that key spawned, from its `--templates`; a command run is refused (`command-run`). An agent that is
not running is refused (`not-running`): resume it first, `attach` never resumes. `--detach-others`
detaches the other terminals first, as on the host. Each attach and its end go to the broker's audit
log with the key's name. Anyone who attaches has full control of the agent, and the agent controls
its tmux: it can draw a false prompt, as in the [web terminal](/remote-access/#the-terminal). Never
type a secret into it.

The caller then sends one of these commands. The brief of a spawn goes on stdin, at most 96 KiB,
and is the agent's task as typed.

```console
$ ssh lever-host spawn session --memory 8GiB PR 412: fix the flaky test < brief.md
{"name":"s-k3f7qa","template":"session","label":"PR 412: fix the flaky test","memory":"8GiB","ok":true,"phase":"running","exit":0}
$ ssh lever-host list
{"ok":true,"templates":[{"name":"session","max_instances":8,"max_running":2,"instances":1,"running":1,"memory_sizes":["4GiB","8GiB","14GiB"],"memory_default":"4GiB","egress":"closed"}],"agents":[...],"memory":{"budget_bytes":32212254720,"used_bytes":8589934592,"free_bytes":23622320128}}
$ ssh lever-host suspend s-k3f7qa < /dev/null     # and resume
$ ssh lever-host destroy s-k3f7qa --stop < /dev/null
$ ssh lever-host archives < /dev/null
{"ok":true,"archives":[{"name":"s-k3f7qa","template":"session","label":"PR 412: fix the flaky test","destroyed_at":"...","workspace_bytes":81920,"transcript_bytes":40960,"restorable":true}]}
$ ssh lever-host restore s-k3f7qa --memory 16GiB < /dev/null
{"name":"s-p2xm4d","template":"session","memory":"16GiB","ok":true,"phase":"running","restored_from":"s-k3f7qa","exit":0}
$ ssh lever-host archive-delete s-k3f7qa < /dev/null
```

The whole grammar is `spawn TEMPLATE [--memory SIZE] [--budget TOKENS] [--obtain TOOL.OP[,TOOL.OP...]] [--input NAME] [LABEL...]`,
`destroy NAME [--stop]`, `suspend NAME`, `resume NAME`, `list [--json]`, `archives [--json]`,
`restore NAME [--memory SIZE] [LABEL...]`, `archive-delete NAME`, `update NAME`, `attach NAME [--detach-others]` (a key with `--allow-attach` only, on a terminal) and `fetch NAME`. Each answer but a
fetch's is one JSON line, with `ok`, and on a refusal
`reason`, `error` and `exit` (the process exits with the same code, as `lever agent` does). A
refusal's `error` is a fixed sentence per reason: the broker's own text, which can name other
agents and host paths, stays in its audit log. Words
are split on spaces only, the label is the words after the template, and any tab, newline, control
or formatting character refuses the whole command. `--memory SIZE` must come right after the
template, as a number and `MiB` or `GiB` (`8GiB`), and be one of the template's `memory_sizes`
(`bad-memory` otherwise); without it the spawn gets the template's default. A spawn or resume the
memory budget has no room for is refused with `memory-busy`. `list` gives each agent's `memory`
and `memory_bytes`, each template's `memory_sizes` and `memory_default`, and the instance's
`memory` totals (counted over every agent, the key's or not; absent with no budget), and each
template's and agent's `egress` (`closed` or `open`, and for an agent `unproven`). It also gives
each agent's `waiting_since` (while it waits at its prompt, as the broker last saw it; the agent
reports its own activity, so take it as a hint that it has finished) and, for a template with
`max_runtime`, its `deadline` and `on_deadline` (the broker's own record). A start or resume past
the deadline is refused with `past-deadline`. For a live agent, `list --json` also gives
`report: true` once `results/report.json` is a regular file in a real `results/` directory.
Nothing the caller sends reaches a shell or a flag.

`--obtain` grants the new agent only some of its template's `obtain`, named `tool.op` as the
template lists them (`--obtain web.search,github.read`); an entry the template does not grant is
refused with `bad-obtain`. `--obtain none` grants none of the template's grants (the model grant is kept), and leaving `--obtain` out grants all of them; the choice, empty or not, is kept in the record across a broker restart and a restore. The choice is kept in the agent's record: a broker restart keeps it, and
a restore of the agent keeps it too (a grant the template has since dropped stays dropped). So one
template can serve runs that need different tools. It narrows `obtain` only: the template's
`delegate` grants are unchanged. The agent keeps the `llm.generate` grant
lever adds for its model calls whatever `--obtain` names (naming it too is harmless).

`--input NAME` gives the new agent a copy of the directory `NAME` under the template's `input_root`
([above](#giving-an-agent-an-input)), and comes after `--memory` and `--obtain` and before the label.
Written anywhere else, or as `--input=NAME`, it refuses the command, so a spawn never silently goes
without its input. A missing or unsafe one is refused with `bad-input`, and nothing is created.
`list --json` gives `takes_input: true` for a template with an `input_root`, and each agent's `input`.

`tail NAME [--lines N]` prints the last rows of a running agent's screen as plain text (default 40 rows,
at most 200), for a page that shows a job's latest output. The text is the agent's own and is never
interpreted: every escape and control character is removed, and the answer is cut to 32 KiB. A key may
tail only the agents it spawned, 30 times a minute (`rate-limited`); an agent that is not running is
`not-running`. A refusal is one JSON line, as for every verb.

`fetch NAME` writes a tar of the agent's `results/` directory to stdout: of a live agent from its
workspace, of a destroyed one from its workspace archive (with `on_destroy: archive`). It sends
directories and regular files only, never a link, at most 64 MiB, 10,000 entries and 16 levels
(`results-too-large`), every skipped name counting; no `results/` is `no-results`. A key may fetch
10 times a minute (`rate-limited`). A refusal before the tar is one JSON line as for every verb; a
stream the broker cuts short (past 5 minutes, or a file the agent changed meanwhile) breaks the
connection, and the command exits non-zero. Results come back with no credential of the
agent's and nothing the agent pushes:

```console
$ ssh lever-host fetch s-k3f7qa < /dev/null > results.tar
```

What the key may do:

- spawn from the listed templates only, at most 4 a minute and 200 in a day, counted apart from
  the manager and from other keys (the counts live in the broker, so `lever reload` resets them);
- list the listed templates, with counts that include every agent of the template, and the live
  agents it spawned, and nothing else;
- suspend, resume and destroy only the agents it spawned, from a template still listed. A destroy
  always backs up the conversation;
- list, restore and delete only the archives of agents it spawned, from a template still listed. A
  restore goes into the old agent's template, counts as a spawn (the same caps, rate limits and
  memory budget) and is recorded as the key's; it keeps the old label unless one is given;
- fetch the results of only the agents it spawned, live or destroyed, from a template still listed;
- read the token usage (`usage [--since 7d]`) of only the agents it spawned, from a template still
  listed: what the usage ledger recorded for their calls through `/llm`, by agent;
- run at most 4 commands at once, each for at most 10 minutes.

The key works through the broker's operator socket, on the host. Within those bounds it acts with
the operator's authority. The broker checks again that an agent or archive is the key's before a
suspend, resume, destroy, restore or archive delete, and its audit log names the key (`ssh:scheduler`) for each of those and each
spawn. A command the wrapper refuses itself (a bad command, a template or agent that is not the
key's) never reaches the broker. Revoke the key
by removing its line from `authorized_keys`; the agents it spawned stay until you destroy them.

### Command runs

A template of `kind: command` spawns no agent: each instance runs the template's `command` once,
with no Claude, and Lever records how it ended. It is meant for a gate, such as a project's tests
before a merge, that must not take an agent's word for the result:

```yaml
templates:
  - name: gate
    kind: command
    command: [sh, -c, "make test"]
    image: registry.example/ci-runner:2026-12   # holds the project's toolchain
    prefix: g
    dir_root: gates
    input_root: ~/gate-inputs   # the caller puts the checkout here first
    resources: {memory: 4GiB, cpu: "2"}
    max_instances: 8
    max_running: 2
    max_runtime: 30m            # required: the run's hard bound
    # egress unset: closed, it reaches nothing, the broker included
    on_destroy: {workspace: archive}
```

```console
$ ssh lever-host spawn gate --input pr-412 PR 412 < /dev/null
{"name":"g-k3f7qa","template":"gate","label":"PR 412","ok":true,"phase":"running","input":"pr-412","egress":"closed","exit":0}
$ ssh lever-host list --json < /dev/null
{"ok":true,...,"agents":[{"name":"g-k3f7qa","template":"gate","state":"active","phase":"finished",...,"kind":"command","run":{"result":"failed","exit_code":2,"ended_by":"exit","finished_at":"2026-12-15T10:05:00Z"}}]}
$ ssh lever-host fetch g-k3f7qa < /dev/null > run.tar     # lever-run/output.log, and results/ if it wrote one
$ ssh lever-host destroy g-k3f7qa < /dev/null
```

- **What runs.** The template's `command` (only `lever.yaml` sets it), in `/workspace`, as uid 1000
  with `HOME=/home/lever` and the `PATH` agents get, under podman's own init (`--init`: catatonit), with
  the image's entrypoint cleared, every capability dropped, `no-new-privileges`, and the template's
  memory and CPU limits. Its workspace is mounted read-write and its input, when it has one,
  read-only at `/workspace/input`. It gets no credential, no ticket, no broker identity, no skill and
  none of an agent's environment. A spawn takes no task (remote-verb: send nothing on stdin), no
  `--obtain`, and needs `--input` when the template has an `input_root`.
- **Egress.** Unset or `closed` runs it with no network at all (`--network none`): before it
  starts, Lever reads the container's interfaces and refuses to start one that has any but
  loopback. It needs no broker port, since a run talks to nothing. `open` (a run that fetches its
  dependencies, say): the instance's egress, as for agents. Unlike an agent template's, a command
  template's unset egress does not follow the instance's.
- **The result is Lever's.** The host reads the container's state from podman once it has ended,
  and the exit status of `podman start --attach`, which the attach writes beside the output once the
  stream has ended: `result` is `passed` only when both say 0, else `failed` or `unknown`;
  `ended_by` is `exit` (its own exit status), `signal` (status 129-192: 128 + a signal; a command
  can also exit with such a status itself), `oom` (the kernel killed it for memory; the result then carries `limit_bytes`, the container's memory limit, and no peak: the container's cgroup ends with it, and an OOM kill means the peak reached the limit), `deadline`
  (past `max_runtime`), `stopped` (destroyed or `lever stop` while it ran, or a `podman stop` from
  outside Lever when podman tells so) or `lost` (`unknown`: the VM restarted, the container
  vanished, the start never completed, the attach recorded no status within 30 seconds of the end,
  or the two statuses disagree). A VM restart is told by the guest's boot id and pid 1's start
  time, so the restart of an OrbStack machine, whose kernel keeps running, counts too. `exit_code` is given for `exit`, `signal` and a nonzero `oom`. `finished_at`
  is podman's finish time; for `lost`, when Lever noticed. Nothing the command writes is read for
  the result. The result proves only that the configured command exited 0: code in the repository
  that the command runs (a test script, a Makefile) decides that status, so pass a reviewed or
  trusted checkout, or a command that does not trust it.
- **Once, never twice.** A run is started exactly once. A broker restart while it runs changes
  nothing: the next list or the minute pass reads its result. A VM restart, or `lever start` after a
  crash, ends it as `unknown` (`lost`), never as passed, and never starts it again. `lever stop`
  stops a running one (`stopped`). Suspend, resume, start, restart, recycle, new-session, messages,
  the web terminal, rooms, delegation and restore are refused (`command-run`), at load or at the
  verb; the manager cannot spawn one.
- **Output.** podman's attach copies the command's stdout and stderr, merged, into the VM outside
  the container, where the command cannot rewrite it afterwards. Lever keeps the first and the last
  1 MiB and marks the cut (`[lever cut the output here: ...]`). `fetch` returns it as
  `lever-run/output.log` (a name nothing in `results/` can take), beside `results/` when the run
  left one. The output is always sent: it does not count against the fetch limits, and `results/`
  past them is left out, with `lever-run/results-not-sent` saying why. The tail is written once the
  stream ends: read while the run goes on, the output is its first 1 MiB so far, followed by a Lever
  note saying so; read just after the end, the fetch waits up to 10 seconds for the tail, and
  without it ends the head with `[lever: the end of the output was not captured]`. A run with no
  output kept fetches as `lever-run/output-not-kept`. Treat the output as untrusted text. Destroy,
  whatever `on_destroy` says, keeps it as `output.log` in the run's archive directory, and a fetch
  of the destroyed run returns it from there; a fetch during the destroy is refused (`busy`).
- **Processes.** The command's processes live in its container: when the command exits, the
  container ends and takes any process it left behind with it. At the deadline podman kills it; a
  destroy or `lever stop` sends SIGTERM, then SIGKILL 10 seconds later.
- **Lifetime.** A finished run frees its `max_running` slot and memory at once, but stays listed,
  with its result, and fetchable until you destroy it; it counts against `max_instances` until then.
  Its deadline is enforced by podman (`--timeout`) even with the broker down, and by the broker's
  minute pass.

## Driving workers from a host program

A program on the host (a job runner, a cron script) can drive long-lived workers without the
manager. Everything goes through the broker's operator socket, which only the host user can reach,
so it gives no agent anything new:

- `lever worker list --json` shows each declared worker's phase, activity, container and whether it
  is idle at its prompt (`idle_at_prompt`: `true`, `false`, or `null` when the record doesn't
  settle it). The phase comes from the worker's runtime record and podman's own list, and the
  container status is podman's. The activity is the worker's word, not lever's (its hooks and its
  `report_status` calls set it): use it to pace work, never to decide anything that matters for
  security.
- `lever worker start NAME [--task-file F]` brings a worker up and waits until it is live: a worker
  with no record is created with the task in `F`, else its `task_file` from the config; an existing
  record is resumed; a running worker is left alone.
- `lever worker resume NAME` brings a worker that is not running back up and waits until it is live.
  Run it after `lever stop` and `lever start` (which resumes the manager, not the workers), or whenever
  a send is refused with exit `9`. The messages queued for the worker go out once it is live. It is a no-op for a running worker. It does not start a worker
  that has no record (exit `8`): `lever worker start` does.
- `lever worker watch NAME [--json]` prints the worker's events from the broker's event log as
  they come: what it reports with `report_status` and what lever saw happen to it (`ERROR`,
  `DELETED`, `DELIVERY_FAILED`). Each is the worker's own report, so a completion is a
  trigger to go and look at its work (its workspace, its tests), never the result itself. Start the
  watch before the work, since it shows only events from then on.
- `lever msg send "…" --to NAME` gives a worker its next piece of work. The worker verifies it as
  an `operator-note`. To a worker that is not running the note is queued and goes out when it next
  runs (`--wake` resumes it to deliver now); exit `9` means nothing was sent or queued (no record,
  or a full queue).
- `lever worker recycle NAME [--task-file F]` discards a worker's record and starts it fresh (any
  declared worker: `recyclable: true` is only the manager's authority), for a slot that needs a
  fresh context; the workspace is kept and the conversation is lost. `lever worker suspend NAME` and
  `lever worker stop NAME` take a worker down.
- `lever worker new-session NAME [--task-file F]` keeps the worker's record and workspace and drops
  its conversation, for a long-lived worker whose context is full or stale: the broker stops it,
  then resumes the stopped record in a new session with the task in `F`, else its `task_file`.
  Every check runs before the stop, so a refusal changes nothing. The old conversation is not backed
  up. A message can't do this: lever never lets a message become a slash command such as `/clear`.
- `lever worker session switch NAME SESSION` puts a worker on a named session, for one worker that
  serves many conversations; see [named worker sessions](#named-worker-sessions).

Each verb but `new-session` is the manager's own (`lever-manager agent start`, `resume`, `recycle`,
`suspend`, `stop`) run with the operator as the actor, and `new-session` is a stop and a resume: the
same per-worker lock, the same checks, the same running-worker cap, and one recycle a minute per
worker, a count you and the manager share. The broker's audit log names the operator
(`caller=operator`).

### Named worker sessions

A long-lived worker can keep one Claude session per conversation and move between them, each with
its whole history: its turns, tool calls and their results, as Claude recorded them. A program
that serves many conversations through one worker switches it to the conversation's session before
it sends the next message:

```console
$ lever worker session switch regs search-41      # saves the session it was on, continues search-41
worker regs is running on session search-41.
$ lever msg send "the follow-up question" --to regs
$ lever worker session list regs
SESSION    ACTIVE  SAVED             FILES  SIZE
search-40          2026-11-30 15:02  3      1.2 MiB
search-41  yes     2026-11-30 14:51  2      880 KiB
default            2026-11-30 14:40  1      12 KiB
$ lever worker session export regs search-40 > search-40.jsonl   # the transcript, for an audit
```

- **Names** are 1 to 64 lower-case letters, digits, `.`, `_` or `-`.
- **A switch** suspends the worker (and, whatever its phase reads, waits until podman shows its
  container down: the phase is the worker's own word), saves the session it is on to the host (the
  conversation it had before its first switch is saved as `default`), and puts the session it goes
  to alone in its home. A stored session is continued (the suspended record resumes with `claude --continue`,
  which takes the only transcript there); a new name starts a new session from an empty home, with
  the `--task-file` task, else the worker's `task_file`, as `new-session` does; with neither,
  Claude waits at its prompt for a message and the session has no transcript yet. It takes 10 to 30
  seconds, like `new-session`, and a long resumed session re-reads its history (compaction bounds
  it as usual).
- **What a switch separates, and what it does not.** The sessions' records are kept apart: a stored
  session can change only while it is the active one. The worker is not: its workspace, settings
  and `CLAUDE.md`, its `~/.claude.json`, and lever's message queue for it are shared by every session. A host
  program serving untrusted readers should switch before it sends, and give the worker nothing worth
  taking.
- **Queued messages.** While messages wait for the worker, a switch is refused (`messages-queued`):
  they were sent to the conversation it is on, and the next one would get them. Let the worker take them
  first, or pass `--with-queued` (`"with_queued": true` on the socket) to hand them to the session it goes
  to. The count is read at the start of the switch: a message sent while it runs reaches the new session.
  So does a chat post on its way to the running worker at that moment. A stopped worker's messages do not
  refuse it, as its conversation ended with the stop. **New conversation** on the chat page is not
  refused: it says how many messages the new conversation gets, and asks first.
- **Only the active session is in the worker's home.** The others are in
  `.lever-state/worker-sessions/<worker>/sessions/<session>/` (0700 directories, 0600 files, outside
  the tree, never read through a link), the newest two saves of each. A worker can write anything in
  its home, so if every session were there, text in one conversation (a reader's prompt injection)
  could have it edit another conversation's record. A switch also clears Claude's per-session state
  beside the transcripts (session records, todos, file history, session env, plans, tasks, the
  prompt history, the paste cache, shell snapshots), so none of the session left stays in
  `~/.claude`; `/rewind` checkpoints do not survive a switch.
- **Failures fail closed.** Every check runs before the suspend. A capture, save or install that
  fails leaves the worker suspended on the session it was on, never running it there again: the
  switch was asked for because the next message is another conversation's, and a hostile session
  could make itself unsaveable to keep the worker. Send nothing until a switch succeeds;
  `lever worker resume NAME` continues the old session. A switch
  that failed part way through the install leaves the worker suspended; the next switch saves what
  its home holds as a session of its own, `recovered-<time>`, never over a stored one. A purge or
  recycle gives the worker a fresh home, and its new conversation is saved as `recycled-<time>`.
- **Switching to the session it is on** changes nothing while the worker runs, and continues it
  when it is suspended.
- **A stopped worker** can switch only to a new session: a stopped record resumes in a new session,
  never a stored one. `lever worker resume NAME` first.
- **Limits**, per worker in `lever.yaml`:

  ```yaml
  workers:
    - name: regs
      sessions:
        max_sessions: 500   # a new session past this is refused (session-limit)
        max_size: 256MiB    # leaving a session larger than this (compressed) is refused; it stays on
        max_total: 20GiB    # a switch whose save would take all the worker's sessions past this is refused
        expiry: 720h        # a session not saved for this long is deleted at the next switch
  ```

  These are the defaults. Delete sessions you no longer need with `lever worker session delete NAME
  SESSION` (not the active one). `lever doctor`'s *worker sessions* row shows each worker's session,
  count and disk use, warns near `max_total`, and fails when the store is not private. `max_total`
  counts every save on disk (two of each session at most), `recovered-` and `recycled-` sessions
  too. A worker already past it is refused before anything changes (`session-total`); when only the
  session being left is too big for the room left, the worker stays suspended on it.
- `export` writes the newest save: for the active session, the state at its last switch away. It
  refuses a terminal (the transcript is the agent's bytes) and a session of more than 1000
  transcripts.
- **From a host program.** The operator socket (`.lever-state/operator.sock`, 0600) serves the same
  verbs as POSTs with a JSON body: `/operator/worker/session/switch` and `delete`
  (`{"worker", "session"}`, and for a switch `"task"`, for a new session, and `"with_queued"`), `list` (`{"worker"}`, answering
  `{"worker", "sessions": [...]}` as `list --json`), and `export` (`{"worker", "session"}`,
  answering the transcript as `application/x-ndjson`, or with `"archive": true` the stored gzip
  tar). Refusals carry the reason in `X-Lever-Reason`, as for the other worker verbs.

To bring workers up with the instance, set `autostart: true` on them in `lever.yaml`. After the
manager is up, `lever start` and `lever apply` then resume or start each one (a `worker-autostart NAME`
step each), as `lever worker start NAME` with no `--task-file` would. A worker that doesn't come up
is a warning naming it and the command to retry; the bring-up still succeeds. Note that this also
brings back a worker you stopped with `lever worker stop`.

Branch on exit codes or on `--json`'s `reason`, never on the text
([the exit codes](/reference/cli/#lever-worker-exit-codes)). A typical loop:

```sh
lever worker start fwK --json || exit $?    # 75: busy, try again later; 10: fix the cause
lever msg send "job 42 ready at jobs/42" --to fwK
```

Two things to know about sends:

- The worker reads a message as its next turn. A worker in the middle of a turn gets the text typed
  into Claude Code's input, where it waits until the turn ends.
- Lever pastes each message into the worker's tmux pane on its own, one at a time per worker, after
  Claude is ready. Two messages sent while a turn runs both wait in the input and arrive as one
  turn; each keeps its own marker and ref, and the worker's verify returns one entry per note, so
  none is lost. Space notes out if each should be its own turn. A delivery whose outcome is unknown
  (it may have been pasted) is never retried, so a message is never pasted twice. Every failed
  delivery adds a `DELIVERY_FAILED` line to the worker's event log.

The remote chat page wakes a worker through the same `/operator/worker/resume` route, with a `for`
object naming the worker, the chat login and its tier: then the narrower rules apply (only a
suspended or stopped worker, and a stopped one only for the operator's own login). A host program
never sets `for`.

### Messages between agents travel through chat

A message from one agent to another (`lever-manager msg send`) is a post in a room they share,
stored on the chat server before it is delivered. There is one path: while chat is off (the chat
server is down or restarting, or the state directory is inside the tree) such a send is refused
with "chat is unavailable" and nothing is sent, the manager's messages to its workers included.
`lever doctor` names it in its `chat` row. Your own host notes (`lever msg send`) and an agent's
note to itself do not use chat. A note to itself is still checked as a post: its text (400 `empty`,
`bad-text` or `too-long`) and the agent's hourly budgets ([limits](/remote-access/#verified-web-chat)), 429
`rate` once they are used up; it counts once it is accepted. The broker writes the audit line of a
refused send at most once every 10 minutes for one agent and cause, with a count.

### Messages to an agent that is not running

A message to an agent that is suspended (by you, the manager or its template's `idle_suspend`),
stopped, or in any phase but running is queued by the broker, not refused. This holds for
`lever-manager msg send` from any agent and for `lever msg send`; the answer says `Queued for
NAME, not delivered`, the phase and how many messages wait. A recipient with no record is still
refused: start it first.

- **Delivery.** The queued messages go out in order on the agent's next start, resume or wake
  through lever (`lever worker resume`, `lever-manager agent resume`, a chat-page wake), and within
  30 seconds of it running again by any other way (`lever start` for the manager, a re-enrol bounce).
  Each is sent as a live send would be: the same marker, the same handling of the sender's text,
  and a host record written at delivery, so the recipient's `message_verify` names the sender's own
  kind. Under the marker lever adds `[lever: sent at TIME, queued while you were suspended]` (or
  `stopped`, or `not running`). A live send made in the 30 seconds before a queue drains can arrive
  before the older queued messages.
- **Messages an agent was not sent.** A message addressed to others in a room reaches only them. The next
  message lever delivers there to an agent that missed some says so on a line of its own, once for each gap:
  `[lever: you were not sent 3 earlier messages in this room; chat_history shows what was said]`. It counts
  what `chat_history` would show the agent, back to the last message it was sent or read, over the newest 50.
- **Waking.** `--wake` on either send also resumes the recipient to deliver now, in the background,
  when the sender may resume it (the operator any declared worker, the manager the workers it may
  drive; a worker may wake no one, and the manager is only ever brought back by `lever start`) and
  the running caps and memory budget let it start now. Otherwise the message stays queued and the
  answer says why. A wake that fails later leaves the message queued and tells the sender why.
- **Limits.** `broker.messaging.queue` sets `max_messages` (20), `max_bytes` (256 KiB of message
  text, at most 4 MiB) and `expiry` (7 days). The counts and bytes bound each of three pools of a
  recipient's queue: the operator's notes, the manager's messages, and every other agent's. So
  agents never fill a queue against the operator or the manager, and within the agents' pool one
  agent may hold at most half. The operator is told how many messages wait in all, the manager how
  many but the operator's notes, and any other agent how many of its own, never the others'; an
  agent refused for a full pool is told only that the queue is full. A full pool refuses the new
  message (`queue-full`) and queues nothing: refusing the new one keeps the older ones in order and
  never drops what a sender was told is queued.
- **What is dropped, and who is told.** A message is dropped, never delivered, when it expires,
  when its sender may no longer reach the recipient at delivery (revoked, removed, purged or recycled since, or a config
  change that removed the room they shared), when the recipient was destroyed, purged or recycled
  since (its queue is bound to that life of the name, not to the name), or when its send failed
  after it began, or was under way while the broker stopped (it may have arrived, so it is not sent
  twice; the messages behind it wait in order). A message sent whose file the broker could
  neither remove nor rename afterwards is removed later without a word by the same broker; after a
  broker restart it looks like an interrupted send, so it is dropped with the "may or may not have
  arrived" notice, and never sent again. The sender gets a
  `queue-notice` message saying which and why when it is running; the operator's notes, and notices
  to a sender that is not running, are in the broker's audit log only. A destroy drops the agent's
  queue; it is not kept in the agent's archive.
- **An agent that stops as the message goes out.** If the recipient stops after the broker reads
  it running and before the paste, the send fails and nothing is pasted.
- **Seeing it.** `lever msg list [--to NAME]` shows what is queued (an agent whose queue directory
  cannot be read, for example one no longer private, is named and left out, and the audit log says
  why); `lever worker list`, `lever agent
  list --json` and remote-verb `list --json` give each agent's `queued_messages`.

#### A question in the agent's terminal

Claude Code can wait for an answer in its terminal: a question at its start, one Claude asks, or a menu somebody
left open. A message pasted there would answer it, since its Enter takes the choice that is marked. So lever looks
at the agent's screen just before each delivery. Over a question it types nothing, and messages wait in the queue
as for an agent that is not running, with the phase `running-question`.

Lever also looks at the screen when Claude Code says that it asks something (its `Notification` hook, and a
`PreToolUse` hook for the tools `AskUserQuestion` and `ExitPlanMode`), so a question shows within seconds and with
no message sent. It looks again when the agent goes on, and every 30 seconds, and delivers what waited once the
question is gone. What the agent reports only makes lever look: the screen decides.

- `lever doctor`'s `agent questions` row looks at every running agent and names those with a question. The chat page
  marks the agent *waiting for an answer* and shows operators a bar over the message box, with a button that opens the
  terminal. An operator's device can get a [notification](/remote-access/#notifications).
- Answer it in the terminal: `lever attach [NAME]`, or the chat page's terminal.
- A contact's post, and a message from an agent of another instance, never wait in the queue: such a message is
  not delivered, and its state says so.
- A menu somebody opened by hand, such as `/model`, is not reported: lever finds it at the next message.
- Lever recognises a question by its screen: no message box, and a `❯` mark on one line of a list. A question that
  Claude Code draws in another way is not recognised.

The queue lives in the state directory (`message-queue/<agent>/`, 0700, one 0600 file per
message), outside the tree and every agent mount. With the state directory inside the tree there is
no queue and a send to an agent that is not running is refused with 409, as before.

## Where the logs are

All host-side state lives in `.lever-state/` at the instance root:

| File | What's in it | When to read it |
|---|---|---|
| `broker.log` | every capability decision — `allow`/`deny` with caller, tool, op, and the deny reason. Mint allows are a ledger line: the token `id`, the matched policy `rule` (`obtain:…`/`delegate:…`), `exp`, `epoch`, and any baked `constraints`. Gateway and LLM lines carry the same `id`, so a mint correlates with every later use — and denied use — of that token: `grep id=<id> .lever-state/broker.log`. (On deny lines the id is the token's *claimed* id — the signature was not necessarily valid.) | **first stop for any 403**: it names the difference between "no token attached", "not granted", and "revoked" |
| `broker.out.log` | the broker process's own stdout and stderr (startup, and Go's own lines) | broker won't start |
| `tool-logs/<tool>.log` | one file per supervised tool (its own stdout/stderr, not shared with the others, and the broker's lines about that tool: held back, or failed to start) | a specific tool misbehaves (never registered, crashed, or returned bad output) and you need forensics without other tools' output in the way |
| `broker.pid` | the daemonized broker's pid | `lever doctor` reads it for the alive check |
| `logs/bringup-<command>-<time>.jsonl` | one record per `lever apply`, `lever start` and `lever acceptance`: each step with its time and outcome, and for a failed step the log lines shown with it; the last 10 runs are kept | a bring-up was slow or failed and the terminal output is gone; `lever doctor`'s *last bring-up* row summarises the newest |

### The shape of a log line

Every lever process that runs unattended writes one line shape: slog's text form, with the time
in UTC to the millisecond, a level, the message, the process named in `component`, then
`key=value` fields. A value with a space or a quote is quoted.

```text
time=2026-10-12T13:00:00.000Z level=INFO msg=broker.decision component=broker op=request caller=hello decision=allow detail="" id=…
time=2026-10-12T13:00:01.250Z level=WARN msg="not starting the tool: …" component=broker tool=notes
time=2026-10-12T13:00:02.400Z level=ERROR msg="gateway: resolve broker URL: …" component=lever-agent cmd=gateway
```

The level is `INFO` for what happened (an audit decision is `INFO` whatever it decided), `WARN`
for a problem the process carries on through, and `ERROR` for a failure: an operation that did
not happen, or a process that exits. Lines Go itself writes (an HTTP server's TLS handshake
error, a proxy error) are `INFO` whatever they say.

| Component | Where its lines go |
|---|---|
| `broker` | `broker.log` (its decisions), `broker.out.log` (start-up, warnings, Go's own lines such as an HTTP server's TLS handshake error), and `tool-logs/<tool>.log` for a line about one tool (held back, failed to start), with `tool=<name>` |
| `lever-tool-<name>` (the tool's program, e.g. `lever-tool-db`) | `tool-logs/<tool>.log`, named after the tool in `lever.yaml`: the broker writes each supervised tool's output there |
| `remote-proxy` | `remote.log` |
| `lever-agent` | in the agent's container, with `cmd=<verb>`. In every agent, the manager included, `init` (PID 1), boot and the `gateway` and `renew` sidecars all write to the container's log (`podman logs`; see [an agent that did not start](#an-agent-that-did-not-start)). `serve-capability` writes to Claude Code's MCP server log |

A daemon that fails to start ends its file with the plain `Error: …` line `lever` prints. Files
written before 0.36.0 keep their old lines; `lever doctor` reads both.

Every line passes one redaction rule before it is written, in its message and in each field: an
env value in a `podman run` argv, Anthropic and GitHub tokens, a JWT, an
Authorization or `*-Token` header, a bearer token and a `--…secret`/`--…token`/`--…password`
flag value are masked (`***`). That is a backstop; lever does not log a credential on purpose. A
tool written with the captool SDK gets the same shape and masking from `captool.NewLogger`, and
captool masks its decision lines' `detail` whatever logger the tool passes.

**Audit lines** are records that you and your scripts parse, so their form does not change: the
`broker.decision` lines in `broker.log` (fields `op`, `caller`, `decision` and `detail`, in that
order, then the decision's own fields such as `id`, `rule` and `reason`), a tool's decision
lines (`captool.decision`, `github.push`, `github.<op>`) in its tool log, the
JSON-lines audits (`remote-audit.jsonl`, `directives.log`) and the ledgers.

What a person reads is not a log line but a message. `lever` prints on your terminal in one
form, `<who>: <text>`, and for a warning `<who>: warning: <text>`, where *who* is `lever`, `jail`
(the VM) or the bring-up step (`start-manager`, `load-image`). In an agent's container,
`lever-manager` prints its results and `Error: <text>` for the manager to read, and
`lever-agent`'s one-shot verbs (`request`, `delegate`, `call` and the Claude Code hooks) print
their result and, on a failure, `lever-agent: <text>`.

### Watching a bring-up

`lever apply`, `lever start` and `lever acceptance` list their steps as they run: the jail's
(start VM, guest hardening, guest state, packages and runtimes, egress firewall, nested
virt), then apply's numbered steps, then the manager's. *Guest state* reads, in two guest calls,
what the jail steps after it check; on a jail that is already provisioned those steps then say
*already provisioned*, *verified, unchanged* or *unchanged* instead of running (the firewall is
always compared rule for rule, never assumed). The first bring-up after a VM restart provisions in
full once. On a terminal one live line shows the running step, what it waits for
(Lima's boot stage, the manager start's stage) and its time; finished
steps scroll above it with their time and a note (*reused*, *already loaded*, *already loaded and warmed*, *already running*).
The run ends with its total and its slowest steps.

Some steps run alongside others. `broker-up` and every `load-image` (the load and the keep-id
warm-up, one image at a time) start with apply and run alongside each other;
`mint-manager-bootstrap` and the remote proxy wait for the broker, and `start-manager` waits for
the broker and every image. The live line shows the step in front and names the others in
brackets (`[1/5] broker-up (+ load-image …)`);
`plain` marks such a step's start with *alongside the next steps*. When a step running alongside
fails, its FAIL line and log tail print at once and the run stops after the step in front ends;
when the step in front fails, the steps alongside are stopped and listed as *skipped (stopped: an
earlier step failed)*; after Ctrl-C they read *stopped: the run was interrupted*. The error names every step that failed. `--progress` (or `LEVER_PROGRESS`) chooses the
output: `auto` (the default: the live line on a terminal, else `plain`), `plain` (a timestamped
line per step, and a *still running* line every 15 s for a long one), `json` (one JSON object per
event), `quiet` (the header, warnings and failures only).

When a step fails, the list shows the step, its time, and the last lines of the log that explains
it: `broker.out.log` for broker-up, `remote.log` for the remote proxy, Lima's `ha.stderr.log` for the VM start; credentials in those
lines are masked. An interrupted run (Ctrl-C) shows no tail.
The manager container's own log is never shown: it is the agent's word.

`LEVER_TRACE=1` adds a line for every external command lever runs (`limactl`, `podman`) with its time and exit code. Only the command's leading words are shown, up to the first flag,
assignment or anything that is not a plain word, so a flag value, an env value or a script never
appears.

Agent-side, `lever attach [name]` shows the full scrollback including every incoming message and
tool call. Run `lever doctor` first whenever anything looks wrong; every check prints a fix hint.

### Log rotation

The plain logs do not rotate on their own — on a long-running instance they grow without bound.
Rotate them with a `logrotate` drop-in (adjust the path to your instance):

```
# The audit trail: keep it longer than the rest.
/path/to/instance/.lever-state/broker.log
/path/to/instance/.lever-state/remote-audit.jsonl {
    monthly
    rotate 24
    copytruncate
    compress
    missingok
    notifempty
}

/path/to/instance/.lever-state/broker.out.log
/path/to/instance/.lever-state/remote.log
/path/to/instance/.lever-state/tool-logs/*.log {
    weekly
    rotate 8
    copytruncate
    compress
    missingok
    notifempty
}
```

`copytruncate` avoids restarting the broker, the remote proxy or the tools on rotation: each holds
its file open in append mode, so it keeps writing to the same (now-truncated) file. Name the files
rather than globbing `.lever-state/*.log`: the glob also matches `directives.log`, which lever
rotates itself (below).

### What lever writes, and what to retain

Everything is in `.lever-state/`, mode 0600. Two kinds of file differ in who bounds them:

| File | What it is | Bounded by |
|---|---|---|
| `broker.log` | the capability and messaging audit trail | **you** — unbounded |
| `instance-id.json` | this instance's id and the state directory it was made for (see [two instances on one host](#two-instances-on-one-host)); delete it only with the broker stopped | lever — written once |
| `remote-audit.jsonl` | one line per request the remote-access proxy allowed or denied (only with `remote:` configured) | **you** — unbounded |
| `broker.out.log`, `remote.log`, `tool-logs/<tool>.log` | process output of the broker, the remote proxy and each supervised tool | **you** — unbounded |
| `directives.log` | the operator-directive audit log (issued, delivered, consumed, revoked, and each denial) | lever — past 1 MiB it is renamed to `directives.log.1`, replacing the previous `.1` |
| `sent-ledger/` | the text of every message lever sent to an agent, one file per recipient and kind; `message_verify` reads it | lever — each file past 1 MiB moves to `<file>.1` |
| `chat-verified.jsonl` | which messages an agent has already verified (one use each) | lever — past 4 MiB it moves to `.1`, and only once the old `.1` is 48 h stale |
| `chat/store/` | the local [chat server](/chat-server/)'s store: every room's record and messages, with delivery states and read marks, one directory per room, and the files of its messages | lever — each room keeps its newest 4 to 8 MiB: past 4 MiB `log.jsonl` moves to `log.jsonl.1`, and older messages are dropped; [files](/chat-server/#files-on-the-server) go after 30 days |
| `chat/format`, `chat/chat.log`, `chat/child.json` | the chat state's format (`2`), the chat server child's log and its last state; on a hub with [wake commands](/hub/#waking-an-instance-that-sleeps) also `chat/wakes.json`, the last run of each | lever |
| `chat.sock`, `chat.sock.lock` | the local chat server's socket (0600) and the lock the broker holds while it runs; the broker is its only client | lever |
| `chat-records/own/`, `chat-records/joined/` | the signed records of this instance's rooms (the truth; the server holds a copy) and the last verified record of each room of another owner it reads | lever — at most 512 own rooms live and retired together (at most 256 retired); own deleted rooms kept 30 days, others' 7 days |
| `chat-records/offers.json` | the agents each pinned instance offered last, and when (names, labels and states) | lever — an instance no longer pinned is dropped |
| `chat-operator-seen.json` | the ids of other instances' messages counted as an operator's, so none is delivered twice | lever — each kept 20 minutes |
| `identity/` | the instance's identity: `identity.json` (its UUID and private key, 0600), its `lock`, `retired.json` (its retired public keys) and `pins.json` (the keys its config pinned for other instances); on a hub with `chat.serve`, `server/` (the chat server's key) | lever — changed only by the broker and `lever identity` |
| `sessions.jsonl` | each agent's last fresh session start | lever — past 1 MiB it moves to `.1` |
| `runtime/agents.json` (lock `runtime/agents.lock`) | the record of every worker and spawned agent: image, workspace, mounts, limits, model, auth mode, desired state, next start mode, and last reported activity. No secret. Phases are not stored: lever computes them from the record and `podman ps` | lever — one entry per agent; a file that does not parse stops the agent runtime and is never replaced |
| `runtime/instructions/<name>.md` | each worker's and spawned agent's standing instructions, written when its record is created | lever — removed with the record |
| `runtime/events.jsonl` (cursors `runtime/events.read.json`) | the event log of the workers and spawned agents: their `report_status` changes (`COMPLETED`, `WAITING_FOR_INPUT`, `BLOCKED`, `IDLE`) and lever's own (`ERROR`, `DELETED`, `DELIVERY_FAILED`); `msg list` and `lever worker watch` read it | lever — past 4 MiB it moves to `.1` |
| `runtime/locks/<name>.lock` | each agent's lifecycle lock | lever |
| `voice-models/` | the Whisper and speech models `lever voice fetch` downloaded when no whisper or tts tool names its own `-models` (point the tool's `-models` here); never audio, a transcript or read-aloud text | **you** — lever never removes a model; delete one you no longer use |

The files lever bounds keep **one** previous generation: the current file plus its `.1`, so at most
about 2 MiB each (8 MiB for `chat-verified.jsonl` and a room in `chat/store/`), and older lines
are gone. That is enough for
what lever reads them for (a message verifies for 24 hours), but it is not retention. Leave these
files to lever: do not point `logrotate` at them, since the broker reads both generations by name.

If you need the audit trail kept (who was allowed what, which directives were sent), the two things
to arrange yourself are the retention of `broker.log` and `remote-audit.jsonl` (the first stanza
above) and a copy of `directives.log` taken more often than it turns over — a nightly `cp` into
dated files is enough on any instance that does not send directives by the thousand. The ledgers
and the message store hold message **text**; ship them off the host only if you want that text
kept.

### The message store

`.lever-state/chat/store/` is where the local [chat server](/chat-server/) keeps every room: its
record, web chat, agents' `chat_send` posts and messages between agents. Each room is one directory,
named by a hash of the room's id. Directories are 0700 and files 0600. Only the chat server child of
the broker reads and writes it; the broker is its only client. With a central chat server the store is
on the hub instead.

- **Back it up** with the state directory, `identity/` and `chat-records/` included, from one moment:
  a store and records from different backups make rooms refuse posts until `lever identity records`
  takes a choice ([records after a restore](/chat-server/#records-after-a-restore)).
- **Retention.** Each room keeps its newest 4 to 8 MiB. Older messages are dropped at rotation.
  Deleting a room deletes its messages.
- **`lever doctor`** has a `message store` row: it fails when the directory is not yours, is
  writable by group or others, or is not a directory. Its `chat messages` row counts, among the
  newest rows of each room, the current, past, unverified and dropped ones; a room in the store with
  no record here fails it.
- **A room that left the config** (a contact removed, an agent dropped from its `agents:`, a renamed
  room) is retired: its agents and contacts leave it, and operators still read it. Past 256 retired
  rooms the one retired longest ago is deleted, with its history; `lever doctor`'s `chat rooms` row
  warns at 80 percent. Renaming a room in `lever.yaml` makes a new, empty room.
- With the state directory inside the tree there is no store and no web chat.

### Room records

`.lever-state/chat-records/own/` holds the signed record of each room this instance owns: standing
rooms (from config), rooms made on the chat page ([rooms made on the
page](/remote-access/#rooms-made-on-the-page)) and retired ones. A record is written here first, by a
new file and a rename, and then put on the chat server; at every start and reconnect the broker puts
again what the server lacks. `chat-records/joined/` holds the last verified record of each room of
another owner the broker reads: it is the floor below which no older record is taken. Back both up
with the state directory.

- **`lever doctor`'s `chat rooms` row** counts the live, retired, page and deleted rooms. It fails on
  an own record that does not read (that room refuses every post) and on a chat server that holds a
  newer record than this directory ([records after a restore](/chat-server/#records-after-a-restore)).
- **A room in `lever.yaml` with a page room's name** hides the page room; `lever start` names it.

### The instance's identity

`.lever-state/identity/identity.json` (0600, in a 0700 directory) holds the instance's UUID and its
private key, made by the broker at its first start. The key signs every message and room record
([the chat system](/chat-server/#the-instances-identity)). Back it up with the state directory: with
another key this instance's rooms do not verify. `lever identity show` prints the instance's card and
fingerprint; `lever identity rotate`, `new`, `keep`, `records` and `pins --forget` run only with the
instance stopped; `lever identity pins` alone only prints, and works while it runs. `lever doctor`'s `chat keys` row proves the key files by size and mode.

- **A moved or copied state directory** turns chat off, and with it messages between agents:
  `lever identity keep` after a move or a restore, `lever identity new` for a copy.
- **A copy to the same path on another host is not detected.** Never run two copies of one state
  directory.

### The chat server child

The local chat server is a child of the broker (`lever broker chat`), restarted with a backoff of 1 s
to 30 s. `lever doctor`'s `chat server child` row shows it up, with its process and the number of
starts, or why it is down, and its `chat sandbox` row what confines it
([the sandbox](/chat-server/#the-sandbox-of-the-chat-server-child)). Its log is `chat/chat.log` in the
state directory. While it is down, chat and messages between agents are off.

### A central chat server that is down

With `chat.server` pointing at a [central server](/chat-server/#central), the instance's chat stops
while that server cannot be reached: nothing is posted or delivered, web chat answers 503, and
`lever-manager msg send` between agents (the manager's messages to its workers included) is refused
with "chat is unavailable". Agents keep running; queued messages wait. The broker tries again
every 1 to 30 s and never falls back to a local server. `lever doctor`'s `chat` row says when the
server last answered. To keep working without it, set `chat.server: local` and `lever apply`: the
broker puts this instance's room records on the local server, the rooms start empty there, and the
history stays on the central one. Rooms of other instances are not on the local server.

### Running under systemd or launchd

Lever ships **no unit file**, and it is not a service in the supervisor's sense.
`lever start --no-attach` (or `lever apply`) is a one-shot bring-up: it powers the jail on, starts the
broker (and the remote proxy) as **detached** host processes with their own pid
files, and returns. `lever stop` stops those host processes by pid, suspends the manager and the
running workers, and powers the jail off. Nothing restarts a broker that dies; the next `lever start`,
`apply` or `reload` starts one.

So do not wrap `lever broker serve` in a unit with a restart policy: `lever stop` and
`lever reload` stop the broker by its pid file and start their own, and a supervisor that brings it
straight back fights them. Log to the files above and rotate them; there is no journald output.

What a supervisor can usefully do is run the bring-up at boot and the stop at shutdown. The unit
below only wraps the two documented commands. It is an **untested example**, not a shipped or
supported file — check it on your host before relying on it:

```ini
# ~/.config/systemd/user/lever-myinstance.service   (example, untested)
[Unit]
Description=lever instance myinstance

[Service]
Type=oneshot
RemainAfterExit=yes
WorkingDirectory=/path/to/instance
ExecStart=/usr/local/bin/lever start --no-attach
ExecStop=/usr/local/bin/lever stop
TimeoutStartSec=15min

[Install]
WantedBy=default.target
```

Run it as the user that owns the instance (a user unit, with `loginctl enable-linger <user>` so it
starts without a login), with the same `PATH` your shell gives `lever` — the backend CLI
(`limactl`) must be on it. On macOS the same two
commands go in a LaunchAgent (`RunAtLoad`), in the user's session; OrbStack itself must be running
first.

A [hub with no jail](/hub/) is the exception: `lever hub serve` is one foreground service made for
a service manager (with `chat.serve`, its chat server runs as a child process), with its own unit in
that guide.

## Agent session heals

There are none to run. No agent holds a token that can expire under it, and an agent's phase
comes from its record and podman, not from the agent.

> **Never run `claude` in an agent container.** Use `lever attach` to see the session and
> `lever doctor` to check it. The operator skill gives the manager the same rule for its own
> container.

**Lima: the run user's uid.** The jail's rootless podman finds the agent containers only under
the run user's `XDG_RUNTIME_DIR`, which comes from that user's uid (1000 in a Lima guest).
`lever doctor` reads the jail run user's uid before it uses the jail, as `lever apply` and the
broker do (`lever worker purge` runs in the broker).

## Worker and spawned agent containers

Every agent, the manager included, is a plain podman container that Lever starts itself. Its first process is `lever-agent init`, which starts Claude in tmux.

- **The container** is named `<project>--<name>` and carries the labels `lever.instance`,
  `lever.agent`, `lever.record` and `lever.start`. Lever removes only containers with its
  instance label. Suspend and stop both remove the container, and every start creates a new one:
  a suspended agent continues its conversation at the next start (`claude --continue`), a stopped
  one starts a new one.
- **The home** is `~/.lever/agents/<project>/<name>/home` in the VM (the jail run user's home),
  mounted at `/home/lever`. It holds the conversation. A recycle, purge or destroy deletes a
  worker's; `lever start --fresh` deletes the manager's, after a conversation backup.
- **The records** are on the host, in `.lever-state/runtime/` (see
  [what lever writes](#what-lever-writes-and-what-to-retain)). A worker's image, workspace,
  mounts, limits, model and auth mode are fixed when its record is created; only a recycle (or
  purge, then start) changes them. A spawned agent's **image** has its own verb: after the
  template's `image` changes (or a Lever release changes the agent image), suspend each
  long-lived agent, run `lever agent update NAME` and resume it: it keeps its name, home,
  workspace and conversation and runs on the new image from then on (see
  [Moving a long-lived agent to a new image](#moving-a-long-lived-agent-to-a-new-image)). The manager's record is different: `lever start` and
  `lever apply` write the config into it before every start of a manager that is not running, so a
  config change reaches the manager at its next start (`lever stop && lever start`). The broker never
  writes the manager's shape: its heal resumes the record as it is. With the state directory
  inside the tree the manager could rewrite these records, so no agent runs at all: `lever start`,
  `lever apply` and the broker refuse with "the state directory (.lever-state, beside lever.yaml)
  is inside the tree, where the manager could rewrite the agent records (and agents could reach the
  chat store, so chat and messages between agents would be off); keep lever.yaml outside the
  tree". There is no
  operator socket then either, so the web chat page shows every agent's state as unknown.
- **The web page** reads the agents' states from the broker's operator socket
  (`GET /operator/agents/state`), and an operator follows an agent's screen on the live output
  stream (`GET /operator/agents/live` on the socket, `/lever/api/agents/{agent}/live` on the
  page): one fixed `tmux capture-pane` in the agent's container, one capture at a time for every
  watched agent, every 2 s while the text changes and every 5 s after 10 s without a change. A
  capture over 256 KiB is refused, not cut; every capture is cleaned before display. A login
  watches at most 4 agents at once, the instance 8.
- **Phases.** `lever worker list` (and doctor's *manager agent* row for the manager) reads
  `running`, `starting` (a container started under 2 minutes ago that is not running yet),
  `error` (it should run and does not: its container exited, died or is gone), `suspended` or
  `stopped`. A resume brings an agent in `error` back on the same conversation. The broker's event
  log gets an `ERROR` line when an agent enters `error`.
- **Activities** are `idle`, `working`, `waiting_for_input`, `blocked`, `completed` (from Claude
  Code's hooks and the agent's `report_status` calls) and `stalled` (working, and nothing heard for
  15 minutes), for the manager as for every other agent. `harness_error`, `quota_exhausted` and
  `degenerate_output` are not reported on Lever's runtime. Agent telemetry is off.
- **Attach** with `lever attach NAME`: it runs `podman exec -it --user lever <project>--<name> tmux
  attach -t lever` in the jail, for the manager too. No token is staged for it. The agent's tmux
  has no client of its own, so `--detach-others` detaches every other terminal, the chat page's
  [web terminals](/remote-access/#the-terminal) too (on Lima; OrbStack has none).

**What to back up.** For every agent, back up `.lever-state/runtime/` on the
host and `~/.lever/agents/` in the VM. Copy the homes with the agents suspended (`lever stop
--keep-vm`), so no agent writes its home during the copy.

### Moving a long-lived agent to a new image

A spawned agent runs on the image its record holds, the one its template named when it was
spawned. A template's new image (a toolchain update, a Lever release that changes the agent image
and its Jail ABI) therefore reaches an agent only when you move it. For each long-lived agent:

```sh
lever worker suspend NAME         # a running agent is refused
lever start                          # loads the template's image into the VM, if it is not there yet
lever agent update NAME           # or, over ssh: update NAME
lever worker resume NAME
```

`update` changes the record and nothing else: the agent keeps its name, home, workspace and
conversation, and its next start (`claude --continue`) is on the new image. It reads the image
from the template, never from the caller, keeps podman's id of the image it verified in the record (the container still starts from the
image name, so a tag moved after the update is what runs), and refuses a running agent (`not-suspended`), an agent
whose template is gone, and an image the VM does not hold (`image-not-loaded`). An ssh key may
update only agents it spawned.

**When the Jail ABI changed** you need not do this. An agent on an image built for another Jail ABI might start and then
not work, so its next resume, or the wake by a waiting message, first moves it to the image its
template (a worker: its config) names now, on its conversation. When that image was built for another ABI too, or is not
loaded, the agent is not started (`image-outdated`), its messages stay queued, and the answer says what
to rebuild. In the chat, a line in the room says that the agent was not started, and why in a few words. `lever doctor`'s *agent images* row names every agent on such an image, and the spawned
agents on another image than their template names.

### The agent's PATH

Every agent's `PATH` is fixed by Lever: `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin`.
An `ENV PATH` in a template's image is ignored, so a tool the image installs elsewhere (a version
manager's shims, a database's `bin` directory) is not found by name. Put the tool, or a link to
it, in `/usr/local/bin`, or have the image set `BASH_ENV` to a file that extends `PATH`, which
the shells an agent runs read.

### An agent that did not start

When an agent reads `error` right after a start, read its container's log in the jail. The
container is kept until the next start, resume or stop:

```sh
limactl shell lever-<name> podman logs <project>--<agent>   # or: orb -m lever-<name> podman logs …
```

The log holds `lever-agent init`'s own lines (`component=lever-agent cmd=init`), boot's, and the
sidecars'. It never holds the conversation. `podman ps -a --filter label=lever.agent=<agent>`
shows the exit code. For the manager, `lever start` and doctor's *manager agent* row print it with
a fixed hint ([a manager that died](#a-manager-that-died)):

| Exit | Meaning |
|---|---|
| `0` | a requested stop, or Claude exited 0 |
| `64` | `/run/lever/start.json` was missing or invalid: init never guesses how to start Claude |
| `65` | boot failed after 3 tries (enrolment with the broker, Claude Code's settings, MCP registration) |
| `66` | Claude's first-run state could not be written in the home |
| `67` | tmux did not start |
| `70` | Claude ended and left no readable exit status: the tmux server ended under it (a tmux crash, or a kill, usually the guest's OOM killer) |
| `137` | the container was killed (SIGKILL): the OOM killer, or `podman kill` |
| any other | Claude's own exit status |

Init never restarts Claude. When Claude exits, the container exits and the agent reads `error`
until it is resumed. The code is a hint, not proof: the agent can forge Claude's exit status.

### A manager that died

A manager whose container exited, was killed (the OOM killer, `podman kill`) or is gone reads
`error` at once. Nothing restarts it on its own; the broker logs one `ERROR` event. Run
`lever start`: it writes the config into the record and resumes the manager on its conversation.
Before the resume it prints the container's exit code and init's fixed hint, for example:

```text
start-manager: manager "lever" reads error: its container exited with code 70: the tmux server ended without Claude's status: a tmux crash or a kill, usually the guest's OOM killer (`sudo dmesg` in the guest; cores in /var/lib/lever/cores); resuming it on its conversation
```

The hints, by code:

| Code | Hint |
|---|---|
| `64` | the start file was missing or invalid (a Lever fault; run `lever doctor`) |
| `65` | enrolment or harness configuration failed (the broker is unreachable, or the ticket was spent); `lever start` stages a new ticket |
| `66` | Claude's first-run state could not be written (the home is not writable) |
| `67` | tmux did not start |
| `70` | the tmux server ended without Claude's status: a tmux crash or a kill, usually the guest's OOM killer (`sudo dmesg` in the guest; cores in `/var/lib/lever/cores`) |
| `137` | the container was killed (SIGKILL): the OOM killer, or `podman kill` |

Another code is printed with no hint. A container podman no longer lists (removed, or the guest
restarted) prints nothing: the record still reads `error`, and `lever start` resumes it the same way.
Doctor's *manager agent* row shows the same code and hint for a manager in `error`, with
`lever start` as the fix. When the manager dies during `lever start`'s own start gate, the error
(`came up, then died` or `did not come up`) ends with the same code and hint.

The code comes from the agent's side, so lever only uses it to pick one of these fixed strings.

## Manager settings applied at the next start

`lever start` and `lever apply` write the config into the manager's record before every start of a
manager that is not running: `manager.image`, `read_only`, `shared_folders`, `resources`,
`model`, the instructions, the skip-permissions switch and `nested_virt`. A running
manager is never changed: `lever apply` warns that the change waits for its next start. So a
change to any of them takes effect with `lever stop && lever start`, on the same conversation.
`--fresh` is not needed for it; use `--fresh` only for a clean home (below). The broker's own
heal of the manager resumes the record as it is.

- **`manager.read_only`** — the listed tree directories are read-only in the manager, and while
  the list is set every worker dir and the parents of each entry are pinned (bind-mounted over
  themselves). Keep host-run code (an operator CLI, scripts) under an entry. Adding or removing an
  entry, or a worker while the list is set, takes effect at the next start. Edit a protected
  directory in place: replacing it on the host (`rm -rf` and recreate, a rename deploy, a
  `git checkout` that removes it) leaves the running manager's read-only mount on the old
  directory until its next start. Before every start `lever start` checks that each entry is a real
  directory reached through no symbolic link, and fails naming the path otherwise. After every
  start lever reads the manager's mounts back from the guest kernel's mount table; on any
  mismatch, or a check that cannot run, it removes the container and the start fails. Doctor's
  `manager read-only paths` row checks every entry and pin of the running manager from the guest
  side (the kernel's mount table and the directory behind each mount), without running anything
  inside it. Details and limits: [`read_only`](/reference/config/#manager).
- **`nested_virt`** (Lima on an x86_64 Linux host) — gives the **manager** container `/dev/kvm`;
  workers do not get it, and spawned agents only from a template with its own `nested_virt`
  ([VMs in a template's agents](#vms-in-a-templates-agents)). `lever apply` checks the host's KVM `nested` module and
  installs the guest udev rule (`/dev/kvm` mode 0666); a jail VM created without `/dev/kvm` needs a
  recreate (`lever conversation backup`, `lever destroy`, `lever start`, `lever conversation restore`). Doctor's `nested virt` row
  checks the guest device and the manager's device. Lever passes the device as a bind of
  the guest's `/dev/kvm` to itself, after it checks that the guest's `/dev/kvm` is a character
  device and not a link. Turned on or off, it takes effect at the manager's next start; until
  then the row fails while a running manager still holds the device. See
  [`nested_virt`](/reference/config/#top-level).

## Start a new conversation

A long conversation fills the manager's context. To start the day clean, without recreating
anything:

```bash
lever conversation new
```

It backs the conversation up, then starts the manager again in a new Claude session on the same
record, in the same image, and the new session runs the manager's boot prompt, so the
manager opens with whatever that prompt asks for (a stand-up, an overview). The prompt is
`manager.prompt_file` as it is when the command runs, so an edit since the manager was created
takes effect without `lever start --fresh`. lever reads it before it changes anything: a prompt it
cannot read, or one over 96 KiB, stops the command with the manager untouched. With no
`prompt_file`, the new session starts with no task. A later `lever start` that has to start the
manager in a new session reads `prompt_file` again. It takes about as long as `lever stop` and `lever start` take for the manager alone. From
the phone, the [chat page](/remote-access/#the-buttons) has the same action.

What happens, in order:

1. lever reads the manager's record. A manager in the middle of a turn (it reports
   `working`) is left alone: the command says so and exits `5`. `--force` interrupts the turn.
   The record must be running or suspended. A turn that starts in the moment between this look
   and the suspend is interrupted, as any suspend interrupts it.
2. It suspends a running manager, so nothing writes the transcripts while they are copied, and
   backs up `~/.claude/projects` as [`lever conversation backup`](#the-managers-conversation-across---fresh)
   does (transcripts with no content are not saved, so they push no real backup out). **No backup, no new conversation:** if the backup fails, or lever cannot find the
   manager's home, the manager is resumed on its own conversation (one that was suspended before
   stays suspended) and nothing else changes.
3. It stops the record. Lever resumes a suspended record with `claude --continue` and starts a
   stopped one in a new session, so the stop is what ends the old session. The container is
   already gone after the suspend, so the stop is a write to the record. (The activity lever reads
   in step 1 is the manager's own report: a manager that lies can hold off a new conversation
   until `--force`. The suspend before the backup is lever's, and removes the container.) If lever
   can see that the stop did not land (the record still reads suspended), the manager is resumed
   on its old conversation; if it cannot tell, it starts nothing and says so.
4. It starts the record in a new session with the boot prompt, and runs the same checks as any
   resume of the manager (the read_only host check, the mount check after the start, then the wait
   for claude's session start). The new session is recorded for the contact gate as
   `lever start --fresh` records one; when the manager's lever skill cannot be read, it is recorded
   on no skill, and contacts cannot post to the manager until it next starts fresh.

From the stop on, the old session cannot be continued by a resume. If a later step fails, the
manager stays down, and the error names the backup: `lever start` starts the manager (in a new
session), and `lever conversation restore <id>` after that puts the old conversation back. A new
conversation is reversible the same way afterwards: `lever conversation restore` with the backup
it printed puts the old conversation back.

The old transcripts also stay in the manager's home (the new session is a new file beside them),
until Claude Code's own cleanup removes them. Each new conversation is one of the 10 backups lever
keeps.

A new conversation takes the instance's lifecycle lock, as every command that changes the instance
does ([the lifecycle lock](#the-lifecycle-lock)), and gives up after 20 minutes; to stop one
sooner, end the process the refusal names.

**Keep the manager's continuity in files.** A new conversation drops everything the manager only
held in its context. Have the manager keep what must survive in the tree (a log, notes, open
tasks), and have the boot prompt read it, so a fresh session picks up where the last one left
off. Messages sent to the manager while it is down are queued by the broker and delivered once it
runs again ([messages to an agent that is not running](#messages-to-an-agent-that-is-not-running));
a boot prompt that reads the manager's events picks up the rest.

### A new conversation every day

`manager.daily_reset` makes the new conversation once a day on its own:

```yaml
manager:
  daily_reset: "06:30"     # 24-hour HH:MM, host local time; omit to turn it off
```

The broker runs `lever conversation new` at that time, the same command with the same backup and
checks, in its own session (a broker restart does not cut it short), its output appended to
`.lever-state/logs/conversation-new.log`. It reads the time when it starts, so a change takes
effect when `lever apply` restarts the broker (or `lever reload`). It runs only while lever is up
and the manager is running, never with `--force`, and records the new session for the contact gate
as the command from your terminal does, so contacts can post to the manager after it.

- **Busy, locked or not running:** a manager in the middle of a turn, or one that is not running,
  changes nothing. While another command holds the [lifecycle lock](#the-lifecycle-lock) (`lever
  start`, `apply`, `stop`, `reload`, a new conversation from the chat page, the broker's certificate
  heal) the run waits up to 10 minutes for it. In each case the broker tries again every 10
  minutes for 2 hours from the set time, then gives up for the day.
- **A failure is not retried** that day. The next day's runs as usual.
- **Once a day at most.** The day is claimed in `.lever-state/daily-reset.json` (the host's
  record: last attempt, result, next due) before the run starts, so a broker restart or a second
  broker never starts it twice, and a clock set back does not repeat a day that has run.
- **Sleep and clock changes:** a host asleep at the time (or a broker that was down) runs it once
  when it wakes, if that is still within the 2 hours; later, that day is skipped. On a day the
  clocks go forward over the time it runs at the first minute after the jump; on a day the time
  happens twice it runs at the first.
- `lever doctor`'s *daily reset* row shows the time, when it is next due and the last result; it
  warns after a failure, a day given up, or a run whose end the broker did not record.

Each run is one of the 10 conversation backups lever keeps: with no other new conversation, the
backups go back 10 days. A manager waiting for an answer is not busy, so the reset goes ahead
over a question it asked (or a terminal attached to it, which the stop ends). The daily runs
leave no bring-up record (doctor's *last bring-up* row); their output is in the log above.

What the manager can do about it: its busy report, a stop of its own, or a run it makes fail (the
backup of its home, for one) holds off or ends that day's reset, and doctor then warns. It cannot
start a reset, move the time, or turn it off: the schedule is in `lever.yaml` and the record in
the state directory, neither of which the agent can reach. With the state directory inside the
tree there is no daily reset.

### A manager suspended from the page

The chat page's **Suspend** for the manager stops its container and keeps its conversation; the
broker, the workers, the chat server and the proxy keep running. **Start** on the page brings it
back on the same conversation. Messages for it wait in its queue (20 messages, 7 days). The daily
reset and the broker's re-enrol healer leave it alone. If the proxy is down too, `lever start` on the
host brings the manager back. The page's manager runs (Start, Suspend, Restart, New conversation)
take the lifecycle lock like `lever start`, log to `.lever-state/logs/conversation-new.log`, and refuse
when `lever.yaml` changed since the last apply.

## The lifecycle lock

Every lever command that changes an instance holds one lock per instance
(`.lever-state/conversation.lock`) while it does: `lever start`, `apply`, `reload`, `stop`, `destroy`,
`acceptance`, `conversation new`, `restore` and `backup`, and the part of `lever attach` that
detaches other terminals. While one of them runs, another exits `6`,
names the command that holds the lock (with its pid and start time), and changes nothing: an
interactive command does not wait silently, since a new conversation can take minutes.
The worker commands (`lever worker resume`, `lever worker purge`) and `lever msg send` take no
lifecycle lock: the broker serializes what they do to one worker with that worker's own lock. A
purge never waits for that lock: while another action of the worker holds it, it exits `75`
(`busy`) and deletes nothing.

`--wait <duration>` (for example `--wait 5m`) makes a command wait up to that long for the holder
to finish instead, saying once what it waits for; when the time runs out it exits `6` as before.
Use it in scripts and scheduled runs. lever's own unattended callers wait by default: a new
conversation from the chat page up to 3 minutes, the daily reset up to 10, and `lever attach` up to
2.

The attach itself holds no lock: `lever start` lets go of the lock before it attaches you, so a new
conversation from the chat page can run while you are attached; its stop ends your attach, and
`lever start` says so instead of reporting the manager dead. The broker's heal of an expired manager
certificate skips while the lock is held (the next lapse retries); it lets go of the lock once the
resumed manager's container has started with its mounts checked, before it waits for claude to
start. `lever stop` does not
wait on the broker's hold: it stops the broker first, which ends it.

`lever destroy` is the last resort, so `lever destroy --force` destroys the jail even while another
command holds the lock (one stuck in the guest, say), after a warning that names it. With the
state directory inside the tree there are no conversation backups, so no new conversation or
restore, and the others take no lock: a lock file there would be the agents' to hold.

## The manager's conversation across `--fresh`

A config change no longer needs `--fresh`: `lever stop && lever start` applies it on the same
conversation ([manager settings applied at the next start](#manager-settings-applied-at-the-next-start)).
`lever start --fresh` is for a clean home. It deletes the manager's record, its container, its start
directory and its home in the jail, where Claude Code keeps the conversation (`~/.claude/projects`)
and where the agent kept its settings, memory and skills. The new record gets a new id.

- **`lever start --fresh`** backs the conversation up before it deletes anything: it suspends a
  running manager, copies its `~/.claude/projects` to `.lever-state/conversations/<id>/` and prints
  the path. If the backup fails, or lever cannot find the manager's home in the jail, nothing is
  deleted, the manager is resumed and `start` stops: fix the cause, or run
  `lever start --fresh --no-backup` to discard the conversation without a copy. The new manager
  starts a new conversation.
- **`lever start --fresh --keep-conversation`** does the same, then, once the new manager is live,
  suspends it, puts the backed-up transcripts in its home and resumes it, so `claude --continue`
  picks up the old conversation. Use it for a clean home with the old conversation. The new
  manager's boot turn is cut short, and its transcript is moved aside in the manager's home
  (`~/.claude/projects.lever-replaced-<stamp>`). If the restore fails, the backup stays:
  `lever conversation restore <id>` tries again.
- **`lever conversation list`** shows the backups, newest first. **`lever conversation backup`**
  takes one by hand (the jail must be up; a running manager is copied as it runs).
  **`lever conversation restore [<id>]`** puts one back, the newest by default, into a running or
  suspended manager: it backs up the conversation it replaces (`--no-backup` skips that), suspends
  the manager, swaps the transcripts and resumes it. lever keeps the last 10 backups.
- **A manager with no conversation.** A manager that was started and never sent a message has
  no transcript. Its resume does not fail for that: `lever-agent harness` passes
  `claude --continue` only when the home holds a conversation Claude can load, and otherwise
  starts a new session, silently. That start does not move the contact baseline (see
  [remote access](/remote-access/)): the session record is not rewritten, so the contact gate
  keeps comparing with the skill of the last recorded session.
- **Recreating the VM** (`lever destroy`, `lever start`) loses the agent homes too: run
  `lever conversation backup` first and `lever conversation restore` after. `lever destroy` does
  not touch the state directory.

Only the transcripts are carried over. `~/.claude.json` (the account identity, onboarding state,
the MCP configuration lever writes when the agent boots, and the model token) stays the
new record's own.

**Security.** A backup holds the whole conversation, with whatever secrets the agent saw. It lives
in the state directory, never in the tree: lever keeps no backup when the state directory is inside
the tree. Directories are 0700 and files 0600, and lever never prints a backup's content. Every byte
of it was written by the agent, so lever never follows a link the agent made in its home, keeps only
directories and regular files with clean relative names, refuses an archive past its limits (1 GiB
a file, 4 GiB in all), and restores only that checked copy into a directory it has just created.
A restored conversation keeps the lever skill it was started with: the restore records that skill
(from the backup) as the manager's session, so contacts can post to the manager only while that
skill is the one on disk; a backup that does not know it refuses contacts until the next plain
fresh start.

**When not to keep it.** To get rid of a session you no longer trust (a compromise, a prompt
injection), use plain `lever start --fresh`: `--keep-conversation` brings the session back.

## Shared folders

`shared_folders` gives a set of agents one common directory at `/shared/<name>`: writers mount it
read-write, readers read-only, and nobody else mounts it ([reference](/reference/config/#shared_folders)).
Use it when some agents produce files that others consume: reference material, a hand-off folder
between workers, build outputs, or reviewed tools that one agent publishes for the rest.

**Adding a folder:**

1. Create the folder in the tree as a real directory (not a symbolic link), outside every worker
   `dir`.
2. Add the entry to `lever.yaml` and run `lever apply` (or `lever reload`): the broker reads the
   config only when it starts, and a change to `shared_folders` restarts it.
3. Give the agents the mount. The manager comes first, because it mounts every folder
   (read-only unless it writes it) and holds the pins that protect the folder: run
   `lever stop && lever start`, which writes the new mounts into its record at its next start and
   keeps its conversation. Until it has them, the broker refuses to start or resume any worker.
   A worker's mounts are fixed when its record is created, so for each worker,
   `lever worker purge <worker>` (or `lever-manager agent recycle` from the manager for a
   recyclable worker), and dispatch it again.
4. Run `lever doctor`: the *shared folders* row lists the agents whose mounts match and names any
   that still need recreating; the *manager read-only paths* row checks the manager's pins.
5. Tell the agents about it: lever's skills do not mention shared folders, so say in each agent's
   `instructions_file` (or task) what `/shared/<name>` holds and whether that agent may write it.

**Changing or removing a folder** works the same way: edit `lever.yaml`, run `lever apply` (it restarts the broker), then
restart the manager and recreate the workers whose access changed. Until then the broker refuses to resume a worker whose
record holds access the config withdrew, and doctor fails for any agent that still holds it. Keep a
removed folder on the host until every worker that mounted it is recreated: a resume needs the mount
source. The manager drops it at its next start. Adding a **worker** while any folder is configured
also needs a manager restart (`lever stop && lever start`), as with `manager.read_only`: the manager
pins every worker dir, and the broker holds back every worker until the running manager has the
new plan. (Removing one leaves an unused pin, which `lever apply` only
warns about.)

**Updating a folder's contents.** Bind mounts show new files at once, so readers see a change at
their next read without a restart. Change the folder's contents, never the folder itself: a mount
stays on the directory that existed when the container started, so replacing the folder on the host
leaves agents on the old one (doctor's *shared folders* row names the readers affected; recreate
them). Write a file under a temporary name and rename it into place, so a reader never sees half of
it. For versioned content, add a new subdirectory per version and point at it with a relative
symbolic link or a small file naming the version; switching back is moving the pointer back.

**Before you add a writer**, read [security model §4.5](/security-model/worker-isolation/#45-opt-in-shared-folders):
whatever a writer publishes, the readers and the manager may run.

## Claude Code settings and the after-compaction note

`claude_settings` and `after_compact_note` (under `manager:` or a worker) configure the agent's
Claude Code. They are **start-time** settings, not create-time ones: once the agent runs an image
that can deliver them, a change needs no `--fresh`.

```yaml
manager:
  claude_settings:
    auto_compact_window: 400000
  after_compact_note: Re-read NOTES.md and the open cards before you go on.
```

- **How they arrive.** The host puts them in the agent's enrolment envelope (`bootstrap.json`): for
  the manager when apply mints its ticket, for a worker before every dispatch and resume. At every
  container start, `lever-agent boot` (run by `lever-agent init`, in every agent) writes them into
  Claude Code's managed-settings file, `/etc/claude-code/managed-settings.json` (lever's image
  creates that directory for the `lever` user, because under rootless podman boot runs as that user):
  `auto_compact_window` as `env.CLAUDE_CODE_AUTO_COMPACT_WINDOW`, the note as a `SessionStart` hook
  with matcher `compact` (the session start that follows a compaction), which runs
  `lever-agent after-compact` and gives the agent the note, marked
  `[after compaction: note from this instance's lever.yaml]`. Boot adds
  Lever's status hooks (`SessionStart`, `UserPromptSubmit`, `Stop`, `Notification`,
  `PostToolUse`, and `PreToolUse` for the tools that ask a question, each running `lever-agent hook`) to the managed-settings file of every agent;
  the broker records every agent's reports, the manager's included. With nothing configured, boot adds only the switch that turns
  background sessions off (see [background sessions and /login](#background-sessions-and-login)).
- **Hooks.** A worker and a template's agent run only lever's own Claude Code hooks: hooks in
  `~/.claude/settings.json`, in the project's `.claude/`, or in a plugin do not run (Claude Code's
  `allowManagedHooksOnly`). Claude Code then also refuses `/goal`. Set
  `claude_settings: {own_hooks: true}` on the worker or template that needs its own. The manager
  runs its own hooks unless you set `own_hooks: false` on it.
- **Changing them.** Edit the config and run `lever reload` (or `lever apply`): the broker
  restarts and the manager's envelope is staged again. A running agent keeps the values of its
  last start; the new ones apply at its next start (`lever stop && lever start` for the manager, a
  stop and a resume for a worker). That holds for a removed setting too: a running agent keeps
  what lever wrote until its next start. `lever apply` warns while the running manager differs,
  and doctor's `claude settings` row compares each running agent with the config.
- **What the agent can change.** The settings are a configuration aid, not a boundary. The
  managed-settings file is in the agent's own container and belongs to the `lever` user that runs
  Claude Code, so the agent can change it during a session; boot writes it again from your
  lever.yaml at the next start, unless it cannot (the agent can also make the file or its
  directory unwritable; boot then logs `claude settings not delivered`, or, with no claude config,
  `agent-view switch not written`). The env value ranks above
  the agent's own settings files and `/autocompact`. The manager's envelope is no longer in the
  tree: it is staged in the manager's start directory in the guest, mounted read-only into the
  manager's container only. Nothing in this path goes from the agent to the host: the host only reads back an
  integer, a checksum of the note and whether the agent-view and hook switches are on, for doctor and apply.
- **A failed delivery never stops the agent** (lever-agent 0.34.1 or later, in the image). If
  boot cannot write the file or the envelope's block is invalid, it logs
  `claude settings not delivered` and the agent starts without them, so its own hooks run whatever `own_hooks` says; doctor's `claude settings`
  row shows what the file holds (the agent's own file, so read it as the agent's word),
  including `agent view: off` or `agent view: not set`. An image
  with the 0.34.0 lever-agent and no `/etc/claude-code` still fails to start: rebuild it, or
  remove the two settings and run `lever apply` to unblock the agent at once.
- **Images.** Delivery needs the new `lever-agent` in the agent image. Run `make lever-image`
  (and rebuild any instance image built `FROM` it), then put each agent on the new image: the
  manager with `lever stop && lever start` (it starts on the configured image), a worker with
  `lever worker purge <name>` or a recycle. An older image ignores the block, and doctor's row
  shows the difference.

### The status line

Every agent's Claude Code shows one line under its prompt, the same for every template:

```text
opus-5.5 · agent/chat-hub · ctx 42% · 5h 18% · 7d 63%
```

- **What it shows.** The model (the model id, shortened; a 1M-context model keeps its `[1m]`, as in `opus-5.6[1m]`), the git branch checked out in the
  agent's working directory (the first 7 digits of the commit on a detached HEAD), how much of the
  context window is used, and how much of the subscription's 5-hour and 7-day limits is used. A
  value that is not known is left out: the context share right after a start, the branch outside a
  repository, and the 5h and 7d figures when neither source below has them.
- **Where it comes from.** Boot writes Claude Code's `statusLine` into the managed-settings file
  of every agent, running `/usr/local/bin/lever-agent statusline`. That command reads the JSON Claude Code gives
  it, reads `.git/HEAD` itself (it runs no `git` and makes no network call) and prints one line.
  The 5h and 7d figures come from Claude Code when it supplies them. With `broker.oauth_token_file`
  they come from the rate-limit headers of the agent's last model call, which the broker passes
  through and the agent's gateway records in `/tmp/lever-ratelimits.json`. With
  `broker.api_key_file` the API sends no such headers and the 5h and 7d figures are left out.
  They are the account's figures, so every agent on one account shows the same use, as of its
  own last call.
- **It is the agent's own view.** Every value comes from files the agent can change, so the line
  is the agent's word. Lever strips control and bidirectional characters and caps the length of
  every value before it is printed; the host never reads the line or the file back.
- **Turning it off.** Set `status_line: false` at the top of `lever.yaml` and run `lever apply`;
  each agent drops the line at its next start (for a running manager, `lever apply` warns and
  `lever stop && lever start` applies it). An agent's own `statusLine`, in its
  `~/.claude/settings.json` or its image, then applies; while lever's line is on, the managed
  setting wins over it.
- **Images.** The line needs an agent image built from this lever or later.

## A frozen attach view

The view `lever attach` (or `lever start`) gives you can freeze, or keep an old terminal's size,
while the agent and Claude Code run normally. The usual cause is a stale tmux client: an earlier
attach whose terminal went away (a closed window, a dropped ssh session, a host that slept) is
still attached to the agent's tmux session.

By default `lever attach` and `lever start` leave the other terminals attached to the agent alone,
so a second terminal can watch alongside the first. `--detach-others` detaches them before the
attach, as `tmux attach -d` does, and prints how many it detached. An agent's tmux session, the
manager's included, has no client of its own: init starts it detached. Only clients a
`podman exec` started (an attach) are detached; a client lever cannot place is left alone.

When a view freezes:

1. Press `Ctrl-L`: Claude Code clears and redraws its screen and keeps the conversation.
2. If it stays frozen, open another terminal and run `lever attach --detach-others` there: it
   detaches the frozen terminal's stale client and attaches in its place. Or detach the frozen
   one with `Ctrl-b d` and run `lever attach --detach-others` in it: a plain `lever attach`
   leaves the stale client attached.
3. If a stray key opened Claude Code's background-agent view, `Esc` leaves it. Do not move the
   session into the background (see [background sessions and /login](#background-sessions-and-login)).

To check whether the agent itself is working without attaching: `lever doctor` (the *manager
agent* row), or `lever msg send` and watch for the reply.

## tmux server crashes

Each agent's harness (claude) runs in a tmux session inside the agent's container, started by
`lever-agent init`, the container's first process. The tmux server holds claude's pane, so when
the server crashes the harness and the container go with it. The agent image installs a pinned
tmux from trixie-backports, replacing the base image's 3.5a (see
[the tmux version](/getting-started/install/#1a-build-the-agent-image)).

**What happens.** Init reaps the dead server, finds no exit status from claude, stops the
sidecars and exits 70. The agent reads `error`, and the broker logs one `ERROR` event. A worker
comes back on the same conversation with a resume. For the manager, `lever start` prints the exit
code and its hint before it resumes it on its conversation (see
[a manager that died](#a-manager-that-died)): 70 is a tmux crash or a kill, usually the guest's
out-of-memory killer (the guest's `sudo dmesg` names the victim); 137 is a SIGKILL of the whole
container. Lever reads only the exit code, never the container log.

**The core.** In a Lima jail, lever sets the guest's `kernel.core_pattern` to a handler,
`/usr/local/libexec/lever-core-handler` (with `/etc/sysctl.d/99-lever-core.conf`, converged on every
apply and start). It keeps the core dump of a process named `tmux: server` (or `tmux`) and drops every
other dump. The cores stay in the guest, in `/var/lib/lever/cores` (root only, mode 0700, files 0600,
named `core.tmux.<time>.<pid>`); lever never copies one to the host or into a container. A tmux
server core holds the terminal contents of the agent's panes, and the server's memory besides,
which can include its environment (the container's environment, and with it any token or key
passed in it), so treat it as you would the agent's conversation and its secrets. The agent can
crash its own processes, so the handler bounds what it keeps: one dump at a time, each cut at
256 MiB, the newest two, and none while the newest kept core is less than a minute old (a crash
loop keeps one core a minute). The kernel runs the handler as root, outside the container's
limits, so lever also sets `kernel.core_pipe_limit` to 1: one handler at a time, and the kernel
skips a dump that would start a second. The same freedom lets the agent drop
a real core or push it out with fakes, and forge its exit code: the hint and a kept core are
leads, not proof. A piped dump does not depend on the
container's core size limit, so nothing in the agent image or its container changes. The handler
replaces the guest's own core handler: Ubuntu's apport is stopped and masked, and other processes' dumps are
dropped. An OrbStack machine shares one kernel with every other machine on the host and lever
does not change its `core_pattern`, so there no core is kept.

To read a core, copy it out of the guest by hand (`limactl shell <vm> sudo cat
/var/lib/lever/cores/<file> > core`) and open it with gdb against the same tmux build: the image's
`tmux_version` label names the Debian package version; its debug symbols are that version's
`tmux-dbgsym` package from Debian's debug archive.

**A message that was delivered and not taken.** Lever delivers a message by pasting it into the agent's
terminal and pressing Enter. When an agent waits at its prompt and shows no reaction for 3 minutes, `lever
doctor` warns in a `deliveries` row and the audit log has one line. Look with `lever attach <name>`: if the
text is still in the input box, press Enter. Lever never pastes it again by itself.
A message that arrives in the middle of a turn is not checked, and a restart of the broker clears the row.

**Several attached terminals.** Each attach is a tmux client of its own size, and the agent's tmux
session uses `window-size latest`, so a client that gets input resizes the window, and claude redraws its
whole screen. The one 3.5a crash seen in a manager was a read past the end of a pane's grid in
code that copy mode uses (the mouse wheel enters copy mode when claude does not take the mouse),
and an upstream report ties that code to a size change while in copy mode. Several terminals
attached at once make size changes more frequent, so they plausibly make it more likely; it has
not been reproduced.

## Background sessions and /login

**Do not use `/login` or background mode in an agent tmux.** lever supplies the agent's model
access and restarts the harness with `claude --continue`; both features fight that.

- **Every agent reports its session start to lever.** At every start, `lever-agent boot` also
  adds a `SessionStart` hook with no matcher, `lever-agent claude-ready`, to the managed-settings
  file. When claude has started a session in the agent's tmux pane, the hook writes
  `/tmp/lever-claude-ready` in the container: the guest's boot id, the start time of the
  container's first process and the pane's id. After a start or resume of the manager, lever
  waits for that file to match the container and pane it sees, not for a fixed time. When the
  file does not come in 2 min while claude's pane stays alive, lever falls back to a 3 s settle
  window and, if the pane is still alive after it, reports the manager up with a warning that the
  readiness signal is missing. The file claims only that claude started, which a live pane claims
  already: an agent that writes it itself gains nothing, and lever only compares it with what it
  reads itself.
- **An agent's own tool commands leave claude headroom.** At every start, `lever-agent boot`
  writes `env.CLAUDE_CODE_SHELL_PREFIX=/usr/local/libexec/lever-toolshell` into the managed-settings
  file when the image has that wrapper. Claude Code runs every Bash tool command, hook, status
  line and stdio MCP server through it. The wrapper sets a hard process limit of the container's
  `pids.max` minus 256 and raises the command's `oom_score_adj` to 500. A runaway build or
  fork loop then fails with "Resource temporarily unavailable", or is the one the OOM killer
  takes, instead of claude: at the container's pids limit claude can't start a thread and
  aborts, which takes the agent's tmux session and container down. Long-running stdio MCP
  servers inherit the limit and the score too: near the limit one can fail to start a thread or
  be the first OOM victim, and its tools are gone (until `/mcp` reconnects them) while claude keeps
  running. The command runs in the shell Claude Code built it for (`CLAUDE_CODE_SHELL`, else a
  bash or zsh `$SHELL`, else bash). Boot sets the prefix only after the wrapper has run a test
  command. It guards against accidents, not against the agent, which can change its own commands. An instance image built from an
  older Dockerfile has no wrapper and gets no prefix; rebuild it to get the headroom.
- **Background sessions are off in every agent, at start.** At every start, `lever-agent boot`
  writes `env.CLAUDE_CODE_DISABLE_AGENT_VIEW=1` and `"disableAgentView": true` into the
  managed-settings file (above), whatever the agent's `claude_settings`; it is not an option.
  The switch guards against accidents, not against the agent: the agent owns `/etc/claude-code`
  in its container and can change the switch during a session. lever rewrites it at every start.
  Doctor's `claude settings` row shows `agent view: off`, or warns with `agent view: not set`
  (background sessions are then possible, for example on an image without a writable
  `/etc/claude-code`: check that directory's permissions or rebuild the image). Claude Code documents
  them as equivalent: they turn off background agents and agent view (`claude agents`, `--bg`,
  `/background`, and the on-demand supervisor). In Claude Code 2.1.322 the left-arrow shortcut that
  backgrounds the session and opens agent view is gated on the same switch. This is read from
  2.1.322; the build lever bakes now (2.1.354) ships bytecode, whose string table still holds
  the switch's keys. It is **not yet tested in a running container**; doctor's
  `claude background sessions` row is the check that matters.
- **Why.** A session moved into the background (`/background`, `/bg`, or the left-arrow key)
  leaves session records in the agent home (`~/.claude/sessions/<pid>.json` with `"kind":"bg"`,
  the interactive record with a `"parkedJobId"`, plus `~/.claude/jobs/` and `~/.claude/daemon*`)
  that name the container it ran in. After the next container restart, Claude is started with
  `--continue`, and Claude refuses: "Your most recent conversation moved to a background session
  … registered from another machine or container, so this one can't tell whether it is still
  running", and exits, which ends the container. `lever apply` or `lever start` then reports the
  manager `came up, then died`, with the container's exit code. Lever no longer names this cause
  in that error (it reads no container log); doctor's row and the recovery below cover it.
- **Recovery.** In the agent home (`/home/lever` in the agent's container), move aside the
  `~/.claude/sessions/*.json` records that hold `"kind":"bg"` or a `"parkedJobId"`, and
  `~/.claude/jobs/` and `~/.claude/daemon*`. The conversation transcript is not touched and
  stays. Then `lever stop && lever start` for the manager, or `lever worker resume NAME` for a worker
  (an agent's home is `~/.lever/agents/<project>/<name>/home` in the VM). While the container runs, doctor's
  `claude background sessions` row counts such records left by another container: they will block
  the next `--continue`.
- **The left-arrow key.** Claude Code also has a per-user switch for the left-arrow shortcut
  (`leftArrowOpensAgents: false` in `~/.claude.json`). lever does not write it: that file is
  Claude Code's own state, which Claude rewrites while it runs, and lever does not manage it.
  The managed setting above covers the same shortcut.
- **`/login` does nothing useful, and leaks.** Lever points Claude at the broker with
  `ANTHROPIC_AUTH_TOKEN`, which takes precedence over a stored login. `/login` in an agent
  writes `~/.claude/.credentials.json` into the jail, where agents can read it, and changes
  nothing. If someone ran it, delete that file.

## Stopping without powering off

`lever stop --keep-vm` is `lever stop` without the power-off. It stops the broker and the remote
proxy, suspends the manager and every running worker (the conversation is kept, as with a plain
stop), and leaves the VM running. The next `lever start` finds the VM already
up (the *start VM* step reads *already running*), so it skips the VM boot, then starts the broker
and resumes the manager. Use it for a short break, or overnight when a fast
morning `lever start` matters more than the memory.

The trade-off is memory. A running VM keeps its memory on the host while nothing runs in it:
with Lima, the memory the guest has used stays allocated to the VM process, up to the
instance's configured `memory`, and lever does nothing to hand it back (with the `vz` driver
there is no balloon to return it). With OrbStack the machine stays running in OrbStack's shared
VM, which manages its own memory. On a laptop, prefer a plain `lever stop` when you need the RAM
or before a long time away; `lever stop` also powers off a VM that `--keep-vm` left running.

What stays the same: containment does not change (the VM keeps its egress firewall, and with the
broker stopped the jail reaches nothing of the host's), and a guest the host kills or restarts
meanwhile is recovered by the next `lever start` like any other
([recovery after a hard VM kill](#recovery-after-a-hard-vm-kill)).

`--keep-vm` fails (non-zero exit) when it cannot vouch that the agents are suspended: when the
jail does not answer (nothing was suspended; if the VM is up after all, `lever stop` powers it
off), or when a suspend did not take (the VM is left up, but that
agent's container goes on running in it until `lever stop`). Only the manager and the workers in
`lever.yaml` are suspended, as with a plain stop; any other agent container keeps running in the
VM. A plain `lever stop` after a `--keep-vm` finds the agents already suspended, and the VM
powers off as usual.

## Tree backups

Off by default. With `tree_backup: {enabled: true}` in `lever.yaml`, lever keeps snapshots of the
instance tree on the host, in `.lever-state/tree-backups/` (0700), out of the agents' reach. They
answer three questions: what did the tree look like before an agent damaged it, what changed
between two points in time, and how to copy that history off the host. Every byte, name, link and
timestamp in the tree was written by agents, so lever treats all of it as hostile: it never
follows a link in the tree, never opens anything but a regular file, never runs anything from it,
and records what it could not capture instead of failing.

### When snapshots are taken

| When | Trigger | Label |
|---|---|---|
| `lever stop`, after the VM is off | `stop` | `vm-off` |
| `lever destroy`, after the machine is deleted | `destroy` | `vm-off` |
| `lever stop --keep-vm`, after the agents are suspended and the guest synced | `keep-vm` | `suspended` when every suspend took and the sync worked, else `none` |
| `lever tree snapshot` | `manual` | `vm-off` when the machine is stopped before and after the walk, else `none` |

lever asks the backend again after the walk: a `lever start` that started meanwhile turns `vm-off`
into `none`. A failed or incomplete snapshot at stop or destroy is a warning; it never changes
their exit status. `--no-tree-backup` skips it, `tree_backup.at_stop: false` turns it off, and
`--machine` never takes one. There is no resident timer: run `lever tree snapshot` from cron or
launchd for snapshots while the jail runs (exit `0` complete, `3` incomplete, `1` failed, `75`
another snapshot running, with `--no-wait`).

**The first snapshot** reads the whole tree, up to the `read` budget (8 GiB by default) within
the `time` budget (5 min at stop). Take it with `lever tree snapshot` while the jail is up, so the
first `lever stop` is fast. Later snapshots read only what changed: a file whose device, inode,
size, modification and change times all match the previous snapshot is not read again (the stat
cache). Each snapshot also re-reads the files verified longest ago, from the read budget left
over, so every file is re-read at least every `reverify` (7 days); `lever tree snapshot --full`
re-reads all of them.

### What is captured, and what is not

Captured: directories, regular files (content, all 12 mode bits, size, times, device, inode and
link count), symbolic links (their target, never followed), and the type and mode of FIFOs,
sockets and devices. Names are kept as raw bytes, so names that are not UTF-8 survive.
`.lever/` directories, `.lever-files/` and workers' `bootstrap.json` are captured like any file.

Not captured: the content of FIFOs, sockets and devices; anything inside a mount point in the
tree (recorded as `mount`, never entered); extended attributes, ACLs, resource forks, file flags
and birth times. Hard links are recorded through each name's device, inode and link count; their
content is read and stored once. One file is hashed but never stored: `<tree>/.lever/bootstrap.json`,
the manager's broker ticket where an older release (or the broker-only acceptance plan) staged it,
so a change to it shows as `M secret` without its content in the store. That is by name only: a copy or a hard link of the ticket elsewhere in the tree is
stored like any other file.

Everything else in the tree is stored, **secrets included**: a leaked secret lives on in every
snapshot that holds it, and in every off-host copy. Rotating the secret is the fix.
`tree_backup.exclude` leaves paths out (a pattern with no `/` matches a name at any depth; one with
a `/` is anchored at the tree root, each component matched like a shell glob). An excluded path is
recorded with its metadata and never read. Every exclude is a place where agents can hide changes
from the record. In-tree `.gitignore` files have no effect.

### Incomplete snapshots, and what `?` means

Every limit in `tree_backup.limits` is a budget. Running out of one makes the snapshot
**incomplete**, never absent: lever commits what it has, marks what it did not capture, and says
so (`tree snapshot INCOMPLETE: truncated(entries) at docs (100000)` after `lever stop`, exit 3 from
`lever tree snapshot`, and `lever doctor`'s *tree backup* row). The paths the newest complete
snapshot held are looked up by name first, and their changed content is read before any new
file, so flooding the tree with new names cannot keep damage to existing files out of the record.
Each worker's directory and the rest of the tree get their own share of the budgets, so one worker
cannot starve the others. What the manager can still do is flood the tree root so that its own
*new* files are not captured in that snapshot; that is loud.

A snapshot never shows something it did not see as deleted. Below a directory that was truncated,
unreadable, could not be listed, changed while it was listed, or is a mount, `lever tree diff`
shows each name it no longer sees as `?` with the reason, not as `D`. Making a file or directory
unreadable (mode 000, a 0300 directory) shows as `?` "became unreadable"; the earlier content stays
in history. A snapshot is complete when the root was readable and nothing was truncated or
skipped; unreadable files, racy reads (`changed`, `unstable`) and excluded paths are counted and
shown but do not make it incomplete.

### Looking at history

- `lever tree list`: the snapshots in order, with trigger, label, complete or not, and pins.
- `lever tree log [-n N] [--all]`: one line per snapshot with what changed since the previous one.
- `lever tree log -- <path>`: the snapshots in which that path changed, with size, short hash and
  state: "which snapshot has the good version of X".
- `lever tree ls <id> [<path>] [-r]`: what a snapshot holds.
- `lever tree diff <a> [<b>] [-- <path>...]`: what changed between two snapshots (`<b>` defaults
  to the newest), summary first, then line diffs of text files. `--stat`, `--meta` (changes of
  modification time alone, as `~`), `--no-limit` (lift the 8 MiB output limit), `--full-diff`
  (line diffs even over 500 changed paths).
- `lever tree cat <id> <path>`: one file's content, verified against its hash, to stdout. It
  refuses a terminal: redirect it to a file or a pager.

A snapshot is named by its id, `latest`, or `latest~N` (N snapshots before the newest). Paths
print in a quoted form when they hold anything but plain printable ASCII: `"odd\xffname"`, with
every other byte as `\xNN`, so two different names never print the same and nothing an agent
wrote can drive your terminal. To pass such a path back, prefix the printed form with `q:`:
`lever tree cat latest 'q:"odd\xffname"'`. Text from files is shown with a two-character prefix;
a line that holds control, format or invisible characters is shown escaped, marked by `\` in the
second column. `lever tree diff` prints no row wider than 80 columns: a longer line goes on in rows
that start with `| `, so text an agent padded past the edge of the terminal cannot start a row and
pass for one of lever's own lines (`== M <path>`, `@@`). On a terminal narrower than 80 columns the
terminal wraps rows itself and that no longer holds.

### Restoring

```
lever tree restore <id> --to <dir> [--path <p>]... [--links=inside|all|none] [--keep-modes] [--keep-vcs]
```

lever never restores over the live tree. It creates `<dir>.lever-partial`, writes into it through
directories it has just created, and renames it to `<dir>` at the end; a restore that stops leaves
the `.lever-partial` directory. `<dir>` must not exist, and must not be inside the tree, the state
directory or the store. `--path` restores those subtrees (and their parent directories).

- Files are 0600 and directories 0700 unless `--keep-modes`, which applies the recorded permission
  bits but never setuid, setgid, sticky, group write or other write: on a shared host, a writable
  directory in the restore would let another local user plant files in it. `<dir>` itself stays
  0700. The report lists every mode bit it did not apply.
- Names that were hard links of one file in the snapshot are restored as hard links of one file,
  written once, so a file with a thousand names takes its size once on your disk, not a thousand
  times. Where the target refuses a hard link, the name gets its own copy. Runs of zeros are
  written as holes, as the store keeps them.
- **Links** (`--links`, default `inside`): only links whose target cannot leave the restored
  tree are created: a relative target of some leading `..` (no more than the link's depth below
  `<dir>`) followed by plain names. `all` creates every link as recorded (lever never follows
  them); `none` creates none.
- **Version control and code that runs on use:** restored files belong to you, and git, Mercurial
  and Jujutsu trust a repository's own settings because you own it; shell prompts and editors run
  them in any directory you enter. So lever renames, to `<name>.lever-restored`, every file through
  which one of them would run a command an agent chose:
  - git: `config`, `config.worktree`, `commondir` and `hooks` in any directory with an entry named
    `HEAD`, and every `.git` that is not a directory (a gitlink file, or a link);
  - Mercurial: `hgrc`, `hgrc-not-shared` and `sharedpath` in any `.hg` directory, and every `.hg`
    that is not a directory;
  - Jujutsu: `repo/config.toml` in any `.jj` directory, and every `.jj` or `.jj/repo` that is not a
    directory.

  Names are compared as a case-insensitive filesystem folds them. `--keep-vcs` turns this off. The
  rule covers tools that run unasked and trust by ownership. Not covered, and restored as they are:
  files a tool runs only when you ask it to (Makefiles, `package.json` scripts), files whose tool
  asks for your approval first (direnv's `.envrc`, mise), editor project settings (`.vscode/`,
  `.idea/`), which the editor's workspace trust gates (open the restored tree in restricted mode;
  a folder under one you already trust inherits that trust), and other version control systems
  (Subversion, Bazaar, Fossil, darcs).
- FIFOs, sockets, devices, the broker ticket and entries without content are not created.
- Two names that the target filesystem folds into one (by case on APFS) are a collision: lever
  skips the later one and its subtree and reports both. An entry that already exists and that no
  restored name folds to is reported as a foreign writer (Finder's `.DS_Store`).
- The report lists every collision, link and special file not created, entry without content,
  file that changed while it was read (`unstable`), name the target could not hold, hash failure,
  renamed git file and stripped mode bit. The exit status is 0 only when everything selected was
  restored.

**Copying back into the tree**, from a restore of snapshot `<id>` into `<dir>`:

1. `lever stop`, so that no agent writes while you copy.
2. `lever tree snapshot`, then `lever tree diff <id> latest -- <paths>`: look for `T` and `L`
   lines, on what you copy back and on every directory above it. Each is a file or directory an
   agent turned into a link, possibly to one of your own files outside the tree (`~/.zshrc`). Delete
   each such link from the tree (`rm`, which removes the link, not its target) before you copy.
3. Copy with `rsync -r --no-links --checksum <dir>/ <tree>/` (or only the paths you need). rsync
   replaces a link in the destination instead of writing through it. Never use `cp`, with or
   without `-P`: `-P` concerns links in the source, and `cp` writes through a link it finds in the
   destination, out of the tree. `--checksum` matters: the restore gives every file its recorded
   modification time, and rsync's default check skips a file whose size and time match, so a file
   an agent damaged but kept at the same size and time would stay damaged. If your rsync refuses
   either option (macOS 15 ships openrsync), install rsync proper (Homebrew's `rsync`) rather than
   leave one out.
4. `lever tree snapshot` again, and `lever tree diff <id> latest -- <paths>` must show no `M`, `T`,
   `L` or `D` line for what you copied back. A `P` line is a mode the restore did not keep (files
   are 0600 unless `--keep-modes`).

### Retention and garbage collection

lever keeps the `keep.last` (20) newest snapshots, the newest of each day (UTC) for the
last `keep.daily` (7) days with snapshots, and the newest of each ISO week (UTC) for the last
`keep.weekly` (8) weeks with snapshots, plus always the newest complete snapshot, the newest `vm-off` one, and
every snapshot taken with `lever tree snapshot --pin`.

**Store size.** The store holds every retained snapshot's content, and agents choose that content.
Three limits keep it from taking over the host's disk:

- Runs of zeros are stored as holes, so a sparse file costs the store what it costs the tree.
- `limits.new` (2 GiB) bounds the disk new content may take per snapshot, once any snapshot of
  the tree exists (each file is charged at least one 4 KiB block for its content and one for the
  file itself). Past it, new files are `skipped(new)` and the snapshot is incomplete; changed
  files the last complete snapshot held are stored first.
- `max_store` (32 GiB) caps the disk the retained snapshots take. Past it, GC deletes the oldest
  snapshots until the rest fit, except the newest, the newest complete, the newest `vm-off` and
  pinned ones, which stay even when they alone take more. This deletes history to make room: an
  agent that writes new content before every snapshot can push the oldest unpinned snapshots out
  (per snapshot, at most `limits.new` of content plus its manifest, up to `limits.manifest`), and
  doctor warns for a week after each such deletion. Pin
  the snapshots you rely on. Without the cap (`max_store: 0`) nothing is deleted for space, and
  the same agent can instead hold your filesystem at `min_free` for weeks, with every snapshot in
  that time `incomplete(disk)`.

When free space on the store's filesystem falls below `min_free` (2 GiB, plus 1% of the inodes),
new content is skipped (the snapshot is incomplete with reason `disk`) and the manifest still
commits.

**A full disk.** The tree and the store usually share a filesystem, so agents can fill it. The
manifest then goes into space the store holds back for it (`reserve`: 64 MiB, or twice the last
manifest, up to `limits.manifest`). Before the walk, lever caps the manifest at the space it is
sure to have when it commits (the reserve, plus the part of `min_free` that new content may not
take), so on a full disk the snapshot commits incomplete with `truncated(disk)` instead of failing.
On a copy-on-write filesystem (APFS, btrfs, ZFS), where overwriting the reserve would itself
need new blocks, lever deletes the reserve and writes the manifest into the space that frees. A
commit that fails anyway gives the reserve back. A commit that used the reserve makes a new one
once there is room; until then doctor says so, and another snapshot on the still-full disk may
fail. With `min_free: 0` every manifest is held to the reserve alone, even on an empty disk: the
first snapshot then stops at about 150 000 entries, and each later one at about twice the last. The status doctor reads is
written even on a full disk.

After each snapshot lever starts `lever tree gc` in the background (log in
`.lever-state/logs/tree-gc.log`). GC deletes expired snapshots and content no snapshot references.
It reads every snapshot while other snapshots may still run, and holds the store to itself only
for the deletions, so a `lever stop` during a long GC still takes its snapshot.
It validates every snapshot first, and when one is invalid it deletes nothing (doctor shows *GC
blocked*); `lever tree verify` names the problem and `lever tree delete <id>` removes that
snapshot, pinned or invalid. `lever tree verify` re-hashes every stored file; `--fix` moves damaged
ones to `blobs/corrupt/`, and the next snapshot of the same content stores it again.

### Off-host copies

lever does not talk to any cloud. `lever tree lock -- <cmd>` runs your copy tool while garbage
collection cannot change the store (snapshots still run). The command gets
`LEVER_TREE_BACKUP_STORE` and `LEVER_TREE_BACKUP_LATEST` in its environment, and a `PATH` without
empty, relative or in-tree entries; a command that resolves inside the tree is refused. It exits
with the command's status, or 75 when the lock is not free within `--wait` (10 min).

```
lever tree snapshot -q; lever tree lock -- sh -c 'rsync -a "$LEVER_TREE_BACKUP_STORE/snapshots" "$LEVER_TREE_BACKUP_STORE/blobs" backup:lever/'
lever tree snapshot -q; lever tree lock -- sh -c 'restic backup "$LEVER_TREE_BACKUP_STORE"'
```

- The store holds every retained snapshot and the secrets in them: use a tool that encrypts
  off-host (restic, borg, rclone crypt).
- Never pass paths from a manifest to a shell: they are agent-chosen.
- A snapshot committed during a copy can reach that copy without all its content if the tool
  copies `blobs/` before `snapshots/`; the next copy heals it, and the rsync recipe copies
  `snapshots/` first. `lever tree verify` on a recovered copy names any gap.
- Stop-time snapshots reach the copy at its next run.
- `lever tree path` prints the store's path.

### Limits of the host

- The store must be on a local POSIX filesystem: NFS, SMB and exFAT are not supported (locks and
  the 0700 owner check need it).
- On Linux, tree backups need kernel 5.8 or later with `openat2` allowed; doctor says so.
- On a network or FUSE tree, one blocked read can run past the time budget.
- A snapshot holds about twice `limits.manifest` in memory, plus 64 MiB: about 576 MiB at the
  default 256 MiB, whatever the agents put in the tree. Lower `limits.manifest` on a small host.
- **macOS privacy (TCC):** a tree under `~/Documents`, `~/Desktop` or iCloud Drive may be closed to
  the program that runs lever (a launchd job, for example). The snapshot then commits with the
  tree root unreadable and doctor's *tree backup* row fails. Move the instance out of those
  folders. Granting Full Disk Access to the program that runs lever also works, but gives
  everything run from that terminal or job access to all your files. Files that iCloud has evicted (`dataless`) are recorded without
  content rather than downloaded.
- The stat cache trusts the change time the host kernel sets when the share applies a write. If an
  agent could forge it, a changed file would be missed until it is re-verified, within `reverify`.

## Troubleshooting quick table

| Symptom | Likely cause | Do |
|---|---|---|
| Tool call denied `missing capability` | agent didn't mint/attach | the agent should follow its skill (`lever-operator` for the manager, `lever-agent` for a worker): mint via `lever-capability`, pass `_capability`; if the skill is missing, run `lever init` |
| Denied *with* a token attached | not granted, expired, or revoked | `tail .lever-state/broker.log` — the deny line names the reason; fix grants in `lever.yaml`, then `lever reload` |
| "unknown recipient" / new worker invisible | broker still running on the old config | `lever reload` |
| `msg send` refused "chat is unavailable"; web chat 503 | chat is off: the state directory is inside the tree, moved or copied, the chat server child is down (on a kernel with Landlock, also when its sandbox or self-test fails), or a central server is down or unreachable | `lever doctor` (`chat`, `chat server`, `chat server child`, `chat sandbox` rows) and the `no chat:` line in `broker.log`; after a move `lever identity keep`, for a copy `lever identity new`; for a central server see [a central chat server that is down](#a-central-chat-server-that-is-down) |
| `lever start`, `apply`, `reload` or `hub serve` refuses: ".lever-state/chat/format says format ..." or ".lever-state/chat/store has no format ..." | the chat store is of another format | run the lever version that wrote it, or move `.lever-state/chat` away and run again: the rooms start empty ([the format of the chat state](/chat-server/#the-format-of-the-chat-state)) |
| `lever start` or `apply` fails: "config: ... unknown key ... (line N)" | `lever.yaml` has a key this version does not have, or a misspelt one | the line lists the keys it can be; see the [configuration reference](/reference/config/) |
| Every call to the chat server fails: "chat: this server speaks protocol 3 and the caller N: ..." | the hub and an instance run different versions of lever | upgrade the hub and every instance it serves together |
| `lever doctor` `chat` row: an owner's "key is not known yet"; no room of it joined | the pin of that instance has a fingerprint and no card, and no record of it that lists this instance was read yet | give the pin a `card:` (`lever identity card` on that instance), or have that instance make a room with this one |
| `lever doctor` `chat` row: rooms of an owner refused (`stale`, `rule 4`, ...) | the owner has not signed the room for 72 hours, or its key is not the one pinned here (it rotated its key, or the server is not honest) | for a key: compare `lever identity show` on that instance with `chat.instances` by another channel, and pin the new fingerprint only if its operator confirms it |
| `lever doctor` `chat rooms` row: "the chat server holds ... room record(s) newer than or other than this state directory's" | the state directory was restored or copied apart from its chat store | restore both from the same backup, or choose with `lever identity records` ([records after a restore](/chat-server/#records-after-a-restore)) |
| `lever doctor` `chat server child` row: down, and `chat/chat.log` says the sandbox failed | this kernel has Landlock, so the chat server child requires its sandbox, and a layer of it or its self-test failed | read `chat/chat.log` in the state directory; see [the sandbox](/chat-server/#the-sandbox-of-the-chat-server-child). On a kernel without Landlock the `chat sandbox` row only warns, and chat stays on |
| `lever doctor` `chat keys` row: "the current key is listed in retired.json" | a rotation stopped midway | run `lever identity rotate` again, with the broker stopped |
| `lever doctor` `operator record` row fails | `.lever-state/chat-operator-seen.json` is not a 0600 regular file of yours: until fixed, no message of another instance counts as an operator's | `chmod 600` it, or move it aside and let the broker write a new one |
| The page shows "Older messages are hidden" | the room was joined later or reopened, the messages rotated out, or they were dropped: signed with a key this instance forgot (`lever identity rotate --forget`) or with a bad signature (`lever doctor`'s `chat messages` row counts them). Messages of a retired key are not hidden: they show as past | nothing to fix |
| A message on the page is marked unverified | it is signed by a key of another instance this instance does not pin: an instance not in `chat.instances`, or one whose pin was forgotten | pin that instance (its id and fingerprint from its operator) if you trust it; no agent reads such a message either way |
| `lever start` or `apply` fails: "stage the pasta drop-in: containers in the jail still run with the old network setup, so lever changed nothing: run `lever stop`, then `lever start`" | the first bring-up after upgrading to 2.0 writes a pasta drop-in without the loopback mapping, and a running container keeps the mapping it started with | `lever stop` (it powers the jail off, which ends every container), then `lever start`: it writes the new drop-in and resumes the agents, each on its conversation |
| A worker reads phase `error` | its container exited, died or is gone (Claude exited, init failed, the guest restarted) | `podman logs <project>--<name>` in the jail and the exit code ([an agent that did not start](#an-agent-that-did-not-start)); `lever worker resume NAME` continues its conversation |
| `lever start` or `apply` fails: "the state directory is inside the tree, where the manager could rewrite the agent records"; every agent verb of the broker answers 502 | `.lever-state` (beside `lever.yaml`) lies inside `tree`, where the manager could rewrite the agent records, so no agent runs | keep `lever.yaml` outside the tree (move the instance, or point `tree` elsewhere), then `lever start` |
| 503 `tool <name>: backend unavailable` on a tool call | the tool's server isn't listening | `grep backend_unavailable .lever-state/broker.log` names the backend and the error; `lever doctor` (`tool backends` row); start your server |
| `lever apply` fails: "the broker on 127.0.0.1:8444 belongs to another lever instance" | another instance on this host uses the same broker ports | give this instance its own `broker.jail_port` and `broker.admin_port`; see [two instances on one host](#two-instances-on-one-host) |
| `lever start` fails naming a `manager.read_only` entry or a pinned directory ("config: manager.read_only entry …" or "config: <dir> (pinned while …)") | before every start of the manager, lever checks that each read_only entry and each pinned directory is a real directory reached through no symbolic link. One is missing, or it (or a parent) was replaced by a link, perhaps by an agent | restore the directory as a real directory, or remove the entry from `lever.yaml`; then `lever start`. A removed entry is dropped from the manager at that start |
| `lever start` exits **3**: "start-manager: resume of the manager failed. lever did NOT delete the manager …" | podman could not start the manager's container (a missing image, a podman fault in the guest). lever keeps the record and the conversation; it never starts a fresh manager on its own after a failed resume | run `lever start` again — a transient failure clears; `lever doctor` (manager row) for the cause. To give the session up, run `lever start --fresh` (it backs the conversation up first; `--keep-conversation` resumes the new manager on it). In a script, test the exit code (3), not the text: the message ends with the runtime's own words after "Cause:" |
| `lever start --fresh` fails: "start-manager: --fresh: deleting manager … failed, so nothing was created and no enrolment ticket was staged" | podman could not confirm that the old manager's container is gone. That container mounts the tree and could redeem the new manager's enrolment ticket, so lever keeps the record, stages no ticket and creates nothing. The conversation was backed up before the delete | in the guest, as the jail user: `podman ps -a --filter name='^<project>--<manager>$'`; if it is still listed, `podman rm -f <project>--<manager>`; then `lever start --fresh` again |
| Changed `manager.image` (or rebuilt under a new tag) but the manager still runs the old image; doctor's `manager image` row fails | a running manager keeps its container, and with it its image, until its next start | `lever stop && lever start`: the manager starts on the configured image, on the same conversation |
| Doctor's `agent lever version` row fails | the agent image's in-jail code does not match the host `lever`: its `lever_jail_abi` label differs from the host's jail ABI (or, on an image without that label, its `lever_version` release differs). The tag names only the arch, so any `make lever-image` on the host (a throwaway instance, another checkout) replaces it. A release that changed no in-jail code keeps the jail ABI, so the row passes and shows the release difference as information | rebuild from the host lever's source: `make lever-image LEVER_IMAGE_FORCE=1`, then any instance image built `FROM` it; `lever apply`; `lever stop && lever start` to start the manager on it (the conversation is kept) |
| On `lima` with `egress: open`, every agent turn ends in `Request timed out` (about 4.5 min) while `lever start` looks fine; doctor's `guest DNS` row fails | the guest resolver is a nat DNAT to the host alias on a per-boot port, which the `LEVER_EGRESS` alias DROP swallowed (lever < 0.22.2, lever#34); in the guest, `sudo iptables -L LEVER_EGRESS -v -n` shows the `-d <alias> DROP` counter climbing with every lookup | upgrade lever and re-run `lever apply` — the open posture now ACCEPTs the live `LIMADNS` DNAT targets ahead of the alias DROP; `lever doctor`'s `guest DNS` row confirms a lookup completes |
| Doctor's `manager agent` row says the manager is `stalled` over an `Up` container | the manager reported `working` and nothing was heard from it for 15 minutes: it cannot reach the model API (guest DNS, an outage), its credential expired, or a turn is stuck. An idle manager at its prompt is not failed | `lever attach` shows the harness (a stuck call ends in `Request timed out`); check the `guest DNS` and credential rows; `lever stop` then `lever start` restarts the harness |
| Doctor's `manager agent` row: the manager is stopped, or `lever start` logs that a stopped manager starts in a new claude session | the record was stopped (`lever conversation new` stops it to end a session, and leaves it stopped when a later step fails); a stopped record's next start is a new session | `lever start`, then `lever attach` and `/resume` to pick the old conversation (it stays in the agent home) |
| `lever-manager agent resume <w>` returns 502 after `lever stop && lever start`; the audit detail ends in `statfs …/lever/tickets/<w>: no such file or directory` | the worker's ticket directory is a tmpfs under the run user's `XDG_RUNTIME_DIR` and the jail restart emptied it; before 0.22.4 the resume verb never re-staged a ticket (lever#36) | upgrade lever; on an older version, stage one through the admin route (`curl -X POST 127.0.0.1:8444/worker-ticket -d '{"worker":"<w>"}'`) and resume again |
| `lever apply`/`start` fails at `load-image`: "payload does not match any of the supported image formats … trying to reuse blob … readlink …/overlay/l/: no such file or directory", maybe after podman's "storage corruption might have occurred" | the jail's podman store holds a damaged layer left by an earlier failed or interrupted load, and podman picked it to reuse; the image archive is fine. Doctor's *podman storage* row counts the layers no image uses | back up the guest's `~/.lever/agents`, then as the jail user `podman system reset --force`, then `lever start` without `--fresh`: see [recovering the jail's podman store](#recovering-the-jails-podman-store) |
| `lever start` prints that the manager reads `error` and its container exited with code 70 | the tmux server in the manager's container ended under claude: a crash, or a kill, usually the guest's OOM killer | nothing more: `lever start` resumes it on its conversation. `sudo dmesg` in the guest names an OOM victim; in a Lima jail the guest keeps a crash core in `/var/lib/lever/cores` (see [tmux server crashes](#tmux-server-crashes) and [a manager that died](#a-manager-that-died)) |
| The attach view is frozen (or keeps an old terminal's size) while the agent works | a stale tmux client: an earlier attach whose terminal went away is still attached | `Ctrl-L`; else `Ctrl-b d` and `lever attach --detach-others`, which detaches the stale client (a plain `lever attach` leaves it attached; see [a frozen attach view](#a-frozen-attach-view)); `Esc` leaves Claude Code's background-agent view if a stray key opened it |
| Manager boots into a stale/odd state | suspect the tree, not the thread | see [security-model §5.1](/security-model/config-trust/) — `--fresh` resets the conversation, not the tree |
| Doctor nags `skipped-modified` about a SKILL.md / CLAUDE.md you customized on purpose | your edits aren't recorded as accepted | `lever init --adopt` — records them as your baseline (host-side); doctor then passes, and any change *past* that baseline still fails as "modified since adoption" (tamper signal preserved) |
| `lever start` printed `is up.` but the manager is dead moments later, or doctor's `manager agent` row fails | the harness died after its container started: a failed boot in `lever-agent init` (enrolment, Claude Code's settings), a Claude that exits at once, a killed tmux server | after a start or resume, `lever start` waits until claude's tmux pane in the manager container is alive (up to 2 min: init runs boot first), then until claude reports that its session started (lever's `claude-ready` hook, up to 2 min more), and reports the manager up as soon as it has. A claude whose pane stays alive but which never reports in the 2 min (a dialog that waits for a key before its session starts, a `/tmp` claude cannot write, hooks disabled in its settings) is not failed: lever falls back to the 3 s settle window and its second look at the pane and container, and if they pass reports the manager up with a warning; `lever attach` shows what claude waits at. A death during that window still fails. `lever start` on a terminal attaches to a manager it has just created as soon as the pane is alive, and to a resumed one after the same wait as without a terminal. Either way `start` looks at the manager again after you detach, reporting `is not running after the attach ended` with what it saw; `--no-attach` and `lever apply` always wait. It reports `came up, then died` when the container stops, the record leaves running, or the pane dies before the report; a claude that exits before it comes up while tmux still answers is `came up, then died: claude exited before it came up`. It reports `did not come up` when the container runs but no tmux server answers in it after the wait (init's boot still running or hung). When the container exited, the error ends with its exit code and init's fixed hint ([a manager that died](#a-manager-that-died)). The container log in the guest (`podman logs <project>--<manager>`) holds init's last lines. Fix the cause, then `lever start` again |
| `lever start` (or `apply`) warns `the manager's claude never reported its session start to lever` | claude's tmux pane stayed alive for 2 min, but lever's `claude-ready` hook never wrote its file: claude most likely waits at a dialog before its session starts (a trust, login or update prompt), cannot write `/tmp` in the container, or runs with hooks disabled in its settings. With no readiness signal lever used the 3 s settle window and a second look at the pane (or, when the pane cannot be read, the container) instead, and counted the manager up | `lever attach` shows what claude waits at; answer or fix it. Check that `/tmp` in the manager image is writable and that the agent's `claude_settings` do not disable hooks. A death during the window still fails the start |
| `lever start` (or `apply`) prints `start-manager: manager "<name>" still starting — …; 45s elapsed` | a manager start takes a while: the container start, init's boot and claude's start up to its session start can run over a minute | nothing: it prints a line about every 15 s with what it waits for, the record's phase and container, and the time since the start. A line that repeats the same stage for minutes names where it is stuck |
| The manager start fails (`claude exited before it came up`, or `came up, then died`) and doctor's `claude background sessions` row warns | the conversation was moved into a Claude Code background session (`/background`, `/bg`, the left-arrow key) before the last restart; its session records name the old container, and `claude --continue` refuses | move the stale records aside in the agent home, then `lever stop && lever start`; see [background sessions and /login](#background-sessions-and-login) |
| Doctor fails "modified since adoption" | something changed a scaffold after you adopted it — possibly an agent (the tree is agent-writable) | review the diff first; if the change is yours, re-run `lever init --adopt`; if not, `lever init --force` restores framework content |

## Two instances on one host

Each instance is its own directory: its `lever.yaml`, its tree and its `.lever-state/`. Two
instances can run on one host at once, but they share the host's loopback ports, and `lever.yaml`
validation sees only its own file, so it cannot catch a clash between them. Give the second
instance:

- **its own `name`.** The jail VM is `lever-<name>`; two instances with one name share a VM.
- **its own broker ports**, `broker.jail_port` and `broker.admin_port` (defaults 8443 and 8444).
- **its own remote port** when remote access is on, `remote.port` (default 8445); see
  [several remote-enabled instances](/remote-access/).
- **its own tool ports**: each supervised tool's `backend` port, and a whisper tool's
  `-whisper-port`.

```yaml
# instance B's lever.yaml
name: assistant-b
broker:
  jail_port: 8453
  admin_port: 8454
  # and each supervised tool's backend on a port instance A does not use
```

**Keep each instance's `manager.allow_ports` off the other's ports.** Validation refuses an
instance's own admin port and tool ports in its `allow_ports`, but not another instance's: listing
instance A's admin port in instance B's `allow_ports` hands B's agents A's unauthenticated admin
API.

**A broker is never shared.** Each instance has a random instance id, made on first use in
`.lever-state/instance-id.json`, and its broker reports it on `/epoch`. `lever apply`, `start` and
`reload` reuse or restart a running broker only when it reports this instance's id (or, for a broker
from an older lever, as below). When another instance's broker answers on the configured admin port,
they stop with an error that names the ports to change, and leave that broker running. `lever
revoke` and `lever broker bump-epoch` refuse it the same way, so a revoke never reaches the other
instance's agents. A broker started by a lever that predates the id reports none: apply restarts it
when this instance's `broker.pid` names a live process, then checks the port fell silent, and
otherwise refuses. Once it has started its broker, apply waits only for a broker that reports this
instance's id, this binary's version and this config's hash: any other broker that answers makes
apply fail at once, and it is never used. A copied instance directory makes its own id on its first
apply (the file records the directory it belongs to), so a copy and its original never pass for one
another; the copy's `broker.pid` and `remote.pid` name the original's processes, so its `lever
stop`, `reload` and `apply` remove them and never signal them. Moving an instance looks the same to
lever (a new id, the pid files dropped): stop it (`lever stop`) before you move it.

`lever doctor`'s `instance ports` row warns when a configured port is held by a process that is not
this instance's: another instance's broker on the broker ports, or any listener on a port whose
process of this instance (the broker, its tools, the remote proxy) is not running. It names the
holder when `lsof` can see it.

## Deploying an image as an archive

A host that only runs an instance does not need Docker. Build the agent image where Docker is
(`make lever-image`), save it, and ship the archive with the instance:

```sh
docker save -o images/lever-claude.tar lever.local/lever-claude:arm64   # on the build machine
```

```yaml
manager:
  image: lever.local/lever-claude          # the tag inside the archive (arch-resolved, as always)
  image_tar: images/lever-claude.tar      # instance root, outside the mounted tree
```

`lever apply` streams the archive straight into the jail's container runtime and never consults
the host Docker store; the "already loaded" skip compares the archive's config digest with the
image ID in the jail, so a re-apply with an unchanged archive streams nothing. `lever doctor`
reads the baked Claude Code version from the archive. A worker with no `image:` runs the manager
image and ships in the same archive; a worker with its own `image:` names its own `image_tar`.
One `docker save` of several tags writes shared layers once and loads every tag. Add the archive
to `.gitignore` when the instance root is a repository. Details:
[`image_tar`](/reference/config/#manager).

To upgrade the image, replace the archive and run `lever apply` (the digest changes, so it
streams), then `lever start --fresh` to recreate the manager onto it — a plain `start` (or `stop && start`)
resumes the record on the image it was created with.

## Health: is the instance up?

`lever health` runs the essentials of `lever doctor` and exits non-zero
when one fails, for a script or a monitor to read:

```sh
lever health            # a row for each check; exit 0 when all pass
lever health --json     # {"ok": true, "checks": [{"name", "ok", "detail", "fix"}]}
```

The seven rows are the broker (it answers on its port), the manager (its container runs and its last
turn did not end in an error), the manager's image (its record runs the configured one), the VM's
DNS (open egress only: a public name resolves), the VM size (the VM's real memory and CPUs beside `lever.yaml`'s; Lima only), the memory budget and the model credential (its file, and that the model API takes it). Nothing is changed.

**A credential the model API refuses.** When a token or key expires or is revoked, every agent's turn ends in
an error that only its own terminal shows. The broker sees the refusal: `lever health` and `lever doctor` then fail
their *model credential* row, with the time since which no call has worked, from the first refused call on. The row
passes again after a new credential is in place, or a call works. The broker keeps this in memory, so after it
restarts the row passes until the next refused call. A 403 counts only when its message is about the credential:
an agent that asks for a model the account may not use gets one too.
With notifications on, an operator's devices [are told](/remote-access/#notifications) when it starts.

A program on another machine asks the broker's own, narrower view over ssh: the remote-verb
`health` prints one JSON line (`ok`, the manager's phase, how many other agents run, are suspended
or are otherwise, the memory budget, and `model_refused` while the model API refuses the credential) and exits
non-zero when the manager is not running or the credential is refused. It
names no agent. Its counts, and the memory budget it reports, are of the whole instance, not of the
key: like `list`, it shows an ssh key how loaded the instance is.

## Backing up and restoring an instance

An instance is three things on the host and one in the VM.

| What | Where | Copy it | Needed to restore |
|---|---|---|---|
| **Config and boot files** | `lever.yaml` and every file it names at the instance root: prompts, instructions, `image_tar` archives, `templates_dir`, `image_build` contexts, and the secret files (`api_key_file`, `oauth_token_file`, the operator's signing key, wherever they live) | any time: lever reads them (`lever init` and `lever apply` write only scaffolds and `.lever-state`) | **yes** |
| **State** | `.lever-state/` (below) | after `lever stop`, for a consistent copy; a copy of a running instance catches each file at its own moment (JSON files are replaced by rename, but a log being appended can end in a half line, and two files may disagree) | **yes** |
| **The tree** | the directory `tree:` names: the agents' workspaces | `lever tree snapshot` once [`tree_backup`](#tree-backups) is on, or a copy after `lever stop` | **yes** |
| **The VM** | the agents' homes (each conversation), the container images, podman's store | not copied: `lever start` makes it again | no; see below |

Inside `.lever-state/`:

- **Identity and trust, restore all of it:** `ca.crt`, `ca.key`, `broker.key`, `broker.pub`,
  `revocation.json`, `identity/` and `instance-id.json`. Without the CA every agent's certificate
  stops verifying, without `identity/` the instance is another one to every room it was in, and
  without `instance-id.json` (it also names the state directory the instance was made for) lever
  makes a new id.
- **Records and data:** `agents.json` (spawned agents' registry), `runtime/agents.json` and
  `runtime/instructions/`, `chat/` (the store and its format file), `chat-records/`, `chat-operator-seen.json`, `chat-verified.jsonl`,
  `sent-ledger/`, `usage-ledger/`, `message-queue/`, `sessions.jsonl`,
  `worker-sessions/`, `skills*.json`, `directives.json`, `daily-reset.json`, `push/` (the page's
  notification subscriptions), `remote-audit.jsonl` and `voice-models/`.
- **Archives and conversation backups:** `agent-archives/` (every destroyed agent's workspace and
  conversation), `agent-conversations/` (the backups of spawned agents: daily for a long-lived one, and one at each destroy),
  `conversations/` (the manager's last ten; `lever conversation backup` adds one now).
- **The tree's snapshots:** `tree-backups/` (see [Tree backups](#tree-backups); copy it with
  `lever tree lock -- <copy tool>`, which keeps garbage collection from changing it meanwhile).
- **Not worth copying:** the `*.log` and `*.pid` files, `*.sock`, `*.lock`, `runtime/locks/`,
  `logs/`, `tool-logs/`, `guest-logs/`.

**What a lost VM costs.** The VM holds each agent's home, and so its conversation. `lever destroy`, or a
VM that is gone, removes every agent's home and, with it, the agents' records
(`runtime/agents.json`); the backups above stay. So what comes back is: the manager's
conversation (`lever conversation restore`), every destroyed agent's workspace and conversation as
a new agent (`lever agent restore NAME` spawns it again under a new name, from the archive), and
everything in the state and the tree. Restoring `runtime/agents.json` from a backup brings back
agent records whose homes are gone: such an agent starts with an empty home. A worker's or a live spawned agent's
conversation comes back only from a backup of it: `lever conversation backup` is the manager's, and the
broker's own backups of spawned agents are described under [Idle agents and backups](#spawned-agents).

**Restore, onto a new or rebuilt VM, at the same path:**

1. Install the same `lever` (or a newer one: see [upgrading](#installing-and-upgrading-without-a-terminal)).
2. Put the backup back: the instance root's files, `.lever-state/` and the tree, at the path the
   instance had. (`instance-id.json` names the state directory the instance was made for, so a
   different path is [another instance](#two-instances-on-one-host), not a restore.) Put the
   `image_tar` archives back too, or build them again.
3. `lever start` (or `lever apply` from a script). It creates the VM, loads the images, starts the
   broker with the restored CA and key, and starts the manager on a new conversation.
4. `lever conversation restore` puts the manager's newest backup into it.
5. `lever agent archives`, then `lever agent restore NAME` for each destroyed agent to bring back (each
   becomes a new agent under a new name).

`lever health` and `lever doctor` then say whether it is whole. The stack e2e does this: it backs up an
instance, destroys the VM, deletes the instance's files, restores them and checks that the CA, the
instance's identity, the chat history and the archives are the same and the manager's conversation
is back.

## Installing and upgrading without a terminal

Everything here runs from a script: `lever apply` is `lever start` without the attach, and
`lever health --json` is its check.

**Install, at a pinned version** (`VERSION` such as `2.0.0`; Linux or macOS, `OS` and `ARCH` as the release names them):

```sh
base=https://github.com/stevegeek/lever/releases/download/v$VERSION
curl -fsSLO "$base/lever_${VERSION}_${OS}_${ARCH}.tar.gz"
curl -fsSLO "$base/checksums.txt"
grep " lever_${VERSION}_${OS}_${ARCH}.tar.gz\$" checksums.txt | sha256sum -c -     # shasum -a 256 -c on macOS
tar -xzf "lever_${VERSION}_${OS}_${ARCH}.tar.gz" -C /usr/local/bin      # as root, or name a directory of yours on PATH lever lever-tool-github lever-tool-whisper lever-tool-tts
[ "$(lever version | cut -d' ' -f1)" = "$VERSION" ]
```

Then put the instance in place (its `lever.yaml` and files from your own repository, or `lever init` for a
new one), the agent image where `lever.yaml` names it (an `image_tar` archive built where Docker is, as in
[Deploying an image as an archive](#deploying-an-image-as-an-archive); a template can build its own
on top of it with [`image_build`](#building-a-templates-image-from-a-recipe)), and run:

```sh
cd /path/to/instance && lever apply && lever health --json
```

`apply` exits non-zero at the first failed step and names it; another lever command holding the
[lifecycle lock](#the-lifecycle-lock) makes it exit `6` (`--wait DURATION` waits for it).

**Upgrade.** Read the release's changelog first: an entry under *Upgrade* says when the Jail ABI
changed, which means the agent images must be rebuilt (`lever doctor` fails its version row until
they are). Then, from the instance:

```sh
lever stop                       # suspends the manager and every agent; conversations are kept
# install the new lever (as above), and the new image archive, or let image_build make the recipes' images
lever apply && lever health --json
```

- **The manager** is started again by `apply` on the same conversation, on the image `lever.yaml`
  names now (a manager keeps what it started with while it runs; `lever stop` and `lever start` is how
  a change reaches it).
- **Workers and spawned agents** stay suspended after the stop and the upgrade, until the manager,
  `lever worker resume`, the ssh `resume` or `autostart` resumes them. A resume runs the image in the
  agent's record, which is the one it was created on: a new image reaches a
  spawned agent through [`lever agent update`](#moving-a-long-lived-agent-to-a-new-image) while it is suspended,
  and a worker through its recycle. When the Jail ABI changed, a resume moves the agent itself (see
  [the same section](#moving-a-long-lived-agent-to-a-new-image)).
- **Nothing is lost:** conversations, workspaces, queued messages and archives are all in the state or the VM's
  disk, which a stop keeps.
- **Start the VM through lever.** A VM that something else started (`limactl start` by hand, after a
  host reboot or an upgrade of Lima) runs its qemu outside the no-swap scope `lever start` puts it in, and
  `lever doctor` then warns about host swap. `lever stop` and `lever start` clear it.

The stack e2e covers this with a suspended spawned agent: it stays suspended across the stop and the
`apply`, keeps its home and resumes on it.
## Building a template's image from a recipe

A template can name a recipe instead of a prebuilt image, so no image work is done on a personal
machine (no Docker, no `docker save`, no archive to copy):

```yaml
templates:
  - name: webapp
    dir_root: webapps
    image_build:
      context: images/webapp        # at the instance root, outside the tree
      args: {MISE_VERSION: 2026.11.7}
    resources: {memory: 4GiB}
    max_instances: 4
    max_running: 2
```

```dockerfile
# images/webapp/Containerfile
ARG BASE
FROM ${BASE}
ARG MISE_VERSION
RUN ...
```

`lever start` and `lever apply` build what is missing, as the step `build-image` (with progress, like
`load-image`), inside the VM and on the manager's image, after the images are loaded. Packages
download, so the instance's egress must be open. The build is not given a credential or the
broker, and `--pull=never` means the only image it can start from is `${BASE}`. The image's name is
a hash of everything in it: the recipe's files, the Containerfile's name, the arguments, the base
image, Lever's version and the Jail ABI. So:

- the same recipe is the same image and is built once;
- after a Lever upgrade (a new version, often a new Jail ABI) or any change to the recipe, the next
  `lever start` builds a new image, and agents spawned from then on run it;
- agents already running keep their image; to move a long-lived one, [update it](#moving-a-long-lived-agent-to-a-new-image);
- older built images that no agent record uses are removed after a build.

A failed build fails the `lever start` with the template's name; its full output is in
`.lever-state/image-builds/<template>.log`, and `lever doctor` shows each template's image as built,
not built yet or failed (and agents still on an older one). A recipe's context holds regular files
and directories only, so a link refuses it. The base image's identity counts, too: when the
manager's image comes from an `image_tar`, a new archive is a new base.

Some limits to know. The recipe's directory must sit beside the tree, never above it. The name of an
image is made when the config loads, from the files as they are then: a file changed before the
build ends the build (run `lever start` again). A base image loaded from the host's Docker (no
`image_tar`) that is rebuilt under the same name is not seen as a change; a new Lever version, or
an `image_tar` archive, is. The build's `RUN` steps use the VM's own network, so they can reach
what the VM reaches; a recipe is as trusted as the `lever.yaml` that names it. Older built images
are removed only after a build, and only for templates still in the config.

**Moving an `image_tar` template to a recipe.** Put the project's Containerfile and the files it
copies in a directory at the instance root, change its first line to `ARG BASE` and `FROM ${BASE}`
(where it had `FROM lever-claude:<tag>`), and replace the template's `image` and `image_tar` with
`image_build: {context: <dir>}`. `lever start` builds it. Agents spawned before the change keep the old image until
you update them.

## Recovering the jail's podman store

The agent images and containers live in the jail's rootless podman store. That store can be
damaged in a way that the image archive is not, and then every image load fails.

**Symptoms.** `lever apply` or `lever start` fails at `load-image`, and podman's error (lever prints
its last lines) says `payload does not match any of the supported image formats`, with a cause like
`trying to reuse blob … reading layer … creating file-getter: readlink …/overlay/l/: no such file or
directory`, often after podman's warning that storage corruption might have occurred. Doctor's
*podman storage* row fails on that warning, or warns about layers no image or container uses. A
re-run of the same command fails the same way: the archive is fine, the store is not.

**Why it happens.** podman writes an image's layers into the store one by one while it loads it,
and records the image only at the end. A load that fails or is interrupted (a broken stream, a
full disk, Ctrl-C, a timeout) leaves the layers it already wrote with no image: orphan layers.
`lever apply` prunes dangling *images* after each load, but neither that prune nor any other podman
command before 5.x removes a *layer* that no image owns, so the orphans pile up. When a later load
looks for an existing layer to reuse, podman searches all layers, orphans included, and if it picks
one whose write never finished (its overlay link is missing), the load fails, every time.

**Check.** `lever doctor`, row *podman storage*: the podman version, the counts of images,
containers and layers, how many layers nothing uses and their size, layers flagged incomplete, and
podman's own corruption warnings. lever changes nothing in the store (podman's own startup cleanup
may run while the row reads it), and lever never deletes a layer. podman's "storage corruption"
warning fails the row; hints such as "layer not known", which also appear in working stores, warn. A count
read while a load is running includes the layers that load has written so far.

**On podman 5.x** there is a narrower repair: in the guest as the jail user, `podman system check`
lists the damage, and `podman system check --repair` removes damaged images and layers that nothing
has used for more than a day (`--max` changes the age). Take the backup in step 1 first. On podman
4.x this command does not exist, and the reset below is the only safe repair: deleting files from
the store by hand corrupts it further.

### What a reset loses and what it keeps

`podman system reset --force` deletes the whole podman store of the user who runs it.

- **Lost:** every image in the jail (`lever start` loads the configured images again, from `image_tar`
  or the host Docker store, and warms them, which takes a few minutes for a large image); every
  container, the manager's and the workers', with anything written inside a container outside
  its mounts (packages an agent installed at run time, for example); podman volumes and networks
  in the jail.
- **Kept:** the agent homes, where each conversation
  lives (bind mounts under `~/.lever/agents/`, outside the podman store), the tree, and lever's
  state on the host, the agent records in `.lever-state/runtime/` included. `lever start`
  re-applies lever's guest configuration either way. An agent that was running reads `error`
  afterwards; `lever start` resumes the manager, and a worker needs a resume.

### The runbook

1. **Back up first.** Open a shell in the guest as the jail user (`orb -m lever-<name>` or
   `limactl shell lever-<name>`). Do not use `lever stop` here: it powers the guest off, and the
   steps below need it running. Stop the agent containers so no agent writes its home during the
   copy or is killed mid-write by the reset (`podman stop --all`; on a damaged store it may fail
   for some containers, which the reset then removes). Then copy the agent homes to a place
   outside the podman store:

   ```sh
   (umask 077; tar -C "$HOME" -czf "$HOME/agents-backup-$(date +%Y%m%d-%H%M%S).tar.gz" .lever/agents)
   ```

   If a container still exists, this lists its bind mounts (and nothing else, so no environment
   value is printed):

   {% raw %}
   ```sh
   podman inspect --format '{{range .Mounts}}{{.Source}} -> {{.Destination}}{{println}}{{end}}' <container>
   ```
   {% endraw %}

   Copy any home directory outside `~/.lever/agents` the same way. Copy the archives off the guest
   if the guest itself is in doubt.
2. **Reset the store, as the jail user** (the same shell; not as root, whose store is a different
   one): `podman system reset --force`. If podman complains about `XDG_RUNTIME_DIR`, run
   `export XDG_RUNTIME_DIR=/run/user/$(id -u)` first.
3. **Bring the instance up again on the same records:** `lever start` on the host, **without
   `--fresh`**. The `load-image` step loads and warms the images again, and the manager record
   resumes with its conversation. `--fresh` would discard the conversation and is not needed.
4. `lever doctor`: the *podman storage* row should read `no orphan layers`.

If `lever start` then exits 3 (the resume failed), see the troubleshooting table; the record and the
conversation are still kept. To restore the backup, stop the agents (`lever stop --keep-vm`),
move the damaged `~/.lever/agents` aside and unpack the archive in `$HOME`.

## Nested virtualization

With [`nested_virt`](/reference/config/#top-level) the manager runs KVM guests inside the Lima
jail VM (to test lever itself, for example). That load runs the guest kernel's KVM code and the
host's nested SVM/VMX emulation, both less exercised than plain KVM. In one incident a Lima guest
(Ubuntu 24.04, kernel 6.8.0-146 GA) running a nested VM on an AMD host took a kernel page fault
on an idle CPU about 45 minutes after the nested VM started; the oops path faulted again (a
double fault on the stack guard page), then ran `kmsg_dump`, whose EFI pstore backend made an EFI
runtime call that hung in a spinlock. CPU after CPU soft-locked for about a day, until Lima
killed QEMU. lever answers that with three things: the guest recovers instead of hanging, a newer
guest kernel, and a `lever start` that resumes the manager after such a kill.

### VMs in a template's agents

`templates[].nested_virt: true` gives `/dev/kvm` to the agents of one template, and to no one else.
The manager's own device is still the top-level key; neither implies the other.

```yaml
templates:
  - name: vm
    prefix: v
    dir_root: vm
    nested_virt: true
    image: localhost/lever-vm:1     # an image with QEMU, and Lima if the agent uses it
    resources: {memory: 8GiB, cpu: 4}
    max_instances: 2
    max_running: 1
```

Run `lever start` after adding it: that checks the host, makes the guest's `/dev/kvm` usable and
restarts the broker with the new template. The agent's `resources.memory` must hold the VMs it runs: they count against its limit.

**An existing agent** keeps its conversation: suspend it and resume it (`lever worker suspend NAME`,
`lever worker resume NAME`), and it has the device, or no longer has it. Its image and its limits stay
those it was made with: while it is suspended, `lever agent update NAME` moves it to the template's
image, but a larger `resources.memory` is for new agents. Doctor's *agents' nested virt*
row names the templates, the running agents that hold the device, and those that differ from their
template.

**An existing VM** does not need to be created again when it already has `/dev/kvm`:
`limactl shell lever-<name> -- test -c /dev/kvm` exits 0. Lima gives an x86_64 guest the host's CPU
by default, so most VMs made without `nested_virt` have it. What else such a VM needs is applied in
place:

- **The device's mode** (0666): at the next `lever start`, with no reboot.
- **`no-kvmapf`**: every x86_64 Lima guest already gets it ([below](#what-needs-a-reboot)), with or without nested VMs.
- **The HWE kernel**: installed at the next `lever start`, and used after one `lever stop` and
  `lever start`. Under `egress: closed` lever cannot fetch it into a VM that already has its egress
  rules: run one `lever start` with `egress: open` first ([the guest kernel](#the-guest-kernel)). A nested VM runs without it, but the 24.04 release kernel (6.8) is the one that crashed
  under nested load, so on a VM created on 24.04 reboot before you rely on it. On 26.04 both kernels
  are the 7.0 series. `guest_kernel: ga` keeps the release kernel.

**What it means for the other agents.** They share the guest's kernel with the template's agents. A
crash under nested load takes them all down, and a bug in the kernel's KVM code could let such an
agent reach them ([security model §2.4](/security-model/jail/)). Where that matters, give the VM work
an instance of its own.

### Crash recovery in every Lima guest

Every `lever apply` and `lever start` converges these in every Lima guest, `nested_virt` or not
(an existing VM gets them on its next apply or start). `lever start` does it before it looks at the
manager. They are on by default and have no switch:

- **Sysctls**, in `/etc/sysctl.d/99-lever-crash-recovery.conf` and applied to the running kernel:
  `kernel.panic_on_oops=1` (an oops panics instead of leaving a half-dead kernel),
  `kernel.softlockup_panic=1` (a CPU stuck in the kernel panics), `kernel.panic=10` (reboot
  10 s after a panic; the kernel's default waits forever). `kernel.hung_task_panic` stays `0` and
  is written so: a task blocked in D state for two minutes is what slow guest disk I/O looks like
  (the first podman layer copy of a large image, a stalled host mount), and panicking on it would
  reboot a healthy guest. A hung task does not wedge the kernel; the oops and soft-lockup paths
  cover the failure that does. A side effect: a soft lockup the host causes now reboots the
  guest instead of passing (see [soft lockups the host causes](#soft-lockups-the-host-causes)).
- **No EFI pstore.** The panic path runs `kmsg_dump` too, so with the EFI backend registered a
  panic could hang in the same EFI call. On Ubuntu's 6.8 (24.04) and 7.0 (26.04) kernels
  `efi_pstore` is a loadable module, loaded at boot and registered as pstore's backend. lever
  unloads it now when it can, writes
  `/etc/modprobe.d/lever-no-efi-pstore.conf` (`blacklist` plus `install efi_pstore /bin/true`) so
  nothing loads it again, and adds `efi_pstore.pstore_disable=1` to the kernel command line
  through `/etc/default/grub.d/99-lever-crash-recovery.cfg` and `update-grub`. The parameter is
  honoured by the module and by a built-in backend, also when the initramfs loads it. The cost:
  an oops is no longer saved in EFI variables for the next boot; read it on the serial console
  log instead (below).
- **No KVM async page faults** (x86_64 guests). With them, a guest task that touches memory the
  host has swapped out sleeps until the host sends "page ready"; one lost notice leaves the task
  in D state in `kvm_async_pf_task_wait_schedule` for good (it was seen holding `claude`, a
  nested QEMU, `ssh` and `sh` for over an hour, and the same boot panicked with "Host injected
  async #PF in kernel mode"). lever adds `no-kvmapf` to the kernel command line in the same GRUB
  drop-in; the vCPU then waits for the page instead. The parameter exists only in the x86 KVM
  guest code, so an arm64 guest does not get it. The cost: a guest whose memory the host swapped
  out stalls a whole vCPU per fault instead of one task, so also keep the VM out of host swap
  (see [keeping the VM out of host swap](#keeping-the-vm-out-of-host-swap)).

The same step sets up the guest's capture of tmux server cores (see [tmux server
crashes](#tmux-server-crashes)); a failure there is a warning and does not stop the bring-up.

Each file is written only when its content differs, and `update-grub` runs only when the drop-in
changed or `grub.cfg` lacks one of the parameters. lever reboots the guest only as described under
[what needs a reboot](#what-needs-a-reboot) below.

**What a panic does to the VM.** The guest kernel asks for a reboot 10 s after a panic. What the
VM then does depends on Lima's driver: under **qemu** the guest reboots, unless Lima starts QEMU
with `-no-reboot` (then QEMU exits and the VM stops); under **vz** (Apple Virtualization.framework,
lever's default on macOS) a guest reboot usually stops the VM. Either way, `lever start` brings it
back (it starts a stopped VM) and resumes the manager (see
[recovery after a hard VM kill](#recovery-after-a-hard-vm-kill)). **Unverified as of this
release:** no panic has been forced on a lever-managed Lima VM under either driver, and lever does
not depend on Lima's source, so whether Lima passes `-no-reboot` to QEMU was not checked. Step 5 of
the [live test plan](https://github.com/stevegeek/lever/blob/main/CONTRIBUTING.md#live-test-plan-for-guest-hardening-and-nested-virt)
checks it.

**A guest booted without grub.** The command-line parameter reaches the kernel through grub, and
the kernel check reads grub's `/boot/grub/grub.cfg`. A guest that boots a kernel directly (a Lima
template whose `images` entry sets `kernel:`, rather than the cloud image's grub) never gets the
parameter, so apply and doctor report "reboot pending" for it forever. lever's own template boots
the cloud image through grub; with a custom one, add `efi_pstore.pstore_disable=1` (and
`no-kvmapf` on x86_64) to that kernel's command line yourself, or ignore the line.

#### Soft lockups the host causes

`kernel.softlockup_panic=1` panics on any soft lockup, including one the guest did not cause: a
vCPU that the host did not run for 20 s or more looks the same from inside. That happens under
heavy CPU steal on an overcommitted host, and can happen after the host sleeps or is suspended
with the VM running. The guest then panics and reboots (or stops), and every agent in it goes
down with it; `lever start` brings the manager back, workers are restarted as usual.

lever has no setting to turn it off, and an override file does not hold: every `lever apply` and
`lever start` rewrites `/etc/sysctl.d/99-lever-crash-recovery.conf` and sets the value in the running
kernel again. `sudo sysctl -w kernel.softlockup_panic=0` in the guest turns it off until the next
apply or start. If it bites repeatedly, give the VM fewer vCPUs than the host has free, keep the host
awake while agents run, and open an issue: a switch would be the fix.

#### What needs a reboot

The kernel command line (always, the first time, and once more on a VM converged before
`no-kvmapf` was added), and the EFI pstore backend when it could not be unloaded (built in, or in
use). The sysctls and the unload take effect at once.

When the bring-up started the VM itself (it was stopped, or new) and `grub.cfg` already holds
parameters the running kernel lacks, lever reboots the guest once, before it provisions anything in
it: `limactl stop`, then the same start (in the no-swap scope where it applies), then the check
again. It prints `jail: rebooted the guest once to apply no-kvmapf` (the parameters it applied).
A new kernel from `guest_kernel: hwe` boots in the same reboot. So after an upgrade one `lever
stop`, then `lever start`, is enough. There is at most one such reboot per bring-up, and a VM that
was already running is never rebooted, since agents may be working in it.

What is still pending after that, or on a running VM, prints `jail: reboot pending: …` (the line
names only what is missing); `lever stop`, then `lever start`, reboots the VM and keeps the manager
conversation. A reboot whose `limactl stop` fails while the VM still runs leaves it running with
the line printed; any other failure fails the bring-up, and the next `lever start` starts the VM with
the parameters.
Doctor's *guest crash recovery* row reads `/proc/sys/kernel/*`, `/proc/cmdline` and `/sys/module`
and warns until all of it is in place.

On **OrbStack** none of this applies: an OrbStack machine shares OrbStack's one kernel with every
other machine and container on the Mac, `kernel.*` sysctls are not namespaced, and that kernel is
OrbStack's, not lever's. lever changes nothing there, and the doctor rows say not applicable.
`nested_virt` is Lima only anyway.

### The guest kernel

[`guest_kernel`](/reference/config/#top-level) picks the Lima guest's kernel: `hwe` installs the
guest release's hardware-enablement kernel, `ga` keeps the release kernel the cloud image ships.
On a 26.04 guest (every VM lever creates now) `hwe` means `linux-generic-hwe-26.04`, and `ga` the
7.0 release kernel; until Ubuntu moves 26.04's HWE series to a newer kernel the two are the same
7.0 series, and `hwe` only installs the newest 7.0 build. On a VM created on 24.04 `hwe` means
`linux-generic-hwe-24.04` (well past 6.8) and `ga` the 6.8 release kernel. On any other release
`hwe` installs nothing and warns. Unset, it is `hwe` with `nested_virt` (the instance's or a template's) and `ga` without: the 6.8
GA kernel is the one that crashed under nested load, and an instance that runs no nested VM has
no reason to change kernels under it. lever installs the package on the next apply or start and then
warns that a reboot is pending until the guest runs the new kernel (`lever stop`, then `lever start`).
The GA kernel stays installed; grub's *Advanced options* menu still offers it. lever counts the
package installed only when dpkg says `install ok installed`.

The GA kernel also keeps getting updates (`unattended-upgrades` installs them), and lever does
not hold its metapackage: it is the kernel grub falls back to, so it should stay patched. Such an
update points `/boot/vmlinuz` at the GA kernel, because that link names the kernel installed
last, but grub still boots the newest kernel. The pending-reboot check therefore asks what grub
boots next: the first entry of `/boot/grub/grub.cfg` while grub's default is entry 0 (Ubuntu's
`GRUB_DEFAULT=0`), and otherwise (another `GRUB_DEFAULT`, or no readable `grub.cfg`) the newest
`/boot/vmlinuz-*` by version, the kernel Ubuntu's grub lists first.

The install normally happens on the VM's first apply, before lever's egress chain exists, so it
reaches the Ubuntu mirrors under either posture. `apt-get update` and the install each wait up to
2 minutes for the apt and dpkg locks, which cloud-init or `apt-daily` may hold on a fresh VM.
Later, when the package is still missing:

- **Egress closed in the guest.** When lever's egress chain ends in the closed posture's
  catch-all `DROP`, lever does not run apt at all and says so in a warning.
- **A failed install is stamped.** When the install fails, lever writes
  `.lever-state/hwe-install-failed.json` (mode 0600) with the VM's `/etc/machine-id` and the
  time. While the stamp names the VM and the instance's posture is `egress: closed`, apply and start
  warn and do not run apt, so they do not wait out apt's timeouts each time. An apply under the
  open posture tries again and removes the stamp when the package is installed; deleting the
  stamp makes the next apply or start try again. A recreated VM has a new machine id, so an old
  stamp does not apply to it.

Doctor's *guest kernel* row shows the guest's Ubuntu release and `uname -r`, and warns when
grub boots another kernel next (a reboot is pending), when `guest_kernel` is `hwe` and the
release's package is missing or the release has none lever knows, and when `nested_virt` runs on a
6.8 kernel.

**Known host/guest kernel pairs under nested load.** Fill this in as pairs are tested (no host
names). *Guest kernel* is the Lima guest's, the kernel that runs the nested VMs; *host kernel* is
the kernel under the Lima guest's QEMU.

| Host kernel | Host CPU | Guest kernel | Load | Result |
|---|---|---|---|---|
| 7.2.x | AMD (`kvm_amd nested=1`) | 6.8.0-146 (24.04 GA) | a nested VM run by the manager, about 45 min | crashed: oops, double fault, EFI pstore hang, soft lockups until QEMU was killed |
| 7.0.0-38 (24.04 HWE), itself a KVM guest of an AMD host | AMD Zen 5 (`kvm_amd nested=1`) | 7.0.0-34 (26.04 GA, cloud image) | two 2-vCPU nested KVM guests busy on CPU and memory, the Lima guest busy on all 4 vCPUs and on disk with fsync; 5 min | clean: no oops, lockup, RCU stall or KVM error in the guest's kernel log or serial log |
| same | same | 7.0.0-38 (`linux-generic-hwe-26.04`) | same; 5 min | clean, as above |

The two 26.04 rows are short runs on a host that was itself a VM (three levels of KVM, one more
than a Lima jail on a physical host has): evidence that the 26.04 kernel runs nested guests, not
the 24 h soak that step 9 of the live test plan asks for.

### Recovery after a hard VM kill

A guest killed hard (a wedged kernel, QEMU killed, a host crash) and started again leaves every
agent that was running in phase `error`: its record says it should run, and its container is
gone or exited. Nothing records the guest's boot for this, and nothing is suspended or recovered
by hand. `lever start` resumes the manager on its conversation (it prints the exit code first when
podman still lists the container; see [a manager that died](#a-manager-that-died)), and
`lever worker resume NAME` (or the manager's `agent resume`) does the same for a worker. lever
never uses `--fresh` for this.

### If a nested VM wedges the guest

1. With the crash recovery in place the guest should panic and reboot by itself within seconds of
   the oops or soft lockup. The manager does not come back by itself: run
   `lever start`, which resumes the manager (above).
2. If the guest stays wedged (no answer from `limactl shell <vm> true`, QEMU at full CPU), stop
   it on the host: `limactl stop --force <vm>`, or kill its QEMU process. Then `lever start`.
3. Keep the evidence. The guest console goes to the Lima instance directory on the host
   (`~/.lima/<vm>/serial*.log`), which holds the oops even when the guest could not write its
   disk, and Lima recreates those files on every VM start. lever saves them first (see
   [saved guest console logs](#saved-guest-console-logs)). After the reboot,
   `journalctl -k -b -1` in the guest may have the previous boot's kernel log, but journald
   rarely flushes the oops itself before a panic: trust the serial log.
4. Check `lever doctor`: the *guest crash recovery* and *guest kernel* rows should be green, and
   *last guest boot* names the saved logs and their first panic line. Add the host and guest
   kernels and the outcome to the table above.

A guest that does not panic but stops answering, with tasks in D state, may be waiting on a page
the host swapped out: doctor's *guest async page faults* row says so (below).

### Keeping the VM out of host swap

A Linux host under memory pressure can swap the Lima VM's QEMU process out like any other: in one
incident a host with zram swap and `vm.swappiness=150` had 19 GiB of a 24 GiB VM in swap
(`VmSwap` of the QEMU process) and 1.1 GiB resident. The guest still thinks that memory is RAM,
so whatever touches it stalls on the host's swap-in, and with KVM async page faults one lost
"page ready" notice hangs the faulting guest task for good. `guest_profile: small`'s zram and the
manager's `resources` caps work inside the guest; they do not stop the host swapping the guest
out.

On a Linux host every bring-up that starts a stopped VM (`lever start`, `lever apply`, `lever
conversation new` and `restore`, `lever reload`) starts it with

```
systemd-run --user --scope --collect --property=MemorySwapMax=0 -- limactl start ...
```

Lima's host agent and QEMU stay in that scope although they detach from `limactl start`: a
process keeps its cgroup across fork and `setsid`, and a scope lives while any of its processes
does. The scope is used only when both hold:

- **your user lingers** (`loginctl show-user $UID --property=Linger` is `yes`; turn it on with
  `loginctl enable-linger`). The scope belongs to your systemd user manager, which stops, and
  kills everything in it, at your last logout unless you linger, whereas a VM started from a
  login session survives that logout.
- **a probe scope really gets `memory.swap.max` 0**: the user manager must have the memory
  controller delegated (systemd's default on cgroup v2) and swap accounting must be on.

Otherwise, or when `systemd-run` cannot start the scope, the VM starts the old way and apply
warns why; the limit is never a reason not to start the VM. A running VM is not moved: restart it
(`lever stop`, then `lever start`) to get the limit; until then each bring-up warns that the running
VM's QEMU is outside such a scope. After an upgrade that one restart also brings `no-kvmapf`: the
bring-up reboots the guest once more by itself to apply it (see [what needs a
reboot](#what-needs-a-reboot)). `lever provision` does not read `lever.yaml`, so a VM it
starts always gets the scope when the host can give one. `host_swap: true` in `lever.yaml` starts it the
old way without the warning. A host with no swap device (`/proc/swaps` lists none) starts it the
old way silently, and doctor does not warn there. On macOS nothing changes.

**The trade-off:** memory the host may not swap must stay resident, so a host that runs short
reclaims other memory first and, when nothing else is left, its OOM killer can pick the VM's QEMU
(the largest process). Size `memory` to what the host can hold resident next to everything else
it runs.

Doctor's *VM host swap* row reads the QEMU pid from the instance's `qemu.pid`, its `VmSwap` from
`/proc/<pid>/status`, and the `memory.swap.max` of its cgroup or the nearest ancestor that sets
one. It warns above 1 GiB in host swap, and while the host may swap the VM out without
`host_swap: true`. Its *guest async page faults* row lists guest tasks in D state in
`kvm_async_pf_task_wait_schedule` (read as root through `sudo -n`; it samples a second time 5 s
later only when the first finds one, and a task whose context-switch count did not move is stuck)
and counts the kernel's hung-task traces in that function this boot. Stuck tasks do not recover:
`lever stop` (or `limactl stop -f <vm>` when that hangs), then `lever start`.

### Saved guest console logs

Lima recreates the VM's console and host-agent logs (`serial.log`, `serialp.log`, `serialv.log`
and `ha.stderr.log` in the instance directory, `limactl list <vm> --format '{{.Dir}}'`) each
time the VM starts, and the guest keeps no crash record of its own (EFI pstore is off, above). So
before `lever apply` or `lever start` starts a stopped Lima VM, lever copies those files to
`.lever-state/guest-logs/<UTC time>/` (for example `20261015T030405Z`; the directory is 0700,
each file 0600). Empty files are skipped, each copy keeps only the last 4 MiB of its file, and a
link or any other non-regular file is not copied (the apply warns). A set whose serial log holds
a kernel panic, oops or `BUG:` line is named `<UTC time>-panic` and kept apart from the others,
so routine restarts do not push it out. lever keeps the 5 newest sets of each kind: at most ten
sets, 160 MiB in the worst case.

A panic the guest recovers from by itself (it reboots 10 s later) leaves the VM process running,
so its trace stays in the live `serial.log` until the VM next restarts. `lever apply` and
`lever start` against a running VM look for such a line in that log and, once per VM run, save a
`-panic` set and warn; a later trace in the same run reaches the set saved before the next
start. A failed save is a warning; it never stops the bring-up. lever saves nothing when
`.lever-state` is inside the tree the agents mount (they could read, forge or delete the copies
there; apply warns), and `lever provision`, which runs without a `lever.yaml`, saves nothing.

Doctor's *last guest boot* row reads the guest's journal (`journalctl -b -1` through
`sudo -n`): it warns when the previous boot did not end with a clean shutdown, with the time of
its last journal entry, and when the newest saved set holds a panic line, which it prints. Treat
that line as a lead, not proof: any process in the guest, an agent's container included, can get
a line of that shape onto the console, so doctor prints only one line, cut to 200 characters with
control characters replaced. Only messages from the guest's PID 1 decide whether the previous
boot shut down cleanly. The row is a warning, never a failure, and not applicable on OrbStack.
Delete old sets by hand when you no longer need them.

### Breaking a reboot loop

If the guest oopses on every boot after `systemd-sysctl` has applied lever's file (a broken
kernel or module that faults early), `panic_on_oops` turns that into a reboot about every 10 s.
To stop it:

1. Stop the VM: `limactl stop --force <vm>`.
2. Start it with its console attached and interrupt grub (hold `Esc` or `Shift` as it boots; the
   cloud image hides the menu). Under qemu, Lima's instance directory has the serial console
   socket (`~/.lima/<vm>/serial*.sock`; the name depends on the Lima version), for example
   `socat -,raw,echo=0 unix-connect:<socket>`. Under vz, use the VM's console as your Lima version
   offers it.
3. Either pick the previous kernel under *Advanced options* (the GA kernel stays installed), or
   edit the `linux` line and add `sysctl.kernel.panic_on_oops=0`. `systemd-sysctl` applies
   `/etc/sysctl.d` after the kernel reads that parameter, so lever's file sets it back to 1; add
   `systemd.mask=systemd-sysctl.service` on the same line so the boot keeps 0.
4. Once the guest is up, fix the cause (remove the faulting module, pin the working kernel as
   grub's default) before the next `lever apply` or `lever start`: both set `panic_on_oops=1` again.

This path is unverified on Lima as of this release (the console steps vary by Lima version and
driver).

## Upgrading lever

1. Pull and rebuild: `cd lever_to && make all` (the host `lever`, `lever-tool-github`,
   `lever-tool-whisper` and `lever-tool-tts`), and if the agent-side binaries changed, rebuild the agent image
   (`make lever-image`, or `make lever-image-bins` + your instance's own image build), then
   `lever apply` to load it (or re-save it over the `image_tar` archive on a Docker-less host,
   then `lever apply`). The manager runs a new image from its next start
   (`lever stop && lever start`), on the same conversation. The agent-side binaries changed when the release's jail ABI did:
   `lever doctor`'s `agent lever version` row fails after step 3 if they did.
2. `lever init` — refreshes the scaffolded skills (your edited and adopted copies are left
   alone; `--check` to preview). If you've customized scaffolds and doctor nags about them, accept them once with
   `lever init --adopt`.
3. `lever reload` (or `lever stop && lever start` to also power-cycle the VM) — restart onto the new
   binaries/config.
4. `lever doctor` — every check green means the upgrade landed. The `agent lever version` row
   fails while the agent image's in-jail code is older than the host's (its `lever_jail_abi` label
   differs). When the new release changed no in-jail code, the row passes and names both
   releases: no image rebuild and no manager restart is needed.

### Upgrading from 1.x

This version has no code for a 1.x install. Upgrade it to 2.0.0-beta.1 first, with the upgrade tool
and the guide of that release, then to this one.

### Moving a Lima VM to Ubuntu 26.04

lever creates every new Lima VM from a pinned Ubuntu 26.04 LTS cloud image (one URL and sha256 per
architecture; Lima refuses an image whose digest does not match). Lima reads the image only when
it creates a VM, so upgrading lever does not change the release of an existing VM: a VM created
on Ubuntu 24.04 keeps running 24.04, and lever keeps provisioning it as before (the crash
recovery, `guest_kernel: hwe` with `linux-generic-hwe-24.04`, the doctor rows). Doctor's *guest
kernel* row names the guest's release and says when it is not the one new VMs get.

To move a VM to 26.04, recreate it:

1. `lever conversation backup` (the jail must be up).
2. `lever destroy`. It deletes the VM and everything in it: the agent homes,
   the podman store, and anything an agent left in the guest outside the tree. The tree and the
   instance's `.lever-state` are on the host and are not touched.
3. `lever start`. This is a first boot: it downloads the 26.04 image (about 0.9 GB, once per host),
   installs the guest packages, copies the agent image in again and starts the manager fresh,
   10-15 minutes in all.
4. `lever conversation restore`, which puts the backed-up conversation into the new manager.
   Workers start in the new VM with new conversations when the manager next starts them.
5. `lever doctor`.

Settings that apply at create time only (`disk`, `nested_virt`'s `/dev/kvm`) come from the
current config, so this is also the moment to change them.

**Never run `do-release-upgrade` in the guest.** lever does not support an in-place release
upgrade and never runs one. It swaps podman (4.9 to 5.7) under an existing rootless store, the
kernel, iptables, passt and the cloud image's services in one step, none of which lever's
provisioning, warm path or crash recovery has been checked against as an upgrade; under
`egress: closed` the guest cannot reach the mirrors and the upgrade stops halfway. The
recreate above is the tested path.

### Upgrading past 0.30.0: contacts, agent messages, files, push

- **The operator view is on with no new key.** With at least one `tier: contact` login, an
  operator login's agent list gains a Contacts section. (2.0 replaces it: an operator reads every
  room on the page, a contact's too.)
- **Agent messages and files need the new agent image.** `remote.agent_messages`,
  `remote.files` and `remote.push` are off by default. To turn on agent messages or files:
  `make lever-image` (and rebuild an instance image built from it), `lever init`, `lever apply`,
  then start the agents fresh: `lever start --fresh` for the manager (it backs the conversation up
  first; keeping it with `--keep-conversation` also keeps the skill it started with), purge and
  start for a worker. Push touches no agent: `lever apply` restarts the
  proxy with it.
- **More tools in every instance.** After an image rebuild, every instance's
  `lever-capability` server lists `contacts` and `chat_send`. (In
  2.0 `chat_rooms` and `chat_history` replace `contacts`, and `chat_send` takes a room and
  [files](/remote-access/#files-in-the-chat).)
- **Three new doctor rows:** `agent messages`, `files` and `push`. Each says `off` until you turn
  its feature on.
