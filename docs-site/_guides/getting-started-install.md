---
title: "Install & build the image"
nav_order: 2.1
parent: Getting started
permalink: /getting-started/install/
---
Part of [getting started](/getting-started/). Steps keep their original numbering.

## 1. Install the binaries

With [Homebrew](https://brew.sh) on macOS (Apple Silicon or Intel):

```sh
brew install stevegeek/tap/lever
```

This installs the release archive's binaries (below) into Homebrew's `bin` directory;
`brew upgrade lever` moves to a newer release. The cask also lists the Linux archives, but
Homebrew's support for casks on Linux is newer and not tested with lever; the release archive or a
source build is the supported route there. lever starts broker tools with the fixed `PATH`
`/usr/local/bin:/usr/bin:/bin`, not your shell's, so where Homebrew's `bin` is elsewhere (Apple
Silicon: `/opt/homebrew/bin`) name a tool by its absolute path in `lever.yaml`, for example `command: [/opt/homebrew/bin/lever-tool-github, ...]`.

A release archive from GitHub holds the same host binaries, ready to run. They need no Go
toolchain.

To build from a checkout instead:

```sh
cd /path/to/lever
make all
```

This builds the host binaries into `~/.local/bin` (make sure that's on your `PATH`):

- **`lever`** (host control plane).
- **`lever-tool-github`**, **`lever-tool-whisper`** and **`lever-tool-tts`**,
  optional host-side broker tools (see the [github tool](/github-tool/), the
  [whisper tool](/whisper-tool/) and the [tts tool](/tts-tool/)).

The in-jail orchestration binary, **`lever-manager`**, isn't built here; it's baked into your agent
image. `make lever-image-bins` cross-compiles `lever-manager` (alongside `lever-agent` and
`lever-tool-db`) into your image build context (`LEVER_IMAGE_CTX` in the Makefile), and your
Dockerfile `COPY`s them to `/usr/local/bin`, so it's already on `PATH` inside the manager and worker
containers when they boot.

Verify: `lever version` (or `lever --version`). It prints the release plus the build provenance,
for example `0.31.0 (21ff051f651f)`: the short commit, with `-dirty` for an uncommitted tree. A
dirty build, or a build with no commit stamp (Go stamps none in a git worktree), also adds the
binary's own hash: `0.31.0 (bin 3f2a…)`. A `go install …@vX.Y.Z` build shows the module version.

## 1a. Build the agent image

`examples/hello-worker` (and every instance) runs the agent image
`lever.local/lever-claude:<arch>`. Build the generic one in a single command:

```sh
make lever-image
```

This cross-compiles the in-jail binaries into `image/lever-claude/`, syncs the tool-shell wrapper,
and runs `docker build` to produce `lever.local/lever-claude:<arch>`. No registry called
`lever.local` exists: `lever apply` loads the image into the jail, and Lever runs it with
`--pull=never` (see [worker isolation](/security-model/worker-isolation/)).

**Claude Code version:** the image bakes Claude Code at an explicit pin (`ARG
CLAUDE_CODE_VERSION` in the Dockerfile) and disables the in-container auto-updater — agents never
self-update; upgrades happen by rebuild. To bump: edit the ARG (or pass `--build-arg
CLAUDE_CODE_VERSION=X.Y.Z`), rebuild the image with `make lever-image LEVER_IMAGE_FORCE=1` (the
build script refuses to overwrite an existing `lever.local/lever-claude:<arch>` without it),
`lever apply`, and `lever stop && lever start`: the manager starts on the image the config names at
every start, on the same conversation.

**tmux version:** `lever-agent init` runs each agent's harness in a tmux session. Debian trixie's
own tmux 3.5a has a server that can crash and take the agent with it (see [tmux server
crashes](/operations/#tmux-server-crashes)). The image replaces it with a pinned tmux from
trixie-backports (`ARG TMUX_VERSION` in the Dockerfile, recorded in the `tmux_version` label),
installed through apt, which checks the Debian archive signatures. Backports keeps only its latest
version, so the image takes tmux from a dated snapshot.debian.org copy of trixie-backports (`ARG
TMUX_SNAPSHOT`), which still holds the pinned version when backports has moved on. To take a newer
tmux, bump both ARGs to a snapshot that lists it and rebuild. An instance Dockerfile that
copies the binaries in itself (below) does not get this step; copy it.

**lever version:** the image tag names only the arch, so a rebuild from another lever checkout
replaces `lever.local/lever-claude:<arch>` for every instance on the host. `make lever-image` records
the lever version the in-jail binaries were built from in a second label, `lever_version` (the
release and short commit of that source, e.g. `0.28.1 (21ff051f651f)`; never a binary hash), and
the in-jail compatibility version in a third, `lever_jail_abi` (a number that changes only when the
code baked into the image changes). `lever doctor`'s `agent lever version` row compares the jail ABI
with the host `lever`: equal passes, and a different release is shown for information only; a
different ABI fails. The fix is to rebuild the image from the host lever's source, `lever apply`,
then `lever stop && lever start`. An image without `lever_jail_abi` (built before that label existed) falls back to
comparing the release in `lever_version` and fails when it differs. An image with neither label
(built before the labels existed, or by running `build-lever-image.sh` without
`LEVER_IMAGE_VERSION`) reads as "not checked".

Cross-build for another arch with `LEVER_IMAGE_ARCH=amd64` (it tags the output `:amd64`).

**The base image.** The image is built on Lever's base image, `image/lever-agent/`:
a Debian trixie base (`node:24-trixie-slim`) with only what an agent container needs (the `lever`
user, uid and gid 1000, home `/home/lever`, login shell zsh; git, tzdata, ca-certificates, procps
and nano). The lever layer goes on top: Claude Code at its pin, the pinned tmux, lever's binaries
and `/etc/claude-code`. The image comes to about 1 GB; `make image-contract` prints the built
size. No base image has to be built or pulled from anywhere else.

What the image leaves out, on purpose: `sudo` (the agent has no root in its container, so it
cannot `apt-get install` at run time), `gh` (lever's agents reach GitHub through the
[github tool](/github-tool/)), browsers, cloud CLIs and language toolchains, and everyday tools
such as curl, wget, jq, ripgrep, make, g++, vim, rsync and openssh-client. An agent that needs any
of them gets it from an instance Dockerfile `FROM lever.local/lever-claude:<arch>`, as below.

**Checking an image: `make image-contract`.** `image/contract/check-image.sh` checks a built image
against what lever relies on: the `lever` user (uid and gid 1000, its home and shell), the labels
doctor reads, the pinned tmux, git, the terminfo and timezone data, lever's binaries for the right
arch, `/etc/claude-code`, Claude Code at the labelled version (read from its `package.json`; it never
runs `claude`), lever's environment variables and the commands lever's probes use. The image's own
entrypoint is not checked: Lever starts every agent with `--entrypoint /usr/local/bin/lever-agent`
and `init`. It then starts a tmux session shaped like an agent's and checks that `lever-agent claude-ready` writes the marker
lever's manager gate waits for. It runs the image with no network and removes the container.

```sh
make image-contract                                    # lever.local/lever-claude:<arch>
make image-contract IMAGE=lever.local/lever-claude:arm64
LEVER_IMAGE_MAX_MB=1600 make image-contract            # also fail an image above 1.6 GB
```

It works on an instance image built from it too (`CONTAINER_CLI=podman` for podman). Run it after
every image build.

**Extending the image for your instance.** The generic image is minimal: Claude Code plus
lever's binaries. If your agents need a language toolchain or a project CLI, write an
instance Dockerfile `FROM lever.local/lever-claude:<arch>` that adds it, and point `manager.image` (and any
worker `image:`) at your tag. If your added layer does root-level work
under `/home/lever`, end it by re-running `RUN chown -R lever:lever /home/lever` and `USER lever`.
The jail runs rootless podman, where a root-owned home is unwritable by the agent and breaks
`lever-agent init`'s boot. Keep instance-specific tooling in that layer, not in the framework image.
An image built `FROM lever.local/lever-claude:<arch>` inherits its labels (`claude_code_version`,
`lever_version`, `lever_jail_abi`), so doctor reads them from your tag with no extra step; rebuild
it after each `make lever-image`. An instance Dockerfile that copies the binaries in itself (`make
lever-image-bins`) sets the labels itself: `LABEL lever_version="..."` with the value `make -s
lever-image-version` prints, and `LABEL lever_jail_abi="..."` with the value `make -s
lever-image-jail-abi` prints.
