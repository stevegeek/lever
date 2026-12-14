# The base of lever's agent image: what lever's in-jail code needs in an
# agent container, and nothing else. image/lever-claude/Dockerfile adds the
# lever layer on top: Claude Code at its pin, tmux from trixie-backports, the
# lever binaries, the tool shell and /etc/claude-code.
#
# `make lever-image` builds this file as lever-agent-base:<arch>, then the
# lever layer FROM it. Nothing here is built on the host: the base is a node
# image plus Debian packages.
#
# What the agent container needs from this layer, and who needs it
# (image/contract/in-image.sh checks each of these against a built image):
#  - the agent user, uid and gid 1000, login shell zsh: podman's keep-id
#    mapping and every lever probe run as that user, and its home is the
#    agent's home (lever mounts it from the guest).
#  - git: the agent's own work in /workspace.
#  - tzdata, so a configured TZ takes effect (glibc silently falls back to
#    UTC for an unknown zone), and ca-certificates.
#  - procps: the agent uses pgrep and ps.
#  - python3: a convenience most agent work assumes.
#
# Left out on purpose: sudo (the agent gets no root in its container), gh
# (lever's agents reach GitHub through the broker's github tool), chromium,
# Playwright, Go, and the convenience tools (curl, wget, jq, ripgrep, less,
# make, g++, vim, rsync, unzip, openssh-client and the like). An instance
# that needs any of them adds it in its own Dockerfile FROM the finished
# image.
ARG NODE_IMAGE=node:24-trixie-slim
FROM ${NODE_IMAGE}

USER root
ARG DEBIAN_FRONTEND=noninteractive

# The node image's own user holds uid and gid 1000, which the agent user
# needs.
RUN set -eu; \
  . /etc/os-release; \
  test "$VERSION_CODENAME" = trixie; \
  u="$(getent passwd 1000 | cut -d: -f1)"; \
  if [ -n "$u" ]; then userdel -r "$u" 2>/dev/null || userdel "$u" 2>/dev/null || true; fi; \
  g="$(getent group 1000 | cut -d: -f1)"; \
  if [ -n "$g" ]; then groupdel "$g" 2>/dev/null || true; fi; \
  if getent passwd 1000 || getent group 1000; then exit 1; fi

RUN apt-get update \
  && apt-get install -y --no-install-recommends \
    ca-certificates git nano procps python3 tzdata zsh \
  && apt-get clean \
  && rm -rf /var/lib/apt/lists/*

# The agent user keeps the name Lever 1.x gave it, so a home carried over
# from 1.x keeps its paths.
RUN useradd -m -s /bin/zsh -u 1000 -U scion \
  && test "$(id -u scion):$(id -g scion)" = 1000:1000

# The npm global prefix is the agent user's, so the agent can npm install -g
# its own tools. The lever layer installs Claude Code into it as root.
RUN mkdir -p /home/scion/.claude /workspace \
    /usr/local/share/npm-global/bin /usr/local/share/npm-global/lib/node_modules \
  && chown -R scion:scion /home/scion /workspace /usr/local/share/npm-global

ENV NPM_CONFIG_PREFIX=/usr/local/share/npm-global
ENV PATH=/usr/local/share/npm-global/bin:${PATH}
ENV LC_ALL=C.UTF-8
ENV EDITOR=nano
ENV VISUAL=nano
ENV SHELL=/bin/zsh
ENV DEVCONTAINER=true

WORKDIR /workspace

CMD ["bash"]
