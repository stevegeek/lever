# Machine-specific values go in an untracked `local.mk` (see local.mk.example).
# It is included first, so its values win over the `?=` defaults below, as do
# the command line and the environment.
-include local.mk

# Where the host `lever` control-plane binary is installed (must be on PATH).
PREFIX ?= $(HOME)/.local/bin
# The instance tree, bind-mounted into the manager container.
LEVER_INSTANCE ?= $(HOME)/lever-instance

# Install the host `lever` binary and the host tools onto PATH.
.PHONY: install
install:
	@mkdir -p $(PREFIX)
	# Without cgo, as the release builds: the chat server child's Landlock
	# sandbox needs it on a kernel below 7.0 (chatserver.SandboxSupport).
	CGO_ENABLED=0 go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_STAMP_LDFLAGS)" -o $(PREFIX)/lever ./cmd/lever
	@echo "installed $(PREFIX)/lever"; $(PREFIX)/lever version
	go build -ldflags "-X main.Version=$(LEVER_VERSION)" -o $(PREFIX)/lever-tool-github ./cmd/lever-tool-github
	@echo "installed $(PREFIX)/lever-tool-github"
	go build -ldflags "-X main.Version=$(LEVER_VERSION)" -o $(PREFIX)/lever-tool-whisper ./cmd/lever-tool-whisper
	@echo "installed $(PREFIX)/lever-tool-whisper"
	go build -ldflags "-X main.Version=$(LEVER_VERSION)" -o $(PREFIX)/lever-tool-tts ./cmd/lever-tool-tts
	@echo "installed $(PREFIX)/lever-tool-tts"

# The 1.x to 2.0 upgrade tool: its own binary, not installed by `install`
# (see docs-site/_guides/upgrade-from-1x.md). Built into $(PREFIX) unless
# LEVER_UPGRADE_1X_OUT names another path.
LEVER_UPGRADE_1X_OUT ?= $(PREFIX)/lever-upgrade-1x
.PHONY: lever-upgrade-1x
lever-upgrade-1x:
	@mkdir -p $(dir $(LEVER_UPGRADE_1X_OUT))
	go build $(LEVER_BUILDVCS) -ldflags "-X main.Version=$(LEVER_VERSION) $(LEVER_STAMP_LDFLAGS)" -o $(LEVER_UPGRADE_1X_OUT) ./cmd/lever-upgrade-1x
	@echo "built $(LEVER_UPGRADE_1X_OUT)"; $(LEVER_UPGRADE_1X_OUT) version

# The release version lives in internal/cli/root.go (CI greps that exact file).
# lever-agent cannot link internal/cli, so internal/agent.Version is stamped at
# build time.
LEVER_VERSION := $(shell sed -n 's/^const Version = "\(.*\)"/\1/p' internal/cli/root.go)
# The commit every lever binary reports (internal/buildstamp). It wins over Go's
# VCS stamp, which is wrong in a nested git worktree (see LEVER_BUILDVCS).
# Lazy (`=`), so git only runs for the targets that build.
LEVER_GIT_COMMIT = $(shell git rev-parse HEAD 2>/dev/null)
LEVER_STAMP_LDFLAGS = -X github.com/stevegeek/lever/internal/buildstamp.revision=$(LEVER_GIT_COMMIT) \
	-X github.com/stevegeek/lever/internal/buildstamp.modified=$(if $(LEVER_GIT_DIRTY),true,false)
LEVER_AGENT_LDFLAGS = -X github.com/stevegeek/lever/internal/agent.Version=$(LEVER_VERSION) $(LEVER_STAMP_LDFLAGS)
# lever-tool-db reports its version the same way (captool serverInfo).
LEVER_TOOL_DB_LDFLAGS = -X main.Version=$(LEVER_VERSION) $(LEVER_STAMP_LDFLAGS)
# The agent image's lever_version label: what `lever version` prints for this
# source, so `lever doctor` can compare the image's binaries with the host
# lever. Lazy (`=`), so git only runs for the targets that build an image.
LEVER_GIT_REV = $(shell git rev-parse --short=12 HEAD 2>/dev/null)
LEVER_GIT_DIRTY = $(shell test -n "$$(git status --porcelain 2>/dev/null)" && echo -dirty)
# Go's VCS stamping takes the first .git directory above the source, so in a
# git worktree (where .git is a file) nested inside another checkout it stamps
# that checkout's commit. There, build without it, so `go version -m` names no
# wrong commit; LEVER_STAMP_LDFLAGS carries the right one.
LEVER_BUILDVCS = $(if $(wildcard .git/HEAD),,-buildvcs=false)
LEVER_IMAGE_VERSION = $(LEVER_VERSION)$(if $(LEVER_GIT_REV), ($(LEVER_GIT_REV)$(LEVER_GIT_DIRTY)))
# The agent image's lever_jail_abi label (internal/jailabi), which `lever
# doctor` compares with the host lever. A test in internal/jailabi keeps this
# sed's line shape.
LEVER_JAIL_ABI := $(shell sed -n 's/^const JailABI = \([0-9]*\)$$/\1/p' internal/jailabi/jailabi.go)

# The jail's Linux arch; override for a cross build.
LEVER_IMAGE_ARCH ?= $(shell go env GOARCH)

# Cross-compile the in-jail agent helper for the acceptance gate (run directly
# in the VM).
.PHONY: lever-agent-linux
lever-agent-linux:
	@mkdir -p $(LEVER_INSTANCE)/vendor/bin
	GOOS=linux GOARCH=$(LEVER_IMAGE_ARCH) CGO_ENABLED=0 \
		go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_AGENT_LDFLAGS)" -o $(LEVER_INSTANCE)/vendor/bin/lever-agent ./cmd/lever-agent
	@file $(LEVER_INSTANCE)/vendor/bin/lever-agent

# The instance's lever-claude image build context.
LEVER_IMAGE_CTX ?= $(LEVER_INSTANCE)/image/lever-claude

# Stage the in-jail binaries and the tool shell into LEVER_IMAGE_CTX
# for the instance's build-lever-image.sh.
.PHONY: lever-image-bins
lever-image-bins:
	@mkdir -p $(LEVER_IMAGE_CTX)/bin $(LEVER_IMAGE_CTX)/toolshell
	GOOS=linux GOARCH=$(LEVER_IMAGE_ARCH) CGO_ENABLED=0 \
		go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_AGENT_LDFLAGS)" -o $(LEVER_IMAGE_CTX)/bin/lever-agent ./cmd/lever-agent
	GOOS=linux GOARCH=$(LEVER_IMAGE_ARCH) CGO_ENABLED=0 \
		go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_TOOL_DB_LDFLAGS)" -o $(LEVER_IMAGE_CTX)/bin/lever-tool-db ./cmd/lever-tool-db
	GOOS=linux GOARCH=$(LEVER_IMAGE_ARCH) CGO_ENABLED=0 \
		go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_STAMP_LDFLAGS)" -o $(LEVER_IMAGE_CTX)/bin/lever-manager ./cmd/lever-manager
	cp cmd/lever-agent/toolshell/toolshell $(LEVER_IMAGE_CTX)/toolshell/toolshell
	chmod +x $(LEVER_IMAGE_CTX)/toolshell/toolshell
	@file $(LEVER_IMAGE_CTX)/bin/lever-agent $(LEVER_IMAGE_CTX)/bin/lever-tool-db $(LEVER_IMAGE_CTX)/bin/lever-manager

# Build the generic agent image lever.local/lever-claude:<arch> in-repo: lever's
# base (image/lever-agent) as lever-agent-base:<arch>, then the lever layer
# FROM it (see the build script).
FRAMEWORK_IMAGE_CTX := image/lever-claude
.PHONY: lever-image
lever-image: framework-image-stage
	LEVER_IMAGE_ARCH=$(LEVER_IMAGE_ARCH) LEVER_IMAGE_VERSION="$(LEVER_IMAGE_VERSION)" LEVER_JAIL_ABI="$(LEVER_JAIL_ABI)" bash $(FRAMEWORK_IMAGE_CTX)/build-lever-image.sh

# Stage the in-jail binaries and the tool shell into image/lever-claude, the
# build context of the lever layer.
.PHONY: framework-image-stage
framework-image-stage:
	@mkdir -p $(FRAMEWORK_IMAGE_CTX)/bin $(FRAMEWORK_IMAGE_CTX)/toolshell
	GOOS=linux GOARCH=$(LEVER_IMAGE_ARCH) CGO_ENABLED=0 \
		go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_AGENT_LDFLAGS)" -o $(FRAMEWORK_IMAGE_CTX)/bin/lever-agent ./cmd/lever-agent
	GOOS=linux GOARCH=$(LEVER_IMAGE_ARCH) CGO_ENABLED=0 \
		go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_TOOL_DB_LDFLAGS)" -o $(FRAMEWORK_IMAGE_CTX)/bin/lever-tool-db ./cmd/lever-tool-db
	GOOS=linux GOARCH=$(LEVER_IMAGE_ARCH) CGO_ENABLED=0 \
		go build $(LEVER_BUILDVCS) -ldflags "$(LEVER_STAMP_LDFLAGS)" -o $(FRAMEWORK_IMAGE_CTX)/bin/lever-manager ./cmd/lever-manager
	cp cmd/lever-agent/toolshell/toolshell $(FRAMEWORK_IMAGE_CTX)/toolshell/toolshell
	chmod +x $(FRAMEWORK_IMAGE_CTX)/toolshell/toolshell

# Check a built agent image against what lever needs in it
# (image/contract). IMAGE defaults to the agent image for LEVER_IMAGE_ARCH;
# LEVER_IMAGE_MAX_MB fails an image above that size. Needs docker (or
# CONTAINER_CLI=podman); runs the image with no network. The expected arch is
# the image tag's unless LEVER_IMAGE_ARCH is given on the command line or in
# the environment (the host default would wrongly fail a cross-arch image).
IMAGE ?= lever.local/lever-claude:$(LEVER_IMAGE_ARCH)
.PHONY: image-contract
image-contract:
	LEVER_JAIL_ABI="$(LEVER_JAIL_ABI)" LEVER_IMAGE_ARCH=$(if $(filter command line environment,$(origin LEVER_IMAGE_ARCH)),$(LEVER_IMAGE_ARCH)) bash image/contract/check-image.sh "$(IMAGE)"

# Print the lever_version label value, for an instance image build that sets
# the label in its own Dockerfile.
.PHONY: lever-image-version
lever-image-version:
	@echo "$(LEVER_IMAGE_VERSION)"

# Print the lever_jail_abi label value, for the same kind of image build.
.PHONY: lever-image-jail-abi
lever-image-jail-abi:
	@echo "$(LEVER_JAIL_ABI)"

# The in-jail binaries ship baked into the agent image, not in the tree.
.PHONY: all
all: install

# Tests behind the `integration` build tag. Each skips unless its own
# prerequisites are present.
.PHONY: test-integration
test-integration:
	go test -tags integration -timeout 40m ./...

# The terminal page and the chat page's agent tools in Playwright's Chromium
# (TestTerminalPageInChromium, TestAgentPanelInChromium, TestRoomAdminInChromium).
# It needs node, playwright-core in LEVER_PLAYWRIGHT_NODE_PATH, and that
# version's Chromium build under PLAYWRIGHT_BROWSERS_PATH (default
# /opt/ms-playwright). Install both once, at the version the tests run on:
#   npm install --prefix ~/.cache/lever-playwright playwright-core@1.64.0
#   PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright \
#     ~/.cache/lever-playwright/node_modules/.bin/playwright-core install chromium
# LEVER_PLAYWRIGHT_NODE_PATH defaults to that install's node_modules.
# LEVER_PLAYWRIGHT_CHROME names the chrome binary when it is elsewhere, and
# LEVER_PLAYWRIGHT_SHOTS a directory for screenshots.
LEVER_PLAYWRIGHT_NODE_PATH ?= $(HOME)/.cache/lever-playwright/node_modules
.PHONY: test-browser
test-browser:
	@test -d "$(LEVER_PLAYWRIGHT_NODE_PATH)/playwright-core" || { echo "no playwright-core in $(LEVER_PLAYWRIGHT_NODE_PATH); see the Makefile's test-browser notes"; exit 1; }
	LEVER_PLAYWRIGHT_NODE_PATH="$(LEVER_PLAYWRIGHT_NODE_PATH)" go test -count=1 -v -run '^(TestTerminalPageInChromium|TestAgentPanelInChromium|TestRoomAdminInChromium|TestChatLinksInChromium|TestChatReconnectInChromium|TestChatOnAPhoneInChromium|TestChatFilesInChromium|TestFilePageIsLockedInChromium|TestPagesUnderAPrefixInChromium|TestFramesInChromium)$$' ./internal/remoteproxy/

# Live api-key e2e against a fake upstream (no real key). Needs OrbStack and
# podman.
.PHONY: test-apikey-e2e
test-apikey-e2e: install lever-image-bins
	LEVER_IMAGE_ARCH=$(LEVER_IMAGE_ARCH) LEVER_IMAGE_VERSION="$(LEVER_IMAGE_VERSION)" LEVER_JAIL_ABI="$(LEVER_JAIL_ABI)" bash $(LEVER_IMAGE_CTX)/build-lever-image.sh
	bash tools/test/apikey-e2e.sh

# The live Lima e2e targets run one at a time on a machine: each holds this
# lock for its run and refuses at once while another holds it. e2e-lock-free
# refuses before install replaces the binaries a running e2e uses (a run that
# starts in between still can). -o keeps the lock out of the daemons a run
# leaves behind, such as a KEEP=1 VM's.
E2E_LOCK = $${XDG_CACHE_HOME:-$$HOME/.cache}/lever-e2e.lock
E2E_LOCKED = command -v flock >/dev/null 2>&1 || { echo "flock not found: the live e2e targets need util-linux flock"; exit 1; }; \
	mkdir -p "$$(dirname "$(E2E_LOCK)")" && flock -n -o -E 75 "$(E2E_LOCK)"
E2E_HELD = { rc=$$?; [ "$$rc" != 75 ] || echo "another live e2e holds $(E2E_LOCK); wait for it to finish"; exit "$$rc"; }

.NOTPARALLEL: test-lima-e2e test-lima-stack-e2e test-lima-shared-e2e test-lima-github-e2e test-lima-chaos-e2e test-hub-e2e

.PHONY: e2e-lock-free
e2e-lock-free:
	@$(E2E_LOCKED) true || $(E2E_HELD)

# A hub with no jail (lever hub serve) on the host alone: no VM, no podman.
# A hub that runs the central chat server (chat.serve) and a stand-in member
# instance in a temporary directory; it builds its own binaries and measures
# the peak resident memory of the hub and of its chat child (over 64 MiB
# fails). It holds the e2e lock like the Lima targets.
.PHONY: test-hub-e2e
test-hub-e2e: e2e-lock-free
	@$(E2E_LOCKED) bash tools/test/e2e-watchdog.sh 900 bash tools/test/hub-e2e.sh || $(E2E_HELD)

# Live e2e on a real Lima VM (Lima >= 2.0): acceptance checks under both
# egress postures, port-forward suppression, re-bring-up and teardown. The VM
# is lever-<LIMA_E2E_NAME> (default lever-limae2e).
.PHONY: test-lima-e2e
test-lima-e2e: e2e-lock-free install
	@$(E2E_LOCKED) bash tools/test/lima-e2e.sh || $(E2E_HELD)

# The whole stack (agent image, manager, worker, remote access, the upgrade
# from 1.x); see the script's header for what it needs.
.PHONY: test-lima-stack-e2e
test-lima-stack-e2e: e2e-lock-free install
	@$(E2E_LOCKED) bash tools/test/lima-stack-e2e.sh || $(E2E_HELD)

# Rooms with other instances: a hub with no jail that runs the central chat
# server on the host, and two instances on two Lima VMs; see the script's
# header. Needs IMAGE_CACHE or IMAGE_TAR
# for the agent image (or builds it in the first VM).
.PHONY: test-lima-shared-e2e
test-lima-shared-e2e: e2e-lock-free install
	@$(E2E_LOCKED) bash tools/test/e2e-watchdog.sh 5400 bash tools/test/lima-shared-e2e.sh || $(E2E_HELD)

# The github tool across agents (T2068): one instance, a stub GitHub on the host
# and a tool built with the e2estub tag. Needs IMAGE_CACHE or IMAGE_TAR.
.PHONY: test-lima-github-e2e
test-lima-github-e2e: e2e-lock-free install
	@$(E2E_LOCKED) bash tools/test/e2e-watchdog.sh 5400 bash tools/test/lima-github-e2e.sh || $(E2E_HELD)

# Live e2e of the lifecycle under races and faults on a real Lima VM: pairs of
# lever commands at once, and the broker, lever or the guest killed
# during an up, each followed by an up that must converge. Bounded by
# CHAOS_BUDGET (default 30 min); a watchdog stops the whole run 90 min past
# it. Needs IMAGE_TAR or IMAGE_CACHE (an archive the stack e2e saved); see the
# script's header.
.PHONY: test-lima-chaos-e2e
test-lima-chaos-e2e: e2e-lock-free install
	@$(E2E_LOCKED) bash tools/test/e2e-watchdog.sh $$(( $${CHAOS_BUDGET:-1800} + 5400 )) bash tools/test/lima-chaos-e2e.sh || $(E2E_HELD)
