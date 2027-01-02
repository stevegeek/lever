---
title: Operations & recipes
nav_order: 9
---
# Operations & recipes

Recipes for running an instance day to day. Run `lever` from the instance root, and run `lever
doctor` first whenever something looks wrong: each failed check prints its fix. Every command and
flag is in the [CLI reference](/reference/cli/), every key in the [config
reference](/reference/config/).

| You want to | Read |
|---|---|
| find out what is wrong | [Troubleshooting](#troubleshooting-quick-table), [Health](#health-is-the-instance-up), [Where the logs are](#where-the-logs-are), [An agent that did not start](#an-agent-that-did-not-start) |
| change the config | [On a running instance](#changing-config-on-a-running-instance), [Manager settings](#manager-settings-applied-at-the-next-start), [Claude Code settings](#claude-code-settings-and-the-after-compaction-note), [Shared folders](#shared-folders) |
| manage the manager's conversation | [Start a new one](#start-a-new-conversation), [every day](#a-new-conversation-every-day), [keep it across `--fresh`](#the-managers-conversation-across---fresh) |
| run workers | [Add one](#adding-a-worker-to-a-running-instance), [recycle slots](#worker-slots-the-manager-recycles), [close one](#a-closed-worker), [drive them from a program](#driving-workers-from-a-host-program), [messages that wait](#messages-to-an-agent-that-is-not-running) |
| spawn agents and jobs | [Spawned agents](#spawned-agents), [inputs](#giving-an-agent-an-input), [caches](#sharing-a-cache-between-jobs), [ssh](#spawning-over-ssh), [command runs](#command-runs) |
| stop, lock, attach | [Stop without powering off](#stopping-without-powering-off), [the lifecycle lock](#the-lifecycle-lock), [a frozen view](#a-frozen-attach-view) |
| watch use | [Token usage](#token-usage) |
| install, upgrade, deploy | [Without a terminal](#installing-and-upgrading-without-a-terminal), [from source](#upgrading-lever), [image archives](#deploying-an-image-as-an-archive), [image recipes](#building-a-templates-image-from-a-recipe), [agents onto a new image](#moving-a-long-lived-agent-to-a-new-image), [two instances](#two-instances-on-one-host) |
| back up and recover | [The instance](#backing-up-and-restoring-an-instance), [the tree](#tree-backups), [the podman store](#recovering-the-jails-podman-store), [the VM](#nested-virtualization) |

## Troubleshooting quick table

Tools, messages and chat:

| Symptom | Likely cause | Do |
|---|---|---|
| Tool call denied `missing capability` | the agent attached no token | it should follow its lever skill: mint with `lever-capability`, pass `_capability`. If the skill is missing, run `lever init` |
| Denied with a token attached | not granted, expired or revoked | `tail .lever-state/broker.log`: the deny line has the reason. Fix the grants, then `lever reload` |
| 503 `tool <name>: backend unavailable` | the tool's server does not listen | `grep backend_unavailable .lever-state/broker.log` names the backend and the error; see doctor's `tool backends` row and start your server |
| "unknown recipient", or a new worker is invisible | the broker runs on the old config | `lever reload` |
| `msg send` refused "chat is unavailable"; web chat 503 | chat is off or its server is down | doctor's `chat`, `chat server`, `chat server child` and `chat sandbox` rows, and the `no chat:` line in `broker.log`. The causes and their fixes: [the chat system](/chat-server/#local) |
| `start`, `apply`, `reload` or `hub serve` refuses on `.lever-state/chat/format` or `chat/store` | the chat store is of another format | [the format of the chat state](/chat-server/#the-format-of-the-chat-state) |
| "chat: this server speaks protocol 3 and the caller N" | a hub and an instance run different versions | upgrade the hub and every instance it serves together |
| `chat` row: an owner's "key is not known yet" | the pin has a fingerprint and no card, and no record of that owner was read yet | give the pin a `card:` (`lever identity card` on that instance), or have that instance make a room with this one |
| `chat` row: rooms of an owner refused (`stale`, `rule 4`, …) | the owner has not signed the room for 72 hours, or its key is not the pinned one (a rotation, or a dishonest server) | for a key, compare `lever identity show` on that instance with `chat.instances` by another channel, and pin the new fingerprint only if its operator confirms it |
| `chat rooms` row: the server holds records newer than this state directory's | one of the two was restored or copied without the other | restore both from one backup, or [choose](/chat-server/#records-after-a-restore) |
| `chat server child` row: down, and `chat/chat.log` says the sandbox failed | the kernel has Landlock, so the child requires its sandbox | [the sandbox](/chat-server/#the-sandbox-of-the-chat-server-child) |
| `chat keys` row: the current key is listed in `retired.json` | a key rotation stopped midway | `lever stop`, `lever identity rotate` again, `lever start` |
| `operator record` row fails | `.lever-state/chat-operator-seen.json` is not a 0600 file of yours; until fixed, no message of another instance counts as an operator's | `chmod 600` it, or move it aside |
| "Older messages are hidden" on the page | the login joined later, or the messages rotated out or were dropped (a forgotten key, a bad signature: the `chat messages` row counts them) | nothing to fix |
| A message is marked unverified | its key belongs to an instance this one does not pin | pin that instance if you trust it. No agent reads such a message |
| doctor's `deliveries` row warns | a message was pasted, and the idle agent has shown no reaction for 3 minutes | `lever attach NAME`; if the text is in the input box, press Enter. Lever never pastes it again. A message that arrives during a turn is not checked, and a broker restart clears the row |

Starting the instance:

| Symptom | Likely cause | Do |
|---|---|---|
| "config: … unknown key … (line N)" | a misspelt or removed key | the error lists the keys it can be |
| "the state directory is inside the tree"; agent verbs answer 502 | `.lever-state`, beside `lever.yaml`, lies in `tree`, where the manager could rewrite the agent records, so no agent runs | keep `lever.yaml` outside the tree, then `lever start` |
| "the broker on 127.0.0.1:8444 belongs to another lever instance" | two instances use the same ports | [two instances on one host](#two-instances-on-one-host) |
| An error names a `manager.read_only` entry or a pinned directory | it is missing, or it or a parent was replaced by a link, perhaps by an agent | restore it as a real directory, or remove the entry; then `lever start` |
| `load-image` fails: "payload does not match any of the supported image formats … trying to reuse blob" | a damaged layer in the jail's podman store | [recover the store](#recovering-the-jails-podman-store) |
| "stage the pasta drop-in: containers in the jail still run with the old network setup" | the guest's network drop-in must change, and a running container keeps the old one | `lever stop`, then `lever start` |
| `start` exits `3`: "resume of the manager failed. lever did NOT delete the manager" | podman could not start its container | `lever start` again; then doctor's `manager agent` row. `lever start --fresh` gives the conversation up, after a backup. In a script test the code, not the text |
| `start --fresh` fails: "deleting manager … failed, so nothing was created" | podman could not confirm that the old container is gone; that container could redeem the new one's ticket | in the guest, as the jail user: `podman ps -a --filter name='^<project>--<manager>$'`, and `podman rm -f` what it lists; then `lever start --fresh` again |
| "came up, then died", "did not come up" or "is not running after the attach ended" | Claude or the container ended during or after the start | the error's exit code and hint; [a manager that died](#a-manager-that-died). If doctor's `claude background sessions` row warns, see [background sessions](#background-sessions-and-login) |
| warning: "the manager's claude never reported its session start" | Claude waits at a dialog before its session starts, cannot write `/tmp`, or runs with hooks disabled. Lever counted the manager up after a second look at its pane | `lever attach` shows what it waits at |
| `manager … still starting — …; 45s elapsed` | a start can take over a minute; the line repeats every 15 s or so | nothing, unless the same stage repeats for minutes |

A running instance:

| Symptom | Likely cause | Do |
|---|---|---|
| A worker reads `error` | its container exited, died or is gone | [read its log](#an-agent-that-did-not-start); `lever worker resume NAME` continues its conversation |
| The manager runs the old image; `manager image` row fails | a running manager keeps its image | `lever stop && lever start` |
| `agent lever version` row fails | the image's in-jail code is of another Jail ABI than the host `lever`. The image tag names only the architecture, so any `make lever-image` on the host replaces it | `make lever-image LEVER_IMAGE_FORCE=1`, then any image built `FROM` it, `lever apply`, `lever stop && lever start` |
| Every turn ends in an error | the model API refuses the credential, or the provider's limit is reached | [the credential](#health-is-the-instance-up); doctor's `manager agent` row; `lever attach` shows the error |
| No agent starts (`jail-rules-missing`); `jail network rules` row fails | the VM restarted without `lever start`, for example after a kernel crash, and the [firewall rules](/security-model/jail/) went with it | `lever start` |
| `guest DNS` row fails (open egress) | the guest's resolver is blocked. Model calls still work, through the broker; what agents fetch themselves times out | `lever apply`, which opens the resolver's current port; `sudo iptables -L LEVER_EGRESS -v -n` in the guest shows which rule drops the lookups |
| The manager reads `stalled` | it reported `working` and nothing was heard for 15 minutes: it is idle, or a turn is stuck | `lever attach` shows which; `lever stop`, then `lever start`, restarts it |
| The manager is stopped | `lever conversation new` stopped it and a later step failed. A stopped manager starts in a new Claude session | `lever start`, then `lever attach` and `/resume` to pick the old conversation |
| The attach view is frozen or has another terminal's size | a stale tmux client | [a frozen attach view](#a-frozen-attach-view) |
| The manager behaves oddly at each boot | suspect the tree, not the conversation: `--fresh` resets only the conversation | [security model §5.1](/security-model/config-trust/) |
| doctor says `skipped-modified` of a SKILL.md or CLAUDE.md you changed | your edit is not recorded as accepted | `lever init --adopt` |
| doctor says "modified since adoption" | something changed it afterwards, possibly an agent | look at the diff. Yours: `lever init --adopt`. Not yours: `lever init --force` restores lever's text |

## Health: is the instance up?

```sh
lever health            # a row for each check; exit 0 when all pass
lever health --json     # {"ok": true, "checks": [{"name", "ok", "detail", "fix"}]}
```

It runs seven of doctor's checks and changes nothing: the broker answers; the manager runs and its
last turn did not end in an error; its record has the configured image; the VM resolves a public
name (open egress only); the VM has the memory and CPUs `lever.yaml` says (Lima only); the memory
budget; and the model credential.

**A credential the model API refuses.** When a token or key expires or is revoked, every agent's
turn ends in an error that only its terminal shows. The broker sees the refusal, so the *model
credential* row fails from the first refused call, with the time since which no call has worked. Put
the new credential in its file: with `oauth_token_file` the next call uses it, with `api_key_file`
run `lever reload`. The broker keeps the refusal in memory, so after a restart the row passes until
the next refused call. A 403 counts only when its message is about the credential. With
notifications on, an operator's devices [are told](/remote-access/#notifications).

**From another machine,** the ssh verb [`health`](#spawning-over-ssh) prints the broker's own view
as one JSON line: the manager's phase, how many other agents run, are suspended or are otherwise,
the memory budget, and `model_refused`. It exits non-zero when the manager is not running or the
credential is refused. It names no agent, but its counts are of the whole instance.

## Changing config on a running instance

Edit `lever.yaml`, then:

```sh
lever reload
```

`reload` checks the config first, so a typo fails with the old broker still serving. Then it stops
the broker and its tools, runs `apply`, and starts a fresh broker. The manager keeps running with
its conversation, and the CA, keys and enrolments persist. If a later step fails, the broker is down
until you run `lever start`.

`lever apply` and `lever start` restart the broker only when a setting it uses, a template or the
`lever` binary changed. They do not see a change inside another file that `lever.yaml` names, such
as a tool's secret, nor one of `manager.image` alone: until the broker restarts, a worker with no
`image` of its own starts on the old one. `reload` covers both.

- **The manager's own settings** reach it at its [next
  start](#manager-settings-applied-at-the-next-start).
- **A worker's** image, model, limits and mounts are fixed when its record is created: only a
  recycle, or a purge and a start, changes them. Its grants follow the broker.
- **Reload does not remove a worker you deleted from the config.** Its container keeps running, and
  the tokens it holds work until `broker.grant_ttl` (24 hours by default). Cut it off with
  `lever revoke NAME`, then remove its record and container with
  `lever worker purge NAME --orphan --force`. `lever broker bump-epoch` ends every outstanding token
  at once.

## Manager settings applied at the next start

`lever start` and `lever apply` write the config into the manager's record before every start of a
manager that is not running. A running manager is never changed; `apply` warns that the change
waits. So this applies a change, on the same conversation, without `--fresh`:

```sh
lever stop && lever start
```

It holds for `manager.image`, `read_only`, `shared_folders`, `resources`, `model`,
`instructions_file`, `claude_settings`, `after_compact_note`,
`even_more_dangerously_skip_permissions`, `status_line` and `nested_virt`.

- **`manager.read_only`**: the listed tree directories are read-only in the manager, and while the
  list is set every worker `dir` and the parents of each entry are pinned in place. Keep code the
  host runs under an entry. Edit a protected directory in place: if you replace it (`rm -rf` and
  recreate, a rename deploy, a `git checkout` that removes it), the running manager may keep the
  mount on the old one until its next start. Each start checks the mounts and fails on a mismatch,
  and doctor's *manager read-only paths* row checks the running manager. Rules and limits:
  [`read_only`](/reference/config/#manager).
- **`nested_virt`** (Lima on an x86_64 Linux host): the manager container gets `/dev/kvm`. Workers do not,
  and spawned agents only from a template with its own `nested_virt`
  ([VMs in a template's agents](#vms-in-a-templates-agents)). `lever start` checks the host and sets up
  the guest's device; a VM created without `/dev/kvm` needs a recreate (`lever conversation backup`,
  `lever destroy`, `lever start`, `lever conversation restore`). Doctor's *nested virt* row checks the
  guest's device and the manager's, and fails while a running manager still holds one it should not.
  See [`nested_virt`](/reference/config/#top-level).

## Stopping without powering off

`lever stop --keep-vm` stops the broker and the remote proxy and suspends the agents, as `lever
stop` does, but leaves the VM running, so the next `lever start` skips the VM boot. Use it for a
short break.

The price is memory. With Lima, the memory the guest has used stays allocated to the VM process, up
to `memory`, and Lever does nothing to hand it back. With OrbStack the machine stays in OrbStack's
shared VM, which manages its own memory. A plain `lever stop` also powers off a VM that `--keep-vm`
left up.

Containment does not change: the VM keeps its egress firewall, and with the broker stopped the jail
reaches nothing of the host's.

It exits non-zero when it cannot vouch that the agents are suspended: the jail does not answer, or a
suspend did not take, and that container then goes on running until `lever stop`. Either way, `lever
stop` powers the VM off. A worker you removed from `lever.yaml` is not suspended: purge it first.

## The lifecycle lock

One lock per instance (`.lever-state/conversation.lock`) serialises the commands that change it:
`lever start`, `apply`, `reload`, `stop`, `destroy`, `acceptance`, `conversation new`, `restore` and
`backup`, the part of `lever attach` that detaches other terminals, and the chat page's buttons for
the manager. While one runs, another exits `6`, names the holder with its pid and start time, and
changes nothing.

- **`--wait 5m`** waits up to that long for the holder. Use it in scripts. Lever's own unattended
  callers wait too: a new conversation from the chat page 3 minutes, the daily reset 10, `lever
  attach` 2.
- **An attach holds no lock**, so a new conversation from the chat page can start while you are
  attached; it ends your attach, and `lever start` says so.
- **`lever worker` verbs and `lever msg send`** take no lifecycle lock: the broker serialises what
  they do to one worker.
- **The broker's heal of an expired manager certificate** takes the lock. `lever stop` does not wait
  for it: it stops the broker first.
- **`lever destroy --force`** destroys the jail even while another command holds the lock, after a
  warning that names it.
- With the state directory inside the tree there is no lock.

## Start a new conversation

A long conversation fills the manager's context. To start clean:

```sh
lever conversation new
```

It backs the conversation up, then starts the manager in a new Claude session, on the same record
and image, with the boot prompt (`manager.prompt_file` as it is now; with none, no task). The [chat
page](/remote-access/#the-buttons) has the same action.

- **A busy manager is left alone**: the command exits `5`. `--force` interrupts the turn. The
  activity is the manager's own report, so a manager that lies can hold a new conversation off until
  `--force`.
- **No backup, no new conversation.** If the backup fails, the manager resumes on its old
  conversation and nothing else changes.
- **After the backup** the old session cannot be continued by a resume. If a later step fails, the
  manager stays down and the error names the backup: run `lever start`, which starts a new session,
  and `lever conversation restore <id>` if you want the old one back.
- **To undo a new conversation**, run `lever conversation restore` with the id it printed.
- **Contacts**: the new session is recorded with the manager's current lever skill. When that cannot
  be read, contacts cannot post to the manager until it next starts fresh.
- It gives up after 20 minutes, and each run is one of the 10 backups Lever keeps.

**Keep the manager's continuity in files.** A new conversation drops what the manager held only in
its context. Have it keep a log, notes and open tasks in the tree, and have the boot prompt read
them. Messages sent while it is down [wait in its queue](#messages-to-an-agent-that-is-not-running).

### A new conversation every day

```yaml
manager:
  daily_reset: "06:30"     # 24-hour HH:MM, host local time; omit to turn it off
```

The broker runs `lever conversation new` at that time, never with `--force`, while the manager is
running. Apply a change with `lever apply`. The output goes to
`.lever-state/logs/conversation-new.log`.

- **Busy, locked or not running**: nothing changes, and the broker tries again every 10 minutes for
  2 hours from the set time, then gives up for the day. A failure is not retried that day.
- **Once a day at most.** The day is claimed in `.lever-state/daily-reset.json` before the run, so a
  restart or a clock set back does not repeat it.
- **Sleep and clock changes**: a host asleep at the time runs it when it wakes, if still within the
  2 hours. When the clocks jump over the time it runs at the first minute after; when the time
  happens twice, at the first.
- **A manager that waits for an answer is not busy**: the reset goes ahead over its question, and
  ends a terminal attached to it.
- **Backups**: with no other new conversation, the 10 kept go back 10 days.

Doctor's *daily reset* row shows the time, the next run and the last result, and warns after a
failure, a day given up, or a run whose end was not recorded. The manager can hold a day's reset
off, by reporting that it is busy, by stopping itself or by making its backup fail; it cannot start
a reset, move it or turn it off. With the state directory inside the tree there is none.

### A manager suspended from the page

The chat page's **Suspend** stops the manager's container and keeps its conversation; the broker,
the workers and the page go on. Messages for it wait, and the daily reset leaves it alone. **Start**
on the page, or `lever start` on the host, brings it back. The page's manager buttons refuse when
`lever.yaml` changed since the last apply, and log to `.lever-state/logs/conversation-new.log`.

## The manager's conversation across `--fresh`

`lever start --fresh` is for a clean home, or to evict a session you no longer trust. It deletes the
manager's record, its container and its home in the jail, where Claude Code keeps the conversation,
its settings, memory and skills. A config change does not need it.

| Command | What happens to the conversation |
|---|---|
| `lever start --fresh` | backed up to `.lever-state/conversations/<id>/`, then a new one starts. If the backup fails, nothing is deleted and the manager resumes |
| `lever start --fresh --no-backup` | discarded |
| `lever start --fresh --keep-conversation` | backed up, then put into the new home and continued. The new manager's boot turn is cut short. If the restore fails the backup stays: `lever conversation restore <id>` |
| `lever conversation list` | shows the backups, newest first; the last 10 are kept |
| `lever conversation backup` | takes one now; the jail must be up |
| `lever conversation restore [<id>]` | puts one back (the newest by default), after a backup of the one it replaces |

- **Never use `--keep-conversation` after a compromise or a prompt injection**: it brings the
  session back.
- **Recreating the VM** loses the homes too: `lever conversation backup`, `lever destroy`, `lever
  start`, `lever conversation restore`.
- **Only the transcripts are carried over.** `~/.claude.json` (onboarding state, MCP configuration,
  the model token) stays the new record's own. The transcripts a restore replaces stay in the home
  as `~/.claude/projects.lever-replaced-<stamp>`.
- **Contacts**: a restored conversation keeps the lever skill it started with, so contacts can post
  to the manager only while that skill is the one on disk.
- **A backup holds every secret the agent saw.** It is kept on the host, outside the tree, 0700 and
  0600, and never printed; with the state directory inside the tree there are no backups. Lever
  follows no link in the agent's home, keeps only regular files and directories, and refuses a file
  over 1 GiB or a conversation over 4 GiB.

## Claude Code settings and the after-compaction note

`claude_settings` and `after_compact_note`, under `manager:`, a worker or a template, configure the
agent's Claude Code:

```yaml
manager:
  claude_settings:
    auto_compact_window: 400000
  after_compact_note: Re-read NOTES.md and the open cards before you go on.
```

Apply a change with `lever reload`; each agent takes it at its next start. That is `lever stop &&
lever start` for the manager, and `lever worker suspend NAME` then `lever worker resume NAME` for a
worker, which keeps its conversation. Doctor's *claude settings* row compares each running agent
with the config.

- **Hooks.** A worker and a template's agent run only Lever's own Claude Code hooks: those in
  `~/.claude/settings.json`, the project's `.claude/` or a plugin do not run, and Claude Code then
  also refuses `/goal`. Set `claude_settings: {own_hooks: true}` where an agent needs its own. The
  manager runs its own hooks unless you set `own_hooks: false`.
- **The note** reaches the agent after each compaction, marked
  `[after compaction: note from this instance's lever.yaml]`.
- **They are an aid, not a boundary.** At each container start `lever-agent` writes them into Claude
  Code's managed-settings file, `/etc/claude-code/managed-settings.json`. That file is in the
  agent's own container and the agent can change it during a session.
- **A failed delivery never stops the agent.** It starts without them, its own hooks run whatever
  `own_hooks` says, and the container's log has `claude settings not delivered` (or `agent-view
  switch not written`). The usual cause is a custom image in which the `lever` user cannot write
  `/etc/claude-code`.

### The status line

Every agent's Claude Code shows one line under its prompt:

```text
opus-5.5 · agent/chat-hub · ctx 42% · 5h 18% · 7d 63%
```

It gives the model (a 1M-context model keeps its `[1m]`), the git branch of the working directory,
the share of the context window used, and how much of the subscription's 5-hour and 7-day limits is
used. A value that is not known is left out. With `broker.api_key_file` the API sends no limits, so
the last two are absent. They are the account's figures, as of the agent's own last call.

Every value comes from files the agent can change, so the line is the agent's word; the host never
reads it. Set `status_line: false` at the top of `lever.yaml` to turn it off; an agent's own
`statusLine` applies then.

### Protection against an agent's own commands

Claude Code runs every Bash tool command, hook and stdio MCP server in an agent through
`/usr/local/libexec/lever-toolshell`, which keeps 256 of the container's process limit free for
Claude and makes the command a likelier target of the OOM killer. So a fork loop or a runaway build
fails with "Resource temporarily unavailable", or is killed, instead of taking Claude, tmux and the
container down. A long-running stdio MCP server inherits both, and near the limit it can die while
Claude goes on; `/mcp` reconnects it. It guards against accidents, not against the agent. An image
without that file has no such protection.

## Background sessions and /login

**Do not use `/login` or background mode in an agent's tmux.**

- **`/login` does nothing useful, and leaks.** Lever points Claude at the broker, which takes
  precedence over a stored login. `/login` only writes `~/.claude/.credentials.json` into the jail,
  where agents can read it. If someone ran it, delete that file.
- **A background session stops the next start.** A session moved into the background (`/background`,
  `/bg`, the left-arrow key) leaves records that name the container it ran in. At the next start
  `claude --continue` refuses ("Your most recent conversation moved to a background session …") and
  exits, and `lever start` reports `came up, then died`. Lever turns background agents and the agent
  view off in every agent at each start. The agent can change that during a session, and that the
  switch also covers the left-arrow key was read from Claude Code, not tested in a running
  container.
- **Check.** Doctor's *claude settings* row shows `agent view: off`, or warns with `agent view: not
  set`. Its *claude background sessions* row counts the records that will block the next start.
- **Recover.** In the agent's home (`/home/lever` in its container,
  `~/.lever/agents/<project>/<name>/home` in the VM) move aside the `~/.claude/sessions/*.json`
  files that hold `"kind":"bg"` or a `"parkedJobId"`, and `~/.claude/jobs/` and `~/.claude/daemon*`.
  The transcript stays. Then `lever stop && lever start`, or `lever worker resume NAME`.

Never run `claude` yourself in an agent's container: use `lever attach`.

## A frozen attach view

The view can freeze, or keep an old terminal's size, while the agent works normally. The usual cause
is a stale tmux client: an earlier attach whose terminal went away.

1. Press `Ctrl-L`: Claude Code redraws its screen.
2. If it stays frozen, detach with `Ctrl-b d` and run `lever attach --detach-others`, or run that in
   another terminal. It detaches every other terminal first, the chat page's [web
   terminals](/remote-access/#the-terminal) included, and prints how many. A plain `lever attach`
   leaves them attached, so two people can watch.
3. If a stray key opened Claude Code's background-agent view, `Esc` leaves it.

To see whether an agent works without attaching, use `lever doctor` or `lever worker list`.

## Adding a worker to a running instance

1. Create its directory in the tree: `mkdir -p workspace/workers/newworker`. Lever refuses to start
   a worker whose directory is missing.
2. Declare it, with `obtain:` grants if it needs [brokered tools](/capabilities/):

   ```yaml
   workers:
     - name: newworker
       dir: workers/newworker
   ```

3. `lever init` writes the worker's `lever-agent` skill into the directory.
4. `lever reload`.
5. `lever doctor`, then start it: `lever-manager agent start newworker --task "…"` from the manager,
   or `lever worker start newworker --task-file F` on the host.

While `manager.read_only`, a shared folder or a cache is configured, restart the manager too (`lever
stop && lever start`): it pins every worker directory, and the broker holds back every worker until
it does.

How many agents run at once is bounded by `broker.max_running_workers`, each template's
`max_running` and the memory budget. Suspend idle ones.

## Worker slots the manager recycles

A worker's task is fixed when its record is created. For fixed slots that take one piece of work
after another, let the manager discard the record and start fresh:

```yaml
workers:
  - name: deal-1
    dir: workers/deal-1
    recyclable: true
```

Then `lever init` (the manager's skill gains the directions) and `lever reload`. The manager can now
run `lever-manager agent stop deal-1` and `lever-manager agent recycle deal-1 --task "…"`.

- **Lost**: the worker's conversation, for good. **Kept**: its `dir`, so the next piece of work sees
  the files of the last one unless the task clears them.
- **Refused, with nothing deleted**: a worker without `recyclable: true`, one that is running or
  starting, one that another verb holds, a revoked one, and a second recycle within a minute.
- **With contact logins**, the changed skill stops contacts from posting to the manager until it
  starts fresh: plan a `lever start --fresh` (not `--keep-conversation`, which keeps the old skill).
- Each recycle and refusal is a line in `broker.log`; the task is logged by its size and first 60
  bytes.

Leave `recyclable` off where the conversation is worth keeping. You can always recycle a worker
yourself: `lever worker stop NAME`, then `lever worker recycle NAME`. Doctor's *worker recycle* row
lists the recyclable ones.

## A closed worker

`egress: closed` seals one worker beside open agents in the same instance:

```yaml
workers:
  - name: reader
    dir: workers/reader
    egress: closed
```

- **It reaches** the broker and nothing else: the model, its broker tools and its messages. The chat
  page, the terminal and shared folders work. A tool that fetches from the internet is a way out, so
  grant only tools you want it to reach out through.
- **It loses** the internet, DNS, the LAN, guest services, `manager.allow_ports`, and the model
  API's own web search, web fetch and remote MCP servers. Its container has no Linux capability. A
  dial elsewhere fails at once.
- **Closing a worker that exists**: add the key and run `lever apply`. A running worker with
  `autostart` is started again closed, on its conversation. Any other stays as it is until its next
  start; `lever worker resume NAME` on a running one does it now.
- **Opening it again**: dropping the key is not enough. Stop it and recycle it, which ends its
  conversation.
- **Check** with `lever worker list` and doctor's *worker egress* row. `unproven` means the worker
  is to be closed but its container was not proven to be: resume it.

## Driving workers from a host program

A program on the host can drive workers without the manager. Everything goes through the broker's
operator socket, which only the host user can reach:

```sh
lever worker start fwK --json || exit $?    # 75: busy, try again later; 10: fix the cause
lever msg send "job 42 ready at jobs/42" --to fwK
```

Branch on the [exit code](/reference/cli/#lever-worker-exit-codes) or on `--json`'s `reason`, never
on the text.

| Verb | Use |
|---|---|
| `lever worker list --json` | phase, activity, container, and `idle_at_prompt` (`null` when unknown) |
| `lever worker start NAME [--task-file F]` | bring it up, whatever its state, and wait until it is live. A new record takes the task in `F`, else the config's `task_file` |
| `lever worker resume NAME` | bring back one that has a record, after `lever stop` and `lever start` for example, which resume only the manager |
| `lever msg send "…" --to NAME` | its next piece of work; the worker verifies it as an `operator-note` |
| `lever worker watch NAME [--json]` | its events from now on, so start it before the work. An event is the worker's own report: a trigger to check its work, never the result |
| `lever worker new-session NAME [--task-file F]` | keep the record and workspace, drop the conversation, with no backup. A message cannot do this: Lever never turns one into `/clear` |
| `lever worker recycle NAME [--task-file F]` | discard the record of a stopped or suspended worker and start fresh |
| `lever worker suspend NAME`, `stop NAME` | take it down; only a suspend keeps the conversation |

**Messages and turns.** A worker reads a message as its next turn. Lever pastes messages one at a
time; in the middle of a turn they wait in Claude Code's input, so two sent during one turn arrive
as one turn, each with its own marker and ref. Space them out if each should be its own turn. A
delivery whose outcome is unknown is never retried, so nothing is pasted twice. A failed one adds
`DELIVERY_FAILED` to the worker's events.

**At every bring-up.** With `autostart: true` on a worker, `lever start` and `lever apply` bring it
up after the manager, one you stopped with `lever worker stop` included. One that fails is a
warning.

### Named worker sessions

A long-lived worker can keep one Claude session per conversation and move between them, each with
its whole history:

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

- **A switch** suspends the worker, saves its session to the host, and puts the other one alone in
  its home. A new name starts a new session, with `--task-file`, else the worker's `task_file`, else
  no task. It takes 10 to 30 seconds. Names are 1 to 64 lower-case letters, digits, `.`, `_` and
  `-`. The first switch saves the existing conversation as `default`.
- **What it separates.** Only the active session is in the worker's home; the others are in
  `.lever-state/worker-sessions/`, out of its reach, so text in one conversation cannot edit
  another's record. The workspace, settings, `CLAUDE.md`, `~/.claude.json` and message queue are
  shared by all sessions. A program that serves untrusted readers should switch before it sends, and
  give the worker nothing worth taking. `/rewind` checkpoints do not survive a switch.
- **Queued messages.** While messages wait for the worker, a switch is refused (`messages-queued`):
  they were meant for the session it is on. `--with-queued` hands them to the new one. A message
  sent while the switch runs reaches the new session. A stopped worker's messages do not refuse a
  switch.
- **A failure leaves the worker suspended** on its old session. Send nothing until a switch
  succeeds; `lever worker resume NAME` continues the old one. A switch that failed while it
  installed the session is finished by running it again; what the home holds is then saved as
  `recovered-<time>`. After a purge or recycle the worker's new conversation is saved as
  `recycled-<time>`.
- **A stopped worker** can switch only to a new session: resume it first.
- **Export** writes the newest save, so for the active session its state at the last switch away. It
  refuses a terminal, and a session of more than 1000 transcripts.

The limits, per worker, with their defaults:

```yaml
workers:
  - name: regs
    dir: workers/regs
    sessions:
      max_sessions: 500   # a new session past this is refused
      max_size: 256MiB    # leaving a larger session (compressed) is refused; the worker stays on it
      max_total: 20GiB    # all its stored sessions, two saves of each at most
      expiry: 720h        # one not saved for this long is deleted at the next switch
```

Delete a session with `lever worker session delete NAME SESSION`. Doctor's *worker sessions* row
shows each worker's session, count and disk use, and warns near `max_total`.

**Without the CLI**, the operator socket (`.lever-state/operator.sock`, 0600) takes the same verbs
as POSTs with a JSON body: `/operator/worker/session/switch` (`worker`, `session`, `task`,
`with_queued`), `delete` and `export` (`worker`, `session`; with `"archive": true` the stored gzip
tar), and `list` (`worker`). A refusal has its reason in `X-Lever-Reason`.

## Messages to an agent that is not running

A message to an agent that is suspended, stopped or otherwise not running is queued, whether it
comes from `lever msg send` or from an agent. The answer says `Queued for NAME, not delivered`, the
phase and how many wait. An agent with no record is refused: start it first.

- **Delivery.** The messages go out in order at the agent's next start or resume, within 30 seconds
  of it running. Each carries a line such as `[lever: sent at TIME, queued while you were
  suspended]`. A live send made just before the queue drains can arrive first.
- **`--wake`** also resumes the recipient now, when the sender may resume it and the running caps
  and memory budget allow it. Otherwise the message stays queued and the answer says why. Nothing
  wakes the manager but `lever start` or the chat page.
- **Limits**: 20 messages, 256 KiB and 7 days
  ([`broker.messaging.queue`](/reference/config/#broker)), counted apart for your notes, the
  manager's messages and every other agent's, so agents cannot fill the queue against you. One agent
  may hold at most half of the agents' share. A full queue refuses the new message (`queue-full`).
- **Dropped, never delivered**: a message that expired; one whose sender may no longer reach the
  recipient (revoked, removed, recycled, out of the shared room); one whose recipient was destroyed,
  purged or recycled since; one whose send was interrupted, which may have arrived; and one the
  running agent could not take in 12 tries. The sending agent is told when it is running; the audit
  log always has it.
- **See the queue** with `lever msg list [--to NAME]`. `lever worker list` and `lever agent list
  --json` give the counts.
- **No queue**: with the state directory inside the tree, such a send is refused.

Messages between agents are posts in a [room](/remote-access/#rooms-and-mentions) they share. While
chat is off, they are refused with "chat is unavailable", the manager's to its workers included;
`lever msg send` still works. A message addressed to others in a room reaches only them. The next
message Lever delivers there says how many an agent missed: `[lever: you were not sent 3 earlier
messages in this room; chat_history shows what was said]`, counted over the newest 50.

#### A question in the agent's terminal

Claude Code can wait for an answer in its terminal: a question at its start, one Claude asks, or a
menu somebody left open. A message pasted there would answer it, so Lever looks at the screen before
each delivery and, over a question, types nothing. The messages wait, with the phase
`running-question`, and go out within 30 seconds of the answer.

- **See it**: doctor's *agent questions* row, *waiting for an answer* on the chat page, and, with
  them on, a [notification](/remote-access/#notifications).
- **Answer it** in the terminal: `lever attach [NAME]` or the chat page's terminal.
- A contact's post, and a message from another instance's agent, do not wait: they are not
  delivered, and their state says so.
- Lever recognises a question by its look: no message box, and a `❯` mark on one line of a list. One
  that Claude Code draws in another way is not recognised. A menu opened by hand, such as `/model`,
  is found only at the next message.

## Spawned agents

A worker is a fixed slot. For work that comes and goes (a session per ticket, a reviewer per pull
request) declare a **template** and spawn agents from it:

```yaml
templates:
  - name: session
    prefix: s                 # agents are named s-<6 characters>
    dir_root: sessions        # each gets <tree>/sessions/<name>
    resources: {memory: 4GiB, cpu: "2"}
    max_instances: 8          # at most 8 exist at once
    max_running: 2            # at most 2 run at once
    obtain: [{tool: github, op: push}]
    on_destroy: {workspace: archive}
    # Optional:
    spawners: [operator, manager]   # let the manager spawn too
    idle_suspend: 2h          # suspend one that waits at its prompt for 2 hours
    max_runtime: 30m          # past 30 minutes from its spawn, act as on_deadline says
    on_deadline: destroy      # stop (the default) or destroy
    messaging: none           # it messages no one, and no agent messages it
    egress: closed            # it reaches the broker and nothing else
    input_root: ~/inputs      # a spawn may name a directory here as its input
```

Every key is in the [config reference](/reference/config/#templates). After `lever reload`:

```console
$ lever agent spawn session --task-file brief.md --label "PR 412"
agent s-k3f7qa spawned from template session with 4GiB of memory; it is running.
$ lever msg send "also check the tests" --to s-k3f7qa
$ lever worker suspend s-k3f7qa        # and resume, stop, new-session, watch
$ lever agent list
$ lever agent destroy s-k3f7qa --stop --force
```

**A spawn** draws a name that was never used, creates the workspace with its `lever-agent` skill,
grants the template's capabilities and starts the agent on your task.

**A destroy** backs up the conversation, revokes the name for good, archives (or removes, or keeps)
the workspace, and deletes the container and home. The archive and the backup are in
`.lever-state/agent-archives/<name>/`.

**Restarts.** `lever stop` suspends running agents and `lever start` leaves them suspended: resume
the ones you need. A spawn or destroy that the broker's own stop interrupted is settled when it
starts again; until then no verb drives that agent.

**Changing a template.** After `lever reload`, running agents have the new grants. `egress: closed`
reaches an existing agent at its next resume. A new image reaches one only through [`lever agent
update`](#moving-a-long-lived-agent-to-a-new-image). Model, sizes and mounts are fixed at the spawn.
An agent whose template you removed can only be destroyed; doctor's *spawned agents* row names it.

**Memory.** With `memory_sizes: [4GiB, 8GiB, 14GiB]` a spawn picks its size (`--memory`), for good.
Every spawn, start and resume must fit the memory budget (`broker.memory_budget`, by default the
VM's `memory` less the manager's and 1GiB) together with the agents that run, or it is refused with
`memory-busy`. Suspend an agent to free its share; `lever agent list` shows the budget.

**Tokens.** A template's `max_budget` is the most tokens one agent may use, and `--budget` on a
spawn sets a smaller one. Past it the agent's model calls are refused (`budget-spent`); a call under
way finishes.

**From the manager.** With `manager` in `spawners`, the manager spawns with `lever-manager agent
spawn`, and drives, messages and destroys only the agents it spawned. Such a template may obtain
only what the manager obtains itself, and may delegate nothing. In a `delegate` grant, `to:
template:<name>` covers each active agent of that template; the manager's grant covers only those it
spawned, and a spawned agent's only those of its own spawner.

**Messaging.** Two agents may message each other only when they share a
[room](/reference/config/#rooms). The manager shares one with each worker and with each agent it
spawned. An agent that you or an ssh key spawned has none. Spawned agents reach each other only
through a room their template names, which holds every agent of the template, whoever spawned it.
With `messaging: none` an agent is in no room: only your own `lever msg send` reaches it, the
manager cannot read its inbox, and the web page cannot chat with it.

**A closed template.** As for [a closed worker](#a-closed-worker), beside open agents. Lever checks
the firewall rules before the image starts and again after, and the agent does not start when that
fails. One spawned closed stays closed when you drop the key: destroy it and spawn another. `lever
agent list` shows each agent's egress; resume one that reads `unproven`.

**A time limit.** Past `max_runtime` from the spawn, the broker refuses to start, resume or wake the
agent (`past-deadline`), and within a minute stops or destroys it. A destroy that fails is tried
again 10 minutes later. A restore is a new spawn with a new deadline.

**Idle agents and backups.** An agent that waits at its prompt longer than `idle_suspend` is
suspended. Once a day, the conversation of each agent that ran is backed up to
`.lever-state/agent-conversations/<name>/` (the newest 10 are kept).

**In the web page,** operators see, chat with, wake and open a terminal into each active spawned
agent (no web terminal on OrbStack: use `lever attach NAME`). Each has [a stable
link](/remote-access/#spawned-agents-and-stable-links). A contact sees one only in a room an
operator put it in.

**Not covered:** doctor's per-agent network row skips spawned agents.

### Restoring and clearing out destroyed agents

- `lever agent archives` lists what destroyed agents left, and whether each can be restored.
- `lever agent restore s-k3f7qa --memory 16GiB` spawns a new agent, with a new name, on the old
  files. Its task tells it to read the old transcripts in `.lever/conversation/s-k3f7qa/`; with
  `--continue`, in the same template only, it goes on with the old conversation instead. This is
  also how to give a session more memory. It gets only its template's grants. Links that leave the
  workspace are skipped and counted. The transcripts are then in the tree, where the manager can
  read them.
- `lever agent gc --older 30d --force` deletes the archives, conversation backups and stored worker
  sessions of agents destroyed that long ago and keeps only their names (`--dry-run` lists them).
  `lever agent archive-delete NAME --force` deletes one. A workspace left by `on_destroy: keep` is
  not touched.

**An agent refused with "its filesystem's id changed".** Lever ties an agent to the directory its
spawn created, so that one the manager swaps in is refused. A restored filesystem snapshot, and on
some filesystems a new mount, changes the id although the directory is the same. Check that it is a
real directory whose birth time (`stat -c %w`) matches the agent's creation in `lever agent list`,
then run `lever agent rebind NAME --force`. A link or a directory with another inode is still
refused.

### Giving an agent an input

A template with `input_root` takes an input: a directory put directly under it before the spawn,
such as a checkout to review.

```console
$ ls ~/inputs
pr-412
$ lever agent spawn reviewer --task-file brief.md --input pr-412
```

- **The agent gets a snapshot**, read-only, at `/workspace/input`. Later changes to your directory
  do not reach it. Say in the task that it is there.
- **Refused with `bad-input`, before anything is created:** a name that is not one plain directory
  name (letters, digits, `.`, `_`, `-`; at most 128); a directory that is missing or a link; more
  than 2 GiB, 100,000 entries or 64 levels; a device, FIFO or socket; a symbolic link that is
  absolute or may lead out. A retry will not help. Too little disk (1 GiB must stay free) or an I/O
  error is a `runtime-error` instead.
- **Modes:** the copy is its owner's only, and nothing in it is open to more than its source was.
- **Yours stays yours.** The broker only reads `input_root`; delete your directory when you no
  longer need it. The copy goes with the workspace at a destroy, and a restored agent has `input/`
  as ordinary files it can change.
- **Who can name what.** Anyone who may spawn from the template may name any directory under its
  `input_root`, so give ssh callers that must not read each other's inputs a template and an
  `input_root` each. The manager and the chat page cannot name one. The copy lies in the tree, where
  the manager can read it.
- **Do not trust the content.** A checkout's `CLAUDE.md` is its author's text. Pair an untrusted
  input with `egress: closed` and few grants.

### Sharing a cache between jobs

A template's `cache` gives each of its agents and runs a directory of the tree read-only, such as a
module cache:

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

**Only trusted code on the host may fill a cache**: a job of your own. Never make it the output of a
run, and never fill it from a workspace an agent writes. A write in the container fails (`Read-only
file system`), so check that the tool can use a cache it cannot write, and point it there from the
image or the command.

Add one in this order, so that the manager can never write what you fill it with:

1. Create the directory in the tree as a real, empty one, outside every worker `dir` and `dir_root`,
   and add the entry.
2. `lever apply`. The broker now holds back the template's spawns until the manager has the cache
   read-only.
3. `lever stop && lever start`.
4. `lever doctor`: the *manager read-only paths* row must pass.
5. Empty the directory and fill it from the host. Do this for an existing directory too: the manager
   could have written what it held before.

- **Updating**: change the contents, never the directory itself: a mount stays on the one it started
  with. Write each file under a temporary name and rename it in. Copy files, never hard-link them:
  Lever looks for hard links out of a cache only when it creates the manager, in a walk that is slow
  on a large cache.
- **Changing or dropping one** reaches new agents and runs only. An agent that still holds a dropped
  cache keeps it until it stops, and is then refused a resume.
- **Refused**: a cache outside the tree, missing, reached through a link, or overlapping a
  workspace, a shared folder, `manager.read_only`, Lever's own directories or another template's
  different cache ([reference](/reference/config/#templates)).

### Spawning over ssh

Give a program on another machine its own ssh key, with a forced command in the host user's
`~/.ssh/authorized_keys`. Whatever the caller asks for, the key runs `lever agent remote-verb`:

```text
restrict,command="/usr/local/bin/lever agent remote-verb --config /srv/lever/lever.yaml --templates session --as scheduler" ssh-ed25519 AAAA... scheduler
```

- `restrict` turns off the terminal, forwarding and `~/.ssh/rc`.
- `--templates` lists the templates this key may use.
- `--as` names the caller (at most 32 lower-case letters, digits and dashes); its agents are
  recorded as created by `ssh:scheduler`. Give each key its own name.
- `--config` is needed because a forced command starts in the home directory.

```console
$ ssh lever-host spawn session --memory 8GiB PR 412: fix the flaky test < brief.md
{"name":"s-k3f7qa","template":"session","label":"PR 412: fix the flaky test","memory":"8GiB","ok":true,"phase":"running","exit":0}
$ ssh lever-host list < /dev/null
$ ssh lever-host fetch s-k3f7qa < /dev/null > results.tar
$ ssh lever-host destroy s-k3f7qa --stop < /dev/null
$ ssh lever-host restore s-k3f7qa --memory 16GiB < /dev/null
```

| Command | What it does |
|---|---|
| `spawn TEMPLATE [--memory SIZE] [--budget TOKENS] [--obtain LIST] [--input NAME] [LABEL...]` | spawns; the brief on stdin (at most 96 KiB, within 60 seconds) is the task. Options only in this order, before the label |
| `list [--json]` | the key's templates, its live agents and the memory budget |
| `suspend NAME`, `resume NAME`, `update NAME`, `destroy NAME [--stop]` | as the `lever` verbs. A destroy always backs up the conversation |
| `tail NAME [--lines N]` | the last rows of a running agent's screen as plain text: 40 by default, at most 200 and 32 KiB |
| `fetch NAME` | a tar of the agent's `results/` directory, live or from its archive |
| `archives [--json]`, `restore NAME [--memory SIZE] [LABEL...]`, `archive-delete NAME` | the archives of the agents this key spawned |
| `usage [--since 7d]` | the token usage of the agents this key spawned |
| `health` | the broker's view of the instance ([health](#health-is-the-instance-up)) |
| `attach NAME [--detach-others]` | a terminal, with `--allow-attach` only (below) |

**Answers.** Each answer but a tar's or a tail's text is one JSON line with `ok`; a refusal has
`reason`, `error` and `exit`, and the process exits with the same code. The error is a fixed
sentence per reason; the broker's own text stays in its audit log. A command line may be at most
1024 bytes, is split on spaces only, and is refused when it holds a tab, a newline or a control
character. Nothing the caller sends reaches a shell.

**`list`** gives each agent's phase, memory, egress, `deadline`, `input` and `waiting_since`, the
time it began to wait at its prompt: the agent's own report, so a hint that it has finished. With
`--json`, `report: true` says that `results/report.json` exists.

**`--obtain web.search,github.read`** grants the agent only these of its template's `obtain`; `none`
grants none; without it, all. Another entry is refused (`bad-obtain`). The choice survives a broker
restart and a restore. It does not change the template's `delegate` grants, nor the agent's model
access.

**`fetch`** sends regular files and directories only, never a link: at most 64 MiB, 10,000 entries
and 16 levels (`results-too-large`). Without `results/` the answer is `no-results`. A stream cut
short (past 5 minutes, or a file the agent changed meanwhile) makes the command exit non-zero.

**What the key may do.** It acts on only the agents and archives it spawned, from templates still in
`--templates`. It may spawn 4 times a minute and 200 times a day (a `lever reload` resets the
count), fetch 10 and tail 30 times a minute, and run 4 commands at once, of 10 minutes each. `list`
and `health` also show it how loaded the whole instance is. The broker's audit log names the key for
what it did. To revoke a key, remove its line from `authorized_keys`; its agents stay until you
destroy them.

**A terminal for a person.** Add `pty` beside `restrict`, and `--allow-attach`; never give it to a
program's key:

```text
restrict,pty,command="/usr/local/bin/lever agent remote-verb --config /srv/lever/lever.yaml --templates session --as me --allow-attach" ssh-ed25519 AAAA... me
```

```sh
ssh -t lever-host attach s-k3f7qa                  # or: attach s-k3f7qa --detach-others
```

It joins the session `lever attach` joins; detach with `Ctrl-b d`. It never resumes an agent
(`not-running`) and refuses a command run. Whoever attaches has full control of the agent, and the
agent can draw a false prompt there: never type a secret into it.

### Command runs

A template of `kind: command` runs its `command` once, with no Claude, and Lever records how it
ended. Use it for a gate, such as a project's tests before a merge, that must not take an agent's
word:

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

- **What runs**: the command, in `/workspace` as uid 1000, with the image's entrypoint cleared, no
  capability, no credential and no broker identity. The input is read-only at `/workspace/input`,
  and required when the template has an `input_root`. A spawn takes no task and no `--obtain`.
- **Egress**: no network at all unless the template says `egress: open`, which gives it the
  instance's egress. Unlike an agent template's, an unset `egress` does not follow the instance.
- **Once, never twice.** A broker restart changes nothing. A VM restart, or `lever start` after a
  crash, ends the run as `unknown`, never as passed. Suspend, resume, messages, the terminal and a
  restore are refused (`command-run`), and the manager cannot spawn one.
- **Lifetime.** A finished run frees its `max_running` slot and memory, but counts against
  `max_instances`, and can be fetched, until you destroy it. At the deadline podman kills it, even
  with the broker down. A destroy or `lever stop` sends SIGTERM, then SIGKILL 10 seconds later.
  Processes it leaves behind end with the container.

**The result is Lever's**, read from podman after the end; nothing the command writes counts.
`result` is `passed` (exit 0), `failed` or `unknown`. `ended_by` is one of:

| `ended_by` | Meaning |
|---|---|
| `exit` | its own exit status, in `exit_code` |
| `signal` | status 129 to 192, 128 plus a signal; a command can also exit with such a status itself |
| `oom` | killed for memory; `limit_bytes` is the limit it reached |
| `deadline` | past `max_runtime` |
| `stopped` | destroyed, or `lever stop`, while it ran |
| `lost` | `unknown`: the VM restarted, the container vanished, or the end was not recorded within 30 seconds |

It proves only that the configured command exited 0. Code in the checkout that the command runs
decides that status, so pass a reviewed checkout, or a command that does not trust it.

**The output** is stdout and stderr, merged, kept where the command cannot rewrite it. Lever keeps
the first and the last 1 MiB and marks the cut. While the run goes on a fetch has the first 1 MiB so
far. It is sent even when `results/` is past the fetch limits; `lever-run/results-not-sent` then says
why. A run with no output to send, such as one not started yet, has `lever-run/output-not-kept`.
After a destroy the output is in the run's archive directory whatever `on_destroy` says. Treat it as
untrusted text.

### Moving a long-lived agent to a new image

A spawned agent keeps the image it was spawned on. To move one to the image its template names now:

```sh
lever worker suspend NAME         # a running agent is refused
lever start                       # loads the template's image into the VM, if it is not there yet
lever agent update NAME           # or, over ssh: update NAME
lever worker resume NAME
```

It keeps its name, home, workspace and conversation. `update` refuses an agent that is not suspended
(`not-suspended`), one whose template is gone, and an image the VM does not hold
(`image-not-loaded`). A worker moves with `lever worker stop NAME`, then `lever worker recycle
NAME`, which ends its conversation.

**When the Jail ABI changed**, the next resume or wake moves a worker or a spawned agent itself, on
its conversation. When the configured image is also of another ABI, or is not loaded, the agent is
not started (`image-outdated`), its messages stay queued, and the answer says what to rebuild.
Doctor's *agent images* row names every agent on such an image, and the spawned agents that are not
on their template's image.

### Building a template's image from a recipe

A template can name a recipe instead of a prebuilt image; the VM builds it, with no Docker:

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

`lever start` and `lever apply` build what is missing on the manager's image, in the step
`build-image`. To convert an `image_tar` template, change its Containerfile's first line to these
two and replace `image` and `image_tar` with `image_build`.

- **A new image is built** when the recipe's files, its arguments, the base image or Lever's version
  change. New agents run it; [move](#moving-a-long-lived-agent-to-a-new-image) the long-lived ones.
  A base image from the host's Docker that was rebuilt under the same name is not seen as a change;
  one from an `image_tar` is.
- **Egress must be open** for a build that downloads. Its `RUN` steps reach what the VM reaches,
  with no credential and no broker: a recipe is as trusted as `lever.yaml`.
- **The context** holds regular files and directories only, beside the tree and never above it. A
  file changed between the config load and the build ends the build: run `lever start` again.
- **A failed build** fails `lever start` with the template's name. The output is in
  `.lever-state/image-builds/<template>.log`; doctor shows each image as built, not built yet or
  failed.
- **Old images** that no agent uses are removed after a build, for templates still in the config.

## Shared folders

`shared_folders` gives a set of agents one directory at `/shared/<name>`: writers read-write,
readers read-only, nobody else ([reference](/reference/config/#shared_folders)). Before you add a
writer, read [security model §4.5](/security-model/worker-isolation/#45-opt-in-shared-folders): what
it publishes, the readers and the manager may run.

To add one:

1. Create it in the tree as a real directory, outside every worker `dir`.
2. Add the entry and run `lever apply`.
3. `lever stop && lever start`: the manager mounts every folder, and the broker starts no worker
   until it has them.
4. Recreate each worker that gets it: `lever worker stop NAME`, then `lever worker recycle NAME`.
   That ends its conversation.
5. `lever doctor`: the *shared folders* row names any agent that still needs recreating.
6. Say in each agent's `instructions_file` or task what the folder holds and whether it may write
   it: Lever's skills do not.

**To change or remove one**, do the same. Until a worker is recreated, the broker refuses to resume
it with access the config withdrew. Keep a removed folder on the host until every worker that
mounted it is recreated.

**To update the contents**, change files in place; readers see them at once. Never replace the
folder itself: running agents stay on the old one. Write under a temporary name and rename, so that
no reader sees half a file.

## Agent containers

Every agent, the manager included, is a podman container that Lever starts itself.

- **Name**: `<project>--<name>`. Lever removes only containers that carry its instance's label.
- **Suspend and stop** both remove the container. After a suspend the next start continues the
  conversation; after a stop it starts a new one.
- **The home**, with the conversation, is `~/.lever/agents/<project>/<name>/home` in the VM. A
  recycle, purge, destroy or `lever start --fresh` deletes it.
- **Phases**: `running`; `starting` (under 2 minutes); `error` (it should run and does not);
  `suspended`; `stopped`. Lever computes them from its record and podman.
- **Activities**: `idle`, `working`, `waiting_for_input`, `blocked`, `completed`, and `stalled`
  (working, and nothing heard for 15 minutes). They come from the agent, so use them to pace work,
  never for a decision that matters for security.
- **Attach** to any of them with `lever attach NAME`.

### Agent session heals

An agent's certificate can lapse while the host sleeps. The broker then enrols the agent again and
restarts it on its conversation, unless [`broker.auto_reenrol`](/reference/config/#broker) leaves it
out or the agent is revoked. It tries at most 3 times in a row, 10 minutes apart. To do it by hand,
`lever stop && lever start` for the manager, or `lever worker suspend NAME` and `lever worker resume
NAME`.

## An agent that did not start

Read its container's log in the jail. The container is kept until the next start, resume or stop:

```sh
limactl shell lever-<name> podman logs <project>--<agent>   # or: orb -m lever-<name> podman logs …
```

It holds the lines of `lever-agent init`, boot and the sidecars, never the conversation. `podman ps
-a --filter label=lever.agent=<agent>` shows the exit code; for the manager, `lever start` and
doctor's *manager agent* row print it with the hint.

| Exit | Meaning | Do |
|---|---|---|
| `0` | a requested stop, or Claude exited 0 | resume it |
| `64` | the start file was missing or invalid: a Lever fault | `lever doctor` |
| `65` | boot failed after 3 tries: the broker is unreachable, or the ticket was spent | the log; the next start stages a new ticket |
| `66` | Claude's first-run state could not be written: the home is not writable | free space in the guest, and the home's owner |
| `67` | tmux did not start | the log |
| `70` | the tmux server ended without Claude's status | [tmux server crashes](#tmux-server-crashes) |
| `137` | the container was killed: the OOM killer, or `podman kill` | its memory limit; `sudo dmesg` in the guest |
| other | Claude's own exit status | the log, then resume |

The code is a hint, not proof: the agent can forge Claude's exit status. When Claude exits, the
container exits; nothing restarts it.

### A manager that died

It reads `error`, and the broker logs one `ERROR` event. Nothing restarts it on its own. Run:

```sh
lever start
```

It prints the exit code and the hint above, then resumes the manager on its conversation. A
container podman no longer lists, after a guest restart for example, prints nothing and is resumed
the same way.

### The agent's PATH

Lever fixes every agent's `PATH`:
`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin`. An `ENV PATH` in
an image is ignored. Put a tool, or a link to it, in `/usr/local/bin`, or have the image set
`BASH_ENV` to a file that extends `PATH`.

## tmux server crashes

An agent's Claude runs in a tmux session in its container, so when the tmux server dies the
container ends with it, with exit code `70`. That is a crash or a kill, usually the guest's OOM
killer: `sudo dmesg` in the guest names the victim. Code `137` is a SIGKILL of the whole container.
The agent reads `error`; `lever start` (the manager) or `lever worker resume NAME` continues its
conversation.

Several attached terminals make the window change size often, and may make a crash in copy mode more
likely. That has not been reproduced.

**The core.** In a Lima guest Lever keeps the core of a crashed tmux server in
`/var/lib/lever/cores` (root only) and drops every other core dump; Ubuntu's apport is masked. It
keeps the newest two, each cut at 256 MiB, and none while the newest is less than a minute old. A
core holds the agent's terminal and the server's environment, so treat it as a secret; Lever never
copies it out of the guest. The agent can crash its own processes and push a real core out with
fakes, so a core is a lead, not proof. On OrbStack, whose kernel is shared with other machines, no
core is kept.

To read one, copy it out (`limactl shell lever-<name> sudo cat /var/lib/lever/cores/<file> > core`)
and open it with gdb against the same tmux build: the image's `tmux_version` label names the Debian
version, whose `tmux-dbgsym` package is in Debian's debug archive.

## Token usage

The broker records the tokens of every model call, as the API reports them, so an agent cannot hide
or inflate them:

```console
$ lever usage --since 7d --by agent,model
token usage 2026-11-23 15:04 to 2026-11-30 15:04 (local time)
    AGENT            MODEL  CALLS   INPUT  OUTPUT  CACHE READ  CACHE WRITE    TOTAL
  manager  claude-opus-5-5   1204  310.2k  402.1k      88.40M        3.10M   92.21M
    alpha  claude-opus-5-5    311   80.5k   99.0k      20.12M        1.02M   21.32M
    total                    1515  390.7k  501.1k     108.52M        4.12M  113.53M
```

- `--by` takes `agent`, `model` and `day`, comma-separated, or `none` for the total.
- `--since` and `--until` take `7d`, `24h`, a date (a UTC day), an RFC 3339 time or `today`.
- `--json` is for scripts; it also has the one-hour cache writes and server-side web searches.
  Doctor's *token usage* row shows the last 24 hours.

A refused call counts as a call with no tokens, and a stream cut short with the usage reported so
far. `count_tokens` and the model list are not counted. There are no prices.

The ledger is `.lever-state/usage-ledger/YYYY-MM-DD.jsonl` (UTC days, 0600, kept 400 days). It
writes at most 10 refused calls of an agent in a minute and the count of the rest in one more line.
With the state directory inside the tree nothing is recorded.

## Where the logs are

All host-side state is in `.lever-state/` at the instance root.

| File | What is in it | Read it when |
|---|---|---|
| `broker.log` | every capability decision, with caller, tool, op and the deny reason. A token's `id` is on its mint and on each later use: `grep id=<id>`. On a deny line the id is only what the token claims | a tool call is denied |
| `broker.out.log` | the broker's own output | the broker does not start |
| `tool-logs/<tool>.log` | each supervised tool's output, and the broker's lines about it | a tool misbehaves |
| `remote.log`, `remote-audit.jsonl` | the remote proxy's output, and each request it allowed or denied | remote access |
| `chat/chat.log` | the chat server child | chat is down |
| `logs/bringup-<command>-<time>.jsonl` | each step of the last 10 bring-ups, with its time and outcome | a bring-up was slow or failed |
| `logs/conversation-new.log` | the daily reset and the chat page's manager buttons | one of them failed |
| `logs/tree-gc.log`, `image-builds/<template>.log` | tree garbage collection; image builds | |

An agent's own log is in the jail: [an agent that did not start](#an-agent-that-did-not-start).

**The form of a line** is slog's text form, with UTC times; `component` names the process:

```text
time=2026-10-12T13:00:00.000Z level=INFO msg=broker.decision component=broker op=request caller=hello decision=allow detail="" id=…
time=2026-10-12T13:00:01.250Z level=WARN msg="not starting the tool: …" component=broker tool=notes
```

`INFO` is what happened, a denied decision included; `WARN` a problem the process carries on
through; `ERROR` a failure. Tokens, keys and password flags are masked as a backstop. The audit
lines are safe to parse: `broker.decision`, the tools' decision lines, `remote-audit.jsonl`,
`directives.log` and the ledgers.

### Watching a bring-up

`lever apply`, `start` and `acceptance` list their steps as they run, and end with the total and the
slowest steps. Some steps run alongside others, in brackets on the live line. When a step fails, its
time and the last lines of its log follow, and the error names every step that failed.

`--progress` (or `LEVER_PROGRESS`) sets the output: `auto` (a live line on a terminal, else
`plain`), `tty`, `plain` (a timestamped line per step, and a *still running* line every 15 s),
`json` (an object per event) or `quiet` (the header, warnings and failures). `LEVER_TRACE=1` adds a
line for every external command, with its time and exit code but without its arguments' values.

### Log rotation

`broker.log`, `broker.out.log`, `remote.log`, `remote-audit.jsonl` and `tool-logs/` grow without
bound. Rotate them, for example with `logrotate`:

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

`copytruncate` is needed: each process keeps its file open. Name the files; a glob
`.lever-state/*.log` also matches `directives.log`.

### What Lever writes, and what to retain

Lever bounds every other file itself. Do not rotate them: it reads both generations by name.

| File | What it is | Kept |
|---|---|---|
| `directives.log` | operator directives: issued, delivered, consumed, revoked, denied | 1 MiB and one older file |
| `sent-ledger/` | the text of every message sent to an agent, which `message_verify` reads | 1 MiB and one older, per file |
| `chat-verified.jsonl` | which messages an agent has verified | 4 MiB and one older |
| `chat/store/` | the local chat server's rooms, messages and files | the newest 4 to 8 MiB a room; files 30 days ([what a room keeps](/chat-server/#what-a-room-keeps)) |
| `chat-records/` | the signed records of this instance's rooms and of those it joined | deleted rooms 30 days, others' 7 |
| `identity/` | the instance's id and private key, and the keys it pinned | until you change it with `lever identity` |
| `instance-id.json` | this instance's id and state directory | delete it only with the broker stopped |
| `runtime/` | each agent's record, instructions, lock and event log | the event log 4 MiB and one older |
| `agents.json` | the spawned agents, destroyed ones included | until `lever agent gc` |
| `sessions.jsonl` | each agent's last fresh session start | 1 MiB and one older |
| `guest-logs/` | [saved guest console logs](#saved-guest-console-logs) | 10 sets |
| `voice-models/` | models that `lever voice fetch` downloaded | until you delete them |

For a lasting audit trail, keep the rotated `broker.log` and `remote-audit.jsonl`, and copy
`directives.log` nightly. The ledgers and the chat store hold message **text**: ship them off the
host only if you want that text kept.

With the [chat server](/chat-server/) on another host, the store is there, and while that server
cannot be reached chat and messages between agents are
[off](/chat-server/#on-an-instance-that-uses-it). If it stays away, set `chat.server: local` and run
`lever apply`: this instance's rooms start empty on the local server, the history stays on the
central one, and rooms of other instances are not there.

### Running under systemd or launchd

Lever ships no unit file. `lever start --no-attach` is a one-shot bring-up that starts the broker
and the remote proxy as detached processes and returns; nothing restarts a broker that dies. Do not
wrap `lever broker serve` in a unit with a restart policy: it would fight `lever stop` and `lever
reload`. A supervisor can run the bring-up at boot and the stop at shutdown. This unit is an
**untested example**:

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

Run it as the user that owns the instance, with `loginctl enable-linger <user>` so that it starts
without a login, and with `limactl` on its `PATH`. On macOS put the two commands in a LaunchAgent
(`RunAtLoad`); OrbStack must be running first. A [hub with no jail](/hub/) is a real service, and
its guide has the unit.

## Tree backups

Off by default. With `tree_backup: {enabled: true}` in `lever.yaml`, Lever keeps snapshots of the
tree on the host, in `.lever-state/tree-backups/` (0700), out of the agents' reach. They show what
the tree held before an agent damaged it and what changed between two times. Lever treats everything
in the tree as hostile: it follows no link, runs nothing from it, and records what it could not
capture. The keys and their defaults are in the [config reference](/reference/config/#tree_backup),
the commands in the [CLI reference](/reference/cli/).

### When snapshots are taken

| When | Label |
|---|---|
| `lever stop`, after the VM is off; `lever destroy`, after the machine is deleted | `vm-off` |
| `lever stop --keep-vm`, after the agents are suspended and the guest synced | `suspended`, or `none` when a suspend or the sync failed |
| `lever tree snapshot` | `vm-off` when the machine is stopped before and after, else `none` |

- **Take the first one yourself** with `lever tree snapshot` while the jail is up: it reads the
  whole tree. Later ones read only what changed, and re-read every file at least every `reverify` (7
  days); `--full` re-reads all.
- **There is no timer.** Run `lever tree snapshot` from cron or launchd for snapshots while the jail
  runs. It exits `0` complete, `3` incomplete, `1` failed, and with `--no-wait` `75` when another
  one runs.
- **To skip the one at a stop or destroy**: `--no-tree-backup`, or `tree_backup.at_stop: false`.
  With `--machine` there is none. One that fails is a warning and does not change their exit status.

### What is captured, and what is not

Captured: directories, regular files with their modes and times, symbolic links (the target, not
followed), and the type and mode of FIFOs, sockets and devices.

Not captured: what is below a mount point in the tree, extended attributes, ACLs, resource forks,
file flags and birth times.

- **Secrets are stored too.** A leaked one lives on in every snapshot that holds it, and in every
  off-host copy: rotate it. Only `<tree>/.lever/bootstrap.json` is hashed and not stored, by that
  name alone: a copy of it elsewhere is stored.
- **`tree_backup.exclude`** leaves paths out. A pattern with no `/` matches a name at any depth; one
  with a `/` is anchored at the tree root. Every exclude is a place where agents can hide changes.
  `.gitignore` files have no effect.

### Incomplete snapshots, and what `?` means

When a limit in `tree_backup.limits` runs out, the snapshot is **incomplete**: Lever keeps what it
has and says what it left out, in the output (`tree snapshot INCOMPLETE: truncated(entries) at docs
(100000)`), in the exit code and in doctor's *tree backup* row. Files the last complete snapshot
held are read first, and each worker's directory has its own share of the limits, so neither a flood
of new names nor another worker hides damage to existing files. The manager can still flood the tree
root so that its own *new* files are not captured; that shows.

In `lever tree diff`, `?` is a name Lever no longer sees below something it could not read, list or
finish, with the reason. It is never shown as deleted (`D`). Unreadable files, files that changed
while read and excluded paths are counted, and do not make a snapshot incomplete.

### Looking at history

| Command | Shows |
|---|---|
| `lever tree list` | the snapshots, with label, complete or not, and pins |
| `lever tree log [-n N] [--all]` | one line per snapshot with what changed |
| `lever tree log -- <path>` | the snapshots in which that path changed: which one has the good version |
| `lever tree ls <id> [<path>] [-r]` | what a snapshot holds |
| `lever tree diff <a> [<b>] [-- <path>...]` | what changed between two (`<b>`: the newest). `--stat`; `--meta` for times alone; `--no-limit` lifts the 8 MiB output limit; `--full-diff` gives line diffs over 500 paths |
| `lever tree cat <id> <path>` | one file, checked against its hash. It refuses a terminal |

Name a snapshot by its id, `latest` or `latest~N`. Agents choose names and text, so Lever escapes
them: an odd name prints quoted (`"odd\xffname"`), and you pass it back as `'q:"odd\xffname"'`; a
line of a file with control or invisible characters is marked by `\` in its second column. A diff
row is at most 80 columns and goes on in rows that start with `| `, so agent text cannot pass for
Lever's own lines. On a narrower terminal that does not hold.

### Restoring

```
lever tree restore <id> --to <dir> [--path <p>]... [--links=inside|all|none] [--keep-modes] [--keep-vcs]
```

Lever never restores over the live tree. `<dir>` must not exist, nor be inside the tree or the state
directory. A restore that stops leaves `<dir>.lever-partial`. The exit status is 0 only when
everything selected was restored; the report lists the rest.

- **Modes**: files are 0600 and directories 0700. `--keep-modes` applies the recorded bits, but
  never setuid, setgid, sticky or write for group and others.
- **Links**: by default only those that cannot leave the restored tree. `--links=all` creates every
  one, `none` none.
- **Version control files that run commands are renamed** to `<name>.lever-restored`, because git,
  Mercurial and Jujutsu trust a repository you own, and shells and editors run them as you enter it.
  These are git's `config`, `config.worktree`, `commondir` and `hooks`; Mercurial's `hgrc`,
  `hgrc-not-shared` and `sharedpath`; Jujutsu's `repo/config.toml`; and a `.git`, `.hg`, `.jj` or
  `.jj/repo` that is not a directory. `--keep-vcs` turns this off.
- **Not renamed, so look before you use them**: Makefiles and `package.json` scripts; `.envrc` and
  mise files, which ask for your approval; `.vscode/` and `.idea/` (open the tree in restricted
  mode: a folder under one you trust inherits the trust); and Subversion, Bazaar, Fossil and darcs
  files.
- **Not created**: FIFOs, sockets, devices, the broker ticket, entries without content, and the
  later of two names that the target filesystem takes for one (by case, on APFS).

**Copying back into the tree**, from a restore of snapshot `<id>` into `<dir>`:

1. `lever stop`, so that no agent writes while you copy.
2. `lever tree snapshot`, then `lever tree diff <id> latest -- <paths>`. Look for `T` and `L` lines
   on what you copy back and on every directory above it: an agent turned that file or directory
   into a link, possibly to one of your own files outside the tree. Delete each such link from the
   tree (`rm` removes the link, not its target).
3. Copy with `rsync -r --no-links --checksum <dir>/ <tree>/` (or only the paths you need). Never use
   `cp`: it writes through a link in the destination, out of the tree. Keep `--checksum`: without it
   rsync skips a file an agent damaged at the same size and time. If your rsync refuses either
   option (macOS 15 ships openrsync), install rsync proper.
4. `lever tree snapshot` again. `lever tree diff <id> latest -- <paths>` must show no `M`, `T`, `L`
   or `D` line for what you copied back. A `P` line is a mode the restore did not keep.

### Retention and garbage collection

Lever keeps the newest `keep.last` (20) snapshots, the newest of each of the last `keep.daily` (7)
days and `keep.weekly` (8) weeks that have one (UTC), the newest complete one, the newest `vm-off`
one, and every one taken with `lever tree snapshot --pin`.

Agents choose what the store holds, so it is bounded:

- **`limits.new`** (2 GiB) of new content per snapshot, after the first. Past it new files are
  skipped and the snapshot is incomplete; changed files go first.
- **`max_store`** (32 GiB) in all. Past it the oldest snapshots are deleted, but never the newest,
  the newest complete, the newest `vm-off` or a pinned one. So an agent that writes new content
  before every snapshot can push old history out. Doctor warns for a week after each such deletion.
  **Pin the snapshots you rely on.** With `max_store: 0` nothing is deleted for space, and such an
  agent can instead keep your disk at `min_free`.
- **`min_free`** (2 GiB, and 1% of the inodes). Below it new content is skipped, and the snapshot is
  incomplete (`disk`).

**On a full disk** the list of files still commits, into space held back for it (`reserve`), cut
when it does not fit (`truncated(disk)`). Until the reserve is made again, which doctor says,
another snapshot on the full disk may fail. With `min_free: 0` every snapshot is held to the reserve
alone: the first stops at about 150 000 entries, and each later one at about twice the last.

Garbage collection runs in the background after each snapshot (log:
`.lever-state/logs/tree-gc.log`). If one snapshot is invalid it deletes nothing, and doctor shows
*GC blocked*: `lever tree verify` names it and `lever tree delete <id>` removes it. `lever tree
verify` re-hashes every stored file; `--fix` moves damaged ones aside, and the next snapshot of the
same content stores it again.

### Off-host copies

`lever tree lock -- <cmd>` runs your copy tool while garbage collection waits, with the store's path
in `LEVER_TREE_BACKUP_STORE`:

```
lever tree snapshot -q; lever tree lock -- sh -c 'rsync -a "$LEVER_TREE_BACKUP_STORE/snapshots" "$LEVER_TREE_BACKUP_STORE/blobs" backup:lever/'
lever tree snapshot -q; lever tree lock -- sh -c 'restic backup "$LEVER_TREE_BACKUP_STORE"'
```

It exits with the command's status, or `75` when the lock is not free within `--wait` (10 min). A
command inside the tree is refused.

- The store holds every secret the snapshots hold: use a tool that encrypts (restic, borg, rclone
  crypt).
- Never pass paths from a snapshot to a shell: agents chose them.
- Copy `snapshots/` before `blobs/`, or a snapshot made during the copy can lack content until the
  next one. `lever tree verify` on a recovered copy names any gap.

### Limits of the host

- The store needs a local POSIX filesystem: not NFS, SMB or exFAT. On Linux it needs kernel 5.8 or
  later with `openat2` allowed.
- On a network or FUSE tree, one blocked read can run past the time limit.
- A snapshot takes about twice `limits.manifest` of memory plus 64 MiB: about 576 MiB at the
  default. Lower it on a small host.
- **macOS privacy:** a tree under `~/Documents`, `~/Desktop` or iCloud Drive may be closed to the
  program that runs Lever, and doctor's *tree backup* row then fails. Move the instance. Full Disk
  Access also works, but gives everything run from that program access to all your files. Files that
  iCloud has evicted are recorded without content.
- A changed file is found by its change time, which the host kernel sets. If an agent could forge
  that, the change would be missed until the file is re-read, within `reverify`.

## Backing up and restoring an instance

| What | Where | Copy it |
|---|---|---|
| **Config** | `lever.yaml` and every file it names: prompts, instructions, image archives, `templates_dir`, `image_build` contexts, and the secret files, wherever they are | any time |
| **State** | `.lever-state/` | after `lever stop`: a copy of a running instance can hold files that disagree |
| **The tree** | the directory `tree` names | after `lever stop`, or with [tree backups](#tree-backups) |
| **The VM** | the agents' homes, with each conversation; images | not copied: `lever start` makes it again |

You need the first three to restore. In `.lever-state/`, leave out only what is not worth copying:
the `*.log`, `*.pid`, `*.sock` and `*.lock` files, `runtime/locks/`, `logs/`, `tool-logs/` and
`guest-logs/`. Keep the rest together, from one moment: `chat/` and `chat-records/` from different
backups make rooms refuse posts until you [choose between
them](/chat-server/#records-after-a-restore). Above all keep:

- the identity and trust files: `ca.crt`, `ca.key`, `broker.key`, `broker.pub`, `revocation.json`,
  `identity/`, `instance-id.json` and `service-hosts/`. Without the CA no agent's certificate
  verifies; without `identity/` this is another instance to every room;
- the archives and conversation backups: `conversations/`, `agent-conversations/`, `agent-archives/`
  and `worker-sessions/`;
- `tree-backups/`, copied with `lever tree lock -- <copy tool>`.

**A lost VM** takes every agent's home and conversation with it. `lever destroy` also removes the
agents' records. What comes back is the manager's conversation, each destroyed agent as a new one
from its archive, and everything in the state and the tree. A worker's conversation comes back only
if it has [named sessions](#named-worker-sessions) or you copied its home: back up
`~/.lever/agents/` in the VM after `lever stop --keep-vm`.

**To restore, at the same path:**

1. Install the same `lever`, or a newer one.
2. Put back the config and its files, `.lever-state/` and the tree, at the path the instance had. At
   another path it is [another instance](#two-instances-on-one-host).
3. `lever start`. It creates the VM and starts the manager on a new conversation. An agent whose
   record came back with `.lever-state/` but whose home did not starts with an empty home.
4. `lever conversation restore` puts the manager's newest backup into it.
5. `lever agent archives`, then `lever agent restore NAME` for each agent to bring back, under a new
   name.
6. `lever doctor`.

**Never run two copies of one state directory.** A copy at the same path on another host is not
detected. After a move run `lever identity keep`, and for a copy `lever identity new`: until then
chat is off ([moved or copied](/chat-server/#a-moved-or-copied-state-directory)).

## Installing and upgrading without a terminal

Everything here runs from a script: `lever apply` is `lever start` without the attach.

**Install, at a pinned version** (`VERSION` such as `2.0.0`; `OS` and `ARCH` as the release names
them):

```sh
base=https://github.com/stevegeek/lever/releases/download/v$VERSION
curl -fsSLO "$base/lever_${VERSION}_${OS}_${ARCH}.tar.gz"
curl -fsSLO "$base/checksums.txt"
grep " lever_${VERSION}_${OS}_${ARCH}.tar.gz\$" checksums.txt | sha256sum -c -     # shasum -a 256 -c on macOS
tar -xzf "lever_${VERSION}_${OS}_${ARCH}.tar.gz" -C /usr/local/bin      # as root, or name a directory of yours on PATH lever lever-tool-github lever-tool-whisper lever-tool-tts
[ "$(lever version | cut -d' ' -f1)" = "$VERSION" ]
```

Put the instance and its [agent image](#deploying-an-image-as-an-archive) in place, then:

```sh
cd /path/to/instance && lever apply && lever health --json
```

`apply` exits non-zero at the first failed step and names it, and `6` when another command holds the
[lifecycle lock](#the-lifecycle-lock).

**Upgrade.** Read the changelog first: its *Upgrade* entry says when the Jail ABI changed, and the
agent images must then be rebuilt.

```sh
lever stop                       # suspends the manager and every agent; conversations are kept
# install the new lever, and the new image archive if the Jail ABI changed
lever init                       # refreshes the skills you have not edited (--check previews)
lever apply && lever health --json
```

- **The manager** starts on the image `lever.yaml` names, on its conversation.
- **Workers and spawned agents** stay suspended until something resumes them, on the image in their
  record: [moving one to a new image](#moving-a-long-lived-agent-to-a-new-image).
- **Start the VM through Lever.** One that `limactl start` or the host started runs outside the
  [no-swap scope](#keeping-the-vm-out-of-host-swap). `lever stop`, then `lever start`, fixes that.

## Upgrading lever

From a source checkout:

1. Pull, then `make all`. If the Jail ABI changed, rebuild the agent image: `make lever-image`, then
   any image built `FROM` it. On a host without Docker, save it over the `image_tar` archive.
2. `lever init`. If you customised the skills, accept them once with `lever init --adopt`.
3. `lever stop && lever start`. When only host code changed, `lever reload` is enough.
4. `lever doctor`. Its *agent lever version* row fails when the image must be rebuilt.

### Moving a Lima VM to Ubuntu 26.04

Lever creates every VM from a pinned Ubuntu 26.04 image. A VM created on 24.04 stays on 24.04, and
Lever goes on supporting it; doctor's *guest kernel* row says which it is. To move, recreate it:

1. `lever conversation backup`.
2. `lever destroy`. It deletes the agent homes, the podman store and anything else in the guest, not
   the tree or `.lever-state`.
3. `lever start`: a first boot, with a download of about 0.9 GB, in 10 to 15 minutes.
4. `lever conversation restore`. Workers start new conversations.
5. `lever doctor`.

Settings that apply only when a VM is created (`disk`, the `/dev/kvm` of `nested_virt`) take effect
too.

**Never run `do-release-upgrade` in the guest.** It replaces podman, the kernel and iptables under a
running store, which Lever does not support, and with `egress: closed` it stops halfway.

## Deploying an image as an archive

A host that only runs an instance needs no Docker. Build the image elsewhere (`make lever-image`),
save it and ship the archive:

```sh
docker save -o images/lever-claude.tar lever.local/lever-claude:arm64   # on the build machine
```

```yaml
manager:
  image: lever.local/lever-claude          # the tag inside the archive; the architecture is added
  image_tar: images/lever-claude.tar       # in the instance root, outside the tree
```

`lever apply` loads it into the jail, and skips it when it is unchanged. A worker with no `image`
runs the manager's; one with its own names its own `image_tar`. One `docker save` of several tags
stores shared layers once. Add the archive to `.gitignore`. Limits:
[`image_tar`](/reference/config/#manager).

To upgrade, replace the archive and run `lever stop && lever start`: the manager starts on the new
image, on the same conversation.

## Two instances on one host

Each instance has its own directory. They share the host's loopback ports, and Lever checks only one
`lever.yaml` at a time, so give the second:

- **its own `name`**: the VM is `lever-<name>`, and two with one name share a VM;
- **its own broker ports**, `broker.jail_port` and `broker.admin_port` (defaults 8443 and 8444);
- **its own `remote.port`** (default 8445) when remote access is on;
- **its own tool ports**: each supervised tool's `backend`, and a whisper tool's `-whisper-port`.

```yaml
# instance B's lever.yaml
name: assistant-b
broker:
  jail_port: 8453
  admin_port: 8454
  # and each supervised tool's backend on a port instance A does not use
```

**Keep each instance's `manager.allow_ports` off the other's ports.** Lever refuses an instance's
own admin and tool ports there, not another's: instance A's admin port in B's `allow_ports` gives
B's agents A's unauthenticated admin API.

**A broker is never shared.** Each instance has a random id. When another instance's broker answers
on the configured port, `lever apply`, `start`, `reload`, `revoke` and `broker bump-epoch` stop,
name the ports to change, and leave that broker running. Doctor's *instance ports* row warns when a
configured port is held by a process that is not this instance's.

A copied or moved instance directory gets a new id, and its pid files are dropped, so the original's
processes are never signalled. Run `lever stop` before you move one.

## Recovering the jail's podman store

A load that failed or was interrupted can leave damaged layers in the jail's podman store. Later
loads then fail each time at `load-image` with `payload does not match any of the supported image
formats … trying to reuse blob …`, often after a warning that storage corruption might have
occurred. The archive is fine. Doctor's *podman storage* row fails on podman's corruption warning,
and warns about layers nothing uses; while a load runs its counts include that load.

**On podman 5.x** (Ubuntu 26.04) try the narrower repair first. After step 1 below, in the guest as
the jail user: `podman system check` lists the damage, and `podman system check --repair` removes
damaged images and layers that nothing has used for more than a day (`--max` changes the age). On
podman 4.x only the reset is safe. Never delete files from the store by hand.

### What a reset loses and what it keeps

- **Lost:** every image (`lever start` loads the configured ones again), every container with
  anything written outside its mounts, such as packages an agent installed, and podman's volumes and
  networks.
- **Kept:** the agent homes with their conversations, the tree, and Lever's state on the host.

### The runbook

1. **Back up first.** Open a shell in the guest as the jail user (`limactl shell lever-<name>`, or
   `orb -m lever-<name>`). Do not use `lever stop`: the guest must run. Stop the containers with
   `podman stop --all`; some may fail on a damaged store, and the reset removes those. Then copy the
   homes:

   ```sh
   (umask 077; tar -C "$HOME" -czf "$HOME/agents-backup-$(date +%Y%m%d-%H%M%S).tar.gz" .lever/agents)
   ```

   If a container still exists, this lists its mounts and no environment value. Copy any home
   outside `~/.lever/agents` the same way:

   {% raw %}
   ```sh
   podman inspect --format '{{range .Mounts}}{{.Source}} -> {{.Destination}}{{println}}{{end}}' <container>
   ```
   {% endraw %}

   Copy the archives off the guest if the guest itself is in doubt.
2. **Reset**, in the same shell and not as root, whose store is another: `podman system reset
   --force`. If podman complains about `XDG_RUNTIME_DIR`, first run `export
   XDG_RUNTIME_DIR=/run/user/$(id -u)`.
3. **`lever start`** on the host, **without `--fresh`**. It loads the images and resumes the manager
   on its conversation. Workers that ran read `error`: `lever worker resume NAME`.
4. **`lever doctor`**: the *podman storage* row should read `no orphan layers`.

If a home is damaged: `lever stop --keep-vm`, move `~/.lever/agents` aside, and unpack the archive
in `$HOME`.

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

Every `lever apply` and `lever start` sets these in every Lima guest, `nested_virt` or not. They
have no switch.

- **The guest reboots instead of hanging**: an oops or a CPU stuck in the kernel panics
  (`kernel.panic_on_oops=1`, `kernel.softlockup_panic=1`), and the guest reboots 10 s later
  (`kernel.panic=10`). A task that only waits for slow I/O does not (`kernel.hung_task_panic=0`).
- **No EFI pstore**, in which a panic can hang. So an oops is not kept in EFI variables: read it in
  the [saved console logs](#saved-guest-console-logs).
- **No KVM async page faults** on x86_64 (`no-kvmapf`): one lost notice from the host left a guest
  task stuck for good. The cost is that a page the host swapped out stalls a whole vCPU, so [keep
  the VM out of host swap](#keeping-the-vm-out-of-host-swap).

**After a panic** the VM reboots or stops, depending on Lima's driver; under `vz` a reboot usually
stops it. Either way run `lever start`. **Unverified:** no panic has been forced on a Lever VM under
either driver. Step 5 of the [live test
plan](https://github.com/stevegeek/lever/blob/main/CONTRIBUTING.md#live-test-plan-for-guest-hardening-and-nested-virt)
checks it.

**A guest booted without grub** (a custom Lima template whose image sets `kernel:`) never gets the
kernel parameters, and apply and doctor report "reboot pending" for good. Add
`efi_pstore.pstore_disable=1`, and `no-kvmapf` on x86_64, to its command line yourself.

On **OrbStack** none of this section applies: the machine shares OrbStack's kernel, which Lever does
not change.

#### Soft lockups the host causes

A vCPU that the host does not run for 20 s or more looks stuck from inside, so the guest panics and
reboots. That can happen on an overcommitted host, or after the host sleeps with the VM running.
`lever start` brings the manager back; resume the workers.

There is no setting for it. `sudo sysctl -w kernel.softlockup_panic=0` in the guest holds until the
next apply or start. If it repeats, give the VM fewer vCPUs than the host has free, keep the host
awake while agents run, and open an issue.

#### What needs a reboot

The kernel parameters and a new kernel need one; the sysctls do not. When the bring-up started the
VM itself, Lever reboots the guest once, before it provisions anything, and prints `jail: rebooted
the guest once to apply …`. It never reboots a VM that was already running: `jail: reboot pending:
…` then names what is missing, and `lever stop`, then `lever start`, applies it. Doctor's *guest
crash recovery* row warns until all of it is in place.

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

Lever installs the kernel at the VM's first start, before the egress rules exist, so it works with
`egress: closed` too. When the package is missing later and the egress is closed, Lever warns and
does not try again: run one `lever apply` with `egress: open`, or recreate the VM.

Doctor's *guest kernel* row shows the release and the running kernel. It warns when another kernel
boots next, when `hwe` is set and its package is missing, and when `nested_virt` runs on a 6.8
kernel.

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

After a guest was killed hard (a wedged kernel, QEMU killed, a host crash), every agent that ran
reads `error`. `lever start` resumes the manager on its conversation, and `lever worker resume NAME`
each worker. `--fresh` is not needed.

### If a nested VM wedges the guest

1. The guest should reboot by itself within seconds. Run `lever start`.
2. If it stays wedged (`limactl shell <vm> true` does not answer, QEMU at full CPU): `limactl stop
   --force <vm>`, or kill its QEMU process, then `lever start`.
3. Read the serial log that `lever start` [saved](#saved-guest-console-logs). `journalctl -k -b -1`
   in the guest rarely holds the oops.
4. `lever doctor`: *guest crash recovery* and *guest kernel* should pass, and *last guest boot*
   names the saved logs. Add the kernels and the outcome to the table above.

A guest that stops answering without a panic may wait on pages the host swapped out: see the next
section.

### Keeping the VM out of host swap

A Linux host short of memory can swap the VM's QEMU process out, and everything in the guest that
touches that memory stalls. So on a Linux host Lever starts the VM in a systemd scope that may not
swap (`MemorySwapMax=0`). That needs:

- **a lingering user**: `loginctl enable-linger`. Without it your last logout would stop the scope,
  and the VM in it;
- **the memory controller in your systemd user manager** (the default on cgroup v2) and swap
  accounting.

Otherwise the VM starts without the limit, and apply warns why. A VM that already runs gets it after
`lever stop`, then `lever start`. To start the VM without the limit and the warning, set `host_swap:
true`. On a host with no swap, and on macOS, nothing changes.

**The cost:** memory that may not be swapped stays resident, and when the host runs out its OOM
killer can pick QEMU, the largest process. Set `memory` to what the host can hold beside everything
else it runs.

Doctor's *VM host swap* row warns above 1 GiB in host swap, and while the host may swap the VM. Its
*guest async page faults* row names guest tasks stuck on a page the host swapped out. They do not
recover: `lever stop` (or `limactl stop -f <vm>` when that hangs), then `lever start`.

### Saved guest console logs

Lima recreates the VM's console logs at every start, so before it starts a stopped VM Lever copies
them to `.lever-state/guest-logs/<UTC time>/` (0700). A set with a kernel panic, oops or `BUG:` line
is named `<UTC time>-panic`. A running VM that recovered from a panic by itself gets such a set at
the next apply or start. Lever keeps the newest 5 sets of each kind, and the last 4 MiB of each
file: 160 MiB at most. A later panic in the same run is saved at the next VM start.

Doctor's *last guest boot* row warns when the previous boot did not end with a clean shutdown, and
when the newest set holds a panic line. Treat that line as a lead: any process in the guest can
write one to the console. Nothing is saved while the state directory is inside the tree, or by
`lever provision`. OrbStack has none.

### Breaking a reboot loop

If the guest oopses on every boot, it reboots about every 10 s. These steps are unverified on Lima,
and the console differs by version and driver:

1. `limactl stop --force <vm>`.
2. Start it with its console attached, and hold `Esc` or `Shift` for the grub menu. Under qemu the
   console socket is in the instance directory: `socat -,raw,echo=0 unix-connect:<socket>` on
   `~/.lima/<vm>/serial*.sock`.
3. Pick the previous kernel under *Advanced options*, or edit the `linux` line and add
   `sysctl.kernel.panic_on_oops=0 systemd.mask=systemd-sysctl.service`.
4. Fix the cause before the next `lever apply` or `lever start`: both set `panic_on_oops=1` again.
