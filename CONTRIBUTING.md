# Contributing

Developer notes for working on lever itself. For using lever, start at the
[README](README.md) and [getting started](docs-site/_guides/getting-started.md).

## Repository layout

| Path | What |
|---|---|
| `cmd/lever` | The host command: provisioning, lifecycle, the broker, the remote proxy and the chat server. |
| `cmd/lever-manager` | In the jail: the manager agent's command (`agent`, `msg`, `watch`). |
| `cmd/lever-agent` | In the jail: the first process of every agent (`lever-agent init`), its enrolment, gateway and capability MCP server. `toolshell/` holds the shell wrapper for its tool commands. |
| `cmd/lever-tool-github`, `-whisper`, `-tts` | The broker tools shipped for the host. |
| `cmd/lever-tool-db` | A reference first-party capability tool, baked into the image. |
| `captool/` | Public SDK for first-party capability tools; the only public package. |
| `internal/` | Everything else, below. |
| `image/` | The agent image: its base (`lever-agent`), the lever layer (`lever-claude`) and the contract check (`contract`). |
| `examples/` | Runnable instances; tests load their configs. |
| `docs-site/` | The Jekyll site (`_guides`, `_reference`). |
| `tools/test` | Live end-to-end scripts and the fake services they use. |

The main parts of `internal/`; each package's doc comment says what it holds:

| Area | Packages |
|---|---|
| Commands | `cli` (`host`, `manager`), `config`, `state`, `progress`, `skills` |
| Bring-up and the jail | `apply`, `backend` (`lima`, `orbstack`, `guest`), `egress`, `jail`, `imagebuild`, `imageref`, `jailabi` |
| Agent runtime | `agentrt` (the model), `podmanrt` (podman), `agent` (in the container), `bridge`, `cmdrun` |
| Broker | `broker`, `brokerctl`, `cap` (CA and tokens), `mcp`, `opsig`, `servicehost`, `sentledger`, `usageledger` |
| Chat | `chatserver`, `chatclient`, `msgstore`, `rooms`, `identity`, `ids`, `mention`, `chatfiles`, `chathook` |
| Web page | `remoteproxy`, `termframe`, `webpush`, `voice` |
| Backups | `convbackup`, `workersession`, `treebackup` |
| Shared | `wire` (agent and broker types; imports no lever package), `proc` (the one way to run external commands), `fsutil`, `hostledger`, `httpjson`, `logging`, `termsafe`, `wait`, `retry` |

All binaries come from one Go module. The three in-jail binaries (`lever-agent`, `lever-manager`,
`lever-tool-db`) are cross-compiled for `linux/<arch>` with `CGO_ENABLED=0`.

## Build

```bash
make install          # host `lever`, `lever-tool-github`, `lever-tool-whisper`, `lever-tool-tts` → $PREFIX (default ~/.local/bin)
make lever-image      # cross-compile in-jail binaries + docker build the agent image (LEVER_IMAGE_ARCH, default: host Go arch)
make lever-image-bins # cross-compile in-jail binaries into an instance's image build context only (LEVER_IMAGE_CTX)
make image-contract   # check a built image (IMAGE=..., default lever.local/lever-claude:<arch>) against what lever needs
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
make test-lima-stack-e2e # live whole stack (agent image, remote access); needs Lima >= 2.0
make test-lima-shared-e2e # live rooms between two instances and a hub; needs IMAGE_TAR or IMAGE_CACHE
make test-lima-github-e2e # live github tool against a stub GitHub; needs IMAGE_TAR or IMAGE_CACHE
make test-hub-e2e      # a hub with no jail, on the host alone
make test-browser      # the web pages in Playwright's Chromium; the Makefile says how to install it
make test-lima-chaos-e2e # live lifecycle races and faults (kill broker, lever, guest mid-start); needs IMAGE_TAR or IMAGE_CACHE
lever acceptance       # six-check live gate against a running instance
```

The `test-lima-*` and `test-hub-e2e` targets need util-linux `flock` and run one at a time: each holds
`${XDG_CACHE_HOME:-~/.cache}/lever-e2e.lock` and refuses while another run holds it. Each Lima script
deletes and recreates its own VMs, `lever-<name>`; the name (`LIMA_E2E_NAME`, `STACK_NAME`,
`CHAOS_NAME`) must end in `e2e`, and `KEEP=1` leaves the VM for inspection. Each script's header has the
rest of its settings.

CI (`.github/workflows/ci.yml`) runs `gofmt -l .` (must be empty), `go vet ./...`, `go build ./...`
and `go test -race ./...`.

### Live test plan for guest hardening and nested virt

The guest crash recovery, `guest_kernel` and the recovery after a hard VM kill (lever#179) are
unit tested only; these live checks remain. Run each on a disposable instance, one live e2e at a
time, and never on a VM whose agents you need.

1. **A fresh `nested_virt` VM.** After the first apply: the three files
   (`/etc/sysctl.d/99-lever-crash-recovery.conf`, `/etc/modprobe.d/lever-no-efi-pstore.conf`,
   `/etc/default/grub.d/99-lever-crash-recovery.cfg`), the four sysctls live, `efi_pstore` not
   loaded, apply's `jail: reboot pending:` lines, and `linux-generic-hwe-26.04` installed. Then
   `lever stop`, `lever start`: doctor's *guest crash recovery* and *guest kernel* rows are green and
   `/proc/cmdline` has `efi_pstore.pstore_disable=1`.
2. **Re-apply.** No `update-grub` and no apt run; record the time the hardening adds to apply.
3. **Re-apply under `egress: closed` without the HWE kernel** (remove the package first): measure
   the delay and check the warning says the egress is closed. Then make an install fail (open
   posture, mirrors unreachable) and check the stamp `.lever-state/hwe-install-failed.json`
   (0600), the next closed-posture apply's warning, and that it runs no apt.
4. **A production-like VM without `nested_virt`.** No kernel change; `update-grub` succeeds on the
   Lima cloud image.
5. **A guest panic.** `echo c > /proc/sysrq-trigger` in the guest, under qemu (and vz on a Mac if
   possible): the VM comes back or stops (record which, per driver). Then `lever start` logs
   "suspending and resuming", the conversation is intact, and the record is not refused.
6. **QEMU killed while the manager runs**, then `lever start`: the same checks as step 5.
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

## Release

A release is a `v*` tag. The release workflow refuses a tag that does not match `const Version` in
`internal/cli/root.go` or that is not on `main`. Before tagging, besides a green CI:

- `CHANGELOG.md` has the release's section, and `const Version` matches the tag.
- One live end-to-end run (`make test-lima-e2e`) on the release candidate.
- **A change to the agent's boot step** (`lever-agent init` and boot, or anything they read or
  write) needs a live boot on a throwaway rootless instance, with the uid boot ran as checked there
  (the owner of the files boot wrote). Under rootless podman boot runs as the agent user (uid
  1000), not root; a review that relies on boot's uid must name the check it made.

goreleaser then writes the Homebrew cask and pushes it to
[stevegeek/homebrew-tap](https://github.com/stevegeek/homebrew-tap), with the repository secret
`HOMEBREW_TAP_TOKEN`: a fine-grained token limited to that repository, with only **Contents: read and
write**. Anyone holding it can change what `brew install` runs on users' machines. Renew it before it
expires (a year at most). Without the secret, or for a prerelease tag, the push is skipped. If the push
fails after the release is published, do not re-run the job, since the assets already exist: fix the token
and update `Casks/lever.rb` by hand with the new `version` and the four `sha256` values from
`checksums.txt`.

## Docs

`docs-site/` builds with `cd docs-site && bundle exec jekyll build`; `node tools/check-links.mjs` then
checks the built site's internal links. Docs describe the current
implementation only: no status notes, roadmap, or changelog content. Record changes in
`CHANGELOG.md`.
