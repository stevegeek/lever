---
title: "Install & build the image"
nav_order: 2.1
parent: Getting started
permalink: /getting-started/install/
---
# Install & build the image

Part of [getting started](/getting-started/). You need the `lever` binary and the agent image. The
image is built from a checkout of the repository, which also holds the examples, so start with one:

```sh
git clone https://github.com/stevegeek/lever
cd lever
```

If you install a release below, check out its tag (`git checkout vX.Y.Z`), so that the image matches
your `lever`.

## 1. Install the binaries

**From the checkout:**

```sh
make install
```

This builds `lever` and the optional host tools `lever-tool-github`, `lever-tool-whisper` and
`lever-tool-tts` ([tools](/tools/)) into `~/.local/bin`. Make sure that directory is on your `PATH`.

**From a release archive:** download the one for your OS and architecture from the
[releases page](https://github.com/stevegeek/lever/releases) and put its binaries on your `PATH`. They
need no Go toolchain.

**With [Homebrew](https://brew.sh)** on macOS:

```sh
brew install stevegeek/tap/lever
```

Homebrew gets stable releases only, never a beta. On Linux use an archive
or the checkout: the cask is not tested there.

Check it with `lever version`. It prints the release and the commit, for example
`2.0.0 (21ff051f651f)`; `-dirty` marks a build from an uncommitted tree.

lever starts broker tools with the fixed `PATH` `/usr/local/bin:/usr/bin:/bin`, not your shell's. Where a
tool is installed elsewhere, name it by its absolute path in `lever.yaml`, for example
`command: [/opt/homebrew/bin/lever-tool-github, ...]`.

## 1a. Build the agent image

Every agent runs the image `lever.local/lever-claude:<arch>`. Build it, and check it:

```sh
make lever-image
docker images lever.local/lever-claude
```

This needs Docker and Go. The image holds Claude Code, git, python3, zsh, tmux and lever's in-jail
binaries on Debian trixie, about 1 GB. No registry called `lever.local` exists: `lever start` loads the
image into the jail from your Docker store.

For another architecture, pass `LEVER_IMAGE_ARCH=amd64` or `arm64`. The build refuses to overwrite an
existing tag unless you set `LEVER_IMAGE_FORCE=1`.

That is all the walkthrough needs: go on to the [first run](/getting-started/first-run/). The rest of
this page is for later.

## Rebuild the image

Rebuild after an upgrade of lever that changed the code in the image (`lever doctor`'s
*agent lever version* row then fails), or to move to another Claude Code version. Agents never update
Claude Code themselves: the version is the `CLAUDE_CODE_VERSION` line of `image/lever-claude/Dockerfile`.

```sh
make lever-image LEVER_IMAGE_FORCE=1    # from the source of the lever you run
lever apply                             # in the instance: load it into the jail
lever stop && lever start               # the manager moves to it, on the same conversation
```

The tag names only the architecture, so a rebuild replaces the image for every instance on the host.

tmux is pinned too, from a dated copy of trixie-backports, because trixie's own tmux can
[crash under an agent](/operations/#tmux-server-crashes). To move it, change both `TMUX_VERSION` and
`TMUX_SNAPSHOT` in the same file.

## Extend the image

The image leaves out `sudo`, `gh` (agents reach GitHub through the [github tool](/github-tool/)),
browsers, language toolchains other than Node and Python, and everyday tools such as curl, jq, ripgrep
and make. An agent has no root in its container, so it cannot `apt-get install` them. Add what your
agents need in your own Dockerfile:

```dockerfile
FROM lever.local/lever-claude:arm64
USER root
RUN apt-get update && apt-get install -y --no-install-recommends ripgrep jq \
 && rm -rf /var/lib/apt/lists/*
RUN chown -R lever:lever /home/lever
USER lever
```

Build it under your own tag and set `manager.image` (or a worker's `image`) to that tag. End with the
`chown` and `USER lever` lines: a file of root's in the home stops the agent from booting. Rebuild it after
each `make lever-image`. It inherits the labels `lever doctor` reads.

A Dockerfile not built `FROM` lever's image must copy in the binaries that `make lever-image-bins`
stages, the pinned tmux and the labels: follow `image/lever-claude/Dockerfile`. `make -s
lever-image-version` and `make -s lever-image-jail-abi` print the values of the `lever_version` and
`lever_jail_abi` labels.

## Check an image

```sh
make image-contract                                    # lever.local/lever-claude:<arch>
make image-contract IMAGE=my-agent-image:arm64
LEVER_IMAGE_MAX_MB=1600 make image-contract            # also fail an image above 1.6 GB
```

This checks a built image for everything lever relies on: the `lever` user, the labels, tmux, git,
lever's binaries for the right architecture and Claude Code's version. It runs the image with no network
and never starts an agent session. Run it after every build of your own image. `CONTAINER_CLI=podman` uses podman.
