# The generic Lever agent image: scion's stock claude harness + the lever-agent
# boot hook + the in-jail lever binaries. This is the minimal, instance-agnostic
# base every lever instance can run as-is. One image serves every agent: the
# manager starts through the image's own entrypoint (sciontool init, then the
# pre-start hook below); a worker or spawned agent runs on Lever's own podman
# runtime, which starts it with `--entrypoint lever-agent` and the argument
# `init`, so this image's entrypoint and command never run for it. Instances that need extra runtimes or
# tools (a language toolchain, a KB CLI) extend it with their own Dockerfile
# `FROM lever.local/lever-claude:<arch>` (images are tagged by arch, not :latest) — see
# docs-site "Building the agent image".
#
# The bin/ and scionhook/ build-context dirs are staged by `make lever-image`
# (which cross-compiles the binaries for the image's arch and copies the
# pre-start hook). Do not commit them; they are build output.
#
# SCION_BASE selects the arch-tagged base (scion-claude:arm64 / :amd64) so the
# two arches never clobber a shared :latest; build-lever-image.sh passes it.
ARG SCION_BASE=scion-claude:arm64
FROM ${SCION_BASE}

USER root

# The in-jail lever binaries (pre-built for the image arch by `make lever-image`).
#  - lever-agent:    enrols the agent's mTLS identity + registers brokered MCP tools (run by the
#                    manager's hook); PID 1 of a worker or spawned agent (`lever-agent init`)
#  - lever-manager:  the manager's orchestration CLI (agent start/list, msg, watch)
#  - lever-tool-db:  the reference first-party capability tool (optional; handy for demos)
COPY bin/lever-agent   /usr/local/bin/lever-agent
COPY bin/lever-tool-db /usr/local/bin/lever-tool-db
COPY bin/lever-manager /usr/local/bin/lever-manager
RUN chmod 0755 /usr/local/bin/lever-agent /usr/local/bin/lever-tool-db /usr/local/bin/lever-manager

# The lever scion pre-start hook, at the user-independent system dir. sciontool
# searches /etc/scion/hooks before $HOME/.scion/hooks, so this fires for every
# container sciontool starts (the manager only: workers and spawned agents do not
# run sciontool, and lever-agent init boots them itself) and survives the
# per-agent /home/scion bind-mount. The hook runs
# `lever-agent boot`: generate the agent key IN the container (never leaves),
# enrol the mTLS identity with the broker, and register the capability MCP.
RUN mkdir -p /etc/scion/hooks/pre-start.d
COPY scionhook/pre-start /etc/scion/hooks/pre-start.d/10-lever-agent-boot
RUN chmod 0755 /etc/scion/hooks/pre-start.d/10-lever-agent-boot

# lever-toolshell: Claude Code's CLAUDE_CODE_SHELL_PREFIX (boot writes it into
# the managed settings when this file exists). Every tool command runs under a
# process limit below the container's pids limit and a raised oom_score_adj,
# so the agent's own work can't starve claude of processes or memory.
COPY scionhook/toolshell /usr/local/libexec/lever-toolshell
RUN chmod 0755 /usr/local/libexec/lever-toolshell

# Point Claude Code at the agent's enrolled mTLS identity (written by the hook at
# boot) so it presents a client cert and trusts the broker CA when connecting to
# the broker's /mcp/<tool>/ gateway over mutual TLS. Real Claude Code env vars; a
# client cert is sent only when the server requests one, so these are inert for
# the Anthropic API connection itself.
# (Docker's SecretsUsedInArgOrEnv linter flags CLAUDE_CODE_CLIENT_KEY on the
# "KEY" name — a false positive: these values are FILE PATHS, not secrets. The
# key material is generated in the container at boot and never baked in. Don't
# "fix" the warning by removing these; the harness needs the paths.)
ENV CLAUDE_CODE_CLIENT_CERT=/home/scion/.lever-id/agent.crt
ENV CLAUDE_CODE_CLIENT_KEY=/home/scion/.lever-id/agent.key
ENV NODE_EXTRA_CA_CERTS=/home/scion/.lever-id/ca.crt

# Claude Code is baked at an EXPLICIT version. The scion-claude base installs
# it UNPINNED, so its copy is whatever was latest when the base was last
# rebuilt — silently stale. Bump this ARG deliberately (or pass
# --build-arg CLAUDE_CODE_VERSION=...), rebuild, `lever apply`; running
# containers pick it up when next recreated (manager: `lever stop && lever up`).
# The in-container auto-updater stays disabled (DISABLE_AUTOUPDATER below):
# updates happen by image rebuild, never at runtime.
ARG CLAUDE_CODE_VERSION=2.1.322
RUN npm install -g @anthropic-ai/claude-code@${CLAUDE_CODE_VERSION} \
  && npm cache clean --force \
  && claude --version

# tmux from trixie-backports (lever#201). scion runs the harness in a tmux
# session, and the scion-claude base installs Debian trixie's tmux 3.5a
# (3.5a-3), whose server segfaulted in a manager about 2.5 minutes in and took
# the harness with it. The crash was a read past the end of a pane's grid in
# grid_line_length, the function an upstream 3.5a crash report (tmux issue
# 4556: copy mode after a size change) names. 3.6 and later carry fixes in
# the reflow and copy-mode code around it; that they cover this crash is
# likely, not proven (the operations guide, "tmux server crashes", keeps a
# core of the next one). trixie-backports carries a newer tmux built
# against trixie's own libraries, and apt checks it against the Debian archive
# signatures the base already trusts. The version is pinned, and so is the
# archive it comes from: a backports update removes the old version from
# deb.debian.org, so the source is a dated snapshot.debian.org copy of
# trixie-backports (TMUX_SNAPSHOT), which never changes. Its Release file is
# past its Valid-Until date, so apt is told not to check that date for this
# source only; the signature check stays. The backports source is removed
# again, so instance Dockerfiles that extend this image get trixie's apt
# sources unchanged. Only tmux comes from backports (no -t): its dependencies
# stay trixie's. With the source gone, tmux fixes arrive only by bumping both
# ARGs, to a snapshot that lists the new version.
ARG TMUX_VERSION=3.6b-1~bpo13+1
ARG TMUX_SNAPSHOT=20261001T000000Z
RUN . /etc/os-release \
  && test "$VERSION_CODENAME" = trixie \
  && test -s /usr/share/keyrings/debian-archive-keyring.gpg \
  && echo "deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg check-valid-until=no] http://snapshot.debian.org/archive/debian/${TMUX_SNAPSHOT}/ trixie-backports main" > /etc/apt/sources.list.d/lever-trixie-backports.list \
  && apt-get update \
  && apt-get install -y --no-install-recommends "tmux=${TMUX_VERSION}" \
  && rm -f /etc/apt/sources.list.d/lever-trixie-backports.list \
  && rm -rf /var/lib/apt/lists/* \
  && test "$(tmux -V)" = "tmux ${TMUX_VERSION%%-*}"
LABEL tmux_version="${TMUX_VERSION}"

# Persist the baked version as an image label so `lever doctor` can report it
# without running a container (build-arg → label; no runtime probe needed).
LABEL claude_code_version="${CLAUDE_CODE_VERSION}"

# Claude is baked in and its global dir is root-owned, so the scion user can't
# self-update it; the auto-updater would only fail noisily every session.
ENV DISABLE_AUTOUPDATER=1

# Own the agent HOME as the runtime user. The jail forces ROOTLESS Docker (the
# isolated machine's seccomp blocks bpf → rootful runc fails), and the base image
# leaves /home/scion root-owned; under rootless userns mapping a root-owned home
# is unwritable by the scion user, which breaks scion's post-start hook (the
# manager) and lever-agent init's first-run writes (the others). Owning it
# as scion (uid 1000) maps writable under rootless.
RUN chown -R scion:scion /home/scion

# Claude Code's managed-settings directory, where lever-agent boot writes the
# agent's claude_settings and after_compact_note, and turns off background
# agents and agent view, at every start. Under
# rootless podman the manager's pre-start hook and every other agent's
# lever-agent init run as scion, not root, so the directory
# must be scion's: the agent can therefore change the file during a session,
# and boot rewrites it from lever.yaml at the next start.
RUN install -d -o scion -g scion -m 0755 /etc/claude-code

# The lever version the binaries above were built from (what `lever version`
# prints for that source; build-lever-image.sh passes it). `lever doctor`
# compares it with the host lever: the image tag names only the arch, so a
# build from another lever source replaces it unseen. Declared last so a new
# value re-runs no layer.
ARG LEVER_VERSION=
LABEL lever_version="${LEVER_VERSION}"
# The in-jail compatibility version of those binaries (internal/jailabi).
# `lever doctor` compares it with the host lever before the release, so a
# release that changed no in-jail code needs no rebuild.
ARG LEVER_JAIL_ABI=
LABEL lever_jail_abi="${LEVER_JAIL_ABI}"

USER scion
