---
title: Configuration
nav_order: 1
---
# Config reference, `lever.yaml`

One file, **`lever.yaml`**, describes a Lever instance: the manager agent, the workers it
orchestrates, the jail around them and the broker beside them.

It lives at the **instance root**, which is **not** mounted into the jail. Only the `tree:`
**subdirectory** is, so no agent can rewrite the config the host trusts.

Run `lever` from the instance root, or pass the config's path. Lever never searches parent
directories for a config ([security model §5](/security-model/config-trust/)).

## Layout

```
my-instance/             <- instance root: run `lever` here; NOT mounted
  lever.yaml             <- the config
  prompt.md              <- boot prompt (host-only)
  workspace/             <- tree: the bind-mounted subdir (agents edit this)
    workers/...
  .lever-state/          <- Lever's records, keys and logs (host-only)
```

## Minimal config

The broker pays for every agent's model calls, so it needs a Console key:

```yaml
name: myapp
backend: orbstack
tree: workspace
manager:
  image: lever.local/lever-claude
broker:
  api_key_file: ~/.secrets/anthropic-key   # 0600
```

or your Claude subscription's OAuth token, from `claude setup-token`:

```yaml
name: myapp
backend: orbstack
tree: workspace
manager:
  image: lever.local/lever-claude
broker:
  oauth_token_file: ~/.config/lever/oauth-token    # 0600
```

Either stays on the host; no container holds it.

## Providing the Console key

`api_key_file` holds an **Anthropic Console key** (`sk-ant-...`), created at
[console.anthropic.com](https://console.anthropic.com) → API Keys. It is billed per token, and is
not the Claude subscription's OAuth token.

**Local host.** Write it at `0600` without it touching your shell history or a command line:

```sh
umask 077 && mkdir -p ~/.secrets
read -rs key && printf '%s' "$key" > ~/.secrets/anthropic-key && unset key
```

**Remote host.** Pipe it over `ssh`:

```sh
pbpaste | ssh user@remote-host 'umask 077; mkdir -p ~/.secrets; cat > ~/.secrets/anthropic-key'
```

Swap `pbpaste` for whatever puts the key on your local pipe, such as a password manager's CLI.

**Rotation.** Overwrite the file, keep it `0600`, and run `lever reload`: the broker reads this key
once, when it starts.

## Full example

```yaml
name: assistant                      # instance identity -> jail machine "lever-assistant"
backend: orbstack                    # containment backend
tree: workspace                      # bind-mounted SUBDIR (the root is not mounted)
egress: closed                       # seal the jail to the broker only
manager:
  image: lever.local/lever-claude
  # image_tar: images/lever-claude.tar   # ship the image as a docker archive; no docker on the host
  model: claude-opus-5-5             # passed to `claude --model` (unset: claude-opus-5-6)
  prompt_file: prompt.md             # boot task (first user turn; keep it short)
  instructions_file: manual.md       # standing instructions -> the agent's user-level CLAUDE.md
  read_only: [tools]                 # tree dirs the manager sees read-only (code the host also runs)
  claude_settings:
    auto_compact_window: 400000      # tokens at which Claude Code compacts
  after_compact_note: Re-read NOTES.md and the open cards before you go on.
  daily_reset: "06:30"               # a new conversation once a day at this host-local time
  # resources: { memory: 3GiB, cpu: "2" }   # container limits; cpu: none = no CPU limit
  allow_ports: [3901]                # host ports the jail may reach directly; never a brokered tool's port
broker:
  api_key_file: ~/.secrets/anthropic-key   # 0600
  # max_running_workers: 2           # refuse a worker start past 2 running workers
  # memory_budget: 20GiB             # default: memory less the manager and 1GiB
  tools:
    - name: db
      command: [lever-tool-db]       # supervised subprocess the broker proxies to
      backend: 127.0.0.1:3201        # loopback address it listens on
      operations:
        - { name: read, params: [query, table] }  # params: a capability may be limited on these keys only
      allowed_values:
        table: [users, orders]       # a db capability may only be pinned to these tables
workers:
  - name: scratch
    dir: workers/scratch             # relative to tree
    # image: <ref>                   # default: manager.image
    # model: <id>                    # default: manager.model
    # resources: { memory: 1536MiB, cpu: "1" }
    # task_file: tasks/scratch.md    # the task of an operator's fresh start; outside the tree
    # autostart: true                # `lever start` brings it up after the manager
    obtain:
      - { tool: db, op: read }       # this worker may obtain db/read capabilities
shared_folders:
  - path: shared/reference           # a tree folder, outside every worker dir
    writers: [scratch]               # mounts it read-write at /shared/reference
    readers: ["*"]                   # every other worker mounts it read-only
security:
  allowed_image_registries: [lever.local]
  require_image_digest: false
```

## Keys

An unknown key is refused at load by name and, where known, line. At the top level a key that
starts with `x-` is ignored: a place for YAML anchors that other keys merge in (`<<:`).

**When a change applies.** `lever reload` restarts the broker, which reads the config only then;
`lever apply` restarts it when a setting it uses changed. The manager takes its settings at its next
start (`lever stop && lever start`, on the same conversation). A worker's or spawned agent's image,
model, mounts and limits are fixed when its record is created, so a change waits for a fresh start
(`lever worker recycle`, or `lever worker purge` and a new start). See
[changing config on a running instance](/operations/#changing-config-on-a-running-instance).

**Sizes and durations.** Memory and disk sizes are `1536MiB`, `3GiB`; durations are Go's `90s`,
`10m`, `24h`.

### Top level

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | Instance identity: the jail machine is `lever-<name>` and the manager's agent name is `<name>`. Must match `^[a-z0-9][a-z0-9-]{0,62}$`. |
| `description` | string | no | `""` | A line about the instance, at most 500 characters, with no control or hidden character. It goes on the [identity card](/chat-server/#the-identity-card), which other instances' operators see, and decides nothing. |
| `backend` | string | **yes** | - | The jail substrate: `orbstack` or `lima`. See [containment backends](/reference/backends/). |
| `tree` | path | **yes** | - | The subdirectory of the instance root that is bind-mounted **in place** into the jail. Not `.`, absolute, or with `..`. It may not itself be a git repository (a `.git` directly in it is refused); a tree inside a larger repository is fine. |
| `manager` | object | **yes** | - | [The manager agent](#manager). |
| `workers` | list | no | `[]` | [Fixed agents the manager orchestrates](#workers). |
| `templates` | list | no | `[]` | [Shapes of agents spawned at runtime](#templates) and destroyed when done. |
| `templates_dir` | path | no | - | A directory with more templates, one per `*.yaml` file ([below](#templates_dir)). |
| `rooms` | list | no | `[]` | [Who may message whom](#rooms), beyond each worker and the manager. |
| `chat` | object | no | `server: local` | [Where the instance's chat is kept](#chat), and which instances it trusts. |
| `hub` | object | no | - | `hub: {}` makes this config a [hub](#hub) with no jail. Most keys here are then refused, the required ones included. |
| `shared_folders` | list | no | `[]` | [Tree folders several agents mount](#shared_folders) at `/shared/<name>`. |
| `egress` | enum | no | `open` | The jail's outbound network. `open`: the public internet is reachable, the LAN and host ports that are not allowed are dropped. `closed`: the jail reaches only the broker and `manager.allow_ports`, and the broker refuses model requests that would have the API reach out (server-side tools, `mcp_servers`, sources by URL). One worker or template can be [closed in an open instance](#templates). See [security model §2.2](/security-model/jail/). |
| `broker` | object | no | - | [The host-side broker](#broker): who pays for the model, and the brokered tools. |
| `security` | object | no | - | [Image policy](#security): registry allowlist and digest pinning. |
| `operator` | object | no | - | [Operator directives](#operator). Unset: off. |
| `remote` | object | no | - | [The chat page and its front](#remote). Unset: off. |
| `tree_backup` | object | no | - | [Snapshots of the tree](#tree_backup) on the host. Unset: off. |
| `status_line` | bool | no | `true` | [Lever's Claude Code status line](/operations/#the-status-line) in every agent. `false` turns it off and lets an agent's own `statusLine` apply. Applied at each agent's next start. |
| `disk` | string | no | `24GiB` | **Lima only.** Guest disk size. Applied only when the VM is created; to resize one, use `limactl disk resize` or recreate it. OrbStack ignores it. |
| `nested_virt` | bool | no | `false` | **Lima on an x86_64 (Intel/AMD) Linux host only.** The manager container gets `/dev/kvm`, so the manager can run KVM guests (e.g. Lima, to test lever itself) inside its container. Workers do not get the device. Apply refuses on a host that is not x86_64, or when the host's KVM `nested` module parameter (`kvm_intel`/`kvm_amd`) is off, and installs a udev rule (`/dev/kvm` mode 0666 in the guest). lever passes the device to the manager's `podman run` as a bind of the guest's `/dev/kvm` to `/dev/kvm` in the container (the path is a constant, never read from the config or the record). Before each start lever checks in the guest that `/dev/kvm` is a character device reached through no symbolic link, and refuses the start otherwise. The jail VM must be created with it (create-time `vmOpts.qemu.cpuType: host`); an existing VM without `/dev/kvm` needs a recreate (`lever conversation backup`, `lever destroy`, `lever start`, `lever conversation restore`). The setting is applied at the manager's next start: `lever stop && lever start` gives it the device or takes it away, on the same conversation. A running manager keeps what it started with, and apply warns. Turning it off removes the udev rule and sets the device back to mode 0660. Doctor row *nested virt*. **Security:** exposes the host kernel's nested-virtualization code to the jail guest, and the manager's `/dev/kvm` ioctl surface to the guest kernel; use it only for dev instances and keep the host kernel patched. Rejected on OrbStack and on darwin. |
| `cpus` | int | no | Lima default | **Lima only.** Guest vCPUs, 1 to 256. Applied only when the VM is created; apply warns when an existing VM differs. |
| `memory` | string | no | Lima default | **Lima only.** Guest memory, at least 2GiB. Applied only when the VM is created; apply warns when an existing VM differs. An agent that could never fit (its limit, the manager's and 1GiB for the guest together above this) is refused at load. |
| `host_swap` | bool | no | `false` | **Lima on a Linux host.** `false` keeps the host from swapping the VM's memory out, where the host allows it. `true` lets it, without the warning. Applied when the VM starts. See [keeping the VM out of host swap](/operations/#keeping-the-vm-out-of-host-swap) for the conditions and the trade-off. |
| `guest_kernel` | enum | no | `hwe` with `nested_virt`, else `ga` | **Lima only.** `hwe` installs Ubuntu's hardware-enablement kernel for the guest's release; `ga` installs nothing. Going back to `ga` does not remove an installed HWE kernel. A new kernel waits for a reboot of the VM. See [the guest kernel](/operations/#the-guest-kernel). |
| `guest_profile` | enum | no | `standard` | **Lima only.** `small` trims the guest for a small host ([below](#guest_profile)). Applied at every apply and start. |

The Lima-only keys other than `disk` are refused on OrbStack.

#### `templates_dir`

For a deploy that ships templates without editing `lever.yaml`. It is a relative path inside the
instance root and **outside `tree`**; neither it nor a file in it may be a link. Each `*.yaml` file
holds one template with the keys of a [`templates:`](#templates) entry. Names that start with a dot
are skipped, and any other file refuses the load. At most 100 files of 64 KiB, one YAML document
each. Names, prefixes and `dir_root`s must be unique across `lever.yaml` and the directory, and an
`instructions_file` is relative to the instance root.

The manager mounts a new template's `dir_root` when it starts, so run `lever stop` and `lever start`
after adding one. Until then a spawn from it is refused (`shared-access`).

#### `guest_profile`

`small` disables the guest units a jail never uses (snapd, unattended-upgrades, the apt timers,
multipathd, ModemManager) and adds zram swap of half the guest's memory, so a short memory spike
swaps instead of the OOM killer taking an agent. Lever records which units it disabled; going back to
`standard` enables exactly those again and removes the swap.

**Security trade-off:** with the apt timers off, the guest, which is the containment boundary, no
longer installs security updates by itself. Update it yourself (`limactl shell lever-<name> sudo
apt-get upgrade`). Recreating the VM does not do it: a new VM boots the cloud image this Lever
release pins. See [system requirements and sizing](/getting-started/requirements/).

### `manager`

Every key here is applied at the manager's next start, on the same conversation, unless its row says
otherwise.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `image` | string | **in practice** | - | The manager's container image, and the default for workers and templates. Without one no agent starts. See [image names](#image-names). |
| `image_tar` | path | no | - | A docker archive (`docker save`) that ships `image`, so the host needs no docker ([guide](/operations/#deploying-an-image-as-an-archive)). It must carry `image`'s tag, and `image` may not be pinned by digest. Kept [outside the tree](#files-kept-outside-the-tree). |
| `model` | string | no | `claude-opus-5-6` | Passed to `claude --model` as written: a model ID or a name Claude Code accepts. Also the default for workers and templates. |
| `prompt_file` | path | no | - | The manager's boot task, its **first user turn**, sent only when it starts a fresh session. Unset: Claude waits at its prompt. At most 96 KiB, and not beginning like a flag (`-x`, `--x`). Kept outside the tree. |
| `instructions_file` | path | no | - | The manager's **standing instructions**: who it is and how it works. Written at every start as a managed block in the agent's user-level `~/.claude/CLAUDE.md`, beside any project `CLAUDE.md`. At most 512 KiB, not beginning with `file://`. Kept outside the tree. |
| `read_only` | list of path | no | `[]` | Tree directories the manager sees **read-only** ([below](#managerread_only)). |
| `claude_settings` | map | no | `{}` | [Claude Code settings](#claude_settings-and-after_compact_note) Lever delivers. |
| `after_compact_note` | string | no | - | One line, at most 300 bytes with no control or format character, that the agent receives after each compaction. Use it to say what to re-read. |
| `daily_reset` | string | no | - (off) | `HH:MM`, 24-hour, host local time; quote it. The broker starts the manager on a new conversation once a day at that time, backup first, without interrupting a turn. Read when the broker starts. See [a new conversation every day](/operations/#a-new-conversation-every-day). |
| `resources` | map | no | 2 CPUs, no memory limit | The container's [limits](#resources). |
| `even_more_dangerously_skip_permissions` | bool | no | `false` | Lets Claude Code delete a critical path (`~`, `/workspace`, a mounted folder) without the confirmation it otherwise still asks for. That prompt can stall an agent nobody watches. |
| `allow_ports` | list of int | no | `[]` | Host loopback ports the jail may reach directly, at the host alias (`host.orb.internal` on OrbStack, `host.lima.internal` on Lima). **Only the egress rules stand between an agent and what listens there.** 1 to 65535. Refused: the broker's admin port, the remote proxy's port, and a brokered tool's own port, since the jail would reach it past the broker. |
| `obtain` | list of [grant](#grants-obtain-and-delegate) | no | `[]` | Capabilities the manager may obtain for itself. |
| `delegate` | list of [grant](#grants-obtain-and-delegate) | no | `[]` | Capabilities it may mint for another agent. |
| `agent_messages.max_open` | int | no | `remote.agent_messages.max_open` | The manager's own limit, 1 to 10, on unanswered messages it starts to one contact ([`remote`](#remote)). Read when the broker starts. |

#### Image names

An image name with no tag gets the host's architecture as its tag: `lever.local/lever-claude` is
`lever.local/lever-claude:arm64` or `:amd64`, the tag `make lever-image` gives it. A name with no
registry host runs as `lever.local/<name>`. Agents run with `--pull=never`, so only an image Lever
loaded into the jail can run. Two configured images may not end up with one name: `x:1`,
`docker.io/library/x:1` and `lever.local/x:1` are the same one.

`lever start` and `lever apply` load each distinct image, from its `image_tar` when it has one, else
from the host's docker. To build the image, see [install](/getting-started/install/).

#### Files kept outside the tree

`prompt_file`, `instructions_file`, `image_tar` and `task_file` are relative paths inside the
instance root (no `..`, not absolute), and are refused at load when they resolve inside `tree`: an
agent could otherwise rewrite what it, or another agent, is started with.

#### `resources`

`memory` is at least `512MiB`, and no more than the top-level `memory` when that is set. `cpu` is
cores (`1`, `1.5`), millicores (`500m`), or `none` for no CPU limit, and no more than
`cpus` when that is set.

Unset, `cpu` is 2 CPUs, which is not the same as `none`, and `memory` has no limit. Past the memory
limit the kernel kills a process in that container only. Where the guest has swap (`guest_profile:
small`), a container may use up to as much again in swap first. Set `memory` for a manager that runs
heavy builds or `nested_virt`: see
[capping a manager](/getting-started/requirements/#cap-a-manager-that-runs-heavy-work).

#### `manager.read_only`

The manager mounts the whole tree read-write. Code there that the **host** also runs (an operator
CLI, scripts) could be rewritten by an agent and run on the host the next time you use it. Put such
code under a `read_only` entry.

- **What an entry may be.** A clean ASCII path relative to `tree` (no `..`, `./`, trailing slash or
  `.`, and none of `$ ~ : ,`). No entry inside another, and no worker `dir`, template `dir_root` or
  shared folder that equals, contains or lies inside one. Paths are compared without case.
- **What the directory must be.** A real directory reached through no symbolic link, with no link
  that leads out of it and no file with more than one hard link. That excludes a pnpm `node_modules`
  and the objects of a `git clone --local`. `lever start` refuses to start the manager otherwise, and
  names the path.
- **It protects the entry only.** What the host code loads from outside it (a `Gemfile` beside it, the
  tree's `.git` hooks when you run `git` there, `mise` or `asdf` files) is still agent-writable. Move
  it inside the entry or do not trust it.
- **Edit the directory in place; never replace it** (`rm -rf` and recreate, a rename deploy, a
  `git checkout` that removes it). The mount can stay on the old directory, and the manager can then
  write the new one until its next start. The same goes for worker dirs and the entry's parents.
- **Worker dirs are pinned too.** While `read_only`, `shared_folders` or `templates` is set, the
  manager cannot rename or replace a worker's or template's directory, and adding one needs a restart
  of the manager.

Lever checks the mounts from the guest at every start and fails the start on a mismatch. `lever
doctor`'s *manager read-only paths* row checks the running manager. The mechanism, what was verified
on which backend, and the limits are in
[security model §5.1.1](/security-model/config-trust/#511-host-run-code-in-the-tree-managerread_only).

#### `claude_settings` and `after_compact_note`

| Key | Type | Default | Meaning |
|---|---|---|---|
| `claude_settings.auto_compact_window` | int | Claude Code's | The context size, in tokens, at which the session compacts: 100000 to 1000000. |
| `claude_settings.own_hooks` | bool | `true` for the manager, `false` for a worker or template | Whether the agent runs its own Claude Code hooks (from its settings, project or plugins) beside Lever's. `false` also makes Claude Code refuse `/goal`. |

Both settings are delivered at every start, resumes included, so a change never needs a fresh record.
They are a configuration aid, not a boundary: the agent can change them during a session. See
[Claude Code settings](/operations/#claude-code-settings-and-the-after-compaction-note).

#### Grants: `obtain` and `delegate`

Every agent may always obtain `{tool: llm, op: generate}`; you do not list it.

| Key | Type | Meaning |
|---|---|---|
| `tool` | string | A name in `broker.tools`. |
| `op` | string | One of the tool's `operations`, or `"*"` for a `gate: coarse` tool. |
| `values` | map of lists | `obtain` only, optional. Limits the tokens the agent can mint: each must carry every key listed here, with one of its values. At most 8 keys, 64 values a key and 256 bytes a value. When the operation declares `params`, the keys must be among them. Not for `llm`. |
| `to` | list | `delegate` only. The agents it may mint for: worker names, `broker.manager_identity` for the manager, or [`template:<name>`](#delegating-to-a-template). A delegated token is strictly narrower than what the delegator holds. |

```yaml
workers:
  - name: site
    dir: workers/site
    obtain:
      - {tool: github, op: push, values: {repo: [example-org/site]}}
```

With `values`, list a `(tool, op)` pair once per agent. See
[limiting a grant to values](/capabilities/#limiting-a-grant-to-values-one-tool-for-several-templates).

### `workers[]`

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | The worker's agent name; same pattern as the top-level `name`. Not the app's name, `broker.manager_identity`, `manager`, `operator` or `broker`. |
| `dir` | path | **yes** | - | The worker's directory, relative to `tree` and inside it, mounted in place. Not the tree itself, and disjoint from every other worker `dir`, `dir_root`, shared folder and `manager.read_only` entry, and from the operator skill's directory. It may not overlap the tree's `.lever-files` while `remote.files` is on or a whisper or github tool is configured, since those act on the manager's files there. |
| `image` | string | no | `manager.image` | This worker's image, for a different toolchain ([image names](#image-names)). Fixed at creation. |
| `image_tar` | path | no | inherited with `image` | The archive that ships this worker's own `image`, as `manager.image_tar`. Needs `image`. One image may come from only one archive. |
| `model` | string | no | `manager.model` | As `manager.model`. Fixed at creation. The manager cannot choose it. |
| `instructions_file` | path | no | - | As `manager.instructions_file`, and **not inherited** from it. Read at each fresh start, with no broker restart. |
| `claude_settings`, `after_compact_note` | map, string | no | - | As [for the manager](#claude_settings-and-after_compact_note), **not inherited**. Applied at every start. |
| `resources` | map | no | 2 CPUs, no memory limit | As [for the manager](#resources), **not inherited**. Fixed at creation. |
| `even_more_dangerously_skip_permissions` | bool | no | `false` | As for the manager, **not inherited**. Fixed at creation. |
| `egress` | enum | no | the instance's | `closed` seals this worker to its own loopback and the broker, in an open instance too. `open` in a closed instance is refused at load. A later `closed` seals an existing worker at its next start; dropping `closed` opens one only after a recycle or purge. See [a closed worker](/operations/#a-closed-worker). |
| `obtain`, `delegate` | list | no | `[]` | [Grants](#grants-obtain-and-delegate), as for the manager. |
| `agent_messages.max_open` | int | no | `remote.agent_messages.max_open` | As `manager.agent_messages.max_open`. |
| `task_file` | path | no | - | The task of a fresh start that names none: `lever worker start` or `recycle` without `--task-file`, and `autostart`. The manager's own starts never use it. At most 96 KiB, [outside the tree](#files-kept-outside-the-tree), read at each fresh start; a bad file refuses the start (`config-file`). |
| `autostart` | bool | no | `false` | `lever start` and `lever apply` bring this worker up after the manager: a stopped one is resumed, one with no record starts on its `task_file`. A failure is a warning, not a failed bring-up. It also brings back a worker you stopped yourself. |
| `recyclable` | bool | no | `false` | Lets the **manager** discard this worker's record and conversation and start it fresh on a new task (`lever-manager agent recycle`), at most once a minute. The worker's `dir` is kept. You can always do it yourself with `lever worker recycle`. It changes the manager's skill: read [worker slots the manager recycles](/operations/#worker-slots-the-manager-recycles) before turning it on. |
| `sessions.max_sessions` | int | no | `500` | How many [named sessions](/operations/#named-worker-sessions) are kept, 1 to 10000; a switch to a new one past it is refused. |
| `sessions.max_size` | size | no | `256MiB` | The most one session may take, compressed, to be saved: `1MiB` to `512MiB`. A switch away from a larger one is refused. |
| `sessions.max_total` | size | no | `20GiB` | The most all its stored sessions may take on disk. At least twice `max_size`, at most `102400GiB`. A switch whose save would pass it is refused (`session-total`). |
| `sessions.expiry` | duration | no | `720h` | A stored session not saved for this long is deleted at the worker's next switch, never the active one. `1h` to 10 years. |

The task a manager sends with a dispatch is also capped at 96 KiB.

### `templates[]`

A template is the shape of agents that are spawned while the instance runs and destroyed when their
work is done. You spawn one with `lever agent spawn TEMPLATE --task-file F`; the manager can too when
`spawners` lists it. The spawner picks only the task, a label and what the template offers (a memory
size, a subset of its grants, an input, a lower token budget). See [spawned agents](/operations/#spawned-agents).

Each agent is named `<prefix>-<id>`, with 6 random characters (`a-z`, `2-7`), and a name is **never
used twice**. Its workspace is `<dir_root>/<name>`.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | The name `spawn` takes; same pattern as a worker's. Not the name of the app, the manager or a worker. |
| `kind` | enum | no | `agent` | `command` makes each instance a [command run](#command-templates) with no Claude. |
| `prefix` | string | no | `name` | Start of every agent's name, at most 56 characters, unique. No worker may have a name shaped like `<prefix>-<6 characters>`. |
| `dir_root` | path | **yes** | - | Directory relative to `tree` that holds the workspaces. Not the tree itself, and disjoint from everything a worker `dir` must be. |
| `image`, `image_tar`, `model`, `instructions_file`, `claude_settings`, `after_compact_note`, `obtain`, `delegate`, `even_more_dangerously_skip_permissions` | | no | as for [`workers[]`](#workers) | As on a worker, for every agent of the template. |
| `image_build` | map | no | - | [A recipe](#image_build) Lever builds the image from, instead of `image` and `image_tar`. |
| `resources` | map | **yes** (`memory`) | - | [Limits](#resources). `memory` is required: it counts against `broker.memory_budget`. |
| `memory_sizes` | list | no | `[resources.memory]` | The sizes a spawn may choose with `--memory`, such as `[4GiB, 8GiB]`: at most 8, and `resources.memory`, the default, must be one. Another size is refused (`bad-memory`). The largest must fit in the VM beside the manager and 1GiB. |
| `max_instances` | int | **yes** | - | How many of its agents may exist at once, suspended ones included: 1 to 100, and at least `max_running`. A spawn past it is refused (`template-full`). |
| `max_running` | int | **yes** | - | How many may run at once. A start or resume past it is refused (`template-busy`). |
| `max_runtime` | duration | no | `0` (off) | A deadline this long after the spawn, `5m` to `720h`, fixed in the agent's record. Past it the agent cannot start, resume or wake (`past-deadline`), and the broker does what `on_deadline` says within a minute. |
| `on_deadline` | enum | no | `stop` | `stop` keeps the record and conversation; `destroy` destroys the agent, backup and `on_destroy` included. Needs `max_runtime`. |
| `max_budget` | int | no | `0` (none) | The most [tokens](#max_budget) one agent may use, `1000` to `1000000000000`. `lever agent spawn --budget` sets a lower one. |
| `idle_suspend` | duration | no | `0` (off) | Suspend an agent that has waited at its prompt this long, `5m` to `720h`. A resume or a wake brings it back. |
| `on_destroy.workspace` | enum | no | `archive` | `archive` packs the workspace into `.lever-state/agent-archives/<name>/`, from where `lever agent restore` can use it, and removes it from the tree; `remove` deletes it; `keep` leaves it. An archive that fails (past 8 GiB, 200,000 entries or 15 minutes) keeps the workspace. |
| `spawners` | list | no | `[operator]` | `operator` (always) and `manager`. A template with `manager` may obtain only what the manager itself may, with `values` at least as narrow, and may delegate nothing. The manager drives only the agents it spawned, and spawns at most 4 a minute and 200 a day. |
| `rooms` | list | no | `[]` | Rooms of [`rooms[]`](#rooms) that every agent of the template joins, whoever spawned it. Refused with `messaging: none`. |
| `messaging` | enum | no | unset | `none` seals its agents: they are in no room, no agent or login can message them, and neither the manager nor the agent can read their inbox. Your own `lever msg send` still gets through. Files in the workspace remain a channel, since the manager mounts the tree. Fixed at the spawn: a later change never unseals an agent, and setting `none` seals running ones at the next broker start. |
| `egress` | enum | no | the instance's | `closed` seals its agents to their own loopback and the broker, in an open instance too: no internet, DNS, LAN, guest service or `manager.allow_ports`. `open` in a closed instance is refused at load. A later `closed` seals an existing agent at its next resume; dropping `closed` never opens one. See [security model §2.2](/security-model/jail/). |
| `input_root` | path | no | - | A host directory, outside the tree, whose direct subdirectories a spawn may name with `--input` ([below](#input_root-and-cache)). Unset: its spawns take no input (`bad-input`). |
| `cache` | list | no | `[]` | Tree directories its agents mount read-only: `{host: DIR, path: /cache/NAME}` ([below](#input_root-and-cache)). |
| `command` | list | with `kind: command` | - | The argv of a [command run](#command-templates). |

A template's agents mount no [shared folder](#shared_folders).

#### `image_build`

| Key | Type | Default | Meaning |
|---|---|---|---|
| `context` | path | required | A directory at the instance root, **outside `tree`**, with a Containerfile and what it copies. No links; at most 64 MiB, 5000 files and 16 levels. |
| `containerfile` | string | `Containerfile` | A file of the context. |
| `args` | map | `{}` | Build arguments. Names are upper case; values hold letters, digits and `. _ : / @ = + , -` only. `BASE` is taken. **Not for secrets**: they show in the build's output, its log and the image's history. |

The recipe starts with `ARG BASE` and `FROM ${BASE}`, which is the manager's image. Lever builds it
in the VM at `lever start` or `lever apply` when the recipe, the base, the arguments or Lever itself
changed. See [building a template's image](/operations/#building-a-templates-image-from-a-recipe).

#### `max_budget`

The broker counts what the Anthropic API reports for the agent's calls: input, output and cache
tokens. Once the count reaches the budget, every further call is refused (`budget-spent`). Calls
already in flight finish, so an agent can go over by the tokens of those. A call the agent cut short
is charged an estimate from the bytes it received. A budget needs the state directory outside the
tree, and when the broker cannot read its usage ledger, a budgeted agent's calls are refused. See
[token usage](/operations/#token-usage).

#### `input_root` and `cache`

**`input_root`** is absolute, `~/…`, or relative to `lever.yaml`. The broker copies the named
subdirectory into the new workspace as `input/`, which the agent sees read-only at
`/workspace/input`. Refused at load when it overlaps the tree, the state directory, your home
directory, the instance directory or a secret the config names, or another template's `input_root`
without being the same directory. See [an input](/operations/#giving-an-agent-an-input).

**`cache`**: `host` is relative to `tree`, or absolute inside it; `path` is `/cache/` and a name of
lowercase letters, digits, `.`, `_` and `-`, each once. Only trusted code on the host may fill it.
Refused when `host` is reached through a link, has a component named `.lever`, `.lever-state` or
`.lever-files`, or overlaps a workspace, a shared folder, `manager.read_only` or another template's
cache without being the same directory. A missing cache stops the manager's start and every spawn and
resume. Fill one only after the manager holds it read-only:
[sharing a cache between jobs](/operations/#sharing-a-cache-between-jobs) has the order.

#### Command templates

With `kind: command` each instance runs `command` once in a container of the template's image, with
no Claude, credential, broker identity or agent environment, and Lever records how it ended
([command runs](/operations/#command-runs)).

- `command` is an argv such as `[make, test]` or `[sh, -c, "make test"]`, run in `/workspace` and
  found on the `PATH` agents get. At most 64 elements and 16 KiB. No spawner can change it.
- `max_runtime` is required: it is the run's hard bound.
- `egress` unset is `closed`, not the instance's. A closed run reaches nothing at all, the broker
  included; `open` gives it the instance's egress.
- Refused: `model`, `instructions_file`, `claude_settings`, `after_compact_note`, `obtain`,
  `delegate`, `rooms`, `messaging`, `idle_suspend`, `max_budget`,
  `even_more_dangerously_skip_permissions`, `manager` in `spawners`, `on_deadline: destroy`, and a
  delegate to `template:<it>`.

#### Delegating to a template

A delegate's `to` may name `template:<name>`. It then holds for the **active** agents of that
template: for the manager, only those it spawned, from templates that still list it in `spawners`;
for a spawned agent, only those of its own spawner; for a worker, all of them.

### `rooms[]`

Two parties, agents or people, may message each other only if one room holds both, and every member
of a room can read all of it. Mentions choose which agents a message is delivered to
([rooms and mentions](/remote-access/#rooms-and-mentions)). These rooms exist without an entry:

- **Each worker and the manager.**
- **A spawned agent and the manager**, when the manager spawned it and its template still lists
  `manager` in `spawners`. An agent you spawned has no room with the manager.
- **A person and an agent.** An operator login has a room of two with every agent that is not sealed;
  a contact with each agent in its `agents:`.

Any other pair of agents needs an entry, or a template that names one:

```yaml
rooms:
  - name: builders
    members: [api, web]        # declared workers, or the manager by the app name
    people: [you@github]       # logins of remote.allowed_users
templates:
  - name: reviewer
    rooms: [builders]          # every reviewer agent joins it
```

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | Same pattern as a worker's name, unique, and not `candidates` or `instances`. At most 64 rooms. |
| `members` | list | no | `[]` | Declared workers, or the manager by the app name. Spawned agents join through their template. |
| `people` | list | no | `[]` | Logins of `remote.allowed_users`, compared without case. Being an operator puts nobody in a configured room. A contact must also be on `remote.room_contacts`, and then no template may name the room ([contacts in rooms](/contacts-in-rooms/)). People count only while remote access is on. |

`members` and `people` together hold at most 64, with nobody twice. A room needs two parties: two
members, one member and a template that names it, or a template with `max_instances` of 2 or more.

A change reaches the broker at the next `lever apply`. A queued message whose sender or recipient
left the room is dropped and its sender told; somebody added reads the room from when they joined.
**Renaming a room makes a new one with no history**, because its id derives from its name. The old one
is [retired](/chat-server/#retired-deleted-and-reopened-rooms).

Operators can also make [rooms on the chat page](/remote-access/#rooms-made-on-the-page), which are
separate from these. No agent and no contact can make or join a room.

### `chat`

Where the instance's chat is kept, and which other instances it trusts. See
[the chat system](/chat-server/).

```yaml
chat:
  server: local                                # the default
  # server:                                    # or a central chat server, run by a hub
  #   url: https://relay.example.com:7443
  #   card: pins/relay-server.card.json        # lever identity card --server, on the hub
  #   fingerprint: "3f2a 91c0 77de 0b14 5a6e c2d1 08f3 e4b9"
  # instances:                                 # pins of other instances
  #   - instance: "<id: lever identity show on that instance>"
  #     fingerprint: "<its fingerprint>"
  #     card: pins/lab.card.json               # optional
  #     name: lab                              # optional label
  #     url: https://lab.example.com           # optional: its own page
  #     join:                                  # optional: take part in its rooms
  #       agents: [planner, "template:review"]
  #       operators: [you@example.com]
```

#### `chat.server`

`local` is a child of the broker on this host. An object names a central server, run by a
[hub](#hub); the broker never falls back from one to the other. Changing it moves no message: the
rooms start empty on the new server ([changing the server](/chat-server/#changing-the-server)).

| Key | Type | Required | Meaning |
|---|---|---|---|
| `server.url` | string | **yes** | `https://<host>[:<port>]`, with no path, query or user. |
| `server.card` | path | **yes** | The hub's chat server card, from `lever identity card --server` on the hub. A regular file outside the tree. |
| `server.fingerprint` | string | **yes** | The card's fingerprint, eight groups of four lower-case hex digits, got from the hub's operator by another channel. A card that does not match fails the load: this is the pin. |

#### `chat.instances[]`

Pins of other instances of the same central server
([pinning](/chat-server/#pinning-other-instances)). A message signed by any key but this instance's
own or a pinned one is shown as unverified and never given to an agent. At most 64, each id once.
Needs a central `server`.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `instance` | string | **yes** | - | The instance's id (`lever identity show` on it). |
| `fingerprint` | string | **yes** | - | Its fingerprint, from its operator by another channel. With no `card`, its key is learnt from a record it owns that lists this instance, on a full match; until then its records do not verify. After it rotates its key, change this. |
| `card` | path | no | - | Its card (`lever identity card` on it), so the key is known at once. Same file rules as `server.card`. |
| `name` | string | no | - | This instance's label for it, shown on pages. Lower-case letters, digits and hyphens, at most 63, unique, and not 16 hex digits. |
| `url` | string | no | - | The origin of its own chat page, `https://<host>[:<port>]` with a host name or IPv4 address, unique and not this instance's `remote.base_url`. Operators then get links to its agents there. Needs `remote.enabled`. Lever never calls it. |
| `frames` | bool | no | `false` | Show its agents' terminal (watch only, unless it sets `remote.hub_typing`) and details in a frame from `url` ([how](/hub/#an-agents-terminal-in-place)). Needs `url`, and this page in that instance's `remote.hub_origins`. At most 16 pins. |
| `join` | object | no | - | Take part in the rooms it owns ([joining](/chat-server/#joining-another-instances-rooms)), and own a `remote` room for each agent in `agents`. |
| `join.agents` | list | **yes**, with `join` | - | This instance's agents that may take part: workers, the manager by the app name, `template:<name>`, or `"*"`, quoted. Patterns cover agents spawned later. The template may not be `kind: command` or `messaging: none`. |
| `join.operators` | list | no | `[]` | Logins of that instance whose messages count here as an operator's, at most 32. Everybody else there is information only. |
| `join.max_rooms` | int | no | `16` | The most of its rooms joined, 1 to 64. |
| `join.wake` | bool | no | `false` | Let `join.operators` start a stopped agent with a message in a `remote` room. Off, the message waits until the agent runs. |
| `join.read_all` | bool | no | `false` | Let this instance's agents read, with `chat_history`, every message of the shared rooms since they joined, not only those delivered to them ([what it opens](/chat-server/#reading-a-whole-shared-room)). |

#### `chat.hooks[]`

Your own services that add links to messages on the chat page ([chat hooks](/chat-hooks/)). At most 4.
Needs `remote.enabled`; allowed on a hub.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | Sent with each call. Same pattern as a worker's name, unique. |
| `socket` | path | **yes** | - | The service's Unix socket, outside the tree, at most 103 bytes. It and its directory must belong to the user Lever runs as or root, and be writable by nobody else. |
| `rooms` | list | unless `all_rooms` | - | The rooms it reads, 1 to 64: names of this instance's rooms, or room ids. |
| `all_rooms` | bool | no | `false` | Instead of `rooms`: every room on the page, direct chats and later rooms included. |
| `links` | list | **yes** | - | The addresses its links may start with, 1 to 16: `http` or `https`, ending in `/`. |
| `contacts` | bool | no | `false` | Also read a room that holds a contact, who then sees its links. |

#### `chat.serve`

Only on a [hub](#hub), which runs the central chat server with it ([guide](/hub/)).

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `listen` | string | **yes** | - | One literal IP address of this host and a port. Not an unspecified address, a host name or the hub page's own address. |
| `instances` | list | **yes** | - | The instances served, 1 to 64. A key no entry pins cannot connect. |
| `instances[].instance`, `.fingerprint`, `.card` | | **yes** | - | As in [`chat.instances[]`](#chatinstances); here `card` is required. |
| `instances[].name`, `.url`, `.frames` | | no | | As in `chat.instances[]`, for the hub's page. |
| `instances[].quota` | object | no | defaults | Limits for this instance; 0 or left out is the default. Per hour: `posts` (2000), `bytes_mib` (16), `files_bytes_mib` (1024). In all: `store_mib` (256), `files_store_mib` (2048), and `rooms` (512), its own live and retired rooms together. |
| `instances[].wake` | object | no | - | What the hub runs when a message waits for an agent of an instance that is not connected ([waking an instance](/hub/#waking-an-instance-that-sleeps)). |
| `instances[].wake.command` | list | **yes**, with `wake` | - | A program by its absolute path and its arguments, at most 32 entries of 1024 bytes. No shell. |
| `instances[].wake.min_interval` | duration | no | `5m` | At most one run in this time, `1m` to `24h`. |

### `hub`

`hub: {}` marks a [hub](/hub/): no backend, tree, manager, agents or credential. `lever hub serve
[CONFIG]` runs it, and every command that acts on a jail refuses it.

```yaml
name: relay
hub: {}
chat:
  serve:
    listen: 100.64.0.5:7443
    instances:
      - {instance: "<id>", card: lab.card.json, fingerprint: "<fp>", name: lab, url: "https://lab.example.com"}
remote:
  enabled: true
  base_url: https://relay.example.com
  allowed_users: [you@example.com, {login: other@example.com, handle: other}]
```

| Key | Rule on a hub |
|---|---|
| `hub` | Exactly `{}`. |
| top level | Only `name`, `description`, `hub`, `chat` and `remote`. |
| `chat` | Exactly one of `serve` and a central `server`. With `serve`, `chat.instances` is refused; `instances[].join` always is, since a hub has no agents. |
| `remote` | `enabled: true` is required. Only `enabled`, `port`, `base_url`, `allowed_users`, `identity_header`, `bind`, `push`, `files`, `chat_origins` and `chat_writing`. `bind` must be loopback, and `files.shares` has no effect. |
| `remote.allowed_users` | Operator logins only, each with an optional `handle`. Every login may make and delete the hub's rooms. |
| `lever.yaml` | A regular file, in a directory, both yours or root's and writable by nobody else: it names who acts as the hub's operators. |

### `shared_folders[]`

A shared folder is a tree directory that the agents you name mount at `/shared/<name>`: read-write
for writers, read-only for readers. Without one, a worker mounts only its own `dir`.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `path` | path | **yes** | - | The folder, relative to `tree`, spelt like a [`manager.read_only`](#managerread_only) entry. It may not overlap another shared folder, a `read_only` entry or any worker or template directory, and no component may be `.lever`, `.lever-state` or `.lever-files`. |
| `name` | string | no | last component of `path` | The mount name. Must match `^[a-z0-9][a-z0-9._-]{0,62}$` and be unique. |
| `writers` | list | no | `[]` | Worker names, or the instance's `name` for the manager. |
| `readers` | list | no | `[]` | Worker names, or `"*"` alone, quoted, for every worker that is not a writer. |

At least one of the two must name an agent, and nobody may be in both.

- **The manager always sees the folder**, read-only unless it is a writer, at its tree path and at
  `/shared/<name>`. An unlisted worker sees nothing of it.
- **Create the folder first**, as a real directory. Agents that mount a missing or linked one do not
  start. A file in it may not have a hard link outside it.
- **Change the contents in place; never replace the folder**: running agents stay on the old one.
- **Access is fixed in a worker's record.** After a change, restart the manager and recreate the
  workers concerned. The broker refuses to resume a worker that holds access the config withdrew, and
  starts no worker until the manager runs on the current plan.
- **No host program may live in one**, and no `remote.labels_file` where a worker writes.

**Security:** a shared folder is a deliberate channel. Every reader, and the manager, may run what a
writer puts there, so name as writers only agents you trust with that.

How to add, change and remove one is in [shared folders](/operations/#shared-folders); what it does
to isolation is in [security model §4.5](/security-model/worker-isolation/#45-opt-in-shared-folders).

### `security`

Optional policy for the manager's, workers' and templates' images, checked when the config loads.
Both are off by default.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `allowed_image_registries` | list of string | `[]` (off) | An image must equal an entry or start with `<entry>/`: a registry host or namespace, such as `lever.local` or `ghcr.io/myorg`. Checked on the name as you wrote it. |
| `require_image_digest` | bool | `false` | Every image must be pinned by digest (`…@sha256:<hex>`), so that you run exactly the bytes you vetted. |

### `broker`

The host-side capability broker, outside the jail. It holds the model credential and mints
short-lived capability tokens bound to one agent. See
[security model §6](/security-model/credentials/).

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `api_key_file` | path | **yes**, or `oauth_token_file` | - | The Anthropic Console key ([creating it](#providing-the-console-key)). Read once, when the broker starts. |
| `oauth_token_file` | path | **yes**, or `api_key_file` | - | Instead, a file with a Claude subscription's OAuth token (`claude setup-token`), alone on one line. Read on every call, so a rotated token needs no restart. See [who pays](/capabilities/#who-pays-a-console-key-or-a-subscription). |
| `llm_upstream` | URL | no | `https://api.anthropic.com` | Where model calls go, for an LLM proxy that speaks the Anthropic Messages API. It receives the real credential. No agent can change it. |
| `jail_port` | int | no | `8443` | The mutual-TLS port agents reach the broker on. Set it to run [two instances on one host](/operations/#two-instances-on-one-host). |
| `admin_port` | int | no | `8444` | The broker's admin port: loopback only, **unauthenticated**, and different from `jail_port`. A second instance on the host needs its own. |
| `grant_ttl` | duration | no | `24h` | A capability token's lifetime, more than 12h (the renewal interval). A backstop: every call also checks revocation. |
| `ticket_ttl` | duration | no | `10m` | The lifetime of a one-time enrolment ticket. It only needs to outlive a container's boot. |
| `manager_identity` | string | no | `manager` | The manager's certificate identity at the broker, distinct from its agent name. Not `operator` or `broker`. |
| `auto_reenrol` | enum | no | `all` | Which agents the broker re-enrols after their certificate lapsed naturally, for example while the host slept: `all`, `manager` or `off`. The conversation is kept, and a revoked agent is never healed. See [agent session heals](/operations/#agent-session-heals). |
| `max_running_workers` | int | no | `0` (no cap) | The most workers and spawned agents that may run at once, 1 to 1000, the manager not counted. Anything that would start one more is refused. |
| `memory_budget` | size | no | `memory` less the manager's limit and 1GiB; none when `memory` is unset | The most the running agents' memory limits may add up to ([below](#memory_budget)). |
| `tools` | list | no | `[]` | [Brokered tools](#brokertools). |
| `service_hosts` | list | no | `[]` | [Other machines](#brokerservice_hosts) that run some of the tools. |
| `messaging.queue` | object | no | see below | [Messages to agents that are not running](#brokermessagingqueue). |

Both credential files must be mode `0600` and lie outside the tree, and only one may be set. Neither
ever enters a container.

#### `memory_budget`

Every spawn, start, resume and wake is refused (`memory-busy`, with the sizes) when the limits of the
agents running or starting, workers and spawned agents together, plus this one's, would pass the
budget. The manager does not count, nor does a suspended or stopped agent, and an agent with no
memory limit counts as 0. At most `memory`. An agent whose own limit is more than the budget is
refused at load.

The default comes from the config's `memory`, which only applies when the VM is created: after
changing `memory` on an existing VM, set the budget explicitly.

Like `max_running_workers`, this is a **resource guard, not a containment boundary**: an agent's
phase is partly its own report. All spawners share it; for keeping room between them see
[security model §4.6](/security-model/worker-isolation/#46-spawned-agents).

#### `broker.tools[]`

A tool is an MCP server the broker stands in front of: agents reach it only with a capability. There
are three kinds:

- **Supervised**: `command` and `backend`. The broker starts the program and restarts it.
- **External**: [`external: true`](#external-mcp-servers-external-true) and `backend`, for a server
  you run yourself.
- **On a service host**: `host`, for a server on [another machine](/service-hosts/).

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | Must match `^[a-z0-9][a-z0-9_-]{0,62}$`, be unique, and not be `llm`. |
| `command` | list | supervised | - | The program and its arguments. It runs in the instance root, where relative paths resolve; a bare name is looked up on `/usr/local/bin:/usr/bin:/bin`. It must exist and be executable when the config loads. |
| `backend` | string | supervised, external | - | Supervised: the loopback address the tool listens on (`127.0.0.1:PORT` or `[::1]:PORT`), passed to it as `-backend`. External: the server's own `host:port[/path]`. |
| `external` | bool | no | `false` | The broker fronts a running server instead of starting one. Implied by `host`. |
| `host` | string | no | - | A `broker.service_hosts` name, instead of `command` and `backend`. |
| `allow_non_loopback` | bool | no | `false` | External only: lets `backend` be something else than a literal loopback IP. |
| `gate` | enum | no | `fine` | External only: `fine` or `coarse` ([below](#external-mcp-servers-external-true)). |
| `operations` | list | unless `gate: coarse` | - | The operations a grant may name. |
| `operations[].name` | string | **yes** | - | The operation, which is the MCP tool's name for an external server. |
| `operations[].params` | list | no | - | Its argument names. When set, a capability with a constraint on a key that is neither here nor in `caveat_param` is refused when it is minted, so a typo shows up there and not as a refused call later. |
| `operations[].caveat_param` | map | no | what the tool ships | Constraint key to request argument name, where they differ (`table: schema.table`). A supervised tool that ships another map is refused when it registers. A call that carries an argument named like a renamed key is answered `400`. |
| `allowed_values` | map of lists | no | - | The values a constraint may have (`table: [users, orders]`), checked when a capability is minted. |

Lever ships `lever-tool-db` (a sample), [`lever-tool-github`](/github-tool/),
[`lever-tool-whisper`](/whisper-tool/) and [`lever-tool-tts`](/tts-tool/). Their settings are flags in
`command`, listed in their guides.

**Programs and secrets stay out of the tree.** Config load refuses a `command` whose program, or the
script an interpreter in it runs, lies inside the tree, unless it is under a
[`manager.read_only`](#managerread_only) entry; and a secret, model, socket or state path of the tools
above inside the tree, always. It cannot know what another program's flags mean: **keep your own
tool's secrets and programs outside the tree yourself.** A command form Lever cannot read, such as an
unusual `env` or wrapper option, is refused. The exact rules are in
[security model §5.5](/security-model/config-trust/#55-host-run-programs-and-host-secrets).

#### External MCP servers (`external: true`)

The broker fronts a server that you keep running yourself, in your own user session. That keeps
macOS Automation permissions working for AppleScript-driven servers. Agents reach it at
`/mcp/<name>/` and only with a capability, so it needs no `manager.allow_ports` entry and no
`.mcp.json`.

- **`gate: fine`** (default): only the MCP tools listed under `operations` can be called; a token names
  one, and `allowed_values` can pin its arguments.
- **`gate: coarse`**: one grant, `{tool: <name>, op: "*"}`, admits **every** call the server exposes.
  Declare no `operations` or `allowed_values`. The audit log still records the tool called.

```yaml
broker:
  tools:
    - name: docs-search             # fine: only search is callable, database pinnable
      external: true
      backend: 127.0.0.1:3302
      operations:
        - {name: search}
      allowed_values:
        database: [work, personal]
    - name: tasks                   # coarse: the whole server behind one grant
      external: true
      backend: 127.0.0.1:3300
      gate: coarse
    - name: notes                   # the server's MCP endpoint is under a path
      external: true
      backend: 127.0.0.1:3901/mcp
      gate: coarse
workers:
  - name: agent-y
    dir: workers/agent-y
    obtain:
      - {tool: docs-search, op: search}
manager:
  obtain:
    - {tool: tasks, op: "*"}
```

`backend` must be a **literal loopback IP**. Anything else would let a jailed agent reach another
machine through the broker, past the jail's egress rules; `allow_non_loopback: true` accepts that for
one tool.

Every request goes to `backend`'s own path, without the agent's query string. Another path under
`/mcp/<name>/` is a `404`, and a method other than `POST` a `405`: there is no SSE stream.

The broker does not restart an external server. While it is down each call gets a `503` naming only
the tool, the audit log has one line per tool per minute, and `lever doctor`'s *tool backends* row
fails. Calls work again once it is back.

#### `broker.service_hosts[]`

Machines that run some of the instance's MCP servers with their credentials, reached over mutual TLS
with both keys pinned. See [service hosts](/service-hosts/).

| Key | Type | Required | Meaning |
|---|---|---|---|
| `name` | string | **yes** | What a tool's `host` names: lowercase letters, digits and `-`, unique. The broker's client key is in `.lever-state/service-hosts/<name>/`, made by `lever service-host pair <name>`. |
| `address` | string | **yes** | `host:port`, unique, with no scheme or path. The pin authenticates it, not DNS. |
| `fingerprint` | string | **yes** | Its server key, `sha256:` and 64 hex digits, as `lever service-host init` prints it. |

The broker refuses to start while a service host a tool uses is not paired.

#### `broker.messaging.queue`

A message to an agent that is not running, or whose terminal waits for an answer to a question, is
queued and delivered in order when it can take it
([how](/operations/#messages-to-an-agent-that-is-not-running)). Each recipient has three pools: your
notes, the manager's messages, and every other agent's, of which one agent may fill at most half.
Past a full pool a message is refused (`queue-full`). [Rooms](#rooms) decide who may message whom,
not this block.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `max_messages` | int | `20` | The most messages waiting per pool, 1 to 1000. |
| `max_bytes` | int | `262144` | The most bytes of message text waiting per pool, 1024 to 4194304. |
| `expiry` | duration | `168h` | How long a message may wait before it is dropped and its sender told, `1h` to `2160h`. |

With the state directory inside the tree there is no queue, and such a message is refused.

### `operator`

[Operator directives](/operator-directives/): an action you sign, delivered to a named agent and
verified by the broker. Off while `allowed_signers` is unset.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `allowed_signers` | path | - | An `ssh-keygen` `allowed_signers` file with the keys trusted to sign, under the principal `operator@<instance-name>`. Inside the instance root and **outside the tree**. Read at every check, so an edit needs no restart. |
| `signing_key` | path | - | The private key `lever directive send` signs with (`--key` overrides it). Any host path **outside the tree**. |
| `directive_expiry` | duration | `10m` | A directive's lifetime without `--expires`; at most `directive_expiry_max`. |
| `directive_expiry_max` | duration | `24h` | The longest lifetime a directive may have. It cannot be set above 24h. |

```yaml
operator:
  allowed_signers: operator_allowed_signers   # inside the instance root, outside the tree
  signing_key: /abs/path/to/operator_key
```

Where to keep the key is in [security model §11.5](/security-model/operator-directives/#115-key-posture).

### `remote`

Serves Lever's chat page (rooms, live output, a web terminal, lifecycle buttons) through a front that
authenticates people: `tailscale serve`, or another that sets a verified identity header. This block
decides what each login may do. Read [the accepted posture](/remote-access/#accepted-posture--read-this-before-enabling-it)
before turning it on. While `enabled` is false the rest of the block is not checked.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `enabled` | bool | no | `false` | Turns the proxy on. The web terminal runs on Lima only. |
| `port` | int | no | `8445` | The port the proxy listens on. Not a broker port, and not in `manager.allow_ports`, which would let the jail reach it past the front. One per instance on a host. |
| `base_url` | URL | **yes** | - | The front's public origin, `https://` with its port when not 443, such as `https://myhost.tailxxxx.ts.net`. Requests from another origin are refused. Give it without a path, also [under a path prefix](/remote-access/#under-a-path-prefix). |
| `allowed_users` | list | **yes** | `[]` | The logins that may connect ([below](#remoteallowed_users)), at least one of them an operator. |
| `room_contacts` | list of string | no | `[]` | The contacts that may be in rooms of several parties, each a `tier: contact` login of `allowed_users`. It puts nobody in a room by itself. See [contacts in rooms](/contacts-in-rooms/). |
| `identity_header` | string | no | `Tailscale-User-Login` | The header the front puts the verified login in, such as `X-ExeDev-Email`. **The front must overwrite it, never append to a client's value.** Headers a browser or any hop may set are refused, and so is a name with `_`. See [non-Tailscale fronts](/remote-access/#non-tailscale-fronts). |
| `bind` | IP | no | `127.0.0.1` | The address the proxy listens on ([below](#remotebind)). |
| `allow_wildcard_bind` | bool | no | `false` | Accepts `bind: 0.0.0.0` or `"::"`. Refused when `bind` is not a wildcard. |
| `trust_forwarded_host` | bool | no | `false` | For a front that rewrites `Host` to an IP address: check `X-Forwarded-Host` then instead. Anything that reaches the listener directly can set that header, so leave it off unless the front needs it. |
| `labels_file` | path | no | - | A JSON file the manager writes, `{"<agent name>": "<label>"}`, shown after the names on the chat page ([labels](/remote-access/#labels)). Inside the tree, and outside every worker `dir`, folder a worker writes, `.lever` and the state directory. Whoever can write it decides text that contacts see. |
| `hub_origins` | list | no | `[]` | Up to 4 pages that may show this instance's terminal, watch only, and agent details in a frame, each exactly `https://<host>[:<port>]` ([how](/hub/#an-agents-terminal-in-place)). |
| `hub_typing` | bool | no | `false` | Lets those pages type in the terminal. **Whoever controls such a page could trick you into typing or clicking in it** ([the risk](/hub/#typing-from-the-hubs-page)). Needs `hub_origins`. |
| `chat_origins` | list | no | `[]` | Up to 4 pages that may show this chat in a frame, to an operator ([how](/hub/#the-chat-inside-another-page)). |
| `chat_writing` | bool | no | `false` | Lets an operator write there. **Whoever controls such a page could trick you into sending a message** ([the risk](/hub/#writing-from-the-other-page)). Needs `chat_origins`. |
| `agent_messages`, `push`, `files`, `voice` | object | no | off | [Messages agents start](#remoteagent_messages), [notifications](#remotepush), [files](#remotefiles), [dictation](#remotevoice). |

```yaml
remote:
  enabled: true
  base_url: "https://myhost.tailxxxx.ts.net"
  allowed_users:
    - you@github
    - {login: client@example.com, tier: contact, handle: client, agents: [assistant]}
  push:
    enabled: true
    subject: mailto:you@example.com
  files:
    enabled: true
  # voice:
  #   enabled: true
  #   socket: /home/you/my-instance/.lever-state/whisper/dictate.sock     # lever-tool-whisper's -dictate-socket
  #   read_aloud: server
  #   speak_socket: /home/you/my-instance/.lever-state/tts/speak.sock     # lever-tool-tts's -speak-socket
```

#### `remote.allowed_users[]`

An entry is a login, or an object. The login is matched exactly against the identity header: printable
ASCII with no whitespace, comma, `/` or `:`, at most 254 bytes. Entries that differ only in case are
refused. See [who can connect](/remote-access/#allowed_users-who-can-connect).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `login` | string | required | The login. |
| `tier` | enum | operator | `contact` makes it a [chat-only login](/remote-access/#contacts-chat-only-logins). |
| `handle` | string | the part before `@` | How the person is mentioned and shown; same pattern as a worker's name. Not another handle, an agent's name, `you`, `operator`, `contact` or `lever`. A default that collides is dropped with a warning, and the person cannot be mentioned until you set one. |
| `agents` | list | - | Contacts only, required: the agents it may message. |
| `see` | list | `[]` | Contacts only: agents it sees by name, label and state, with no history and no input. The manager or a worker, and not one in `agents`. |
| `files` | bool | `true` | `false`: no [files](#remotefiles) for this login; it still sees their names. For an operator this only hides the feature, since an operator has a terminal in every agent. |
| `voice` | bool | `true` | `false`: no dictation and no read-aloud for this login. |

#### `remote.bind`

Loopback by default. Anything that can reach a non-loopback address can set the identity header to
any login, so **the host's firewall must admit only the front**; Lever warns about it at every start
and in `lever doctor`.

It must be an IP literal that the jail's egress rules drop in every posture: RFC 1918, `100.64/10`,
IPv4 link-local or IPv6 ULA. Public addresses and IPv6 link-local are refused. With the default
`identity_header`, tailnet addresses and wildcards are refused too, since any tailnet peer could
forge the header: use `tailscale serve`.

#### `remote.agent_messages`

Lets an agent start a message to a contact that lists it
([guide](/remote-access/#messages-agents-start)). Off, an agent may only answer a contact: up to 3
messages after each of the contact's posts, within 24 hours. In each key below `0` is the default.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `enabled` | bool | `false` | Needs at least one contact in `allowed_users`. |
| `max_open` | int | `2` | The most messages an agent may start that the contact has not answered, 1 to 10. Any message from the contact resets the count. Past it `chat_send` answers `limit`. `manager.` and `workers[].agent_messages.max_open` override it for one agent. |
| `follow_up_after` | duration | `24h` | How long an agent waits for an answer before it may start the next one, `1h` to `720h`. |
| `max_chars` | int | `4000` | The longest such message, 1 to 16000 characters. |

#### `remote.push`

[Notifications](/remote-access/#notifications) on a login's devices while the page is closed.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `enabled` | bool | `false` | Turns Web Push on. |
| `subject` | string | required when on | The contact the push services see: `mailto:<local>@<domain>` or an `https://` URL, at most 200 bytes. |
| `test_hosts` | list | - | **For Lever's own tests only.** Loopback addresses of a fake push service, admitted only when the `LEVER_PUSH_TEST_HOSTS` environment variable names the same ones. `lever doctor` fails while it is set. |

#### `remote.files`

[Files](/remote-access/#files-in-the-chat) in messages, from logins and agents, in every room.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `enabled` | bool | `false` | While on, no worker `dir` and no `manager.read_only` entry may overlap `.lever-files`. |
| `max_bytes` | int | `26214400` (25 MiB) | The largest file sent or taken, up to `104857600` (100 MiB). |
| `extensions` | list | `pdf, xlsx, xlsm, xls, csv, docx, doc, png, jpg, jpeg, gif, webp, txt, md, json, html, zip` | The types sent and taken: lowercase letters and digits, no dot. `xhtml`, `shtml`, `svg`, `js`, `mjs` and `xml` are refused. `xlsm`, `xls` and `doc` can carry macros: open them with macros off. |
| `uploads` | bool | `true` | `false`: no login sends files. |
| `shares` | bool | `true` | `false`: no agent sends files. It changes the skills, so run `lever init` first. |
| `scripts` | bool | `true` | `false`: the scripts of an HTML file do not run when this instance's page shows it. |

Files already sent stay when you turn a switch off.

#### `remote.voice`

[Dictation and read-aloud](/remote-access/#dictation-and-read-aloud) on the chat page. The program,
model, language and the like are flags of the [whisper](/whisper-tool/) and [tts](/tts-tool/) tools.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `enabled` | bool | `false` | Dictation: a login records a clip and the transcript lands in the message box for review, never sent by itself. Also needed for read-aloud. |
| `socket` | absolute path | required when on | The whisper tool's dictation socket. When `broker.tools` has a whisper tool, this must be its `-dictate-socket`. |
| `max_seconds` | int | `300` | The longest clip, 1 to 600, and at most the whisper tool's `-max-seconds`. |
| `read_aloud` | enum | `device` | `device` reads with the browser's own voices; `server` with a neural voice on your host, and the device's while that is down; `off` hides the button. |
| `speak_socket` | absolute path | required with `server` | The tts tool's speech socket. When `broker.tools` has a tts tool, this must be its `-speak-socket`. |

Both sockets lie outside the tree, in a directory private to you, with a path of at most 103 bytes.

### `tree_backup`

Snapshots of the tree on the host, in `.lever-state/tree-backups/`
([tree backups](/operations/#tree-backups)). Sizes take bytes or a unit (`KiB` to `TiB`, `KB` to
`TB`); durations also take whole days (`7d`), and `0` for none.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `enabled` | bool | `false` | Turns tree backups on. |
| `at_stop` | bool | `true` | Snapshot at `lever stop` and `lever destroy`. |
| `keep.last` | int | `20` | Keep the newest N snapshots (at least 1). |
| `keep.daily` | int | `7` | Keep the newest of each of the last N days (UTC) that have one. |
| `keep.weekly` | int | `8` | Keep the newest of each of the last N ISO weeks (UTC) that have one. |
| `max_store` | size | `32GiB` | Disk the snapshots may take. Past it the oldest go, except the newest, the newest complete, the newest `vm-off` and pinned ones. `0`: no cap. See [retention](/operations/#retention-and-garbage-collection). |
| `min_free` | size | `2GiB` | Free space (plus 1% of the inodes) below which no new content is stored and the snapshot is incomplete. |
| `reverify` | duration | `7d` | Re-read a cached file verified longer ago than this. `0`: never. |
| `lock_wait` | duration | `2m` | How long a snapshot waits for the store's locks before it is skipped with a warning. |
| `exclude` | list of string | `[]` | Paths never read. Without `/` a pattern matches a name at any depth; with one it is anchored at the tree root and matched per component like a shell glob. Only an excluded path's metadata is recorded, so **it is a place agents can hide changes**. |
| `limits.file` | size | `256MiB` | A larger file is recorded without its content. |
| `limits.read` | size | `8GiB` | Bytes read from the tree per snapshot. |
| `limits.new` | size | `2GiB` | New content stored per snapshot; the first snapshot is not bound by it. Past it files are skipped and the snapshot is incomplete. |
| `limits.entries` | int | `1000000` | New names listed per snapshot, at most 10 000 000. |
| `limits.manifest` | size | `256MiB` | The size of one snapshot's list of entries, about 550 000 at the default; at most 4 GiB. A snapshot takes about twice this in memory, plus 64 MiB. |
| `limits.dir_entries` | int | `100000` | Names read from one directory. |
| `limits.depth` | int | `128` | Directory depth, at most 4096. |
| `limits.path` | int | `4096` | Bytes of one path, at most 4096. |
| `limits.time` | duration | `5m` | Time for the snapshot at stop and destroy. `0`: none. `lever tree snapshot` has none unless `--time`. |

## Conventions & derived values

- **Machine name:** `lever-<name>`. `stop`, `destroy` and `doctor` take another with `--machine`.
- **Agent containers:** every agent is a podman container with its own network namespace, named
  `<project>--<name>`, with its record in `.lever-state/runtime/`.
- **Inheritance:** a worker or template with no `image` or `model` takes the manager's. The broker
  resolves both when it starts. `lever apply` restarts it for a new `manager.model`, but not for a new
  `manager.image` alone: run `lever reload` for workers and templates to use that image.
- **State directory:** `.lever-state`, beside `lever.yaml`. It must lie outside the tree, or an agent
  could rewrite the records there: otherwise the manager does not start and the broker runs no agent.
- **Paths** in `lever.yaml` are relative to its directory, never to the shell's. `~/` is your home.
- **In-place mounts:** agents edit the real files of the tree. There is no copy or sync step.

## See also

- [Getting started](/getting-started/): build a working instance from scratch.
- [CLI reference](/reference/cli/): the commands that act on this config.
- [Security model](/security-model/): trust boundaries, threat model and the credential flow.
