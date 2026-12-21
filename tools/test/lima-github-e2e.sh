#!/usr/bin/env bash
# Live Lima e2e of the github tool across agents (T2043, T2057, T2068): one
# Lever instance on a Lima VM, one `github` tool shared by agents spawned from
# two templates, and a stub GitHub on the host. The tool is built with the
# e2estub tag (cmd/lever-tool-github/bases_e2e.go), which lets
# -e2e-github-api and -e2e-github-web point it at the stub
# (tools/test/fakegithub: the App token endpoint and git's smart HTTP). The
# release binary has no such switch.
#
# Covers: two agents of one template each push a bundle they built in their
# own /workspace/.lever-files/github/, and fetch into it; one cannot push or
# read a bundle that exists only in the other's workspace; nothing lands at the
# tree's root; the template's grant `values:` limit each template to its own
# repository, refused at the mint (a call for the other template's repository,
# or one that names none).
#
# Needs: Lima >= 2.0, Go, git >= 2.46 (with git-http-backend), openssl,
# python3, and IMAGE_TAR or IMAGE_CACHE (as for lima-shared-e2e.sh; builds the
# image in the VM when neither fits).
#
# Env: IMAGE_TAR | IMAGE_CACHE, IMAGE, LEVER, GH_MEMORY (the VM, default
# 4GiB), KEEP=1.
set -uo pipefail

REPO_ROOT="${E2E_REPO_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
NAME=githube2e
VM="lever-$NAME"
LEVER="${LEVER:-$HOME/.local/bin/lever}"
IMAGE="${IMAGE:-lever.local/lever-claude}"
AGENT_NAME="${IMAGE#lever.local/}"

ts() { date -u +%H:%M:%SZ; }
fail=0
say() { printf '\n%s === %s ===\n' "$(ts)" "$*"; }
ok() { printf '%s   PASS: %s\n' "$(ts)" "$*"; }
bad() { printf '%s   FAIL: %s\n' "$(ts)" "$*"; fail=1; }
check() { local what=$1; shift; if "$@"; then ok "$what"; else bad "$what"; fi; }
checkx() { local what=$1; shift; if eval "$*"; then ok "$what"; else bad "$what"; fi; }
source <(sed -n '/^mask_secrets() {/,/^}/p' "$REPO_ROOT/tools/test/lima-e2e.sh")

command -v limactl >/dev/null 2>&1 || { echo "limactl not found"; exit 1; }
command -v openssl >/dev/null 2>&1 || { echo "openssl not found"; exit 1; }
[ -x "$LEVER" ] || { echo "$LEVER not found (make install)"; exit 1; }
WORK="$(mktemp -d /tmp/lgh.XXXXXX)"
INST="$WORK/i"
ST="$INST/.lever-state"
slate=0
cleanup() {
	rc=$?
	if [ "${KEEP:-0}" = 1 ]; then echo "KEEP=1: leaving $VM and $WORK"; return; fi
	pkill -f "(broker|remote) serve .*$WORK/" 2>/dev/null
	pkill -f "$WORK/bin/fakegithub" 2>/dev/null
	[ "$slate" = 1 ] && limactl delete --force "$VM" >/dev/null 2>&1
	rm -rf "$WORK"
	exit $rc
}
trap cleanup EXIT
export PATH="$(cd "$REPO_ROOT" && go env GOROOT)/bin:$PATH" LEVER_PROGRESS=plain

port_busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
USED=" "
pick() { local p; while :; do p=$((21000 + RANDOM % 8000)); port_busy $p || [[ "$USED" == *" $p "* ]] || break; done; USED="$USED$p "; echo $p; }
JP=$(pick); AP=$(pick); TP=$(pick); GP=$(pick)

case "$(uname -m)" in arm64|aarch64) ARCH=arm64 ;; *) ARCH=amd64 ;; esac
LEVER_VERSION="$(sed -n 's/^const Version = "\(.*\)"/\1/p' "$REPO_ROOT/internal/cli/root.go")"
JAIL_ABI="$(sed -n 's/^const JailABI = \([0-9]*\)$/\1/p' "$REPO_ROOT/internal/jailabi/jailabi.go")"

G() { limactl shell --workdir / "$VM" -- "$@"; }
PA() { G sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
X() { G sh -c "XDG_RUNTIME_DIR=/run/user/\$(id -u) podman $*"; }
waitfor() { local n=$1; shift; for _ in $(seq "$n"); do eval "$*" && return 0; sleep 2; done; return 1; }
up_now() { X ps --format '{{.Names}}' | grep -qx "lever--$1"; }
LA() { (cd "$INST" && timeout 900 "$LEVER" agent "$@" 2>&1); }
up() { (cd "$INST" && timeout 3600 "$LEVER" apply 2>&1 | tee "$WORK/up.log" | mask_secrets | tail -${1:-15}); }
await_agent() { for _ in $(seq 60); do X exec "lever--$1" lever-manager msg recipients >/dev/null 2>&1 && return 0; sleep 3; done; return 1; }

say "build (lever $LEVER_VERSION, jail ABI $JAIL_ABI, $ARCH)"
echo "lever: $("$LEVER" version 2>&1 | head -1)"
mkdir -p "$WORK/bin"
(cd "$REPO_ROOT" &&
	GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$WORK/bin/lever-agent" ./cmd/lever-agent &&
	go build -tags e2estub -o "$WORK/bin/lever-tool-github" ./cmd/lever-tool-github &&
	go build -o "$WORK/bin/fakegithub" ./tools/test/fakegithub) || { echo "build failed"; exit 1; }
export LEVER_AGENT_BIN="$WORK/bin/lever-agent"

image_key() {
	{
		echo "lever-agent-base $LEVER_VERSION $JAIL_ABI $ARCH $IMAGE"
		cat "$REPO_ROOT/internal/jailabi/fingerprint.txt" "$REPO_ROOT/image/lever-agent/Dockerfile" "$REPO_ROOT/image/lever-claude/Dockerfile"
	} | python3 -c 'import hashlib,sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())'
}
if [ -z "${IMAGE_TAR:-}" ] && [ -n "${IMAGE_CACHE:-}" ]; then
	if [ -f "$IMAGE_CACHE" ] && [ "$(cat "$IMAGE_CACHE.key" 2>/dev/null)" = "$(image_key)" ]; then
		echo "reusing the agent image archive $IMAGE_CACHE"
		IMAGE_TAR=$IMAGE_CACHE
	fi
fi
[ -n "${IMAGE_TAR:-}" ] || { echo "no image archive for this tree: run make test-lima-shared-e2e with IMAGE_CACHE first (it builds and caches one)"; exit 1; }

say "the stub GitHub (acme/alpha, acme/beta) and the App key"
GH="$WORK/gh"; mkdir -p "$GH/root" "$WORK/ghstate"; chmod 700 "$WORK/ghstate"
"$WORK/bin/fakegithub" -listen "127.0.0.1:$GP" -root "$GH/root" -repos acme/alpha,acme/beta -log "$GH/log.jsonl" > "$GH/serve.log" 2>&1 &
for _ in $(seq 40); do port_busy "$GP" && break; sleep 0.5; done
checkx "the stub listens" 'port_busy "$GP"'
openssl genrsa -out "$WORK/app.pem" 2048 2>/dev/null && chmod 600 "$WORK/app.pem"
checkx "an App key (0600, outside the tree)" '[ "$(stat -c %a "$WORK/app.pem")" = 600 ]'
refs() { git --git-dir "$GH/root/acme/$1.git" for-each-ref --format='%(refname:short)' refs/heads 2>/dev/null | tr '\n' ' '; }
mints() { grep -c "\"kind\":\"mint\",\"repo\":\"$1\"" "$GH/log.jsonl" 2>/dev/null || true; }

mkdir -p "$INST/workspace" "$INST/pins"
touch "$INST/workspace/.gitkeep"
echo "Manager for the github e2e. Do nothing unless asked." > "$INST/manager.md"
printf 'sk-ant-FAKE-github-%s' "$$" > "$INST/console-api-key"; chmod 600 "$INST/console-api-key"
ln -f "$IMAGE_TAR" "$INST/img.tar" 2>/dev/null || cp "$IMAGE_TAR" "$INST/img.tar"
cat > "$INST/lever.yaml" <<EOF
name: $NAME
backend: lima
cpus: 2
memory: ${GH_MEMORY:-4GiB}
egress: open
tree: workspace
manager:
  image: $IMAGE
  image_tar: img.tar
  prompt_file: manager.md
  allow_ports: []
  resources: {memory: 512MiB}
templates:
  - name: dev
    prefix: d
    dir_root: dev
    resources: {memory: 512MiB}
    max_instances: 3
    max_running: 2
    spawners: [operator]
    obtain:
      - {tool: github, op: push, values: {repo: [acme/alpha]}}
      - {tool: github, op: fetch, values: {repo: [acme/alpha]}}
      - {tool: github, op: pr_open, values: {repo: [acme/alpha]}}
      - {tool: github, op: pr_edit, values: {repo: [acme/alpha]}}
  - name: other
    prefix: o
    dir_root: other
    resources: {memory: 512MiB}
    max_instances: 2
    max_running: 1
    spawners: [operator]
    obtain:
      - {tool: github, op: push, values: {repo: [acme/beta]}}
      - {tool: github, op: fetch, values: {repo: [acme/beta]}}
broker:
  jail_port: $JP
  admin_port: $AP
  llm_auth: api-key
  api_key_file: console-api-key
  tools:
    - name: github
      command: [$WORK/bin/lever-tool-github, -tree, $INST/workspace, -state, $WORK/ghstate,
                -app-id, "1", -installation-id, "2", -app-key, $WORK/app.pem,
                -repos, "acme/alpha,acme/beta", -ops, "push,fetch,pr_open,pr_edit", -app-slug, e2e-app,
                -e2e-github-api, "http://127.0.0.1:$GP", -e2e-github-web, "http://127.0.0.1:$GP"]
      backend: 127.0.0.1:$TP
      operations:
        - {name: push, params: [repo, branch, bundle]}
        - {name: fetch, params: [repo, branch, bundle]}
        - {name: pr_open, params: [repo, branch, title, body]}
        - {name: pr_edit, params: [repo, number, title, body]}
      allowed_values:
        repo: [acme/alpha, acme/beta]
EOF

say "lever up"
slate=1
limactl delete --force "$VM" >/dev/null 2>&1
(cd "$INST" && "$LEVER" init >/dev/null 2>&1)
up 12
checkx "the manager runs" 'up_now "$NAME"'
checkx "the github tool runs (its log)" 'waitfor 20 "[ -n \"\$(ls $ST/tool-logs 2>/dev/null)\" ]"'

say "three agents: two of one template, one of the other"
echo "Wait." > "$WORK/brief.md"
spawn() {
	LA spawn "$1" --task-file "$WORK/brief.md" --json | python3 -c 'import json,sys
try:
    print(json.load(sys.stdin).get("name", ""))
except ValueError:
    print("")'
}
D1=$(spawn dev); D2=$(spawn dev); O1=$(spawn other)
echo "      | dev: $D1 $D2; other: $O1"
checkx "three agents spawned" '[ -n "$D1" ] && [ -n "$D2" ] && [ -n "$O1" ]'
for a in "$D1" "$D2" "$O1"; do await_agent "$a" || bad "agent $a has no identity"; done
WSD="$INST/workspace/dev"; WSO="$INST/workspace/other"

# ghcall.py <op> <json arguments>: as the agent, request a capability for
# github/<op> carrying the arguments' repo (the grant's values: limit the repo
# a token may carry), then call the tool through the agent's local gateway.
cat > "$WORK/ghcall.py" <<'PY'
import json, subprocess, sys, urllib.request
op, args = sys.argv[1], json.loads(sys.argv[2])
ask = {"tool": "github", "op": op}
if "repo" in args and not args.pop("_omit_repo_in_request", False):
    ask["repo"] = args["repo"]
req = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "request", "arguments": ask}}
p = subprocess.run(["lever-agent", "serve-capability"], input=json.dumps(req) + "\n", capture_output=True, text=True, timeout=90)
tok = None
for line in p.stdout.splitlines():
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if m.get("id") != 1:
        continue
    r = m.get("result") or {}
    t = "".join(c.get("text", "") for c in r.get("content", []))
    if "error" in m or r.get("isError"):
        print("MINT REFUSED: " + (t or json.dumps(m.get("error"))))
        sys.exit(0)
    tok = t.strip()
if not tok:
    print("MINT FAILED: " + p.stderr[-300:])
    sys.exit(0)
args["_capability"] = tok
body = json.dumps({"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": op, "arguments": args}}).encode()
rq = urllib.request.Request("http://127.0.0.1:8462/mcp/github/", data=body, headers={"Content-Type": "application/json"})
try:
    out = urllib.request.urlopen(rq, timeout=120).read().decode()
except Exception as e:
    out = "CALL FAILED: " + str(e)
try:
    d = json.loads(out)
    r = d.get("result") or {}
    t = "".join(c.get("text", "") for c in r.get("content", []))
    failed = bool(r.get("isError"))
    try:
        failed = failed or json.loads(t).get("ok") is False
    except (ValueError, AttributeError):
        pass
    out = ("TOOL ERROR: " if failed else "OK: ") + (t or json.dumps(d.get("error")))
except ValueError:
    pass
print(out)
PY
# gh <agent> <op> <json>: ghcall as the agent, one line of output.
gh() {
	local a=$1; shift
	limactl copy "$WORK/ghcall.py" "$VM:/tmp/ghcall.py" >/dev/null
	PA exec "lever--$a" test -f /tmp/ghcall.py 2>/dev/null || X cp /tmp/ghcall.py "lever--$a:/tmp/ghcall.py"
	PA exec --user lever -e HOME=/home/lever "lever--$a" python3 /tmp/ghcall.py "$@" 2>&1 | tail -1
}
# mkbundle <agent> <branch> <file>: a repository in the agent's /workspace
# with one commit on <branch>, and a full bundle of it in its bundle folder.
mkbundle() {
	PA exec --user lever -w /workspace "lever--$1" sh -c '
		rm -rf /workspace/repo && mkdir -p /workspace/repo /workspace/.lever-files/github && cd /workspace/repo &&
		git init -q -b "$1" . && git config user.email e2e@example.invalid && git config user.name e2e &&
		echo "$1" > f && git add f && git commit -qm "work of $1" &&
		git bundle create "/workspace/.lever-files/github/$2" "$1" >/dev/null 2>&1 && ls /workspace/.lever-files/github/"$2"' _ "$2" "$3" 2>&1 | tail -1
}

say "each agent pushes the bundle it built in its own workspace"
r=$(mkbundle "$D1" "agent/$D1" "$D1.bundle"); echo "      | $r"
checkx "$D1 built its bundle" '[ -f "$WSD/$D1/.lever-files/github/$D1.bundle" ]'
r=$(mkbundle "$D2" "agent/$D2" "$D2.bundle")
checkx "$D2 built its bundle, in its own workspace" '[ -f "$WSD/$D2/.lever-files/github/$D2.bundle" ] && [ ! -e "$WSD/$D1/.lever-files/github/$D2.bundle" ]'
r=$(gh "$D1" push "{\"repo\":\"acme/alpha\",\"branch\":\"agent/$D1\",\"bundle\":\"$D1.bundle\"}"); echo "      | ${r:0:300}"
checkx "$D1's push is accepted" '[[ "$r" == OK:* ]]'
checkx "and its branch is on the stub's alpha ($(refs alpha))" '[[ " $(refs alpha)" == *" agent/$D1 "* ]]'
r=$(gh "$D2" push "{\"repo\":\"acme/alpha\",\"branch\":\"agent/$D2\",\"bundle\":\"$D2.bundle\"}"); echo "      | ${r:0:300}"
checkx "$D2's push is accepted, and its branch is there" '[[ "$r" == OK:* && " $(refs alpha)" == *" agent/$D2 "* ]]'

say "an agent cannot use a bundle that exists only in another agent's workspace"
r=$(gh "$D2" push "{\"repo\":\"acme/alpha\",\"branch\":\"agent/stolen\",\"bundle\":\"$D1.bundle\"}"); echo "      | ${r:0:300}"
checkx "$D2 naming $D1's bundle is refused" '[[ "$r" == "TOOL ERROR:"* || "$r" == *REFUSED* || "$r" == *FAILED* ]]'
checkx "nothing was pushed under that branch" '[[ " $(refs alpha)" != *" agent/stolen "* ]]'
r=$(gh "$D1" fetch "{\"repo\":\"acme/alpha\",\"branch\":\"main\",\"bundle\":\"$D1-main.bundle\"}"); echo "      | ${r:0:300}"
checkx "$D1's fetch is accepted" '[[ "$r" == OK:* ]]'
checkx "its bundle is in $D1's own workspace, and a real bundle" '[ -f "$WSD/$D1/.lever-files/github/$D1-main.bundle" ] && git bundle verify "$WSD/$D1/.lever-files/github/$D1-main.bundle" >/dev/null 2>&1'
checkx "not in $D2's" '[ ! -e "$WSD/$D2/.lever-files/github/$D1-main.bundle" ]'
checkx "and nothing at the tree's root" '[ ! -e "$INST/workspace/.lever-files" ] && [ ! -e "$INST/workspace/.lever-files/github" ]'
r=$(gh "$D2" fetch "{\"repo\":\"acme/alpha\",\"branch\":\"main\",\"bundle\":\"$D2-main.bundle\"}")
checkx "$D2 fetches into its own, and the two differ in place" '[[ "$r" == OK:* ]] && [ -f "$WSD/$D2/.lever-files/github/$D2-main.bundle" ] && [ ! -e "$WSD/$D1/.lever-files/github/$D2-main.bundle" ]'

say "a PR's title and body can be changed afterwards (pr_edit)"
r=$(gh "$D1" pr_open "{\"repo\":\"acme/alpha\",\"branch\":\"agent/$D1\",\"title\":\"first wording\",\"body\":\"a first description\"}"); echo "      | ${r:0:300}"
checkx "$D1 opens a PR for its pushed branch" '[[ "$r" == OK:* && "$r" == *"\"number\":1"* ]]'
r=$(gh "$D1" pr_edit "{\"repo\":\"acme/alpha\",\"number\":\"1\",\"title\":\"better wording\",\"body\":\"a description for strangers\"}"); echo "      | ${r:0:300}"
checkx "pr_edit changes the title and the body" '[[ "$r" == OK:* && "$r" == *"title"* && "$r" == *"body"* ]]'
checkx "the stub saw one edit of exactly those two fields, and refused nothing (the refused edits never reached it)" 'grep -Eq "\"detail\":\"#1 (title,body|body,title)\",\"kind\":\"pr_edit\"" "$GH/log.jsonl" && ! grep -q "\"kind\":\"refused\"" "$GH/log.jsonl"'
r=$(gh "$D1" pr_edit "{\"repo\":\"acme/alpha\",\"number\":\"1\",\"body\":\"this would close #3: fixes #3\"}"); echo "      | ${r:0:300}"
# The tool's own checks refuse before the call reaches GitHub, and the answer
# to the agent is the gateway's plain "forbidden".
checkx "an edit with an issue-closing keyword is refused" '[[ "$r" == *forbidden* || "$r" == "TOOL ERROR:"* ]]'
r=$(gh "$D1" pr_edit "{\"repo\":\"acme/alpha\",\"number\":\"1\"}"); echo "      | ${r:0:300}"
checkx "an edit that changes nothing is refused" '[[ "$r" == *forbidden* || "$r" == "TOOL ERROR:"* ]]'

say "the template's values limit its agents to its own repository"
BM0=$(mints beta)
r=$(gh "$D1" push "{\"repo\":\"acme/beta\",\"branch\":\"agent/$D1\",\"bundle\":\"$D1.bundle\"}"); echo "      | ${r:0:300}"
checkx "a dev agent's token for beta is refused at the mint" '[[ "$r" == "MINT REFUSED:"* && "$r" == *"does not allow repo"* ]]'
r=$(gh "$D1" fetch "{\"repo\":\"acme/beta\",\"branch\":\"main\",\"bundle\":\"x.bundle\"}"); echo "      | ${r:0:300}"
checkx "so is a fetch of beta" '[[ "$r" == "MINT REFUSED:"* ]]'
r=$(gh "$D1" push "{\"repo\":\"acme/alpha\",\"_omit_repo_in_request\":true,\"branch\":\"agent/$D1\",\"bundle\":\"$D1.bundle\"}"); echo "      | ${r:0:300}"
checkx "a token that names no repository is refused" '[[ "$r" == "MINT REFUSED:"* && "$r" == *"must carry repo"* ]]'
checkx "the stub minted nothing for beta meanwhile" '[ "$(mints beta)" = "$BM0" ] && [ "$BM0" = 0 ]'
r=$(mkbundle "$O1" "agent/$O1" "$O1.bundle")
r=$(gh "$O1" push "{\"repo\":\"acme/beta\",\"branch\":\"agent/$O1\",\"bundle\":\"$O1.bundle\"}"); echo "      | ${r:0:300}"
checkx "the other template's agent pushes to beta ($(refs beta))" '[[ "$r" == OK:* && " $(refs beta)" == *" agent/$O1 "* ]]'
r=$(gh "$O1" push "{\"repo\":\"acme/alpha\",\"branch\":\"agent/$O1\",\"bundle\":\"$O1.bundle\"}"); echo "      | ${r:0:300}"
checkx "and is refused for alpha" '[[ "$r" == "MINT REFUSED:"* ]]'
checkx "alpha holds the two dev branches and main only ($(refs alpha))" '[ "$(refs alpha)" = "agent/$D1 agent/$D2 main " ] || [ "$(refs alpha | tr " " "\n" | sort | tr "\n" " ")" = "$(printf "%s\n" "agent/$D1" "agent/$D2" main | sort | tr "\n" " ")" ]'
checkx "the stub saw no token used on a repository it was not minted for" '! grep -q "\"kind\":\"refused\"" "$GH/log.jsonl"'
checkx "nothing at the tree's root, still" '[ ! -e "$INST/workspace/.lever-files" ]'

echo
if [ "$fail" = 0 ]; then echo "$(ts) ALL PASSED"; else echo "$(ts) SOME FAILED"; fi
exit $fail
