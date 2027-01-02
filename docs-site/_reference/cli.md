---
title: CLI
nav_order: 3
---
# CLI reference

Two binaries have user-facing commands: **`lever`**, which you run on the host from an instance root,
and **`lever-manager`**, which the manager agent runs inside its container.

Every `lever` command reads `./lever.yaml` when you leave out its `[config]` argument, and never
searches parent directories. A command prints its usage only after a flag or argument error. Every
command has `--help`.

## `lever` — host control plane

### Everyday lifecycle

| Command | What it does |
|---|---|
| [`lever start [config]`](#lever-start) | Bring the instance up on `lever.yaml` as it is now, and attach to the manager. |
| [`lever attach [name]`](#lever-attach) | Attach your terminal to the manager, a worker or a spawned agent. |
| [`lever stop`](#lever-stop-and-lever-destroy) | Suspend the agents and power the jail off, keeping its disk and every conversation. |
| [`lever reload [config]`](#lever-reload) | Restart the broker on the current config while the manager keeps running. |
| [`lever msg send "…" --to NAME`](#lever-msg) | Send the manager, a worker or a spawned agent a note, without attaching. |
| [`lever msg list`](#lever-msg) | Show the messages waiting for agents that cannot take them yet. |
| [`lever health [--json]`](#lever-health) | Say whether the instance is up, for a script or a monitor. |
| [`lever conversation …`](#lever-conversation) | Start a new manager conversation, or back up and restore one. |
| [`lever worker …`](#lever-worker) | Drive the workers. |
| [`lever destroy`](#lever-stop-and-lever-destroy) | Delete the jail and everything in it. |

Commands that change the instance take its [lifecycle lock](/operations/#the-lifecycle-lock). While
another one holds it they exit `6` and change nothing; `--wait <duration>` waits up to that long
first.

#### `lever start`

Creates or starts the jail, starts or restarts the broker and the remote proxy where they do not
match the config, starts or resumes the manager, and attaches. Steps that are already done are
skipped, so it is safe to run again: it resumes the same conversation after a `lever stop` or a host
reboot. A running manager is never changed; `start` warns when a config change waits for its next
start ([which settings](/operations/#manager-settings-applied-at-the-next-start)).

| Flag | Meaning |
|---|---|
| `--no-attach` | Bring up without taking your terminal. |
| `--detach-others` | Detach the manager's other terminals first. |
| `--fresh` | Start a new manager thread: back up its conversation, delete its record, container and home, and create it anew. If the backup fails nothing is deleted. A config change does not need it. |
| `--no-backup` | With `--fresh`: skip the backup. |
| `--keep-conversation` | With `--fresh`: restore the old conversation into the new home. Never use it to evict a session you no longer trust. See [the conversation across `--fresh`](/operations/#the-managers-conversation-across---fresh). |
| `--progress MODE` | `auto`, `tty`, `plain`, `json` or `quiet` (default `LEVER_PROGRESS`, else `auto`). See [watching a bring-up](/operations/#watching-a-bring-up). |
| `--wait D` | Wait for the lifecycle lock. |

`LEVER_TRACE=1` also prints each external command. Without an attach, `start` returns when Claude
reports that its session started. When `start` itself starts a Lima VM, it may reboot the guest once
to apply kernel parameters ([why](/operations/#what-needs-a-reboot)). It refuses without
`manager.image`, and while the state directory is inside the tree. `lever up` is a deprecated name
for it.

#### `lever attach`

Attaches to the agent's tmux; detach with `Ctrl-b d`, and the agent keeps running. It never brings
anything up, and fails when the agent does not run. Other attached terminals stay attached, so
several people can watch; `--detach-others` detaches them first, which also cures
[a frozen attach view](/operations/#a-frozen-attach-view). It waits up to 2 minutes for the lifecycle
lock before it attaches (`--wait`), and does not hold it while attached. It exits with the attach's
own status.

#### `lever stop` and `lever destroy`

`lever stop` suspends the manager, every running worker and spawned agent, ends running
[command runs](/operations/#command-runs), stops the broker and the remote proxy, and powers the VM
off. `lever start` brings the manager back; workers and spawned agents stay suspended unless a worker
sets `autostart`, so resume the ones you need.

`lever destroy` deletes the machine with every agent's home and container, and then the agents' records.
The tree, conversation backups and the rest of `.lever-state` stay on the host.

| Flag | On | Meaning |
|---|---|---|
| `--keep-vm` | `stop` | Leave the VM running, so the next start is quicker ([when](/operations/#stopping-without-powering-off)). Not with `--machine`. |
| `--force` | `destroy` | Destroy although another command holds the lifecycle lock. |
| `--no-tree-backup` | both | Skip the [tree snapshot](#tree-backups) taken once the VM is off. |
| `--machine NAME`, `--backend NAME` | both | Act on another jail than the one the config names. With `--machine`, the broker is left running. |
| `--wait D` | both | Wait for the lifecycle lock. |

#### `lever reload`

Applies config changes (a worker, a tool, a grant) without a power cycle: it stops the broker, then
runs what `lever apply` does. `start` and `apply` restart the broker only when a setting it uses or
the `lever` binary changed; `reload` always does, so use it after changing a file the config names.
The manager keeps running and your terminal is not taken. Takes `--wait`.

#### `lever msg`

`lever msg send "…" --to NAME` sends a note through the running broker, which the agent can verify as
an `operator-note`. `NAME` is the app's name for the manager, a worker or a spawned agent. The note
is the agent's next user turn.

- `--interrupt` puts it ahead of the agent's next turn.
- When the agent does not run, or a question waits for an answer in its terminal, the note is queued
  and delivered later: the command says `Queued for NAME, not delivered` and exits `0`
  ([details](/operations/#messages-to-an-agent-that-is-not-running)).
- `--wake` also resumes the agent to deliver now, when the caps and the memory budget allow. It never
  wakes the manager: use `lever start`.
- Exit `9` means that nothing was sent or queued: the agent has no record, or its queue is full.

`lever msg list [--to NAME] [--json]` shows the queued messages: recipient, sender kind, age, time
left, size and the start of the text, which is the sender's own. `--json` prints `off`,
`max_messages`, `max_bytes`, `expiry`, `messages` (`id`, `to`, `kind`, `queued_at`, `expires_at`,
`bytes`, `interrupt`, `sending`, `body`) and `unreadable`, the agents whose queue could not be read.
Exits `11` when no broker answers.

#### `lever health`

Runs the checks that say whether the instance works: broker, manager, the manager's image, guest DNS,
VM size, memory budget and the model credential. It changes nothing, takes at most a minute and exits
`1` when one fails. `--json` prints `{"ok": bool, "checks": [{"name", "ok", "detail", "fix"}]}`. See
[health](/operations/#health-is-the-instance-up).

#### `lever conversation`

The manager's conversations. See [start a new conversation](/operations/#start-a-new-conversation) and
[the conversation across `--fresh`](/operations/#the-managers-conversation-across---fresh).

| Command | What it does |
|---|---|
| `lever conversation new [config] [--force] [--progress MODE] [--wait D]` | Back the conversation up, then start the manager in a new session with the boot prompt, keeping its record and home. A manager in the middle of a turn is left alone (exit `5`) unless `--force`. |
| `lever conversation list` | The backups in `.lever-state/conversations/`, newest first. The last 10 are kept. |
| `lever conversation backup [--wait D]` | Back the conversation up now. The jail must be up. |
| `lever conversation restore [ID] [--no-backup] [--progress MODE] [--wait D]` | Put a backup (default: the newest) back into a running or suspended manager. It backs up the conversation it replaces first, unless `--no-backup`. |

#### `lever worker`

These go through the running broker, with the same checks and the same lock per worker as the
manager's own verbs. `resume`, `suspend`, `stop`, `new-session` and `watch` also work on a
[spawned agent](#spawned-agents). See
[driving workers from a host program](/operations/#driving-workers-from-a-host-program), and the
[exit codes](#lever-worker-exit-codes).

| Command | What it does |
|---|---|
| `lever worker list` | The declared workers with phase, activity, container and egress ([fields](#lever-worker-list)). |
| `lever worker start NAME [--task-file F]` | Create and start a worker with no record, on the task in `F`, else its `task_file`, else none. An existing record is resumed; its task is fixed, so a `--task-file` is then refused (`task-fixed`). |
| `lever worker resume NAME` | Resume a worker that does not run, and wait until it is live. |
| `lever worker suspend NAME` | Take it down; the next resume continues its conversation. |
| `lever worker stop NAME` | Take it down; the next resume starts a new conversation. |
| `lever worker new-session NAME [--task-file F]` | Start a new conversation on the same record and workspace. The old one is not backed up. |
| `lever worker recycle NAME [--task-file F]` | Discard the record, home and **conversation** and start the worker fresh; its workspace is kept. It must be down first (`not-stopped`), and at most once a minute. The config's `recyclable` limits only the manager. |
| `lever worker purge NAME --force` | Discard the record, home and conversation, and refuse every certificate issued for the name so far. Its workspace is kept. |
| `lever worker purge NAME --orphan --force` | The same for a record that is neither the manager nor a declared worker, such as one of a worker you removed from the config. Run `lever reload` after removing it. |
| `lever worker watch NAME [--idle-timeout D]` | Print the worker's events as they come ([below](#lever-worker-watch)). |
| `lever worker session switch NAME SESSION [--task-file F] [--with-queued]` | Save the session it is on and continue `SESSION`, or start it when it is new. Refused while messages wait for it, unless `--with-queued` hands them over. |
| `lever worker session list NAME` | Its sessions, with last save, files and size. |
| `lever worker session export NAME SESSION [--archive]` | Write a session's transcript (JSONL) to standard output, or with `--archive` a gzip tar. The active one is as of its last switch away. Refuses a terminal. |
| `lever worker session delete NAME SESSION` | Delete a stored session, not the active one. |

`--task-file` is a regular file of at most 96 KiB that is not empty and not reached through a link
inside the tree. Session names are 1 to 64 lower-case letters, digits, `.`, `_` or `-`, starting with
a letter or digit ([named sessions](/operations/#named-worker-sessions)).

Every verb but `export` takes `--json`. `list`, `watch` and `session list` print their own objects,
and the others one line: `{"worker","ok","phase","reason","error","exit"}`. `purge` gives `was`, the phase before, instead of
`phase`, and `cutoff_unsaved: true` when the refusal of old certificates could not be written to disk.

#### `lever worker list`

`--json` prints `{"ok","workers":[…],"orphans":[{"name","phase"}],"unnamed_orphans","reason","error","exit"}`.
Each worker has:

| Field | Meaning |
|---|---|
| `name`, `phase` | The phase is Lever's, from the record and podman: `running`, `starting`, `error` (it should run and does not), `suspended`, `stopped` or `none` (no record). |
| `activity`, `activity_source`, `last_activity` | **The worker's own word**, so never decide anything that matters for security on it: `idle`, `working`, `waiting_for_input`, `blocked`, `completed`, or `stalled` (working, and silent for 15 minutes). |
| `idle_at_prompt` | Derived from the activity: `true`, `false`, or `null` when it does not settle it. |
| `container` | Podman's status. |
| `queued_messages` | The messages waiting for it. |
| `egress` | `closed`, `open`, or `unproven`: to be closed, but its container was not proven to be. Resume it. |

#### `lever worker watch`

Prints events from now on: the statuses the worker reports with `report_status` (`COMPLETED`,
`WAITING_FOR_INPUT`, `BLOCKED`, `IDLE`), and what Lever saw (`ERROR`, `DELETED`, `DELIVERY_FAILED`).
**A reported event is the worker's own word**, marked `worker-reported: `: take a completion as a
reason to check its work, not as the result.

`--json` prints one `{"id","worker","kind","status","message","at","source"}` per line. It survives a
`lever reload`. It ends on Ctrl-C or after `--idle-timeout` with no event (both exit `0`), or when the
worker's record is purged or replaced (exit `8`), with a last line `{"worker","ok","reason","error","exit"}`
except on Ctrl-C.

### Tree backups

Snapshots of the tree, when `tree_backup.enabled` is set ([guide](/operations/#tree-backups)). A
snapshot is named by its id, `latest` or `latest~N`; a path is raw bytes, or the `q:"…"` form Lever
prints.

| Command | What it does |
|---|---|
| `lever tree snapshot [--full] [--pin] [--time D] [--no-wait] [-q]` | Take a snapshot now. `--full` re-reads cached files, `--pin` keeps it until `lever tree delete`, `--time` sets a time budget, `--no-wait` exits `75` when another snapshot runs, `-q` prints nothing for a complete one. |
| `lever tree list` | The snapshots, oldest first, with trigger, label, completeness, files, size and pin. |
| `lever tree ls <id> [<path>] [-r]` | What a snapshot holds. |
| `lever tree log [-n N] [--all] [-- <path>]` | The changes in each snapshot, or the snapshots in which a path changed. `--all` lists every changed path. |
| `lever tree diff <a> [<b>] [--stat] [--meta] [--no-limit] [--full-diff] [-- <path>...]` | What changed between two snapshots (`<b>` defaults to `latest`): `A` added, `D` deleted, `M` content, `T` type, `L` link target, `P` mode, `?` unknown, `~` time only (with `--meta`). |
| `lever tree cat <id> <path>` | One file's content, verified against its hash. Refuses a terminal. |
| `lever tree restore <id> --to <dir> [--path <p>]... [--links=inside\|all\|none] [--keep-modes] [--keep-vcs]` | Restore into a new directory outside the tree. Exit `0` only when everything selected was restored. |
| `lever tree verify [--fix]` | Check every snapshot and stored file; `--fix` moves damaged files aside. |
| `lever tree delete <id>... [--yes]` | Delete snapshots, pinned ones too. Asks first unless `--yes`. |
| `lever tree gc` | Apply retention now. |
| `lever tree lock [--wait D] -- <cmd> [args...]` | Run an off-host copy tool while the store cannot change, with `LEVER_TREE_BACKUP_STORE` and `LEVER_TREE_BACKUP_LATEST` set. Waits 10 minutes for the lock by default. |
| `lever tree path` | Print the store's path. |

Every command refuses when the store or the state directory is inside the tree, or the tree inside
the store.

### Setup and diagnosis

| Command | What it does |
|---|---|
| [`lever init`](#lever-init) | Write or refresh the skills that teach the agents to work in Lever. |
| [`lever doctor`](#lever-doctor) | Check the instance, with a fix for each failure. |
| [`lever apply [config]`](#lever-apply) | `lever start` without the attach, for scripts. |
| `lever provision --tree DIR [--machine NAME] [--backend NAME] [--allow-port PORT]...` | Create the jail only, without reading `lever.yaml`. `start` and `apply` do this for you. |
| `lever backends` | List the [containment backends](/reference/backends/) and what each guarantees. |
| `lever version`, `lever --version` | Print the release and, in parentheses, the build: its commit (`-dirty` for uncommitted changes), module version or binary hash. |

#### `lever init`

Writes `lever-operator` at the tree root, `lever-agent` in each worker's directory, and a marked block
in the tree root's `CLAUDE.md`. Run it again after upgrading Lever, adding a worker, or changing a
setting that alters the skills. Files you edited are left alone with a warning.

| Flag | Meaning |
|---|---|
| `--check` | Write nothing; exit `1` when something is stale or changed. |
| `--force` | Overwrite edited files. |
| `--adopt` | Accept your edits as the baseline. Later changes still fail doctor, since agents can write these files. Not with the others. |

#### `lever apply`

Runs the bring-up plan with no attach: jail, broker, `load-image`, `build-image` (for a template with
`image_build`), the manager, the remote proxy when `remote` is on, then each `autostart` worker.
`--dry-run` prints the plan and changes nothing. Also takes `--progress` and `--wait`, as
[`lever start`](#lever-start).

#### `lever doctor`

Prints one row per check: `✓`, `!` (a warning) or `✗`, each problem with its fix. It exits `1` when a
check failed; warnings do not count. `--machine` and `--backend` name another jail. Rows that do not
apply say so or are left out.

| Area | Rows |
|---|---|
| Broker and instance | *broker running*, *instance ports*, *last bring-up*, *model credential*, *token usage*, *tool backends*, *service host &lt;name&gt;*, *operator directives*, *operator skills*, *no stray .mcp.json in tree*, *daily reset*, *tree backup* |
| VM | *VM size*, *memory budget*, *jail network rules*, *guest DNS*, *guest clock*, *podman storage*; on Lima also *nested virt*, *agents' nested virt* (the templates and spawned agents that have it), *guest kernel*, *guest crash recovery*, *last guest boot*, *guest swap*, *VM host swap*, *guest async page faults* |
| Images | *manager image*, *agent images*, *template image &lt;template&gt;*, *agent claude version*, *agent lever version* |
| Agents | *manager agent*, *claude settings*, *claude background sessions*, *agent questions*, *agent certificate*, *agent network*, *worker egress*, *worker recycle*, *worker sessions*, *spawned agents*, *orphan agent records* |
| Mounts | *manager read-only paths*, *shared folders*, *worker ticket mounts*, *worker tree bootstraps* |
| Web page | *remote access*, *remote exposure*, *remote frames*, *chat frames*, *chat hooks*, *chat labels*, *push*, *files*, *voice*, *voice tool*, *voice model*, *tts tool*, *tts model*, *agent messages* |
| Chat | *chat*, *chat server*, *chat server child*, *chat sandbox*, *chat keys*, *chat state*, *chat rooms*, *chat messages*, *message store*, *message queue*, *deliveries*, *peer addresses*, *operator record*, *sent ledger* |

What a few of them tell you:

- ***VM size*** fails when the VM's memory or CPUs differ from `lever.yaml`, which Lima applies only when
  it creates the VM.
- ***manager agent*** names the exit code of a manager that died
  ([what each means](/operations/#a-manager-that-died)).
- ***manager image*** fails when the manager runs on another image than `manager.image`: `lever stop &&
  lever start`. ***agent images*** fails for an agent on an image built for another Jail ABI, and
  ***agent lever version*** when the configured image is.
- ***orphan agent records*** lists records to remove with `lever worker purge NAME --orphan --force`.
- ***agent questions*** lists agents that wait for an answer in their terminal
  ([why](/operations/#a-question-in-the-agents-terminal)), and ***deliveries*** agents that did not
  react to a message.
- ***podman storage*** fails on a corrupt store
  ([runbook](/operations/#recovering-the-jails-podman-store)).
- ***last guest boot*** warns when the guest crashed
  ([console logs](/operations/#saved-guest-console-logs)).
- ***VM host swap*** warns when the host swaps the VM out, or may
  ([why](/operations/#keeping-the-vm-out-of-host-swap)).

The chat rows are explained in [the chat system](/chat-server/#doctor), and the service host's in
[service hosts](/service-hosts/#doctor). In a [hub's](/hub/) directory doctor runs the hub's rows
only: *hub config*, *hub state*, *hub*, *wake commands*, and those of the web page and chat that
apply.

### Broker operations

| Command | What it does |
|---|---|
| `lever broker serve [config]` | Run the broker in the foreground, for debugging or your own supervisor. `start` and `apply` run it for you. |
| `lever revoke <agent> [config]` | Revoke one agent: its tokens stop working at once. |
| `lever broker bump-epoch [config]` | Revoke **all** outstanding tokens at once. |
| `lever usage [config] [--since W] [--until W] [--by F] [--json]` | The tokens the agents' model calls used ([token usage](/operations/#token-usage)). `W` is a duration back from now (`7d`, the default for `--since`), a UTC date (`2026-11-30`, inclusive), an RFC 3339 time or `today`. `--by` takes `agent` (the default), `model`, `day`, several with commas, or `none`. Works with the broker down. |
| `lever service-host pair <name> [config] [--rotate]` | On the Lever host: make the broker's client key for a [service host](/service-hosts/) and print its fingerprint, or print that of the key it has. `--rotate` replaces it. |
| `lever service-host init <service-host config>` | On the service host: make its server key and certificate unless they exist, and print the fingerprint. |
| `lever service-host serve <service-host config>` | On the service host: serve its tools in the foreground. |
| `lever voice fetch [MODEL] [CONFIG]` | Download a pinned model for the [whisper](/whisper-tool/#fetch-the-model) or [tts](/tts-tool/#fetch-the-model) tool into its `-models` directory. Without `MODEL`, the models the configured tools use. Nothing else downloads models. |
| `lever acceptance [config] [--progress MODE] [--wait D]` | For developing Lever: bring up a real jail, run the capability, egress and revocation checks against it, and write a dated note under `docs/acceptance/`. |

### Spawned agents

Agents spawned from [`templates:`](/reference/config/#templates); see
[the guide](/operations/#spawned-agents). Once spawned, drive one with `lever worker resume`, `suspend`,
`stop`, `new-session` and `watch`, and write to it with `lever msg send`. All of these take `--json`,
but for `tail`, `fetch` and `remote-verb`.

| Command | What it does |
|---|---|
| [`lever agent spawn TEMPLATE`](#lever-agent-spawn) | Create an agent from a template and start it. |
| `lever agent list [--all]` | The templates with their counts and caps, the memory budget, and the agents ([fields](#lever-agent-list)). `--all` adds destroyed ones. |
| `lever agent tail NAME [--lines N]` | The last rows of a running agent's screen as plain text: 40 by default, at most 200. It is the agent's own text, with control characters removed. |
| `lever agent fetch NAME [-o FILE]` | A tar of the agent's `results/` directory, to standard output or a new `FILE`; also of a destroyed agent, from its archive. At most 64 MiB, 10,000 entries and 16 levels, and never a link. For a command run it includes `lever-run/output.log`. |
| `lever agent update NAME` | Put a suspended or stopped agent on the image its template names now, from its next resume, keeping its home and conversation. |
| `lever agent destroy NAME --force [--stop] [--no-backup]` | Back up the conversation, revoke the name for good, archive, remove or keep the workspace as `on_destroy` says, and delete the record. A running agent needs `--stop`. A destroy that fails midway leaves it `destroying`, with no authority: run it again. |
| `lever agent archives` | What destroyed agents left, and whether it can be restored. |
| [`lever agent restore ARCHIVE`](#lever-agent-restore) | Spawn a new agent from a destroyed one's archive. |
| `lever agent archive-delete NAME --force` | Delete one archive for good. |
| `lever agent gc [--older D] (--force \| --dry-run)` | Delete the archives, backups and records of agents destroyed at least `D` ago (default `30d`). Their names stay revoked. |
| `lever agent rebind NAME --force` | Accept a workspace whose filesystem got a new id, after a restored snapshot for example ("its filesystem's id changed"). Check first that the directory is the agent's own. |
| [`lever agent remote-verb`](#lever-agent-remote-verb) | The forced command of an ssh key, for a caller on another machine. |

#### `lever agent spawn`

| Flag | Meaning |
|---|---|
| `--task-file F` | The task, as `lever worker start --task-file`. |
| `--label L` | A title shown in lists, at most 60 printable characters. |
| `--memory SIZE` | One of the template's `memory_sizes`; default its `resources.memory`. |
| `--budget TOKENS` | The most tokens it may use, within the template's `max_budget`, which is the default. |
| `--obtain TOOL.OP,...` | Only these of the template's `obtain` grants, or `none`. Without it, all. `delegate` grants are not narrowed, and the model grant is always kept. |
| `--input NAME` | Copy this directory of the template's `input_root` to `/workspace/input` ([an input](/operations/#giving-an-agent-an-input)). |

The broker picks the name and prints it. A start that fails is undone. A template of `kind: command`
starts a [command run](/operations/#command-runs) and takes no `--task-file` or `--obtain`.

`--json` gives the new agent's `name`, `template`, `label`, `memory`, `input`, `egress` and `phase`.

#### `lever agent restore`

Takes `--template T`, `--label L`, `--memory SIZE`, `--task-file F` and `--continue`. It spawns under a
new name, with a spawn's caps and only its template's grants, and copies the old workspace in. The
old transcripts go to `.lever/conversation/ARCHIVE/`, and the new agent is told to read them. With
`--continue` it goes on with the old conversation itself instead; not with another `--template`.

Restored into another template, the old agent's own configuration (`.claude`, `.mcp.json`,
`CLAUDE.md`, `.envrc`, `.git` and the like, at any depth) is left out, since its hooks would run with
the new template's grants; so no git repository comes along. Links that leave the workspace are
skipped and counted. An archive past 200,000 entries, 8 GiB or 256 levels, or with an unsafe path, is
refused (`archive-refused`). The archive stays.

#### `lever agent list`

`--json` prints `templates`, `agents` and `memory` (`budget_bytes`, `used_bytes`, `free_bytes`; absent
with no budget). Fields that need a word:

| Field | Meaning |
|---|---|
| `state` | `spawning`, `active`, `destroying` or `destroyed`. An agent marked `template gone` can only be destroyed. |
| `egress` | A template's: `closed` or `open`. An agent's also `unproven`, as in [`lever worker list`](#lever-worker-list). |
| `memory_sizes`, `memory_default`, `takes_input`, `max_budget` | What a spawn from the template may choose. |
| `memory`, `memory_bytes`, `budget`, `budget_used`, `input`, `obtain` | What the agent was spawned with, and the tokens used. |
| `deadline`, `on_deadline` | From the template's `max_runtime`. |
| `waiting_since` | Since when it waits at its prompt, by its own report. |
| `report` | `true` for a live agent once `results/report.json` is a regular file. |
| `queued_messages` | The messages waiting for it. |
| `end_state`, `limit_bytes` | `"oom"` and the limit, when the memory limit killed its container. |
| `kind`, `run` | For a [command run](/operations/#command-runs): `"command"`, and once it ended `{result, exit_code, ended_by, finished_at}`, with `result` `passed`, `failed` or `unknown`. |

#### `lever agent remote-verb`

`lever agent remote-verb --templates T[,T...] --as NAME [--config PATH] [--allow-attach]` is set as the
forced command of an ssh key in `authorized_keys`. The setup, what a key may do and the answers are in
[spawning over ssh](/operations/#spawning-over-ssh).

| Flag | Meaning |
|---|---|
| `--templates` | Required. The templates this key may spawn from. |
| `--as` | Required. The caller's name; its agents are recorded as spawned by `ssh:NAME`, and it reaches only those. |
| `--config` | The instance's `lever.yaml`. |
| `--allow-attach` | Let the key attach a terminal to the agents it spawned. Its entry needs `pty`, and the client `ssh -t`. |

The caller sends one of:

```text
spawn TEMPLATE [--memory SIZE] [--budget TOKENS] [--obtain TOOL.OP,...] [--input NAME] [LABEL...]   # the task on stdin
list [--json]
suspend NAME
resume NAME
update NAME
destroy NAME [--stop]
tail NAME [--lines N]
fetch NAME
attach NAME [--detach-others]
archives [--json]
restore NAME [--memory SIZE] [LABEL...]
archive-delete NAME
usage [--since WHEN]
health
```

Options come in this order, before the label. Each answer is one JSON line, but for what `tail`,
`fetch` and `attach` print. At most 4 commands run at once per key, for 10 minutes each (an attach is
not bounded), and a key spawns at most 4 agents a minute and 200 a day.

### Exit codes

`0` is success and `1` any other error. Never branch on the error text, which can quote a phase or a
path. These are for `lever` outside the `worker`, `agent` and `msg` verbs:

| Code | Meaning |
|---|---|
| `2` | `lever usage` and some `lever identity` commands: a flag value or a combination of flags is not valid. |
| `3` | The manager did not start or resume. Its record and conversation are kept: run `lever start` again, and `lever doctor` for the cause. `lever tree snapshot`: the snapshot is incomplete. |
| `5` | `lever conversation new`: the manager is in the middle of a turn. Nothing changed. |
| `6` | Another command holds the [lifecycle lock](/operations/#the-lifecycle-lock). Nothing changed. |
| `75` | `lever tree`: another snapshot runs, or the store's lock is busy. |

`lever attach` and `lever tree lock` exit with the status of what they ran.

### `lever worker` exit codes

For `lever worker`, `lever agent` and `lever msg`. `--json` gives the same code as `exit`, and the
broker's `reason`. Reason names are stable: new ones may be added, none is renamed.

| Code | Reasons | Meaning |
|---|---|---|
| `0` | | Done, or it already was. |
| `3` | `not-live`, `runtime-error`, `backup-failed`, `jail-rules-missing` | It ran but failed: the agent did not come live, or a runtime step failed. The record is kept. Try again, then `lever doctor`. For `jail-rules-missing` the VM has restarted: run `lever start`. A first start or spawn leaves no record. |
| `4` | `hub-refused` | The agent was already running, so the task was not given to it. Send the task as a message. |
| `8` | `no-record` | The worker has no record: `lever worker start NAME`. For `watch`: its record is gone or was replaced. |
| `9` | `not-running`, `no-record`, `queue-full` | `lever msg send` only: nothing was sent or queued. |
| `10` | see below | Refused for a reason that does not pass by itself. Fix the cause. |
| `11` | `no-operator-socket`, `runtime-unavailable` | No broker answers (run `lever start`), or the state directory is inside the tree. |
| `12` | `not-stopped`, `not-suspended`, `running` | The agent must be down first. Nothing changed. |
| `75` | `busy`, `worker-cap`, `template-busy`, `template-full`, `memory-busy`, `rate-limited`, `messages-queued` | Not now. Try again later, or free a place or some memory. |
| `1` | anything else | Any other error. |

The reasons of code `10`:

| About | Reasons |
|---|---|
| The name | `not-a-worker`, `not-orphan`, `not-spawned`, `not-yours`, `no-template`, `revoked`, `no-force` |
| The task or a file | `task-file`, `bad-task`, `task-too-long`, `task-fixed`, `config-file` |
| The workspace and image | `workspace-unsafe`, `workspace-missing`, `shared-access`, `image-unqualified`, `image-not-loaded`, `image-outdated` ([built for another Jail ABI](/operations/#moving-a-long-lived-agent-to-a-new-image)) |
| Sessions | `sessions-off`, `bad-session`, `no-session`, `active-session`, `session-limit`, `session-total`, `session-too-large`, `session-unsaveable`, `stopped` |
| A spawn | `bad-label`, `bad-memory`, `bad-budget`, `bad-obtain`, `bad-input`, `past-deadline`, `command-run` (not for a [command run](/operations/#command-runs)) |
| Archives and results | `no-archive`, `archive-refused`, `no-results`, `results-too-large` |
| Over ssh | `bad-request`, `attach-not-allowed` |

A program that talks to the operator socket itself finds the reason in the `X-Lever-Reason` header,
and the phase, when a refusal depends on it, in `X-Lever-Phase`.

### Operator directives

An action you sign, delivered to one agent and verified by the broker. Setup and use are in the
[guide](/operator-directives/); the keys are in [`operator`](/reference/config/#operator).

| Command | What it does |
|---|---|
| `lever directive send <agent> (--instruction TEXT \| --action JSON) [--expires DUR] [--not-before RFC3339] [--key PATH] [CONFIG]` | Print the exact statement, sign it and submit it. `<agent>` is the app's name or `manager`, or a worker. `--expires` defaults to `operator.directive_expiry`, and `--not-before` may be at most 2 minutes ahead. Fails when the agent is not running or the notice does not reach it. |
| `lever directive list [--state active\|consumed\|revoked\|invalidated\|expired] [--key PATH] [CONFIG]` | List directives and their state. |
| `lever directive revoke <id> [--key PATH] [CONFIG]` | Revoke one. |
| `lever directive selftest [--key PATH] [CONFIG]` | Sign and verify a test directive, to find a misconfiguration early. |

### Remote access

The chat page behind your authenticating front. See the [guide](/remote-access/) and
[`remote`](/reference/config/#remote).

| Command | What it does |
|---|---|
| `lever remote status [CONFIG]` | Whether the proxy runs, its URL and identity header, warnings, and the `tailscale serve` command to run. |
| `lever remote serve [CONFIG]` | Run the proxy in the foreground, for debugging. `start` and `apply` run it for you. |

### Chat and identity

See [the chat system](/chat-server/) for what these are for.

| Command | What it does |
|---|---|
| `lever hub serve [CONFIG]` | Run a [hub](/hub/) in the foreground, for a service manager. Refuses root. SIGTERM stops it. |
| `lever identity show [--hub \| --server] [CONFIG]` | This instance's card and fingerprint. `--hub` prints the `chat.instances` entry another instance needs to join its rooms; `--server`, on a hub, the chat server's card. |
| `lever identity card [--server] [CONFIG]` | The card alone, to give to a hub or another instance. It holds no secret. |
| `lever identity check FILE` | Print what a card says, with its fingerprint. |
| `lever identity rotate [--forget \| --server] [CONFIG]` | Make a new key for the same identity. Every instance that pins this one must then pin the new fingerprint. `--forget`, for a leaked key, also drops the messages the old one signed. `--server` rotates a hub's chat server key. See [rotation](/chat-server/#rotation). |
| `lever identity new [--force] [CONFIG]` | Make a new identity, for a copied state directory. Its rooms are new. Replacing this directory's own identity needs `--force`. |
| `lever identity keep [CONFIG]` | Keep the identity after [moving or restoring](/chat-server/#a-moved-or-copied-state-directory) the state directory. |
| `lever identity records [--diff] [--room ID]... [--all [--yes]] [--accept-server \| --keep-local] [--force] [CONFIG]` | After a restore, show where the chat server's room records differ from the local ones (`--diff`, the default), and choose which to keep. Read [records after a restore](/chat-server/#records-after-a-restore) first. |
| `lever identity pins [--forget INSTANCE] [CONFIG]` | The keys ever pinned for other instances ([pin history](/chat-server/#pin-history)). `--forget` drops an instance's old ones. |

`rotate`, `new`, `keep`, `records` and `pins --forget` need the instance stopped (`lever stop`; on a
hub, its service).

## `lever-manager` — in-jail orchestration

The manager agent runs it inside its container. The broker authenticates every call and checks it
against the config: the manager reaches only the declared workers and the agents it spawned. Workers
have it too, for `msg` and `version`.

| Command | What it does |
|---|---|
| `lever-manager agent list` | The workers and their phases. |
| `lever-manager agent start NAME [--task "…"]` | Start a worker that has **no** record, on this task (default `Read your context, then begin.`), and wait until it is live. An existing worker is refused (409): resume it, message it, or recycle it. |
| `lever-manager agent resume NAME` | Resume a worker, and wait until it is live. After a suspend it continues its conversation, after a stop it starts a new one. |
| `lever-manager agent suspend NAME`, `agent stop NAME` | Take a worker down, keeping its record and home. |
| `lever-manager agent recycle NAME [--task "…"]` | Discard the record and conversation of a [`recyclable`](/reference/config/#workers) worker that is down, and start it fresh on a new task. Its workspace is kept. At most once a minute per worker. |
| `lever-manager agent spawn TEMPLATE [--task "…"] [--label L] [--memory SIZE]` | Spawn from a template that lists `manager` in `spawners`: at most 4 a minute and 200 a day. |
| `lever-manager agent spawned` | The templates it may spawn from, the memory budget, and the agents it spawned. |
| `lever-manager agent destroy NAME [--stop]` | Destroy an agent it spawned, backing up its conversation. |
| `lever-manager msg send "…" --to NAME [--interrupt] [--wake]` | Message an agent it shares a [room](/reference/config/#rooms) with: `<name>`, `agent:<name>`, or `user:manager` for the manager. A message to an agent that cannot take it now is queued. Only the manager may use `--interrupt` and `--wake`. |
| `lever-manager msg recipients` | The addresses the caller may use. |
| `lever-manager msg list [--worker NAME] [--all]` | The caller's event inbox, or for the manager a worker's: statuses agents reported and what Lever saw. An unread read returns the oldest 200 unread events and marks them read; `--all` returns the newest 200. |
| `lever-manager watch --events-file PATH [--interval SECONDS]` | Append the manager's events to a file as they arrive, polling every 5 seconds by default. |
| `lever-manager version` | This binary's build and the host's, and whether they fit: `match`, `compatible` (the same Jail ABI) or `mismatch`, with the fix. `--version` prints this binary's only. |

## Inside agent containers

Every agent container also has, set up at boot:

- **`lever-capability`**, the MCP server through which an agent gets capability tokens and calls the
  broker: `request`, `delegate`, the chat and directive tools. See
  [Lever's own agent tools](/tools/#levers-own-agent-tools).
- **`lever-agent`**, which enrols the agent, renews its certificate and runs Lever's hooks. Nothing to
  run by hand, except `lever-agent version`.
