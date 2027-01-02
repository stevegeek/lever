---
title: "Config trust"
nav_order: 5.3
parent: Security model
permalink: /security-model/config-trust/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 5. The operator boundary: the config is host-side code, kept out of the mount

The host-side `lever` binary reads its config and acts on it **before the jail exists**: which host
directory to bind-mount, which host file to read as a credential, which image to run, what text to
give the manager as its task. So two things matter: **where the config comes from** (can an attacker
substitute it?) and **whether the agents it constrains can rewrite it**.

### 5.1 The config never enters the mount (no in-jail tamper → host escalation)

The instance **root** holds `lever.yaml` and the boot prompt and is **not** mounted; only a `tree:`
**subdirectory** is. `tree` is validated as a confined relative subdirectory (not `.`, not absolute,
no `..`), so it cannot be widened to `/`, `$HOME` or the root. If the config lived *inside* the
mount, a compromised agent could **rewrite the config the host trusts on the next `lever apply`** (a
`broker.tools` command of its choice, an attacker's image), and so escalate to the host.

**What sits on each side.** Operator-owned boot material (`lever.yaml`, `prompt_file`,
`instructions_file`, `image_tar`) is host-side and tamper-proof from inside the jail. Tree-resident
material (`CLAUDE.md`, the skills scaffolded by `lever init`, the working files) is inside the
agent's own blast radius: a compromised agent can rewrite its own `CLAUDE.md`, and Claude Code loads
the modified version in every later session. So **tree-resident instructions persist across
restarts**: `lever start --fresh` gives you a fresh conversation, not a fresh tree. If you suspect an
agent was prompt-injected, audit what it wrote to the tree. For boot instructions an agent cannot
alter, use `prompt_file`; the scaffolds are working material, not a trust anchor.

For the scaffold files (the SKILL.mds and `CLAUDE.md`), `lever doctor` gives a drift signal to start
that audit from: it flags content that matches neither the framework scaffold nor a baseline you
accepted with `lever init --adopt`. The baseline is recorded **host-side**
(`.lever-state/skills-adopted.json`), so an agent that rewrites its own instructions cannot re-bless
the edit. Doctor does not watch working files or scripts; it does not replace the audit.

### 5.1.1 Host-run code in the tree: `manager.read_only`

An operator may also keep code in the tree that the **host** runs (a CLI that works on the agents'
notes, scripts, hooks). Whatever the manager can write, it can turn into code that runs on the host
the next time you run it. `manager.read_only` closes that for the directories it names.

**What you must do:**

- **Edit protected directories in place; never replace the directory.** The read-only mount is bound
  to the directory that existed at the manager's last start. If the host replaces it (`rm -rf` and
  recreate, a rename-based deploy, a `git checkout` that removes and re-adds it), podman still lists
  the mount, but it covers the old directory and a write from the manager lands in the new one
  (verified on OrbStack). The protection is gone until the manager's next start. The same holds for
  a worker dir, or an entry's parent, recreated on the host.
- **Restart the manager after a change to the list** (`lever stop`, then `lever start`; the
  conversation is kept). A running manager is never changed: `lever apply` warns, and `lever doctor`'s
  *manager read-only paths* row fails, while it lacks a mount.
- **Keep out hard-linked content:** a pnpm `node_modules` (hard-linked from its store) and the
  objects of a `git clone --local` are refused.
- **Watch the scope.** It protects the entry directories, nothing else. Whatever the host code loads
  from **outside** an entry is still agent-writable and still an escalation path: a `require` or
  import path that reaches out of the entry, a `Gemfile`, `.bundle/config`, `package.json` or
  lockfile kept beside it, the tree's `.git` (hooks, `core.fsmonitor` and other config run code when
  **you** run `git` there), `mise`/`asdf`/`direnv` files a shell picks up on `cd`. Move such files
  inside an entry, or do not trust them.

**How it holds:**

- Each entry is bind-mounted **read-only over itself** in the manager container. Each directory
  between the tree root and an entry is bind-mounted read-write over itself (a *pin*): a mount point
  cannot be renamed or removed (`EBUSY`), so the manager cannot rename a parent away and create a
  writable directory at the protected host path.
- Every worker `dir` and its ancestors are **pinned** in the manager too, and must be reached through
  real directories only. Without that, the manager could swap a worker dir for a link to a protected
  directory and dispatch the worker, which mounts its dir **read-write**. The broker checks a
  worker's path again on every start and resume.
- Every entry must be a real directory reached through no symlink. Inside it, no symlink may point
  out or fail to resolve, and no file may have more than one hard link (another name for the inode
  could be writable). `lever` checks this before every create and resume of the manager, and again
  right before a create. A path that fails makes `lever start` fail, naming it.
- Comparisons fold case: on a case-insensitive host (APFS by default) `Assistant/tools` and
  `assistant/tools` are one directory. Inside the container, a case alias of a protected path reaches
  the same mounted directory: writes are refused and a rename answers `EBUSY`. This was verified on
  OrbStack; it has **not yet been verified on Lima**.
- **Each start mounts what the path names at that moment**, since podman resolves each mount source
  again, following symbolic links. So besides the host check, the runtime resolves each entry and pin
  in the guest and refuses the start unless it is exactly the planned path; and after
  `podman create`, before the container runs anything, it reads where every mount comes from in the
  guest kernel's mount table, and removes the container when one comes from elsewhere, is missing or
  is read-write where it should be read-only. A check that cannot run fails the start. The broker's
  re-enrol bounce of the manager runs the guest checks too; it resumes the stored record and never
  writes its shape.
- `lever doctor` and `lever apply` check every entry and pin of a running manager live from the guest
  side, and fail or warn when a mount covers another directory than the host has there now. A check
  that cannot run is reported as unconfirmed, never as protected.

**Lima and replaced directories.** On a Linux host (QEMU, 9p), `make test-lima-e2e` shows that the
tree mount reaches a directory by its path: after a rename-based replace of an entry, or after its
parent was removed and recreated with it, the container read the new directories and the entry was
still read-only. Other ways of replacing were not checked, and the e2e has not yet run under
vz/virtiofs (Lima on macOS): assume a host-side replace loses the protection there.

### 5.2 No walk-up discovery (no planted-parent config)

Config is resolved from the **current directory only**; there is deliberately **no walk-up**, so a
`lever.yaml` planted in a parent directory of wherever you happen to `cd` is never picked up. Run
`lever` from the instance root, or pass an explicit (trusted) path.

### 5.3 Field validation (defence in depth, even for a trusted config)

Config load refuses what does not pass these checks. The keys themselves are in the
[configuration reference](/reference/config/).

| Field | Check |
|---|---|
| `name`, worker `name` | `^[a-z0-9][a-z0-9-]{0,62}$`: it becomes the jail machine name and a shell token. A worker may not take a reserved name (`manager`, the manager's identity, or a name the audit log gives the operator or the broker). |
| `tree` | A confined relative subdirectory (not `.`, absolute or `..`), and not itself a git repository ([§4.1](/security-model/worker-isolation/)). |
| `manager.prompt_file`, `instructions_file` of any agent | A confined relative path under the root, outside the tree. |
| `image_tar`, `templates[].image_build.context` | The same, since it decides the code the agent runs. |
| `image` of any agent | A safe OCI-ref charset, plus the opt-in `security.allowed_image_registries` and `security.require_image_digest`. |
| Worker `dir`, template `dir_root` | Not absolute, no `..`; no two agents' directories overlap (case-folded). |
| `manager.read_only` | Clean ASCII relative paths inside the tree, without `$`, `~`, `:` or `,`; no duplicates, no nesting, no overlap with a worker `dir` (§5.1.1). While set, every worker `dir` is held to the same character rules, because it becomes a pin. |
| `shared_folders`, `templates[].cache` | The same path rules; disjoint from each other, from `manager.read_only` and from every agent's directory; no component `.lever`, `.lever-state` or `.lever-files` ([§4.5](/security-model/worker-isolation/#45-opt-in-shared-folders)). |
| `broker.api_key_file`, `broker.oauth_token_file` | Exactly one is required, at mode exactly 0600; checked at load, and again by the broker when it reads it ([§6](/security-model/credentials/)). |
| Host-run programs, host secrets, private host paths | Outside the tree (§5.5). |
| A supervised tool's `backend` | A literal loopback address ([§6.2](/security-model/credentials/)). |

**Standing instructions.** The contents of an `instructions_file` travel in the start file at every
container start, and `lever-agent init` writes them into Lever's managed block of the agent's
user-level `~/.claude/CLAUDE.md`. An agent that rewrites the block gets the host's text back at its
next start.

**Image archives.** An `image_tar` needs a tag-bearing `image` (a digest pin cannot be matched
against a tar's tags). The archive must carry that tag, and one image ref may come from only one
archive.

**Inside the tree, by identity.** The boot files and the state directory (`.lever-state`, beside
`lever.yaml`) count as inside the tree when their real path lies in it, or when the walk up from them
reaches the tree's own directory, compared by device and inode. So a case alias or firmlink on macOS,
and a bind mount of the tree, are seen. A directory *of* the tree bind-mounted onto a path outside it
is found on Linux 5.8 and later through `/proc/self/mountinfo`; on older Linux kernels and on macOS
it is not seen. Only the operator can make such a mount.

A path whose walk fails counts as inside. Config load refuses such a boot file and names the error. A
state directory that counts as inside turns off everything lever would keep there for agents not to
reach (the ledgers, conversation backups, workers' named sessions, push and voice models), and no
agent runs at all: the agent records would be manager-writable there, so `lever start`, `lever apply`
and the broker refuse to start the manager, and the broker answers every agent verb with an error
saying so. Keep `lever.yaml`, and so its `.lever-state` directory, outside the tree.

**A worker's named sessions are kept where it cannot reach them.** `lever worker session switch`
leaves only the active session's transcripts in the worker's home and keeps every other session in
the state directory, which no agent mounts. So text in one conversation (a reader's prompt injection)
cannot make the worker rewrite another conversation it will later continue. What a switch installs is
lever's own saved copy, unpacked as plain files and directories, and a switch deletes the per-session
state Claude keeps beside the transcripts. A switch that cannot save the session it leaves fails
closed: the worker stays suspended.

This separates the conversations' records, **not the worker**. Its workspace, its `~/.claude`
settings, `CLAUDE.md`, commands and skills, `~/.claude.json` and lever's message queue for it are
shared by all its sessions, so an instruction, a command or a script that one conversation leads it
to plant reaches the others, and one session can read what readers of another sent it. Claude Code
hooks are off for a worker unless you set `claude_settings.own_hooks`
([how](/operations/#claude-code-settings-and-the-after-compaction-note)), so one conversation cannot
plant a hook for the next; but that switch is in a file the agent can write until its next start. Use
a worker for each group of readers that must not affect the others, and give a worker that serves
untrusted readers nothing worth taking.

**Execution plumbing.** The credential value is never a command-line word: it reaches the guest on
stdin, and the errors on that path name the agent and the step, never the token. Guest `bash -c`
scripts single-quote every dynamic value (`shellSingleQuote`); the ones that do not interpolate only
compile-time constants and the run user name the guest itself reports.

### 5.4 The manager holds no worker-dispatch authority

The host-side broker owns worker lifecycle. The manager's `agent start/stop/suspend/resume` commands
(and `agent recycle`) are thin mTLS clients of the broker's `/worker/*` endpoints. Each request is
authenticated by the manager's certificate CN and authorized against the config. The manager passes a
worker **name**, never a filesystem path: the broker resolves the subdirectory and image host-side.

A compromised manager therefore cannot start an agent against an arbitrary path, widen a worker's
mount or inject a host path. What it can do:

- (re)dispatch a worker the config declares;
- spawn agents from the templates that list `manager` in `spawners`, within their caps, and drive and
  destroy the ones it spawned ([§4.6](/security-model/worker-isolation/#46-spawned-agents));
- for a worker the operator marked `recyclable: true`, discard that worker's record and conversation
  (never its workspace; never while it runs; at most once a minute per worker). Without that key only
  the operator's `lever worker purge` deletes a worker record.

**Host daemons keep the config they started with.** The broker and the remote proxy read the config
once, at start. `lever apply` compares a host-side stamp of the lever version and config each one
runs with the current config, and restarts the daemon on a difference. Until then a config edit has
no effect on them; `lever doctor` names a stale one where a row covers the key (for example
`agent messages`).

### 5.5 Host-run programs and host secrets

A program the host runs from inside the tree runs agent code outside the jail, and a secret the host
reads from there is readable and replaceable by the agent. Config load refuses these paths when they
resolve inside `tree`:

| Kind | Paths | Under a `manager.read_only` entry |
|---|---|---|
| Secret or trust anchor | `broker.api_key_file`, `broker.oauth_token_file`, `operator.signing_key`, `operator.allowed_signers`; in any supervised tool's `command`, the value of `-app-key`, `-token-file` and `-state` | Still refused: the manager could **read** it |
| Private host path | `chat.server.card`, `chat.instances[].card`, `chat.hooks[].socket`, `remote.voice.socket` and `remote.voice.speak_socket`; the `-models`, `-dictate-socket` and `-speak-socket` of a whisper or tts tool | Still refused: an agent could replace or reach it |
| Program outside the tree | the `-server` of a `lever-tool-whisper` or `lever-tool-tts` command | Still refused |
| Program | a tool `command`'s program and the code it hands an interpreter (below) | Allowed, when reached through no symbolic link inside the tree and in no worker `dir`. A `shared_folders` entry never excuses one |

**This is a best-effort guard, not a sandbox. For your own tool, keep its secrets and the programs it
runs outside the tree yourself.** Lever cannot know what an unknown flag's value is: a secret, a
program, or a data file the agent is meant to edit. It checks the command itself, the flags above and
interpreter scripts, and no other flag or argument.

What it reads as the program:

- the program itself when given as a path (a bare name is looked up on the supervisor's fixed
  `PATH`), also behind `env` and behind the wrappers `nice`, `nohup`, `setsid`, `timeout`, `stdbuf`,
  `ionice`, `taskset` and `uv run`, nested in any order;
- for `uv run`, its script and the values of its options that name code (`--with`, `--project`,
  `--directory`, `--index`, `--env-file`, `--python` and the like);
- for an interpreter (`python`, `pypy`, `ruby`, `node`, `nodejs`, `perl`, `sh`, `bash`, `dash`, `zsh`,
  `deno`, `bun`, with or without a version suffix): the script, the value of every leading flag that
  takes one or loads code, and the paths in inline code (`python -c`, `node -e`, `sh -c`).

What it refuses outright, since a flag hidden in it would escape the checks: an `env` form or a
wrapper option lever cannot read as the program itself does, a wrapper with no command, a path
written with a `..` component, and a path it cannot inspect.

What it does **not** check:

- what other wrappers run (`chrt`, `time`, `flock`, `sudo`, `systemd-run` and the like): their first
  argument is taken as the program;
- **a module named with `python -m`**: its name is not resolved to a file. The tool's working
  directory is the instance root, so `-m` can import a module from the tree. Name the script's path
  instead;
- `UV_*` variables an `env` prefix sets, and where a bare command after `uv run` resolves (the
  project's virtual environment);
- what follows an interpreter's script, and a value-taking interpreter flag missing from lever's
  table: its value is read as the script and hides the real one;
- what the program itself loads.

The `-server`, `-models` and socket flags are read only in a whisper or tts tool's command: one whose
program has that base name, or that takes `-dictate-socket` or `-speak-socket`, so a renamed binary
keeps the checks. For those tools config load also checks `-tree`, the bounds of their other flags
and, for whisper, that the jail cannot reach `-whisper-port`; see the
[whisper](/whisper-tool/) and [tts](/tts-tool/) guides. `lever-tool-github`, `lever-tool-whisper` and
`lever-tool-tts` refuse such paths inside their `-tree` on their own as well.

Paths are followed one component at a time, as the kernel does, and the tree, the `read_only` entries
and the worker dirs are recognised by identity, not by spelling. So a case alias, a link at the
instance root that points into the tree, and a link inside the tree that points out (an agent can
repoint it) are all caught. Relative paths resolve against the instance root, which is every
supervised tool's working directory. The error names the key, the path and the fix.

**A tool under `manager.read_only` waits for the mount.** Such a program is safe only while the
running manager carries the read-only mount (§5.1.1), so the broker does not start the tool until it
has:

- read the manager container's configured mounts and found the whole `read_only` plan in place
  (entries read-only, their parents and the worker dirs pinned);
- checked the running container from the guest side, without running any program inside it: the
  kernel's mount table for the container's process must list every planned directory as a mount
  point, the entries read-only, each coming from the tree directory at its place, and the device and
  inode at the guest path and inside the container must match. So a directory renamed away, or
  replaced on the host, is caught;
- checked that the container's process is in the mount and user namespaces the container runtime
  created, so that an agent cannot show a staged view from namespaces of its own.

It fails closed: no container yet, a stopped manager, a foreign namespace, or anything it cannot read
or parse holds the tool back. It asks again every 30 seconds and writes the reason into the tool's log
once per reason; the reasons are fixed text, never container output. `lever apply` names the held
tools when it keeps or resumes a manager that lacks the mounts. The fix is `lever stop`, then
`lever start`. A manager that lacked the mounts could already have rewritten the program: check it
before you trust it again.

`make test-lima-e2e` runs this check against real containers in a Lima guest, on a Linux host (QEMU,
9p) so far, not yet under vz/virtiofs. The namespace ownership it relies on has not been checked in
OrbStack's guest.

### 5.6 Residual

Image **registry allowlist** and **digest pinning** are opt-in `security:` policy (§5.3): enable them
to bound *which* registry an image comes from and to require immutable images. The dominant in-jail
risk is [§8](/security-model/compromise/) (open-egress exfiltration), narrowed by `egress: closed`.
