---
title: Operations & recipes
nav_order: 9
---
# Operations & recipes

Recipes for running an instance day to day.

## Changing config on a running instance

The broker reads `lever.yaml` **once, at its own startup** — and a re-run of `lever up`/`apply`
deliberately keeps a healthy broker process running. So editing the config (new worker, new tool,
changed grants) and re-applying **silently changes nothing at the broker layer**: the symptom is a
correct-looking config plus unexplained denials ("unknown recipient", 403s for a grant you can see
in the file).

Use `lever reload`:

```sh
lever reload   # stops the broker, re-runs apply on the current config, spawns a fresh broker
```

It restarts the broker onto the edited config, re-reads the worker declarations, and re-applies
egress — but leaves the running manager container alone (apply's start-manager sees it already
running), so the **manager's conversation is preserved** and your TTY is not taken. It's the broker
half of a `lever stop` + `lever up` without the VM power cycle or the re-attach. CA, keys, and
enrolments all persist. (A full `lever stop && lever up` still works and additionally power-cycles
the VM if you want that.)

reload validates the edited config *before* it stops the broker, so a config typo fails with the
old broker still serving. If a later step fails (backend, image load), the broker can be briefly
down until you re-run `lever up` — the same recoverable window as a `stop`+`up` that fails midway.
The instance's single scion project registration (`register-project`) is idempotent, so reload's
re-run of apply is a no-op there — it's the broker restart, not a re-registration, that picks up the
edited worker list.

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

Workers and spawned agents run on Lever's own podman runtime, so the hub's cap on running agents
(`max_agents_per_broker`) counts only the manager. Loading the config still refuses more than
**100** agents running at once: the manager, the workers and every template's `max_running`
(or `broker.max_running_workers` when it is lower). In practice the memory budget limits you
first. Stop idle workers (`lever-manager agent stop <name>`) rather than keeping many running.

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

**Plan the change with the manager's next fresh start.** Two parts of it reach the manager only
when it is created again:

- **The verb is in the manager image.** `lever-manager agent recycle` exists only in a
  `lever-manager` binary of this release or later. Rebuild the image (`make lever-image`, and
  rebuild an instance image built from it), then give the manager the new image with
  `lever up --fresh --keep-conversation`, which keeps the manager's conversation (plain `--fresh`
  starts a new one).
  Until then the manager's old binary has no `recycle` command.
- **The skill changes on an instance with contact logins.** Setting `recyclable: true` on the
  first worker and running `lever init` changes the manager's `lever-operator` skill. While the
  manager's session was started on the old skill, contacts cannot post to the manager; that ends
  only when the manager starts fresh (plain `lever up --fresh`, which backs the old conversation
  up first; `--keep-conversation` would keep the old skill too). Make the config change and the
  image rebuild together, then run one `lever up --fresh`.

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

## Token usage

Every agent's Claude API calls go through the broker, which swaps the agent's capability for the
real key. The broker reads the usage each answer reports and records one line per Messages API
call in `.lever-state/usage-ledger/YYYY-MM-DD.jsonl` (UTC days, `0600` files in a directory no
other user can write, kept 400 days). The counts are the API's own, not the agent's, so an agent cannot hide
or inflate them.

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
  and `lever up` (which leaves them suspended: resume the ones you need). A broker that stopped in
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
  read their inbox. A spawned agent holds no hub token, so it cannot reach other agents through
  the hub either, and the web page cannot chat with a sealed one. Use it for agents that report
  through a tool or a file.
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
  from the transcript; it gets only its template's grants. Note that the transcripts are then in
  the tree, where the manager can read them, like the rest of the workspace.
- **Clearing out destroyed agents.** `lever agent gc --older 30d --force` deletes the archives and
  conversation backups of agents destroyed at least 30 days ago and drops their records, keeping
  only their names so they are never used again (`--dry-run` lists what would go);
  `lever agent archive-delete NAME --force` deletes one now. A workspace an
  `on_destroy: keep` template left in the tree is not touched. Run gc from a timer if you like.
- **In the web page.** With remote access on, the operator's logins see each active spawned
  agent after the workers, labelled with its spawn label (or its template), and can chat with it
  and wake it. Only the manager has a web terminal: for a worker or a spawned agent the terminal
  link opens a page that says to run `lever attach NAME` on the host. Every agent has a stable link,
  `https://<host>/lever/go/<name>/chat` or `.../terminal`; because names are never reused, a link
  always means the same agent, and after its destroy it says when and names its conversation backup
  (see [Remote access](/remote-access/#spawned-agents-and-stable-links)). Contacts never see
  spawned agents, and the chat's file exchange is not offered for them yet.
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

The caller then sends one of these commands. The brief of a spawn goes on stdin, at most 96 KiB,
and is the agent's task as typed.

```console
$ ssh lever-host spawn session --memory 8GiB PR 412: fix the flaky test < brief.md
{"name":"s-k3f7qa","template":"session","label":"PR 412: fix the flaky test","memory":"8GiB","ok":true,"phase":"running","exit":0}
$ ssh lever-host list
{"ok":true,"templates":[{"name":"session","max_instances":8,"max_running":2,"instances":1,"running":1,"memory_sizes":["4GiB","8GiB","14GiB"],"memory_default":"4GiB"}],"agents":[...],"memory":{"budget_bytes":32212254720,"used_bytes":8589934592,"free_bytes":23622320128}}
$ ssh lever-host suspend s-k3f7qa < /dev/null     # and resume
$ ssh lever-host destroy s-k3f7qa --stop < /dev/null
$ ssh lever-host archives < /dev/null
{"ok":true,"archives":[{"name":"s-k3f7qa","template":"session","label":"PR 412: fix the flaky test","destroyed_at":"...","workspace_bytes":81920,"transcript_bytes":40960,"restorable":true}]}
$ ssh lever-host restore s-k3f7qa --memory 16GiB < /dev/null
{"name":"s-p2xm4d","template":"session","memory":"16GiB","ok":true,"phase":"running","restored_from":"s-k3f7qa","exit":0}
$ ssh lever-host archive-delete s-k3f7qa < /dev/null
```

The whole grammar is `spawn TEMPLATE [--memory SIZE] [--obtain TOOL.OP[,TOOL.OP...]] [LABEL...]`,
`destroy NAME [--stop]`, `suspend NAME`, `resume NAME`, `list [--json]`, `archives [--json]`,
`restore NAME [--memory SIZE] [LABEL...]`, `archive-delete NAME` and `fetch NAME`. Each answer but a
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
`memory` totals (counted over every agent, the key's or not; absent with no budget). It also gives
each agent's `waiting_since` (while it waits at its prompt, as the broker last saw it; the agent
reports its own activity, so take it as a hint that it has finished) and, for a template with
`max_runtime`, its `deadline` and `on_deadline` (the broker's own record). A start or resume past
the deadline is refused with `past-deadline`. For a live agent, `list --json` also gives
`report: true` once `results/report.json` is a regular file in a real `results/` directory.
Nothing the caller sends reaches a shell or a flag.

`--obtain` grants the new agent only some of its template's `obtain`, named `tool.op` as the
template lists them (`--obtain web.search,github.read`); an entry the template does not grant is
refused with `bad-obtain`. The choice is kept in the agent's record: a broker restart keeps it, and
a restore of the agent keeps it too (a grant the template has since dropped stays dropped). So one
template can serve runs that need different tools. It narrows `obtain` only: the template's
`delegate` grants are unchanged.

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
  Run it after `lever stop` and `lever up` (which resumes the manager, not the workers), or whenever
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
  session can change only while it is the active one. The worker is not: its workspace, settings,
  hooks and `CLAUDE.md`, its `~/.claude.json`, and lever's message queue for it (a message queued for one
  conversation is delivered into whichever session runs next) are shared by every session. A host
  program serving untrusted readers should switch before it sends, never queue across a switch, and
  give the worker nothing worth taking.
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
        expiry: 720h        # a session not saved for this long is deleted at the next switch
  ```

  These are the defaults. Delete sessions you no longer need with `lever worker session delete NAME
  SESSION` (not the active one). `lever doctor`'s *worker sessions* row shows each worker's session
  and count, and fails when the store is not private.
- `export` writes the newest save: for the active session, the state at its last switch away. It
  refuses a terminal (the transcript is the agent's bytes) and a session of more than 1000
  transcripts.
- **From a host program.** The operator socket (`.lever-state/operator.sock`, 0600) serves the same
  verbs as POSTs with a JSON body: `/operator/worker/session/switch` and `delete`
  (`{"worker", "session"}`, and `"task"` for a new session), `list` (`{"worker"}`, answering
  `{"worker", "sessions": [...]}` as `list --json`), and `export` (`{"worker", "session"}`,
  answering the transcript as `application/x-ndjson`, or with `"archive": true` the stored gzip
  tar). Refusals carry the reason in `X-Lever-Reason`, as for the other worker verbs.

To bring workers up with the instance, set `autostart: true` on them in `lever.yaml`. After the
manager is up, `lever up` and `lever apply` then resume or start each one (a `worker-autostart NAME`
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

### Messages to an agent that is not running

A message to an agent that is suspended (by you, the manager or its template's `idle_suspend`),
stopped, or in any phase but running is queued by the broker, not refused. This holds for
`lever-manager msg send` from any agent and for `lever msg send`; the answer says `Queued for
NAME, not delivered`, the phase and how many messages wait. A recipient with no record is still
refused: start it first.

- **Delivery.** The queued messages go out in order on the agent's next start, resume or wake
  through lever (`lever worker resume`, `lever-manager agent resume`, a chat-page wake), and within
  30 seconds of it running again by any other way (`lever up` for the manager, a re-enrol bounce).
  Each is sent as a live send would be: the same marker, the same handling of the sender's text,
  and a host record written at delivery, so the recipient's `message_verify` names the sender's own
  kind. Under the marker lever adds `[lever: sent at TIME, queued while you were suspended]` (or
  `stopped`, or `not running`). A live send made in the 30 seconds before a queue drains can arrive
  before the older queued messages.
- **Waking.** `--wake` on either send also resumes the recipient to deliver now, in the background,
  when the sender may resume it (the operator any declared worker, the manager the workers it may
  drive; a worker may wake no one, and the manager is only ever brought back by `lever up`) and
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
- **Held by the hub (the manager only).** Workers and spawned agents are not on the hub, so this
  never happens to them: a send to one that went down in the meantime fails and nothing is pasted.
  If the manager is suspended after the broker reads it running and before
  the send (or the broker cannot read its phase), the hub holds the message itself and delivers it
  when the recipient next runs. The answer then says `Held for NAME, not delivered`. Such a message
  is outside the queue above: `lever msg list` does not show it, its expiry is the hub's (a day by
  default) and the hub drops it without telling you, the sender's later revocation does not
  drop it, and it may arrive before or after messages the broker queued. A queued message the hub
  held this way leaves the queue and is not sent again. Messages the hub holds for a recipient
  that is then stopped are dropped.
- **Seeing it.** `lever msg list [--to NAME]` shows what is queued (an agent whose queue directory
  cannot be read, for example one no longer private, is named and left out, and the audit log says
  why); `lever worker list`, `lever agent
  list --json` and remote-verb `list --json` give each agent's `queued_messages`.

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
| `logs/bringup-<command>-<time>.jsonl` | one record per `lever apply`, `lever up` and `lever acceptance`: each step with its time and outcome, and for a failed step the log lines shown with it; the last 10 runs are kept | a bring-up was slow or failed and the terminal output is gone; `lever doctor`'s *last bring-up* row summarises the newest |

scion prints `WARN settings file contains unrecognized keys (these will be ignored)
keys=[hub.project_id runtimes[*].type ...]` on every CLI call in the guest. It is harmless: scion's
legacy-format probe reads the v1 settings file before the v1 loader, which does read those keys
(scion writes `hub.project_id` itself). lever hides this one line from what it prints and from
the scion errors it shows, and records each distinct copy once per lever process (the broker: once per run) in `broker.log` (a
`msg="scion output hidden from the console"` line). Any other scion warning is still shown. You
still see the line when you run `scion` by hand in the guest, and `lever attach` may show it
briefly before the agent's terminal takes over the screen.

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
| `lever` | the few lines `lever` adds to `broker.log` (a scion line hidden from your terminal) |
| `lever-tool-<name>` (the tool's program, e.g. `lever-tool-db`) | `tool-logs/<tool>.log`, named after the tool in `lever.yaml`: the broker writes each supervised tool's output there |
| `remote-proxy` | `remote.log` |
| `lever-agent` | in the agent's container, with `cmd=<verb>`. In a worker or spawned agent, `init` (PID 1), boot and the `gateway` and `renew` sidecars all write to the container's log (`podman logs`; see [an agent that did not start](#an-agent-that-did-not-start)). In the manager, `boot` (scion's pre-start hook) writes to the container's log and the sidecars to `~/.scion/services/logs/lever-gateway.stderr.log` and `lever-renew.stderr.log` in its home. `serve-capability` writes to Claude Code's MCP server log |

A daemon that fails to start ends its file with the plain `Error: …` line `lever` prints. Files
written before 0.36.0 keep their old lines; `lever doctor` reads both.

Every line passes one redaction rule before it is written, in its message and in each field: an
env value in a `podman run` argv, Anthropic, GitHub and scion hub tokens, a JWT, an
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

`lever apply`, `lever up` and `lever acceptance` list their steps as they run: the jail's
(start VM, guest hardening, guest state, packages and runtimes, scion, egress firewall, nested
virt), then apply's numbered steps, then the manager's. *Guest state* reads, in two guest calls,
what the jail steps after it check; on a jail that is already provisioned those steps then say
*already provisioned*, *verified, unchanged* or *unchanged* instead of running (the firewall is
always compared rule for rule, never assumed). The first bring-up after a VM restart provisions in
full once. On a terminal one live line shows the running step, what it waits for
(Lima's boot stage, "hub not answering yet", the manager start's stage) and its time; finished
steps scroll above it with their time and a note (*reused*, *already loaded*, *already loaded and warmed*, *already running*).
The run ends with its total and its slowest steps.

Some steps run alongside others. The host's scion build (*build scion on the host*) starts before
the VM and runs while it boots; for the scion pin of a release it downloads that release's prebuilt
scion instead. `broker-up` and every `load-image` (the load and the keep-id
warm-up, one image at a time) start with apply and run while `init-machine`, `scion-server` and the
registration steps run; `mint-manager-bootstrap` and the remote proxy wait for the broker, and
`start-manager` waits for the broker and every image. The live line shows the step in front and
names the others in brackets (`[6/11] scion-server (+ load-image …): hub not answering yet`);
`plain` marks such a step's start with *alongside the next steps*. When a step running alongside
fails, its FAIL line and log tail print at once and the run stops after the step in front ends;
when the step in front fails, the steps alongside are stopped and listed as *skipped (stopped: an
earlier step failed)*; after Ctrl-C they read *stopped: the run was interrupted*. The error names every step that failed. `--progress` (or `LEVER_PROGRESS`) chooses the
output: `auto` (the default: the live line on a terminal, else `plain`), `plain` (a timestamped
line per step, and a *still running* line every 15 s for a long one), `json` (one JSON object per
event), `quiet` (the header, warnings and failures only).

When a step fails, the list shows the step, its time, and the last lines of the log that explains
it: `broker.out.log` for broker-up, `remote.log` for the remote proxy, the hub's log in the jail
(`~/.scion/server.log`) for the steps that talk to the hub, Lima's `ha.stderr.log` for the VM start; credentials in those
lines are masked. An interrupted run (Ctrl-C) shows no tail.
The manager container's own log is never shown: it is the agent's word.

`LEVER_TRACE=1` adds a line for every external command lever runs (`limactl`, `scion`, `podman`,
`go`) with its time and exit code. Only the command's leading words are shown, up to the first flag,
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
| `msgstore/` | the web chat: every message between a login and an agent, with delivery and read marks, one directory per chat (only with `remote:`) | lever — each chat keeps its newest 4 to 8 MiB: past 4 MiB `log.jsonl` moves to `log.jsonl.1`, and older messages are dropped |
| `files-ledger/` | every chat upload and share with its sha256, one file per agent (only with `remote.files`) | lever — each file past 8 MiB moves to `<file>.1`; a file shared in a dropped generation can no longer be downloaded |
| `sessions.jsonl` | each agent's last fresh session start | lever — past 1 MiB it moves to `.1` |
| `runtime/agents.json` (lock `runtime/agents.lock`) | the record of every worker and spawned agent: image, workspace, mounts, limits, model, auth mode, desired state, next start mode, last reported activity, and the migration gate. No secret. Phases are not stored: lever computes them from the record and `podman ps` | lever — one entry per agent; a file that does not parse stops the agent runtime and is never replaced |
| `runtime/instructions/<name>.md` | each worker's and spawned agent's standing instructions, written when its record is created | lever — removed with the record |
| `runtime/events.jsonl` (cursors `runtime/events.read.json`) | the event log of the workers and spawned agents: their `report_status` changes (`COMPLETED`, `WAITING_FOR_INPUT`, `BLOCKED`, `IDLE`) and lever's own (`ERROR`, `DELETED`, `DELIVERY_FAILED`); `msg list` and `lever worker watch` read it | lever — past 4 MiB it moves to `.1` |
| `runtime/locks/<name>.lock` | each agent's lifecycle lock | lever |
| `voice-models/` | the Whisper and speech models `lever voice fetch` downloaded when no whisper or tts tool names its own `-models` (point the tool's `-models` here); never audio, a transcript or read-aloud text | **you** — lever never removes a model; delete one you no longer use |

The files lever bounds keep **one** previous generation: the current file plus its `.1`, so at most
about 2 MiB each (8 MiB for `chat-verified.jsonl` and a chat in `msgstore/`, 16 MiB for a
`files-ledger/` file), and older lines are gone. That is enough for
what lever reads them for (a message verifies for 24 hours), but it is not retention. Leave these
files to lever: do not point `logrotate` at them, since the broker reads both generations by name.

If you need the audit trail kept (who was allowed what, which directives were sent), the two things
to arrange yourself are the retention of `broker.log` and `remote-audit.jsonl` (the first stanza
above) and a copy of `directives.log` taken more often than it turns over — a nightly `cp` into
dated files is enough on any instance that does not send directives by the thousand. The ledgers
and the message store hold message **text**; ship them off the host only if you want that text
kept.

### The message store

`.lever-state/msgstore/` is where the broker keeps web chat. Each chat between a login and an agent
is one directory, named by a hash of the chat's id, holding `room` (the id), `log.jsonl`, its
rotation `log.jsonl.1`, `imported.jsonl` (history copied from the hub when `lever remote serve`
starts) and `.lock`. Directories are 0700 and files 0600. Only the broker reads and writes it.

- **Back it up** with the state directory. It is the only copy of web chat: the hub keeps none.
- **Retention.** Each chat keeps its newest 4 to 8 MiB. Older messages are dropped at rotation.
- **`lever doctor`** has a `message store` row: it fails when the directory is not yours, is
  writable by group or others, or is not a directory. The broker checks every directory and file
  it opens the same way; while the store is unsafe, the chat routes answer 503.
- A chat whose room left the config (a contact removed, an agent dropped from its `agents:`)
  keeps its directory, unreadable until the room exists again. Delete it by hand if you want it
  gone: the `room` file names the chat.
- With the state directory inside the tree there is no store and no web chat.

### The hub's log, inside the jail

The scion hub runs in the guest as a daemon and writes `~/.scion/server.log` in the run user's home
(the guest's default user). scion opens it in append mode and never rotates it; it is chatty at the
default level. Lever does not install a rotation for it, and the guest is not provisioned with one,
so add a drop-in in the guest. Get a root shell there with `orb -u root -m lever-<name>` (OrbStack)
or `limactl shell lever-<name>` then `sudo -i` (Lima), install `logrotate` if the guest lacks it
(`apt-get install -y logrotate`), and write `/etc/logrotate.d/scion-hub`:

```
/home/<run-user>/.scion/server.log {
    su <run-user> <run-user>
    weekly
    rotate 4
    copytruncate
    compress
    missingok
    notifempty
}
```

Use the path `echo ~/.scion/server.log` prints for the run user (a Lima guest's home is not always
`/home/<user>`). `copytruncate` matters here too: lever starts the hub and expects to stop it, so
the rotation must not restart it. `su` is needed because the file is in a user-owned directory. The drop-in lives on
the guest's disk: it survives `lever stop`/`up`, and `lever destroy` removes it with the machine.

### Running under systemd or launchd

Lever ships **no unit file**, and it is not a service in the supervisor's sense.
`lever up --no-attach` (or `lever apply`) is a one-shot bring-up: it powers the jail on, starts the
hub, starts the broker (and the remote proxy) as **detached** host processes with their own pid
files, and returns. `lever stop` stops those host processes by pid, suspends the manager and the
running workers, and powers the jail off. Nothing restarts a broker that dies; the next `lever up`,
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
ExecStart=/usr/local/bin/lever up --no-attach
ExecStop=/usr/local/bin/lever stop
TimeoutStartSec=15min

[Install]
WantedBy=default.target
```

Run it as the user that owns the instance (a user unit, with `loginctl enable-linger <user>` so it
starts without a login), with the same `PATH` your shell gives `lever` — the backend CLI
(`limactl`), and the Go toolchain the bring-up resolves, must be on it. On macOS the same two
commands go in a LaunchAgent (`RunAtLoad`), in the user's session; OrbStack itself must be running
first.

## Agent session heals

Two faults leave the manager's container up and most doctor rows green. lever heals both on the
manager's own record, with no restart, and the conversation is kept. Neither can happen to a
worker or a spawned agent: they run on Lever's own runtime, hold no hub token and report no phase
to the hub. So the heals below, and the ones for a worker's stranded created container and the
hub's start and stop claims, cover the manager only.

**An expired manager hub token.** scion gives the manager a 10 h hub token, and sciontool refreshes it
2 h before expiry with a timer that stands still while the host sleeps. An expired token cannot
refresh itself: every reply, status update and heartbeat of the manager then fails with
`401 … token is expired`. The heal is `scion reset-auth` under the controller PAT; the hub mints the
new token from the manager's stored role, so nothing widens.

- `lever apply` and `lever up` heal the manager when its container is live and its phase is
  `running` or `stopped`.
- `lever stop` heals a manager in phase `stopped` before it suspends it.
- The broker reads the manager's token once at its start and then every 5 minutes, and resets an
  expired token of a `running` manager itself, at most once in 15 minutes. `broker.auto_reenrol:
  off` turns this off. Each outcome is a `broker.log` line with `op=hub-token`.
- A revoked agent (`lever revoke`) is never healed, and a record from before scion's stored roles
  is refused (the pre-role record guard).

Doctor's `agent hub tokens` row reads the manager's token when its container is live. Workers and
spawned agents run on Lever's own podman runtime and hold no hub token, so the watch and the row
leave them out. It fails on an expired token of a `running` or `stopped` agent. It warns
when a refresh is overdue, or when a token expired under another phase (the resume that phase
needs issues a new token). A running manager's expired token fails the `manager agent` row, and
this row warns and points there. An agent whose token lever cannot read is listed as
"not checked (token unreadable)" with the reason: `no container`, `timed out`,
`output over its limit`, `unexpected output` or `exit status <n>`. Doctor never prints what the
container wrote.

**A stopped phase over a running claude.** sciontool reports phase `stopped` on any SessionEnd
hook in the container, and every claude process there shares the agent's hooks. So a `claude`
command run in the container (for example `podman exec … claude mcp list`) marks the agent stopped
when it exits. The hub then refuses `lever attach` and resumes the record in a new claude session
(only a suspended record gets `--continue`). `lever apply` and `lever stop` have the manager
report its session running again, and the conversation continues. Doctor's `manager agent` row
reports this state. A worker has no `SessionEnd` hook and its phase comes from podman, so a stray
`claude` in its container changes nothing lever reads.

> **Never run `claude` in an agent container.** Use `lever attach` to see the session and
> `lever doctor` to check it. The operator skill gives the manager the same rule for its own
> container.

**Lima: the run user's uid.** The jail's rootless podman finds the agent containers only under
the run user's `XDG_RUNTIME_DIR`, which comes from that user's uid (1000 in a Lima guest).
`lever doctor` reads the jail run user's uid before it uses the jail, as `lever apply` and the
broker do (`lever worker purge` runs in the broker).

## Worker and spawned agent containers

The manager runs on scion. Every worker and spawned agent is a plain podman container that Lever
starts itself, with no hub record and no hub token.

- **The container** is named `<project>--<name>` and carries the labels `lever.instance`,
  `lever.agent`, `lever.record` and `lever.start`. Lever removes only containers with its
  instance label. Suspend and stop both remove the container: a suspended agent continues its
  conversation at the next start (`claude --continue`), a stopped one starts a new one.
- **The home** is `~/.lever/agents/<project>/<name>/home` in the VM (the jail run user's home),
  mounted at `/home/scion`. It holds the conversation. A recycle, purge or destroy deletes it.
- **The records** are on the host, in `.lever-state/runtime/` (see
  [what lever writes](#what-lever-writes-and-what-to-retain)). Image, workspace, mounts, limits,
  model and auth mode are fixed when the record is created; only a recycle (or purge, then start)
  changes them. With the state directory inside the tree the manager could rewrite these records,
  so workers and spawned agents are off: every worker verb fails with a message that says so.
  There is no operator socket then either, so the web chat page shows every agent's state as
  unknown.
- **The web page** reads the agents' states from the broker's operator socket
  (`GET /operator/agents/state`) and an agent's screen through `POST /operator/agents/pane`: one
  fixed `tmux capture-pane` in the agent's container, capped at 1 MiB, at most one per agent every
  2 s and two at a time, cleaned before display.
- **Phases.** `lever worker list` reads `running`, `starting` (a container started under 2 minutes
  ago that is not running yet), `error` (it should run and does not: its container exited, died
  or is gone), `suspended` or `stopped`. A resume brings an agent in `error` back on the same
  conversation. The broker's event log gets an `ERROR` line when an agent enters `error`.
- **Activities** are `idle`, `working`, `waiting_for_input`, `blocked`, `completed` (from Claude
  Code's hooks and the agent's `report_status` calls) and `stalled` (working, and nothing heard for
  15 minutes). `harness_error`, `quota_exhausted` and `degenerate_output` are not reported for
  workers and spawned agents. Worker telemetry is off.
- **Attach** with `lever attach NAME`: it runs `podman exec -it --user scion <project>--<name> tmux
  attach -t scion` in the jail. The agent's tmux has no client of its own, so `--detach-others`
  detaches every other terminal. There is no web terminal for a worker or a spawned agent.

**What to back up.** For the workers and spawned agents, back up `.lever-state/runtime/` on the
host and `~/.lever/agents/` in the VM. Copy the homes with the agents suspended (`lever stop
--keep-vm`), so no agent writes its home during the copy.

### An agent that did not start

When a worker reads `error` right after a start, read its container's log in the jail. The
container is kept until the next start, resume or stop:

```sh
limactl shell lever-<name> podman logs <project>--<worker>   # or: orb -m lever-<name> podman logs …
```

The log holds `lever-agent init`'s own lines (`component=lever-agent cmd=init`), boot's, and the
sidecars'. It never holds the conversation. `podman ps -a --filter label=lever.agent=<worker>`
shows the exit code:

| Exit | Meaning |
|---|---|
| `0` | a requested stop, or Claude exited 0 |
| `64` | `/run/lever/start.json` was missing or invalid: init never guesses how to start Claude |
| `65` | boot failed after 3 tries (enrolment with the broker, Claude Code's settings, MCP registration) |
| `66` | Claude's first-run state could not be written in the home |
| `67` | tmux did not start |
| `70` | Claude ended and left no readable exit status |
| any other | Claude's own exit status |

Init never restarts Claude. When Claude exits, the container exits and the agent reads `error`
until it is resumed.

## Create-time manager settings

scion keeps a record's mounts and devices for life. Two manager settings therefore reach only a
freshly created manager: change them, then run `lever up --fresh --keep-conversation`, which
recreates the manager and carries its conversation over
([below](#the-managers-conversation-across---fresh)). `lever stop` + `lever up` and `lever reload`
keep the old mounts; `lever apply` warns.

- **`manager.read_only`** — the listed tree directories are read-only in the manager, and while
  the list is set every worker dir and the parents of each entry are pinned (bind-mounted over
  themselves). Keep host-run code (an operator CLI, scripts) under an entry. Edit a protected
  directory in place: replacing it on the host (`rm -rf` and recreate, a rename deploy, a
  `git checkout` that removes it) leaves the read-only mount on the old directory until the next
  fresh create. Removing an entry, or a worker while the list is set, also needs `--fresh`, and the
  directory must stay on the host until then (see the troubleshooting row for `cannot be
  resumed`). Doctor's `manager read-only paths` row checks every entry and pin of the running
  manager from the guest side (the kernel's mount table and the directory behind each mount),
  without running anything inside it. Details and limits:
  [`read_only`](/reference/config/#manager).
- **`nested_virt`** (Lima on an x86_64 Linux host) — gives the **manager** container `/dev/kvm`;
  workers and the hub do not get it. `lever apply` checks the host's KVM `nested` module and
  installs the guest udev rule (`/dev/kvm` mode 0666); a jail VM created without `/dev/kvm` needs a
  recreate (`lever conversation backup`, `lever destroy`, `lever up`, `lever conversation restore`). Doctor's `nested virt` row
  checks the guest device, the manager's device, and that the old podman drop-in that gave every
  container the device is gone (`lever apply` removes it; workers created while it was there keep
  the device until they are recreated). Turned off, the row fails while the manager still holds
  the device. See [`nested_virt`](/reference/config/#top-level).

## Start a new conversation

A long conversation fills the manager's context. To start the day clean, without recreating
anything:

```bash
lever conversation new
```

It backs the conversation up, then starts the manager again in a new Claude session on the same
scion record, in the same image, and the new session runs the manager's boot prompt, so the
manager opens with whatever that prompt asks for (a stand-up, an overview). The prompt is
`manager.prompt_file` as it is when the command runs, so an edit since the manager was created
takes effect without `lever up --fresh`. lever reads it before it changes anything: a prompt it
cannot read, or one too long for scion's command line, stops the command with the manager
untouched. scion also stores the prompt on the record, so a later `lever up` that has to start
the manager in a new session runs the same text. It takes about as long as `lever stop` and `lever up` take for the manager alone. From
the phone, the [chat page](/remote-access/#a-new-conversation-for-the-manager) has the same action.

What happens, in order:

1. lever reads the manager's record. A manager in the middle of a turn (the hub reads it
   working) is left alone: the command says so and exits `5`. `--force` interrupts the turn.
   The record must be running or suspended. A turn that starts in the moment between this look
   and the suspend is interrupted, as any suspend interrupts it.
2. It suspends a running manager, so nothing writes the transcripts while they are copied, and
   backs up `~/.claude/projects` as [`lever conversation backup`](#the-managers-conversation-across---fresh)
   does (transcripts with no content are not saved, so they push no real backup out). **No backup, no new conversation:** if the backup fails, or lever cannot find the
   manager's home, the manager is resumed on its own conversation (one that was suspended before
   stays suspended) and nothing else changes.
3. It stops the record. scion resumes a suspended record with `claude --continue` and a stopped
   one in a new session, so the stop is what ends the old session. It is a real stop of the
   container, not a second claude process, so the hub's phase is true throughout and the manager
   does not end up reading `stopped` over a running claude. (The phase and activity lever reads
   here are the manager's own reports to the hub: a manager that lies can hold off a new
   conversation until `--force`, or skip its own suspend before the backup of its own home; the
   stop still ends its container.) If lever can see that the stop did
   not land (the record still reads suspended), a manager it suspended is resumed on its old
   conversation; if it cannot tell, it starts nothing and says so.
4. It starts the record, which scion does in a new session with the boot prompt, and runs the same checks as any
   resume of the manager (the tree mounts, then the wait for claude's session start). The new
   session is recorded for the contact gate as `lever up --fresh` records one; when the
   manager's lever skill cannot be read, it is recorded on no skill, and contacts cannot post to
   the manager until it next starts fresh. With no `prompt_file`, scion gives the session the
   prompt it stored last (at the manager's last fresh create or new conversation), or none;
   scion offers no way to clear a stored prompt short of `lever up --fresh`.

From the stop on, the old session cannot be continued by a resume. If a later step fails, the
manager stays down, and the error names the backup: `lever up` starts the manager (in a new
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
off. Messages that arrive while the manager is down wait in the hub as they do across
`lever stop`; a boot prompt that reads the manager's events picks them up.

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
  up`, `apply`, `stop`, `reload`, a new conversation from the chat page, the broker's certificate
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

## The lifecycle lock

Every lever command that changes an instance holds one lock per instance
(`.lever-state/conversation.lock`) while it does: `lever up`, `apply`, `reload`, `stop`, `destroy`,
`acceptance`, `conversation new`, `restore` and `backup`, and the part of `lever attach` that
detaches other terminals and stages the attach token. While one of them runs, another exits `6`,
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

The attach itself holds no lock: `lever up` lets go of the lock before it attaches you, so a new
conversation from the chat page can run while you are attached; its stop ends your attach, and
`lever up` says so instead of reporting the manager dead. The broker's heal of an expired manager
certificate and its reset of the manager's expired hub token skip while the lock is held (the next
lapse or the next 5-minute check retries); the certificate heal lets go of the lock once the
resumed manager's mounts are checked, before it waits for claude to start. `lever stop` does not
wait on the broker's hold: it stops the broker first, which ends it.

`lever destroy` is the last resort, so `lever destroy --force` destroys the jail even while another
command holds the lock (one stuck in the guest, say), after a warning that names it. With the
state directory inside the tree there are no conversation backups, so no new conversation or
restore, and the others take no lock: a lock file there would be the agents' to hold.

## The manager's conversation across `--fresh`

A manager keeps the image, model, mounts and devices it was created with, so changing one of them
needs a fresh create: `lever up --fresh`. That deletes the manager's scion record and, with it, the
record's home in the jail, where Claude Code keeps the conversation (`~/.claude/projects`).

- **`lever up --fresh`** backs the conversation up before it deletes anything: it suspends a
  running manager, copies its `~/.claude/projects` to `.lever-state/conversations/<id>/` and prints
  the path. If the backup fails, or lever cannot find the manager's home in the jail, nothing is
  deleted, the manager is resumed and `up` stops: fix the cause, or run
  `lever up --fresh --no-backup` to discard the conversation without a copy. The new manager
  starts a new conversation.
- **`lever up --fresh --keep-conversation`** does the same, then, once the new manager is live,
  suspends it, puts the backed-up transcripts in its home and resumes it, so `claude --continue`
  picks up the old conversation. Use it for an image, model, mount or device change. The new
  manager's boot turn is cut short, and its transcript is moved aside in the manager's home
  (`~/.claude/projects.lever-replaced-<stamp>`). If the restore fails, the backup stays:
  `lever conversation restore <id>` tries again.
- **`lever conversation list`** shows the backups, newest first. **`lever conversation backup`**
  takes one by hand (the jail must be up; a running manager is copied as it runs).
  **`lever conversation restore [<id>]`** puts one back, the newest by default, into a running or
  suspended manager: it backs up the conversation it replaces (`--no-backup` skips that), suspends
  the manager, swaps the transcripts and resumes it. lever keeps the last 10 backups.
- **A manager with no conversation to continue.** A manager that was started and never sent a
  message has no transcript, and scion resumes a suspended or crashed manager with
  `claude --continue`, which then stops with "No conversation found to continue". When that
  resume runs in `lever up`'s bring-up (a crashed manager, and every `up` after `lever stop`), `up`
  then looks at the manager's home from the guest. Only when `~/.claude/projects` is missing or
  holds no transcript with content, holds no link or special file, and has no other `projects*`
  directory beside it, does `up` start the manager fresh, as `lever up --fresh` would (backup
  first, saved only if there is something in it), and say so. Otherwise it keeps the record,
  prints why, and names the cause with `lever up --fresh` as the way out. This works the same on
  a terminal: `up` attaches your terminal to a resumed manager only once claude has reported its
  session start, which a `--continue` with no conversation never does. When `up` resumes the
  manager without the full bring-up (the hub was still running: a suspended manager, or one whose
  container stopped under it), it names the cause and keeps the record; `lever stop && lever up`
  then makes the fresh start, and so does `lever up --fresh`. `lever apply` names the cause and
  never starts a manager fresh.

  The fresh start `up` makes on its own does not move the contact baseline (see
  [remote access](/remote-access/)): it records the new session only when the manager's lever
  skill on disk, read before the delete and again right before the create (when the old container
  is gone), is the one its last recorded session started with. The agent can bring this start
  about (an empty home, a claude that exits) and can write the skill in the tree, so when the
  skill has changed, `up` records a session that matches no skill and says that contacts cannot
  post to the manager until it next starts fresh other than on its own (`lever up --fresh`).
  Putting the old skill text back does not lift that. A manager lever has no session record of
  gets none from this start either, so contacts stay refused. A conversation from such a session
  keeps the refusal through `--fresh --keep-conversation` and `lever conversation restore`.

  On a terminal, a resumed manager whose claude waits at a dialog before its session starts (a
  login, trust or update prompt) is attached only after the 2 min wait for its session start;
  `lever attach` from another terminal reaches it sooner.
- **Recreating the VM** (`lever destroy`, `lever up`) loses the agent homes too: run
  `lever conversation backup` first and `lever conversation restore` after. `lever destroy` does
  not touch the state directory.

Only the transcripts are carried over. `~/.claude.json` (the account identity, onboarding state,
the MCP configuration lever writes when the agent boots, and in api-key mode the key) stays the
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
injection), use plain `lever up --fresh`: `--keep-conversation` brings the session back.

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
3. Recreate the agents that should mount it: mounts are create-time only. The manager comes
   first, because it mounts every folder (read-only unless it writes it) and holds the pins that
   protect the folder: run `lever up --fresh --keep-conversation`. Until it has them, the
   broker refuses to start or resume any worker. Then, for each worker,
   `lever worker purge <worker>` (or `lever-manager agent recycle` from the manager for a
   recyclable worker), and dispatch it again.
4. Run `lever doctor`: the *shared folders* row lists the agents whose mounts match and names any
   that still need recreating; the *manager read-only paths* row checks the manager's pins.
5. Tell the agents about it: lever's skills do not mention shared folders, so say in each agent's
   `instructions_file` (or task) what `/shared/<name>` holds and whether that agent may write it.

**Changing or removing a folder** works the same way: edit `lever.yaml`, run `lever apply` (it restarts the broker), then
recreate the agents whose access changed. Until then the broker refuses to resume a worker whose
record holds access the config withdrew, and doctor fails for any agent that still holds it. Keep a
removed folder on the host until every agent that mounted it is recreated: a resume needs the mount
source. Adding a **worker** while any folder is configured also needs a fresh manager, as with
`manager.read_only`: the manager pins every worker dir, and the broker holds back every worker until
the running manager has the new plan. (Removing one leaves an unused pin, which `lever apply` only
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
  container start, `lever-agent boot` (in scion's pre-start hook for the manager, in
  `lever-agent init` for a worker or spawned agent) writes them into Claude
  Code's managed-settings file, `/etc/claude-code/managed-settings.json` (lever's image creates
  that directory for the `scion` user, because under rootless podman the hook runs as that user):
  `auto_compact_window` as `env.CLAUDE_CODE_AUTO_COMPACT_WINDOW`, the note as a `SessionStart` hook
  with matcher `compact` (the session start that follows a compaction), which runs
  `lever-agent after-compact` and gives the agent the note, marked
  `[after compaction: note from this instance's lever.yaml]`. In the manager, scion's own hooks
  stay in `~/.claude/settings.json` and Claude Code runs both sets. A worker or spawned agent has
  no scion hooks: init removes any `sciontool` hook from its `~/.claude/settings.json` at every
  start. Boot adds Lever's status hooks (`SessionStart`, `UserPromptSubmit`, `Stop`,
  `Notification`, `PostToolUse`, each running `lever-agent hook`) to the managed-settings file of
  every agent; the broker records a worker's reports and ignores the manager's. With nothing configured, boot writes only the switch that turns
  background sessions off (see [background sessions and /login](#background-sessions-and-login)).
- **Changing them.** Edit the config and run `lever reload` (or `lever apply`): the broker
  restarts and the manager's envelope is staged again. A running agent keeps the values of its
  last start; the new ones apply at its next start (`lever stop && lever up` for the manager, a
  stop and a resume for a worker). That holds for a removed setting too: a running agent keeps
  what lever wrote until its next start. `lever apply` warns while the running manager differs,
  and doctor's `claude settings` row compares each running agent with the config.
- **What the agent can change.** The settings are a configuration aid, not a boundary. The
  managed-settings file is in the agent's own container and belongs to the `scion` user that runs
  Claude Code, so the agent can change it during a session; boot writes it again from your
  lever.yaml at the next start, unless it cannot (the agent can also make the file or its
  directory unwritable; boot then logs `claude settings not delivered`, or, with no claude config,
  `agent-view switch not written`). The env value ranks above
  the agent's own settings files and `/autocompact`. The manager's envelope is in the tree it can
  write, so the manager can rewrite the copy staged for its own next start
  (`.lever/bootstrap.json`) and give itself another window or its own after-compaction note,
  within the same validated bounds; a broker restart (`lever reload`) stages a fresh one. This is
  no new power: the manager can already write a `CLAUDE.md` in its tree, which Claude Code
  reloads. Nothing in this path goes from the agent to the host: the host only reads back an
  integer, a checksum of the note and whether the agent-view switch is on, for doctor and apply.
- **A failed delivery never stops the agent** (lever-agent 0.34.1 or later, in the image). If
  boot cannot write the file or the envelope's block is invalid, it logs
  `claude settings not delivered` and the agent starts without them; doctor's `claude settings`
  row shows what the file holds (the agent's own file, so read it as the agent's word),
  including `agent view: off` or `agent view: not set`. An image
  with the 0.34.0 lever-agent and no `/etc/claude-code` still fails to start: rebuild it, or
  remove the two settings and run `lever apply` to unblock the agent at once.
- **Images.** Delivery needs the new `lever-agent` and the new pre-start hook in the agent image.
  Run `make lever-image` (and rebuild any instance image built `FROM` it), then put each agent on
  a new container: the manager with `lever up --fresh --keep-conversation`, a worker with `lever worker purge <name>` or a recycle. `lever stop && lever up`
  is not enough: it resumes the record on its old image. An older image ignores the block, and
  doctor's row shows the difference.

## A frozen attach view

The view `lever attach` (or `lever up`) gives you can freeze, or keep an old terminal's size,
while the agent and Claude Code run normally. The usual cause is a stale tmux client: an earlier
attach whose terminal went away (a closed window, a dropped ssh session, a host that slept) is
still attached to the agent's tmux session.

By default `lever attach` and `lever up` leave the other terminals attached to the agent alone,
so a second terminal (or a terminal in scion's web UI) can watch alongside the first.
`--detach-others` detaches them before the attach, as `tmux attach -d` does, and prints how many
it detached. It never detaches the manager's own tmux client: scion starts the manager's tmux
session with a client attached in the container's main process, and detaching it would stop the
manager. A worker's or spawned agent's tmux session has no client of its own. Only clients a `podman exec` started (an attach) are detached, and a terminal in scion's web UI
is one of them, so `--detach-others` drops it too; a client lever cannot place is left alone.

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

Each agent's harness (claude) runs in a tmux session inside the agent's container: scion starts it
for the manager, `lever-agent init` for a worker or spawned agent. The tmux server holds claude's
pane, so when the server crashes the harness and the container go with it. A worker whose tmux
server died reads phase `error`; a resume brings it back on the same conversation.
The agent image installs a pinned tmux from trixie-backports, replacing the base image's 3.5a (see
[the tmux version](/getting-started/install/#1a-build-the-agent-image)).

**What lever reports.** In the manager, sciontool logs the reaped server in the container log (`Reaped zombie
process … (tmux: server) (reason: killed by signal segmentation fault …)`). When the manager died,
`lever up` (after your attach ends, or at the start gate) reads the last such line and names the cause: a
crash (a fault signal: segmentation fault, abort, bus error) or a kill (SIGKILL, usually the guest's
out-of-memory killer; the guest's `sudo dmesg` names the victim). lever matches the fixed line only
and repeats nothing of the log. `lever up` starts the manager again; the conversation is kept when
it had one.

**The core.** In a Lima jail, lever sets the guest's `kernel.core_pattern` to a handler,
`/usr/local/libexec/lever-core-handler` (with `/etc/sysctl.d/99-lever-core.conf`, converged on every
apply and up). It keeps the core dump of a process named `tmux: server` (or `tmux`) and drops every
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
a real core or push it out with fakes, and print a fake reaper line: the hint and a kept core are
leads, not proof. A piped dump does not depend on the
container's core size limit, so nothing in the agent image or its container changes. The handler
replaces the guest's own core handler: Ubuntu's apport is stopped and masked, and other processes' dumps are
dropped. An OrbStack machine shares one kernel with every other machine on the host and lever
does not change its `core_pattern`, so there no core is kept.

To read a core, copy it out of the guest by hand (`limactl shell <vm> sudo cat
/var/lib/lever/cores/<file> > core`) and open it with gdb against the same tmux build: the image's
`tmux_version` label names the Debian package version; its debug symbols are that version's
`tmux-dbgsym` package from Debian's debug archive.

**Several attached terminals.** Each attach is a tmux client of its own size, and scion's sessions
use `window-size latest`, so a client that gets input resizes the window, and claude redraws its
whole screen. The one 3.5a crash seen in a manager was a read past the end of a pane's grid in
code that copy mode uses (the mouse wheel enters copy mode when claude does not take the mouse),
and an upstream report ties that code to a size change while in copy mode. Several terminals
attached at once (other `lever attach` terminals, or scion's web terminal) make size changes more frequent, so they
plausibly make it more likely; it has not been reproduced. The container's own tmux client is always attached too.

## Background sessions and /login

**Do not use `/login` or background mode in an agent tmux.** lever supplies the agent's login
(subscription mode) and restarts the harness with `claude --continue`; both features fight that.

- **Every agent reports its session start to lever.** At every start, `lever-agent boot` also
  adds a `SessionStart` hook with no matcher, `lever-agent claude-ready`, to the managed-settings
  file. When claude has started a session in scion's tmux pane, the hook writes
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
  `/background`, and the on-demand supervisor). In the Claude Code build lever bakes (2.1.322) the
  left-arrow shortcut that backgrounds the session and opens agent view is gated on the same
  switch. This is read from that build, **not yet tested in a running container**; doctor's
  `claude background sessions` row is the check that matters.
- **Why.** A session moved into the background (`/background`, `/bg`, or the left-arrow key)
  leaves session records in the agent home (`~/.claude/sessions/<pid>.json` with `"kind":"bg"`,
  the interactive record with a `"parkedJobId"`, plus `~/.claude/jobs/` and `~/.claude/daemon*`)
  that name the container it ran in. After the next container restart, Claude is started with
  `--continue`, and Claude refuses: "Your most recent conversation moved to a background session
  … registered from another machine or container, so this one can't tell whether it is still
  running", and exits. `lever apply` or `lever up` then reports the manager `came up, then died`,
  and adds the cause and the recovery to the error when it finds one. The container usually
  outlives the harness (tmux's shell window keeps it running), so lever first counts the stale
  background records in it, as doctor's row does. When the container is gone or holds none, it
  falls back to the container log, matching the refusal with terminal control codes and line
  wrapping removed. Whether the refusal reaches the container log at all is not yet tested;
  without the hint, doctor's row and the recovery below still apply.
- **Recovery.** In the agent home (`/home/scion` in the agent's container), move aside the
  `~/.claude/sessions/*.json` records that hold `"kind":"bg"` or a `"parkedJobId"`, and
  `~/.claude/jobs/` and `~/.claude/daemon*`. The conversation transcript is not touched and
  stays. Then `lever stop && lever up` for the manager, or `lever worker resume NAME` for a worker
  (a worker's home is `~/.lever/agents/<project>/<name>/home` in the VM). While the container runs, doctor's
  `claude background sessions` row counts such records left by another container: they will block
  the next `--continue`.
- **The left-arrow key.** Claude Code also has a per-user switch for the left-arrow shortcut
  (`leftArrowOpensAgents: false` in `~/.claude.json`). lever does not write it: that file is
  Claude Code's own state, which Claude rewrites while it runs, and lever does not manage it.
  The managed setting above covers the same shortcut.
- **`/login` does nothing useful, and leaks.** In subscription mode lever gives Claude its login
  as `CLAUDE_CODE_OAUTH_TOKEN`, which takes precedence over a stored login. `/login` in an agent
  writes `~/.claude/.credentials.json` into the jail, where agents can read it, and changes
  nothing. If someone ran it, delete that file.

## Stopping without powering off

`lever stop --keep-vm` is `lever stop` without the power-off. It stops the broker and the remote
proxy, suspends the manager and every running worker (the conversation is kept, as with a plain
stop), stops the jail's hub, and leaves the VM running. The next `lever up` finds the VM already
up (the *start VM* step reads *already running*), so it skips the VM boot, then starts the hub
and the broker and resumes the manager. Use it for a short break, or overnight when a fast
morning `lever up` matters more than the memory.

The trade-off is memory. A running VM keeps its memory on the host while nothing runs in it:
with Lima, the memory the guest has used stays allocated to the VM process, up to the
instance's configured `memory`, and lever does nothing to hand it back (with the `vz` driver
there is no balloon to return it). With OrbStack the machine stays running in OrbStack's shared
VM, which manages its own memory. On a laptop, prefer a plain `lever stop` when you need the RAM
or before a long time away; `lever stop` also powers off a VM that `--keep-vm` left running.

What stays the same: containment does not change (the VM keeps its egress firewall, and with the
broker stopped the jail reaches nothing of the host's), and a guest the host kills or restarts
meanwhile is recovered by the next `lever up` like any other
([recovery after a hard VM kill](#recovery-after-a-hard-vm-kill)).

`--keep-vm` fails (non-zero exit) when it cannot vouch that the agents are suspended: when the
jail does not answer (nothing was suspended; if the VM is up after all, `lever stop` powers it
off), or when a suspend did not take (the hub is still stopped and the VM left up, but that
agent's container goes on running in it until `lever stop`). Only the manager and the workers in
`lever.yaml` are suspended, as with a plain stop; any other agent container keeps running in the
VM. A plain `lever stop` after a `--keep-vm` finds the hub down: its suspend warning says the hub
did not answer and that the earlier `--keep-vm` already suspended the agents, and the VM powers
off as usual.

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
| `lever stop --keep-vm`, after the agents are suspended, the hub stopped and the guest synced | `keep-vm` | `suspended` when every suspend took and the sync worked, else `none` |
| `lever tree snapshot` | `manual` | `vm-off` when the machine is stopped before and after the walk, else `none` |

lever asks the backend again after the walk: a `lever up` that started meanwhile turns `vm-off`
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
content is read and stored once. One file is hashed but never stored: the manager's broker
ticket, `<tree>/.lever/bootstrap.json`, so a change to it shows as `M secret` without its content
in the store. That is by name only: a copy or a hard link of the ticket elsewhere in the tree is
stored like any other file. The tree root's `.scion` (scion's project configuration: the project
id, and the templates and settings scion's broker would read ahead of lever's own) is always
excluded, whatever its case or type. A restore never writes it, even from an older snapshot that
holds it, reports it under *not restored*, and refuses a `--path` inside it, so a copy-back cannot
bring back a stale project id or a template.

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

## Hub identities

The jail's scion hub runs in scion's proxy auth mode. It trusts one thing: a short-lived assertion
(an ES256 JWT, 30 s) that lever signs on the host for each request, with a key the jail never
holds. Nothing in the jail can mint a hub session, so lever governs the hub while agents run, and
there is no dev-auth window and no "stop every container first". See
[security model §4.2](/security-model/worker-isolation/) for the reasoning.

What lever holds:

| File | What it is |
|---|---|
| `.lever-state/hub-auth.key` | the assertion signing key (P-256), `0600` in a `0700` directory. Its public half is `/etc/lever/hub-auth.pub` in the jail, root-owned, `0644` |
| `.lever-state/hub-identity.json` | no secret: whether the hub was set up fresh or migrated, the admin's and the controller's hub user IDs, the project ID, the key fingerprint, the **hub marker** (the ID of lever's `lever-controller` role), the hub user ID recorded for each remote login, and any repairs lever made |
| `.lever-state/controller.pat` (+ `.json`) | the controller PAT the broker and lever's own scion calls use, as before |
| `.lever-state/remote.pat` (+ `.json`) | with remote access on: the PAT the proxy lists agents with (for the chat page and the contact fence); it never enters the jail |
| `.lever-state/remote-grants.json` | no secret: what each remote login may do under the config the last apply started from. Written before every other apply step; the running proxy refuses a login whose entry is gone or changed |

The hub users:

- **`lever-admin@lever.local`** is the hub's only admin, through scion's `admin_emails`. It holds
  no credential at rest; `lever apply`, `lever reload` and `lever doctor` assert it for roles,
  invites and checks.
- **`lever-controller@lever.local`** is an ordinary member. It owns the project, holds the
  `lever-controller` role, mints the PATs, and every message lever sends carries its sender label,
  `user:lever-controller@lever.local`.
- **Remote logins** (operators and contacts) are members, each bound to its tier's role and capped,
  see [remote access](/remote-access/).

lever pins the hub's auth settings in the environment it starts the hub with, and writes the same
keys to the jail's `~/.scion/settings.yaml` for readers. A change to that file cannot change the
hub's auth, and does not restart it.

### Adding and removing logins while agents run

Edit `remote.allowed_users`, then `lever reload` (or `lever apply`). The `hub-identity` step
invites each new login's hub user, writes its ceiling, then binds its tier's role, all before the
login first signs in; the first sign-in activates that same user with its role already in force.
Only then is the proxy restarted with the new list. No agent is stopped.

Removing a login suspends its hub user and drops its bindings. A suspended user is refused at once
on the web and within 60 s on the API (the hub caches users by email for that long). A login that
was invited and never signed in keeps its pending invite, unbound, since the hub refuses to suspend
an invited user. Adding the login back reactivates the same user and binds it again.

### Token rotation

`lever apply` re-mints the controller PAT (and the remote PAT, with remote access on) when it is
missing, has no record, carries other scopes than this lever mints, or has fewer than 30 days
left. The controller mints the new token while agents run; lever saves it, then its record, then
revokes the old one. The broker reads the PAT file on every use, and when the hub answers 401 to a
call whose token the file no longer holds, it retries that call once with the new token. An open
`lever attach` keeps streaming after its token is revoked; a new attach uses the new token.

### Rotating the assertion key

Delete `.lever-state/hub-auth.key` and run `lever apply`. lever makes a new key, installs the new
public half in the jail and restarts the hub once (the hub reads the key only at startup). Agents
keep running; the hub users are found again by address, so nothing else changes. `lever destroy`
keeps the key: it is not tied to one hub database. It removes the PATs, their records,
`remote-role.json` and `hub-identity.json`, which describe the hub that dies with the VM.

### `--reset-hub-identity`

If the hub database is replaced (the jail's `~/.scion` restored from elsewhere, the database moved
aside), lever's role, users and tokens are gone from it. lever starts over on its own only on
positive evidence: the hub's role list answers without the recorded `lever-controller` role **and**
the `lever-admin` user was created by this run. It then forgets the old hub's records with a loud
warning and sets the hub up as new. Anything less (a role missing while the admin user is old, an
unexpected error) fails the apply and names the flag.

When the reset was deliberate, run `lever up --reset-hub-identity` (or `lever apply
--reset-hub-identity`). It revokes the recorded PATs on the hub, best effort (they would stay valid
and unrecorded on a hub whose database was in fact kept), forgets `hub-identity.json`, both PATs
and their records and `remote-role.json`, then sets the hub up as new. The tree's project marker
(`.scion/project-id`) must still name the project lever registered before; a marker that names
another is refused, since the tree is the manager's workspace.

### The first apply after upgrading

On an instance an older lever brought up, the first `lever apply` (or `reload`, or `up`) migrates
the hub. Agents keep running; the hub restarts once.

1. lever makes the key, installs the public half and the settings, removes the old login
   forwarder from the jail (`/usr/local/bin/lever-login-forward`), and restarts the hub.
2. `lever-admin` becomes the only admin. Every other admin is demoted to member, by role and by
   super-admin binding.
3. Scion's dev user (on lever instances usually `scion@localhost`), which an older lever minted its
   tokens as, is renamed `lever-controller@lever.local` and is now a member. It keeps the project,
   the PATs and every agent; nothing moves.
4. lever then checks, without changing anything, that the controller PAT still has every authority
   lever uses: the hub's own per-agent capability answer for each agent, the project reads, and
   `scion list`. If any is missing, lever fails the apply with the evidence and checks again on the
   next apply. The controller stays a member: lever never gives it the admin role back, since an
   admin role granted through the hub's API outlives scion's own reconcile. Report the evidence;
   the fix is a permission on lever's `lever-controller` role.
5. Remote logins are invited and bound by their existing user IDs.

If an agent had renamed scion's dev user to `lever-admin@lever.local` (scion lets any loopback
caller rename that user), lever restores the address with the controller PAT and waits out the
hub's 60 s user cache before it goes on. Every later apply re-pins the dev user's address the same
way.

The same apply loads the agent image again and tags it `lever.local/<name>`, the name lever now
starts agents on, which the hub's image registry setting cannot redirect (see [worker
isolation](/security-model/worker-isolation/)). A `manager.image` or `workers[].image` of
`scionlocal/<name>` must become `lever.local/<name>` first: loading the config refuses it. The
manager and any worker the older lever created keep their unqualified name until they are recreated.
`lever up` refuses such a manager, the broker refuses to resume, start, heal or wake such a worker,
and doctor's `manager image` row fails for either until then. `lever up --fresh --keep-conversation`
recreates the manager, and `lever worker recycle NAME` (or `lever worker purge NAME --force`, then
`lever worker start NAME`) a worker. A record with no image is refused the same way.

Lever finds the controller by its user ID, through the controller PAT, so an agent renaming the dev
user does not stop an apply. Only minting or revoking a controller token needs the address: lever
re-pins it and asserts the controller together, up to five times. If an agent keeps renaming the
dev user faster than that and the token is only in its last 30 days, lever warns and renews it on a
later apply. If the token is missing or has other scopes, the apply fails with `lever-controller's
address does not stay on the controller`, and says that remote login removals already took effect:
they come before any of this. Stop the agents (`lever stop`), then run `lever apply`.

Two effects to know:

- The controller's sender label changes from `user:<the dev user's address>` to
  `user:lever-controller@lever.local`. A message delivered before the migration but checked with
  `message_verify` after it answers `unknown_sender`. Agents verify on receipt, so this touches
  only messages in flight across the upgrade.
- `remote.login_port` is ignored; remove it.

### Downgrading

Not supported; do not downgrade after this migration. An older lever starts the hub without
lever's environment, but the jail's `~/.scion/settings.yaml` still carries the proxy auth block and
`admin_emails` this lever wrote, so the hub stays in proxy mode. The older lever keeps using the
existing controller PAT until it needs a re-mint, but its remote login and its dev-auth window do
not work as before. Removing `server.auth.mode`, `server.auth.user_access_mode`,
`server.auth.proxy` and `server.hub.admin_emails` from that file after a `lever stop` would put
the hub back in its old mode on the older lever's `lever up`, but that lever's dev-auth window
would act as scion's dev user, now a member named `lever-controller@lever.local`: scion re-adds
that user's super-admin binding on a dev-auth start, yet admin-only writes check the role, which
stays member. This revert is untested. The safe path is `lever conversation backup`, `lever destroy`, then the older lever's
`lever up` and `lever conversation restore`.

### Break-glass

If lever's admin is lost (its role changed by hand, an access constraint locking everyone out),
inside the jail:

```sh
scion server stop
scion admin promote --email lever-admin@lever.local       # direct database write; the user must exist
scion server recover-authz --disable-constraint <id>      # offline; deactivates one broken constraint
```

Both open the hub database directly; `recover-authz` refuses while a hub runs. Then run
`lever apply`: it starts the hub with lever's settings and demotes every admin other than
`lever-admin`, so promoting anyone else is temporary.

## Troubleshooting quick table

| Symptom | Likely cause | Do |
|---|---|---|
| Tool call denied `missing capability` | agent didn't mint/attach | the agent should follow its skill (`lever-operator` for the manager, `lever-agent` for a worker): mint via `lever-capability`, pass `_capability`; if the skill is missing, run `lever init` |
| Denied *with* a token attached | not granted, expired, or revoked | `tail .lever-state/broker.log` — the deny line names the reason; fix grants in `lever.yaml`, then `lever reload` |
| "unknown recipient" / new worker invisible | broker still running on the old config | `lever reload` |
| A worker verb answers `busy`: "agent NAME has not been moved off scion yet" | the one-time move of the agents off scion has not moved this agent | `lever up`; if `migrate-agents` warns about that agent, fix what it names and run it again (`lever up --move-without-backup NAME` when its backup keeps failing), or remove the agent from the config ([upgrading onto Lever's own agent runtime](#upgrading-onto-levers-own-agent-runtime)) |
| A worker reads phase `error` | its container exited, died or is gone (Claude exited, init failed, the guest restarted) | `podman logs <project>--<name>` in the jail and the exit code ([an agent that did not start](#an-agent-that-did-not-start)); `lever worker resume NAME` continues its conversation |
| Every worker verb fails: "workers and spawned agents are off: the state directory is inside the tree" | `broker.state_dir` lies inside `tree`, where the manager could rewrite the agent records | move `broker.state_dir` outside the tree, then `lever reload` |
| 503 `tool <name>: backend unavailable` on a tool call | the tool's server isn't listening | `grep backend_unavailable .lever-state/broker.log` names the backend and the error; `lever doctor` (`tool backends` row); start your server |
| `lever apply` fails: "the broker on 127.0.0.1:8444 belongs to another lever instance" | another instance on this host uses the same broker ports | give this instance its own `broker.jail_port` and `broker.admin_port`; see [two instances on one host](#two-instances-on-one-host) |
| `lever up` fails: "resolve go toolchain … exit status 126" | version-manager shim, no real Go on PATH | `export PATH="$HOME/.asdf/installs/golang/<ver>/go/bin:$PATH"` (doctor prints the exact line) |
| `lever apply`/`up` fails at `scion-server`: "hub not ready after …" | a hub start spends about 15 s before it serves (most of it a GCP metadata lookup that times out off GCP), and a cold start after a reboot or a scion pin change takes longer. lever waits up to 2 minutes and prints a line after 15 s; before 0.30.0 it gave up after 30 probes (about 30 s), and a retry seconds later found the hub up | run the command again; if it fails again, read `~/.scion/server.log` in the guest (`orb -m lever-<name>` or `limactl shell lever-<name>`). "no scion server is running in the jail any more" means the server exited during start-up: its log says why |
| `lever apply`/`up` fails at `scion-server`: "the hub failed to start twice" | the hub exited during start-up, or scion refused to start it as already running while no scion server ran (a stale `server.pid`). lever starts it once more after 3 s before it fails; the error quotes what each attempt added to `~/.scion/server.log`, says it added nothing, or says lever could not read the log (a symlink there is never followed) | read the quoted lines, and the whole `~/.scion/server.log` in the guest; "added nothing" with "already running" means a pid file lever could not clear: remove `~/.scion/server.pid` in the guest when `pgrep -f 'scion server'` finds no server, then run the command again |
| `lever apply`/`up` fails at `start-manager`: "manager … stayed in phase \"created\" … and did not settle"; the guest's `~/.scion/server.log` shows `context canceled` on a start about every 30 s | the first rootless start of a large image (several GB) builds podman's user-namespace layer copy, which can take longer than scion's ~30 s start timeout; scion then deletes the partial work and starts again from zero, every time. lever 0.34.2 and later warms the copy of every image in the `load-image` step (a warning there means the warm-up failed); once a warm-up finished, later bring-ups skip it while the jail holds the same image, until the image archive or the lever binary changes. To force one, remove `.lever-state/lifecycle.json` | in the guest, as the jail user: `podman run --rm --userns=keep-id:uid=1000,gid=1000 --entrypoint true <image>` (it can take a few minutes), then `lever up --fresh` — a manager that never left phase created has no conversation to lose |
| `lever up` fails: "manager … cannot be resumed: <dir> mounted by the manager record but no longer on the host" (before 0.30.0: podman `statfs /lever/<dir>: no such file or directory`) | the manager was created with `manager.read_only` naming `<dir>` (or a worker dir while the list was set); the record keeps that mount for life, and the directory was deleted after the entry was removed from `lever.yaml`. lever reads the mounts off the stopped manager container, or, with no container, off the hub record, and refuses every resume (the forced resume of an `error` phase too); it only warns when it keeps a running manager as it is | recreate the directory (`mkdir`, empty is enough) and run `lever up` again; to drop the mount, run `lever up --fresh --keep-conversation`. Keep a removed entry's directory until that fresh create |
| `lever up` exits **3**: "resume (or resume --force) of the manager failed. lever did NOT delete the manager …" | scion could not resume the manager record (a late runtime broker, a container whose state the VM lost, a wedged harness). lever keeps the record and the conversation; it never starts a fresh manager on its own after a failed resume | run `lever up` again — a transient failure clears; `lever doctor` (manager row) for the cause. To give the session up, run `lever up --fresh` (it backs the conversation up first; `--keep-conversation` resumes the new manager on it). In a script, test the exit code (3), not the text: the message ends with the hub's own words after "Cause:" |
| `lever up` exits **3**: "… the hub holds a stop claim on the manager …" | the hub refuses every resume while a stopped container from an interrupted start exists, and lever could not clear it (a container still running or changing between lever's two looks, a failed removal, or a claim the hub kept past the wait) | running `lever up` again does not help until the cause the message names is gone: see [a stop claim the hub never releases](#a-stop-claim-the-hub-never-releases) |
| `lever up`/`apply` fails at `start-manager`: "did not come up … the harness is not live — cause: no conversation to continue" | the manager was never sent a message, so its home holds no transcript, and the resume's `claude --continue` found nothing to continue. `lever up` starts such a manager fresh on its own once it has checked the home from the guest, when the resume ran in its bring-up (on a terminal too: a resumed manager is attached only after claude reports its session start); this message means it could not prove the home empty (the line before it says why), the resume was `up`'s own (the hub was still running), or the command was `lever apply` | `lever stop && lever up` (the resume then runs in the bring-up, which makes the fresh start when the line before did not give a reason), or `lever up --fresh`: it backs up any transcript first, so nothing is lost ([the manager's conversation across `--fresh`](#the-managers-conversation-across---fresh)) |
| `lever up --fresh` fails: "start-manager: lever could not confirm that the previous manager's container <project>--<manager> is gone (podman: …), so it staged no enrolment ticket and created no manager" | the old manager's container mounts the tree and could redeem the new manager's enrolment ticket, so lever stages the ticket only once podman lists no container by the manager's name. A container with no process in it is removed by id; one still running, one that starts again, or a podman that cannot answer leaves the wait to run out after 30 s. The manager record is already deleted, and any conversation was backed up before the delete | in the guest, as the jail user: `podman ps -a --filter name='^<project>--<manager>$'`; if it is still listed, `podman rm -f <project>--<manager>`; then `lever up --fresh` again. The same message after lever's own fresh start of a manager with no conversation is fixed the same way |
| `lever up` fails at `mint-manager-bootstrap` or `start-manager`: "the hub's agent list is too large for lever to read" | an agent's hub record carries an oversized status or activity (every agent can write its own), so scion's agent list passes lever's cap on its output and no retry can read it | if the manager's record is the large one, `lever up --fresh --keep-conversation`: it backs up the conversation, deletes the record by name (which needs no list) and brings the manager back on that conversation. If `lever up --fresh` then says the list is still too large with the manager's record gone, a worker's record is the large one: lever cannot read the list to tell which, so run `lever worker purge NAME --force` for each worker that may be the one (its work product is kept), then `lever up` and, if the manager was deleted, `lever conversation restore <id>` with the backup id it printed |
| `lever up` exits **4**: "the hub refused resume of the manager. lever kept the manager …" | the hub refused the call: a controller token without `agent:lifecycle`, or a phase that cannot be resumed now | `lever apply` (it re-mints a token whose scopes changed, while agents run), or wait and retry. Do **not** answer exit 4 with `--fresh` |
| Changed `manager.image` (or rebuilt under a new tag) but the manager still runs the old image; doctor's `manager image` row fails | a manager record keeps the image it was created with — `lever up` resumes it unchanged, and a `stop && up` is a resume too | `lever up --fresh` — the bring-up deletes the record once the hub is up and creates the manager on the configured image (add `--keep-conversation` to keep the conversation; plain `--fresh` starts a new one after backing the old one up; before 0.21 the flag was silently dropped after `stop`) |
| Doctor's `agent lever version` row fails | the agent image's in-jail code does not match the host `lever`: its `lever_jail_abi` label differs from the host's jail ABI (or, on an image without that label, its `lever_version` release differs). The tag names only the arch, so any `make lever-image` on the host (a throwaway instance, another checkout) replaces it. A release that changed no in-jail code keeps the jail ABI, so the row passes and shows the release difference as information | rebuild from the host lever's source: `make lever-image LEVER_IMAGE_FORCE=1`, then any instance image built `FROM` it; `lever apply`; `lever up --fresh` to recreate the manager on it (the conversation is discarded) |
| On `lima` with `egress: open`, every agent turn ends in `Request timed out` (about 4.5 min) while `lever up` looks fine; doctor's `guest DNS` row fails | the guest resolver is a nat DNAT to the host alias on a per-boot port, which the `LEVER_EGRESS` alias DROP swallowed (lever < 0.22.2, lever#34); in the guest, `sudo iptables -L LEVER_EGRESS -v -n` shows the `-d <alias> DROP` counter climbing with every lookup | upgrade lever and re-run `lever apply` — the open posture now ACCEPTs the live `LIMADNS` DNAT targets ahead of the alias DROP; `lever doctor`'s `guest DNS` row confirms a lookup completes |
| Doctor's `manager agent` row says the harness is `stalled` (or `crashed`/`offline`) over an `Up` container | the harness stopped completing turns: it cannot reach the model API (guest DNS, an outage), or its credential expired; the hub marks `stalled` after its `stalled_threshold` (default 5 min without an activity event) | `lever attach` shows the harness (a stuck call ends in `Request timed out`); check the `guest DNS` and credential rows; `lever stop` then `lever up` restarts the harness. If scion's `auto_suspend_stalled` is on, the hub suspends the manager itself and `lever up` resumes it into the same state until the cause is fixed |
| After the host slept, the manager's replies, status updates and heartbeats fail with `401 … token is expired` (agent.log: `AUTH_LOST`); doctor's `manager agent` or `agent hub tokens` row fails with "hub token expired" | scion's agent hub token lives 10 h and sciontool refreshes it 2 h before expiry with a timer that stands still while the host sleeps; an expired token cannot refresh itself. Doctor warns earlier, when a refresh is overdue | `lever apply` (or `lever up` on a running manager) runs `scion reset-auth` for every running or stopped agent whose token expired — no restart, the conversation is kept. The broker also checks every 5 min and resets a running agent's lapsed token itself (governed by `broker.auto_reenrol`; audit `op=hub-token`); see [agent session heals](#agent-session-heals). By hand, in the guest: `scion reset-auth <agent> -g <mount>` with the controller PAT |
| Doctor's `manager agent` row: "session ended in the hub (phase stopped), but claude still runs in its container"; `lever attach` refuses | another claude process in the manager's container — e.g. `podman exec … claude mcp list` — exited and fired the SessionEnd hook every claude there shares; sciontool reports any SessionEnd as phase stopped. The hub resumes a stopped record in a NEW claude session (only a suspended one gets `--continue`) | `lever apply`: it has the agent report its session running again, and the conversation continues; `lever stop` does the same before it suspends. Do not run `claude` in an agent container through `podman exec` |
| Doctor's `manager agent` row: "claude has exited (phase stopped)", or `lever up` logs that a stopped record resumes in a new claude session | the session really ended (or the record was stopped while the machine was down); scion's hub resumes a stopped record without `--continue` | `lever up`, then `lever attach` and `/resume` to pick the old conversation (it stays in the agent home) |
| `lever-manager agent resume <w>` returns 502 after `lever stop && lever up`; the audit detail ends in `statfs …/lever/tickets/<w>: no such file or directory` | the worker's ticket directory is a tmpfs under the run user's `XDG_RUNTIME_DIR` and the jail restart emptied it; before 0.22.4 the resume verb never re-staged a ticket (lever#36) | upgrade lever; on an older version, stage one through the admin route (`curl -X POST 127.0.0.1:8444/worker-ticket -d '{"worker":"<w>"}'`) and resume again |
| `lever apply`/`up` fails at `load-image`: "payload does not match any of the supported image formats … trying to reuse blob … readlink …/overlay/l/: no such file or directory", maybe after podman's "storage corruption might have occurred" | the jail's podman store holds a damaged layer left by an earlier failed or interrupted load, and podman picked it to reuse; the image archive is fine. Doctor's *podman storage* row counts the layers no image uses | back up the guest's `~/.scion`, then as the jail user `podman system reset --force`, then `lever up` without `--fresh`: see [recovering the jail's podman store](#recovering-the-jails-podman-store) |
| `lever up` reports the manager died and names a tmux server crash | the tmux server in the manager's container crashed (sciontool reaped it after a fault signal), taking claude's pane with it | `lever up` starts it again (the conversation is kept); in a Lima jail the guest keeps the core in `/var/lib/lever/cores` (see [tmux server crashes](#tmux-server-crashes)) |
| The attach view is frozen (or keeps an old terminal's size) while the agent works | a stale tmux client: an earlier attach whose terminal went away is still attached | `Ctrl-L`; else `Ctrl-b d` and `lever attach --detach-others`, which detaches the stale client (a plain `lever attach` leaves it attached; see [a frozen attach view](#a-frozen-attach-view)); `Esc` leaves Claude Code's background-agent view if a stray key opened it |
| Manager boots into a stale/odd state | suspect the tree, not the thread | see [security-model §5.1](/security-model/config-trust/) — `--fresh` resets the conversation, not the tree |
| Doctor nags `skipped-modified` about a SKILL.md / CLAUDE.md you customized on purpose | your edits aren't recorded as accepted | `lever init --adopt` — records them as your baseline (host-side); doctor then passes, and any change *past* that baseline still fails as "modified since adoption" (tamper signal preserved) |
| `lever up` printed `is up.` but the manager is dead moments later, or doctor's `manager agent` row fails | the harness died after scion reported the record running — a failed pre-start hook (`lever-agent boot`), an oversized boot task (see `prompt_file`), or `claude --continue` with no conversation to continue | after a start or resume, `lever up` waits until claude's tmux pane in the manager container is alive (up to 2 min: the pre-start hook runs first), then until claude reports that its session started (lever's `claude-ready` hook, up to 2 min more), and reports the manager up as soon as it has: a failed pre-start hook, an oversized task and a `--continue` with no conversation all end before claude starts a session, so before that report. A manager whose image has no `claude-ready` hook (built by an older lever) keeps the older check, with a note: a 3 s settle window counted from the pane, then a second look at the pane (10 s counted from the hub record when the pane cannot be probed). A claude whose pane stays alive but which never reports in the 2 min (a dialog that waits for a key before its session starts, a `/tmp` claude cannot write, hooks disabled in its settings) is not failed: lever falls back to the 3 s settle window and its second look at the pane and container, and if they pass reports the manager up with a warning that claude never reported its session start, so the readiness signal is missing and the settle window decided; `lever attach` shows what claude waits at. A death during that window still fails. `lever up` on a terminal does not wait for the report from a manager it has just created: it attaches as soon as the pane is alive. A resumed manager is attached only after the same wait as without a terminal, so a `claude --continue` that exits for want of a conversation is caught first. Either way `up` looks at the manager again after you detach, reporting `is not running after the attach ended` with what it saw (the bring-up record, and doctor's *last bring-up* row, still say the bring-up itself succeeded); `--no-attach` and `lever apply` always wait. It reports `came up, then died` when the container stops, the hub record leaves running, or the pane dies before the report; a claude that exits before it comes up (tmux answers in three probes in a row but claude's pane is not alive: scion's shell window keeps tmux and the container up) is `came up, then died: claude exited before it came up`, within a few seconds. It reports `did not come up` when the container runs but no tmux server answers in it after the wait (a hung pre-start hook). When the probe itself cannot run (it times out or fails a few times in a row), the container still running (podman's own state, not the hub's) after the window counts, with a warning. The container log in the guest holds the harness's last output. Fix the cause, then `lever up` again |
| `lever up` fails at `start-manager`: the manager "did not come up" with the record running over a container that is not live, after the jail VM was killed or crashed | nothing suspended the manager before the VM went down. lever recognises the new guest boot (or, with no boot recorded, a container podman last started before the current boot), and in the same boot a container podman shows exited or gone, and suspends and resumes the record itself; this still shows when podman in the guest cannot say whether the container runs or when it started, when podman lists it `created`, or when the suspend fails | `lever stop`, then `lever up` (the conversation is kept). See [recovery after a hard VM kill](#recovery-after-a-hard-vm-kill) |
| `lever up` (or `apply`) warns `the manager's claude never reported its session start to lever` | claude's tmux pane stayed alive for 2 min, but lever's `claude-ready` hook never wrote its file: claude most likely waits at a dialog before its session starts (a trust, login or update prompt), cannot write `/tmp` in the container, or runs with hooks disabled in its settings. With no readiness signal lever used the 3 s settle window and a second look at the pane (or, when the pane cannot be read, the container) instead, and counted the manager up | `lever attach` shows what claude waits at; answer or fix it. Check that `/tmp` in the manager image is writable and that the agent's `claude_settings` do not disable hooks. A death during the window still fails the start |
| `lever up` (or `apply`) prints `start-manager: manager "<name>" still starting — …; 45s elapsed` | a manager start takes a while: the container start, the pre-start hook and claude's boot up to its session start can run over a minute | nothing: it prints a line about every 15 s with what it waits for, the hub's phase and container, and the time since the start. A line that repeats the same stage for minutes names where it is stuck |
| The manager start fails (`claude exited before it came up`, or `came up, then died`) and the error names a stale background session; or doctor's `claude background sessions` row warns | the conversation was moved into a Claude Code background session (`/background`, `/bg`, the left-arrow key) before the last restart; its session records name the old container, and `claude --continue` refuses | move the stale records aside in the agent home, then `lever stop && lever up`; see [background sessions and /login](#background-sessions-and-login) |
| Doctor fails "modified since adoption" | something changed a scaffold after you adopted it — possibly an agent (the tree is agent-writable) | review the diff first; if the change is yours, re-run `lever init --adopt`; if not, `lever init --force` restores framework content |
| `lever apply`/`up` fails at `hub-identity`: "lever-admin resolves to scion's dev user on a hub lever brought up without dev auth" | something started this instance's hub with dev auth (scion's workstation default), which seeds scion's dev user | stop that hub; if the hub database is disposable, `lever up --reset-hub-identity`. See [hub identities](#hub-identities) |
| `lever apply`/`up` fails at `hub-identity`: "the hub does not list lever's lever-controller role …, but lever-admin's row predates this run" | the hub database is not the one lever recorded, and lever cannot tell a deliberate reset from damage | if you reset the hub database on purpose, `lever up --reset-hub-identity`; otherwise find out what changed the hub before re-running |
| `lever apply` fails at `hub-identity`: "the controller (scion's dev user) lacks an authority lever needs after its demotion … It stays a member" | the first apply after an upgrade demoted the controller, and the probe of the controller PAT then failed | lever's agent operations that need the missing authority fail until it is fixed; lever does not make the controller an admin again. Report the error text; the fix is a permission on lever's `lever-controller` role |
| `lever apply` fails at `hub-identity`: "lever-controller's address does not stay on the controller … long enough to mint or revoke its token" | a token was due (missing, near expiry, or with other scopes), and something, most likely an agent, kept renaming scion's dev user through the hub's identity route | removals of remote logins already took effect and the old token keeps working. `lever stop`, then `lever apply`; find which agent made the calls |
| `lever apply` warns "the controller's address is … right after lever re-pinned it" | something keeps renaming scion's dev user, most likely an agent; the apply does not need the address unless a token is due | find the agent; until it stops, lever's messages carry the agent-chosen sender label (see [credentials](/security-model/credentials/)) |
| `lever apply`/`up --reset-hub-identity` fails: "the tree's project marker … names project …, but lever last registered …" | the tree's project marker `.scion/project-id`, in the manager's workspace, names another project than the one lever registered | if the marker is lever's own (a project you re-created on purpose), remove `<tree>/.scion/project-id` on the host and run again; otherwise an agent wrote it. A marker the register-project step re-created (a new local ID) is accepted when the jail's scion config pins the tree to the registered project (`hub.projectId`), so this needs no action after a re-init |
| `lever apply`/`up` fails at `register-project`: "the jail holds N scion registrations of the tree …" | the jail's `~/.scion/project-configs` holds more than one registration of the tree, and re-registering would delete them all, the manager's home among them | the error names the one named for lever's project, which holds the manager's home: in the jail move the others out of `~/.scion/project-configs`, make `<tree>/.scion/project-id` hold that project's ID, and run again; or start the tree as a new project as in the row below |
| `lever apply`/`up` fails at `register-project`: "the tree's project marker … but the jail's one scion registration of the tree is …" | `<tree>/.scion/project-id` is gone, unreadable or names another project than the tree's registration (an agent may have rewritten it), and re-registering would delete the manager's home, its conversation and every suspended agent record | restore `.scion/project-id` with the ID the error names and run again; to start the tree as a new project instead, `lever conversation backup`, remove `.lever-state/hub-identity.json` and run `lever apply --reset-hub-identity` |
| A worker start or resume is refused: "lever stopped a worker whose container mounted scion's project configuration …"; doctor's `scion project config` row names the worker | a worker's running container mounted the tree's `.scion` (most likely its directory was swapped for a link to it after lever checked it), so it could write it from its start until the broker stopped it. The broker recorded it in `scion-config-breach.json` in the state directory and starts no worker until it is cleared | check `<tree>/.scion` on the host for `templates/` or `harness-configs/` entries, a `settings.yaml` (`.yml`, `.json`) or anything else lever did not write, check that `project-id` holds the ID lever registered (`project_id` in `.lever-state/hub-identity.json`; after a re-init, a new local ID the jail's scion config pins to it), and check the worker's directory; stop any worker still running (`lever worker stop <name>`), then run `lever apply` (or `lever up`): it clears the record once no worker container runs, the tier is empty and the `project-id` names lever's project, and fails naming what is wrong otherwise. If the broker could not write the record, `lever reload` clears it |
| A worker start or resume is refused: "the tree's .scion holds scion project configuration lever did not put there, or its project-id no longer names lever's project" | the broker checks the tree's `.scion` before every worker start, resume and re-enrol: a tier entry is there, or `project-id` is gone, unreadable or names another project | `.lever-state/broker.log` names what it found: move tier entries out of the tree, restore `project-id`, and start the worker again |
| `lever apply`/`up` fails at `project-marker`: "… lever does that only while no container runs in the jail" | the tree still has the one-file `.scion` marker, and the manager or a worker is running | `lever stop`, then `lever up` |
| `lever apply`/`up` fails at `project-marker`: "lever converted the tree's project marker … but cannot confirm no container started in the jail while it did" | a container started while lever converted the one-file marker, or podman could not be asked afterwards; the new `.scion` may have been written | `lever stop`; on the host check that `<tree>/.scion` holds only `project-id` with the ID the error names (move anything else out of the tree); then `lever up` |
| `lever apply`/`up` fails at `project-marker`: "… holds something other than …" | something wrote into the directory lever was making to replace the one-file marker, or into `.scion` right after the rename | inspect the tree; make `.scion` a directory holding only `project-id` with the ID the error names, remove any `.scion.lever-new.*`, and run again |
| `lever apply`/`up` fails at `project-marker`: "the tree's one-file project marker … records project slug …" or "… cannot be converted" | the tree still has the one-file `.scion` marker an older scion wrote, and lever cannot convert it without moving the project's registration (see [upgrading onto scion's directory marker](#upgrading-onto-scions-directory-marker)) | for another slug: to keep the agent homes, in the jail rename `~/.scion/project-configs/<old slug>__<id>` to `lever__<id>`, set `project-slug: lever` in the file, and run again. Otherwise register the tree as a new project as the error says |
| Doctor's `hub authentication` row fails | the hub runs without lever's auth settings (started by hand, or before a key change), the hub admits an address nobody invited (not `invite_only`), the jail's public key differs from the host key or its directory or file is not root's or is writable by others, a login provider is configured, or scion's dev token exists | `lever apply` (it reinstalls the key, pins the settings, removes the dev token and restarts the hub when they differ) |
| Doctor's `hub identities` row fails | another hub admin exists, the controller holds a token lever did not record, or scion's dev user was renamed since the last apply | `lever apply` (it demotes extra admins, restores the controller's address and revokes the controller's tokens lever did not record; a token the hub lists without a prefix is reported, not revoked) |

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
`.lever-state/instance-id.json`, and its broker reports it on `/epoch`. `lever apply`, `up` and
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
streams), then `lever up --fresh` to recreate the manager onto it — a plain `up` (or `stop && up`)
resumes the record on the image it was created with.

## Recovering the jail's podman store

The agent images and containers live in the jail's rootless podman store. That store can be
damaged in a way that the image archive is not, and then every image load fails.

**Symptoms.** `lever apply` or `lever up` fails at `load-image`, and podman's error (lever prints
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

- **Lost:** every image in the jail (`lever up` loads the configured images again, from `image_tar`
  or the host Docker store, and warms them, which takes a few minutes for a large image); every
  container, the manager's and the workers', with anything written inside a container outside
  its mounts (packages an agent installed at run time, for example); podman volumes and networks
  in the jail.
- **Kept:** the hub database and the manager's record (`~/.scion` in the guest), the agent homes,
  where each conversation lives (bind mounts, outside the podman store: the manager's under
  `~/.scion`, the workers' and spawned agents' under `~/.lever/agents/`), the tree, and lever's
  state on the host, the worker records in `.lever-state/runtime/` included. `lever up`
  re-applies lever's guest configuration either way. A worker that was running reads `error`
  afterwards; resume it.

### The runbook

1. **Back up first.** Open a shell in the guest as the jail user (`orb -m lever-<name>` or
   `limactl shell lever-<name>`). Do not use `lever stop` here: it powers the guest off, and the
   steps below need it running. Stop the hub so its database is not written during the copy
   (`scion server stop`), then the agent containers so no agent writes its home during the copy
   or is killed mid-write by the reset (`podman stop --all`; on a damaged store it may fail for
   some containers, which the reset then removes). Then copy the scion directory, which holds the hub database (`hub.db`) and
   the agent records, to a place outside the podman store:

   ```sh
   (umask 077; tar -C "$HOME" -czf "$HOME/scion-backup-$(date +%Y%m%d-%H%M%S).tar.gz" .scion)
   ```

   Make sure the agent homes are in a backup too. If a container still exists, this lists its
   bind mounts (and nothing else, so no environment value is printed):

   {% raw %}
   ```sh
   podman inspect --format '{{range .Mounts}}{{.Source}} -> {{.Destination}}{{println}}{{end}}' <container>
   ```
   {% endraw %}

   Copy any home directory outside `~/.scion` the same way, `~/.lever/agents` (the workers' and
   spawned agents' homes) among them. Copy the archives off the guest if
   the guest itself is in doubt.
2. **Reset the store, as the jail user** (the same shell; not as root, whose store is a different
   one): `podman system reset --force`. If podman complains about `XDG_RUNTIME_DIR`, run
   `export XDG_RUNTIME_DIR=/run/user/$(id -u)` first.
3. **Bring the instance up again on the same records:** `lever up` on the host, **without
   `--fresh`**. The `load-image` step loads and warms the images again, and the manager record
   resumes with its conversation. `--fresh` would discard the conversation and is not needed.
4. `lever doctor`: the *podman storage* row should read `no orphan layers`.

If `lever up` then exits 3 (the resume failed), see the troubleshooting table; the record and the
conversation are still kept. To restore the backup, stop the hub, move the damaged `~/.scion`
aside and unpack the archive in `$HOME`.

## Nested virtualization

With [`nested_virt`](/reference/config/#top-level) the manager runs KVM guests inside the Lima
jail VM (to test lever itself, for example). That load runs the guest kernel's KVM code and the
host's nested SVM/VMX emulation, both less exercised than plain KVM. In one incident a Lima guest
(Ubuntu 24.04, kernel 6.8.0-146 GA) running a nested VM on an AMD host took a kernel page fault
on an idle CPU about 45 minutes after the nested VM started; the oops path faulted again (a
double fault on the stack guard page), then ran `kmsg_dump`, whose EFI pstore backend made an EFI
runtime call that hung in a spinlock. CPU after CPU soft-locked for about a day, until Lima
killed QEMU. lever answers that with three things: the guest recovers instead of hanging, a newer
guest kernel, and a `lever up` that resumes the manager after such a kill.

### Crash recovery in every Lima guest

Every `lever apply` and `lever up` converges these in every Lima guest, `nested_virt` or not
(an existing VM gets them on its next apply or up). `lever up` does it before it looks at the
manager, so it runs whether up then applies, resumes a suspended manager or only attaches to a
running one. They are on by default and have no switch:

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
lever's default on macOS) a guest reboot usually stops the VM. Either way, `lever up` brings it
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
down with it; `lever up` brings the manager back, workers are restarted as usual.

lever has no setting to turn it off, and an override file does not hold: every `lever apply` and
`lever up` rewrites `/etc/sysctl.d/99-lever-crash-recovery.conf` and sets the value in the running
kernel again. `sudo sysctl -w kernel.softlockup_panic=0` in the guest turns it off until the next
apply or up. If it bites repeatedly, give the VM fewer vCPUs than the host has free, keep the host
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
stop`, then `lever up`, is enough. There is at most one such reboot per bring-up, and a VM that
was already running is never rebooted, since agents may be working in it.

What is still pending after that, or on a running VM, prints `jail: reboot pending: …` (the line
names only what is missing); `lever stop`, then `lever up`, reboots the VM and keeps the manager
conversation. A reboot whose `limactl stop` fails while the VM still runs leaves it running with
the line printed; any other failure fails the bring-up, and the next `lever up` starts the VM with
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
`hwe` installs nothing and warns. Unset, it is `hwe` with `nested_virt` and `ga` without: the 6.8
GA kernel is the one that crashed under nested load, and an instance that runs no nested VM has
no reason to change kernels under it. lever installs the package on the next apply or up and then
warns that a reboot is pending until the guest runs the new kernel (`lever stop`, then `lever up`).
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
  time. While the stamp names the VM and the instance's posture is `egress: closed`, apply and up
  warn and do not run apt, so they do not wait out apt's timeouts each time. An apply under the
  open posture tries again and removes the stamp when the package is installed; deleting the
  stamp makes the next apply or up try again. A recreated VM has a new machine id, so an old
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

A guest killed hard (a wedged kernel, QEMU killed, a host crash) and started again leaves the hub
record saying "running" over a container that never started in the new boot: nothing suspended
the manager. Earlier releases' `lever up` refused ("record says running, but its container is
\"created\" — the harness died; `lever stop` then `lever up` resumes it").

lever now records the guest's boot id (`/proc/sys/kernel/random/boot_id`, new on every boot) in
`.lever-state/lifecycle.json` each time it sees the manager live. When `lever apply` or
`lever up` finds the record "running", the boot id changed since, and the manager's container is
not running (podman's own answer in the guest; when podman cannot be asked, lever does nothing,
because the hub briefly reports `created` for a container that is starting), it logs
that the VM restarted, suspends the record and resumes it: what `lever stop` + `lever up` did by
hand. The conversation is kept; lever never uses `--fresh` for this.

When no boot id was recorded yet (the first bring-up after upgrading from a release before
0.35.0, or a lost `.lever-state/lifecycle.json`), podman's own start time stands in for it: lever
recovers the same way when podman says the manager's container is not running **and** that it last
started before the guest's current boot (`State.StartedAt` against `btime` in `/proc/stat`). A
container podman never started is not evidence.

In the same boot, a record the hub reads "running" over a container podman shows `exited` or
`stopped`, or no longer has at all, is recovered the same way: suspended and resumed, the
conversation kept. A container podman lists as `created` (a start under way) is not evidence. When
podman cannot be asked, or the suspend does not take, the liveness gate refuses the manager and
names `lever stop`, then `lever up`; lever tries the suspend once per run.

A worker or spawned agent needs none of this. After the guest comes back, one that was running
reads `error` (its container is gone or exited). `lever worker resume NAME` (or the manager's
`agent resume`) starts it again on the same conversation.

### A stop claim the hub never releases

A VM that goes down while the manager is starting can leave the hub holding a *stop claim* on
the manager: the hub turns a start it cannot confirm into a stop, and releases the claim only once
the broker's inventory shows the container gone or exited. After the reboot podman may list the
manager's container as `Created`, which the hub counts as running, so the claim is never
released and every resume is refused with
`start_in_progress: A stop is in progress for this agent (since HH:MM) ... (status: 409)`.
`lever doctor`'s *manager agent* row names a stopped, suspended or error record over a `Created`
container.

`lever up` (and `lever apply`, `lever conversation restore` and the broker's bounce of the manager
when its certificate lapsed) recover from it on their own when the resume gets that answer:

1. lever asks podman, as the jail user, for the manager's container (`<project>--<manager>`, the
   name lever derives itself). It acts only when podman reports the container with no process in
   it: created, configured, initialized, exited or stopped. A running or paused container is never
   touched; the hub stops it itself, and lever waits.
2. It looks again after 5 s (30 s for a created, configured or initialized container, since
   created is also the state between a create and its start) and goes on only when podman reports
   the same container id in the same state; otherwise it removes nothing and stops.
3. It removes the container by that id, without `--force` (podman refuses to remove a running
   container).
4. It retries the resume for up to about three minutes: the hub releases the claim on its next
   sweep after a broker heartbeat shows the container gone.

The container is removed, and lever keeps no copy of it. The resume creates a new container, so
the old one's writable layer is lost: whatever was written outside the agent home and the mounted
tree (packages installed by hand, files in `/tmp`). That is what any scion resume of a container
that is not running does too. The conversation is in the agent home, a bind mount, and is kept.

When the claim is still held after the wait (the broker may be offline: the hub keeps claims while
it is), lever stops with the manager and its conversation kept. By hand, in the guest as the jail
user:

```sh
podman ps -a --filter name='^<project>--<manager>$'      # must not show it Up
podman rm <project>--<manager>
```

then, within about two minutes, `lever up`. Workers are not covered: the broker resumes them at
the manager's request, and lever does not remove a worker's container on that path. The broker's
own bounce of the manager is covered, since only the manager's own lapsed certificate starts it.

### If a nested VM wedges the guest

1. With the crash recovery in place the guest should panic and reboot by itself within seconds of
   the oops or soft lockup. The hub and the manager do not come back by themselves: run
   `lever up`, which resumes the manager (above).
2. If the guest stays wedged (no answer from `limactl shell <vm> true`, QEMU at full CPU), stop
   it on the host: `limactl stop --force <vm>`, or kill its QEMU process. Then `lever up`.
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

On a Linux host every bring-up that starts a stopped VM (`lever up`, `lever apply`, `lever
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
(`lever stop`, then `lever up`) to get the limit; until then each bring-up warns that the running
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
`lever stop` (or `limactl stop -f <vm>` when that hangs), then `lever up`.

### Saved guest console logs

Lima recreates the VM's console and host-agent logs (`serial.log`, `serialp.log`, `serialv.log`
and `ha.stderr.log` in the instance directory, `limactl list <vm> --format '{{.Dir}}'`) each
time the VM starts, and the guest keeps no crash record of its own (EFI pstore is off, above). So
before `lever apply` or `lever up` starts a stopped Lima VM, lever copies those files to
`.lever-state/guest-logs/<UTC time>/` (for example `20261015T030405Z`; the directory is 0700,
each file 0600). Empty files are skipped, each copy keeps only the last 4 MiB of its file, and a
link or any other non-regular file is not copied (the apply warns). A set whose serial log holds
a kernel panic, oops or `BUG:` line is named `<UTC time>-panic` and kept apart from the others,
so routine restarts do not push it out. lever keeps the 5 newest sets of each kind: at most ten
sets, 160 MiB in the worst case.

A panic the guest recovers from by itself (it reboots 10 s later) leaves the VM process running,
so its trace stays in the live `serial.log` until the VM next restarts. `lever apply` and
`lever up` against a running VM look for such a line in that log and, once per VM run, save a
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
   grub's default) before the next `lever apply` or `lever up`: both set `panic_on_oops=1` again.

This path is unverified on Lima as of this release (the console steps vary by Lima version and
driver).

## Upgrading lever

1. Pull and rebuild: `cd lever_to && make all` (the host `lever`, `lever-tool-github`,
   `lever-tool-whisper` and `lever-tool-tts`), and if the agent-side binaries changed, rebuild the agent image
   (`make lever-image`, or `make lever-image-bins` + your instance's own image build), then
   `lever apply` to load it (or re-save it over the `image_tar` archive on a Docker-less host,
   then `lever apply`). The manager runs a new image only after
   `lever up --fresh --keep-conversation`, which keeps its conversation. The agent-side binaries changed when the release's jail ABI did:
   `lever doctor`'s `agent lever version` row fails after step 3 if they did.
2. `lever init` — refreshes the scaffolded skills (your edited and adopted copies are left
   alone; `--check` to preview). If you've customized scaffolds and doctor nags about them, accept them once with
   `lever init --adopt`.
3. `lever reload` (or `lever stop && lever up` to also power-cycle the VM) — restart onto the new
   binaries/config.
4. `lever doctor` — every check green means the upgrade landed. The `agent lever version` row
   fails while the agent image's in-jail code is older than the host's (its `lever_jail_abi` label
   differs). When the new release changed no in-jail code, the row passes and names both
   releases: no image rebuild and no `lever up --fresh` is needed.

### Upgrading onto Lever's own agent runtime

From this release every worker and spawned agent runs on Lever's own podman runtime; the manager
stays on scion. Rebuild the agent image first (the jail ABI changed). Then one `lever up` (or
`lever apply`) moves the agents an older Lever left on scion, in the `migrate-agents` step after
`register-project` and before the manager starts. For each agent, under its lifecycle lock, it:

1. suspends it if it runs, and waits up to 60 s for its container to go;
2. backs up its conversation from scion's home (reason `scion-migration`), into
   `.lever-state/agent-conversations/<name>/<id>/projects.tar.gz`. A failed backup stops this
   agent before its home moves: it stays suspended on scion and waits. `lever up
   --move-without-backup NAME` skips this backup for NAME, to finish an agent whose backup keeps
   failing; its conversation then moves with its home, unsaved;
3. moves its home to `~/.lever/agents/<project>/<name>/home` in the VM, and removes the moved
   home's `.scion` (its hub token and scion's staged secrets). With no home to move it makes an
   empty one, and the agent's next start is a new conversation;
4. writes its runtime record: suspended, or stopped when it was stopped on the hub or its template
   is gone. An agent whose template is gone gets the configured default image (the one a worker
   with no image of its own runs), never the image its hub record names;
5. deletes its hub record, and confirms the delete with a fresh list. The hub's delete revokes
   every credential the hub issued the agent and keeps the record when it cannot, so a confirmed
   delete is a confirmed revocation;
6. only then takes it off the gate's list: until its hub record is confirmed gone, an adopted
   agent still waits.

The step prints one line per agent:

```text
lever: moved worker off scion (conversation backed up as <id>); it is not running, and its next start is continue
```

Every moved agent stays down, as after `lever stop`. Resume the ones you need (`lever worker
resume NAME`, or let the manager do it). A suspended agent continues its conversation; a stopped
one starts a new one. At its first start, init removes scion's hooks from its
`~/.claude/settings.json` and scion's block from its `~/.claude/CLAUDE.md`. Keep the backup
elsewhere if you want it beyond the agent's newest 10 backups in that directory.

**The gate is per agent.** The records file `.lever-state/runtime/agents.json` holds the gate in
`migration`:

- `pending`: no migration has read the hub yet. Every worker and spawned agent waits, and so does a
  spawn.
- `partial`: a migration read the hub. Only the agents in `unmoved` (still on the hub, adopted or
  not) wait. Every other agent works.
- `done`: nothing waits. The step is then a no-op that costs one file read.

A lifecycle verb (start, resume, stop, suspend, recycle, purge, destroy, new session, session
switch, wake) on an agent that waits answers 503 with reason `busy` (exit `75` from `lever
worker`):

```text
busy: agent NAME has not been moved off scion yet; run `lever up` to finish its move, or remove NAME from the config
```

A spawn while the gate is `pending` answers:

```text
busy: the agents' move off scion has not run yet; run `lever up` to finish the upgrade, then try again
```

One agent that keeps failing holds up no other, and neither does it hold up the bring-up. An agent
the step cannot move is a warning, named with the step it stopped at (`read`, `suspend`, `backup`,
`move-home`, `adopt`, `delete-hub-record`, `release`), the reason and the fix; it keeps waiting,
and the step goes on to start the manager:

```text
lever: warning: worker was not moved off scion (at backup: …); it stays refused until it is, and every other agent works. To finish it, fix what it names, then run `lever up` again (it continues where this stopped); to move it without a backup of its conversation, run `lever up --move-without-backup worker`
```

Fix the cause and run `lever up` again: every step checks its own result first, so the next run
continues where this one stopped. Only a gate the broker could not write fails the step. A hub
record that is neither the manager, a configured worker nor a registered spawned agent is named
and left alone; it does not hold the gate, and `lever worker purge NAME --orphan --force` deletes it
from the hub.

Doctor's *agents moved off scion* row fails naming each agent still to move, with the fixes above;
it also fails while the hub holds any record besides the manager's, or while the move is pending.
*Agent hub tokens* checks only the manager.

**There is no way back.** An older Lever does not know the new homes or records. If a
conversation does not continue after the move, its backup holds it.

### Upgrading onto lever-signed hub identities

The first apply after upgrading from a lever that used dev-auth windows migrates the hub's
identities while agents run, with one hub restart. Read [the first apply after
upgrading](#the-first-apply-after-upgrading) before you upgrade, and do not downgrade afterwards.

### Upgrading onto scion's directory marker

scion now keeps a project's marker in the tree as a directory, `<tree>/.scion/`, holding a file
`project-id`, and refuses the one-file `<tree>/.scion` marker older scions wrote: with it in place
no agent starts, resumes or lists. The first `lever apply` (or `up`, or `reload`) on this release
converts it before any other step, through the jail's own view of the tree. It converts only
while no container runs in the jail: the manager can write the tree root, and one running across
the conversion could reach into the new directory around the read-only mount scion gives `.scion`
when it creates a container. With the manager or any worker running, lever stops and says so; run
`lever stop`, then `lever up`, and the conversion runs before anything starts. lever asks podman
again once the conversion is done: if a container started meanwhile, or podman cannot say, the
apply fails, since the converted `.scion` may have been written; check that it holds only
`project-id` with the ID the error names, then `lever stop` and `lever up`.

1. lever reads the project ID and slug from the file. The slug must be the one scion now derives
   from the tree's mount point (`lever`); otherwise lever stops and says why, since converting
   would leave the agents' homes behind.
2. It builds the new directory beside the file (`.scion.lever-new.*`, on the tree's own filesystem
   so the rename is atomic), checks it holds only the `project-id` it wrote, removes the file and
   renames the directory into place, then checks the result the same way. Anything else in it
   stops lever, which leaves both for you to inspect. The new `project-id` holds the same ID, so the jail's
   `~/.scion/project-configs/lever__<first 8 of the id>` stays the project's registration: the
   manager's home, its conversation and every suspended agent record are kept.
3. It reads the marker back and checks it names the same ID. `scion init` then adds empty
   `agents/` and `templates/` directories to it.

A tree that already has the directory is left alone. lever logs one line when it converts.

To go back to an older lever afterwards, reverse the step first: the older scion refuses the
directory. With the instance stopped (`lever stop`), on the host:

```sh
cd <tree>
id=$(cat .scion/project-id)
mv .scion .scion.dir-backup
printf 'project-id: %s\nproject-name: lever\nproject-slug: lever\n' "$id" > .scion
```

Then run the older lever's `lever up`. Remove `.scion.dir-backup` once it is up.

### Moving a Lima VM to Ubuntu 26.04

lever creates every new Lima VM from a pinned Ubuntu 26.04 LTS cloud image (one URL and sha256 per
architecture; Lima refuses an image whose digest does not match). Lima reads the image only when
it creates a VM, so upgrading lever does not change the release of an existing VM: a VM created
on Ubuntu 24.04 keeps running 24.04, and lever keeps provisioning it as before (the crash
recovery, `guest_kernel: hwe` with `linux-generic-hwe-24.04`, the doctor rows). Doctor's *guest
kernel* row names the guest's release and says when it is not the one new VMs get.

To move a VM to 26.04, recreate it:

1. `lever conversation backup` (the jail must be up).
2. `lever destroy`. It deletes the VM and everything in it: the hub's database, the agent homes,
   the podman store, and anything an agent left in the guest outside the tree. The tree and the
   instance's `.lever-state` are on the host and are not touched.
3. `lever up`. This is a first boot: it downloads the 26.04 image (about 0.9 GB, once per host),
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
  operator login's agent list gains a
  [Contacts section](/remote-access/#the-operators-view-of-contact-conversations).
- **Agent messages and files need the new agent image.** `remote.agent_messages`,
  `remote.files` and `remote.push` are off by default. To turn on agent messages or files:
  `make lever-image` (and rebuild an instance image built from it), `lever init`, `lever apply`,
  then start the agents fresh: `lever up --fresh` for the manager (it backs the conversation up
  first; keeping it with `--keep-conversation` also keeps the skill it started with), purge and
  start for a worker. Push touches no agent: `lever apply` restarts the
  proxy with it.
- **More tools in every instance.** After an image rebuild, every instance's
  `lever-capability` server lists `contacts`, `chat_send`, `contact_files` and `share_file`.
  While files are off, `share_file` refuses with `off` and `contact_files` returns an empty
  answer with a note.
- **Three new doctor rows:** `agent messages`, `files` and `push`. Each says `off` until you turn
  its feature on.
