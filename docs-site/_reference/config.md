---
title: Configuration
nav_order: 1
---
# Config reference, `lever.yaml`

A **lever application** is described by a single config file. It declares the manager agent and
the workers (project agents) it orchestrates, plus how the jail is built around them.

The canonical filename is **`lever.yaml`**, placed at the **instance root**. The root holds the
config and the boot prompt and is **NOT** mounted; only a `tree:` **subdirectory** is bind-mounted
into the jail. This keeps the config out of the agent-writable mount, a compromised agent can't
rewrite the config the host trusts on the next bring-up.

Config is resolved from the **current directory only**, there is deliberately **no walk-up
discovery**. Run `lever` from the instance root (where `lever.yaml` lives), or pass an explicit
config path. A `lever.yaml` planted in a parent directory can therefore never be picked up. See
[security-model §5](/security-model/config-trust/).

## Layout

```
my-instance/             <- instance root: run `lever` here; NOT mounted
  lever.yaml             <- the config
  prompt.md              <- boot prompt (host-only)
  workspace/             <- tree: the bind-mounted subdir (agents edit this)
    workers/...
```

`lever-manager`, the in-jail orchestration binary, isn't staged in the tree, it's baked into the
agent image (`make lever-image-bins` + your Dockerfile's `COPY … /usr/local/bin/lever-manager`), so
it's already on `PATH` when the manager container boots.

## Minimal config

`tree:` is required and must be a confined subdirectory. The broker
pays for every agent's model calls, so it needs a Console key (`broker.api_key_file`, `0600`):

```yaml
name: myapp
backend: orbstack
tree: workspace
manager:
  image: lever.local/lever-claude
broker:
  api_key_file: ~/.secrets/anthropic-key   # 0600
```

Or your Claude subscription's OAuth token, from `claude setup-token`. Either stays on the host:

```yaml
name: myapp
backend: orbstack
tree: workspace
manager:
  image: lever.local/lever-claude
broker:
  oauth_token_file: ~/.config/lever/oauth-token    # 0600
```

## Providing the Console key

`api_key_file` must hold a real **Anthropic Console key** (`sk-ant-...`), created at
[console.anthropic.com](https://console.anthropic.com) → API Keys. That's a different credential
from the Claude subscription OAuth token (`broker.oauth_token_file`,
above) — a Console key is billed per-token via the API, not tied to your Claude.ai session.

**Local host.** Write it straight to the `api_key_file` path at `0600`, without it ever touching
your shell history or argv:

```sh
umask 077 && mkdir -p ~/.secrets
read -rs key && printf '%s' "$key" > ~/.secrets/anthropic-key && unset key
```

`read -rs` reads the key from stdin without echoing it or putting it in a command line;
`umask 077` means the file `>` creates lands `0600` immediately, satisfying the permission check
below. (Any editor works too, as long as you set the mode afterwards: `chmod 600
~/.secrets/anthropic-key`.)

**Remote host.** Pipe the key over `ssh` so it never touches the remote shell history or a
world-readable temp file:

```sh
pbpaste | ssh user@remote-host 'umask 077; mkdir -p ~/.secrets; cat > ~/.secrets/anthropic-key'
```

The key travels over the ssh channel only, never as an argument or a remote shell variable;
`umask 077` on the remote side is what makes the file `cat` writes land `0600` before `lever
apply`'s permission check sees it. Swap `pbpaste` for however you get the key into your local
pipe (`cat ~/.secrets/anthropic-key`, a password manager's CLI, etc).

**Rotation.** Overwrite the file (keep it `0600`) and re-run `lever apply`/`lever start` — the key is
read once when the broker process starts, not per request, so a broker already running keeps using
the key it started with until it's restarted.

## Full example

```yaml
name: assistant                      # instance identity -> jail machine "lever-assistant"
backend: orbstack                    # containment backend
tree: workspace                      # bind-mounted SUBDIR (the root is not mounted)
egress: closed                       # seal the jail to the broker only
manager:
  image: lever.local/lever-claude
  # image_tar: images/lever-claude.tar   # optional; ship the image as a docker archive, no host docker needed
  model: claude-opus-5-5             # optional; model ID passed to `claude --model` (unset: claude-opus-5-6)
  prompt_file: prompt.md             # boot TASK (first user turn, keep it short); resolved at the ROOT (host-only, outside the mount)
  instructions_file: manual.md       # standing instructions -> the agent's CLAUDE.md, via a file, never argv; same resolution
  read_only: [tools]                 # tree dirs the MANAGER sees read-only (e.g. code the host also runs); applied at its next start
  claude_settings:
    auto_compact_window: 400000      # optional; tokens at which Claude Code compacts; applied at every start
  after_compact_note: Re-read NOTES.md and the open cards before you go on.   # optional; one line, given to the agent after each compaction
  daily_reset: "06:30"               # optional; a new conversation once a day at this host-local time
  # resources: { memory: 3GiB, cpu: "2" }   # optional; container limits, applied at the next start; cpu: none = no CPU limit
  # Host ports the jail may reach DIRECTLY (an MCP server you run yourself).
  # Never a first-party tool's backend port (3201 below): the jail would dial
  # the tool past the broker, and config load rejects it.
  allow_ports: [3901]
broker:
  api_key_file: ~/.secrets/anthropic-key   # 0600; injected host-side by the /llm proxy, in no container
  # max_running_workers: 2           # optional; refuse a worker start past 2 running workers
  # memory_budget: 20GiB             # optional; default: memory less the manager and 1GiB
  tools:
    - name: db
      command: [lever-tool-db]       # supervised subprocess the broker proxies to
      backend: 127.0.0.1:3201        # loopback address it listens on (injected as -backend); reachable from the jail only via the broker
      operations:
        - { name: read, params: [query, table] }  # optional: declared arg names — mint rejects constraints on any other key
      allowed_values:
        table: [users, orders]       # a db capability may only be pinned to these tables
workers:
  - name: scratch
    dir: workers/scratch              # relative to tree (i.e. workspace/workers/scratch)
    # image: <ref>                   # optional; defaults to manager.image
    # image_tar: <path>             # optional; the archive shipping THIS worker's image (needs image:)
    # model: <id>                   # optional; defaults to manager.model; passed to claude --model
    # resources: { memory: 1536MiB, cpu: "1" }   # optional; this worker's container limits
    # task_file: tasks/scratch.md   # optional; the task of an operator's fresh start; at the ROOT, outside the tree
    # autostart: true               # optional; `lever start` resumes or starts this worker after the manager
    obtain:
      - { tool: db, op: read }       # this worker may obtain db/read capabilities
shared_folders:                      # optional; off unless listed
  - path: shared/reference           # a tree folder, outside every worker dir
    writers: [scratch]               # mounts it read-write at /shared/reference
    readers: ["*"]                   # every other worker mounts it read-only; the manager always does
security:                            # optional image policy (both default off)
  allowed_image_registries: [lever.local]  # only run images from these registries/namespaces
  require_image_digest: false              # true -> every image must be @sha256:-pinned
```

To pay with a Claude subscription instead, replace `api_key_file` with `oauth_token_file`.

## Keys

### Top level

A top-level key the table below does not list is refused at load, naming it and the line (`config:
unknown top-level key "romos" (line 12)`). Keys that a merge key (`<<:`) brings in are checked the
same way. A key that starts with `x-` is allowed and ignored: a place for YAML anchors that other
keys merge in.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | Instance identity. The jail machine is named `lever-<name>` and the manager's agent name is `<name>` (its container is `<project>--<name>`). (Its capability identity at the broker is separate: `broker.manager_identity`, default `manager`.) Must match `^[a-z0-9][a-z0-9-]{0,62}$` (it becomes a machine name and a shell token). |
| `description` | string | no | `""` | A line about the instance, at most 500 characters, with no control or hidden character. It is put on the instance's [identity card](/chat-server/#the-identity-card), which a hub's operator and the operators of other instances see. Text only: it decides nothing. |
| `backend` | string | **yes** | - | Containment backend (the jail substrate). `orbstack` and `lima` are the *implemented* values today; any other name is **rejected at load** rather than silently substituted. Run `lever backends` for the guarantee matrix. See [containment backends](/reference/backends/). |
| `tree` | path | **yes** | - | A **confined relative subdirectory** of the instance root, bind-mounted **in place** into the jail (agents edit these real files live). Must not be `.` (the root itself is never mounted), absolute, or contain `..`. Must not itself be a git repository (a `.git` entry directly in the tree is rejected at load); a plain subdirectory inside a larger git repo is fine, ancestors are not checked. |
| `manager` | object | **yes** | - | The manager agent (see below). |
| `workers` | list | no | `[]` | Project agents the manager orchestrates (see below). |
| `templates` | list | no | `[]` | Shapes of agents spawned at runtime and destroyed when done (`lever agent spawn`; see below). |
| `templates_dir` | path | no | - | A directory a deploy writes, with more templates: each `*.yaml` file in it holds one template, with the keys of a `templates:` entry (an unknown key is refused). It is a relative path inside the instance root, **outside `tree`** (agents can write the tree, and these files decide what an agent is), and neither it nor a file in it may be a link. A name starting with a dot is skipped; any other name that is not `*.yaml` refuses the load. At most 100 files of 64 KiB, one YAML document each. The files join the config when it loads, so a bad file fails `lever start` and `lever apply` by name before anything is changed, and the running instance stays as it is. Names, prefixes and `dir_root`s must be unique across `lever.yaml` and the directory, and a file's `instructions_file` is relative to the instance root, as in `lever.yaml`. A new template's `dir_root` is mounted into the manager when the manager starts, so after adding one run `lever stop` and `lever start`; until then a spawn from it is refused (`shared-access`). |
| `rooms` | list | no | `[]` | Configured rooms: the agents and people in one room may message each other (see below). Unset: workers reach only the manager, and each person only its rooms of two. |
| `chat` | object | no | `server: local` | Where the instance's chat is kept (see below). |
| `hub` | object | no | - | `hub: {}` makes this `lever.yaml` a [hub with no jail](/hub/), run by `lever hub serve`: then only `name`, `description`, `hub`, `chat` and `remote` are allowed, and the keys this table marks required are not (see below). |
| `shared_folders` | list | no | `[]` | Opt-in tree folders that named agents mount at `/shared/<name>`, read-write for writers and read-only for readers (see below). Unset: a worker mounts only its own `dir`. |
| `egress` | enum | no | `open` | Jail outbound network posture (`open` \| `closed`), applied jail-wide. `open`: LAN and non-allowlisted host ports dropped, public internet reachable. `closed`: catch-all DROP so the jail reaches **only** the broker port, and `/llm` refuses requests that would have the model API reach out (server-side tools, `mcp_servers`, sources by URL). One template's agents can be closed in an open instance with [`templates[].egress`](#templates). See [security-model §2.2](/security-model/jail/). |
| `broker` | object | no | - | The host-side capability broker: the file that pays for the model, registered tools (see below). |
| `security` | object | no | - | Optional image policy: registry allowlist and digest pinning (see below). |
| `operator` | object | no | - | Optional operator-directives config: signer trust anchor, signing key, expiry policy (see below). Unset ⇒ directives disabled. |
| `remote` | object | no | - | Optional remote-access proxy config: serve lever's chat page through an authenticating front (see below). Unset/`enabled: false` ⇒ remote access disabled. |
| `tree_backup` | object | no | - | Optional host-side snapshots of the tree (see below). Unset/`enabled: false` ⇒ no snapshots. |
| `status_line` | bool | no | `true` | Lever's Claude Code status line in every agent (the manager, every worker and every spawned agent): model, git branch, context used, and the subscription's 5-hour and 7-day use. `false` turns it off for the whole instance, and an agent then keeps any `statusLine` of its own. Like `claude_settings`, it is applied at each agent's next start (a change restarts the broker on the next `lever apply`); `lever apply` warns while a running manager still holds the other setting, and `lever stop && lever start` applies it there. See [the status line](/operations/#the-status-line). |
| `disk` | string | no | `24GiB` | **Lima only** — guest disk size (e.g. `24GiB`, `40GiB`; `GB` means `GiB`, as Lima reads it). Lima's own omitted-disk default is 100GiB, a grow-only qcow2 that can wedge a smaller host; lever caps it at a conservative `24GiB` by default. Applied only at jail **creation**; resizing an existing jail needs `limactl disk resize` or a recreate. Ignored by the OrbStack backend, which manages its own disk. |
| `nested_virt` | bool | no | `false` | **Lima on an x86_64 (Intel/AMD) Linux host only.** The manager container gets `/dev/kvm`, so the manager can run KVM guests (e.g. Lima, to test lever itself) inside its container. Workers and spawned agents do not get the device; a template gives it to its own agents with [`templates[].nested_virt`](#templates). Apply refuses on a host that is not x86_64, or when the host's KVM `nested` module parameter (`kvm_intel`/`kvm_amd`) is off, and installs a udev rule (`/dev/kvm` mode 0666 in the guest). lever passes the device to the manager's `podman run` as a bind of the guest's `/dev/kvm` to `/dev/kvm` in the container (the path is a constant, never read from the config or the record). Before each start lever checks in the guest that `/dev/kvm` is a character device reached through no symbolic link, and refuses the start otherwise. The jail VM must be created with it (create-time `vmOpts.qemu.cpuType: host`); an existing VM without `/dev/kvm` needs a recreate (`lever conversation backup`, `lever destroy`, `lever start`, `lever conversation restore`). The setting is applied at the manager's next start: `lever stop && lever start` gives it the device or takes it away, on the same conversation. A running manager keeps what it started with, and apply warns. Turning it off removes the udev rule and sets the device back to mode 0660, unless a template has `nested_virt`. Doctor row *nested virt*. **Security:** exposes the host kernel's nested-virtualization code to the jail guest, and the manager's `/dev/kvm` ioctl surface to the guest kernel; use it only for dev instances and keep the host kernel patched. Rejected on OrbStack and on darwin. |
| `cpus` | int | no | Lima default | **Lima only** — guest vCPUs (1-256). Create-time only: apply warns when an existing VM has a different value. |
| `memory` | string | no | Lima default | **Lima only** — guest memory, e.g. `24GiB` (minimum 2GiB). `MB` and `GB` mean the same as `MiB` and `GiB`, as Lima reads them: `2GB` is 2 GiB. Create-time only: apply warns when an existing VM has a different value. Config load refuses a config with an agent that could never start in it: a worker, or a template's largest memory size, whose `resources.memory` with the manager's and 1GiB for the guest is more than this. How many agents run at once is left to the memory budget (`broker.memory_budget`), which by default is this less the manager's limit and 1GiB. |
| `host_swap` | bool | no | `false` | **Lima on a Linux host.** `false` starts a stopped VM in a systemd user scope with `MemorySwapMax=0`, so the host cannot swap the VM's memory out, when your user lingers (`loginctl enable-linger`) and the user manager can set `memory.swap.max`; otherwise the VM starts the old way and apply warns why. A running VM keeps its cgroup until it restarts (`lever stop`, then `lever start`); until then each bring-up warns. `lever provision` does not read this key. `true` lets the host swap it, as before, without the warning. The trade-off: memory the host may not swap stays resident, so a host short of memory can OOM-kill the VM's QEMU instead. No effect on macOS. Doctor row *VM host swap*. See [keeping the VM out of host swap](/operations/#keeping-the-vm-out-of-host-swap). Rejected on OrbStack. |
| `guest_kernel` | enum | no | `hwe` with `nested_virt` (the instance's or a template's), else `ga` | **Lima only** — the guest's Ubuntu kernel. `hwe`: every apply and start installs the guest release's hardware-enablement kernel, `linux-generic-hwe-26.04` on a 26.04 guest (lever's image) and `linux-generic-hwe-24.04` on a VM created on 24.04, when dpkg does not have it, and warns that a reboot is pending until the guest runs it. On 26.04 the HWE package follows the release kernel (7.0) until Ubuntu moves it to a newer series. On another release lever installs nothing and warns. `ga`: lever installs nothing and the guest keeps the release kernel (7.0 on 26.04, 6.8 on 24.04); switching from `hwe` back to `ga` does not remove an installed HWE kernel, and grub keeps booting the newest one. A new kernel alone never makes lever reboot the guest: `lever stop`, then `lever start`, reboots it and keeps the manager conversation. It does boot in the one reboot a bring-up that started the VM makes for the kernel command line ([what needs a reboot](/operations/#what-needs-a-reboot)). A failed install is a warning, not a failure. apt waits up to 2 minutes for the apt and dpkg locks (cloud-init may hold them on a fresh VM). While the guest's egress is closed lever does not run apt, and says so; a failed install is stamped in `.lever-state/hwe-install-failed.json` (0600, keyed by the VM's machine id), and while that stamp names the VM under `egress: closed`, apply and start warn without running apt. An apply under the open posture, or deleting the stamp, tries again. The default follows `nested_virt` because the 24.04 GA kernel (6.8) is the one a nested VM crashed; an instance without nested VMs keeps its kernel. Doctor row *guest kernel*. See [nested virtualization](/operations/#nested-virtualization). Rejected on OrbStack. |
| `guest_profile` | enum | no | `standard` | **Lima only** — `small` trims the guest for a small host; `standard` is the stock Ubuntu cloud guest. Converged on every apply and start, before provisioning. `small` disables (`systemctl disable --now`) the units a jail never uses: `snapd.service`, `snapd.socket`, `snapd.seeded.service`, `unattended-upgrades.service`, `apt-daily.timer`, `apt-daily-upgrade.timer`, `multipathd.service`, `multipathd.socket` and `ModemManager.service`, but only those that exist and are enabled; it records them in the guest (`/var/lib/lever/guest-profile-disabled-units`). It also adds **zram swap**: lever's own unit `lever-zram-swap.service` (no apt package), a compressed swap device in RAM of half the guest's memory, zstd, priority 100, so a short memory spike swaps instead of the OOM killer taking an agent. A kernel without the zram module only warns. Back to `standard` (or unset) enables exactly the units lever recorded again and removes the swap; a unit you disabled yourself is never touched. **Security trade-off:** with the apt timers off the guest no longer installs security updates by itself; update it yourself (`limactl shell lever-<name> sudo apt-get upgrade`). A recreated VM boots the cloud image this lever release pins, not the newest one, so a recreate alone does not bring it up to date. Why it is opt-in: the guest is the containment boundary, and turning its patching off is the operator's call. See [system requirements & sizing](/getting-started/requirements/). Rejected on OrbStack. |

### Removed keys

A config that sets `ssh:`, or Lever 1.x's engine block, fails to load, naming the line. Delete the block.

### `manager`

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `image` | string | **in practice** | - | Container image for the manager agent. Also the default image for workers that don't set their own (see `workers[].image`). `lever apply` loads this image into the jail's container runtime. Validated for safe ref characters. Without it, agents can't start: `lever start` and a fresh worker start refuse. Applied at the manager's next start: `lever start` and `lever apply` write it into the manager's record before each start, so `lever stop && lever start` moves the manager to a new image on the same conversation. `lever.local/lever-claude` is the agent image `make lever-image` builds (see [building the image](/getting-started/install/)). Agents run the image under a name with a registry host, with `--pull=never`: a name that has one (`lever.local/x`, `ghcr.io/org/x`) runs as written, and any other name `x` as `lever.local/x`; two images may not end up with one name, however they are spelled (`x:1`, `docker.io/library/x:1` and `lever.local/x:1` are one name). |
| `image_tar` | path | no | - | A docker archive (`docker save` output) that ships `image`. When set, `lever apply` streams this file straight into the jail's container runtime and never touches the host docker store — a deploy host needs no docker at all, and the "already loaded" skip compares the archive's config digest with the jail's image ID. The archive must carry `image`'s tag (a mismatch is a named error; a multi-image archive is fine); `image` cannot be digest-pinned. Same resolution and confinement as `prompt_file`: instance root, host-only, **outside** the mounted `tree` (enforced), since the archive is the code the agent runs. `lever doctor` reads the baked Claude Code version from the archive instead of docker. Add it to `.gitignore` when the root is a repository. |
| `model` | string | no | `claude-opus-5-6` | The LLM the manager runs on, passed to `claude --model` as written: a model ID (e.g. `claude-opus-5-6`) or a name Claude Code itself accepts. Lever has no alias table. Omit to run on `claude-opus-5-6`: Lever passes a `--model` to every agent it creates, so the model does not change when a new Claude Code changes its own default (an agent whose record is from before this default keeps none until it starts fresh). Also the default model for workers that don't set their own (see `workers[].model`). **Applied at the manager's next start** (`lever stop && lever start`), on the same conversation. Editing *only* this key also leaves a **running broker** untouched, so workers that inherit it keep the old model until the broker restarts (see *Worker model inheritance* below). |
| `prompt_file` | path | no | - | A file whose contents become the manager's boot task — the agent's **first user turn**. Resolved at the instance **root** (host-only, **outside** the mount, so an agent can't rewrite its own next boot prompt). Must be a confined relative path (no `..`, not absolute). Omit to start a fresh session with no task: Claude waits at its prompt. **Keep it short:** it travels in the manager's start file, and `lever apply` refuses a prompt over 96 KiB, or one that begins like a flag (`-x`, `--x`), by name. It is read only when the manager starts a fresh session (the first start, `--fresh`, a new conversation, a start after a stop); a resume on the conversation sends no task. Must resolve **outside** the mounted `tree` (enforced). Standing instructions belong in `instructions_file`. |
| `instructions_file` | path | no | - | A file whose contents become the manager's **standing instructions** — who it is and how it must operate — written into the agent's **user-level** `~/.claude/CLAUDE.md` (a managed block, beside any project `CLAUDE.md` in the tree), never on the command line. Lever stores the text with the manager's record (`.lever-state/runtime/instructions/<name>.md`), and at every start `lever-agent init` writes it into the managed block (an agent that edits its own managed block gets it back at the next start). Capped at 512 KiB, and must not begin with `file://`. Same resolution and confinement as `prompt_file`: instance root, host-only, and **outside** the mounted `tree` (enforced). **Applied at the manager's next start:** `lever start` and `lever apply` read the file and store it with the record before each start, so `lever stop && lever start` delivers an edit on the same conversation. |
| `read_only` | list of path | no | `[]` | Tree directories the **manager** container sees **read-only**, each relative to `tree` with forward slashes (e.g. `assistant/tools`). The manager otherwise mounts the whole tree read-write, so keep anything the **host** also runs (an operator CLI, scripts) under one of these: an agent that could rewrite such code would run it on the host the next time you do. Each entry is bind-mounted read-only over itself, and each directory between the tree root and an entry is bind-mounted read-write over itself: a mount point cannot be renamed or removed, so the agent cannot move the protected directory away and create a writable one at its host path. **While it is set, every `workers[].dir` and its ancestors are pinned the same way in the manager**, and must be reached through real directories only (apply creates a missing worker dir; the broker refuses a worker path through a symlink or over an entry), so the manager cannot swap a worker dir for a link to a protected one. **It protects the entry directories only:** whatever the host code loads from **outside** an entry (a `require` path that reaches out, a `Gemfile` or `.bundle/config` beside it, the tree's `.git` hooks and config when you run `git` there, `mise`/`asdf` files) is still agent-writable; move it inside an entry or do not trust it. Must be clean relative paths (no `..`, `./`, trailing slash or `.`, and none of `$ ~ : ,`, which the runtime would interpret), with no duplicates and no entry inside another, compared case-insensitively. **No `workers[].dir` may equal, contain or lie inside an entry** (enforced): a worker mounts its own dir read-write and never sees these mounts. `lever start` and `lever apply` refuse to start or resume the manager unless every entry is a real directory reached through **no symbolic link** and holds no symlink that points outside it; the error names the path. On a case-insensitive host, a case alias of a protected path inside the container (`TOOLS`) reaches the same read-only mount (verified on OrbStack, not yet on Lima). Must be ASCII (APFS treats the composed and decomposed spellings of an accented name as one directory); while the list is set, worker dirs must be ASCII too. A protected directory must hold **no file with more than one hard link** and no symbolic link that does not resolve inside it (apply refuses both). The hard-link rule also catches a pnpm `node_modules` (hard-linked from its store) and the objects of a `git clone --local`: keep such things out of protected directories. **Edit protected directories in place; never replace the directory itself.** The read-only mount covers the directory that existed when the manager last started: replacing it on the host (`rm -rf` and recreate, a rename-based deploy, a `git checkout` that removes and re-adds it) leaves the mount on the old directory, and the manager can write the new one until its next start (on Lima on a Linux host (QEMU, 9p) the tree mount was seen to follow the path instead for a rename-based replace and a removed and recreated parent: a container with the manager's mounts read the new directory, still read-only; not yet run under vz/virtiofs, where you should assume the protection is lost; see [security model §5.1.1](/security-model/config-trust/)). **Every start checks the mounts.** Before each start lever checks on the host that every entry and pin is a real directory reached through no symbolic link, and in the guest that each one resolves to exactly its own place in the tree. Right after the container is created, before anything runs in it, lever reads the guest kernel's mount table of the container and requires each entry and pin to be a mount point from that exact tree directory, with the planned read-only flag. A mismatch, or a check that cannot run, removes the container and fails the start, so the manager never runs without its mounts. `lever doctor` and `lever apply` also check a **running** manager live for every entry and pin from the guest side, without running anything inside the manager: the kernel's mount table of the manager's process (each directory a mount point, the entries read-only, each coming from the tree directory at its place) and the device and inode behind each mount, which must match the directory the host has there now; that process must also be in the namespaces the container runtime created (read with the guest's `perl`, which every Debian and Ubuntu system has). **Never recreate worker dirs or the parents of protected directories on the host:** a pin replaced that way is reported, and the next start (`lever stop && lever start`) puts it back (on Lima's 9p tree mount the mount was seen to follow the recreated directory instead, so there is nothing to report). **Applied at the manager's next start:** `lever start` and `lever apply` write the plan into the manager's record before each start, so a new, edited or removed entry (or a worker added or removed while the list is set) takes effect at `lever stop && lever start`, on the same conversation, with no `--fresh`. A running manager keeps the mounts it started with: `lever apply` warns, and `lever doctor`'s *manager read-only paths* row fails, when it lacks a mount, holds an entry read-write, or a mount covers another directory than the host has there now. A protected directory that is gone from the host makes the next start fail before the container is created, naming the directory: recreate it (empty is enough), or remove the entry from the config. See [security model §5.1.1](/security-model/config-trust/). |
| `claude_settings` | map | no | `{}` | Claude Code settings lever delivers to the manager. An **allowlist**: a key lever does not know is a load error. Two keys. `own_hooks` (bool, default `true` for the manager, `false` for a worker and a template): whether the agent runs Claude Code hooks beside lever's own, from its settings, its project or its plugins; `false` also makes Claude Code refuse `/goal`. `auto_compact_window` (int, 100000 to 1000000), Claude Code's `CLAUDE_CODE_AUTO_COMPACT_WINDOW`, the context size in tokens at which the session compacts. lever-agent boot writes it as `env` into Claude Code's managed-settings file (`/etc/claude-code/managed-settings.json` in the container; the agent can change it during a session, and boot rewrites it at the next start), the highest-precedence settings scope, and the variable ranks above the `autoCompactWindow` setting and `/autocompact`. **Applied at every start** (a resume included), not only at create: a change reaches a running manager at its next start (`lever stop && lever start`), and `lever apply` warns while the running manager differs. Needs an agent image built from this lever or later; `lever stop && lever start` starts the manager on the image the config names. See [Claude Code settings](/operations/#claude-code-settings-and-the-after-compaction-note). |
| `after_compact_note` | string | no | - | One line of operator text (at most 300 bytes; no control or format characters) that the manager receives as hook context right after each compaction, marked `[after compaction: note from this instance's lever.yaml]`. Use it to say what to re-read (a state file, the open cards). Delivered as a `SessionStart` hook (matcher `compact`) in the same managed-settings file, beside the hooks in `~/.claude/settings.json`. Applied at every start, as `claude_settings`. |
| `daily_reset` | string | no | - (off) | `HH:MM`, 24-hour, host local time (quote it: `"06:30"`). The broker starts the manager on a new conversation once a day at that time, as `lever conversation new` does (backup first, boot prompt), only while the manager is running and never interrupting a turn: a manager that is busy, not running, or under another change is tried again every 10 minutes for 2 hours, then that day is skipped; a failure is not retried. Read when the broker starts, so a change takes effect at the next `lever apply` (which restarts the broker) or `lever reload`. Off with the state directory inside the tree. Record: `.lever-state/daily-reset.json`; `lever doctor`'s *daily reset* row. See [a new conversation every day](/operations/#a-new-conversation-every-day). |
| `resources` | map | no | 2 CPUs, no memory limit | The manager container's limits: `memory` (e.g. `1536MiB`, `3GiB`; `Mi`/`Gi` also accepted; at least `512MiB`, and no more than top-level `memory` when that is set) and `cpu` (cores such as `1` or `1.5`, or millicores such as `500m`; no more than top-level `cpus` when that is set; or `none` for no CPU limit). lever passes them to the manager's `podman run` as `--memory` and `--cpus`, as for a worker. `cpu: none` lets the container use all of the VM's vCPUs: a CPU limit only throttles a busy container and never stops a job, so on a dedicated host you can leave CPU uncapped and cap only memory. Past the memory limit the kernel kills a process inside that container only, so one agent cannot take the VM down. lever sets no separate swap limit, so where the guest has swap (`guest_profile: small`'s zram) podman lets a container use up to as much again in swap before that happens. Unset `cpu` gives a CPU limit of 2, and unset `memory` no memory limit; unset `cpu` is not the same as `none`. **Applied at the manager's next start:** `lever start` and `lever apply` write them into the manager's record before each start, so `lever stop && lever start` applies a change on the same conversation. Set `memory` (and `cpu`) for a manager that runs `nested_virt` or heavy builds, so an out-of-memory kill stays in its container instead of pressing on the whole guest; see [capping a manager that runs heavy work](/getting-started/requirements/#cap-a-manager-that-runs-heavy-work) and [system requirements & sizing](/getting-started/requirements/). |
| `even_more_dangerously_skip_permissions` | bool | no | `false` | Lets Claude Code in the manager container delete a critical path (`~`, `/workspace`, a mounted folder) with `rm` or `rmdir` without the confirmation it still asks under `--dangerously-skip-permissions`. lever sets Claude Code's `CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS` in the container to `0`, or to `1` when this is `true`. The confirmation can stall an unattended agent at a prompt, so set this on an agent that must clean up after itself without a person watching. Applied at the manager's next start (`lever stop && lever start`), like `resources`. |
| `allow_ports` | list of int | no | `[]` | Host tool ports the jail may reach over the host alias (`host.orb.internal`). **This opens a host-loopback port to the jailed agent** — the egress allowlist is the only thing standing between the guest and whatever is listening there, so list only ports you intend the agent to reach (host-side MCP servers, etc). The broker's admin port (`broker.admin_port`, default `8444`) is rejected at config load if listed here — it is unauthenticated and meant to be reachable only from the host loopback, never from the jail. |
| `obtain` | list of `{tool, op}` | no | `[]` | Capabilities this agent may self-obtain from the broker. Every agent is auto-granted `obtain: [{tool: llm, op: generate}]`. |
| `delegate` | list of `{tool, op, to: [...]}` | no | `[]` | Capabilities this agent may mint *bound to another agent* (`to`) to hand off. A delegated token is strictly narrower than what the delegator holds. |
| `agent_messages.max_open` | int | no | `remote.agent_messages.max_open` | The manager's own limit on unanswered messages it starts to one contact, `1` to `10`; see [`remote.agent_messages.max_open`](#remote). While agent messages are on, a change restarts the broker on the next `lever apply`. |

### `workers[]`

An unknown key in an entry of `workers[]`, `templates[]` or `rooms[]`, at any depth, is refused at load.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | Worker identity: its agent name, and its container `<project>--<name>`. |
| `dir` | path | **yes** | - | Worker directory, **relative to `tree`** and inside it. Mounted in place, so files the worker writes appear on the host. Must not be absolute or escape the tree (`..`). Must not equal, contain or lie inside the tree root's `.lever-files` (compared case-insensitively) while `remote.files` is on or a whisper or github tool is configured: those tools act on the manager's files there (`.lever-files/whisper`, `.lever-files/github`), and a worker mounting it could plant them. |
| `image` | string | no | `manager.image` | Container image for this worker. Set it to give a worker a different toolchain; omit to inherit the manager image (the common single-image case). `lever apply` loads **each distinct** image into the jail. Fixed in the worker's record when it is created; Lever runs it with `--pull=never`, so only the image apply loaded can run. |
| `image_tar` | path | no | inherited with `image` | The archive shipping this worker's own `image`, as for `manager.image_tar`. Requires `image`; a worker with no `image` runs the manager image and so ships in the manager's archive. One image ref may come from only one archive. |
| `model` | string | no | `manager.model` | The LLM this worker runs on, passed to `claude --model` as written: a model ID (e.g. `claude-opus-5-6`) or a name Claude Code itself accepts. Lever has no alias table. Omit to inherit the manager's model; with neither set, the worker runs on `claude-opus-5-6`. Resolved host-side from config, so the manager cannot choose it when it asks for a worker to be started. Create-time only: it is fixed in the worker's record, so a change reaches the worker at its next fresh start (`lever worker purge`, or a recycle). |
| `instructions_file` | path | no | - | This worker's standing instructions, as for `manager.instructions_file`. **Not inherited** from the manager — the manager's manual describes orchestration authority a worker must not hold — so a worker without it gets no lever instructions. The path is config-resolved on the host (the manager cannot choose it); the contents are read at each fresh dispatch, so an edit reaches the next newly created worker without a broker restart. Lever stores them with the worker's record (`.lever-state/runtime/instructions/<name>.md`) and, at every start, `lever-agent init` writes them as a managed block in the worker's `~/.claude/CLAUDE.md` (an agent that edits the block gets it back at the next start). At most 512 KiB. The task a manager sends with a dispatch is capped at 96 KiB (it travels in the worker's start file, not on a command line); the broker refuses an oversized one with 413 and the reason, whatever the worker's phase. |
| `claude_settings` / `after_compact_note` | map / string | no | - | This worker's own, as for `manager.claude_settings` and `manager.after_compact_note`. **Not inherited** from the manager. The broker stages them in the worker's enrolment envelope before every start and resume, so a changed value reaches the worker at its next start (a config change restarts the broker on the next `lever apply`). |
| `resources` | map | no | 2 CPUs, no memory limit | This worker's container limits, `memory` and `cpu`, in the notation of `manager.resources`. **Not inherited** from the manager. Lever passes them to the worker's `podman run` as `--memory` and `--cpus`. Unset `cpu` gives a limit of 2 CPUs, so one agent cannot take the whole VM; `cpu: none` removes the limit. Unset `memory` sets no memory limit. Fixed in the worker's record when the broker creates it; a resume reuses the record's limits, so a change reaches a worker at its next fresh start (`lever worker purge`, or a recycle) after the broker restarted (`lever apply` restarts it when the config changed). |
| `even_more_dangerously_skip_permissions` | bool | no | `false` | As for `manager.even_more_dangerously_skip_permissions`, for this worker. **Not inherited** from the manager. Create-time only: it reaches a worker at its next fresh start (`lever worker purge`, or a recycle). |
| `egress` | enum | no | unset | `closed` seals this worker to its own loopback and the broker's jail port on the host alias, whatever the instance's `egress` is, as [`templates[].egress`](#templates) does for a template's agents. Unset or `open`: what the instance's `egress` allows; `open` in an instance whose `egress` is `closed` is refused at load. Kept in the worker's runtime record: a later `closed` seals an existing worker at its next start or resume, and dropping `closed` does not open one until its record is made again (`lever worker recycle` or `purge`). See [a closed worker](/operations/#a-closed-worker). |
| `obtain` / `delegate` | list | no | `[]` | Same shape and meaning as `manager.obtain` / `manager.delegate`. |
| `agent_messages.max_open` | int | no | `remote.agent_messages.max_open` | This worker's own limit on unanswered messages it starts to one contact, as for `manager.agent_messages.max_open`. A change restarts the broker on the next `lever apply`. Templates have no such key: a contact lists only the manager and declared workers. |
| `sessions.max_sessions` | int | no | `500` | How many named sessions lever keeps for the worker (`lever worker session`); a switch to a new one past it is refused. `1` to `10000`. A change to `sessions` restarts the broker on the next `lever apply`. See [named worker sessions](/operations/#named-worker-sessions). |
| `sessions.max_size` | size | no | `256MiB` | The most one session's transcripts may take, compressed, to be saved; a switch away from a larger one is refused and the worker stays on it. `1MiB` to `512MiB`. |
| `sessions.max_total` | size | no | `20GiB` | The most all of the worker's stored sessions may take on disk, `recovered-` and `recycled-` ones included; a switch whose save would pass it is refused (`session-total`). At least twice `max_size` (two saves of a session are kept), at most `102400GiB`. |
| `sessions.expiry` | duration | no | `720h` | A stored session not saved for this long is deleted at the worker's next switch (never the active one). `1h` to 10 years. |
| `recyclable` | bool | no | `false` | Lets the manager discard this worker's record and start it fresh with a new task (`lever-manager agent recycle NAME --task "…"`), for a worker slot reused for new work that needs a fresh context. The recycle deletes what `lever worker purge` deletes: the worker's record, container and home (so the worker's **conversation is lost**) and the staged ticket, never the worker's `dir`. The broker allows it only for a worker that is suspended, stopped or in phase `error` and whose container is not running (read from the record and from podman in the jail), never the manager, and at most once a minute per worker. Off, only the operator discards a record (`lever worker purge`, or `lever worker recycle`, which does not need this setting: it is the manager's authority only). The broker reads it at start: `lever reload` after a change. While at least one worker sets it, the manager's `lever-operator` skill carries the recycle directions (`lever init` renders them); with none, the skill is unchanged. **On an instance with contact logins, setting it (and `lever init`) changes the manager's skill, so contacts cannot post to the manager until it starts fresh**, which needs a new conversation (`lever start --fresh` backs the old one up; `--keep-conversation` would keep the old skill too): plan the change with the manager's next fresh start (`lever start --fresh`), which it also needs to get a manager image whose `lever-manager` has the `recycle` verb. See [worker slots the manager recycles](/operations/#worker-slots-the-manager-recycles). `lever doctor`'s *worker recycle* row lists the recyclable workers. |
| `task_file` | path | no | - | A file holding the task this worker starts on when the **operator** starts it fresh with no task of its own: `lever worker start NAME` or `lever worker recycle NAME` without `--task-file`, and `autostart`. The manager's `agent start` never reads it (the manager names its own task). Same resolution and confinement as `prompt_file`: instance root, host-only, and **outside** the mounted `tree` (enforced at load), so an agent can't choose a worker's task through it. It must be a regular file, is trimmed, and is held to a worker's task cap of 96 KiB (a worker's task travels in its start file, not on a command line, so the manager's 15 KiB budget does not apply); the broker reads it at each fresh start, so an edit needs no restart, and a file that is missing, not a regular file or over the cap refuses the start with reason `config-file`. Omit it to start with no task. A resume never uses it: a worker's task is fixed when its record is created. |
| `autostart` | bool | no | `false` | Have `lever start` and `lever apply` bring this worker up once the manager is up: one `worker-autostart NAME` step per such worker, at the end of the plan (after `start-manager` and the remote proxy), one at a time. The step asks the running broker, over its operator socket, for what `lever worker start NAME` does with no `--task-file`: a running worker is left alone, an existing record (suspended, stopped, error) is resumed, and a worker with no record is started with its `task_file`. A failure (the running-worker cap, a refused resume, a worker that does not come live within 3 minutes) is a warning that names the worker and `lever worker start NAME` to retry; the bring-up still succeeds. It resumes a worker you stopped with `lever worker stop` as well: unset it to keep such a worker down. |

### `templates[]`

A template is the shape of agents that are spawned while the instance runs and destroyed when
their work is done, instead of a fixed worker slot. The operator spawns one with `lever agent spawn
TEMPLATE --task-file F`; the manager can too when `spawners` lists it. Every field of a spawned agent
comes from its template as configured when the broker started; the spawner picks only the task, a
label and what the template offers (a memory size, a subset of its grants, an input). The broker names each agent `<prefix>-<id>`, where `<id>` is 6 random characters (`a-z`,
`2-7`), and **never uses a name twice**: a destroyed agent's name stays revoked, so no certificate or
token it held ever names another agent. Its workspace is `<dir_root>/<name>`. A spawned agent is
driven like a worker (`lever worker resume|suspend|stop NAME`, `lever msg send --to NAME`), but is
never purged or recycled: `lever agent destroy` ends it. See [spawned agents](/operations/#spawned-agents).

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `name` | string | **yes** | - | Template name, as `spawn` names it. Same shape as a worker name; must not be the name of the app, the manager or a worker. |
| `prefix` | string | no | `name` | Start of every agent name. At most 56 characters. Two templates may not share one, and no worker, the app or the manager may have a name shaped like `<prefix>-<6 characters>`. |
| `dir_root` | path | **yes** | - | Directory, **relative to `tree`**, that holds the agents' workspaces. Not the tree itself. Disjoint from every worker `dir`, every other template's `dir_root`, `manager.read_only`, every shared folder and `.lever-files`, as a worker `dir` is: it counts as one in every overlap check and pin. |
| `image`, `image_tar`, `model`, `instructions_file`, `claude_settings`, `after_compact_note`, `obtain`, `delegate` | | no | as for `workers[]` | Same meaning as on a worker, for every agent of the template. A template's agents mount no shared folder. |
| `image_build` | map | no | - | A recipe Lever builds the template's image from, in its own VM, instead of `image` or `image_tar` (naming both is refused): `context` (a directory at the instance root, **outside `tree`**, holding a Containerfile and the files it `COPY`s; no link in it, at most 64 MiB, 5000 files and 16 levels), `containerfile` (a file of the context; default `Containerfile`) and `args` (build arguments, `NAME: value` with upper-case names and values of letters, digits and `. _ : / @ = + , -` only, since a value reaches a command line; `BASE` is fixed; they are not secret: they show in the build output, its log and the image's history). The build runs on the manager's image, which the recipe names as `ARG BASE` and `FROM ${BASE}`, with no pull, and never gets a credential or the broker. The image's name is `lever.local/build-<template>:<16 hex>`, a hash of the context, the Containerfile, the arguments, the base image, Lever's version and the Jail ABI: a change to any of them is a new image, built at the next `lever start` or `lever apply` (step `build-image`), and one already in the VM is never built again. Agents already running keep the image they started on (`lever agent update` moves one); after a build, older built images that no agent record uses are removed. A failed build fails the step, names the template and keeps its output in `.lever-state/image-builds/<template>.log`. Only `lever.yaml` (or a [`templates_dir`](#top-level) file) names a recipe, never an agent or a remote caller. See [Building a template's image](/operations/#building-a-templates-image-from-a-recipe). |
| `resources` | map | **yes** (`memory`) | - | Container limits, as for a worker. `memory` is required: it is what an agent counts against the memory budget (`broker.memory_budget`), and the default size when `memory_sizes` is set. |
| `memory_sizes` | list | no | `[resources.memory]` | The memory limits a spawn may choose with `--memory`, such as `[4GiB, 8GiB, 14GiB]` (at most 8, each as `resources.memory` takes it, no size twice; lists, records and `--memory` spell them as whole `GiB`, else `MiB`, so `8Gi` is `8GiB`). `resources.memory` must be one of them: it is the default. The size is fixed when the agent is created and kept in its record; another size means a new agent. A size the template does not offer is refused (`bad-memory`). The largest size, with the manager and 1GiB for the guest, must fit in the VM's `memory`. |
| `even_more_dangerously_skip_permissions` | bool | no | `false` | As for a worker, for every agent spawned from this template. |
| `max_instances` | int | **yes** | - | How many of its agents may exist at once (any phase but destroyed), 1-100 and at least `max_running`: it bounds disk and agent records. A spawn past it is refused (`template-full`). |
| `max_running` | int | **yes** | - | How many of its agents may run at once. Every start and resume of one is admitted against it, as against `broker.max_running_workers` (`template-busy`) and the memory budget (`memory-busy`). It no longer reserves `max_running` × `resources.memory` of the VM: the memory budget decides at each start. |
| `on_destroy.workspace` | enum | no | `archive` | What destroy does with the workspace: `archive` packs it into `.lever-state/agent-archives/<name>/workspace.tar.gz` (0600, next to the agent's conversation backup) and removes it from the tree, so `lever agent restore` can seed a new agent from it; `remove` deletes it; `keep` leaves it. An archive that fails (past 8 GiB, 200,000 entries or 15 minutes) keeps the workspace. |
| `spawners` | list | no | `[operator]` | Who may spawn from it: `operator` (always) and `manager`. A template that lists `manager` may obtain only capabilities the manager obtains itself and may delegate nothing, and only the manager may delegate to its agents (`template:<name>`): a manager never spawns an agent wider than itself. The manager drives, messages and destroys only the agents it spawned, and spawns at most 4 a minute and 200 a day. |
| `idle_suspend` | duration | no | `0` (off) | Suspend an agent that has waited at its prompt this long (`5m` to `720h`). The broker looks once a minute; suspend keeps the conversation, and a resume or a wake brings the agent back. |
| `rooms` | list | no | `[]` | Rooms of `rooms[]` that every agent of the template joins, whoever spawned it: an agent the operator spawned and one the manager spawned are both in the room. Each must be declared in `rooms[]`, and none twice. Read from the config the broker runs on, so dropping a room here takes every running agent of the template out of it. Refused with `messaging: none`. |
| `messaging` | enum | no | unset | `none` seals its agents: they are in no room. The broker refuses every message from one and to one: `lever-manager msg send` (the manager's and a peer's, whatever room its template or `rooms[]` names), `chat_send`, and posts from the chat page, so operator logins and contacts cannot chat with it. The operator's host note `lever msg send` still goes through. The manager cannot read its inbox, nor can the agent itself. Its workspace is still in the tree, so files remain a channel. Its `lever-agent` skill says messaging is off. Fixed when the agent is spawned and kept in its record, so a later change never unseals it; setting `none` on a template also seals its running agents' messaging at the next broker start. Unset is lever's messaging as for any worker. |
| `input_root` | path | no | - | A host directory, outside the tree, whose direct subdirectories a spawn may name with `--input NAME`: the broker copies the one named into the new agent's workspace as `input/`, and the agent sees that copy read-only at `/workspace/input`, at every start. Unset: its spawns take no input (`bad-input`). Absolute, `~/…`, or relative to the directory of `lever.yaml`. Refused at load when it lies in the tree or the state directory, when it holds one of them, the instance directory, your home directory or a secret or private path the config names, and when it and another template's overlap without being the same directory. See [an input](/operations/#giving-an-agent-an-input). |
| `cache` | list | no | `[]` | Tree directories every agent and run of the template mounts **read-only**, each `{host: DIR, path: /cache/NAME}`: `host` is relative to `tree` (or absolute inside it), `path` is `/cache/` and a name of lowercase letters, digits, `.`, `_` and `-`. Once the manager holds it read-only (restart the manager after adding one, then fill it), nothing in the jail can write it: no worker `dir` or `dir_root` may overlap it either. Only trusted code on the host fills it, copying files in, never hard-linking them. Refused at load when `host` lies outside the tree, is not a clean path, is reached through a symbolic link, overlaps a worker `dir`, a `dir_root`, a shared folder, `manager.read_only` or the state directory, has a path component named `.lever`, `.lever-state` or `.lever-files` (in any case), or overlaps another template's cache without being the same directory; and when `path` is not `/cache/<name>` or two entries of the template share it. A cache missing on the host stops the manager's start and refuses each spawn and resume, naming the fix. See [sharing a cache between jobs](/operations/#sharing-a-cache-between-jobs). |
| `egress` | enum | no | unset | `closed` seals every agent of the template to its own loopback and the broker's jail port on the host alias, whatever the instance's `egress` is: the model (`/llm`, without the model API's server-side tools, remote MCP servers or sources by URL: [the model API under closed egress](/security-model/jail/)), its broker tools and its messages work, and everything else is refused at once over IPv4 and IPv6, DNS, the LAN, the guest and `manager.allow_ports` included. Unset or `open`: what the instance's `egress` allows (a `kind: command` template's unset is `closed`; see below); `open` in an instance whose `egress` is `closed` is refused at load, since a template never widens the jail. Kept in the agent's runtime record: a later `closed` seals an existing agent at its next resume, and dropping `closed` never opens one. See [a closed template](/operations/#spawned-agents) and [security-model §2.2](/security-model/jail/). |
| `max_runtime` | duration | no | `0` (off) | Bound each agent's life from its spawn (`5m` to `720h`). The deadline, spawn time plus `max_runtime`, is fixed in the agent's record when it is spawned (a restore is a new spawn, with a new deadline). Past it every start, resume and wake through the broker is refused (`past-deadline`), and the broker, which looks once a minute, does what `on_deadline` says. `lever agent list --json` and remote-verb `list --json` give each agent's `deadline` and `on_deadline`. |
| `nested_virt` | bool | no | `false` | **Lima on an x86_64 Linux host only**, like the top-level [`nested_virt`](#top-level), and with the same checks of the host and of the guest's device. Every agent of this template gets `/dev/kvm`, so it can run VMs in its container. No other agent gets it: not the manager, a worker, or another template's agent. An agent gains or loses it at its next start or resume, on the same conversation; a running one keeps what it started with. Turning it on sets the guest up as the top-level key does (the udev rule, and `guest_kernel: hwe` unless set) at the next `lever start`; an agent's start is refused while the guest's device cannot be used. An existing VM that shows `/dev/kvm` needs no recreate; see [VMs in a template's agents](/operations/#vms-in-a-templates-agents). A template that lists `manager` in `spawners` may set it only when the manager has it too. Not for `kind: command`. Doctor row *agents' nested virt*. **Security:** it opens the same kernel code as the top-level key, to agents that share the VM with every other agent of the instance; read [security-model §2.4](/security-model/jail/) first. |
| `max_budget` | integer | no | `0` (none) | The most tokens one agent of the template may use (`1000` to `1000000000000`), counted from what the Anthropic API reports for its calls through the broker's `/llm` path: input, output and cache tokens. Needs a state directory outside the tree, where the broker keeps its usage ledger. `lever agent spawn --budget N` sets a lower budget, fixed in the agent's record (a restore is a new spawn and gets the template's maximum). Before each call the broker checks the count: once it has reached the budget the call is refused (`budget-spent`, HTTP 403, so the client does not retry), and every call until the agent is destroyed. A call under way finishes, and calls that run in parallel are each checked before they start, so the overrun is the tokens of the calls in flight. A call whose answer was cut short (the agent closed the stream early) is charged at least what the bytes it received suggest, about four to a token. If the broker cannot read its usage ledger, a budgeted agent's calls are refused rather than counted from zero. `lever agent list --json` and remote-verb `list --json` give each agent's `budget` and `budget_used`, and each template's `max_budget`. |
| `on_deadline` | enum | no | `stop` | What the broker does past `max_runtime`: `stop` stops the agent (its record and conversation are kept, and it is stopped again on the next pass if anything wakes it: destroy it when you are done with it), or `destroy` destroys it as `lever agent destroy --stop` does, conversation backup and `on_destroy` included (in the background; one that fails is tried again 10 minutes later). Needs `max_runtime`. |
| `kind` | enum | no | `agent` | `command` makes each instance a **command run**: `command` runs once in a container of the template's image, with no Claude, no model, no credential, no broker identity and none of an agent's environment, and Lever records how it ended. See [command runs](/operations/#command-runs). |
| `command` | list | with `kind: command` | - | The argv a command run runs, in `/workspace`, found on the `PATH` agents get: `[make, test]`, or `[sh, -c, "make test"]` for a shell line. Only `lever.yaml` sets it: no spawn, remote caller or page can name or change it. At most 64 elements and 16 KiB; no control characters but newline and tab, and none in the first element. Refused on an agent template. |

A template of `kind: command` needs `command` and `max_runtime` (its run's hard bound, enforced by
podman even with the broker down), and refuses at load what only a Claude agent has: `model`,
`instructions_file`, `claude_settings`, `after_compact_note`, `obtain`, `delegate`,
`rooms`, `messaging`, `idle_suspend`, `even_more_dangerously_skip_permissions`, `manager` in
`spawners` (only the operator and remote callers start a run) and `on_deadline: destroy` (a run is
ended at its deadline and kept, with its result, until it is destroyed). No delegate may name
`template:<a command template>`. Its `egress` unset is `closed`, not the instance's: a closed run
reaches nothing at all, the broker included; `egress: open` gives
it the instance's egress. `image`, `image_tar`, `resources`, `memory_sizes`, `max_instances`,
`max_running`, `on_destroy`, `input_root`, `cache`, `dir_root` and `prefix` mean what they mean for agents.

A delegate's `to` may name `template:<name>`: the grant then holds for the **active** agents of
that template, and for none that is being spawned or destroyed. Which ones depends on who
delegates: the manager's delegate reaches only the agents the manager spawned (from templates that
still list it in `spawners`), a spawned agent's only the agents of its own spawner, and a
configured worker's every one.

While the state directory is inside the tree, no agent runs: `lever start` and `lever apply` refuse
to start the manager, and the broker wires no template and runs no worker or spawned agent. The
manager could rewrite the registry and the agent records there. A configured worker, the app or the manager may not take a name a spawned agent
used (the broker refuses to start).

### `rooms[]`

Two parties, agents or people, may message each other only if one room holds both. Every
message is a post in a room, stored on the [chat server](/chat-server/), and every member of the
room can read it; mentions choose the agents it is delivered to (no mention: every agent in the
room but the sender; see [rooms and mentions](/remote-access/#rooms-and-mentions)). Rooms come from
this file, from the broker's record of each spawned agent, and from the rooms operators make on
the chat page ([rooms made on the page](/remote-access/#rooms-made-on-the-page)), which never mix
with these. Each room has a record this instance signs ([the chat system](/chat-server/)). No agent and no contact can make a room or join one.
The rooms that exist without a `rooms[]` entry:

- **A worker and the manager.** Every declared worker shares a room with the manager.
- **A spawned agent and the manager**, while the manager spawned it and its template still lists
  `manager` in `spawners`. An agent the operator spawned has no room with the manager.
- **A person and an agent.** An operator login has a room of two with every agent that is not
  sealed; a contact with each agent in its `agents:`.

A sealed agent (`messaging: none`) is in no room at all. Any other pair of agents needs a
`rooms[]` entry, or a template that names one:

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
| `name` | string | **yes** | - | Room name, as a template's `rooms` names it. Same shape as a worker name; unique. At most 64 rooms. |
| `members` | list | no | `[]` | Declared workers, or the manager by the app name (the names `allowed_users[].agents` takes). None twice. A spawned agent joins through its template's `rooms`, never here. |
| `people` | list | no | `[]` | Logins of `remote.allowed_users`, compared without case, none twice. A person is in a configured room only if this lists its login: being an operator puts nobody in one. A contact here must also be on `remote.room_contacts`, and then no template may name the room ([contacts in rooms](/contacts-in-rooms/)). People count as parties only while remote access is on. `members` and `people` together hold at most 64. |

An unknown key in an entry is refused at load (`config: rooms[plans] has unknown key "shard" (line 9); keys are ...`).

A room needs two parties: two members, one member and a template that names it, or a template that
names it with `max_instances` of 2 or more. The names `candidates` and `instances` are reserved. An agent may also
write to itself while it is in any room (the manager always may). The broker reads `rooms` at
start; `lever apply` restarts it when a room or `remote.room_contacts` changes, and a queued
message whose sender or recipient left the room is dropped at delivery and its sender told. An
agent or a contact added to a room reads it from when it joined. **Renaming a room makes a new room
with no history**: a room's id is derived from its name. The old room is retired: its agents leave it,
and operators can still read it until the cap of 256 retired rooms deletes it.

### `chat`

Where the instance's chat is kept, and which other instances it trusts. See [the chat
system](/chat-server/). The block refuses unknown keys.

```yaml
chat:
  server: local                                # the default
  # server:                                    # opt-in: a central chat server, run by a hub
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
  #       max_rooms: 16
  #       wake: false
  #       read_all: false
```

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `server` | `local` or object | no | `local` | `local`: a child of the broker on the host, with its store in `.lever-state/chat/store/`. An object names a central server, run by a [hub](/hub/), and all three of its keys are required. The broker never falls back from one to the other. Changing it moves no message: the broker writes this instance's room records to the new server, and the rooms start empty there. A change to any of its keys takes effect at the next `lever apply`, which restarts the broker. |
| `server.url` | string | yes, central | - | `https://<host>[:<port>]`, no path, query or user. |
| `server.card` | path | yes, central | - | The hub's chat server card, written by `lever identity card --server` on the hub (`lever identity show --server` prints it with its fingerprint). Read at load; it may not be in the tree, the file itself may not be a symbolic link, and it must be a card of kind `server` with a valid signature. |
| `server.fingerprint` | string | yes, central | - | The card's fingerprint, eight groups of four lower-case hex digits, got from the hub's operator by another channel. A card whose fingerprint differs fails the load: this is the pin. |
| `instances` | list | no | `[]` | Pins of other instances of the central server ([pinning](/chat-server/#pinning-other-instances)). A key is trusted only as this instance's own or a key pinned here: a message signed by any other key is unverified (shown, marked, never for an agent). At most 64, each id once; two ids that share their first 16 hex digits are refused. Needs a central `server`. On a hub with `serve` it is refused: `serve.instances` are the hub's pins. |
| `instances[].instance` | string | **yes** | - | The instance's id (`lever identity show` on it). |
| `instances[].fingerprint` | string | **yes** | - | Its fingerprint, from its operator by another channel. With no `card`, the key is learnt from that instance's own entry in a record it owns that lists this instance, on a full fingerprint match; until then its records do not verify, no `remote` room with it is written, and `lever doctor`'s `chat` row says "its key is not known yet". After that instance rotates its key, change this (or `card`); the new key is learnt the same way at the next start. |
| `instances[].card` | path | no | - | That instance's card (`lever identity card` on it), checked at load against `instance` and `fingerprint`: the key is known at once. Same file rules as `server.card`. |
| `instances[].name` | string | no | - | This instance's label for it, shown on pages and in a `remote` room's name in place of the id's digits. Lower-case letters, digits and hyphens, at most 63, starting with a letter or digit; two pins may not share one, and it may not be exactly 16 hex digits (an id's form). |
| `instances[].url` | string | no | - | The address of that instance's own page, `https://<host>[:<port>]` written exactly (a host name, no IP v6 literal, path, final `/`, query, fragment or user). The chat page then gives an operator, in a room's members, a link to that page (`<url>/lever/chat`) and links to each agent's chat and terminal there (`<url>/lever/go/<agent>/chat` and `/terminal`), through the "This link leaves Lever" dialog, in a new tab; the person signs in there. Unique among the pins, not this instance's own `remote.base_url`, and needs `remote.enabled`. Lever never calls it; with `frames` the browser loads it. |
| `instances[].frames` | bool | no | `false` | Show that instance's agents in place on the chat page: the terminal (watch only, unless that instance sets `remote.hub_typing`) and the details, in a frame from `url` ([how](/hub/#an-agents-terminal-in-place)). Needs `url`, and this page's origin in that instance's `remote.hub_origins`. At most 16 pins. |
| `instances[].join` | object | no | - | Take part in the rooms that instance owns ([joining another instance's rooms](/chat-server/#joining-another-instances-rooms)), and own a `remote` room for each agent in `agents`. Refused on a hub. |
| `instances[].join.agents` | list | **yes**, with `join` | - | This instance's agents that may take part: a declared worker, the manager by the app name, `template:<name>` (every live agent spawned from that template), or `"*"`, quoted (every agent of the instance, short-lived spawned ones included). A pattern covers agents spawned later, with no restart ([patterns](/chat-server/#joining-another-instances-rooms)). `template:<name>` must name a declared template that is not `kind: command` or `messaging: none`; an entry listed twice is refused. Only the ones a room's record lists take part in it. |
| `instances[].join.operators` | list | no | `[]` | Logins of that instance whose messages count here as an operator's: in rooms it owns and this instance joined, and in this instance's `remote` rooms with it, while its key matches the pin. At most 32. Every other person of that instance is information. |
| `instances[].join.max_rooms` | int | no | `16` | The most rooms of that instance joined, counting by room id; 1 to 64. At most 64 live rooms of one owner are kept, and at most 32 are shown to people. |
| `instances[].join.wake` | bool | no | `false` | `true` gives `join.operators` a local operator's wake: their message to a stopped agent in a `remote` room starts it. Off, it is queued until the agent runs. |
| `instances[].join.read_all` | bool | no | `false` | `true` lets this instance's agents read, with `chat_history`, every message, since they joined, of the rooms that instance owns, and that instance's messages in this instance's own rooms: also those addressed to others and those that came too late to be delivered ([what it opens](/chat-server/#reading-a-whole-shared-room)). Off, they read only what Lever delivered to them. |
| `serve` | object | hub only | - | This hub runs the central chat server ([a hub](/hub/)). Refused without `hub:` ("config: chat.serve needs hub: (an instance with agents never listens for chat)"); a hub sets exactly one of `serve` and a central `server`. |
| `serve.listen` | string | **yes**, with `serve` | - | One literal IP address of this host and a port. An unspecified address in any form, an empty host, a host name, or the hub page's own address is refused. |
| `serve.instances` | list | **yes** | - | The instances served: at least 1 and at most 64 entries, each `{instance, card, fingerprint, name, url, frames, quota}`; an empty or missing list fails the load. The only way in: a key no entry pins fails the handshake. `card` is that instance's card (`lever identity card` on it) and is required. |
| `serve.instances[].url` | string | no | - | As `instances[].url`: the hub page links that instance's agents to its own page. |
| `serve.instances[].frames` | bool | no | `false` | As `instances[].frames`. |
| `serve.instances[].quota` | object | no | defaults | `posts` (an hour, 2000), `bytes_mib` (an hour, 16), `store_mib` (256), `rooms` (512), `files_store_mib` (the files in the instance's rooms, 2048), `files_bytes_mib` (the files it sends in an hour, 1024). 0 or left out is the default. `rooms` bounds the instance's own rooms that are not deleted, live and retired together: a record that would add one more is refused (507 `full`); a new revision of a room it has is accepted, and a deletion frees a place. The cap of 512 live and retired records still applies. |
| `hooks` | list | no | `[]` | Your own services that add links to messages on the chat page ([chat hooks](/chat-hooks/)). At most 4. Needs `remote.enabled`. Also on a hub. |
| `hooks[].name` | string | **yes** | - | The hook's name, sent with each call. Each once. |
| `hooks[].socket` | path | **yes** | - | The Unix socket the service listens on, outside the tree, at most 103 bytes. It must belong to the user Lever runs as or to root, in a directory only they can write to; checked at each call. |
| `hooks[].rooms` | list | unless `all_rooms` | - | The rooms it reads, 1 to 64: the name of a room of this instance (`rooms` or one made on the page), or a room id. A room of two or of another instance is named by its id. |
| `hooks[].all_rooms` | bool | no | `false` | Instead of `rooms`: let it read every room on the chat page, direct chats and rooms made later included. |
| `hooks[].links` | list | **yes** | - | The addresses its links may start with, 1 to 16: `http` or `https`, ending in `/`. |
| `hooks[].contacts` | bool | no | `false` | Let it read a room while the room holds a contact, who then sees its links too. |

**Removed keys.** The keys of an earlier pre-release's shared rooms, hub joins and standalone server
are refused at load, each in one line that names the key, its line and its replacement: make the room
on its owner's page and give the other instances `chat.instances[].join`; run the server on a hub
with `chat.serve`. The list is in the
[changelog](https://github.com/stevegeek/lever/blob/main/CHANGELOG.md).

### `hub`

`hub: {}` marks a [hub](/hub/): no backend, tree, manager, agents or credential. It runs the central
chat server (`chat.serve`) and the chat page of its operators, who make rooms there with agents of the
instances it serves. It is run by `lever hub serve [CONFIG]`; every command that acts on a jail (`start`,
`apply`, `reload`, `stop`, `destroy`, `health` and the rest) refuses it in one line.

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
| `hub` | `{}` only. `hub:` with no value, a scalar or any key under it fails the load, with the form to write. |
| top level | Only `name`, `description`, `hub`, `chat` and `remote`. Any other key fails the load, naming it and its line. |
| `name` | Required, as for any instance; it is the name on the hub's identity card, not an agent. |
| `chat` | Exactly one of `serve` and a central `server`. With `serve`, `chat.instances` is refused. `hooks` as on an instance. Cards are absolute after resolution (relative to `lever.yaml`), with no `..`, and not symbolic links. |
| `chat.serve.instances[].wake` | Optional: `command`, a list of a program by its absolute path and its arguments (no shell), and `min_interval`, `1m` to `24h`, default `5m`. The hub runs it when a message waits for an agent of an instance that is not connected ([waking an instance](/hub/#waking-an-instance-that-sleeps)). |
| `chat.instances[].join` | Refused: a hub has no agents. |
| `remote.enabled` | Must be `true`. |
| `remote` | Only `enabled`, `port`, `base_url`, `allowed_users`, `identity_header`, `bind`, `push` ([as below](#remote), off by default; [on a hub](/hub/#notifications)) and `files` ([as below](#remote), off by default; `shares` has no effect: a hub has no agents). `bind` must be a loopback address (and the listener is loopback in code whatever it says). Every other key (`voice`, `room_contacts`, `labels_file`, `agent_messages`, `allow_wildcard_bind`, `trust_forwarded_host`) is refused. |
| `remote.allowed_users` | Operator logins only, each with an optional `handle`: a hub has no agents, so no contacts, and no `agents`, `see` or `voice`. Every login may make and delete the hub's rooms. |
| `lever.yaml` | Yours or root's, never writable by group or others: it names who acts as the hub's operators. |

### `shared_folders[]`

A shared folder is a tree directory that the agents you name mount at the same path,
`/shared/<name>`: read-write for each writer, read-only for each reader. It is the one way to give
workers a common directory; without it a worker mounts only its own `dir`. Typical uses: reference
material every worker reads, a hand-off folder one worker fills for the others, build outputs, or
reviewed tools that one agent publishes and the rest run. **Off unless listed**, and every mount is
opt-in per agent.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `path` | path | **yes** | - | The folder, relative to `tree`, spelt like a `manager.read_only` entry: a clean ASCII relative path, no `..`, `./`, trailing slash or `.`, none of `$ ~ : ,`. Must not overlap another shared folder, a `manager.read_only` entry or **any worker `dir`** (compared case-insensitively): a worker mounts its own dir read-write, so a folder in or over one would be writable whatever `writers` says. No component may be `.lever`, `.lever-state` or `.lever-files` (directories lever writes for the host). |
| `name` | string | no | last component of `path` | The mount name: the folder appears at `/shared/<name>` in every agent that mounts it. Must match `^[a-z0-9][a-z0-9._-]{0,62}$` and be unique. |
| `writers` | list of agent | no | `[]` | Agents that mount the folder **read-write**: declared worker names, or the instance `name` for the manager. May be empty when only the host writes the folder. |
| `readers` | list of agent | no | `[]` | Workers that mount it **read-only**: declared worker names, or `"*"` alone for every worker that is not a writer. Quote the star (`readers: ["*"]`): a bare `*` is YAML alias syntax and the file does not load. The manager may be named but need not be (see below). |

At least one of `writers` and `readers` must name an agent, and nobody may be in both.

- **The manager always sees the folder.** It mounts the whole tree. Unless it is a writer, it gets
  the folder read-only at **both** its tree path and `/shared/<name>`, like a `manager.read_only`
  entry. A manager that writes the folder mounts it read-write at `/shared/<name>`, and the folder
  is **pinned** in its tree (bind-mounted over itself). Either way every directory between the tree
  root and the folder, and every worker `dir`, is pinned too, so the manager can neither move the
  folder away nor swap it, or a worker dir, for a link that a worker would then mount.
- **A worker that is not listed sees nothing of it.**
- **The host checks every mount source.** Every `lever apply`/`lever start` that starts or resumes the
  manager, and the broker before every worker start and resume, refuse a folder that is missing or
  reached through a symbolic link. Create the folder before you start the agents. Right before it
  creates the manager, `lever apply` also refuses a file in a folder that has a hard link
  **outside** it (another name for it elsewhere could edit it), and a directory in it that it
  cannot read: copy such a file in instead of linking it, and keep the folder readable. Hard links with every name inside the folder are fine. Nothing re-checks hard links
  later: no new link across the folder's boundary can be made from a container.
- **Workers wait for the manager's pins.** While any folder is configured, the broker refuses to
  start or resume **any** worker unless the manager container holds its whole tree plan (checked
  as the `manager.read_only` tool guard checks it: the configured mounts, then, for a running
  manager, its live mounts from the guest side). A manager with no container, or a stopped one
  whose configured mounts hold the plan and whose planned directories all exist on the host,
  passes. A manager started before the current plan (a
  folder or a worker added since) lacks pins: run `lever stop && lever start`, which starts it on the
  current plan with the same conversation.
  When lever cannot read the mounts or the worker's record, the start or resume is refused with
  "retry".
- **New contents show at once.** It is a bind mount: files a writer adds appear in every reader
  without a restart. **Change the folder's contents in place; never replace the folder itself**
  (`rm -rf` and recreate, a rename-based deploy): a mount stays on the directory that existed when
  the container started, so agents would go on seeing the old one. `lever doctor` finds a replaced
  folder in a running reader (writers' mounts are checked by configuration only); recreate the
  agents it names.
- **Symbolic links inside the folder are the writers' business.** A link resolves in the container
  that follows it, so it reaches only what that agent can already see.
- **No host program may live in a shared folder,** and neither may `remote.labels_file` when a
  worker writes the folder. Config load refuses a tool `command` whose program or script resolves
  inside one: a writer could change it, and no shared folder excuses one the way
  `manager.read_only` does.
- **Changes restart the broker; workers need a fresh record, the manager a restart.** The broker
  reads `lever.yaml` only when it starts, and a change to `shared_folders` or `manager.read_only`
  changes its config hash, so the next `lever apply` (or `lever reload`) restarts it with the new
  plan. A worker's record keeps its mounts for life, so adding a folder, or changing who may read or
  write it, reaches a worker only once it is created again: after `lever worker purge` (or the
  manager's `agent recycle` for a recyclable worker) and a new dispatch. The manager's record follows
  the config at each `lever start` and `lever apply`, so the change reaches it at its next start
  (`lever stop && lever start`), on the same conversation. **The broker refuses to resume a worker whose
  record holds a shared mount the config no longer grants** (removed, or read-write where it is now
  read-only), and names the purge. It also refuses a resume when it cannot read the record
  ("retry"), with or without a folder configured: a record may hold a `/shared` mount left from
  before the folders were removed. A mount
  the config adds that an older worker lacks is not refused: that worker goes without it until it is
  created again. A running manager that lost access keeps its old mounts until its next start
  (`lever stop && lever start`), and `lever doctor` fails meanwhile. `lever doctor`'s *shared
  folders* row compares every agent's mounts with the plan (a leftover or wider mount fails, a
  missing one warns) and checks running readers' mounts from the guest side; the *manager read-only
  paths* row covers the manager's tree-path protection and pins.

**Security:** a shared folder is a deliberate channel from its writers to its readers. Whatever a
writer puts there, every reader (and the manager) can read and may run, so a compromised writer can
influence what the other agents do. Grant `writers` only to agents you would trust with that, and
see [security model §4.5](/security-model/worker-isolation/#45-opt-in-shared-folders).

### `security`

Opt-in image policy applied to `manager.image` and every worker image. Both default off, so existing
configs are unaffected until you turn them on.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `allowed_image_registries` | list of string | no | `[]` (off) | An image is allowed only if it equals, or is prefixed by `<entry>/`, one of these entries, a registry host and/or namespace prefix (e.g. `lever.local`, `ghcr.io/myorg`). Matched on whole path components (`lever.local` allows `lever.local/x` but not `lever.localevil/x`). The check applies to the name as configured. Empty ⇒ any registry. Stops a config from running an image from an untrusted source (the image is the code that runs as the manager/worker, with the projected credential). |
| `require_image_digest` | bool | no | `false` | When `true`, every image must be pinned by **content digest** (`…@sha256:<hex>`) rather than a mutable tag like `:latest`. Guarantees you run exactly the bytes you vetted (a tag can be re-pointed to different content later). |

> **Note:** these are enforced at config-load (host side), so they bound what `lever apply` loads and
> what the manager/workers declare. `lever-manager agent start` takes no image argument; the broker
> resolves each worker's image from the validated config.

### `broker`

The host-side capability broker (outside the jail) that holds the real credential and mints
CN-bound, short-lived capability tokens. See [security-model §6](/security-model/credentials/).

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `api_key_file` | path | **yes**, or `oauth_token_file` | - | A file holding the real Anthropic Console key. Read host-side by the broker `/llm` proxy and injected into the upstream request; **never enters a container.** Must be **`0600`** (rejected otherwise), and must resolve **outside** the mounted `tree` (enforced). See [providing the Console key](#providing-the-console-key). |
| `oauth_token_file` | path | **yes**, or `api_key_file` | - | Instead of `api_key_file`: a file holding a **Claude subscription OAuth token** (`claude setup-token`). Each agent holds only its capability, and the broker `/llm` proxy sends this token upstream as `Authorization: Bearer`, adding the `oauth-2025-04-20` beta to the agent's own. It sends only the request headers Claude Code needs (`Anthropic-Beta`, `Anthropic-Version`, `Content-Type`, `Accept`, `User-Agent`, `X-App`) and returns only `Content-Type`, `Content-Length`, `Request-Id`, `Retry-After`, `Retry-After-Ms`, `X-Should-Retry` and `Anthropic-Ratelimit-*` (so agents see how close the subscription is to its limits, but no organization id or cookie). It must hold the token alone, on one line. The file is read on every call, so a rotated token needs no restart, and a file that is unreadable, empty or not `0600` fails the call. **Never enters a container**. Same `0600` and outside-the-tree rules as `api_key_file`; set one of the two, not both. Calls are metered in the usage ledger like Console-key calls. |
| `llm_upstream` | string (URL) | no | `https://api.anthropic.com` | Overrides the `/llm` proxy target, e.g. to route through an LLM proxy that speaks the Anthropic Messages API. **Operator-set only, never client-controlled** (no SSRF: the broker always streams to this one fixed host); it still injects the real Console key host-side and strips the inbound capability token first. |
| `jail_port` | int | no | `8443` | mTLS port the in-jail agents reach the broker on (allowlisted in the egress rules). Defaults to 8443; set an explicit port only to run several instances' brokers on one host at once (see [two instances on one host](/operations/#two-instances-on-one-host)). |
| `admin_port` | int | no | `8444` | **Loopback-only** unauthenticated admin port (`/register`, `/revoke`, `/bump-epoch`, `/bootstrap`, `/epoch`); bind is rejected if non-loopback. Defaults to 8444. A second instance on the host needs its own; `lever apply` refuses a broker on this port that reports another instance's id. |
| `grant_ttl` | duration | no | `24h` | Capability token lifetime. A backstop only: the per-call epoch/revocation check is the real cut, so a session-scale TTL is safe (and must outlive the 12h renew cycle). |
| `ticket_ttl` | duration | no | `10m` | Lifetime of a one-time enrolment ticket (the manager-bootstrap and agent-enrol tickets minted at apply). Short by design; only needs to outlive container boot. |
| `manager_identity` | string | no | `manager` | The capability CN the manager enrols under (its certificate identity at the broker), distinct from its agent name (`name`). |
| `auto_reenrol` | enum | no | `all` | Which agents the broker auto-heals after a **natural** mTLS-leaf lapse (`all` \| `manager` \| `off`). When an agent's short-lived client leaf ages out while renewal couldn't run (host asleep, instance idle), the broker's handshake verification proves the presented cert is its own CA's, valid in every way but time — never a revoked or foreign identity — then re-stages a fresh one-use enrolment ticket and bounces the agent so boot re-enrols (conversation preserved via resume). Attempts are audited (`op=reenrol`) and bounded (10&nbsp;min cooldown, 3 per burst). `lever revoke` always wins: revoked identities are never healed. Every agent's fresh ticket, the manager's included, is staged in its own start directory in the guest, never in the tree. |
| `max_running_workers` | int | no | `0` (no cap) | The most workers that may run at once (1-1000). The broker refuses, with 409 and a message naming the cap and the workers that hold it, any start, resume (`lever-manager agent start`/`resume`), recycle (before it deletes anything) or chat-page wake that would bring up a worker while this many **other** workers are running or starting; the re-enrol healer does not resume a stopped worker past it either (a bounce of a running worker is not counted). The manager does not count. The count is read from the agent records and podman: every agent in the instance except the manager that is not suspended, stopped or in phase `error`, or whose container reads live; a phase lever does not know counts, and so does a start the broker admitted that the records do not show yet. A failed read of the records refuses the start. The cheapest way to keep a small machine from thrashing; see [system requirements & sizing](/getting-started/requirements/). It is a resource guard, not a containment boundary: phase and container status are text an agent can report about itself. |
| `memory_budget` | size | no | `memory` less the manager's `resources.memory` and 1GiB; none when `memory` is unset | The memory the running agents' limits may add up to: workers and spawned agents, not the manager. Every spawn, start, resume, recycle, chat-page wake and re-enrol resume is refused with 409 `memory-busy` (for example "it asks 8GiB of memory and 5GiB of the 30GiB memory budget is free (running or starting: s-abc234 14GiB, ...)") when the limits of the agents running or starting, plus this one's, would pass it. Suspended, stopped, halted and error agents count nothing; an agent with no memory limit counts as 0. Counted as `max_running_workers` counts (the same records, the same fail-closed read), so it is a resource guard, not a containment boundary: phase and container status are text an agent can report about itself. All spawners share it; see [security model §4.6](/security-model/worker-isolation/#46-spawned-agents) for keeping room between them. A remote caller and a chat-page login are told the sizes, never the other agents' names; the manager is told the names of declared workers and its own spawned agents only. Set it explicitly (e.g. `20GiB`, at most `memory`) to keep room for something else, or up to `memory` itself to give agents the manager's and the guest's share. The default is worked out from the config's `memory`, which is create-time only: after changing `memory` on an existing VM, set the budget explicitly. A spawned agent from before memory sizes counts its template's current `resources.memory`. `lever agent list` and remote-verb `list --json` report it; `lever doctor` shows it. |
| `tools` | list of `{name, command, backend, operations, allowed_values, external, gate, allow_non_loopback, host}` | no | `[]` | First-party / brokered tools registered for capability minting. `command` launches the supervised subprocess; `backend` is the loopback address it listens on (injected as `-backend`; config load refuses anything but a literal loopback IP such as `127.0.0.1:PORT` or `[::1]:PORT`, since the tool would listen there); `operations` are the `{name}` verbs — each may declare `params` (its argument names): when set, a capability mint whose constraint keys fall outside `params` ∪ `caveat_param` keys is rejected at mint time with an accurate error, instead of minting an over-narrowed token that fails closed only at call time (a typo'd key otherwise surfaces as a baffling `constraint not satisfied` far from the mistake); `caveat_param` (map of constraint key → request argument name, for non-identity mappings such as `table: schema.table`; a renamed key binds only its argument, and the broker answers `400` to a call that carries an argument named like the key itself, under any case; config load refuses an empty name on either side, a name starting with `_`, a key renamed to itself under a change of case, and a key renamed to another renamed key, in a chain or a cycle) is an optional declared guard: at registration the broker checks the tool-shipped caveat-param map equals it and rejects the tool (403) otherwise; its keys also count as valid constraint keys for the `params` check. Omit to accept whatever the tool ships; `allowed_values` restricts a constraint key to a permitted set (e.g. `table: [A, B]`), enforced at mint. With `external: true` the broker FRONTS an already-running host MCP server instead of spawning one: no `command`, `backend` is the server's own listen address (`host:port[/path]`, literal loopback IP unless `allow_non_loopback: true`), and the tool registers third-party — the broker enforces the rules and strips the capability before proxying. With `host: <name>` instead of `command` or `backend`, the tool runs on that [service host](/service-hosts/) (a `broker.service_hosts` entry): it is external and non-loopback by implication, so `external` may be omitted and `allow_non_loopback` must be, and config load refuses a `host` that names no declared service host. lever ships four first-party tools for `command`: `lever-tool-db` (the reference tool), `lever-tool-github`, `lever-tool-whisper` and [`lever-tool-tts`](/tts-tool/). Their settings (credential file, repos, state dir, whisper program and model) are flags in `command`, not `lever.yaml` keys: see the [github tool](/github-tool/) and [whisper tool](/whisper-tool/) guides. **Config load refuses host paths in `command` that resolve inside `tree`:** the program (when given as a path) and the code an interpreter runs (`ruby`, `python3.12`, `sh` and similar, also behind `env`: the script after the leading flags, a code-loading flag's value such as `ruby -I`, and the paths in `-c`/`-e` inline code), unless it lies under a `manager.read_only` entry in no worker `dir`; and always the values of `-app-key`, `-token-file` and `-state` in any tool's command, and of `-server`, `-models` and `-dictate-socket` in a whisper tool's (its program, model directory and dictation socket; no `read_only` entry excuses them). A whisper tool is an entry whose program, after an `env` prefix, has the base name `lever-tool-whisper`; its flags are read in no other tool's command, so a third-party tool's `-server` or `-models` is its own business. A word that starts with `-` is never read as the previous flag's value. For a whisper tool, config load also requires `-tree` (the instance's tree), `-whisper-port`, `-dictate-socket`, `-models` and `-server`, checks `-max-seconds` (1 to 600) and `-agent-max-seconds` (1 to `-max-seconds`), and refuses a `-whisper-port` in `manager.allow_ports`, on the broker's jail or admin port, the remote proxy's port (with remote access on), or any tool's `backend` port. **No other flag or argument is checked as a path** (`-tree`, `-dsn` and `-csv` are deliberately not): lever cannot tell what an unknown flag names, so keep your own tool's secrets and programs outside the tree yourself — a best-effort guard, not a sandbox. A path with a `..` component is refused. A tool whose program relies on `read_only` starts only once the broker has seen the running manager hold the read-only mounts (it retries every 30 s; the reason is in the tool's log). Every tool runs with the instance root as its working directory, and relative paths resolve there; a bare command name resolves on the supervisor's fixed `PATH`. See [security model §5.5](/security-model/config-trust/). |
| `service_hosts` | list of `{name, address, fingerprint}` | no | `[]` | Other machines that run some of the instance's MCP servers and their credentials, reached over mutual TLS with both keys pinned; see [service hosts](/service-hosts/). `name` (lowercase letters, digits, `-`) is what a tool's `host:` names and the directory of the broker's client key (`.lever-state/service-hosts/<name>/`, made by `lever service-host pair <name>`). `address` is `host:port` (a name or an IP; no scheme or path; the pin, not DNS, authenticates it). `fingerprint` is the service host's server key, `sha256:` and 64 hex digits, as `lever service-host init` prints it. Names and addresses must be unique. The broker refuses to start while a host a tool uses is not paired or its key is readable by others, and refuses service hosts while the state directory is inside `tree`. |
| `messaging` | object | no | - | Settings of broker-routed typed messaging (`/msg/send`, `/msg/list`; see [architecture.md](/architecture/)). Who may message whom is not here: [rooms](#rooms) decide, and the caller is its mTLS identity. The manager may read its own inbox and that of an agent it shares a room with (`msg list --worker <name>`); a worker only its own, while it is in a room. The only key is `queue`, which bounds the broker's queue of messages to agents that are not running (below). Any other key fails the load. |
| `messaging.queue` | object | no | `max_messages: 20`, `max_bytes: 262144`, `expiry: 168h` | A message (`lever-manager msg send`, `lever msg send`) to an agent that is not running (suspended, stopped, or any phase but running) is queued by the broker instead of refused, and delivered in order when the agent next runs. `max_messages` (1-1000) and `max_bytes` (1024-4194304) bound what may wait for one recipient, in each of three pools: the operator's notes, the manager's messages, and every other agent's. `max_bytes` counts the bytes of the message text as sent, not the size of the queue files (which add JSON escaping and a few fields). With pools of their own, agents never fill a queue against the operator or the manager; within the agents' pool one agent may hold at most half of either cap, so no single agent fills it against the others. A message past a full pool or share is refused with 409 `queue-full` and nothing is queued; an agent refused because the agents' pool is full is told only that the queue is full, not what others hold. A recipient's queue is read whole on each send to it, so it may hold up to three times `max_bytes` of text. `expiry` (1h-2160h) is how long a message may wait: then it is dropped and its sender told. Policy is checked when the message is sent and again at delivery. The queue is kept in the state directory (`message-queue/`, 0700, one 0600 file per message); with the state directory inside `tree` there is no queue and such a send is refused as before. Unset keys take the defaults; an instance that sets none keeps its config hash. See [operations: messages to an agent that is not running](/operations/#messages-to-an-agent-that-is-not-running). |

#### External MCP servers (`external: true`)

An **external tool** is a host MCP server the broker *fronts but does not spawn* — it keeps
running as your own user-session process (launchd, a terminal, however you run it), which is
what keeps macOS Automation/TCC grants intact for AppleScript-driven servers. The broker
registers it from config at boot, exposes it at `/mcp/<name>/` on its mTLS listener, and
proxies to `backend`. Jailed agents therefore reach it **only through a capability** — no
`manager.allow_ports` hole, no hand-authored `.mcp.json`. Every request goes to `backend`'s own
path (`/` when `backend` has none) with the agent's query string dropped; any other path under
`/mcp/<name>/` gets `404` and never reaches the server, so its other routes stay out of reach.

Per-tool capability grain, `gate`:

- **`fine` (default):** only the MCP tools listed under `operations` are callable; a token
  must name the specific operation, and `allowed_values` can pin arguments.
- **`coarse`:** one wildcard grant — `{tool: <name>, op: "*"}` — admits **every** MCP call
  the server exposes (declare no `operations`). The wildcard is honored *only* for a
  `gate: coarse` tool: the broker chooses which capability to require, so a `"*"` token
  can never widen a `fine` tool. The audit log records the real MCP tool called either way.

```yaml
broker:
  tools:
    - name: docs-search            # fine: only search is callable, database pinnable
      external: true
      backend: 127.0.0.1:3302
      operations:
        - {name: search}
      allowed_values:
        database: [work, personal]
    - name: tasks               # coarse: whole surface behind one wildcard grant
      external: true
      backend: 127.0.0.1:3300
      gate: coarse
    - name: notes                   # the server mounts its MCP endpoint under a path
      external: true
      backend: 127.0.0.1:3901/mcp
      gate: coarse
workers:
  - name: agent-y
    dir: workers/agent-y
    obtain:
      - {tool: docs-search, op: search}   # Y: docs-search search ONLY
manager:
  obtain:
    - {tool: tasks, op: "*"}           # manager: full tasks
```

`backend` must be a **literal loopback IP** (`127.0.0.1` / `[::1]`; hostnames are rejected):
the broker proxies host-side, so a non-loopback backend would let a jailed agent reach
another host *through the broker*, bypassing the jail's LAN-drop egress. If you truly need
that, set `allow_non_loopback: true` on the tool — an explicit, per-tool opt-in.

Liveness is yours: the broker does not restart an external server. While it is down, every
call to the tool gets `503` with the plain body `tool <name>: backend unavailable; try again
later`. The body names only the tool, never the backend address. Claude Code keeps the server
connected on an HTTP error, so only that call fails, and the next call works once your server is
back. If the restarted server no longer knows the client's session, its own `404` reaches the
client unchanged, and the client opens a new session. The broker writes one audit line per tool
per minute while the backend is down (`decision=error detail=gateway.backend_unavailable`, with
`backend=<host:port>`, the error, and `suppressed=<n>` for the failures it left out since the
last line). The *tool backends* row of `lever doctor` dials the server. The gateway answers every
method but `POST` (an MCP client's `GET` and `DELETE`) with `405` and `Allow: POST`: it offers no
SSE stream and no session teardown, which the MCP client accepts.

### `operator`

Optional host-side config for **operator directives** — authenticated delivery of an
operator-signed action to a named agent, verified by the broker against a trust anchor you
control (see the `lever directive` command group in the [CLI reference](/reference/cli/)). The
whole block is optional: with `allowed_signers` unset, directives are **disabled** (the channel
is simply not configured, not half-configured).

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `allowed_signers` | path | no | - | An `ssh-keygen` `allowed_signers` file listing keys trusted to sign directives, under the fixed principal `operator@<instance-name>`. A **confined path under the instance dir**, host-only — keep it **out of** the mounted `tree:`, so a compromised jailed agent can neither read it nor alter the trust anchor (enforced: rejected if it resolves inside `tree`). Live-editable: the broker shells out to `ssh-keygen -Y verify` per call, so a key added/removed here takes effect with no restart. |
| `signing_key` | path | no | - | Default private key `lever directive send` signs with (`--key` overrides it per call). A **host path, not confined** to the instance dir — keep it outside the tree entirely (enforced: rejected if it resolves inside `tree`), and gitignore it. |
| `directive_expiry` | duration | no | `10m` | Default directive lifetime when `lever directive send` is called without `--expires`. |
| `directive_expiry_max` | duration | no | `24h` | Hard cap on directive lifetime; a `--expires` (or `directive_expiry`) asking for more is rejected. |

```yaml
operator:
  allowed_signers: operator_allowed_signers   # ssh-keygen allowed_signers file, confined to the instance dir
  signing_key: /abs/path/to/operator_key      # default signing key for `lever directive send`; NOT confined
  directive_expiry: 10m                       # optional; default 10m
  directive_expiry_max: 24h                   # optional; default 24h
```

The operator principal is fixed as `operator@<instance-name>`, one principal per instance. Key
posture (where to keep the key, multi-key break-glass, no agent forwarding) is in
[security model §11.5](/security-model/operator-directives/); setup and usage are in the
[operator directives guide](/operator-directives/).

### `remote`

Optional config for **`lever remote`**: a host-side web front that serves lever's chat page (rooms,
the agents' live output, a web terminal, the lifecycle buttons) through an authenticating front
(`tailscale serve` by default, or another front that sets a verified identity header, such as
exe.dev). It forwards nothing: a path outside `/lever/` is a 404 and `/` goes to the chat page. The
front's verified header is the identity, and this block decides what each login may do (see the
[guide](/remote-access/#the-chat-page)). Any key not listed below fails the load.
The whole block is optional and disabled by default — see the [remote
access guide](/remote-access/) for the accepted security posture, setup steps, and repair.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `enabled` | bool | no | `false` | Turns the proxy on. Loads on both backends (`orbstack` and `lima`); the web terminal runs on Lima only (see the [guide](/remote-access/#lima)). |
| `port` | int | no | `8445` | Port the proxy binds (on `bind`). Must not collide with the broker's `jail_port`/`admin_port` (rejected at config load). Also rejected if listed in `manager.allow_ports`: the proxy trusts the identity header because only the front can reach its listener, and an allow_ports hole would let the jail reach it directly. Give each remote-enabled instance on the host its own port: the proxies reach their own jails, so only the host listeners are shared ground. |
| `base_url` | string (URL) | **yes when `enabled`** | - | The front's public origin, as an absolute `https://` URL with its port when not 443: the tailnet serve hostname (`https://myhost.tailxxxx.ts.net`), or another front's (`https://myvm.exe.xyz:8445`). **Rejected at config load if empty while `enabled: true`**: the proxy matches every request's `Origin` against the host this resolves to, and an empty `base_url` would fail closed on every request — a proxy that could never serve anything, so lever refuses to load that config at all. It configures **only the proxy**. With a front that serves the instance [under a path prefix](/remote-access/#under-a-path-prefix), give the origin without the path. |
| `allowed_users` | list of string | **yes when `enabled`** | `[]` | The logins that may reach the proxy, matched exactly against the `identity_header` value the front sets; a request carrying that header twice, or a comma-joined value, is refused. While `enabled`, it must hold at least one operator login (rejected at config load without one). Each operator login has a room of two with every agent that is not sealed; each contact with each agent in its `agents:`. Each entry must be one login: printable ASCII with no whitespace, comma, `/` or `:`, at most 254 bytes; entries that differ only in case are rejected at config load. An entry may also be an object, `{login, tier, handle, agents, see, files, voice}`. With no `tier:` the login is an operator. `handle:` (optional) is how the person is mentioned and shown in rooms: a name of the same shape as a worker name; without it the part of the login before `@`, lower case, is used when that is a valid name and collides with no agent and no other handle (a derived handle that collides is dropped with a warning, and the person cannot be mentioned until `handle:` is set). An explicit handle that equals another handle, an agent's name, or one of the reserved `you`, `operator`, `contact` and `lever` fails the load. `tier: contact` makes the login a [contact](/remote-access/#contacts-chat-only-logins) that may message only the agents in `agents:` (required). `see:` (optional, contact only) lists agents the contact may only see on the [chat page](/remote-access/#the-chat-page) — name, label and state, no history, no input. Config load refuses a `see:` name that is not the manager or a configured worker; a name in both `agents:` and `see:`; `see:` on an operator entry. `files: false` (bool, contact or operator, default `true`; read only while `files.enabled`) gives the login no [files](/remote-access/#files-in-the-chat): it can neither send, open nor download one, its file routes answer 404 as with files off, and it still sees the names in the conversation. For a contact this is enforced; for an operator it only hides the page's file feature and is not access control, since an operator has a terminal in every agent. `voice: false` (bool, contact or operator, default `true`; read only while `voice.enabled`) gives the login no [dictation](/remote-access/#dictation-and-read-aloud) and no read-aloud: no mic or speaker buttons on its page, and the transcribe route answers `403 voice-off`. |
| `room_contacts` | list of string | no | `[]` | The contacts this instance lets into rooms of several parties: each a `tier: contact` login of `allowed_users`, none twice (compared without case). It puts nobody in a room: a contact is in a room only when a room's `people:` lists it or an operator adds it on the chat page. Then its posts reach every agent of that room, the manager too when it is in it. Empty: contacts have only their rooms of two. A change restarts the broker at the next `lever apply`. See [contacts in rooms](/contacts-in-rooms/). |
| `identity_header` | string | no | `Tailscale-User-Login` | The request header the authenticating front puts the verified login in, e.g. `X-ExeDev-Email` behind exe.dev. Read for `allowed_users`. **The front must overwrite it, never append to a client-sent value, and only the front may reach the listener** — confirm both for your provider. Rejected at config load if it is not a header name, or if it is a header the browser or any hop sets, or one another system reads as an identity: `Authorization`, `Cookie`, `Host`, `Origin`, `Forwarded`, `X-Forwarded-For`/`-Host`/`-Proto`/`-Port`/`-Prefix`, `X-Real-Ip`, `Sec-*`, `X-Forwarded-User-*`, `X-Api-Key`, hop-by-hop headers, Tailscale's user-chosen `Tailscale-User-Name`/`Tailscale-User-Profile-Pic`, any name containing `_`, and a few more. See the [guide](/remote-access/#non-tailscale-fronts). |
| `bind` | string (IP) | no | `127.0.0.1` | Address the proxy listens on. Loopback by default. A front that dials the host's external interface needs a non-loopback address; **anything that can reach it can then set the identity header to any login**, so the host firewall must admit only the front. Accepted only as an IP literal the jail's egress rules drop in every posture (RFC 1918, CGNAT `100.64/10`, IPv4 link-local, IPv6 ULA) — a public address would be reachable from the jail under open egress. IPv6 link-local is refused (it needs an interface zone to listen on). With the default `identity_header`, tailnet addresses (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) are refused: any tailnet peer could connect directly and forge `Tailscale-User-Login` — use `tailscale serve`. `0.0.0.0`/`::` needs `allow_wildcard_bind`, and is refused outright with the default `identity_header` (it listens on the tailnet address too). A non-loopback bind prints a warning on every `apply`/`start`/`remote serve` and shows as a `lever doctor` warning row. |
| `allow_wildcard_bind` | bool | no | `false` | Acknowledges `bind: 0.0.0.0` or `"::"`: every host address, public ones included. Rejected when `bind` is not a wildcard. |
| `trust_forwarded_host` | bool | no | `false` | Make the proxy's `Host` check (its DNS-rebinding defence) read `X-Forwarded-Host`, when a request carries exactly one and its `Host` is an IP address, instead of `Host` — for a front that rewrites `Host` to an IP address the default refuses. A rebind sends a name in `Host`, so it is still refused. **Off by default**: anything that reaches the listener directly can set that header. Warned about like a non-loopback `bind`. Not needed when the front sends `Host` as `base_url`'s host, or — with a specific `bind` address — as the address it dials (`127.0.0.1:<port>`, or `<bind>:<port>`). With `bind: 0.0.0.0`/`::` no dialled address is admitted, so a front that rewrites `Host` to one needs this setting (or must pass `base_url`'s host through). |
| `hub_origins` | list | no | `[]` | The pages that may show this instance's terminal, watch only, and agent details in a frame, each `https://<host>[:<port>]` written exactly; at most 4, no wildcard, not this instance's own ([how](/hub/#an-agents-terminal-in-place)). Empty: those pages do not exist (an operator gets a 404, a contact a 403). Refused on a hub. |
| `hub_typing` | bool | no | `false` | Let the pages in `hub_origins` type in that terminal too. **Whoever controls such a page could trick you into typing or clicking in it** ([the risk](/hub/#typing-from-the-hubs-page)). Needs `hub_origins`. Refused on a hub. |
| `chat_origins` | list | no | `[]` | The pages that may show this chat in a frame, to an operator, each `https://<host>[:<port>]` written exactly; at most 4, no wildcard, not this instance's own ([how](/hub/#the-chat-inside-another-page)). Empty: there is no such page (an operator gets a 404, a contact a 403). Allowed on a hub. |
| `chat_writing` | bool | no | `false` | Let an operator write there too. **Whoever controls such a page could trick you into sending a message** ([the risk](/hub/#writing-from-the-other-page)). Needs `chat_origins`. |
| `labels_file` | string (tree-relative path) | no | - | A JSON file the manager writes, `{"<agent name>": "<label>"}`, whose labels the chat page shows after each agent's name. Whoever can write this file sets the text contacts see beside each true agent name, the manager's row included: by default that is the manager (and anything else that can write that part of the tree). Rejected at config load when absolute, unclean, containing `..`, or not under `tree`; when equal to or inside any `workers[].dir` (that worker would write it); or when inside `.lever` or the state directory (host-written files). Read on the host through the tree, cached at most 10 s: a regular file of at most 16 KiB with no symbolic link on its path; unknown names are ignored; each label loses control and format characters, has its spaces collapsed, and is cut to 60 characters (dropped when empty). A missing file means no labels; a bad one means no labels and a `chat labels` warning row in `lever doctor`. Refused inside a `shared_folders` folder that a worker writes. See the [guide](/remote-access/#labels). |
| `agent_messages.enabled` | bool | no | `false` | Lets an agent start a message to a contact that lists it with `chat_send`, under the limits below. Off, an agent may only answer a contact: up to 3 messages after each of the contact's posts, within 24 hours of it. Needs at least one `tier: contact` entry in `allowed_users` (rejected at config load without one). See the [guide](/remote-access/#messages-agents-start). |
| `agent_messages.follow_up_after` | duration | no | `24h` | How long after a message an agent started (with no answer from the contact) the agent may start the next one, a reminder, while it is under `max_open`. `0` or unset is the default; otherwise `1h` to `720h`. A message from the contact resets the count. |
| `agent_messages.max_open` | int | no | `2` | How many messages an agent may start to one contact that the contact has not answered: the first, then one more after each `follow_up_after`. The default, `2`, is one message and one reminder; `1` allows no reminder. `0` or unset is the default; otherwise `1` to `10`. A message from the contact resets the count. `manager.agent_messages.max_open` and `workers[].agent_messages.max_open` override it for one agent. Past it the agent's `chat_send` answers `limit`, with `next_allowed_at` when time alone lifts it. |
| `agent_messages.max_chars` | int | no | `4000` | The longest message, in characters, an agent may send a contact. `0` or unset is the default; otherwise `1` to `16000` (the message store's limit). |
| `push.enabled` | bool | no | `false` | Web Push notifications for the chat page: a login's devices show "New message from <agent>" when an agent writes while the page is closed. Off, the proxy has no push routes and no service worker, and its config stamp is unchanged. See the [guide](/remote-access/#notifications). |
| `push.subject` | string | when `push.enabled` | - | The VAPID contact the push services see for this sender (RFC 8292): `mailto:<local>@<domain>` or an absolute `https://` URL, printable ASCII, at most 200 bytes. A change restarts the proxy at the next `lever apply`. |
| `push.test_hosts` | list of `127.0.0.1:<port>` | no | - | TEST ONLY: the loopback addresses of a fake push service for lever's end-to-end test. The proxy admits them only when `LEVER_PUSH_TEST_HOSTS` in its environment names the same addresses; either one alone stops `lever remote serve` (and `lever hub serve`). Needs `push.enabled`. `lever doctor` fails while it is set. Never set it for a real instance. |
| `files.enabled` | bool | no | `false` | Messages carry [files](/remote-access/#files-in-the-chat), in every room and both ways, from logins and agents. Allowed on a hub, for its page. While it is on, no worker `dir` and no `manager.read_only` entry may overlap `.lever-files` (compared case-insensitively). Off, the proxy has no file routes, `chat_send` with `files` refuses with `off`, a message that arrives with files is delivered without them and says so, and the skills and config stamps are unchanged. |
| `files.max_bytes` | int | no | `26214400` (25 MiB) | The largest file, in bytes, that this instance sends and takes. `0` or unset is the default; otherwise `1` to `104857600` (100 MiB). |
| `files.extensions` | list of strings | no | `pdf, xlsx, xlsm, xls, csv, docx, doc, png, jpg, jpeg, gif, webp, txt, md, json, html, zip` | The file types this instance sends and takes: lowercase letters and digits, 1 to 10, no dot, each once. `xhtml`, `shtml`, `svg`, `js`, `mjs` and `xml` are refused (active content); an `html` or `htm` file is shown only in a [locked frame](/remote-access/#files-in-the-chat). Office types that can carry macros (`xlsm`, `xls` and `doc` in the defaults) are allowed on purpose; the `files` row of `lever doctor` names them (open them with macros off). |
| `files.uploads` | bool | no | `true` | `false`: no login sends files (the upload route answers `403 uploads-off` before it reads the body; the page shows no paperclip). Files already sent stay. A change restarts the proxy at the next `lever apply`. |
| `files.shares` | bool | no | `true` | `false`: this instance's agents send no files (`chat_send` with `files` answers `shares-off`). Files already sent stay. A change restarts the broker at the next `lever apply` and changes the skills (`lever init` first). |
| `files.scripts` | bool | no | `true` | `false`: the scripts of an HTML file do not run when this instance's page shows it. It is the setting of the instance whose page the reader uses. A change restarts the proxy at the next `lever apply`. |
| `voice.enabled` | bool | no | `false` | Dictation on the chat page: a login records a clip, the broker tool [`lever-tool-whisper`](/whisper-tool/) transcribes it, and the text lands in the message box for review (never sent by itself). Needs `voice.socket` (rejected at config load without it). Off, the proxy has no voice route, and the page shows no mic and no read-aloud button. On, it also turns on read-aloud (`voice.read_aloud`). The transcription settings (program, model, language, vocabulary, GPU, port) are the tool's flags, not keys here. See the [guide](/remote-access/#dictation-and-read-aloud). |
| `voice.socket` | absolute path | when `voice.enabled` | - | The tool's dictation socket, which the proxy posts each clip to. A clean absolute path **outside the tree** (a `manager.read_only` entry does not excuse it), at most 103 bytes, in a directory private to you. When `broker.tools` has a whisper tool (an entry whose program has the base name `lever-tool-whisper`), config load refuses a `socket` that is not one of their `-dictate-socket` values. |
| `voice.max_seconds` | int | no | `300` | The longest clip, in seconds; the page stops recording there. `0` or unset is the default; otherwise `1` to `600`, and at most the whisper tool's `-max-seconds` (config load refuses more). |
| `voice.read_aloud` | `device`, `server` or `off` | no | `device` | The speaker button on agent messages. `device`: it reads with the browser's on-device voices (nothing leaves the device). `server`: it reads with a neural voice of the broker tool [`lever-tool-tts`](/tts-tool/) on your host, and with the device's voices while the tool is down; needs `voice.speak_socket`. `off` hides it. `true` and `false` are read as `device` and `off`. Shown only while `voice.enabled`. A login with `voice: false` gets neither dictation nor read-aloud. See [server voices](/remote-access/#server-voices). |
| `voice.speak_socket` | absolute path | when `voice.read_aloud: server` | - | The tts tool's speech socket, which the proxy posts each part of a message to. A clean absolute path **outside the tree** (a `manager.read_only` entry does not excuse it), at most 103 bytes, in a directory private to you, not `voice.socket`. When `broker.tools` has a tts tool (an entry whose program has the base name `lever-tool-tts`, or that takes `-speak-socket`), config load refuses a `speak_socket` that is not one of their `-speak-socket` values. The voice settings (program, model, voice, speed, threads, longest text) are the tool's flags, not keys here. |

```yaml
remote:
  enabled: true
  base_url: "https://myhost.tailxxxx.ts.net"   # required whenever enabled — see above
  # port: 8445                                 # optional; default shown
  allowed_users: ["you@github"]                # required whenever enabled; at least one operator login
  # identity_header: Tailscale-User-Login      # optional; another front's verified-login header
  # bind: 127.0.0.1                            # optional; a private address only for a front that dials it
  # trust_forwarded_host: false                # optional; see above before turning on
  # hub_origins: ["https://relay.example.com"] # optional; pages that may frame the terminal, watch only
  # hub_typing: false                          # optional; let those pages type in it; read the risk first
  # chat_origins: ["https://work.example.com"] # optional; pages that may frame the chat, read only
  # chat_writing: false                        # optional; let a person write there; read the risk first
  # labels_file: workers/labels.json          # optional; manager-written labels for the chat page
  # push:                                     # optional; chat page notifications
  #   enabled: true
  #   subject: mailto:you@example.com
  # files:                                    # optional; files in the chat
  #   enabled: true
  # voice:                                    # optional; dictation on the chat page
  #   enabled: true
  #   socket: /home/you/my-instance/.lever-state/whisper/dictate.sock   # lever-tool-whisper's -dictate-socket
  #   read_aloud: server                    # optional; device (default), server or off
  #   speak_socket: /home/you/my-instance/.lever-state/tts/speak.sock    # with server: lever-tool-tts's -speak-socket
```

### `tree_backup`

Snapshots of the tree on the host, in `.lever-state/tree-backups/`: see
[tree backups](/operations/#tree-backups). Every key of the block is checked: an unknown key is a
load error. Sizes take a number of bytes or a unit (`KiB`, `MiB`, `GiB`, `TiB`, `KB`, `MB`, `GB`,
`TB`); durations take Go's form (`90s`, `5m`, `2h`) or whole days (`7d`), and `0` for none.

| Key | Type | Required | Default | Meaning |
|---|---|---|---|---|
| `enabled` | bool | no | `false` | Turns tree backups on. |
| `at_stop` | bool | no | `true` | Snapshot at `lever stop` (also `--keep-vm`) and `lever destroy`, after the VM is off. |
| `keep.last` | int | no | `20` | Keep the newest N snapshots (at least 1). |
| `keep.daily` | int | no | `7` | Keep the newest snapshot of each of the last N days (UTC) that have one. |
| `keep.weekly` | int | no | `8` | Keep the newest snapshot of each of the last N ISO weeks (UTC) that have one. |
| `reverify` | duration | no | `7d` | Re-read a cached file verified longer ago than this, from the read budget left over (`0`: never). |
| `lock_wait` | duration | no | `2m` | How long a snapshot waits for the store's locks before it is skipped with a warning. |
| `min_free` | size | no | `2GiB` | Free space (plus 1% of the inodes) below which no new content is stored; the snapshot then commits as incomplete. It is also the room the manifest may count on beyond its reserve (see [a full disk](/operations/#retention-and-garbage-collection)). |
| `max_store` | size | no | `32GiB` | Disk the retained snapshots may take. Past it, GC deletes the oldest ones except the newest, the newest complete, the newest `vm-off` and pinned ones; doctor warns. `0`: no cap, history is never deleted for space. See [store size](/operations/#retention-and-garbage-collection). |
| `limits.file` | size | no | `256MiB` | A larger file is recorded without content (`too-big`). |
| `limits.read` | size | no | `8GiB` | Bytes read from the tree per snapshot, retries included. |
| `limits.new` | size | no | `2GiB` | Disk that new content may take in the store per snapshot, once any snapshot of the tree exists (the first one is bounded by `read` only); each new file is charged at least two 4 KiB blocks. Past it, new files are `skipped(new)` and the snapshot is incomplete; changed files the last complete snapshot held are stored first. |
| `limits.entries` | int | no | `1000000` | New names listed per snapshot (at most 10 000 000). |
| `limits.manifest` | size | no | `256MiB` | Encoded size of one snapshot's entries (at most 4 GiB), each charged at its widest encoding: about 550 000 entries at the default. A snapshot holds about twice this in memory, plus 64 MiB. |
| `limits.dir_entries` | int | no | `100000` | Names read from one directory. |
| `limits.depth` | int | no | `128` | Directory depth (at most 4096). |
| `limits.path` | int | no | `4096` | Bytes of one path (at most 4096). |
| `limits.time` | duration | no | `5m` | Time for the walk and the reads at stop and destroy (`0`: none). `lever tree snapshot` has none unless `--time`. |
| `exclude` | list of string | no | `[]` | Paths never read: a pattern without `/` matches a name at any depth, one with `/` is anchored at the tree root and matched per component like a shell glob. Relative, no `..`, no empty or `.` component. An excluded path is recorded with its metadata only, and is a place agents can hide changes. |

## Conventions & derived values

- **Machine name:** `lever-<name>`. `start`/`apply`/`stop`/`destroy`/`doctor` all agree on this, derived
  from the config (override on `stop`/`destroy`/`doctor` with `--machine`).
- **Worker model inheritance:** a worker with no `model:` runs on `manager.model`; with neither
  set, it runs on lever's default, `claude-opus-5-6`. The model is fixed when
  an agent's record is created, so editing it only affects agents created afterwards. The broker resolves the inheritance once, when it starts, and the hash that
  decides whether `lever apply` restarts the broker covers `broker:`/`workers:` but
  deliberately not `manager:` — so an edit to `manager.model` alone reaches a newly created worker
  only after the broker restarts for another reason. Setting `workers[].model` explicitly is the
  direct route. This is the same trade-off `image:` inheritance already makes.
- **Agent containers:** every agent, the manager included, is a podman container Lever starts
  itself, with its record in `.lever-state/runtime/agents.json`. A worker's or spawned agent's
  image, workspace, mounts, limits, model and auth mode are fixed in its record when it is created;
  only a recycle, or a purge and a start, changes them. The manager's record is rewritten from the
  config by `lever start` and `lever apply` before each start; the broker never changes it. Every task
  is capped at 96 KiB. Each container gets its own network namespace.
- **State directory:** `.lever-state`, beside `lever.yaml`. It must resolve outside the tree: the
  manager mounts the whole tree read-write and could rewrite the agent records there. With the state
  directory inside the tree, `lever start` and `lever apply` refuse to start the manager, and the broker
  runs no agent.
- **Worker image inheritance:** a worker with no `image:` runs on `manager.image` (and ships in
  `manager.image_tar`, when set). The bring-up plan loads every distinct image once (deduped),
  from its archive when the config names one, else from the host docker store. At dispatch the capability broker reads the config
  directly and supplies each worker's resolved image, so `agent start NAME` takes no image argument.
  The manager names a configured worker; the broker resolves paths, image and credentials host-side.
- **In-place mounts:** the `tree` subdir (and each `workers[].dir` within it) is bind-mounted into the
  jail so agents edit the real host files. There is no copy/sync step.
- **Path resolution base:** relative `tree`/`prompt_file`/`instructions_file`/`api_key_file`/`oauth_token_file` resolve
  against the **config file's directory**, never the shell's current directory.

## See also

- [Getting started](/getting-started/), build a working instance from scratch.
- [Security model](/security-model/), trust boundaries, threat model, and the credential flow
  these keys drive.
