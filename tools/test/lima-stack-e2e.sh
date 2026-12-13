#!/usr/bin/env bash
# Live Lima e2e of the whole stack on the pinned scion: a real `lever up`
# with the agent image (lever-admin links the runtime broker and pins the
# experiments off), a manager and three workers on Lever's own podman runtime
# (lever-agent init as PID 1, delivery into its pane, its lifecycle, its
# status reports, a crash), messages both ways, rooms (who may message
# whom), web chat on lever's message store, remote access
# for an operator and a contact, the experiment and broker fence, a contact
# removed while an agent loops the controller rename, agents spawned from a
# template and destroyed (operator and manager), an agent's image
# registry, runtime and gcloud settings writes (a worker still starts on lever's
# image, and the next apply undoes them), `lever stop` and a resume, `lever
# up` applying a config change, a warm `lever up`, `lever up --wait` under a
# held lock, `lever up` over a stale hub pid file (a live decoy and a dead
# pid), `lever conversation new` on the running manager, a halted manager
# brought back with its conversation, and doctor. `make test-lima-e2e` covers the jail and the broker
# without scion; this covers what a scion pin bump can break.
#
# Needs: Lima >= 2.0, Go, perl, python3. The agent image comes from IMAGE_TAR (a
# docker archive holding $IMAGE:<arch>) or, without it, is built inside the
# guest from the scion module at SCION_VERSION (the guest then needs to reach
# Debian, npm and Docker Hub). `go mod download` of that version must work on
# the host.
#
# Env: SCION_VERSION (default: the release pin), IMAGE_TAR, IMAGE (default
# lever.local/lever-claude-slim), SAVE_IMAGE_TAR (copy the archive lever loaded
# there, e.g. for the hub auth e2e), IMAGE_CACHE (an
# archive path: reuse the archive an earlier run saved there when the key file
# beside it matches this tree's in-jail fingerprint, pins, arch and image, else
# build the image and save it there), LEVER (default ~/.local/bin/lever),
# STACK_NAME (default stacke2e; must end in e2e), STACK_MEMORY (the VM's memory,
# default 6GiB), KEEP=1 (leave the VM for
# inspection), LEGACY_LEVER (the last lever binary that ran workers on scion:
# runs the legacy migration section in a second instance, after the first is
# torn down; unset, that section is one SKIP line).
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
# Not NAME: an operator's shell may hold a NAME for a real instance, whose VM
# this run would delete.
NAME="${STACK_NAME:-stacke2e}"
case $NAME in
*e2e) ;;
*) echo "STACK_NAME=$NAME: the name must end in e2e (this run deletes the VM lever-<name>)"; exit 2 ;;
esac
VM="lever-${NAME}"
LEVER="${LEVER:-$HOME/.local/bin/lever}"
IMAGE="${IMAGE:-lever.local/lever-claude-slim}"
# AGENT_IMAGE is the name agents run $IMAGE under (internal/imageref.Agent).
AGENT_NAME="${IMAGE#lever.local/}"
SCION_VERSION="${SCION_VERSION:-$(sed -n 's/^const ReleasePin = "\(.*\)"/\1/p' "$REPO_ROOT/internal/provision/scionbin/release.go")}"
SCION_MODULE=github.com/GoogleCloudPlatform/scion
OPERATOR=operator@example.com
CONTACT=contact1@example.com

ts() { date -u +%H:%M:%SZ; }
fail=0
phase_name=""; phase_start=$SECONDS; phase_times=""
end_phase() {
	[ -n "$phase_name" ] || return 0
	d=$((SECONDS - phase_start))
	phase_times="$phase_times$(printf '  %5ds  %s' "$d" "$phase_name")
"
}
say() { end_phase; phase_name="$*"; phase_start=$SECONDS; printf '\n%s === %s ===\n' "$(ts)" "$*"; }
ok() { printf '%s   PASS: %s\n' "$(ts)" "$*"; }
bad() { printf '%s   FAIL: %s\n' "$(ts)" "$*"; fail=1; }
check() { local what=$1; shift; if "$@"; then ok "$what"; else bad "$what"; fi; }
# checkx evaluates a condition in this shell, so it sees the script's
# variables and functions.
checkx() { local what=$1; shift; if eval "$*"; then ok "$what"; else bad "$what"; fi; }
source <(sed -n '/^mask_secrets() {/,/^}/p' "$REPO_ROOT/tools/test/lima-e2e.sh")

command -v limactl >/dev/null 2>&1 || { echo "limactl not found"; exit 1; }
[ -x "$LEVER" ] || { echo "$LEVER not found (make install)"; exit 1; }
# A short work dir: the broker's operator socket lives under the state dir,
# and a UNIX socket path is limited to about 100 bytes.
WORK="$(mktemp -d /tmp/ls.XXXXXX)"
INST="$WORK/i"
# Set by the clean slate: until then the VM by this name is not this run's.
slate=0
cleanup() {
	rc=$?
	if [ "${KEEP:-0}" = 1 ]; then echo "KEEP=1: leaving $VM and $WORK"; return; fi
	# By the run's path, not the binary's name: LEVER may name a binary not
	# called lever, and a daemon left behind keeps any lock this run holds.
	# $WORK/, not $INST/: the legacy instance's broker is under $WORK/lg.
	pkill -f "(broker|remote) serve .*$WORK/" 2>/dev/null
	pkill -f "$WORK/bin/fakeupstream" 2>/dev/null
	[ "$slate" = 1 ] && limactl delete --force "$VM" >/dev/null 2>&1
	[ -n "${LG_VM:-}" ] && limactl delete --force "$LG_VM" >/dev/null 2>&1
	rm -rf "$WORK"
	exit $rc
}
trap cleanup EXIT
# The real Go toolchain first: lever runs `go` from the instance dir, where an
# asdf-style shim finds no .tool-versions.
export PATH="$(cd "$REPO_ROOT" && go env GOROOT)/bin:$PATH" LEVER_PROGRESS=plain

port_busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
pick() { local p=$((21000 + RANDOM % 8000)); while port_busy $p; do p=$((p + 1)); done; echo $p; }
JP=$(pick); AP=$(pick); RP=$(pick)
while [ "$AP" = "$JP" ]; do AP=$(pick); done
while [ "$RP" = "$JP" ] || [ "$RP" = "$AP" ]; do RP=$(pick); done

case "$(uname -m)" in arm64|aarch64) ARCH=arm64 ;; *) ARCH=amd64 ;; esac
AGENT_IMAGE="lever.local/$AGENT_NAME:$ARCH"
LEVER_VERSION="$(sed -n 's/^const Version = "\(.*\)"/\1/p' "$REPO_ROOT/internal/cli/root.go")"
JAIL_ABI="$(sed -n 's/^const JailABI = \([0-9]*\)$/\1/p' "$REPO_ROOT/internal/jailabi/jailabi.go")"

say "build (scion $SCION_VERSION, lever $LEVER_VERSION, jail ABI $JAIL_ABI, $ARCH)"
echo "lever: $("$LEVER" version 2>&1 | head -1)"
mkdir -p "$WORK/bin"
(cd "$REPO_ROOT" && GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$WORK/bin/lever-agent" ./cmd/lever-agent) || exit 1
export LEVER_AGENT_BIN="$WORK/bin/lever-agent"

mkdir -p "$INST/workspace" "$INST/workers/worker" "$INST/workers/worker2" "$INST/workers/worker3"
touch "$INST/workspace/.gitkeep" "$INST/workers/worker/.gitkeep" "$INST/workers/worker2/.gitkeep" "$INST/workers/worker3/.gitkeep"
echo "Manager for the stack e2e. Do nothing unless asked." > "$INST/manager.md"
printf 'sk-ant-FAKE-stack-%s' "$$" > "$INST/console-api-key"; chmod 600 "$INST/console-api-key"
# write_config <image_tar line> [extra allowed_users lines]: lever loads the
# image from a docker archive, since the host may have no docker.
# Rooms: worker and worker2 share the room pair, which every session agent
# joins; worker3 is in no configured room. PAIR=0 writes the config without
# the room, and BROKER_EXTRA adds lines under broker: (the rooms checks use
# both). worker2 and worker3 only need to exist and run, so their memory is
# capped small. There is no landing: and no worker_to_worker: both keys are
# removed and fail the load.
PAIR=1
BROKER_EXTRA=""
write_config() {
local rooms_block="" session_rooms=""
if [ "$PAIR" = 1 ]; then
	rooms_block=$'rooms:\n  - name: pair\n    members: [worker, worker2]'
	session_rooms='    rooms: [pair]'
fi
cat > "$INST/lever.yaml" <<EOF
name: $NAME
scion:
  version: $SCION_VERSION
backend: lima
cpus: 4
memory: ${STACK_MEMORY:-6GiB}
egress: ${EGRESS:-open}
tree: workspace
manager:
  image: $IMAGE
$1
  prompt_file: manager.md
  allow_ports: []
workers:
  - name: worker
    dir: workers/worker
    obtain: []
  - name: worker2
    dir: workers/worker2
    obtain: []
    resources: {memory: 1GiB}
  - name: worker3
    dir: workers/worker3
    obtain: []
    resources: {memory: 1GiB}
$rooms_block
templates:
  - name: session
    prefix: s
    dir_root: sessions
    resources: {memory: 1GiB}
    max_instances: 3
    max_running: 1
    spawners: [operator, manager]
$session_rooms
  - name: sealed
    prefix: z
    dir_root: sealed
    resources: {memory: 1GiB}
    max_instances: 1
    max_running: 1
    spawners: [operator, manager]
    messaging: none
    max_runtime: 5m
    on_deadline: destroy
broker:
  jail_port: $JP
  admin_port: $AP
  llm_auth: api-key
  api_key_file: console-api-key
$BROKER_EXTRA
remote:
  enabled: true
  base_url: "https://stack.example.invalid"
  port: $RP
  allowed_users:
    - $OPERATOR
    - { login: $CONTACT, tier: contact, agents: [$NAME] }
${2:-}
EOF
}
# image_key: what the in-guest build depends on. The in-jail sources enter
# through fingerprint.txt, so a change the fingerprint test has not recorded
# yet reuses a stale archive.
image_key() {
	{
		echo "$SCION_VERSION $LEVER_VERSION $JAIL_ABI $ARCH $IMAGE"
		cat "$REPO_ROOT/internal/jailabi/fingerprint.txt" "$REPO_ROOT/image/scion-slim/Dockerfile"
	} | python3 -c 'import hashlib,sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())'
}
if [ -z "${IMAGE_TAR:-}" ] && [ -n "${IMAGE_CACHE:-}" ]; then
	if [ -f "$IMAGE_CACHE" ] && [ "$(cat "$IMAGE_CACHE.key" 2>/dev/null)" = "$(image_key)" ]; then
		echo "reusing the agent image archive $IMAGE_CACHE"
		IMAGE_TAR=$IMAGE_CACHE
	else
		echo "no reusable archive at $IMAGE_CACHE: building the agent image"
	fi
fi
IMAGE_LINE=""
if [ -n "${IMAGE_TAR:-}" ]; then
	ln -f "$IMAGE_TAR" "$INST/img.tar" 2>/dev/null || cp "$IMAGE_TAR" "$INST/img.tar"
	IMAGE_LINE="  image_tar: img.tar"
	write_config "$IMAGE_LINE"
else
	write_config ""
fi

G() { limactl shell --workdir / "$VM" -- "$@"; }
X() { G sh -c "XDG_RUNTIME_DIR=/run/user/\$(id -u) podman $*"; }
running() { X ps --format '{{.Names}}' | grep -qx "lever--$NAME"; }
# WP <args...>: podman in the guest, each argument passed as is.
WP() { G sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
# WK <args...>: a command in the worker's container, as the agent user.
WK() { WP exec --user scion lever--worker "$@"; }
# waitfor <tries> <condition>: the condition, tried every 2 s.
waitfor() { local n=$1; shift; for _ in $(seq "$n"); do eval "$*" && return 0; sleep 2; done; return 1; }
# hubproxyenv: the running hub carries lever's proxy-mode env (matched in the
# guest; nothing else of its environment leaves the jail).
hubproxyenv() { G sh -c 'pid=$(tr -cd 0-9 < ~/.scion/server.pid); tr "\000" "\n" < /proc/$pid/environ | grep -qx SCION_SERVER_AUTH_MODE=proxy'; }
hubregenv() { G sh -c 'pid=$(tr -cd 0-9 < ~/.scion/server.pid); tr "\000" "\n" < /proc/$pid/environ | grep -qx SCION_IMAGE_REGISTRY=lever.local'; }
# hubbody <path>: a hub GET's body with the controller PAT (over stdin).
hubbody() { G sh -c 'read -r t; curl -sS -m 20 -H "Authorization: Bearer $t" "http://127.0.0.1:8080$1"' _ "$1" < "$INST/.lever-state/controller.pat"; }
mgr() { X exec "lever--$NAME" lever-manager "$@" 2>&1; }
# hub <method> <path> [body]: an HTTP status from the jail hub with the
# controller PAT, which goes over stdin, never argv.
hub() {
	local m=$1 p=$2 body=${3:-}
	G sh -c 'read -r t; curl -sS -m 20 -o /dev/null -w "%{http_code}" -X "$1" -H "Authorization: Bearer $t" -H "Content-Type: application/json" ${3:+--data "$3"} "http://127.0.0.1:8080$2"' _ "$m" "$p" "$body" < "$INST/.lever-state/controller.pat"
}
# proxy <login> <curl args...>: a request through the host proxy as that login.
proxy() {
	local login=$1; shift
	curl -sS -m 30 -H "Host: 127.0.0.1:$RP" -H "Tailscale-User-Login: $login" "$@"
}
pcode() { local login=$1; shift; proxy "$login" -o /dev/null -w '%{http_code}' "$@"; }
# refused <login> <curl args...>: a 403 from the proxy's own route fence, not
# from an earlier check or the hub.
refused() {
	local login=$1 out; shift
	out=$(proxy "$login" -w '\n%{http_code}' "$@")
	[ "${out##*$'\n'}" = 403 ] && [[ "$out" == *"does not forward this route"* ]]
}
mintrefused() {
	local login=$1 out; shift
	out=$(proxy "$login" -w '\n%{http_code}' "$@")
	[ "${out##*$'\n'}" = 403 ] && [[ "$out" == *"does not hand out hub credentials"* ]]
}
doctor_out=""
doctor_run() { doctor_out=$(cd "$INST" && timeout 900 "$LEVER" doctor 2>&1); }
doctor_row() { printf '%s\n' "$doctor_out" | grep -E "^(✓|✗|!|-) $1" | head -1; }
row_ok() { local r; r=$(doctor_row "$1"); echo "      | ${r:-(no row)}" | cut -c1-300; [[ "$r" == ✓* ]]; }
# The manager runs on a fake API key, so its first turn ends on an auth error,
# which scion reports as activity harness_error and doctor fails on. That one
# failure is expected here; any other manager failure is not.
fake_key_row() { [[ "$1" == "✗ manager agent "* && "$1" == *"activity harness_error"* ]]; }
manager_ok() { local r; r=$(doctor_row "manager agent"); echo "      | ${r:-(no row)}" | cut -c1-300; [[ "$r" == ✓* ]] || fake_key_row "$r"; }
no_failed_row() { local l; while IFS= read -r l; do [[ "$l" == "✗ "* ]] && ! fake_key_row "$l" && return 1; done <<<"$doctor_out"; return 0; }
# up runs `lever apply`: `lever up` ends by attaching, which needs a terminal.
up() { (cd "$INST" && timeout 3600 "$LEVER" apply 2>&1 | tee "$WORK/up.log" | mask_secrets | tail -${1:-25}); }

# Rooms and web chat helpers. The manager runs on a fake API key, so no model
# reads a pane: these call the broker, through the proxy or from inside an
# agent's container, and check the record.
ORIGIN="https://stack.example.invalid"
BLOG="$INST/.lever-state/broker.log"
# PA <args...>: podman in the guest, each argument passed as is.
PA() { G sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
# jf <python expression over d>: a value from the JSON on stdin ("" when it
# does not parse).
jf() {
	python3 -c 'import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    d = {}
try:
    print(eval(sys.argv[1]))
except Exception:
    print("")' "$1"
}
# cpost <login> <agent> <key> <text> [max seconds]: a web chat post through
# the proxy, as the page sends it. Prints "<status> <id>"; the body is left
# in $WORK/cpost.out.
cpost() {
	local login=$1 agent=$2 key=$3 text=$4 max=${5:-30} out
	python3 -c 'import json, sys; print(json.dumps({"text": sys.argv[1], "key": sys.argv[2]}))' "$text" "$key" > "$WORK/cpost.json"
	out=$(proxy "$login" -m "$max" -X POST -H "Origin: $ORIGIN" -H 'Content-Type: application/json' --data @"$WORK/cpost.json" \
		-w '\n%{http_code}' "http://127.0.0.1:$RP/lever/api/conversations/$agent/messages" 2>/dev/null)
	printf '%s' "${out%$'\n'*}" > "$WORK/cpost.out"
	echo "${out##*$'\n'} $(jf 'd.get("id", "")' < "$WORK/cpost.out")"
}
# chist <login> <agent>: the login's own chat with the agent, newest last.
chist() { proxy "$1" "http://127.0.0.1:$RP/lever/api/conversations/$2/messages?limit=200" 2>/dev/null; }
# hids: the message ids of a history (or operator view) on stdin, one a line.
hids() { jf '"\n".join(m["id"] for m in d.get("messages", []))'; }
# cread <login> <agent> <id>: the status of a read mark.
cread() {
	pcode "$1" -X POST -H "Origin: $ORIGIN" -H 'Content-Type: application/json' --data "{\"id\":\"$3\"}" \
		"http://127.0.0.1:$RP/lever/api/conversations/$2/read"
}
# opview <login> <contact> <agent>: the operator view of a contact's chat.
opview() { proxy "$1" "http://127.0.0.1:$RP/lever/api/contacts/$2/agents/$3/messages" 2>/dev/null; }
# aget <login> <agent>: "<canMessage> <unread>" for the agent in the login's
# agent list, or "absent".
aget() {
	proxy "$1" "http://127.0.0.1:$RP/lever/api/agents" 2>/dev/null | python3 -c 'import json, sys
try:
    a = [x for x in json.load(sys.stdin).get("agents", []) if x.get("name") == sys.argv[1]]
except ValueError:
    a = None
print("error" if a is None else "absent" if not a else "%s %s" % (bool(a[0].get("canMessage")), a[0].get("unread")))' "$2"
}
# amsg <login>: the agents the login may message, one a line.
amsg() { proxy "$1" "http://127.0.0.1:$RP/lever/api/agents" 2>/dev/null | jf '"\n".join(x["name"] for x in d.get("agents", []) if x.get("canMessage"))'; }
# capcall <agent> <tool> <json arguments>: one tools/call to the agent's own
# capability server, the stdio server Claude Code runs (lever-agent
# serve-capability), as the agent's user. Never claude. Prints the tool's
# answer (the broker's JSON).
cat > "$WORK/capcall.py" <<'PY'
import json, subprocess, sys
req = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": sys.argv[1], "arguments": json.loads(sys.argv[2])}}
p = subprocess.run(["lever-agent", "serve-capability"], input=json.dumps(req) + "\n", capture_output=True, text=True, timeout=90)
for line in p.stdout.splitlines():
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if m.get("id") != 1:
        continue
    if "error" in m:
        print(json.dumps({"rpc_error": m["error"]}))
    else:
        r = m.get("result") or {}
        t = "".join(c.get("text", "") for c in r.get("content", []))
        print(json.dumps({"tool_error": t}) if r.get("isError") else t)
    sys.exit(0)
print(json.dumps({"no_answer": p.stderr[-300:]}))
PY
capcall_in=" "
capcall() {
	local a=$1; shift
	if [[ "$capcall_in" != *" $a "* ]]; then
		limactl copy "$WORK/capcall.py" "$VM:/tmp/capcall.py" >/dev/null && X cp /tmp/capcall.py "lever--$a:/tmp/capcall.py" && capcall_in="$capcall_in$a "
	fi
	PA exec --user scion -e HOME=/home/scion "lever--$a" python3 /tmp/capcall.py "$@" 2>&1 | tail -1
}
# averify <agent> <ref>: message_verify as the agent. asend <agent> <login>
# <text>: chat_send as the agent.
averify() { capcall "$1" message_verify "$(python3 -c 'import json, sys; print(json.dumps({"ref": sys.argv[1]}))' "$2")"; }
asend() { capcall "$1" chat_send "$(python3 -c 'import json, sys; print(json.dumps({"to": sys.argv[1], "text": sys.argv[2]}))' "$2" "$3")"; }
# vis <answer> <result> [tier] [<text> | repeat | end:<marker>]: a
# message_verify answer has the result, and its message the tier and text (a
# repeat: no text).
vis() {
	python3 - "$@" <<'PY'
import json, sys
try:
    d = json.loads(sys.argv[1])
except ValueError:
    sys.exit(1)
want = sys.argv[2:]
if d.get("result") != want[0]:
    sys.exit(1)
if len(want) < 2:
    sys.exit(0)
m = (d.get("messages") or [{}])[0]
if m.get("tier") != want[1]:
    sys.exit(1)
if len(want) < 3:
    sys.exit(0)
w, t = want[2], m.get("text", "")
if w == "repeat":
    sys.exit(0 if m.get("repeat") and not t else 1)
if w.startswith("end:"):
    sys.exit(0 if t.rstrip().endswith(w[4:]) else 1)
sys.exit(0 if t == w else 1)
PY
}
# wmsg <agent> <to> <word>: lever-manager msg send inside the agent's
# container. X joins its words into one shell line: the text is one word.
wmsg() { X exec "lever--$1" lever-manager msg send --to "$2" "$3" 2>&1; }
# sent <output>: msg send went through the rooms check (sent, or queued for
# a recipient that is not running).
sent() { [[ "$1" == *"Sent to "* || "$1" == *"Queued for "* ]]; }
# await_agent <agent>: wait until lever-manager runs with an identity in the
# agent's container.
await_agent() { for _ in $(seq 60); do X exec "lever--$1" lever-manager msg recipients >/dev/null 2>&1 && return 0; sleep 3; done; return 1; }

say "clean slate"
slate=1
limactl delete --force "$VM" >/dev/null 2>&1 && echo "deleted stale $VM"
(cd "$INST" && "$LEVER" init >/dev/null 2>&1)

if [ -z "${IMAGE_TAR:-}" ]; then
	say "first lever up (stops at the image: none yet)"
	up 8
	limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$VM" || { bad "no VM after the first up"; exit 1; }

	say "build the slim agent image in the guest (scion $SCION_VERSION)"
	src=$( (cd / && go mod download -json "$SCION_MODULE@$SCION_VERSION") | sed -n 's/.*"Dir": "\(.*\)".*/\1/p')
	[ -n "$src" ] && [ -f "$src/go.mod" ] || { bad "go mod download $SCION_MODULE@$SCION_VERSION"; exit 1; }
	C="$WORK/ctx"; mkdir -p "$C/slim/bin" "$C/lever/bin" "$C/lever/scionhook"
	(cd "$src" && GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -trimpath -tags no_embed_web \
		-ldflags "-s -w -X $SCION_MODULE/cmd/sciontool/commands.Version=$SCION_VERSION -X $SCION_MODULE/cmd/sciontool/commands.Commit=$SCION_VERSION" \
		-o "$C/slim/bin/sciontool" ./cmd/sciontool &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -trimpath -tags no_embed_web \
			-ldflags "-s -w -X $SCION_MODULE/pkg/version.Version=$SCION_VERSION -X $SCION_MODULE/pkg/version.Commit=$SCION_VERSION" \
			-o "$C/slim/bin/scion" ./cmd/scion) || { bad "building sciontool and scion"; exit 1; }
	(cd "$REPO_ROOT" &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$C/lever/bin/lever-agent" ./cmd/lever-agent &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X main.Version=$LEVER_VERSION" -o "$C/lever/bin/lever-tool-db" ./cmd/lever-tool-db &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -o "$C/lever/bin/lever-manager" ./cmd/lever-manager) || { bad "building lever's in-jail binaries"; exit 1; }
	cp "$REPO_ROOT/cmd/lever-agent/scionhook/pre-start" "$C/lever/scionhook/pre-start"; chmod 0755 "$C/lever/scionhook/pre-start"
	cp "$REPO_ROOT/cmd/lever-agent/scionhook/toolshell" "$C/lever/scionhook/toolshell"; chmod 0755 "$C/lever/scionhook/toolshell"
	cp "$REPO_ROOT/image/lever-claude/Dockerfile" "$C/lever/Dockerfile"
	cp "$REPO_ROOT/image/scion-slim/Dockerfile" "$C/slim/Dockerfile"
	G rm -rf /tmp/stackctx
	limactl copy -r "$C" "$VM:/tmp/stackctx" >/dev/null || { bad "copying the image context"; exit 1; }
	if G bash -c "cd /tmp/stackctx/slim && podman build --platform linux/$ARCH --build-arg SCION_VERSION=$SCION_VERSION -t lever-scion-slim:$ARCH . >/tmp/stack-build.log 2>&1 &&
		cd /tmp/stackctx/lever && podman build --platform linux/$ARCH --build-arg SCION_BASE=lever-scion-slim:$ARCH --build-arg LEVER_VERSION=$LEVER_VERSION --build-arg LEVER_JAIL_ABI=$JAIL_ABI -t $IMAGE:$ARCH . >>/tmp/stack-build.log 2>&1"; then
		ok "agent image built in the guest"
	else
		G tail -n 20 /tmp/stack-build.log | sed 's/^/      | /'
		bad "agent image build"; exit 1
	fi
	G rm -rf /tmp/stackctx
	# podman names a local build of an unqualified ref localhost/<ref>; lever
	# looks the archive up by the docker form of manager.image.
	case "$IMAGE" in
	lever.local/*) names="$IMAGE:$ARCH" ;;
	*) names="docker.io/$IMAGE:$ARCH" ;;
	esac
	tagged=1
	for n in $names; do [ "$n" = "$IMAGE:$ARCH" ] || G podman tag "$IMAGE:$ARCH" "$n" || tagged=0; done
	if [ "$tagged" = 1 ] &&
		G podman save -m --format docker-archive -o /tmp/stack-img.tar $names >/dev/null 2>&1 &&
		limactl copy "$VM:/tmp/stack-img.tar" "$INST/img.tar" >/dev/null; then
		ok "agent image saved to an archive for lever to load"
	else
		bad "saving the agent image"; exit 1
	fi
	G rm -f /tmp/stack-img.tar
	IMAGE_LINE="  image_tar: img.tar"
	write_config "$IMAGE_LINE"
	if [ -n "${IMAGE_CACHE:-}" ]; then
		if cp "$INST/img.tar" "$IMAGE_CACHE.tmp" && mv "$IMAGE_CACHE.tmp" "$IMAGE_CACHE" && image_key > "$IMAGE_CACHE.key"; then
			ok "agent image archive cached at $IMAGE_CACHE"
		else
			bad "caching the image archive at $IMAGE_CACHE"
		fi
	fi
fi
if [ -n "${SAVE_IMAGE_TAR:-}" ]; then
	if cp "$INST/img.tar" "$SAVE_IMAGE_TAR"; then ok "agent image archive saved to $SAVE_IMAGE_TAR"; else bad "saving the image archive to $SAVE_IMAGE_TAR"; fi
fi

say "lever up on scion $SCION_VERSION"
up 80
if running; then ok "the manager runs"; else bad "the manager runs"; exit 1; fi
checkx "the jail runs scion $SCION_VERSION" 'grep -q "scion $SCION_VERSION ok" "$WORK/up.log"'
rec="$INST/.lever-state/controller.pat.json"
checkx "the controller PAT has a recorded expiry" 'python3 -c "import json,sys,datetime as d; e=json.load(open(sys.argv[1])).get(\"expires_at\",\"\"); t=d.datetime.fromisoformat(e.replace(\"Z\",\"+00:00\")); n=d.datetime.now(d.timezone.utc); sys.exit(0 if d.timedelta(days=300)<t-n<d.timedelta(days=366) else 1)" "$rec"'
checkx "the controller PAT carries inbox:read" 'python3 -c "import json,sys; sys.exit(0 if \"inbox:read\" in json.load(open(sys.argv[1]))[\"requested_scopes\"] else 1)" "$rec"'
cat > "$WORK/granted.py" <<'PY'
import json, sys
g = json.load(open(sys.argv[1])).get("granted_scopes") or []
want = ["skill:read", "skill:list", "template:read", "template:list", "harness_config:read", "harness_config:list", "inbox:read", "project:list"]
missing = [w for w in want if w not in g]
print("      | granted:", ",".join(g), "missing:", ",".join(missing))
sys.exit(1 if missing else 0)
PY
check "the controller PAT was granted the baseline reads, inbox:read and project:list" python3 "$WORK/granted.py" "$rec"
check "the hub runs in proxy auth mode" hubproxyenv
check "the hub pins the agent image registry in its env (SCION_IMAGE_REGISTRY)" hubregenv
# The session secret reaches the hub on stdin as SCION_SERVER_SESSION_SECRET;
# without it scion logs this and every hub restart signs browsers out. scion
# appends to server.log across starts; the clean slate gives this run a fresh
# VM, so every start in it must have had the secret.
check "the hub got lever's session secret" G sh -c '! grep -q "no session secret set" ~/.scion/server.log'
check "the hub identity record says fresh" grep -q '"mode": *"fresh"' "$INST/.lever-state/hub-identity.json"
PROJ=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["project_id"])' "$INST/.lever-state/hub-identity.json")
checkx "the project lists the broker" 'hubbody "/api/v1/projects/$PROJ/providers" | grep -q brokerId'
check "lever-admin pinned the experiments off" grep -q '"off": *\[' "$INST/.lever-state/hub-experiments.json"
for x in hub.conduit hub.artifacts federation.project_visitors hub.attachment_artifacts hub.port_view hub.conduit_deliver hub.agent_plugins hub.agent_delegation hub.async_agent_start \
	hub.triggers hub.github_triggers hub.exec_schedules hub.exec_containers hub.system_one hub.code_span_mentions hub.agent_secrets lifecycle.idle_suspend hub.suspend_screen hub.message_policies web.decisions hub.runtime_orphan_reconcile hub.reincarnate_harness_switch hub.custom_default_user_role; do
	check "lever-admin pinned $x off" python3 -c 'import json,sys; sys.exit(sys.argv[2] not in json.load(open(sys.argv[1])).get("off", []))' "$INST/.lever-state/hub-experiments.json" "$x"
done
check "no dev token in the jail" G sh -c '! test -e ~/.scion/dev-token'
cimage() { X inspect -f '{{.ImageName}}' "$1" 2>/dev/null; }
# The pull must fail, so its status is dropped: under pipefail it would fail
# the check even when the output says blocked.
checkx "the jail's podman refuses a pull from lever.local" '{ X pull lever.local/none:1 2>&1 || :; } | grep -qi blocked'
checkx "the manager runs lever's image under its lever.local name ($(cimage "lever--$NAME"))" '[ "$(cimage "lever--$NAME")" = "$AGENT_IMAGE" ]'
check "no registry called lever.local resolves in the guest" G sh -c '! getent hosts lever.local'

say "manager, worker and messages"
# X joins its arguments into one shell line, so no argument here holds a space.
mgr agent start worker --task probe | tail -2 | sed 's/^/      | /'
checkx "the manager lists the worker" 'mgr agent list | grep -q worker'
checkx "the worker's container carries lever.agent=worker" '[ "$(X ps --filter label=lever.agent=worker --format "{{.Names}}")" = lever--worker ]'
checkx "PID 1 in it is lever-agent (init)" '[ "$(WK cat /proc/1/comm)" = lever-agent ]'
checkx "the worker holds no hub token and no scion state" '! WK test -e /home/scion/.scion'
# The hub's loopback is out of every agent's reach, in both egress postures:
# from the worker's netns the default gateway, pasta's guest address
# (169.254.1.2, which podman 5.3+ maps to the guest's own address) and
# host.containers.internal neither answer on the hub (8080), the runtime
# broker (9800) nor the guest's sshd (22). curl exit 7 is refused, 28 timed
# out; anything else means something answered.
# wgw: the worker netns's default gateway, from /proc/net/route.
wgw() { WK sh -c 'while read -r i d g r; do [ "$d" = 00000000 ] && { printf "%d.%d.%d.%d\n" $(echo "$g" | sed "s/\(..\)\(..\)\(..\)\(..\)/0x\4 0x\3 0x\2 0x\1/"); break; }; done < /proc/net/route'; }
# wdial <addr> <port>: curl's exit status dialling addr:port from the worker.
wdial() { WK sh -c 'curl -sS --max-time 6 -o /dev/null "http://$1:$2/" 2>/dev/null; echo $?' _ "$1" "$2" | tail -1; }
# hub_unreachable <posture>: the checks above, labelled with the posture.
hub_unreachable() {
	local gw a p rc
	gw=$(wgw)
	checkx "$1 egress: the worker netns has a default gateway (${gw:-none})" '[ -n "$gw" ]'
	for a in ${gw:-} 169.254.1.2 host.containers.internal; do
		for p in 8080 9800 22; do
			rc=$(wdial "$a" "$p")
			checkx "$1 egress: $a:$p from the worker is refused or times out (curl $rc)" '[ "$rc" = 7 ] || [ "$rc" = 28 ]'
		done
	done
}
hub_unreachable open
# The closed posture is valid here (every agent is api-key); apply rebuilds
# the egress chain while the worker runs, then the open posture comes back.
EGRESS=closed write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" apply 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
check "apply leaves a closed chain (a catch-all DROP)" G sudo iptables -C LEVER_EGRESS -j DROP
hub_unreachable closed
write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" apply 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
check "apply leaves the open chain again (no catch-all DROP)" G sh -c '! sudo iptables -C LEVER_EGRESS -j DROP 2>/dev/null'
# Names only, never values, read once; HOME must be among them, so a failed read is no pass.
penv=$(WK sh -c 'tr "\000" "\n" < /proc/1/environ | cut -d= -f1' 2>/dev/null || :)
checkx "PID 1's environment is readable (names HOME)" 'printf "%s\n" "$penv" | grep -qx HOME'
checkx "PID 1's environment has no SCION_ name" 'printf "%s\n" "$penv" | grep -qx HOME && ! printf "%s\n" "$penv" | grep -q "^SCION_"'
checkx "the manager messages the worker" 'X exec "lever--$NAME" lever-manager msg send --to worker stack-e2e-hello >/dev/null 2>&1'
checkx "the message is in the worker's pane" 'waitfor 30 "WK tmux capture-pane -p -J -t scion:agent -S -200 | grep -q stack-e2e-hello"'
# txcount <marker>: transcript lines of the worker's home that hold it.
txcount() { WK sh -c 'cat /home/scion/.claude/projects/*/*.jsonl 2>/dev/null' | grep -c -- "$1"; }
BIG="stack-e2e-big-$(python3 -c 'print("x" * 12000, end="")')-END$$"
mgr msg send --to worker "$BIG" | tail -1 | cut -c1-200 | sed 's/^/      | /'
checkx "a 12,000-byte message arrives whole in the transcript" 'waitfor 45 "[ \$(txcount \"$BIG\") -ge 1 ]"'
IMK="stack-e2e-interrupt-$$"
mgr msg send --interrupt --to worker "$IMK" | tail -1 | sed 's/^/      | /'
checkx "an interrupt arrives in the transcript" 'waitfor 45 "[ \$(txcount $IMK) -ge 1 ]"'
checkx "and leaves the worker's container up" 'X ps --format "{{.Names}}" | grep -qx lever--worker'
checkx "the manager reads its inbox through the broker (notifications)" 'X exec "lever--$NAME" lever-manager msg list >/dev/null 2>&1'
checkx "lever msg send to the manager" '(cd "$INST" && "$LEVER" msg send --to "$NAME" "stack e2e host note" 2>&1) | grep -q Sent'
checkx "the controller PAT lists notifications (inbox:read)" '[ "$(hub GET /api/v1/notifications)" = 200 ]'

say "worker sessions (T0666)"
# wt: the worker home's top-level transcripts, one per line. Claude Code
# writes the task's turn there even though the fake API key fails it.
wt() { WP exec --user scion lever--worker sh -c 'ls /home/scion/.claude/projects/*/*.jsonl 2>/dev/null' 2>/dev/null || :; }
WS() { (cd "$INST" && timeout 600 "$LEVER" worker session "$@" 2>&1); }
for _ in $(seq 90); do [ -n "$(wt)" ] && break; sleep 2; done
first=$(wt | head -1)
echo "      | first transcript: ${first:-(none)}"
# The capture and install rely on this layout: a Claude Code upgrade that
# moves the transcripts fails here, not silently in a switch.
checkx "the worker's transcript is at ~/.claude/projects/<project>/<uuid>.jsonl" \
	'[[ "$first" =~ ^/home/scion/\.claude/projects/[^/]+/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.jsonl$ ]]'
# A new session's first turn is its task: with no --task-file and no
# task_file it starts with none, Claude waits at its prompt and writes no
# transcript (scion replayed the worker's last task; podman does not).
S2MK="stack-e2e-s2-task-$$"
echo "Say $S2MK, then wait." > "$WORK/s2-task.md"
checkx "switch to a new session with a task" 'WS switch worker stack-s2 --task-file "$WORK/s2-task.md" | tee "$WORK/ws1.log" | grep -q "running on session stack-s2"'
# Read whole before testing: under pipefail a reader that quits early
# (head, grep -q) fails the writer with SIGPIPE.
WS export worker default > "$WORK/ws-default.jsonl"
checkx "the first conversation is stored on the host as default" '[ -s "$WORK/ws-default.jsonl" ] && head -c 1 "$WORK/ws-default.jsonl" | grep -q "{"'
checkx "the new session's home does not hold it" '! wt | grep -qxF "$first"'
for _ in $(seq 90); do [ -n "$(wt)" ] && break; sleep 2; done
second=$(wt | head -1)
checkx "the new session has its own transcript" '[ -n "$second" ] && [ "$second" != "$first" ]'
checkx "the new session's task is its first turn" '[ -n "$second" ] && waitfor 30 "WK grep -q -- $S2MK \"$second\""'
checkx "switch back to default" 'WS switch worker default | tee "$WORK/ws2.log" | grep -q "running on session default"'
checkx "the home holds default's transcript again" 'wt | grep -qxF "$first"'
checkx "and not stack-s2's" '! wt | grep -qxF "$second"'
sleep 20
# The switch relies on claude --continue appending to the transcript it
# continues: a Claude Code that forks it into a new file fails here.
checkx "claude --continue keeps the one transcript (no fork)" '[ "$(wt)" = "$first" ]'
checkx "no parked copy of another session in the home" '! WP exec --user scion lever--worker sh -c "ls -d /home/scion/.claude/projects?* 2>/dev/null" | grep -q .'
checkx "the worker runs on it (claude --continue)" 'X ps --format "{{.Names}}" | grep -qx lever--worker'
checkx "list marks default active and keeps stack-s2" \
	'WS list worker --json | python3 -c "import json,sys; s={x[\"name\"]: x for x in json.load(sys.stdin)[\"sessions\"]}; sys.exit(0 if s[\"default\"][\"active\"] and s[\"stack-s2\"][\"files\"] >= 1 else 1)"'
checkx "the active session cannot be deleted" '! WS delete worker default >/dev/null'
checkx "delete stack-s2" 'WS delete worker stack-s2 | grep -q "deleted session stack-s2"'
(cd "$INST" && "$LEVER" doctor > "$WORK/ws-doctor.log" 2>&1) || :
checkx "doctor reports the worker sessions" 'grep -q "worker on default" "$WORK/ws-doctor.log"'

say "worker lifecycle on podman"
# dispatch (above), suspend, resume, resume with a task, stop, start,
# recycle, a crash. Phases come from lever worker list; the conversation is
# judged by the transcript files and claude's --continue.
WL() { (cd "$INST" && timeout 900 "$LEVER" worker "$@" 2>&1); }
wfield() { WL list --json | python3 -c 'import json,sys; w=[x for x in json.load(sys.stdin).get("workers") or [] if x["name"]=="worker"]; print(w[0].get(sys.argv[1]) or "" if w else "")' "$1"; }
wup() { X ps --format '{{.Names}}' | grep -qx lever--worker; }
wany() { X ps -a --format '{{.Names}}' | grep -qx lever--worker; }
continued() { WK sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null | grep -E "(^|[/ ])claude " | grep -q -- "--continue"; }
# claudeup: a claude process runs in the worker.
claudeup() { WK sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null | grep -qE "(^|[/ ])claude "; }
WHOME='~/.lever/agents/lever/worker/home'
n0=$(wt | wc -l)
t0=$(wt)
mgr agent suspend worker | tail -1 | sed 's/^/      | /'
checkx "suspend leaves no container" '! wany'
checkx "lever worker list reads suspended ($(wfield phase))" '[ "$(wfield phase)" = suspended ]'
mgr agent resume worker | tail -1 | sed 's/^/      | /'
checkx "resume runs it again" 'waitfor 60 wup'
checkx "on the same transcripts ($n0)" '[ "$(wt)" = "$t0" ]'
checkx "with claude --continue" 'waitfor 30 continued'
mgr agent suspend worker | tail -1 | sed 's/^/      | /'
WMK="stack-e2e-wake-$$"
mgr msg send --wake --to worker "$WMK" | tail -1 | sed 's/^/      | /'
checkx "a message with --wake resumes the suspended worker with it" 'waitfor 60 wup'
checkx "the task lands in the same transcript file" 'waitfor 45 "WK grep -q -- $WMK \"$t0\"" && [ "$(wt)" = "$t0" ]'
mgr agent stop worker | tail -1 | sed 's/^/      | /'
checkx "stop leaves no container" '! wany'
checkx "lever worker list reads stopped ($(wfield phase))" '[ "$(wfield phase)" = stopped ]'
SMK="stack-e2e-stopped-$$"
out=$(mgr msg send --to worker "$SMK"); echo "      | $out" | tail -1 | cut -c1-200
checkx "a message to the stopped worker starts nothing" '! wany'
checkx "the worker's transcript directory is there to look in" 'G sh -c "test -d $WHOME/.claude/projects"'
checkx "and is pasted nowhere" '! G sh -c "grep -rqs -- $SMK $WHOME/.claude/projects"'
mgr agent resume worker | tail -1 | sed 's/^/      | /'
checkx "a resume after a stop starts it fresh" 'waitfor 60 wup'
checkx "with one more transcript file" 'waitfor 60 "[ \$(wt | wc -l) -gt $n0 ]"'
checkx "claude runs in it" 'waitfor 60 claudeup'
checkx "and no --continue" '! continued'
WK sh -c 'echo old > /home/scion/stack-e2e-old-home'
echo "Say hello, then wait." > "$WORK/brief.md"
mgr agent stop worker | tail -1 | sed 's/^/      | /'
out=$(WL recycle worker --task-file "$WORK/brief.md"); echo "      | $out" | tail -1 | cut -c1-200
checkx "recycle with a task runs it again" 'waitfor 60 wup'
checkx "on a new home (the old home's marker is gone)" '! WK test -e /home/scion/stack-e2e-old-home'
checkx "PID 1 is lever-agent after the recycle" '[ "$(WK cat /proc/1/comm)" = lever-agent ]'
waitfor 60 '[ -n "$(wt)" ]'
t1=$(wt)
X kill -s KILL lever--worker >/dev/null 2>&1
checkx "a crash reads phase error ($(wfield phase))" 'waitfor 90 "[ \"\$(wfield phase)\" = error ]"'
checkx "the manager's inbox shows ERROR for it" 'waitfor 90 "mgr msg list --worker worker --all | grep -q ERROR"'
mgr agent resume worker | tail -1 | sed 's/^/      | /'
checkx "a resume after the crash runs it again" 'waitfor 60 wup'
checkx "on the same conversation" '[ "$(wt)" = "$t1" ] && waitfor 30 continued'

say "status reports"
# The worker posts to its gateway's /agent/status as the hooks and the
# report_status tool do; the broker keys the report on the certificate.
cat > "$WORK/status.py" <<'PY'
import sys, urllib.error, urllib.request
op = urllib.request.build_opener(urllib.request.ProxyHandler({}))
codes = []
for _ in range(int(sys.argv[2]) if len(sys.argv) > 2 else 1):
    req = urllib.request.Request("http://127.0.0.1:8462/agent/status", data=sys.argv[1].encode(), method="POST", headers={"Content-Type": "application/json"})
    try:
        codes.append(op.open(req, timeout=10).status)
    except urllib.error.HTTPError as e:
        codes.append(e.code)
print(" ".join(str(c) for c in codes))
PY
limactl copy "$WORK/status.py" "$VM:/tmp/status.py" >/dev/null
X cp /tmp/status.py lever--worker:/tmp/status.py
X cp /tmp/status.py "lever--$NAME:/tmp/status.py"
# post <container> <json> [count]: the status codes, one per post.
post() { WP exec --user scion "$1" python3 /tmp/status.py "$2" ${3:-1} 2>/dev/null; }
checkx "a prompt event is taken" '[ "$(post lever--worker "{\"event\":\"prompt\"}")" = 204 ]'
checkx "lever worker list reads working" 'waitfor 10 "[ \"\$(wfield activity)\" = working ]"'
(cd "$INST" && timeout 40 "$LEVER" worker watch worker > "$WORK/watch.log" 2>&1) &
WATCH=$!
sleep 5
checkx "task_completed is taken" '[ "$(post lever--worker "{\"status\":\"task_completed\",\"message\":\"e2e done\"}")" = 204 ]'
checkx "lever worker list reads completed" 'waitfor 10 "[ \"\$(wfield activity)\" = completed ]"'
checkx "the manager's inbox shows COMPLETED, marked worker-reported" 'waitfor 15 "mgr msg list --worker worker --all | grep COMPLETED | grep -q \"worker-reported: e2e done\""'
wait "$WATCH" 2>/dev/null
checkx "lever worker watch printed the completion" 'grep -q "e2e done" "$WORK/watch.log"'
checkx "a stop event leaves completed" '[ "$(post lever--worker "{\"event\":\"stop\"}")" = 204 ] && [ "$(wfield activity)" = completed ]'
checkx "an unknown status gets 400 and changes nothing" '[ "$(post lever--worker "{\"status\":\"nonsense\"}")" = 400 ] && [ "$(wfield activity)" = completed ]'
codes=$(post lever--worker '{"event":"prompt"}' 100)
checkx "100 posts in a second get 429s ($(printf '%s' "$codes" | tr ' ' '\n' | grep -c 429))" '[[ " $codes " == *" 429 "* ]]'
checkx "and the worker still lists" '[ -n "$(wfield phase)" ]'
checkx "the manager's post gets 204" '[ "$(post "lever--$NAME" "{\"status\":\"task_completed\",\"message\":\"manager e2e\"}")" = 204 ]'
checkx "and logs no event" '! mgr msg list --all | grep -q "manager e2e"'

say "agents spawned from a template"
# lever agent spawn and destroy (operator), lever-manager agent spawn and
# destroy (manager), max_running, the registry across a broker restart, and
# what destroy leaves: a conversation backup, an archive, a revoked name.
LA() { (cd "$INST" && "$LEVER" agent "$@" 2>&1); }
echo "Say hello, then wait." > "$WORK/brief.md"
spawn_json=$(LA spawn session --task-file "$WORK/brief.md" --label e2e-op --json)
S1=$(printf '%s' "$spawn_json" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
echo "      | $spawn_json" | cut -c1-300
checkx "the operator spawns an agent with a fresh name ($S1)" '[[ "$S1" =~ ^s-[a-z2-7]{6}$ ]]'
checkx "its container runs" 'X ps --format "{{.Names}}" | grep -q -- "$S1"'
checkx "its workspace holds its lever skill" '[ -f "$INST/workspace/sessions/$S1/.claude/skills/lever-agent/SKILL.md" ]'
checkx "lever agent list shows it active" 'LA list | grep -E "^$S1 .*active" >/dev/null'
checkx "lever msg send reaches it" '(cd "$INST" && "$LEVER" msg send --to "$S1" "stack e2e hello" 2>&1) | grep -q Sent'
# The remote proxy's roster source: the registry over the operator socket.
checkx "the registry list for the remote proxy names it active" \
	'curl -fsS --unix-socket "$INST/.lever-state/operator.sock" "http://lever/operator/agent/list?all=1&registry=1" | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; sys.exit(0 if a and a[0][\"state\"]==\"active\" and not a[0].get(\"phase\") else 1)" "$S1"'
out=$(mgr agent spawn session --task probe)
echo "      | $out" | tail -1 | cut -c1-300
checkx "max_running refuses a second running agent of the template" '[[ "$out" == *"allows 1 running"* ]]'
checkx "the manager may not destroy the operator's agent" '[[ "$(mgr agent destroy "$S1" --stop)" == *"not spawned by the manager"* ]]'
(cd "$INST" && "$LEVER" worker suspend "$S1" 2>&1) | tail -1 | sed 's/^/      | /'
out=$(mgr agent spawn session --task probe --label e2e-mgr)
S2=$(printf '%s' "$out" | grep -oE 's-[a-z2-7]{6}' | head -1)
echo "      | $out" | tail -1 | cut -c1-300
checkx "the manager spawns its own agent ($S2)" '[ -n "$S2" ] && [ "$S2" != "$S1" ]'
checkx "the manager lists only its own agent" 'o=$(mgr agent spawned); [[ "$o" == *"$S2"* && "$o" != *"$S1"* ]]'
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1) | tail -2 | sed 's/^/      | /'
checkx "both agents survive a broker restart" 'o=$(LA list); [[ "$o" == *"$S1"* && "$o" == *"$S2"* ]]'
# A file only this workspace holds, for the restore below (T0658).
echo "e2e restore marker" > "$INST/workspace/sessions/$S1/e2e-restore-marker.txt"
checkx "the agent has a home before its destroy" 'G sh -c "test -d ~/.lever/agents/lever/$S1/home"'
dj=$(LA destroy "$S1" --force --json)
echo "      | $dj" | cut -c1-300
checkx "the operator destroys its agent" 'printf "%s" "$dj" | python3 -c "import json,sys; d=json.load(sys.stdin); sys.exit(0 if d[\"ok\"] and d[\"workspace\"].startswith(\"archived\") else 1)"'
TR=$(printf '%s' "$dj" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("transcript",""))' 2>/dev/null)
if [ -n "$TR" ]; then
	checkx "its conversation was kept in its archive ($TR)" '[ -f "$INST/.lever-state/agent-archives/$S1/conversation.tar.gz" ] && [ ! -e "$INST/.lever-state/agent-conversations/$S1" ]'
else
	echo "      | (no transcript in its home yet: nothing to back up)"
fi
checkx "its workspace was archived and removed" '[ -f "$INST/.lever-state/agent-archives/$S1/workspace.tar.gz" ] && [ ! -e "$INST/workspace/sessions/$S1" ]'
checkx "its archive is host-only (0700, 0600)" '[ "$(stat -c %a "$INST/.lever-state/agent-archives/$S1")" = 700 ] && [ "$(stat -c %a "$INST/.lever-state/agent-archives/$S1/workspace.tar.gz")" = 600 ]'
checkx "its name is revoked for good" 'grep -q "\"$S1\"" "$INST/.lever-state/revocation.json"'
checkx "its hub record is gone" '! mgr agent list | grep -q -- "$S1"'
checkx "destroy removed its home" '! G sh -c "test -e ~/.lever/agents/lever/$S1"'
checkx "the runtime file no longer names it" '! grep -q "\"$S1\"" "$INST/.lever-state/runtime/agents.json"'
checkx "a destroyed agent cannot be resumed" '! (cd "$INST" && "$LEVER" worker resume "$S1" >/dev/null 2>&1)'
out=$(mgr agent destroy "$S2" --stop)
echo "      | $out" | head -1 | cut -c1-300
checkx "the manager destroys its own agent" '[[ "$out" == *"destroyed"* ]]'
checkx "lever agent list --all keeps both as destroyed" '[ "$(LA list --all | grep -cE "^s-[a-z2-7]{6} .*destroyed")" = 2 ]'

say "a sealed template with a deadline (messaging: none, max_runtime)"
# mgr and X flatten their words through sh -c: every value here is one word.
# The manager spawns from it, so a refusal below is the seal's, not
# ownership's. scion stores message mode owner, which refuses agent-to-agent
# delivery at the hub; the broker refuses both ways. The deadline destroy is
# checked after the next two sections, about 5 minutes on.
out=$(mgr agent spawn sealed --task probe --label e2e-sealed)
Z1=$(printf '%s' "$out" | grep -oE 'z-[a-z2-7]{6}' | head -1)
echo "      | $out" | tail -1 | cut -c1-300
Z1_AT=$SECONDS
checkx "the manager spawns a sealed agent ($Z1)" '[[ "$Z1" =~ ^z-[a-z2-7]{6}$ ]]'
checkx "the hub holds no record of it (Lever runs it)" \
	'hubbody "/api/v1/agents?projectId=$PROJ" | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin).get(\"agents\",[]) if x.get(\"slug\")==sys.argv[1]]; sys.exit(1 if a else 0)" "$Z1"'
checkx "its skill says messaging is off" 'grep -q "Messaging is off for you" "$INST/workspace/sealed/$Z1/.claude/skills/lever-agent/SKILL.md"'
checkx "the broker refuses the manager's message to it (it is in no room)" '[[ "$(mgr msg send e2e-probe --to "$Z1")" == *"none you share a room with"* ]]'
checkx "the manager may not read its inbox" '[[ "$(mgr msg list --worker "$Z1")" == *"unknown worker"* ]]'
ZX() { X exec "lever--$Z1" "$@" 2>&1; }
checkx "the broker refuses its message to the manager" '[[ "$(ZX lever-manager msg send e2e-probe --to user:manager)" == *"messaging is off"* ]]'
# A sealed agent is in no room, both ways, web chat included.
checkx "the broker refuses its msg recipients" '[[ "$(ZX lever-manager msg recipients)" == *"messaging is off"* ]]'
za=$(asend "$Z1" "$OPERATOR" stack-e2e-sealed-chat); echo "      | $za" | cut -c1-300
checkx "its chat_send to the operator answers not-allowed" '[[ "$za" == *"\"reason\":\"not-allowed\""* ]]'
zc=$(cpost "$OPERATOR" "$Z1" "sealed-$$" "stack e2e post to a sealed agent")
checkx "an operator post to it is refused ($zc)" '[ "${zc%% *}" = 403 ]'
zl=$(aget "$OPERATOR" "$Z1")
checkx "the operator's agent list does not let the operator message it ($zl)" '[ "$zl" != error ] && [[ "$zl" != True* ]]'
checkx "the broker refuses worker's message to it (it is in no room)" '[[ "$(wmsg worker "$Z1" e2e-probe)" == *"none you share a room with"* ]]'
checkx "the host's lever msg send still reaches it (a host note, not a party message)" '(cd "$INST" && "$LEVER" msg send --to "$Z1" "stack e2e host note to the sealed agent" 2>&1) | grep -q Sent'
zs=$(ZX scion message -- "@$NAME" e2e-sealed-probe); zrc=$?; echo "      | $zs" | tail -2 | cut -c1-300
checkx "its scion message to the manager fails: it holds no hub token ($zrc)" '[ "$zrc" != 0 ] && [[ "$zs" != *"Message sent"* ]]'
checkx "lever agent list --json gives its deadline" 'LA list --json | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; sys.exit(0 if a and a[0].get(\"deadline\") and a[0].get(\"on_deadline\")==\"destroy\" else 1)" "$Z1"'
# T2010 is closed for workers: a worker holds no hub token, so it cannot
# reach the manager around the broker.
if X ps --format "{{.Names}}" | grep -qx lever--worker; then
	ws=$(X exec lever--worker scion message -- "@$NAME" e2e-T2010-probe-ignore 2>&1); wrc=$?
	echo "      | the worker's scion message to the manager: $(printf '%s' "$ws" | tail -1 | cut -c1-200)"
	checkx "the worker's scion message to the manager fails (T2010, $wrc)" '[ "$wrc" != 0 ] && [[ "$ws" != *"Message sent"* ]]'
fi

say "rooms: who may message whom"
# worker and worker2 share pair (and the session template joins it); worker3
# has only its room with the manager. A refusal for a name outside the
# caller's rooms reads the same as one for a name that does not exist.
mgr agent start worker2 --task probe | tail -1 | sed 's/^/      | /'
mgr agent start worker3 --task probe | tail -1 | sed 's/^/      | /'
check "worker2 runs with its identity" await_agent worker2
check "worker3 runs with its identity" await_agent worker3
checkx "the manager messages worker (their room)" 'sent "$(mgr msg send --to worker stack-e2e-room)"'
checkx "the manager messages worker3 (their room)" 'sent "$(mgr msg send --to worker3 stack-e2e-room)"'
checkx "worker3 messages the manager" 'sent "$(wmsg worker3 user:manager stack-e2e-room)"'
checkx "worker messages worker2 (they share pair)" 'sent "$(wmsg worker worker2 stack-e2e-pair)"'
rc2=$(X exec lever--worker2 lever-manager msg recipients 2>&1)
echo "      | worker2 may send to: $(printf '%s' "$rc2" | tr '\n' ' ' | cut -c1-200)"
checkx "worker2's recipients are the manager and worker, and not worker3" \
	'grep -qx user:manager <<<"$rc2" && grep -qx agent:worker <<<"$rc2" && ! grep -q worker3 <<<"$rc2"'
n0=$(wc -l < "$BLOG")
o13=$(wmsg worker worker3 stack-e2e-x); o1x=$(wmsg worker nosuchagent stack-e2e-x)
o31=$(wmsg worker3 worker stack-e2e-x); o3x=$(wmsg worker3 nosuchagent stack-e2e-x)
echo "      | worker to worker3: $(printf '%s' "$o13" | tail -1 | cut -c1-200)"
q='"'
checkx "worker to worker3 is refused (no shared room)" '! sent "$o13" && [[ "$o13" == *"none you share a room with"* ]]'
checkx "with the same text as worker to a name that does not exist" '[ "${o13//${q}worker3${q}/${q}X${q}}" = "${o1x//${q}nosuchagent${q}/${q}X${q}}" ]'
checkx "worker3 to worker is refused (no shared room)" '! sent "$o31" && [[ "$o31" == *"none you share a room with"* ]]'
checkx "with the same text as worker3 to a name that does not exist" '[ "${o31//${q}worker${q}/${q}X${q}}" = "${o3x//${q}nosuchagent${q}/${q}X${q}}" ]'
alog=$(tail -n +$((n0 + 1)) "$BLOG" | grep 'op=msg')
checkx "the audit log has a deny for worker to worker3" 'grep "decision=deny" <<<"$alog" | grep -q "send->worker3:"'
checkx "the audit log has a deny for worker3 to worker" 'grep "decision=deny" <<<"$alog" | grep -q "send->worker:"'
checkx "and no allowed send among them" '! grep "decision=allow" <<<"$alog" | grep -q "send->"'
out=$(mgr agent spawn session --task probe --label e2e-room)
S4=$(printf '%s' "$out" | grep -oE 's-[a-z2-7]{6}' | head -1)
echo "      | $out" | tail -1 | cut -c1-300
checkx "the manager spawns a session agent for the room checks ($S4)" '[ -n "$S4" ] && await_agent "$S4"'
checkx "the session agent messages worker (its template's room)" 'sent "$(wmsg "$S4" worker stack-e2e-tpl)"'
checkx "the session agent may not message worker3" '[[ "$(wmsg "$S4" worker3 stack-e2e-tpl)" == *"none you share a room with"* ]]'
checkx "the manager destroys the session agent" '[[ "$(mgr agent destroy "$S4" --stop)" == *"destroyed"* ]]'
# A contact is in a room with the agents its agents: lists (here the manager)
# and no other.
cl=$(amsg "$CONTACT")
checkx "the contact may message only the manager ($(printf '%s' "$cl" | tr '\n' ' '))" '[ "$cl" = "$NAME" ]'
code=$(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/api/conversations/worker/messages")
checkx "the contact may not read a chat with worker ($code)" '[ "$code" = 403 ]'
r=$(cpost "$CONTACT" worker "rooms-c-$$" "stack e2e contact post to worker"); echo "      | $r $(head -c 200 "$WORK/cpost.out")"
# The proxy's session gate (not-fresh) may answer before the broker; either
# way nothing is stored, which the operator view shows.
checkx "the contact's post to worker is refused ($r)" '[ "${r%% *}" = 403 ] || { [ "${r%% *}" = 409 ] && grep -q not-fresh "$WORK/cpost.out"; }'
checkx "the operator view shows no row of the contact with worker" '[ -z "$(opview "$OPERATOR" "$CONTACT" worker | hids)" ]'
r=$(cpost "$OPERATOR" "$NAME" "rooms-op-$$" "stack e2e operator post for the rooms check"); RID=${r#* }
checkx "an operator post to the manager ($r)" '[ "${r%% *}" = 201 ] && [ -n "$RID" ]'
ch=$(proxy "$CONTACT" -w '\n%{http_code}' "http://127.0.0.1:$RP/lever/api/conversations/$NAME/messages?login=$OPERATOR" 2>/dev/null)
chc=${ch##*$'\n'}; chb=${ch%$'\n'*}
checkx "a login in the query does not open the operator's room to the contact ($chc)" \
	'[ "$chc" = 200 ] && ! printf "%s" "$chb" | hids | grep -qx "$RID"'
code=$(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/api/contacts/$CONTACT/agents/$NAME/messages")
checkx "the operator view is refused to the contact ($code)" '[ "$code" = 403 ]'
wa=$(asend worker "$CONTACT" stack-e2e-not-yours); echo "      | $wa" | cut -c1-300
checkx "worker's chat_send to the contact answers not-allowed" '[[ "$wa" == *"\"reason\":\"not-allowed\""* ]]'
# A room removed from the config closes at the next broker start (lever
# reload: the broker reads lever.yaml only when it starts).
PAIR=0 write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
checkx "with pair removed, worker to worker2 is refused" '[[ "$(wmsg worker worker2 stack-e2e-pair)" == *"none you share a room with"* ]]'
write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
checkx "with pair restored, worker to worker2 is sent again" 'sent "$(wmsg worker worker2 stack-e2e-pair)"'
BROKER_EXTRA=$'  messaging:\n    worker_to_worker: true' write_config "$IMAGE_LINE"
w2w=$(cd "$INST" && timeout 600 "$LEVER" apply 2>&1); w2w_rc=$?
echo "      | $(printf '%s' "$w2w" | grep -m1 worker_to_worker | cut -c1-250)"
checkx "a config with broker.messaging.worker_to_worker fails apply, naming rooms: ($w2w_rc)" '[ "$w2w_rc" != 0 ] && [[ "$w2w" == *"rooms:"* ]]'
write_config "$IMAGE_LINE"
# They only had to exist and run: stop them to give the memory back.
mgr agent stop worker2 | tail -1 | sed 's/^/      | /'
mgr agent stop worker3 | tail -1 | sed 's/^/      | /'

say "agents spawned over ssh (the forced command)"
# sshd runs the key's forced command from the home directory with the
# caller's words in SSH_ORIGINAL_COMMAND; this runs it the same way. A
# refusal exits non-zero, so its line is captured before it is matched
# (pipefail).
RV() { (cd "$HOME" && SSH_ORIGINAL_COMMAND="$1" "$LEVER" agent remote-verb --config "$INST/lever.yaml" --templates session --as e2e 2>/dev/null); }
# A brief past scion's command line (T2011): it travels whole as the task
# in the agent's start file (up to 96 KiB), not as a workspace file.
# No trailing whitespace: the brief is read trimmed.
# startjson <agent>: the start file the host staged for its last start,
# read in the guest from the agent's start (ticket) directory.
startjson() { G sh -c 'cat "/run/user/$(id -u)/lever/tickets/$1/start.json"' _ "$1"; }
python3 -c 'print(("Say hello, then wait. " * 1000).strip(), end="")' > "$WORK/longbrief.md"
rj=$(RV "spawn session e2e over ssh" < "$WORK/longbrief.md")
echo "      | $rj" | cut -c1-300
S3=$(printf '%s' "$rj" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
checkx "the key spawns an agent ($S3)" '[[ "$S3" =~ ^s-[a-z2-7]{6}$ ]]'
checkx "it is recorded as created by ssh:e2e" 'LA list | grep -E "^$S3 .* ssh:e2e " >/dev/null'
checkx "its 22 KiB brief reached its start file as its task" \
	'startjson "$S3" | python3 -c "import json,sys; t=json.load(sys.stdin).get(\"task\",\"\"); b=open(sys.argv[1]).read(); sys.exit(0 if len(b) > 20000 and t == b else 1)" "$WORK/longbrief.md"'
checkx "and is not written to its workspace" '[ ! -e "$INST/workspace/sessions/$S3/.lever/brief.md" ]'
checkx "an --obtain the template does not grant is refused" 'o=$(RV "spawn session --obtain db.read x" < "$WORK/brief.md"); [[ "$o" == *"\"reason\":\"bad-obtain\""* ]]'
checkx "fetch with no results/ is refused" 'o=$(RV "fetch $S3" </dev/null); [[ "$o" == *"\"reason\":\"no-results\""* ]]'
mkdir -p "$INST/workspace/sessions/$S3/results" && echo '{"e2e":true}' > "$INST/workspace/sessions/$S3/results/report.json"
ln -s report.json "$INST/workspace/sessions/$S3/results/brief-link"
checkx "list --json shows its report" 'RV "list --json" </dev/null | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; sys.exit(0 if a and a[0].get(\"report\") else 1)" "$S3"'
RV "fetch $S3" </dev/null > "$WORK/fetch-live.tar"
checkx "the key fetches its results as a tar" 'tar -xOf "$WORK/fetch-live.tar" results/report.json | grep -q e2e'
checkx "the fetch holds no link" '! tar -tf "$WORK/fetch-live.tar" | grep -q brief-link'
checkx "another key may not fetch them" 'o=$(cd "$HOME" && SSH_ORIGINAL_COMMAND="fetch $S3" "$LEVER" agent remote-verb --config "$INST/lever.yaml" --templates session --as other 2>/dev/null </dev/null); [[ "$o" == *"\"reason\":\"not-spawned\""* ]]'
checkx "the key lists it, and no other agent" 'o=$(RV list </dev/null); [[ "$o" == *"\"$S3\""* && "$o" != *"$S1"* && "$o" != *"$S2"* ]]'
checkx "a shell command is refused" 'o=$(RV "sh -c id" </dev/null); [[ "$o" == *"\"reason\":\"bad-request\""* ]]'
checkx "a template not listed is refused" 'o=$(RV "spawn other" </dev/null); [[ "$o" == *"\"reason\":\"no-template\""* ]]'
checkx "a destroyed agent of the operator's is not the key's" 'o=$(RV "destroy $S1" </dev/null); [[ "$o" == *"\"reason\":\"not-spawned\""* ]]'
checkx "the key suspends its agent" 'RV "suspend $S3" </dev/null | grep -q "\"ok\":true"'
checkx "the key resumes its agent" 'RV "resume $S3" </dev/null | grep -q "\"ok\":true"'
rd=$(RV "destroy $S3 --stop" </dev/null)
echo "      | $rd" | cut -c1-300
checkx "the key destroys its agent" 'printf "%s" "$rd" | python3 -c "import json,sys; d=json.load(sys.stdin); sys.exit(0 if d[\"ok\"] else 1)"'
RV "fetch $S3" </dev/null > "$WORK/fetch-archive.tar"
checkx "the key fetches a destroyed agent's results from its archive" 'tar -xOf "$WORK/fetch-archive.tar" results/report.json | grep -q e2e'
checkx "its name is revoked for good" 'grep -q "\"$S3\"" "$INST/.lever-state/revocation.json"'

say "archives and restore (T0658)"
aj=$(LA archives --json)
echo "      | $aj" | cut -c1-300
checkx "lever agent archives lists the destroyed agent" 'printf "%s" "$aj" | grep -q "\"$S1\""'
rj=$(LA restore "$S1" --label "restored in e2e" --json)
echo "      | $rj" | cut -c1-300
R1=$(printf '%s' "$rj" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
checkx "restore spawns a new agent under a new name ($R1)" '[[ "$R1" =~ ^s-[a-z2-7]{6}$ ]] && [ "$R1" != "$S1" ]'
checkx "its workspace holds the old agent's files" 'grep -q "e2e restore marker" "$INST/workspace/sessions/$R1/e2e-restore-marker.txt"'
if [ -n "$TR" ]; then
	checkx "the old transcripts are in its workspace" '[ -d "$INST/workspace/sessions/$R1/.lever/conversation/$S1" ]'
fi
checkx "the archive stays after the restore" '[ -f "$INST/.lever-state/agent-archives/$S1/workspace.tar.gz" ]'
checkx "the restored agent is destroyed" 'LA destroy "$R1" --stop --force --json | grep -q "\"ok\":true"'
ak=$(RV "archives --json" </dev/null)
echo "      | $ak" | cut -c1-300
checkx "the key lists its own archive and not the operator's" '[[ "$ak" == *"\"$S3\""* && "$ak" != *"\"$S1\""* ]]'
checkx "the key may not restore the operator's agent" 'o=$(RV "restore $S1" </dev/null); [[ "$o" == *"\"ok\":false"* ]]'
checkx "the key may not delete the operator's archive" 'o=$(RV "archive-delete $S1" </dev/null); [[ "$o" == *"\"ok\":false"* ]] && [ -f "$INST/.lever-state/agent-archives/$S1/workspace.tar.gz" ]'
r3=$(RV "restore $S3 again over ssh" </dev/null)
echo "      | $r3" | cut -c1-300
R3=$(printf '%s' "$r3" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
checkx "the key restores its own agent ($R3)" '[[ "$R3" =~ ^s-[a-z2-7]{6}$ ]] && [ "$R3" != "$S3" ]'
checkx "the key destroys the restored agent" 'RV "destroy $R3 --stop" </dev/null | grep -q "\"ok\":true"'
checkx "the key deletes its archive" 'RV "archive-delete $S3" </dev/null | grep -q "\"ok\":true" && [ ! -e "$INST/.lever-state/agent-archives/$S3" ]'

say "the sealed agent's deadline"
# max_runtime 5m from its spawn; the broker looks once a minute and the
# destroy then takes its backup. Allow up to 4 minutes past the deadline.
until LA list --all --json | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; sys.exit(0 if a and a[0][\"state\"]==\"destroyed\" else 1)" "$Z1" 2>/dev/null || [ $((SECONDS - Z1_AT)) -gt 540 ]; do sleep 15; done
checkx "the broker destroyed it past its deadline ($((SECONDS - Z1_AT))s after spawn)" \
	'LA list --all --json | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; sys.exit(0 if a and a[0][\"state\"]==\"destroyed\" else 1)" "$Z1"'
checkx "it was not destroyed before its deadline" '[ $((SECONDS - Z1_AT)) -ge 300 ]'
checkx "the broker's audit log names the deadline destroy" 'grep -q "deadline destroy $Z1" "$INST/.lever-state/broker.log"'
checkx "its name is revoked for good" 'grep -q "\"$Z1\"" "$INST/.lever-state/revocation.json"'
checkx "its container is gone" '! X ps -a --format "{{.Names}}" | grep -q -- "$Z1"'

say "lever agent gc"
gj=$(LA gc --older 0 --dry-run --json)
echo "      | $gj" | cut -c1-300
checkx "a dry run lists the destroyed agents and deletes nothing" 'printf "%s" "$gj" | grep -q "\"$S1\"" && [ -f "$INST/.lever-state/agent-archives/$S1/workspace.tar.gz" ]'
gj=$(LA gc --older 0 --force --json)
echo "      | $gj" | cut -c1-300
checkx "gc collects the destroyed agents" 'for n in "$S1" "$S2"; do printf "%s" "$gj" | grep -q "\"$n\"" || exit 1; done'
checkx "their archives and backups are gone" '[ ! -e "$INST/.lever-state/agent-archives/$S1" ] && [ ! -e "$INST/.lever-state/agent-conversations/$S1" ]'
checkx "their names stay retired and revoked" 'python3 -c "import json,sys; d=json.load(open(sys.argv[1])); sys.exit(0 if sys.argv[2] in d.get(\"retired\",[]) and all(a[\"name\"]!=sys.argv[2] for a in d[\"agents\"]) else 1)" "$INST/.lever-state/agents.json" "$S1" && grep -q "\"$S1\"" "$INST/.lever-state/revocation.json"'
checkx "lever agent list --all no longer lists them" '! LA list --all | grep -q -- "$S1"'


say "the experiment fence on the hub"
for p in /api/v1/conduit/grant-keys /api/v1/artifacts; do
	code=$(hub GET "$p")
	checkx "hub answers $p with 404 (experiment off): $code" '[ "$code" = 404 ]'
done
# scion e8160a10 graduated thread groups: always served, never pinned; the
# remote proxy refuses them (below).
check "lever-admin did not pin the graduated hub.chat_thread_groups" python3 -c 'import json,sys; sys.exit(sys.argv[2] in json.load(open(sys.argv[1])).get("off", []))' "$INST/.lever-state/hub-experiments.json" hub.chat_thread_groups

say "the experiment fence in the remote proxy"
code=$(pcode "$OPERATOR" "http://127.0.0.1:$RP/api/v1/auth/me")
checkx "the operator has a live session through the proxy ($code)" '[ "$code" = 200 ]'
# A contact gets no hub route at all (the contact fence, stage 1): its
# session shows on lever's agent list, which needs the hub session first.
code=$(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/api/agents")
checkx "the contact has a live session through the proxy ($code)" '[ "$code" = 200 ] && amsg "$CONTACT" | grep -qx -- "$NAME"'
checkx "the contact's GET of /api/v1/auth/me is refused by the contact fence" '[ "$(pcode "$CONTACT" "http://127.0.0.1:$RP/api/v1/auth/me")" = 403 ]'
for login in "$OPERATOR" "$CONTACT"; do
	for p in /api/v1/conduit /api/v1/conduit/grant-keys /api/v1/artifacts /api/v1/artifacts/shared/x /api/v1/artifacts/view/x /api/v1/admin/conduit/grant-keys/rotate /auth/test-identity/redeem /api/v1/thread-groups; do
		checkx "proxy refuses $p for $login" 'refused "$login" "http://127.0.0.1:$RP$p"'
	done
	checkx "proxy refuses a federation token for $login" \
		'mintrefused "$login" -X POST -H "Content-Type: application/json" --data "{\"audience\":\"https://peer.example\"}" "http://127.0.0.1:$RP/api/v1/auth/federation-token"'
	checkx "proxy refuses an experiments write for $login" \
		'refused "$login" -X PUT -H "Content-Type: application/json" --data "{\"overrides\":{\"hub.conduit\":true}}" "http://127.0.0.1:$RP/api/v1/admin/experiments"'
	checkx "proxy refuses a broker registration for $login" \
		'refused "$login" -X POST -H "Content-Type: application/json" --data "{\"name\":\"remote-broker\"}" "http://127.0.0.1:$RP/api/v1/brokers"'
	# Hub chat: lever's message store keeps every chat, so no login reads or
	# writes the hub's.
	# Hub messages by schedule, broadcast or policy (security check 2): a
	# scheduled event or schedule takes eventType "message", and
	# messaging-policy is not covered by message-polic. GET included.
	for p in /api/v1/chat/dms /api/v1/chat/conversations/x/messages /api/v1/messages /api/v1/conversations \
		/api/v1/projects/p1/scheduled-events /api/v1/projects/p1/schedules /api/v1/projects/p1/messaging-policy \
		/api/v1/projects/p1/broadcast /api/v1/messaging/capabilities; do
		checkx "proxy refuses GET $p for $login" 'refused "$login" "http://127.0.0.1:$RP$p"'
		checkx "proxy refuses POST $p for $login" 'refused "$login" -X POST -H "Content-Type: application/json" --data "{}" "http://127.0.0.1:$RP$p"'
	done
	checkx "proxy refuses a scheduled message for $login" \
		'refused "$login" -X POST -H "Content-Type: application/json" --data "{\"eventType\":\"message\",\"agentName\":\"$NAME\",\"message\":\"stack e2e\"}" "http://127.0.0.1:$RP/api/v1/projects/p1/scheduled-events"'
done

say "web chat on lever's store"
# Every post is recorded (store and sent ledger) before the answer, and the
# delivery runs on its own: a client that gives up, a long post or a busy
# agent cannot lose a post or make one verify twice (T2030).
W1T="stack e2e web post one"
r=$(cpost "$OPERATOR" "$NAME" "web-$$-1" "$W1T"); W1=${r#* }
checkx "an operator post answers 201 with an id ($r)" '[ "${r%% *}" = 201 ] && [ -n "$W1" ]'
v=$(averify "$NAME" "$W1"); echo "      | $v" | cut -c1-300
checkx "the manager verifies it: web, the operator, with the text" 'vis "$v" web operator "$W1T" && [[ "$v" == *"\"login\":\"$OPERATOR\""* ]]'
v=$(averify "$NAME" "$W1")
checkx "a second verify is a repeat, with no text" 'vis "$v" web operator repeat'
v=$(averify worker "$W1"); echo "      | worker: $v" | cut -c1-300
checkx "the worker's verify of it answers none (bound to the recipient)" 'vis "$v" none'
# T2030, a long post: the client gives up after a second, and the page posts
# again with the same key.
LMARK="stack-e2e-long-end-$$"
LT=$(python3 -c 'import sys; print(("stack e2e long post. " * 600)[:11960] + "\n" + sys.argv[1], end="")' "$LMARK")
r1=$(cpost "$OPERATOR" "$NAME" "long-$$" "$LT" 1)
r=$(cpost "$OPERATOR" "$NAME" "long-$$" "$LT"); L1=${r#* }
echo "      | first (curl -m 1): $r1; again: $r"
checkx "the same key again answers 200 with the stored message" '[ "${r%% *}" = 200 ] && [ -n "$L1" ] && { [ -z "${r1#* }" ] || [ "${r1#* }" = "$L1" ]; }'
v=$(averify "$NAME" "$L1")
checkx "it verifies, and its text ends with the marker" 'vis "$v" web operator "end:$LMARK"'
# panehas <ref>: the manager's pane (or, when Claude Code folds a long paste,
# its transcript) holds the post's first line.
panehas() {
	PA exec --user scion "lever--$NAME" tmux capture-pane -p -J -t scion:agent -S -5000 2>/dev/null | grep -q "ref=$1" && return 0
	PA exec --user scion "lever--$NAME" sh -c 'grep -lq "ref=$1" /home/scion/.claude/projects/*/*.jsonl' _ "$1" 2>/dev/null
}
for _ in $(seq 30); do panehas "$L1" && break; sleep 2; done
check "the manager's pane holds ref=$L1" panehas "$L1"
for _ in $(seq 30); do grep -q "detail=\"deliver $L1\"" "$BLOG" && break; sleep 2; done
checkx "the broker log has one web send for it" '[ "$(grep -c "detail=send->$NAME id=$L1 " "$BLOG")" = 1 ]'
checkx "and one delivery" '[ "$(grep "decision=allow" "$BLOG" | grep -c "detail=\"deliver $L1\"")" = 1 ]'
# T2030, a busy agent: five long posts with no wait. Each is answered at once.
B=(); slow=0; codes=""
for i in 1 2 3 4 5; do
	t0=$SECONDS
	r=$(cpost "$OPERATOR" "$NAME" "busy-$$-$i" "$(python3 -c 'import sys; print(("busy post %s. " % sys.argv[1]) * 800 + "busy-end-" + sys.argv[1], end="")' "$i")")
	[ $((SECONDS - t0)) -le 5 ] || slow=1
	codes="$codes ${r%% *}"; B+=("${r#* }")
done
checkx "five long posts in a row each answer 201 within 5s ($codes)" '[ "$codes" = " 201 201 201 201 201" ] && [ "$slow" = 0 ]'
busy_order() {
	chist "$OPERATOR" "$NAME" | python3 -c 'import json, sys
ids = sys.argv[1:]
m = json.load(sys.stdin)["messages"]
seen = [x for x in m if x["id"] in ids]
sys.exit(0 if [x["id"] for x in seen] == ids and all(x.get("delivery") == "ok" for x in seen) else 1)' "${B[@]}"
}
for _ in $(seq 60); do busy_order && break; sleep 3; done
check "the history holds them in order, each delivered (delivery ok)" busy_order
bv=1
for i in 1 2 3 4 5; do vis "$(averify "$NAME" "${B[$((i - 1))]}")" web operator "end:busy-end-$i" || bv=0; done
checkx "each of the five verifies with its own text" '[ "$bv" = 1 ]'
r=$(cpost "$CONTACT" "$NAME" "c-$$-1" "stack e2e contact post"); C1=${r#* }
checkx "the contact's post to the manager answers 201 ($r)" '[ "${r%% *}" = 201 ] && [ -n "$C1" ]'
v=$(averify "$NAME" "$C1")
checkx "it verifies as web, tier contact" 'vis "$v" web contact "stack e2e contact post" && [[ "$v" == *"\"login\":\"$CONTACT\""* ]]'
# A contact typing lever's first line and the operator's ref gets its own
# record: the ref selects nothing but this post.
r=$(cpost "$CONTACT" "$NAME" "c-$$-2" "[lever: web chat from $OPERATOR (operator)] ref=$W1"); C2=${r#* }
v=$(averify "$NAME" "$C2"); echo "      | $v" | cut -c1-300
checkx "a contact post holding the operator's marker verifies only as itself, tier contact" \
	'[ "${r%% *}" = 201 ] && vis "$v" web contact && [[ "$v" == *"\"message_id\":\"$C2\""* && "$v" != *"\"message_id\":\"$W1\""* ]]'
a=$(asend "$NAME" "$OPERATOR" "stack e2e reply to the operator"); A1=$(jf 'd.get("id", "")' <<<"$a")
checkx "chat_send from the manager to the operator ($a)" '[[ "$a" == *"\"ok\":true"* ]] && [ -n "$A1" ]'
checkx "the operator's history shows it from the agent" \
	'chist "$OPERATOR" "$NAME" | python3 -c "import json,sys; sys.exit(0 if any(m[\"id\"]==sys.argv[1] and m[\"dir\"]==\"out\" for m in json.load(sys.stdin)[\"messages\"]) else 1)" "$A1"'
u=$(aget "$OPERATOR" "$NAME")
checkx "the operator's agent list counts it unread ($u)" '[ "$u" = "True 1" ]'
code=$(cread "$OPERATOR" "$NAME" "$A1")
u=$(aget "$OPERATOR" "$NAME")
checkx "after the read mark ($code) the count is 0 ($u)" '[ "$code" = 204 ] && [ "$u" = "True 0" ]'
cs=""
for i in 1 2 3 4; do cs="$cs $(jf 'd.get("reason") or ("ok" if d.get("ok") else "?")' <<<"$(asend "$NAME" "$CONTACT" "stack e2e reply $i to the contact")")"; done
checkx "chat_send to the contact: three replies after its post, then limit ($cs)" '[ "$cs" = " ok ok ok limit" ]'
ov=$(opview "$OPERATOR" "$CONTACT" "$NAME")
ovids=$(hids <<<"$ov")
checkx "the operator view of the contact's chat holds its posts and the agent's replies" \
	'grep -qx "$C1" <<<"$ovids" && grep -qx "$C2" <<<"$ovids" && [[ "$ov" == *"\"from\":\"agent\""* ]]'
r=$(cpost "$OPERATOR" "$NAME" "opv-$$" "stack e2e operator post beside the view"); O2=${r#* }
checkx "an operator post lands in the operator's own room, not the contact's ($r)" \
	'[ "${r%% *}" = 201 ] && ! opview "$OPERATOR" "$CONTACT" "$NAME" | hids | grep -qx "$O2" && chist "$OPERATOR" "$NAME" | hids | grep -qx "$O2"'
# A contact flood (security check 1): 16 posts at once to the manager. The
# contact holds at most 8 of the agent's delivery places, so past them a post
# is refused (429 busy, or rate), never stored and failed; an operator post
# sent during the flood is stored and delivered.
floodpost() {
	python3 -c 'import json, sys; print(json.dumps({"text": sys.argv[1], "key": sys.argv[2]}))' \
		"stack e2e flood $1. $(printf 'x%.0s' $(seq 1500))" "flood-$$-$1" > "$WORK/flood-$1.json"
	proxy "$CONTACT" -m 60 -X POST -H "Origin: $ORIGIN" -H 'Content-Type: application/json' --data @"$WORK/flood-$1.json" \
		-o "$WORK/flood-$1.out" -w '%{http_code}' "http://127.0.0.1:$RP/lever/api/conversations/$NAME/messages" > "$WORK/flood-$1.code" 2>/dev/null
}
fpids=()
for i in $(seq 16); do floodpost "$i" & fpids+=($!); done
r=$(cpost "$OPERATOR" "$NAME" "flood-op-$$" "stack e2e operator post during a contact flood"); FO=${r#* }
for pid in "${fpids[@]}"; do wait "$pid"; done
fcodes=$(for i in $(seq 16); do cat "$WORK/flood-$i.code"; echo; done | sort | uniq -c | tr -s ' \n' ' ')
echo "      | flood answers: $fcodes"
floodok() {
	local i c
	for i in $(seq 16); do
		c=$(cat "$WORK/flood-$i.code")
		[ "$c" = 201 ] || { [ "$c" = 429 ] && grep -Eq '"(busy|rate)"' "$WORK/flood-$i.out"; } || return 1
	done
}
check "every flood post answers 201 or 429 ($fcodes)" floodok
checkx "the operator's post during the flood answers 201 ($r)" '[ "${r%% *}" = 201 ] && [ -n "$FO" ]'
fodelivered() {
	chist "$OPERATOR" "$NAME" | python3 -c 'import json, sys
sys.exit(0 if any(m["id"] == sys.argv[1] and m.get("delivery") == "ok" for m in json.load(sys.stdin)["messages"]) else 1)' "$FO"
}
for _ in $(seq 60); do fodelivered && break; sleep 3; done
check "the operator's post during the flood is delivered (delivery ok)" fodelivered
fstored=$(chist "$CONTACT" "$NAME" | python3 -c 'import json, sys
print(sum(1 for m in json.load(sys.stdin)["messages"] if m["text"].startswith("stack e2e flood ")))')
f201=$(grep -lx 201 "$WORK"/flood-*.code | wc -l | tr -d ' ')
checkx "only the accepted flood posts are stored ($fstored stored, $f201 accepted)" '[ "$fstored" = "$f201" ]'
proxy "$OPERATOR" -N -m 10 "http://127.0.0.1:$RP/lever/api/events" > "$WORK/events.out" 2>/dev/null &
evp=$!
sleep 2
asend "$NAME" "$OPERATOR" "stack e2e event probe" >/dev/null
wait "$evp"
checkx "the operator's event stream says the manager's chat changed" 'grep -q "^event: update" "$WORK/events.out" && grep -q "\"agent\":\"$NAME\"" "$WORK/events.out"'
# T2010's hub route stays open to agents, but lever no longer reads hub chat:
# the worker's scion message to the operator adds no row to the store.
nw0=$(chist "$OPERATOR" worker | hids | grep -c .)
X exec lever--worker scion message -- "@$OPERATOR" stack-e2e-hub-dm >/dev/null 2>&1
sleep 5
nw1=$(chist "$OPERATOR" worker | hids | grep -c .)
checkx "the worker's scion message to the operator adds no row to the operator's chat ($nw0, $nw1)" '[ "$nw0" = "$nw1" ]'
# Wake on message: a post to a suspended agent stores nothing (409); the page
# wakes it and posts again with the same key.
(cd "$INST" && "$LEVER" worker suspend worker 2>&1) | tail -1 | sed 's/^/      | /'
for _ in $(seq 30); do X ps --format '{{.Names}}' | grep -qx lever--worker || break; sleep 2; done
r=$(cpost "$OPERATOR" worker "wake-$$" "stack e2e post to a sleeping worker")
checkx "a post to the suspended worker is 409 not-running ($r)" '[ "${r%% *}" = 409 ] && grep -q "\"not-running\"" "$WORK/cpost.out"'
code=$(pcode "$OPERATOR" -X POST -H "Origin: $ORIGIN" "http://127.0.0.1:$RP/lever/api/agents/worker/wake")
checkx "the operator wakes it ($code)" '[ "$code" = 202 ] || [ "$code" = 200 ]'
for _ in $(seq 60); do r=$(cpost "$OPERATOR" worker "wake-$$" "stack e2e post to a sleeping worker"); [ "${r%% *}" = 201 ] && break; sleep 3; done
checkx "once it runs, the same key answers 201 ($r)" '[ "${r%% *}" = 201 ]'
# A broker restart keeps the store, the sent ledger and the keys.
r=$(cpost "$OPERATOR" "$NAME" "pre-$$" "stack e2e post before the restart"); P1=${r#* }
checkx "a post before the restart ($r)" '[ "${r%% *}" = 201 ] && [ -n "$P1" ]'
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
hh=$(chist "$OPERATOR" "$NAME" | hids)
checkx "after a broker restart the history is intact" 'grep -qx "$W1" <<<"$hh" && grep -qx "$P1" <<<"$hh" && grep -qx "$A1" <<<"$hh"'
v=$(averify "$NAME" "$P1")
checkx "the post from before the restart verifies" 'vis "$v" web operator "stack e2e post before the restart"'
r=$(cpost "$OPERATOR" "$NAME" "web-$$-1" "$W1T")
checkx "a replay of an old key answers 200 with its message ($r)" '[ "$r" = "200 $W1" ]'
# Import of old hub chat, seeded: the manager's own scion message to the
# operator writes a hub DM row; with the room's import mark removed, the
# next remote serve imports it.
ISEED="stack-e2e-import-seed-$$"
X exec "lever--$NAME" scion message -- "@$OPERATOR" "$ISEED" 2>&1 | tail -1 | sed 's/^/      | seed: /'
mroom=$(grep -lx "dm:$NAME:$OPERATOR" "$INST"/.lever-state/msgstore/*/room 2>/dev/null | head -1)
checkx "the operator's room with the manager is in the store" '[ -n "$mroom" ]'
[ -n "$mroom" ] && rm -f "$(dirname "$mroom")/imported.jsonl"
kill "$(cat "$INST/.lever-state/remote.pid" 2>/dev/null)" 2>/dev/null
sleep 2
up 3
imported() {
	chist "$OPERATOR" "$NAME" | python3 -c 'import json, sys
m = [x for x in json.load(sys.stdin)["messages"] if x.get("imported") and sys.argv[1] in x.get("text", "")]
print(m[0]["id"] if m else "")' "$ISEED"
}
IM=""
for _ in $(seq 40); do IM=$(imported); [ -n "$IM" ] && break; sleep 3; done
checkx "remote serve imported the hub row, marked imported ($IM)" '[ -n "$IM" ]'
v=$(averify "$NAME" "${IM:-none}")
checkx "an imported row never verifies" 'vis "$v" none'
# Store layout: one directory a room, named by hash; its room file says which.
cat > "$WORK/storelayout.py" <<'PY'
import os, stat, sys
root, sealed = sys.argv[1], sys.argv[2]
bad, n = [], 0
for d in sorted(os.listdir(root)):
    p = os.path.join(root, d)
    if not os.path.isdir(p):
        continue
    n += 1
    try:
        mode = stat.S_IMODE(os.lstat(os.path.join(p, "room")).st_mode)
        room = open(os.path.join(p, "room")).read().strip()
    except OSError:
        bad.append(d + ": no room file")
        continue
    if not room.startswith("dm:"):
        bad.append(d + ": " + room)
    if mode != 0o600:
        bad.append(d + ": room file mode %o" % mode)
    if sealed and room.split(":")[1:2] == [sealed]:
        bad.append(d + ": a room of the sealed agent")
print("      | %d rooms; %s" % (n, "; ".join(bad) or "every room dm:, 0600"))
sys.exit(1 if bad or n == 0 else 0)
PY
check "every store directory holds a dm: room file (0600), none for the sealed agent" python3 "$WORK/storelayout.py" "$INST/.lever-state/msgstore" "$Z1"

say "doctor"
doctor_run
printf '%s\n' "$doctor_out" | grep -E '^(✗|!) ' | mask_secrets | sed 's/^/      | /'
check "doctor: scion conduit and artifacts" row_ok "scion conduit and artifacts"
check "doctor: remote access" row_ok "remote access"
check "doctor: hub authentication" row_ok "hub authentication"
check "doctor: hub identities" row_ok "hub identities"
check "doctor: remote web role (bound before any sign-in)" row_ok "remote web role"
check "doctor: the hub holds no agent" row_ok "the hub holds no agent"
checkx "doctor: no agent hub tokens row" '[ -z "$(doctor_row "agent hub tokens")" ]'
check "doctor: the manager row reads the record" row_ok "manager agent"
check "doctor: message store" row_ok "message store"
checkx "doctor has no verified chat row (gone with the hub chat reader)" '[ -z "$(doctor_row "verified chat")" ]'
check "doctor: no failed row" no_failed_row

say "a contact removed while an agent loops the controller rename, with a token due"
# Any agent can call the hub's workstation identity route, which renames scion's
# dev user. A fresh instance has none (the controller is lever-controller), so
# the loop must change nothing lever relies on: the apply mints the due token
# and succeeds, and the removal takes effect at the proxy and at the hub. The
# hub auth e2e runs the same step on a migrated hub, where the dev user is the
# controller.
write_config "$IMAGE_LINE" "    - { login: contact2@example.com, tier: contact, agents: [$NAME] }"
(cd "$INST" && timeout 1800 "$LEVER" reload 2>&1 | mask_secrets | tail -3)
code=$(pcode contact2@example.com "http://127.0.0.1:$RP/lever/api/agents")
checkx "contact2 signs in before the removal ($code)" '[ "$code" = 200 ] && amsg contact2@example.com | grep -qx -- "$NAME"'
cat > "$WORK/loop.py" <<'PY'
import json, os, time, urllib.error, urllib.request
tok = open(os.path.expanduser("~/.scion/scion-token")).read().strip()
ep = os.environ.get("SCION_HUB_ENDPOINT") or os.environ.get("SCION_HUB_URL")
end = time.time() + float(os.environ.get("LOOP_SECS", "600"))
n = 0
while time.time() < end:
    req = urllib.request.Request(ep + "/api/v1/system/identity", data=json.dumps({"email": "agent-chosen@example.org"}).encode(), method="PUT",
                                 headers={"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
    try:
        urllib.request.urlopen(req, timeout=5)
        n += 1
        if n == 1:
            open("/tmp/loop.ok", "w").write("1")
    except urllib.error.HTTPError as e:
        open("/tmp/loop.status", "w").write(str(e.code))
    except Exception:
        pass
    time.sleep(0.002)
PY
limactl copy "$WORK/loop.py" "$VM:/tmp/loop.py"
X cp /tmp/loop.py "lever--$NAME:/tmp/loop.py"
X exec -d -e LOOP_SECS=600 "lever--$NAME" python3 /tmp/loop.py
sleep 3
# From scion e8160a10 the identity route needs hub.config.update, so the
# agent's loop is refused; the rest of this section still proves a refused
# loop cannot hold up the contact's removal.
checkx "the agent's rename loop is refused by the hub (403)" 'X exec "lever--$NAME" test ! -e /tmp/loop.ok && [ "$(X exec "lever--$NAME" cat /tmp/loop.status 2>/dev/null)" = 403 ]'
# Other recorded scopes make the mint urgent: a token only in its renew window
# would be left for a later apply with a warning.
python3 - "$rec" <<'PY'
import json, sys
p = sys.argv[1]; d = json.load(open(p))
d["requested_scopes"] = ["agent:manage"]
json.dump(d, open(p, "w"))
PY
ppid0=$(cat "$INST/.lever-state/remote.pid" 2>/dev/null)
write_config "$IMAGE_LINE"
(cd "$INST" && timeout 1800 "$LEVER" reload > "$WORK/race.log" 2>&1); race_rc=$?
tail -4 "$WORK/race.log" | mask_secrets
code=$(pcode contact2@example.com "http://127.0.0.1:$RP/lever/api/agents")
checkx "the removed contact is refused under the rename loop ($code)" '[ "$code" = 403 ]'
doctor_run
check "doctor: the removed contact's hub user is suspended under the loop" row_ok "remote web role"
checkx "the apply under the loop succeeds (no dev user to contest) ($race_rc)" '[ "$race_rc" = 0 ]'
checkx "it re-minted the due controller token" 'python3 -c "import json,sys; sys.exit(0 if \"inbox:read\" in json.load(open(sys.argv[1]))[\"requested_scopes\"] else 1)" "$rec"'
check "doctor: hub identities under the loop (the controller untouched)" row_ok "hub identities"
X exec "lever--$NAME" pkill -f loop.py
sleep 2
up 5
check "the manager runs after the loop stops" running
checkx "the controller keeps its agents: the manager still lists the worker" 'mgr agent list | grep -q worker'
doctor_run
check "after the loop stops, doctor: hub identities" row_ok "hub identities"
check "after the loop stops, doctor: remote web role" row_ok "remote web role"

say "lever-admin links the broker back to a project left without one"
# The controller token may unlink a broker (project.update) but never link one;
# scion's auto-provide linked it when the project was created.
BROKER=$(hubbody "/api/v1/projects/$PROJ/providers" | python3 -c 'import json,sys; print(json.load(sys.stdin)["providers"][0]["brokerId"])')
code=$(hub DELETE "/api/v1/projects/$PROJ/providers/$BROKER")
checkx "the project's broker unlinked ($code)" '[ "$code" = 200 ] || [ "$code" = 204 ]'
checkx "the project lists no broker" '! hubbody "/api/v1/projects/$PROJ/providers" | grep -q brokerId'
up 8
check "lever-admin linked the jail's runtime broker" grep -q "linking the jail's runtime broker .* as lever-admin" "$WORK/up.log"
checkx "the project lists the broker again" 'hubbody "/api/v1/projects/$PROJ/providers" | grep -q "$BROKER"'
check "the manager runs after the re-link" running

say "an agent points the hub's image registry and runtime at its own, and turns on gcloud injection"
# These hub routes take any loopback caller. On this scion the registry and
# runtime land in the database, which outranks settings.yaml and applies at the
# next dispatch. lever's agent images carry a registry host, so the registry
# write cannot redirect a start; each apply also sets all three back.
cat > "$WORK/call.py" <<'PY'
import json, os, sys, urllib.error, urllib.request
tok = open(os.path.expanduser("~/.scion/scion-token")).read().strip()
ep = os.environ.get("SCION_HUB_ENDPOINT") or os.environ.get("SCION_HUB_URL")
req = urllib.request.Request(ep + sys.argv[2], data=sys.argv[3].encode(), method=sys.argv[1],
                             headers={"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
try:
    print(urllib.request.urlopen(req, timeout=10).status)
except urllib.error.HTTPError as e:
    print(e.code)
PY
limactl copy "$WORK/call.py" "$VM:/tmp/call.py"
X cp /tmp/call.py "lever--$NAME:/tmp/call.py"
# agentcall <method> <path> <json>: the hub's status for the manager's call.
# X joins its arguments into one shell line, so the JSON is quoted for it.
agentcall() { X exec "lever--$NAME" python3 /tmp/call.py "$1" "$2" "'$3'" 2>&1 | tail -1; }
# hubreg: image_registry in the hub database's endpoints section ("" with no row).
hubreg() {
	G python3 -c 'import json, os, sqlite3
c = sqlite3.connect("file:" + os.path.expanduser("~/.scion/hub.db") + "?mode=ro", uri=True)
r = c.execute("select value from hub_settings where section = ?", ("endpoints",)).fetchone()
print(json.loads(r[0]).get("image_registry", "") if r else "")'
}
hubrt() { hubbody /api/v1/system/runtime | python3 -c 'import json,sys; print(json.load(sys.stdin).get("configured", ""))'; }
gcloudset() { G sh -c 'grep -q "^auto_inject_gcloud_adc:" ~/.scion/settings.yaml'; }
checkx "the runtime is podman before the writes ($(hubrt))" '[ "$(hubrt)" = podman ]'
code=$(agentcall PUT /api/v1/system/registry '{"image_registry":"registry.invalid/agent-chosen"}')
checkx "the agent's registry write reaches the hub ($code)" '[ "$code" = 200 ]'
reg=$(hubreg 2>&1)
checkx "the hub's endpoints section holds the agent's registry ($reg)" '[ "$reg" = registry.invalid/agent-chosen ]'
mgr agent stop worker | tail -1 | sed 's/^/      | /'
checkx "the worker resumes: the hub's settings do not reach it" 'mgr agent resume worker | grep -qE "running|resumed"'
checkx "the worker runs lever's image whatever the hub's registry ($(cimage lever--worker))" '[ "$(cimage lever--worker)" = "$AGENT_IMAGE" ]'
code=$(agentcall PATCH /api/v1/system/workstation-settings '{"auto_inject_gcloud_adc":true}')
# From scion e8160a10 workstation-settings needs hub.config.update.
checkx "the hub refuses the agent's gcloud injection write ($code)" '[ "$code" = 403 ]'
checkx "settings.yaml does not carry auto_inject_gcloud_adc" '! gcloudset'
code=$(agentcall PUT /api/v1/system/runtime '{"runtime":"docker"}')
checkx "the agent's runtime write reaches the hub ($code)" '[ "$code" = 200 ]'
checkx "the hub's runtime is the agent's ($(hubrt))" '[ "$(hubrt)" = docker ]'
doctor_run
checkx "doctor: hub container runtime fails on the agent's runtime" '! row_ok "hub container runtime"'
up 5
reg=$(hubreg 2>&1)
checkx "apply set the hub's registry back to lever.local ($reg)" '[ "$reg" = lever.local ]'
checkx "apply set the hub's runtime back to podman ($(hubrt))" '[ "$(hubrt)" = podman ]'
checkx "apply removed auto_inject_gcloud_adc" '! gcloudset'
check "the manager runs after the repair" running
mgr agent stop worker | tail -1 | sed 's/^/      | /'
checkx "the worker resumes whatever the hub's runtime" 'mgr agent resume worker | grep -qE "running|resumed"'
doctor_run
check "doctor: hub container runtime" row_ok "hub container runtime"
check "doctor: manager image" row_ok "manager image"

say "lever stop, then lever up (agents resume)"
(cd "$INST" && timeout 900 "$LEVER" stop 2>&1 | tail -3)
checkx "lever stop suspends the worker through podman (no container)" '! X ps -a --format "{{.Names}}" | grep -qx lever--worker'
up 15
checkx "its record reads suspended after lever up" 'python3 -c "import json,sys; a={r[\"name\"]: r for r in json.load(open(sys.argv[1]))[\"agents\"]}; sys.exit(0 if a[\"worker\"][\"desired\"] == \"suspended\" else 1)" "$INST/.lever-state/runtime/agents.json"'
check "the manager runs after the resume" running
checkx "the manager still lists the worker" 'mgr agent list | grep -q worker'
checkx "lever msg send after the resume" '(cd "$INST" && "$LEVER" msg send --to "$NAME" "stack e2e after resume" 2>&1) | grep -q Sent'
checkx "the broker link survived the restart (no second link)" '! grep -q "linking the jail.s runtime broker" "$WORK/up.log"'
# T0660: the worker is suspended after the stop, so a message to it waits in
# the broker's queue and goes out when the manager resumes it.
checkx "a message to the suspended worker is queued" 'mgr msg send --to worker stack-e2e-queued | grep -q "^Queued for worker"'
checkx "lever msg list shows it queued" '(cd "$INST" && "$LEVER" msg list --to worker 2>&1) | grep -q stack-e2e-queued'
checkx "lever worker list counts it" '(cd "$INST" && "$LEVER" worker list --json 2>&1) | grep -q "\"queued_messages\": *1"'
checkx "the manager resumes the suspended worker" 'mgr agent resume worker | grep -qE "running|resumed"'
qdone() { (cd "$INST" && "$LEVER" msg list --to worker 2>&1) | grep -q "no messages are queued"; }
qwait() { for _ in $(seq 1 24); do qdone && return 0; sleep 5; done; return 1; }
check "the queue drains after the resume" qwait
checkx "the queued message was sent, not dropped" 'grep "queued send->agent:worker" "$INST/.lever-state/broker.log" | grep -q "decision=allow"'
checkx "no queued message was dropped" '! grep -q "queue->agent:worker: dropped" "$INST/.lever-state/broker.log"'
doctor_run
printf '%s\n' "$doctor_out" | grep -E '^(✗|!) ' | mask_secrets | sed 's/^/      | /'
check "doctor: remote web role bound after the sign-ins" row_ok "remote web role"
check "doctor: scion conduit and artifacts after the resume" row_ok "scion conduit and artifacts"
check "doctor: no failed row after the resume" no_failed_row

say "lever up applies a config change, with no lever apply"
# upna <log> [args...]: `lever up --no-attach`, which runs the whole plan.
upna() { local log=$1; shift; (cd "$INST" && timeout 1800 "$LEVER" up --no-attach "$@" > "$log" 2>&1); }
CONTACT2=contact2@example.com
ppid0=$(cat "$INST/.lever-state/remote.pid" 2>/dev/null)
write_config "$IMAGE_LINE" "    - { login: $CONTACT2, tier: contact, agents: [$NAME] }"
upna "$WORK/up-config.log"; rc=$?
tail -4 "$WORK/up-config.log" | mask_secrets | sed 's/^/      | /'
checkx "up with an edited config succeeds ($rc)" '[ "$rc" = 0 ]'
check "up says the config changed since the last bring-up" grep -q "the config changed since the last bring-up" "$WORK/up-config.log"
checkx "up invited the new contact" 'python3 -c "import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))[\"users\"].get(sys.argv[2]) else 1)" "$INST/.lever-state/hub-identity.json" "$CONTACT2"'
checkx "up restarted the proxy on the new config" '[ "$ppid0" != "$(cat "$INST/.lever-state/remote.pid")" ]'
code=$(pcode "$CONTACT2" "http://127.0.0.1:$RP/lever/api/agents")
checkx "the new contact signs in through the proxy ($code)" '[ "$code" = 200 ] && amsg "$CONTACT2" | grep -qx -- "$NAME"'
write_config "$IMAGE_LINE"
upna "$WORK/up-config2.log"; rc=$?
checkx "up with the contact removed succeeds ($rc)" '[ "$rc" = 0 ]'
code=$(pcode "$CONTACT2" "http://127.0.0.1:$RP/lever/api/agents")
checkx "the removed contact is refused ($code)" '[ "$code" = 403 ]'
check "the manager still runs" running

say "a warm lever up changes nothing"
hpid0=$(G sh -c 'tr -cd 0-9 < ~/.scion/server.pid')
mstart0=$(X inspect -f '{{.State.StartedAt}}' "lever--$NAME")
ppid0=$(cat "$INST/.lever-state/remote.pid" 2>/dev/null)
t0=$SECONDS
upna "$WORK/up-warm.log"; rc=$?
echo "      | warm up took $((SECONDS - t0))s"
checkx "a warm up succeeds ($rc)" '[ "$rc" = 0 ]'
check "it skips the warm-up a finished one covers" grep -q "already loaded and warmed" "$WORK/up-warm.log"
checkx "it says nothing changed" '! grep -q "changed since the last bring-up" "$WORK/up-warm.log"'
checkx "the hub was not restarted" '[ "$hpid0" = "$(G sh -c "tr -cd 0-9 < ~/.scion/server.pid")" ]'
checkx "the manager container was not restarted" '[ "$mstart0" = "$(X inspect -f "{{.State.StartedAt}}" "lever--$NAME")" ]'
checkx "the proxy was kept" '[ "$ppid0" = "$(cat "$INST/.lever-state/remote.pid")" ]'

say "lever up --wait waits out a held lifecycle lock"
python3 -c 'import fcntl,sys,time; f=open(sys.argv[1],"a"); fcntl.flock(f,fcntl.LOCK_EX); open(sys.argv[2],"w").close(); time.sleep(15)' \
	"$INST/.lever-state/conversation.lock" "$WORK/held-wait" &
holder=$!
for _ in $(seq 300); do [ -e "$WORK/held-wait" ] && break; sleep 0.1; done
if [ ! -e "$WORK/held-wait" ]; then
	# Without the lock held, the checks below would test nothing.
	bad "the test's lock holder took the lifecycle lock within 30s (the --wait checks did not run)"
	kill "$holder" 2>/dev/null
	wait "$holder" 2>/dev/null
else
	upna "$WORK/up-locked.log"; rc=$?
	checkx "up under a held lock exits 6 at once ($rc)" '[ "$rc" = 6 ]'
	upna "$WORK/up-wait.log" --wait 3m; rc=$?
	wait "$holder" 2>/dev/null
	checkx "up --wait runs once the holder lets go ($rc)" '[ "$rc" = 0 ]'
	check "up --wait said what it waited for" grep -q "waiting up to 3m0s" "$WORK/up-wait.log"
fi

say "a stale hub pid file naming a live process, then lever up"
# After a guest reboot server.pid names the old hub's pid, and the pid
# sequence repeats, so a new process can hold it. A decoy holds it here.
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1 | tail -2)
checkx "the hub is down after stop --keep-vm" '! G curl -sf -m 5 -o /dev/null http://127.0.0.1:8080/healthz'
decoy=$(G sh -c 'nohup setsid sleep 1800 </dev/null >/dev/null 2>&1 & echo $! | tee ~/.scion/server.pid')
checkx "a decoy holds the pid server.pid names ($decoy)" 'G kill -0 "$decoy"'
upna "$WORK/up-decoy.log"; rc=$?
tail -4 "$WORK/up-decoy.log" | mask_secrets | sed 's/^/      | /'
checkx "up over the decoy succeeds ($rc)" '[ "$rc" = 0 ]'
hpid=$(G sh -c 'tr -cd 0-9 < ~/.scion/server.pid')
checkx "server.pid names a new hub, not the decoy ($hpid)" '[ -n "$hpid" ] && [ "$hpid" != "$decoy" ]'
check "the hub serves" G curl -sf -m 10 -o /dev/null http://127.0.0.1:8080/healthz
checkx "lever left the decoy alone" 'G kill -0 "$decoy"'
G kill "$decoy" 2>/dev/null
check "the manager runs after the up" running
say "a stale hub pid file naming a dead process, then lever up"
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1 | tail -2)
dead=$(G sh -c 'sleep 0 & p=$!; wait $p; echo $p | tee ~/.scion/server.pid')
upna "$WORK/up-dead.log"; rc=$?
checkx "up over a dead pid succeeds ($rc)" '[ "$rc" = 0 ]'
hpid=$(G sh -c 'tr -cd 0-9 < ~/.scion/server.pid')
checkx "server.pid names a new hub ($hpid, not $dead)" '[ -n "$hpid" ] && [ "$hpid" != "$dead" ]'
check "the hub serves after it" G curl -sf -m 10 -o /dev/null http://127.0.0.1:8080/healthz
check "the manager runs after it" running

say "lever conversation new on the running manager"
# P <args...>: podman in the guest, each argument passed as is (X joins them).
P() { G sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
# mgrrec <field>: the manager's hub record field (phase, or task from its
# applied config); "none" with no record.
mgrrec() {
	hubbody "/api/v1/agents?projectId=$PROJ" | python3 -c 'import json,sys
a = [x for x in json.load(sys.stdin).get("agents", []) if x.get("slug") == sys.argv[1]]
if not a: print("none"); sys.exit()
print(a[0].get("phase", "") if sys.argv[2] == "phase" else (a[0].get("appliedConfig") or {}).get("task", ""))' "$NAME" "$1"
}
# claude_up: a claude process runs in the manager's container.
# cmdlines: every process's command line in the manager's container, one per line.
cmdlines() { P exec "lever--$NAME" sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null; }
# claude_up: a claude process runs in the manager's container. Claude Code runs as
# claude, as node with claude-code's cli, or behind scion's shell wrapper.
# The list is read whole first: under pipefail, grep -q quitting at the first
# match (claude starts early) leaves limactl writing to a closed pipe, and its
# SIGPIPE failed the check with claude running.
claude_up() { local c; c=$(cmdlines) || :; grep -qE '(^|[/ ])claude( |$)|@anthropic-ai/claude-code/' <<<"$c"; }
# newest: the newest transcript in the manager's home (its claude session id).
newest() { P exec --user scion "lever--$NAME" sh -c 'ls -t /home/scion/.claude/projects/*/*.jsonl 2>/dev/null | grep -v stack-e2e-old | head -1' 2>/dev/null; }
P exec --user scion "lever--$NAME" sh -c 'mkdir -p /home/scion/.claude/projects/-workspace && echo stack-e2e-old > /home/scion/.claude/projects/-workspace/stack-e2e-old.jsonl'
before=$(newest)
echo "      | session before: ${before:-(no transcript)}"
# Held from outside lever: every change to the manager record is refused, and
# names nothing it changed.
python3 -c 'import fcntl,sys,time; f=open(sys.argv[1],"a"); fcntl.flock(f,fcntl.LOCK_EX); open(sys.argv[2],"w").close(); time.sleep(120)' \
	"$INST/.lever-state/conversation.lock" "$WORK/held" &
holder=$!
for _ in $(seq 50); do [ -e "$WORK/held" ] && break; sleep 0.1; done
(cd "$INST" && timeout 300 "$LEVER" conversation new > "$WORK/conv-locked.log" 2>&1); rc=$?
checkx "conversation new under a held lock exits 6 ($rc)" '[ "$rc" = 6 ]'
(cd "$INST" && timeout 300 "$LEVER" stop > "$WORK/stop-locked.log" 2>&1); rc=$?
checkx "lever stop under a held lock exits 6 ($rc)" '[ "$rc" = 6 ]'
kill "$holder" 2>/dev/null; wait "$holder" 2>/dev/null
check "the manager still runs after the refusals" running
MARK="stack-e2e-boot-$$"
echo "Manager for the stack e2e ($MARK). Do nothing unless asked." > "$INST/manager.md"
: > "$WORK/conv-samples"
(while [ ! -e "$WORK/conv-done" ]; do
	ph=$(mgrrec phase 2>/dev/null); cl=no; claude_up && cl=yes
	echo "${ph:-unknown} $cl" >> "$WORK/conv-samples"
done) &
sampler=$!
# The manager here never idles (its API key is fake, so every turn retries);
# the busy refusal itself is unit-tested.
# GOPROXY=off (T0305): `lever up` built scion and its web UI for this pin, so
# nothing here may ask the Go module proxy; a `go mod download` would fail.
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" conversation new --force > "$WORK/conv-new.log" 2>&1); conv_rc=$?
touch "$WORK/conv-done"; wait "$sampler"
tail -3 "$WORK/conv-new.log" | mask_secrets | sed 's/^/      | /'
echo "      | phases seen: $(awk '{print $1"/"$2}' "$WORK/conv-samples" | uniq | tr '\n' ' ')"
checkx "conversation new succeeds ($conv_rc)" '[ "$conv_rc" = 0 ]'
bid=$(sed -n 's/.*the old one is backup \([^ ]*\) (.*/\1/p' "$WORK/conv-new.log" | head -1)
checkx "it names a backup (${bid:-none})" '[ -n "$bid" ]'
checkx "the backup is listed" '(cd "$INST" && "$LEVER" conversation list 2>&1) | grep -q "^$bid"'
# Against an honest manager: the phase is the agent's own report to the hub.
checkx "the hub never read the manager stopped with claude running" '! grep -q "^stopped yes" "$WORK/conv-samples"'
check "the manager runs on its new conversation" running
checkx "the hub reads the manager running ($(mgrrec phase))" '[ "$(mgrrec phase)" = running ]'
# The hub reads running as soon as the container starts; claude follows.
for _ in $(seq 1 30); do claude_up && break; sleep 2; done
check "claude runs in the manager's container" claude_up
claude_up || { echo "      | processes in the manager's container:"; cmdlines | cut -c1-160 | sed 's/^/      |   /'; }
# T0312: claude's tool commands run under lever-toolshell, whose process limit
# leaves claude headroom. Here a "tool" under a limit 30 above the user's
# current task count starts 60 short sleeps: some forks must fail, and claude
# must still run. Every process stays inside the nested manager container.
check "the managed settings name lever-toolshell as the shell prefix" \
	P exec "lever--$NAME" grep -q '"CLAUDE_CODE_SHELL_PREFIX": "/usr/local/libexec/lever-toolshell"' /etc/claude-code/managed-settings.json
# dash starts the sleeps, so a failed fork ends the loop at once (bash would
# retry it for seconds); the survivors are counted from /proc and killed.
headroom_script=$(cat <<'EOS'
n=$(grep -l "^Uid:[[:space:]]*1000[[:space:]]" /proc/[0-9]*/task/*/status 2>/dev/null | wc -l)
echo $((n + 30 + 256)) > /tmp/lever-e2e-pids.max
LEVER_TOOLSHELL_PIDS_MAX=/tmp/lever-e2e-pids.max /usr/local/libexec/lever-toolshell 'sh -c "for i in \$(seq 60); do sleep 37 & done"' >/dev/null 2>&1
pids=
for d in /proc/[0-9]*; do
	[ "$(tr '\000' ' ' < "$d/cmdline" 2>/dev/null)" = "sleep 37 " ] && pids="$pids ${d#/proc/}"
done
set -- $pids
echo "started=$#"
[ $# -gt 0 ] && kill $pids
EOS
)
headroom=$(P exec --user scion "lever--$NAME" bash -c "$headroom_script" 2>/dev/null | tail -1)
echo "      | tool under the headroom limit: ${headroom:-(no output)}"
started=${headroom#started=}
checkx "a tool past its process limit could not start all 60 ($started)" '[ -n "$started" ] && [ "$started" -gt 0 ] && [ "$started" -lt 60 ]'
check "claude still runs after the tool hit its limit" claude_up
# Claude Code really runs its children through the prefix: the stdio MCP
# server it started (lever-agent serve-capability) carries the limit and the
# OOM score.
mcp_limits=$(P exec --user scion "lever--$NAME" sh -c '
for d in /proc/[0-9]*; do
	case "$(tr "\000" " " < "$d/cmdline" 2>/dev/null)" in lever-agent\ serve-capability*|*/lever-agent\ serve-capability*)
		lim=$(sed -n "s/^Max processes  *\([0-9][0-9]*\) .*/\1/p" "$d/limits"); adj=$(cat "$d/oom_score_adj")
		echo "$lim $adj $(($(cat /sys/fs/cgroup/pids.max) - 256))"; exit ;;
	esac
done' 2>/dev/null)
echo "      | serve-capability: max processes, oom_score_adj, pids.max-256: ${mcp_limits:-(not found)}"
read -r mcp_lim mcp_adj mcp_want <<<"${mcp_limits:-}"
checkx "claude's stdio MCP server runs under lever-toolshell (${mcp_lim:-?} = ${mcp_want:-?}, oom ${mcp_adj:-?})" '[ -n "${mcp_want:-}" ] && [ "$mcp_lim" = "$mcp_want" ] && [ "$mcp_adj" = 500 ]'
after=$(newest)
echo "      | session after: ${after:-(no transcript)}"
checkx "a new claude session" '[ -n "$after" ] && [ "$after" != "$before" ]'
checkx "the old transcript stays in the home" 'P exec --user scion "lever--$NAME" test -s /home/scion/.claude/projects/-workspace/stack-e2e-old.jsonl'
checkx "the new session got the current boot prompt" 'P exec "lever--$NAME" sh -c "cat /proc/[0-9]*/cmdline 2>/dev/null" | tr "\000" " " | grep -q "$MARK"'
checkx "the hub stores the current boot prompt as the record's task" 'mgrrec task | grep -q "$MARK"'
doctor_run
printf '%s\n' "$doctor_out" | grep -E '^(✗|!) ' | mask_secrets | sed 's/^/      | /'
check "doctor: manager agent after the new conversation" manager_ok
check "doctor: no failed row after the new conversation" no_failed_row

say "a halted manager comes back with its conversation (T0544)"
# A transcript only this conversation holds; `lever conversation new` above
# moved the older ones into a backup.
HMARK="stack-e2e-halted-$$"
P exec --user scion "lever--$NAME" sh -c "mkdir -p /home/scion/.claude/projects/-workspace && echo '{\"marker\":\"$HMARK\"}' > /home/scion/.claude/projects/-workspace/$HMARK.jsonl"
checkx "the marker transcript is in the manager's home" 'P exec --user scion "lever--$NAME" test -s "/home/scion/.claude/projects/-workspace/$HMARK.jsonl"'
# A missing container is one of the ways the platform ends a run: the hub
# records the manager halted, as after an OOM kill. SIGKILL first, so
# nothing in the container reports a stop (podman rm alone sends SIGTERM,
# and sciontool records the manager stopped); then the hub sees no
# container for scion's missing-agent grace (3 minutes) and halts it.
G sh -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); podman kill -s KILL "$1" && podman rm -f "$1"' _ "lever--$NAME" > /dev/null 2>&1
for _ in $(seq 1 180); do [ "$(mgrrec phase)" = halted ] && break; sleep 2; done
checkx "the hub reads the manager halted ($(mgrrec phase))" '[ "$(mgrrec phase)" = halted ]'
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-halted.log" 2>&1); rc=$?
tail -4 "$WORK/up-halted.log" | mask_secrets | sed 's/^/      | /'
checkx "lever up over the halted manager succeeds ($rc)" '[ "$rc" = 0 ]'
checkx "it says it restores the conversation" 'grep -q "lever then restores its conversation" "$WORK/up-halted.log"'
check "the manager runs after it" running
checkx "the hub reads the manager running ($(mgrrec phase))" '[ "$(mgrrec phase)" = running ]'
checkx "the halted conversation's transcript is back in place" 'P exec --user scion "lever--$NAME" grep -q "$HMARK" "/home/scion/.claude/projects/-workspace/$HMARK.jsonl"'
checkx "a backup of it is listed" '(cd "$INST" && "$LEVER" conversation list 2>&1) | grep -q "halted"'

say "the subscription token stays on the host (broker.oauth_token_file, T2012)"
# The instance switches its /llm credential from a Console key to a
# subscription token, with a fake upstream on the host: the manager's next
# turn must reach it with the token as the bearer and the OAuth beta, and
# the token must be in no byte of the jail.
(cd "$REPO_ROOT" && go build -o "$WORK/bin/fakeupstream" ./tools/test/fakeupstream) || bad "build the fake upstream"
FP=$(pick)
"$WORK/bin/fakeupstream" -addr "127.0.0.1:$FP" -log "$WORK/fake-up.log" > /dev/null 2>&1 &
FAKE_UP=$!
OTOK="sk-ant-oat01-FAKE-stack-$$"
(umask 077 && printf '%s' "$OTOK" > "$INST/oauth-token")
python3 - "$INST/lever.yaml" "$FP" <<'PY'
import sys
p, port = sys.argv[1], sys.argv[2]
s = open(p).read()
s = s.replace("  api_key_file: console-api-key\n", "  oauth_token_file: oauth-token\n  llm_upstream: http://127.0.0.1:%s\n" % port, 1)
open(p, "w").write(s)
PY
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-oauth.log" 2>&1); rc=$?
tail -2 "$WORK/up-oauth.log" | mask_secrets | sed 's/^/      | /'
checkx "lever up applies oauth_token_file ($rc)" '[ "$rc" = 0 ]'
curl -s -o /dev/null -w "      | fake upstream answers: %{http_code}\n" "http://127.0.0.1:$FP/" && : > "$WORK/fake-up.log"
# One call as Claude Code makes it: the manager's own capability and base
# URL (the in-container gateway to the broker's /llm), read from its
# settings.json inside the container and never printed. A turn of the
# manager's Claude Code is not relied on: after the earlier fake-key 401 it
# may not call again.
P exec --user scion "lever--$NAME" python3 -c '
import json, urllib.request
env = json.load(open("/home/scion/.claude/settings.json"))["env"]
req = urllib.request.Request(env["ANTHROPIC_BASE_URL"].rstrip("/") + "/v1/messages?beta=true", method="POST",
    data=b"{\"model\":\"claude-x\",\"max_tokens\":1,\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}]}",
    headers={"Authorization": "Bearer " + env["ANTHROPIC_AUTH_TOKEN"], "Content-Type": "application/json",
             "anthropic-version": "2023-06-01", "anthropic-beta": "e2e-agent-beta", "Cookie": "planted=1"})
r = urllib.request.urlopen(req, timeout=60)
print("      | the call through /llm answered", r.status)
' 2>&1 | tail -1
for _ in $(seq 1 30); do grep -q "Bearer $OTOK" "$WORK/fake-up.log" 2>/dev/null && break; sleep 2; done
if ! grep -q "Bearer $OTOK" "$WORK/fake-up.log" 2>/dev/null; then
	echo "      | (diagnostics) up:"; tail -6 "$WORK/up-oauth.log" | mask_secrets | sed 's/^/      |   /'
	echo "      | (diagnostics) fake upstream log: $(wc -l < "$WORK/fake-up.log" 2>/dev/null) lines"
	echo "      | (diagnostics) the broker's last /llm audit lines:"
	grep '"kind":"llm"\|llm' "$INST/.lever-state/broker.log" 2>/dev/null | tail -6 | sed "s/$OTOK/<token>/g" | cut -c1-300 | sed 's/^/      |   /'
	echo "      | (diagnostics) manager: $(mgrrec phase); $(P exec "lever--$NAME" sh -c 'tail -c 600 /home/scion/.scion/agent.log 2>/dev/null' | tr '\n' ' ' | sed "s/$OTOK/<token>/g" | cut -c1-500)"
fi
oline=$(grep "Bearer $OTOK" "$WORK/fake-up.log" | tail -1)
echo "      | upstream: $(printf '%s' "$oline" | sed "s/$OTOK/<the fake token>/")" | cut -c1-260
checkx "the upstream got the subscription token as the bearer" '[ -n "$oline" ]'
checkx "with the OAuth beta, after the agent's own" '[[ "$oline" == *"e2e-agent-beta,oauth-2025-04-20"* ]]'
checkx "and no x-api-key" '[[ "$oline" == *"x-api-key=\"\""* ]]'
checkx "the token is in no file of the manager's home" '[ "$(P exec --user scion "lever--$NAME" sh -c "grep -rl -- \"$OTOK\" /home/scion 2>/dev/null | wc -l")" = 0 ]'
checkx "the token is in no environment variable of the manager" '[ "$(P exec "lever--$NAME" sh -c "env | grep -c -- \"$OTOK\"")" = 0 ]'
checkx "the token is no hub secret" '! hubbody "/api/v1/secrets" | grep -q -- "$OTOK"'
# The worker on the same instance: it starts with no model credential.
mgr agent resume worker | tail -1 | sed 's/^/      | /'
checkx "the worker runs after the switch" 'waitfor 60 "X ps --format {{.Names}} | grep -qx lever--worker"'
checkx "no env file is left in the guest after its start" '[ "$(G sh -c "ls /run/user/\$(id -u)/lever/env/ 2>/dev/null | wc -l")" = 0 ]'
penv=$(WK sh -c 'tr "\000" "\n" < /proc/1/environ | cut -d= -f1' 2>/dev/null || :)
checkx "PID 1's environment names no model credential" 'printf "%s\n" "$penv" | grep -qx HOME && ! printf "%s\n" "$penv" | grep -q -e "^ANTHROPIC_API_KEY$" -e "^CLAUDE_CODE_OAUTH_TOKEN$"'
checkx "the token is in no file of the worker's home" '[ "$(WK sh -c "grep -rl -- \"$OTOK\" /home/scion 2>/dev/null | wc -l")" = 0 ]'
checkx "the token is in no host log or record" '! grep -qs -- "$OTOK" "$INST/.lever-state/broker.log" "$WORK/up.log" "$WORK/up-oauth.log" "$INST/.lever-state/runtime/agents.json"'
kill "$FAKE_UP" 2>/dev/null

say "teardown"
(cd "$INST" && "$LEVER" destroy 2>&1 | tail -1)
if limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$VM"; then bad "VM $VM still present after destroy"; else ok "VM torn down"; fi

say "legacy migration: the first lever up moves the agents off scion"
# A second instance, brought up by the last lever that ran the manager and
# workers on scion, with a worker holding a marker transcript and suspended
# and the manager running with one; then lever up with this lever, refused
# while the manager runs, lever stop, lever up killed once during
# migrate-agents, and once more to finish.
if [ -z "${LEGACY_LEVER:-}" ]; then
	echo "$(ts)   SKIP: legacy migration (set LEGACY_LEVER to the last lever that ran workers on scion)"
else
	LGNAME="${NAME%e2e}lge2e"
	LG_VM="lever-$LGNAME"
	LG="$WORK/lg"
	limactl delete --force "$LG_VM" >/dev/null 2>&1
	mkdir -p "$LG/workspace" "$LG/workers/worker"
	touch "$LG/workspace/.gitkeep" "$LG/workers/worker/.gitkeep"
	cp "$INST/manager.md" "$INST/console-api-key" "$LG/" && chmod 600 "$LG/console-api-key"
	ln -f "$INST/img.tar" "$LG/img.tar" 2>/dev/null || cp "$INST/img.tar" "$LG/img.tar" || bad "copying the image archive"
	LJP=$(pick); LAP=$(pick)
	while [ "$LAP" = "$LJP" ]; do LAP=$(pick); done
	cat > "$LG/lever.yaml" <<EOF
name: $LGNAME
scion:
  version: $SCION_VERSION
backend: lima
cpus: 4
memory: ${STACK_MEMORY:-6GiB}
egress: open
tree: workspace
manager:
  image: $IMAGE
  image_tar: img.tar
  prompt_file: manager.md
  allow_ports: []
workers:
  - name: worker
    dir: workers/worker
    obtain: []
broker:
  jail_port: $LJP
  admin_port: $LAP
  llm_auth: api-key
  api_key_file: console-api-key
EOF
	LGG() { limactl shell --workdir / "$LG_VM" -- "$@"; }
	# LP <args...>: podman in the legacy guest, each argument passed as is.
	LP() { LGG sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
	lgup() { local log=$1; shift; (cd "$LG" && timeout 3600 "$@" apply > "$log" 2>&1); }
	LMARK="stack-e2e-legacy-$$"
	# A transcript claude --continue can load, and the harness counts (a
	# user message with its uuid, in a file named <session id>.jsonl, the
	# id a UUID; the harness does not compare the line's sessionId with the
	# name, but it matches here as claude writes it): a file it cannot
	# load starts the worker fresh instead.
	LSID=$(python3 -c 'import uuid; print(uuid.uuid4())')
	LTR="/home/scion/.claude/projects/-workspace/$LSID.jsonl"
	LLINE=$(python3 -c 'import json,sys,uuid; print(json.dumps({"parentUuid": None, "isSidechain": False, "userType": "external", "cwd": "/workspace", "sessionId": sys.argv[1], "version": "2.1.322", "type": "user", "message": {"role": "user", "content": sys.argv[2]}, "uuid": str(uuid.uuid4()), "timestamp": "2026-01-01T00:00:00.000Z"}))' "$LSID" "$LMARK")
	NEWH='~/.lever/agents/lever/worker/home'
	NEWMH="~/.lever/agents/lever/$LGNAME/home"
	MMARK="stack-e2e-legacy-mgr-$$"
	MSID=$(python3 -c 'import uuid; print(uuid.uuid4())')
	MTR="/home/scion/.claude/projects/-workspace/$MSID.jsonl"
	MLINE=$(python3 -c 'import json,sys,uuid; print(json.dumps({"parentUuid": None, "isSidechain": False, "userType": "external", "cwd": "/workspace", "sessionId": sys.argv[1], "version": "2.1.322", "type": "user", "message": {"role": "user", "content": sys.argv[2]}, "uuid": str(uuid.uuid4()), "timestamp": "2026-01-01T00:00:00.000Z"}))' "$MSID" "$MMARK")
	(cd "$LG" && "$LEGACY_LEVER" init >/dev/null 2>&1)
	lgup "$WORK/lg-up0.log" "$LEGACY_LEVER"; rc=$?
	tail -3 "$WORK/lg-up0.log" | mask_secrets | sed 's/^/      | /'
	checkx "the legacy lever brings the instance up ($rc)" '[ "$rc" = 0 ]'
	(cd "$LG" && timeout 900 "$LEGACY_LEVER" worker start worker > "$WORK/lg-start.log" 2>&1)
	checkx "the legacy lever runs the worker on scion" 'LP ps --format "{{.Names}}" | grep -qx lever--worker'
	LP exec --user scion lever--worker sh -c 'mkdir -p "${1%/*}" && printf "%s\n" "$2" > "$1"' _ "$LTR" "$LLINE"
	(cd "$LG" && timeout 900 "$LEGACY_LEVER" worker suspend worker > "$WORK/lg-suspend.log" 2>&1)
	OLD=$(LGG sh -c 'ls -d ~/.scion/project-configs/*/.scion/agents/worker/home 2>/dev/null' | head -1)
	echo "      | scion's home of the worker: ${OLD:-(none)}"
	checkx "scion's home holds the marker transcript" '[ -n "$OLD" ] && LGG grep -q "$LMARK" "$OLD/.claude/projects/-workspace/$LSID.jsonl"'
	checkx "and the worker's hub token directory" 'LGG test -d "$OLD/.scion"'
	# The manager runs on scion, with a marker transcript in its home.
	checkx "the legacy lever runs the manager on scion" 'LP ps --format "{{.Names}}" | grep -qx "lever--$LGNAME"'
	LP exec --user scion "lever--$LGNAME" sh -c 'mkdir -p "${1%/*}" && printf "%s\n" "$2" > "$1"' _ "$MTR" "$MLINE"
	OLDM=$(LGG sh -c "ls -d ~/.scion/project-configs/*/.scion/agents/$LGNAME/home 2>/dev/null" | head -1)
	echo "      | scion's home of the manager: ${OLDM:-(none)}"
	checkx "scion's home of the manager holds the marker transcript" '[ -n "$OLDM" ] && LGG grep -q "$MMARK" "$OLDM/.claude/projects/-workspace/$MSID.jsonl"'
	checkx "and the manager's hub token directory" 'LGG test -d "$OLDM/.scion"'

	# The manager runs in a container with the old pasta drop-in (its
	# loopback mapping), so this lever's first up refuses to change the
	# drop-in and names the fix; this lever's stop powers the jail off, which
	# ends every container. The killed manager's hub phase is not stopped, so
	# the move below still continues its conversation.
	(cd "$LG" && timeout 900 "$LEVER" apply > "$WORK/lg-refused.log" 2>&1); rc=$?
	tail -2 "$WORK/lg-refused.log" | mask_secrets | sed 's/^/      | /'
	checkx "this lever's first up refuses the drop-in change while the manager runs ($rc)" '[ "$rc" != 0 ] && grep -q "run \`lever stop\`, then \`lever up\`" "$WORK/lg-refused.log"'
	checkx "and moved nothing" '! grep -q "off scion (" "$WORK/lg-refused.log"'
	(cd "$LG" && timeout 900 "$LEVER" stop > "$WORK/lg-stop.log" 2>&1); rc=$?
	tail -2 "$WORK/lg-stop.log" | mask_secrets | sed 's/^/      | /'
	checkx "this lever's stop powers the legacy jail off ($rc)" '[ "$rc" = 0 ] && [ "$(limactl list --format "{{.Status}}" "$LG_VM" 2>/dev/null)" = Stopped ]'

	# Killed once during migrate-agents: the next up must finish the move.
	# lever itself, not a wrapper: with timeout or a subshell between, the
	# kill ends the wrapper and the next up races the interrupted lever's
	# cleanup, which still holds the lifecycle lock (exit 6).
	(cd "$LG" && exec "$LEVER" apply > "$WORK/lg-up1.log" 2>&1) &
	upid=$!
	for _ in $(seq 1 1800); do grep -q "migrate-agents" "$WORK/lg-up1.log" 2>/dev/null && break; kill -0 "$upid" 2>/dev/null || break; sleep 1; done
	sleep 2
	kill -TERM "$upid" 2>/dev/null
	# One SIGTERM fails the step in flight and runs its cleanup; wait for
	# lever to exit, so the next up does not find the lock held.
	for _ in $(seq 1 300); do kill -0 "$upid" 2>/dev/null || break; sleep 1; done
	if kill -0 "$upid" 2>/dev/null; then
		bad "the interrupted up exits within 300s of its SIGTERM"
		kill -KILL "$upid" 2>/dev/null
	fi
	wait "$upid" 2>/dev/null
	echo "      | the interrupted up: $(grep -c 'moved worker off scion' "$WORK/lg-up1.log") move line(s)"
	# Where the kill landed, from the state it left: the next up must finish
	# from any of them, and the log says which one this run tested.
	if python3 -c 'import json,sys; f=json.load(open(sys.argv[1])); sys.exit(0 if any(a["name"] == "worker" for a in f.get("agents") or []) else 1)' "$LG/.lever-state/runtime/agents.json" 2>/dev/null; then
		lgcase="after the record was written (the hub delete done or not)"
	elif LGG sh -c "test -d $NEWH" 2>/dev/null; then
		lgcase="after the home moved, before the record"
	else
		lgcase="before the home moved"
	fi
	echo "      | the kill landed $lgcase"
	if python3 -c 'import json,sys; f=json.load(open(sys.argv[1])); sys.exit(0 if any(a.get("kind") == "manager" for a in f.get("agents") or []) else 1)' "$LG/.lever-state/runtime/agents.json" 2>/dev/null; then
		echo "      | for the manager: after its record was written"
	elif LGG sh -c "test -d $NEWMH" 2>/dev/null; then
		echo "      | for the manager: after its home moved, before the record"
	else
		echo "      | for the manager: before its home moved"
	fi
	lgup "$WORK/lg-up2.log" "$LEVER"; rc=$?
	tail -4 "$WORK/lg-up2.log" | mask_secrets | sed 's/^/      | /'
	checkx "lever up with this lever finishes the move ($rc)" '[ "$rc" = 0 ]'
	checkx "an up log names the worker as moved, with a backup id" 'cat "$WORK/lg-up1.log" "$WORK/lg-up2.log" | grep -q "moved worker off scion (conversation backed up as "'
	checkx "the home is at the new path with the marker" 'LGG sh -c "grep -q $LMARK $NEWH/.claude/projects/-workspace/$LSID.jsonl"'
	checkx "scion's old path is gone" '! LGG test -e "$OLD"'
	checkx "the moved home holds no .scion (hub token, scion's secrets)" '! LGG sh -c "test -e $NEWH/.scion"'
	checkx "no container of the worker is left (it stays suspended)" '! LP ps -a --format "{{.Names}}" | grep -qx lever--worker'
	checkx "the runtime file reads the gate done, the worker suspended and continue" \
		'python3 -c "import json,sys; f=json.load(open(sys.argv[1])); a={r[\"name\"]: r for r in f[\"agents\"]}; w=a[\"worker\"]; sys.exit(0 if f[\"migration\"] == \"done\" and w[\"desired\"] == \"suspended\" and w[\"next_start\"] == \"continue\" else 1)" "$LG/.lever-state/runtime/agents.json"'
	checkx "a conversation backup of the worker is on the host" '[ -n "$(ls -A "$LG/.lever-state/agent-conversations/worker" 2>/dev/null)" ]'
	lg_doctor=$(cd "$LG" && timeout 900 "$LEVER" doctor 2>&1)
	r=$(printf '%s\n' "$lg_doctor" | grep -E "^(✓|✗|!|-) the hub holds no agent" | head -1)
	echo "      | ${r:-(no row)}" | cut -c1-300
	checkx "doctor: the hub holds no agent, the manager's included" '[[ "$r" == ✓* ]]'
	r=$(printf '%s\n' "$lg_doctor" | grep -E "^(✓|✗|!|-) manager agent" | head -1)
	echo "      | ${r:-(no row)}" | cut -c1-300
	checkx "doctor: the manager row reads the record (running)" '[[ "$r" == ✓* ]]'
	checkx "doctor: no agent hub tokens row" '! printf "%s\n" "$lg_doctor" | grep -q "agent hub tokens"'
	# The manager: moved, recorded, and resumed on its conversation by the
	# same up's start-manager.
	checkx "an up log names the manager as moved, with a backup id" 'cat "$WORK/lg-up1.log" "$WORK/lg-up2.log" | grep -q "moved manager \"$LGNAME\" off scion (conversation backed up as "'
	checkx "the manager's home is at the new path with the marker" 'LGG sh -c "grep -q $MMARK $NEWMH/.claude/projects/-workspace/$MSID.jsonl"'
	checkx "scion's old path of the manager is gone" '! LGG test -e "$OLDM"'
	checkx "the manager's moved home holds no .scion (its hub token)" '! LGG sh -c "test -e $NEWMH/.scion"'
	checkx "the runtime file holds the manager's record: kind manager, workspace ." \
		'python3 -c "import json,sys; f=json.load(open(sys.argv[1])); m=[r for r in f[\"agents\"] if r[\"name\"] == sys.argv[2]]; sys.exit(0 if len(m) == 1 and m[0][\"kind\"] == \"manager\" and m[0][\"workspace\"] == \".\" else 1)" "$LG/.lever-state/runtime/agents.json" "$LGNAME"'
	checkx "a conversation backup of the manager is on the host" '[ -n "$(ls -A "$LG/.lever-state/conversations" 2>/dev/null)" ]'
	checkx "the tree holds no enrolment ticket" '! test -e "$LG/workspace/.lever/bootstrap.json"'
	checkx "the manager runs on podman" 'LP ps --format "{{.Names}} {{.Labels}}" | grep "^lever--$LGNAME " | grep -q "lever.agent:$LGNAME"'
	checkx "PID 1 in the manager is lever-agent" '[ "$(LP exec "lever--$LGNAME" cat /proc/1/comm)" = lever-agent ]'
	checkx "the manager continues its session (claude --continue)" 'LP exec "lever--$LGNAME" sh -c "cat /proc/[0-9]*/cmdline 2>/dev/null | tr \"\\000\" \" \"" | grep -q -- "--continue"'
	checkx "the manager's marker transcript is still there" 'LP exec --user scion "lever--$LGNAME" grep -q "$MMARK" "$MTR"'
	checkx "the manager's home has no .scion" '! LP exec --user scion "lever--$LGNAME" test -e /home/scion/.scion'
	mpenv=$(LP exec "lever--$LGNAME" sh -c 'tr "\000" "\n" < /proc/1/environ | cut -d= -f1' 2>/dev/null || :)
	checkx "PID 1's environment in the manager has no SCION_ name (names only)" 'printf "%s\n" "$mpenv" | grep -qx HOME && ! printf "%s\n" "$mpenv" | grep -q "^SCION_"'
	checkx "the manager's first start removed scion's hooks from settings.json" '! LP exec --user scion "lever--$LGNAME" grep -q sciontool /home/scion/.claude/settings.json'
	checkx "and scion's skills" '! LP exec --user scion "lever--$LGNAME" test -e /home/scion/.claude/skills/scion-messaging'
	lgsince=$(LGG date +%s)
	(cd "$LG" && timeout 900 "$LEVER" worker resume worker > "$WORK/lg-resume.log" 2>&1); rc=$?
	tail -2 "$WORK/lg-resume.log" | sed 's/^/      | /'
	if [ "$rc" != 0 ]; then
		# lever removes a container that died at its start, so its log is
		# read from the journal (since the resume: scion's container had the
		# same name) when podman has none.
		echo "      | the worker's container log:"
		LGG sh -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); podman logs --tail 40 lever--worker 2>/dev/null || journalctl --user -q -o cat -n 40 --since "@$1" CONTAINER_NAME=lever--worker 2>&1' _ "$lgsince" |
			grep -v '^[[:space:]]*$' | mask_secrets | cut -c1-400 | sed 's/^/      |   /'
	fi
	checkx "the worker resumes on podman ($rc)" '[ "$rc" = 0 ] && LP ps --format "{{.Names}}" | grep -qx lever--worker'
	checkx "PID 1 in it is lever-agent" '[ "$(LP exec lever--worker cat /proc/1/comm)" = lever-agent ]'
	# --continue on claude's own command line, one process a line.
	lgcontinued() { LP exec --user scion lever--worker sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null | grep -E "(^|[/ ])claude " | grep -q -- "--continue"; }
	checkx "it continues the session (claude --continue)" 'lgcontinued'
	checkx "the marker transcript is still there" 'LP exec --user scion lever--worker grep -q "$LMARK" "$LTR"'
	checkx "the worker's settings.json is there" 'LP exec --user scion lever--worker test -s /home/scion/.claude/settings.json'
	checkx "the first start removed scion's hooks from settings.json" '! LP exec --user scion lever--worker grep -q sciontool /home/scion/.claude/settings.json'
	checkx "and scion's skills" '! LP exec --user scion lever--worker test -e /home/scion/.claude/skills/scion-messaging'
	lgup "$WORK/lg-up3.log" "$LEVER"; rc=$?
	checkx "a second lever up succeeds ($rc)" '[ "$rc" = 0 ]'
	checkx "and has nothing to move" '! grep -q "off scion (" "$WORK/lg-up3.log"'
	(cd "$LG" && "$LEVER" destroy 2>&1 | tail -1)
	if limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$LG_VM"; then bad "VM $LG_VM still present after destroy"; else ok "legacy VM torn down"; fi
fi

end_phase
printf '\nphase times:\n%s' "$phase_times"
if [ "$fail" = 0 ]; then echo "stack e2e: PASS"; else echo "stack e2e: FAIL"; fi
exit "$fail"
