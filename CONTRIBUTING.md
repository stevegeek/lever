# Contributing

Developer notes for working on lever itself. For using lever, start at the
[README](README.md) and [getting started](docs-site/_guides/getting-started.md).

## Repository layout

| Path | What |
|---|---|
| `cmd/lever` | Host control plane: provisioning and lifecycle (`up`, `apply`, `stop`, `doctor`, ...). |
| `cmd/lever-manager` | In-jail orchestration CLI the manager agent runs (`agent`, `msg`, `watch`). |
| `cmd/lever-agent` | In-jail capability helper. Baked into the agent image; every agent's PID 1 (`lever-agent init`): it enrols the agent's mTLS identity, serves the capability MCP tool and runs claude in tmux. `cmd/lever-agent/toolshell/` holds the tool shell (copied into the image by `make lever-image`). |
| `cmd/lever-tool-db` | Reference first-party capability tool (optional). |
| `cmd/lever-tool-github` | Host-side broker tool: pushes an agent's git bundle to one `agent/*` branch with a short-lived GitHub App token; opt-in PR, merge and release operations (`-ops`). |
| `cmd/lever-tool-whisper` | Host-side broker tool: runs whisper.cpp's `whisper-server` for the chat page's dictation (over a Unix socket) and an optional agent `transcribe` operation. |
| `cmd/lever-tool-tts` | Host-side broker tool: runs sherpa-onnx's `sherpa-onnx-offline-tts` once per text for the chat page's read-aloud with server voices (over a Unix socket). |
| `captool/` | Public SDK for first-party capability tools (independent token verification + backstop). Imported by `examples/`; the only non-`internal` package. |
| `internal/` | Shared packages for all eight binaries (listed below). |
| `internal/agent` | In-jail lever-agent core: keypair, enrolment, capability MCP server, loopback gateway, token renewal. |
| `internal/agentledger` | Host record of each contact message the broker authorized an agent to send. |
| `internal/apply` | `lever apply`/`up` bring-up: the pure `Plan` and the `Run` executor. |
| `internal/backend` | The containment `Backend` contract. `common` (shared machinery for reach-the-guest backends), `guest` (the in-guest half of provisioning: argv-prefix transport, in-guest scripts, installing what `internal/provision` built), `lima`, `orbstack`, `registry` (name → constructor, jail argv, and the `Candidates` guarantee matrix), `backendtest` (shared fakes for backend tests). |
| `internal/buildstamp` | The build's provenance every lever binary reports: the commit (stamped with `-ldflags -X` by the Makefile and the release build, else Go's VCS stamp), dirty state and binary hash. Stdlib only. |
| `internal/bridge` | Poll-based agent-event → events-file bridge the manager watches. |
| `internal/broker` | The capability broker: enrol, request/delegate, MCP gateway, llm proxy, directives. `registry` (tool/operation registry and constraint mapping), `rules` (obtain/delegate policy), `brokertest` (test-only: a broker under test with its CA, server and mTLS clients). |
| `internal/brokerctl` | Host-side controller for the broker daemon: keys, `serve`, tool supervisor, stop. |
| `internal/chatfiles` | The chat page's file exchange (`remote.files`): where files live, allowed names, store/hash/copy. |
| `internal/chatledger` | Host record of the web chat posts the remote proxy forwarded (verified web chat). |
| `internal/cap` | Capability primitives: `ca` (instance CA, mTLS, rotation), `token` (Ed25519 capability tokens). |
| `internal/cli` | Shared by both binaries: the release `Version` constant and the `version` command. |
| `internal/cli/host` | Cobra commands for `lever` (host control plane). |
| `internal/cli/manager` | Cobra commands for `lever-manager` (runs inside the agent container). |
| `internal/cli/clitest` | Test-only helpers shared by `cli/host` and `cli/manager` tests. |
| `internal/cmdrun` | A command run's result (how podman says it ended, judged and checked), its output's bound and cut, and the check of a configured command. Shared by `podmanrt` and the broker. |
| `internal/daemon` | Pid-file and listener bookkeeping shared by the host-side daemons. |
| `internal/config` | `lever.yaml` schema, loading and validation. |
| `internal/egress` | Jail egress allowlist, and a closed agent's own ruleset, as iptables/ip6tables rules. |
| `internal/fileledger` | Host record of chat-page uploads and agent-shared files, with sha256 and size. |
| `internal/fsutil` | File helpers (`WriteFileAtomic`, tree-confined access, `InsideByIdentity`); stdlib only, plus `golang.org/x/sys/unix` for the identity check. |
| `internal/ghpush` | Host side of `lever-tool-github`: request checks, bundle import into a host mirror, the push, and the opt-in PR and release operations over the GitHub REST API. |
| `internal/hostledger` | Safe JSON-lines file handling shared by the host-side ledgers. |
| `internal/proc` | The single seam to external commands (`Runner`, `FakeRunner`). |
| `internal/httpjson` | JSON-over-HTTP client helper (`Post`, typed decode, the one error shape) used by every broker caller. |
| `internal/jail` | `JailRunner`: a `proc.Runner` that runs commands inside the jail. |
| `internal/mcp` | JSON-RPC 2.0 framing and the `tools/call` projection shared by the agent MCP server and `captool`; `MaxBodyBytes`. |
| `internal/opsig` | Operator-directive signature protocol. |
| `internal/provision` | Host-side build helpers that produce a local artefact for the guest (the shared `GoBinary` resolver). |
| `internal/retry` | `retry.Until`: the one bounded poll loop every wait-for-ready path uses. |
| `internal/remoteproxy` | `lever remote serve`: the authenticating reverse proxy, the assertion sign-in, chat page, file exchange and web push. |
| `internal/servicehost` | `lever service-host`: the service host's config, its stdio bridge and upstream proxy behind pinned mutual TLS with a per-tool ceiling, and the pairing, transport and probe the broker and `lever doctor` use. |
| `internal/sentledger` | Host record of every message lever itself sends to an agent. |
| `internal/sessionrec` | Host record of when each agent's session last started fresh, and with which skill text. |
| `internal/skills` | Framework-authored SKILL.md files scaffolded into instances. |
| `internal/state` | The `.lever-state` directory layout and its file helpers: JSON state, 0600 secrets, pid files, the remote-proxy stamp. |
| `internal/termsafe` | Makes guest-supplied strings safe to print on the operator's terminal. |
| `internal/testutil` | Stdlib-only assertion helpers shared by test packages (`WantErrIs`, `WantErrContaining`). |
| `internal/voice` | Speech on the host. Speech to text: the pinned Whisper models and `lever voice fetch`, the `whisper-server` supervisor and adapter, the dictation socket and the agent operation of `lever-tool-whisper`. Text to speech: the pinned speech model archives (unpacked with a manifest of every file), the sherpa-onnx adapter, the per-text runner and the speech socket of `lever-tool-tts`. |
| `internal/webpush` | Web Push (RFC 8030/8291/8292) sender for the chat page's notifications, stdlib only. |
| `internal/wire` | Leaf package: agent⇄broker request/response types, route paths and bootstrap material. Imports no other lever package. |
| `image/lever-claude` | Build context of the lever layer of the generic agent image (`lever.local/lever-claude:<arch>`). |
| `image/lever-agent` | The agent image's base (`lever-agent-base:<arch>`): the agent user and Debian packages. |
| `cmd/lever-upgrade-1x`, `internal/upgrade1x` | The separate tool that carries a Lever 1.x install over (`make lever-upgrade-1x`); nothing else imports it. |
| `image/contract` | The agent-image contract check (`make image-contract IMAGE=...`) and its tests. |
| `examples/` | Runnable instances used by docs and tests. |
| `docs-site/` | Jekyll site for lever.diaconou.com (`_guides`, `_reference`). |
| `tools/test` | Live end-to-end test scripts and the fake LLM upstream. |
| `docs/` | Design specs, plans, and audits. Historical records, not user docs. |

All binaries are built from one Go module (Go 1.26.9+, the `go` line of `go.mod`). The three in-jail binaries are cross-compiled
for `linux/<arch>` with `CGO_ENABLED=0` and copied to `/usr/local/bin` in the agent image.

After the release assets are uploaded, goreleaser writes the Homebrew cask (`homebrew_casks` in
`.goreleaser.yaml`) and pushes it to `Casks/lever.rb` in
[stevegeek/homebrew-tap](https://github.com/stevegeek/homebrew-tap). The workflow's
`GITHUB_TOKEN` cannot write to another repository, so this needs a repository secret
`HOMEBREW_TAP_TOKEN` on the lever repo: a fine-grained personal access token limited to the
`homebrew-tap` repository, with only **Contents: read and write**. Anyone holding it can change
what `brew install` runs on users' machines, so keep it to that one repository and renew it before
it expires (a fine-grained token lasts at most a year). Without the secret, or for a prerelease tag
(`v1.2.3-rc1`), goreleaser skips the push and the release still succeeds. If the push fails after
the release is published, the job fails but the release stands; do not re-run the job (the assets
already exist). Fix the token and update `Casks/lever.rb` in the tap by hand: the new `version`
and, for each of the four archives, its `sha256` from the release's `checksums.txt`.

## Build

```bash
make install          # host `lever`, `lever-tool-github`, `lever-tool-whisper`, `lever-tool-tts` → $PREFIX (default ~/.local/bin)
make lever-image      # cross-compile in-jail binaries + docker build the agent image (LEVER_IMAGE_ARCH, default: host Go arch)
make lever-image-bins # cross-compile in-jail binaries into an instance's image build context only
make image-contract   # check a built image (IMAGE=..., default lever.local/lever-claude:<arch>) against what lever needs
make lever-upgrade-1x # the separate 1.x upgrade tool (LEVER_UPGRADE_1X_OUT); not installed by make install
```

Never build a binary into the tree: `go build ./cmd/x` writes `./x` into the current directory.
Build to a scratch path (`go build -o /tmp/x ./cmd/x`), or use `go vet` and `go test`. Stage files
by name, not with `git add -A` or `git add .`, and check `git diff --cached --stat` before each
commit.

Machine-specific paths (`LEVER_INSTANCE`, `LEVER_IMAGE_CTX`, `PREFIX`) go in an untracked
`local.mk`; see `local.mk.example`. `make lever-image` refuses to overwrite an existing image tag
unless `LEVER_IMAGE_FORCE=1`.

## Test

```bash
go test ./...          # unit and acceptance-fixture tests
make test-integration  # `-tags integration` tests; each skips unless its env/tooling is present
make test-apikey-e2e   # live api-key /llm path with a fake upstream; needs OrbStack + podman
make test-lima-e2e     # live lima backend gate; needs Lima >= 2.0
make test-lima-stack-e2e # live whole stack (agent image, remote access, the upgrade from 1.x); needs Lima >= 2.0
make test-lima-chaos-e2e # live lifecycle races and faults (kill broker, lever, guest mid-up); needs IMAGE_TAR or IMAGE_CACHE
lever acceptance       # six-check live gate against a running instance
```

The three `test-lima-*` targets need util-linux `flock` and run one at a time: each holds
`${XDG_CACHE_HOME:-~/.cache}/lever-e2e.lock` and refuses while another run holds it. Each script
deletes and recreates its own VM, `lever-<name>`, where the name comes from `LIMA_E2E_NAME`,
`STACK_NAME` or `CHAOS_NAME` (never `NAME`) and must end in `e2e`; `KEEP=1` leaves
the VM for inspection.

CI (`.github/workflows/ci.yml`) runs `gofmt -l .` (must be empty), `go vet ./...`, `go build ./...`
and `go test -race ./...`. A release is a `v*` tag; the release workflow refuses a tag that does not
match `const Version` in `internal/cli/root.go` or that is not on `main`.

### Live test plan for guest hardening and nested virt

The guest crash recovery, `guest_kernel` and the recovery after a hard VM kill (lever#179) are
unit tested only; these live checks remain. Run each on a disposable instance, one live e2e at a
time, and never on a VM whose agents you need.

1. **A fresh `nested_virt` VM.** After the first apply: the three files
   (`/etc/sysctl.d/99-lever-crash-recovery.conf`, `/etc/modprobe.d/lever-no-efi-pstore.conf`,
   `/etc/default/grub.d/99-lever-crash-recovery.cfg`), the four sysctls live, `efi_pstore` not
   loaded, apply's `jail: reboot pending:` lines, and `linux-generic-hwe-26.04` installed. Then
   `lever stop`, `lever up`: doctor's *guest crash recovery* and *guest kernel* rows are green and
   `/proc/cmdline` has `efi_pstore.pstore_disable=1`.
2. **Re-apply.** No `update-grub` and no apt run; record the time the hardening adds to apply.
3. **Re-apply under `egress: closed` without the HWE kernel** (remove the package first): measure
   the delay and check the warning says the egress is closed. Then make an install fail (open
   posture, mirrors unreachable) and check the stamp `.lever-state/hwe-install-failed.json`
   (0600), the next closed-posture apply's warning, and that it runs no apt.
4. **A production-like VM without `nested_virt`.** No kernel change; `update-grub` succeeds on the
   Lima cloud image.
5. **A guest panic.** `echo c > /proc/sysrq-trigger` in the guest, under qemu (and vz on a Mac if
   possible): the VM comes back or stops (record which, per driver). Then `lever up` logs
   "suspending and resuming", the conversation is intact, and the record is not refused.
6. **QEMU killed while the manager runs**, then `lever up`: the same checks as step 5.
7. **A crash-truncated transcript.** Truncate the last line of the manager's session JSONL, then
   resume: does `claude --continue` accept it?
8. **Doctor on OrbStack**: both rows say not applicable.
9. **Soak.** A nested VM under CPU and IO load for 24 h on the HWE kernel, watching the guest
   serial log (`~/.lima/<vm>/serial*.log`) for soft lockups.

Record results (no host names) in the operations guide's table of host/guest kernel pairs, and
update its "verified/unverified" notes.

### Refreshing the Lima guest image

`GuestImages` in `internal/backend/lima/template.go` pins the Ubuntu cloud image new Lima VMs boot:
one dated release directory (`releases/<codename>/release-YYYYMMDD/`, never the moving `release/`
alias) and one sha256 per architecture. A VM made from it starts at that serial's patch level, so
move the pin forward now and then:

1. Pick the newest `release-YYYYMMDD` directory under
   `https://cloud-images.ubuntu.com/releases/<codename>/`.
2. Check the signature of its `SHA256SUMS` (`SHA256SUMS.gpg`, the Ubuntu cloud image signing key
   `D2EB 4462 6FDD C30B 513D 5BB7 1A5D 6C4C 7DB8 7C81`) and copy the two `server-cloudimg`
   `amd64` and `arm64` `.img` digests from it. Never type a digest by hand.
3. Run `make test-lima-e2e` on the new pin.

Existing VMs are not affected: Lima reads the image only at create time.

### Bumping the jail ABI

`JailABI` in `internal/jailabi/jailabi.go` is the in-jail compatibility version. `make lever-image`
stamps it on the agent image as the `lever_jail_abi` label, and `lever doctor`'s `agent lever
version` row compares it with the host `lever`, so a release that changed no in-jail code needs no
image rebuild. The in-jail code is everything baked into the image: `cmd/lever-agent`,
`cmd/lever-manager`, `cmd/lever-tool-db`, the tool shell, `internal/agent`,
`internal/wire`, every package they import (`go list -deps`; external modules by version), the
image Dockerfile, and the Go version in `go.mod`. `internal/jailabi/fingerprint.txt` holds a hash
of those and lists what it covers. Go files are hashed as their token stream, so comments, blank
lines and spacing do not count, nor does the value of the release `Version` constant in
`internal/cli`; `//go:` directives (build constraints, `go:embed` and the like) do count. When `TestJailFingerprint` fails after your change:

1. add one to `JailABI`;
2. run `go test ./internal/jailabi -run TestJailFingerprint -update`;
3. commit `jailabi.go` and `fingerprint.txt` with the change.

The update refuses to record a new hash under the old number. Bump `JailABI` by hand, then run the
update, when the code is the same but its meaning on the wire changed. Two branches that each bump
it conflict in `fingerprint.txt`: after the merge, bump once more and run the update. Deleting
`fingerprint.txt` and running the update re-records it without a bump, so only do that when no
image has shipped with the current `JailABI`.

## Comments

A comment says what the code cannot: a non-obvious why, a constraint, a security assumption or
invariant, a gotcha, or a contract a caller must keep. Keep it short.

- Do not describe what the code does; name things so it reads on its own.
- Do not reference tickets or card numbers, issue or PR links, other projects, people, or private
  context.
- Do not write history ("it used to", "before this change", "renamed from"). Design reasoning and
  history go in the commit message, the PR text or the docs.
- Keep license headers, package doc comments, short doc comments on exported identifiers, tool
  directives (`//go:`, `//nolint`) and comments that state a security assumption.
- In tests, a comment may say what a non-obvious test proves.

## Release checklist

Before tagging, besides a green CI:

- `CHANGELOG.md` has the release's section, and `const Version` matches the tag.
- One live end-to-end run (`make test-lima-e2e`) on the release candidate.
- **A change to the agent's boot step** (`lever-agent init` and boot, or anything they read or
  write) needs a live boot on a throwaway rootless instance, with the uid boot ran as checked there
  (the owner of the files boot wrote). Under rootless podman boot runs as the agent user (uid
  1000), not root; a review that relies on boot's uid must name the check it made.

## Docs

`docs-site/` builds with `cd docs-site && bundle exec jekyll build`. Docs describe the current
implementation only: no status notes, roadmap, or changelog content. Record changes in
`CHANGELOG.md`.
