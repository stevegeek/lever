# The generic Lever agent image: lever's base (image/lever-agent) + the
# in-jail lever binaries. This is the minimal, instance-agnostic base every lever
# instance can run as-is. One image serves every agent, the manager included:
# Lever's own podman runtime starts each with
# `--entrypoint /usr/local/bin/lever-agent` and the argument `init`, so this
# image's entrypoint and command never run. lever-agent init is PID 1: it
# enrols the agent, starts the sidecars and runs claude in tmux. Instances that need extra runtimes or
# tools (a language toolchain, a KB CLI) extend it with their own Dockerfile
# `FROM lever.local/lever-claude:<arch>` (images are tagged by arch, not :latest) — see
# docs-site "Building the agent image".
#
# The bin/ and toolshell/ build-context dirs are staged by `make lever-image`
# (which cross-compiles the binaries for the image's arch and copies the tool
# shell). Do not commit them; they are build output.
#
# LEVER_BASE selects the arch-tagged base (lever-agent-base:arm64 / :amd64)
# so the two arches never clobber a shared :latest; build-lever-image.sh
# builds it and passes it.
ARG LEVER_BASE=lever-agent-base:arm64
FROM ${LEVER_BASE}

USER root

# The in-jail lever binaries (pre-built for the image arch by `make lever-image`).
#  - lever-agent:    every agent's PID 1 (`lever-agent init`), which enrols the agent's mTLS
#                    identity and registers the brokered MCP tools
#  - lever-manager:  the manager's orchestration CLI (agent start/list, msg, watch)
#  - lever-tool-db:  the reference first-party capability tool (optional; handy for demos)
COPY bin/lever-agent   /usr/local/bin/lever-agent
COPY bin/lever-tool-db /usr/local/bin/lever-tool-db
COPY bin/lever-manager /usr/local/bin/lever-manager
RUN chmod 0755 /usr/local/bin/lever-agent /usr/local/bin/lever-tool-db /usr/local/bin/lever-manager

# lever-toolshell: Claude Code's CLAUDE_CODE_SHELL_PREFIX (boot writes it into
# the managed settings when this file exists). Every tool command runs under a
# process limit below the container's pids limit and a raised oom_score_adj,
# so the agent's own work can't starve claude of processes or memory.
COPY toolshell/toolshell /usr/local/libexec/lever-toolshell
RUN chmod 0755 /usr/local/libexec/lever-toolshell

# Point Claude Code at the agent's enrolled mTLS identity (written by
# lever-agent init at each start) so it presents a client cert and trusts the broker CA when connecting to
# the broker's /mcp/<tool>/ gateway over mutual TLS. Real Claude Code env vars; a
# client cert is sent only when the server requests one, so these are inert for
# the Anthropic API connection itself.
# (Docker's SecretsUsedInArgOrEnv linter flags CLAUDE_CODE_CLIENT_KEY on the
# "KEY" name — a false positive: these values are FILE PATHS, not secrets. The
# key material is generated in the container at boot and never baked in. Don't
# "fix" the warning by removing these; the harness needs the paths.)
ENV CLAUDE_CODE_CLIENT_CERT=/home/lever/.lever-id/agent.crt
ENV CLAUDE_CODE_CLIENT_KEY=/home/lever/.lever-id/agent.key
ENV NODE_EXTRA_CA_CERTS=/home/lever/.lever-id/ca.crt

# Claude Code is baked at an EXPLICIT version. Bump this ARG deliberately (or pass
# --build-arg CLAUDE_CODE_VERSION=...), rebuild, `lever apply`; running
# containers pick it up when next recreated (manager: `lever stop && lever start`).
# The in-container auto-updater stays disabled (DISABLE_AUTOUPDATER below):
# updates happen by image rebuild, never at runtime.
ARG CLAUDE_CODE_VERSION=2.1.354
RUN npm install -g @anthropic-ai/claude-code@${CLAUDE_CODE_VERSION} \
  && npm cache clean --force \
  && claude --version

# tmux from trixie-backports (lever#201). lever-agent init runs claude in a
# tmux session, and Debian trixie's own tmux 3.5a (3.5a-3) had a server that segfaulted in a manager about 2.5 minutes in and took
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

# Claude is baked in and its global dir is root-owned, so the agent user can't
# self-update it; the auto-updater would only fail noisily every session.
ENV DISABLE_AUTOUPDATER=1

# Own the agent HOME as the agent user (uid 1000): the jail runs rootless
# podman, and under its userns mapping a root-owned home is unwritable by the
# agent, which breaks lever-agent init's first-run writes. The npm install
# above runs as root and can leave root-owned files in it.
RUN chown -R lever:lever /home/lever

# Claude Code's managed-settings directory, where lever-agent boot writes the
# agent's claude_settings and after_compact_note, and turns off background
# agents and agent view, at every start. Under
# rootless podman lever-agent init runs as the agent user, not root, so the
# directory must be the agent's: the agent can therefore change the file during a session,
# and boot rewrites it from lever.yaml at the next start.
RUN install -d -o lever -g lever -m 0755 /etc/claude-code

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

USER lever
