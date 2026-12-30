#!/usr/bin/env bash
# Live Lima e2e of the whole stack: a real `lever up` with the agent image,
# the manager and three workers on Lever's own podman runtime (lever-agent
# init as PID 1, the manager's mounts, delivery into the pane, the
# lifecycle, status reports, a crash), messages both ways, rooms (who may
# message whom), web chat on lever's message store, remote access for an
# operator and a contact, the broker fence, agents spawned from a template
# and destroyed (operator and manager), command runs (kind: command: the
# result from podman, the output, the refusals), `lever stop` and a resume, `lever
# up` applying a config change, a warm `lever up`, `lever up --wait` under a
# held lock, `lever conversation new`, a killed manager coming back on its
# conversation, `lever up --fresh`, `lever attach`, the subscription token on
# the host, a record of an older lever that had it in the container,
# nested virtualization (when the host has it), the upgrade of a Lever 1.x
# instance with lever-upgrade-1x, and doctor. `make test-lima-e2e` covers
# the jail and the broker alone.
#
# Needs: Lima >= 2.0, Go, perl, python3. The agent image comes from IMAGE_TAR (a
# docker archive holding $IMAGE:<arch>) or, without it, is built inside the
# guest from image/lever-agent and image/lever-claude (the guest then needs to
# reach Debian, npm and Docker Hub).
#
# Env: IMAGE_TAR, IMAGE (default lever.local/lever-claude), SAVE_IMAGE_TAR
# (copy the archive lever loaded there), IMAGE_CACHE (an
# archive path: reuse the archive an earlier run saved there when the key file
# beside it matches this tree's in-jail fingerprint, image files, arch and
# image, else build the image and save it there), LEVER (default
# ~/.local/bin/lever), STACK_NAME (default stacke2e; must end in e2e),
# STACK_MEMORY (the VM's memory, default 6GiB), KEEP=1 (leave the VM for
# inspection), LEGACY_LEVER and LEGACY_IMAGE_TAR (a Lever 1.x binary and an
# archive of its agent image, LEGACY_IMAGE default lever.local/lever-claude-slim,
# LEGACY_SCION_VERSION its engine pin: run the upgrade section in a second
# instance, after the first is torn down; unset, that section is one SKIP
# line), STACK_FOCUS=1 (run only the bring-up, the rooms and stage 4
# sections, doctor, teardown and the upgrade section: for working on those; a
# full run is the default), E2E_ONLY=<extended regex> (run the bring-up,
# teardown and only the sections whose title matches it, e.g.
# E2E_ONLY='manager, worker and messages|upgrade from 1.x': for re-running
# failed sections; a skipped section still defines its top-level helper
# functions, but its other state is not made, so name the sections a matching
# one needs).
set -uo pipefail
FOCUS="${STACK_FOCUS:-0}"

REPO_ROOT="${E2E_REPO_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
S4="${E2E_S4:-$REPO_ROOT/tools/test/lima-stack-e2e-s4.sh}"
if [ -n "${E2E_ONLY:-}" ] && [ -z "${E2E_FILTER_DIR:-}" ]; then
	# Write copies of this script and the stage 4 sections with the
	# sections that do not match left out, then run the copy.
	E2E_FILTER_DIR="$(mktemp -d /tmp/lsf.XXXXXX)"
	# Kept always: the bring-up, teardown, the lines that open and close a
	# FOCUS block (with a no-op, so an emptied block still parses), sources,
	# and the tail from end_phase. In a skipped section only top-level
	# function definitions are kept.
	only_filter() {
		awk -v re="$E2E_ONLY" '
		BEGIN { keep = 1; infn = 0 }
		/^say "/ {
			t = $0; sub(/^say "/, "", t); sub(/"$/, "", t)
			keep = (t ~ /^(build \(|clean slate$|lever up$|teardown$)/ || t ~ re)
			if (!keep) print "echo \"$(ts)   SKIP: " t " (E2E_ONLY)\""
		}
		/^if \[ "\$FOCUS" = 0 \]; then$/ { print; print ":"; next }
		/^fi # FOCUS$/ || /^source / { print; next }
		/^end_phase$/ { keep = 1 }
		keep { print; next }
		infn { print; if ($0 ~ /^}$/) infn = 0; next }
		/^[A-Za-z_][A-Za-z0-9_]*\(\) *\{/ { print; if ($0 ~ /\{ *$/) infn = 1; next }
		' "$1"
	}
	only_filter "$0" > "$E2E_FILTER_DIR/stack.sh"
	only_filter "$S4" > "$E2E_FILTER_DIR/s4.sh"
	E2E_REPO_ROOT="$REPO_ROOT" E2E_S4="$E2E_FILTER_DIR/s4.sh" E2E_FILTER_DIR="$E2E_FILTER_DIR" bash "$E2E_FILTER_DIR/stack.sh"
	rc=$?
	rm -rf "$E2E_FILTER_DIR"
	exit $rc
fi
# Not NAME: an operator's shell may hold a NAME for a real instance, whose VM
# this run would delete.
NAME="${STACK_NAME:-stacke2e}"
case $NAME in
*e2e) ;;
*) echo "STACK_NAME=$NAME: the name must end in e2e (this run deletes the VM lever-<name>)"; exit 2 ;;
esac
VM="lever-${NAME}"
LEVER="${LEVER:-$HOME/.local/bin/lever}"
IMAGE="${IMAGE:-lever.local/lever-claude}"
# AGENT_IMAGE is the name agents run $IMAGE under (internal/imageref.Agent).
AGENT_NAME="${IMAGE#lever.local/}"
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
	[ -n "${NV_VM:-}" ] && limactl delete --force "$NV_VM" >/dev/null 2>&1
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

say "build (lever $LEVER_VERSION, jail ABI $JAIL_ABI, $ARCH)"
echo "lever: $("$LEVER" version 2>&1 | head -1)"
mkdir -p "$WORK/bin"
(cd "$REPO_ROOT" && GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$WORK/bin/lever-agent" ./cmd/lever-agent) || exit 1
export LEVER_AGENT_BIN="$WORK/bin/lever-agent"

mkdir -p "$INST/workspace" "$INST/workers/worker" "$INST/workers/worker2" "$INST/workers/worker3" \
	"$INST/workspace/protected" "$INST/workspace/protected2" "$INST/workspace/free" "$INST/workspace/shared/ref" \
	"$INST/workspace/caches/gate"
echo "stack e2e protected" > "$INST/workspace/protected/kept.txt"
# The gate template's cache: filled here, on the host, as an operator's
# trusted job would; read-only to every run and to the manager.
echo "stack e2e cache" > "$INST/workspace/caches/gate/cached.txt"
echo "stack e2e protected2" > "$INST/workspace/protected2/kept.txt"
echo "stack e2e reference" > "$INST/workspace/shared/ref/ref.txt"
touch "$INST/workspace/.gitkeep" "$INST/workers/worker/.gitkeep" "$INST/workers/worker2/.gitkeep" "$INST/workers/worker3/.gitkeep"
echo "Manager for the stack e2e. Do nothing unless asked." > "$INST/manager.md"
printf 'sk-ant-FAKE-stack-%s' "$$" > "$INST/console-api-key"; chmod 600 "$INST/console-api-key"
# write_config <image_tar line> [extra allowed_users lines]: lever loads the
# image from a docker archive, since the host may have no docker.
# Rooms: worker and worker2 share the room pair, which every session agent
# joins; core holds the manager, worker, worker2 and the operator; crew holds
# worker, worker2 and the contact (on remote.room_contacts; its agents: are
# the manager and worker, so worker2 is outside them); worker3 is in no
# configured room. PAIR=0 writes the config without these rooms, BROKER_EXTRA
# adds lines under broker:, RCON is room_contacts (unset: the contact; set
# empty: none), CREW_PEOPLE crew's people (the same), SESSION_ROOMS the
# session template's rooms, W3MEM worker3's memory. op2 is a second operator
# (handle op2) and contact3 a contact not on room_contacts. worker2 and
# worker3 only need to exist and run, so their memory is capped small. There
# is no landing: and no worker_to_worker: both keys are removed and fail the
# load.
PAIR=1
BROKER_EXTRA=""
CONTACT3=contact3@example.com
OPERATOR2=op2@example.com
# RO: manager.read_only. protected is read-only to the manager from the start;
# the mounts section adds protected2 later.
RO=protected
write_config() {
local rooms_block="" session_rooms="" rcon=${RCON-$CONTACT} crew_people=${CREW_PEOPLE-$CONTACT}
if [ "$PAIR" = 1 ]; then
	rooms_block="rooms:
  - name: pair
    members: [worker, worker2]
  - name: core
    members: [$NAME, worker, worker2]
    people: [$OPERATOR]
  - name: crew
    members: [worker, worker2]
    people: [$crew_people]"
	session_rooms="    rooms: [${SESSION_ROOMS:-pair}]"
fi
cat > "$INST/lever.yaml" <<EOF
name: $NAME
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
  read_only: [${RO}]
workers:
  - name: worker
    dir: workers/worker
    obtain: []
  - name: worker2
    dir: workers/worker2
    obtain: []
    resources: {memory: 1GiB}
${W2_EGRESS:+    egress: $W2_EGRESS}
  - name: worker3
    dir: workers/worker3
    obtain: []
    resources: {memory: ${W3MEM:-1GiB}}
$rooms_block
shared_folders:
  - path: shared/ref
    readers: [worker]
templates:
  - name: session
    prefix: s
    dir_root: sessions
    resources: {memory: 1GiB}
    max_instances: 3
    max_running: 1
    spawners: [operator, manager]
    max_budget: 1000000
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
  - name: shut
    prefix: c
    dir_root: shut
    resources: {memory: 1GiB}
    max_instances: 2
    max_running: 1
    egress: ${SHUT_EGRESS:-closed}
    input_root: inputs
  - name: gate
    kind: command
    command: [sh, /workspace/input/run.sh]
    prefix: g
    dir_root: gates
    resources: {memory: 512MiB}
    max_instances: 12
    max_running: 1
    max_runtime: 5m
    input_root: gate-inputs
    cache: [{host: caches/gate, path: /cache/gate}]
broker:
  jail_port: $JP
  admin_port: $AP
  api_key_file: console-api-key
$BROKER_EXTRA
remote:
  enabled: true
  base_url: "https://stack.example.invalid"
  port: $RP
  room_contacts: [$rcon]
  allowed_users:
    - $OPERATOR
    - $OPERATOR2
    - { login: $CONTACT, tier: contact, agents: [$NAME, worker] }
    - { login: $CONTACT3, tier: contact, agents: [$NAME] }
${2:-}
EOF
}
# image_key: what the in-guest build depends on. The in-jail sources enter
# through fingerprint.txt, so a change the fingerprint test has not recorded
# yet reuses a stale archive.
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
WK() { WP exec --user lever lever--worker "$@"; }
# waitfor <tries> <condition>: the condition, tried every 2 s.
waitfor() { local n=$1; shift; for _ in $(seq "$n"); do eval "$*" && return 0; sleep 2; done; return 1; }
# waitrun <tries> <command> <args...>: waitfor for a command with arguments,
# passed as they are (waitfor's eval would drop an empty one and split one
# with spaces).
waitrun() { local n=$1; shift; for _ in $(seq "$n"); do "$@" && return 0; sleep 2; done; return 1; }
mgr() { X exec "lever--$NAME" lever-manager "$@" 2>&1; }
# MG <args...>: a command in the manager's container, as the agent user, each
# argument passed as is.
MG() { WP exec --user lever "lever--$NAME" "$@"; }
# mrec <field>: a field of the manager's record in Lever's runtime file on the
# host ("none" with no record).
mrec() {
	python3 -c 'import json, sys
try:
    a = [r for r in json.load(open(sys.argv[1])).get("agents") or [] if r.get("name") == sys.argv[2]]
except (OSError, ValueError):
    a = []
print(a[0].get(sys.argv[3], "") if a else "none")' "$INST/.lever-state/runtime/agents.json" "$NAME" "$1"
}
# mup: podman runs the manager's container. many: podman lists one, in any state.
mup() { X ps --format '{{.Names}}' | grep -qx "lever--$NAME"; }
many() { X ps -a --format '{{.Names}}' | grep -qx "lever--$NAME"; }
# mtx: the manager's transcripts, one per line, sorted.
mtx() { MG sh -c 'ls /home/lever/.claude/projects/*/*.jsonl 2>/dev/null' 2>/dev/null | sort || :; }
# mcontinued: claude in the manager's container runs with --continue.
mcontinued() { MG sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null | grep -E "(^|[/ ])claude " | grep -q -- "--continue"; }
# mclaude: a claude process runs in the manager's container.
mclaude() { MG sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null | grep -qE "(^|[/ ])claude "; }
# events <agent> <status>: the broker's event log lines of the agent with
# that status.
events() { python3 -c 'import json, sys
n = 0
try:
    for l in open(sys.argv[1]):
        try:
            e = json.loads(l)
        except ValueError:
            continue
        if e.get("agent") == sys.argv[2] and e.get("status") == sys.argv[3]:
            n += 1
except OSError:
    pass
print(n)' "$INST/.lever-state/runtime/events.jsonl" "$1" "$2"; }
# adial <container> <addr> <port>: the outcome of a TCP connect to addr:port
# from the container, with curl's exit codes: 7 refused (or no route), 28
# timed out, 0 connected, 6 the name did not resolve. The agent image has
# python3 and no curl.
adial() {
	WP exec --user lever "$1" python3 -c 'import errno, socket, sys
try:
    socket.create_connection((sys.argv[1], int(sys.argv[2])), 6).close()
    print(0)
except socket.timeout:
    print(28)
except socket.gaierror:
    print(6)
except OSError as e:
    print(7 if e.errno in (errno.ECONNREFUSED, errno.EHOSTUNREACH, errno.ENETUNREACH) else 99)' "$2" "$3" 2>/dev/null | tail -1
}
# proxy <login> <curl args...>: a request through the host proxy as that login.
proxy() {
	local login=$1; shift
	curl -sS -m 30 -H "Host: 127.0.0.1:$RP" -H "Tailscale-User-Login: $login" "$@"
}
pcode() { local login=$1; shift; proxy "$login" -o /dev/null -w '%{http_code}' "$@"; }
# refused <login> <curl args...>: a 403 from the proxy's own route fence, not
# from an earlier check.
refused() {
	local login=$1 out; shift
	out=$(proxy "$login" -w '\n%{http_code}' "$@")
	[ "${out##*$'\n'}" = 403 ] && [[ "$out" == *"does not forward this route"* ]]
}
doctor_out=""
doctor_run() { doctor_out=$(cd "$INST" && timeout 900 "$LEVER" doctor 2>&1); }
doctor_row() { printf '%s\n' "$doctor_out" | grep -E "^(✓|✗|!|-) $1" | head -1; }
row_ok() { local r; r=$(doctor_row "$1"); echo "      | ${r:-(no row)}" | cut -c1-300; [[ "$r" == ✓* ]]; }
# The manager runs on a fake API key, so its turns end on an auth error,
# which its hooks may report as a failed turn, and doctor fails on. That one
# failure is expected here; any other manager failure is not.
fake_key_row() { [[ "$1" == "✗ manager agent "* && "$1" == *"its last turn ended on a model, API or auth error"* ]]; }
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
# txcount <marker>: transcript lines of the worker's home that hold it.
txcount() { WK sh -c 'cat /home/lever/.claude/projects/*/*.jsonl 2>/dev/null' | grep -c -- "$1"; }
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
# A new container (a restart, a recycle) has no copy yet, so each call
# looks.
capcall_up=0
capcall() {
	local a=$1; shift
	if [ "$capcall_up" = 0 ]; then limactl copy "$WORK/capcall.py" "$VM:/tmp/capcall.py" >/dev/null && capcall_up=1; fi
	PA exec "lever--$a" test -f /tmp/capcall.py 2>/dev/null || X cp /tmp/capcall.py "lever--$a:/tmp/capcall.py"
	PA exec --user lever -e HOME=/home/lever "lever--$a" python3 /tmp/capcall.py "$@" 2>&1 | tail -1
}
# averify <agent> <ref>: message_verify as the agent. asend <agent> <room>
# <text>: chat_send as the agent, in a room (an id, or a named room's name).
averify() { capcall "$1" message_verify "$(python3 -c 'import json, sys; print(json.dumps({"ref": sys.argv[1]}))' "$2")"; }
asend() { capcall "$1" chat_send "$(python3 -c 'import json, sys; print(json.dumps({"room": sys.argv[1], "text": sys.argv[2]}))' "$2" "$3")"; }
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

# The stage 4 sections' helpers (rooms, posts, agent tools, panes); the
# sections themselves are sourced after the proxy checks.
S4_HELPERS_ONLY=1
source "$S4"
S4_HELPERS_ONLY=0

say "clean slate"
slate=1
limactl delete --force "$VM" >/dev/null 2>&1 && echo "deleted stale $VM"
(cd "$INST" && "$LEVER" init >/dev/null 2>&1)

if [ -z "${IMAGE_TAR:-}" ]; then
	say "first lever up (stops at the image: none yet)"
	up 8
	limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$VM" || { bad "no VM after the first up"; exit 1; }

	say "build the agent image in the guest"
	C="$WORK/ctx"; mkdir -p "$C/base" "$C/lever/bin" "$C/lever/toolshell"
	(cd "$REPO_ROOT" &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$C/lever/bin/lever-agent" ./cmd/lever-agent &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X main.Version=$LEVER_VERSION" -o "$C/lever/bin/lever-tool-db" ./cmd/lever-tool-db &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -o "$C/lever/bin/lever-manager" ./cmd/lever-manager) || { bad "building lever's in-jail binaries"; exit 1; }
	cp "$REPO_ROOT/cmd/lever-agent/toolshell/toolshell" "$C/lever/toolshell/toolshell"; chmod 0755 "$C/lever/toolshell/toolshell"
	cp "$REPO_ROOT/image/lever-claude/Dockerfile" "$C/lever/Dockerfile"
	cp "$REPO_ROOT/image/lever-agent/Dockerfile" "$C/base/Dockerfile"
	G rm -rf /tmp/stackctx
	limactl copy -r "$C" "$VM:/tmp/stackctx" >/dev/null || { bad "copying the image context"; exit 1; }
	if G bash -c "cd /tmp/stackctx/base && podman build --platform linux/$ARCH -t lever-agent-base:$ARCH . >/tmp/stack-build.log 2>&1 &&
		cd /tmp/stackctx/lever && podman build --platform linux/$ARCH --build-arg LEVER_BASE=lever-agent-base:$ARCH --build-arg LEVER_VERSION=$LEVER_VERSION --build-arg LEVER_JAIL_ABI=$JAIL_ABI -t $IMAGE:$ARCH . >>/tmp/stack-build.log 2>&1"; then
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

say "lever up"
up 80
if running; then ok "the manager runs"; else bad "the manager runs"; exit 1; fi
cimage() { X inspect -f '{{.ImageName}}' "$1" 2>/dev/null; }
# The pull must fail, so its status is dropped: under pipefail it would fail
# the check even when the output says blocked.
checkx "the jail's podman refuses a pull from lever.local" '{ X pull lever.local/none:1 2>&1 || :; } | grep -qi blocked'
checkx "the manager runs lever's image under its lever.local name ($(cimage "lever--$NAME"))" '[ "$(cimage "lever--$NAME")" = "$AGENT_IMAGE" ]'
check "no registry called lever.local resolves in the guest" G sh -c '! getent hosts lever.local'
# The manager on Lever's own runtime: its ticket outside the tree.
checkx "the manager's container carries lever.agent=$NAME" '[ "$(X ps --filter label=lever.agent=$NAME --format "{{.Names}}")" = "lever--$NAME" ]'
checkx "PID 1 in the manager is lever-agent (init)" '[ "$(MG cat /proc/1/comm)" = lever-agent ]'
mpenv=$(MG sh -c 'tr "\000" "\n" < /proc/1/environ | cut -d= -f1' 2>/dev/null || :)
checkx "the manager's PID 1 environment is readable (names HOME)" 'printf "%s\n" "$mpenv" | grep -qx HOME'
checkx "nor a model credential (the broker holds the key)" 'printf "%s\n" "$mpenv" | grep -qx HOME && ! printf "%s\n" "$mpenv" | grep -qx -e ANTHROPIC_API_KEY -e CLAUDE_CODE_OAUTH_TOKEN'
checkx "the record is kind manager, workspace . ($(mrec kind), $(mrec workspace))" '[ "$(mrec kind)" = manager ] && [ "$(mrec workspace)" = . ]'
checkx "the tree holds no enrolment ticket" '[ ! -e "$INST/workspace/.lever/bootstrap.json" ]'
check "the ticket is staged in the guest, in the manager's start directory" G sh -c 'test -s "/run/user/$(id -u)/lever/tickets/$1/bootstrap.json"' _ "$NAME"

if [ "$FOCUS" = 0 ]; then
say "the manager's mounts (manager.read_only, a shared folder)"
# protected is read-only to the manager from the first start; the tree is
# read-write elsewhere, and what the manager writes there is the run user's
# on the host. A shared folder the manager is not a writer of is read-only to
# it at its tree path.
checkx "a write into the protected entry fails" '! MG sh -c "echo x > /workspace/protected/f" 2>/dev/null'
checkx "the protected entry cannot be renamed away" '! MG mv /workspace/protected /workspace/p2 2>/dev/null && MG test -d /workspace/protected'
checkx "the manager reads the protected entry" '[ "$(MG cat /workspace/protected/kept.txt)" = "stack e2e protected" ]'
checkx "a write elsewhere in the tree succeeds" 'MG sh -c "echo stack-e2e-free > /workspace/free/f"'
checkx "and the host sees it, owned by the run user" '[ "$(cat "$INST/workspace/free/f" 2>/dev/null)" = stack-e2e-free ] && [ "$(stat -c %u "$INST/workspace/free/f")" = "$(id -u)" ]'
checkx "a write into the shared folder fails (the manager is no writer)" '! MG sh -c "echo x > /workspace/shared/ref/f" 2>/dev/null'
checkx "a write into a template cache fails (only the host fills it)" '! MG sh -c "echo x > /workspace/caches/gate/f" 2>/dev/null && [ "$(MG cat /workspace/caches/gate/cached.txt)" = "stack e2e cache" ]'
checkx "protected2 is writable before it is listed" 'MG sh -c "echo x > /workspace/protected2/before" && rm -f "$INST/workspace/protected2/before"'
# A second entry takes effect at the next start, with no --fresh, on the same
# conversation: the record follows the config at every lever up.
ntx0=$(mtx | grep -c .)
# Kept for every later config.
RO="protected, protected2"
write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
upm=$(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach 2>&1); rc=$?
printf '%s\n' "$upm" | tail -2 | mask_secrets | sed 's/^/      | /'
checkx "lever up with a second read_only entry succeeds, with no --fresh ($rc)" '[ "$rc" = 0 ] && mup'
checkx "the new entry is read-only" '! MG sh -c "echo x > /workspace/protected2/f" 2>/dev/null'
checkx "the first is still read-only" '! MG sh -c "echo x > /workspace/protected/f" 2>/dev/null'
checkx "the record holds both entries" 'python3 -c "import json,sys; a=[r for r in json.load(open(sys.argv[1]))[\"agents\"] if r[\"name\"]==sys.argv[2]][0]; ro={m[\"rel\"] for m in a.get(\"tree_mounts\") or [] if m.get(\"read_only\")}; sys.exit(0 if {\"protected\",\"protected2\"} <= ro else 1)" "$INST/.lever-state/runtime/agents.json" "$NAME"'
checkx "the conversation is the same: no new transcript ($ntx0, $(mtx | grep -c .))" '[ "$(mtx | grep -c .)" = "$ntx0" ]'
checkx "and claude continues it" 'waitfor 30 mcontinued'
# The entry swapped for a link on the host while the manager is suspended:
# the next start is refused and names the path; put back, it starts.
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
mv "$INST/workspace/protected2" "$INST/workspace/protected2.real" && ln -s protected2.real "$INST/workspace/protected2"
upm=$(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach 2>&1); rc=$?
printf '%s\n' "$upm" | grep -m1 protected2 | mask_secrets | cut -c1-300 | sed 's/^/      | /'
checkx "lever up over a read_only entry swapped for a link fails ($rc)" '[ "$rc" != 0 ]'
checkx "and names the path" '[[ "$upm" == *protected2* ]]'
checkx "and starts no manager container" '! mup'
rm "$INST/workspace/protected2" && mv "$INST/workspace/protected2.real" "$INST/workspace/protected2"
upm=$(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach 2>&1); rc=$?
printf '%s\n' "$upm" | tail -1 | mask_secrets | sed 's/^/      | /'
checkx "with the entry put back, lever up succeeds ($rc)" '[ "$rc" = 0 ] && mup'
checkx "and the entry is read-only again" '! MG sh -c "echo x > /workspace/protected2/f" 2>/dev/null'

fi # FOCUS
say "manager, worker and messages"
# X joins its arguments into one shell line, so no argument here holds a space.
mgr agent start worker --task probe | tail -2 | sed 's/^/      | /'
checkx "the manager lists the worker" 'mgr agent list | grep -q worker'
checkx "the worker's container carries lever.agent=worker" '[ "$(X ps --filter label=lever.agent=worker --format "{{.Names}}")" = lever--worker ]'
checkx "PID 1 in it is lever-agent (init)" '[ "$(WK cat /proc/1/comm)" = lever-agent ]'
# The guest's services are out of every agent's reach, in both egress
# postures: from the worker's netns the default gateway, pasta's guest
# address (169.254.1.2, which podman 5.3+ maps to the guest's own address)
# and host.containers.internal answer on neither 8080, 9800 nor the guest's
# sshd (22). adial's 7 is refused, 28 timed
# out; anything else means something answered.
# wgw: the worker netns's default gateway, from /proc/net/route.
wgw() { WK sh -c 'while read -r i d g r; do [ "$d" = 00000000 ] && { printf "%d.%d.%d.%d\n" $(echo "$g" | sed "s/\(..\)\(..\)\(..\)\(..\)/0x\4 0x\3 0x\2 0x\1/"); break; }; done < /proc/net/route'; }
# wdial <addr> <port>: adial from the worker.
wdial() { adial lever--worker "$1" "$2"; }
# guest_unreachable <posture>: the checks above, labelled with the posture.
guest_unreachable() {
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
guest_unreachable open
# The closed posture is valid here (every agent calls the model through the broker); apply rebuilds
# the egress chain while the worker runs, then the open posture comes back.
EGRESS=closed write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" apply 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
check "apply leaves a closed chain (a catch-all DROP)" G sudo iptables -C LEVER_EGRESS -j DROP
guest_unreachable closed
write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" apply 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
check "apply leaves the open chain again (no catch-all DROP)" G sh -c '! sudo iptables -C LEVER_EGRESS -j DROP 2>/dev/null'
# Names only, never values, read once; HOME must be among them, so a failed read is no pass.
penv=$(WK sh -c 'tr "\000" "\n" < /proc/1/environ | cut -d= -f1' 2>/dev/null || :)
checkx "PID 1's environment is readable (names HOME)" 'printf "%s\n" "$penv" | grep -qx HOME'
checkx "the manager messages the worker" 'X exec "lever--$NAME" lever-manager msg send --to worker stack-e2e-hello >/dev/null 2>&1'
checkx "the message is in the worker's pane" 'waitfor 30 "WK tmux capture-pane -p -J -t lever:agent -S -200 | grep -q stack-e2e-hello"'
# txcount <marker>: transcript lines of the worker's home that hold it.
txcount() { WK sh -c 'cat /home/lever/.claude/projects/*/*.jsonl 2>/dev/null' | grep -c -- "$1"; }
BIG="stack-e2e-big-$(python3 -c 'print("x" * 12000, end="")')-END$$"
mgr msg send --to worker "$BIG" | tail -1 | cut -c1-200 | sed 's/^/      | /'
checkx "a 12,000-byte message arrives whole in the transcript" 'waitfor 45 "[ \$(txcount \"$BIG\") -ge 1 ]"'
IMK="stack-e2e-interrupt-$$"
mgr msg send --interrupt --to worker "$IMK" | tail -1 | sed 's/^/      | /'
checkx "an interrupt arrives in the transcript" 'waitfor 45 "[ \$(txcount $IMK) -ge 1 ]"'
# Somebody scrolled the worker's terminal: tmux is in copy mode, where Enter
# reaches the program only once the mode is left. The transcript has a message
# only when Claude Code took it.
SCK="stack-e2e-scrolled-$$"
WK tmux copy-mode -e -t lever:agent
checkx "the worker's terminal is scrolled (tmux copy mode)" '[ "$(WK tmux display-message -p -t lever:agent "#{pane_mode}" | tr -d "\r")" = copy-mode ]'
mgr msg send --to worker "$SCK" | tail -1 | sed 's/^/      | /'
checkx "a message to a scrolled terminal arrives in the transcript" 'waitfor 45 "[ \$(txcount $SCK) -ge 1 ]"'
checkx "and the terminal is out of copy mode" '[ -z "$(WK tmux display-message -p -t lever:agent "#{pane_mode}" | tr -d "\r")" ]'
checkx "and leaves the worker's container up" 'X ps --format "{{.Names}}" | grep -qx lever--worker'
# A menu of Claude Code's on the screen: the message's Enter would pick from
# it, so the message waits in the queue until the menu is gone.
QMK="stack-e2e-question-$$"
queuedhas() { (cd "$INST" && "$LEVER" msg list --to worker 2>&1) | grep -q -- "$1"; }
wkmenu() { WK tmux -u capture-pane -p -t lever:agent | grep -q "Select model"; }
waitfor 60 'WK tmux -u capture-pane -p -t lever:agent | grep -q "^❯"'
WK tmux send-keys -t lever:agent -l /model; sleep 1; WK tmux send-keys -t lever:agent Enter
checkx "the worker's Claude Code shows a menu" 'waitfor 20 wkmenu'
mgr msg send --to worker "$QMK" | tail -1 | sed 's/^/      | /'
checkx "a message sent over the menu waits in the queue" 'waitfor 60 "queuedhas $QMK"'
checkx "and the menu is still open, the message in no transcript" 'wkmenu && [ "$(txcount "$QMK")" = 0 ]'
doctor_run
checkx "doctor names the worker's question" '[[ "$(doctor_row "agent questions")" == "! agent questions"*worker* ]]'
WK tmux send-keys -t lever:agent Escape
checkx "it arrives once the menu is closed" 'waitfor 90 "[ \$(txcount $QMK) -ge 1 ]"'
checkx "the manager reads its inbox through the broker (notifications)" 'X exec "lever--$NAME" lever-manager msg list >/dev/null 2>&1'
HMK="stack-e2e-host-note-$$"
checkx "lever msg send to the manager" '(cd "$INST" && "$LEVER" msg send --to "$NAME" "$HMK" 2>&1) | grep -q Sent'
# Delivered by Lever's runtime into the manager's pane, or, when Claude Code
# folds the paste, its transcript.
mpanehas() { MG tmux capture-pane -p -J -t lever:agent -S -2000 2>/dev/null | grep -q -- "$1" || MG sh -c 'grep -lq -- "$1" /home/lever/.claude/projects/*/*.jsonl' _ "$1" 2>/dev/null; }
checkx "the note is in the manager's pane" 'waitfor 30 "mpanehas $HMK"'

if [ "$FOCUS" = 0 ]; then
say "the statusline and the model on the real Claude Code (T2086)"
# What the unit tests cannot: the baked Claude Code's version, the settings
# boot wrote in a running container, lever-agent statusline as Claude Code
# runs it, and the claude process's argv. On the manager and a worker; the
# worker is started here when an earlier section did not (E2E_ONLY).
# status_line: false is not run here: it needs another config and a restart
# of each agent, and the unit tests cover what boot writes for it.
CC_VERSION="$(sed -n 's/^ARG CLAUDE_CODE_VERSION=//p' "$REPO_ROOT/image/lever-claude/Dockerfile")"
DEF_MODEL="$(sed -n 's/^const DefaultModel = "\(.*\)"/\1/p' "$REPO_ROOT/internal/config/model.go")"
if ! X ps -a --format '{{.Names}}' | grep -qx lever--worker; then
	mgr agent start worker --task probe | tail -1 | sed 's/^/      | /'
elif ! X ps --format '{{.Names}}' | grep -qx lever--worker; then
	mgr agent resume worker | tail -1 | sed 's/^/      | /'
fi
checkx "the worker runs" 'await_agent worker'
# AE <container> <args...>: a command in the container as the agent user,
# with its home.
AE() { local c=$1; shift; WP exec --user lever -e HOME=/home/lever "$c" "$@"; }
# clargv <container>: the claude process's command line (the harness's, with
# its fixed flags), "" when none runs.
clargv() { local c; c=$(AE "$1" sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null) || :; grep -E "(^|[/ ])claude " <<<"$c" | grep -m1 -- "--dangerously-skip-permissions" || :; }
# slrun <container> <stdin>: lever-agent statusline as Claude Code runs it,
# by the managed settings' absolute path; prints its output, then rc=<status>.
slrun() { AE "$1" sh -c 'printf "%s" "$1" | /usr/local/bin/lever-agent statusline; echo "rc=$?"' _ "$2" 2>/dev/null; }
# sljson <dir> <rates 0|1>: Claude Code's statusLine stdin, with the workspace
# at dir, 42% of the context used, and with rates 1 the 5h and 7d windows at
# 18% and 63%, resetting ahead of now.
sljson() {
	python3 -c 'import json, sys, time
d = {"model": {"id": "claude-opus-5-6", "display_name": "Opus"}, "workspace": {"current_dir": sys.argv[1]},
     "context_window": {"used_percentage": 42, "context_window_size": 200000}}
if sys.argv[2] == "1":
    n = int(time.time())
    d["rate_limits"] = {"five_hour": {"used_percentage": 18, "resets_at": n + 3600}, "seven_day": {"used_percentage": 63, "resets_at": n + 5 * 86400}}
print(json.dumps(d))' "$1" "$2"
}
SLB=stack-e2e-sl
for sl_c in "lever--$NAME" lever--worker; do
	case $sl_c in lever--worker) sl_who=worker; sl_dir=/workspace/stack-e2e-sl ;; *) sl_who=manager; sl_dir=/workspace/free/stack-e2e-sl ;; esac
	sl_ver=$(AE "$sl_c" /usr/local/share/npm-global/bin/claude --version 2>&1 | head -1)
	checkx "$sl_who: claude --version prints $CC_VERSION (Claude Code) ($sl_ver)" '[ "$sl_ver" = "$CC_VERSION (Claude Code)" ]'
	checkx "$sl_who: the managed settings run lever's status line (statusLine, padding 0, with disableAgentView)" 'AE "$sl_c" python3 -c "import json, sys
d = json.load(open(\"/etc/claude-code/managed-settings.json\"))
s = d.get(\"statusLine\") or {}
sys.exit(0 if s.get(\"type\") == \"command\" and s.get(\"command\") == \"/usr/local/bin/lever-agent statusline\" and s.get(\"padding\") == 0 and d.get(\"disableAgentView\") is True else 1)" 2>/dev/null'
	# skipDangerousModePermissionPrompt is boot's user setting, not a managed one.
	checkx "$sl_who: and the user settings keep skipDangerousModePermissionPrompt" 'AE "$sl_c" python3 -c "import json, sys; sys.exit(0 if json.load(open(\"/home/lever/.claude/settings.json\")).get(\"skipDangerousModePermissionPrompt\") is True else 1)" 2>/dev/null'
	AE "$sl_c" sh -c 'rm -rf "$1" && git init -q -b "$2" "$1"' _ "$sl_dir" "$SLB" >/dev/null 2>&1
	sl_out=$(slrun "$sl_c" "$(sljson "$sl_dir" 1)")
	echo "      | $sl_out" | tr '\n' ' ' | cut -c1-200; echo
	checkx "$sl_who: the full line: model, branch, context and both windows" '[ "$sl_out" = "opus-5.6 · $SLB · ctx 42% · 5h 18% · 7d 63%
rc=0" ]'
	# The gateway writes its file only from a response that carries the
	# unified headers; with broker.api_key_file none does.
	checkx "$sl_who: no gateway rate-limit file under broker.api_key_file" '! AE "$sl_c" test -e /tmp/lever-ratelimits.json'
	sl_out=$(slrun "$sl_c" "$(sljson "$sl_dir" 0)")
	checkx "$sl_who: with no rate_limits and no file: no 5h or 7d, status 0 ($(head -1 <<<"$sl_out"))" '[ "$sl_out" = "opus-5.6 · $SLB · ctx 42%
rc=0" ]'
	sl_out=$(slrun "$sl_c" "not json")
	checkx "$sl_who: garbage stdin prints nothing, status 0 ($(tr '\n' ' ' <<<"$sl_out"))" '[ "$sl_out" = rc=0 ]'
	AE "$sl_c" rm -rf "$sl_dir" >/dev/null 2>&1
	# No agent here sets a model, so each runs on Lever's default; no
	# config in this run names one, so the configured case is the unit tests'.
	checkx "$sl_who: a claude process runs" 'waitfor 30 "[ -n \"\$(clargv $sl_c)\" ]"'
	sl_argv=$(clargv "$sl_c")
	echo "      | $sl_argv" | cut -c1-200
	checkx "$sl_who: claude runs with --model $DEF_MODEL (no model in the config)" 'grep -qE -- "--model $DEF_MODEL( |\$)" <<<"$sl_argv"'
done

fi # FOCUS

if [ "$FOCUS" = 0 ]; then
say "worker sessions (T0666)"
# wt: the worker home's top-level transcripts, one per line. Claude Code
# writes the task's turn there even though the fake API key fails it.
wt() { WP exec --user lever lever--worker sh -c 'ls /home/lever/.claude/projects/*/*.jsonl 2>/dev/null' 2>/dev/null || :; }
WS() { (cd "$INST" && timeout 600 "$LEVER" worker session "$@" 2>&1); }
for _ in $(seq 90); do [ -n "$(wt)" ] && break; sleep 2; done
first=$(wt | head -1)
echo "      | first transcript: ${first:-(none)}"
# The capture and install rely on this layout: a Claude Code upgrade that
# moves the transcripts fails here, not silently in a switch.
checkx "the worker's transcript is at ~/.claude/projects/<project>/<uuid>.jsonl" \
	'[[ "$first" =~ ^/home/lever/\.claude/projects/[^/]+/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.jsonl$ ]]'
# A new session's first turn is its task: with no --task-file and no
# task_file it starts with none, Claude waits at its prompt and writes no
# transcript (podman replays no task).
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
checkx "no parked copy of another session in the home" '! WP exec --user lever lever--worker sh -c "ls -d /home/lever/.claude/projects?* 2>/dev/null" | grep -q .'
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
WK sh -c 'echo old > /home/lever/stack-e2e-old-home'
echo "Say hello, then wait." > "$WORK/brief.md"
mgr agent stop worker | tail -1 | sed 's/^/      | /'
out=$(WL recycle worker --task-file "$WORK/brief.md"); echo "      | $out" | tail -1 | cut -c1-200
checkx "recycle with a task runs it again" 'waitfor 60 wup'
checkx "on a new home (the old home's marker is gone)" '! WK test -e /home/lever/stack-e2e-old-home'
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
post() { WP exec --user lever "$1" python3 /tmp/status.py "$2" ${3:-1} 2>/dev/null; }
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
# The manager's reports change its activity on its record, as a worker's do,
# and a report_status lands in the broker's event log (stage 3).
mev0=$(events "$NAME" COMPLETED)
sleep 2
checkx "the manager's post gets 204" '[ "$(post "lever--$NAME" "{\"status\":\"task_completed\",\"message\":\"manager e2e\"}")" = 204 ]'
checkx "its record's activity reads completed ($(mrec activity))" 'waitfor 10 "[ \"\$(mrec activity)\" = completed ]"'
checkx "the broker's event log has its COMPLETED ($mev0, $(events "$NAME" COMPLETED))" '[ "$(events "$NAME" COMPLETED)" -gt "$mev0" ] && grep -q "manager e2e" "$INST/.lever-state/runtime/events.jsonl"'
checkx "a prompt event sets it working" '[ "$(post "lever--$NAME" "{\"event\":\"prompt\"}")" = 204 ] && waitfor 10 "[ \"\$(mrec activity)\" = working ]"'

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
checkx "its record is gone" '! mgr agent list | grep -q -- "$S1"'
checkx "destroy removed its home" '! G sh -c "test -e ~/.lever/agents/lever/$S1"'
checkx "the runtime file no longer names it" '! grep -q "\"$S1\"" "$INST/.lever-state/runtime/agents.json"'
checkx "a destroyed agent cannot be resumed" '! (cd "$INST" && "$LEVER" worker resume "$S1" >/dev/null 2>&1)'
out=$(mgr agent destroy "$S2" --stop)
echo "      | $out" | head -1 | cut -c1-300
checkx "the manager destroys its own agent" '[[ "$out" == *"destroyed"* ]]'
checkx "lever agent list --all keeps both as destroyed" '[ "$(LA list --all | grep -cE "^s-[a-z2-7]{6} .*destroyed")" = 2 ]'

say "a closed template beside an open one (templates[].egress)"
# The closed agent's rules are in its own network namespace. They refuse
# (adial 7) where the jail's chain drops (28), so a 7 is the container's own
# answer, and the open agent beside it shows the jail itself is open.
NET4=1.1.1.1 NET6=2606:4700:4700::1111
jname() { python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null; }
# nsrules <agent> <iptables|ip6tables>: the live rules in its namespace.
nsrules() { X unshare nsenter -t "$(X inspect -f '{{.State.Pid}}' "lever--$1")" -n -- "/usr/sbin/$2" -S 2>/dev/null; }
# nfedit <agent> <user>: what the kernel answers a process of the container
# that asks to change nftables: 1 is EPERM, 0 accepted.
nfedit() {
	WP exec --user "$2" "lever--$1" python3 -c 'import socket, struct
def msg(t, n): return struct.pack("=IHHIIBBH", 20, t, 5, n, 0, 0, 0, socket.htons(10))
s = socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, 12)
s.settimeout(5)
s.send(msg(16, 1) + msg(17, 2))
r = s.recv(4096)
print(-struct.unpack_from("=i", r, 16)[0] if struct.unpack_from("=H", r, 4)[0] == 2 else 98)' 2>/dev/null | tail -1
}
# capsets <agent> <user>: every capability set of the container's first
# process and of a process of user, as one word each, sorted and unique.
capsets() { WP exec --user "$2" "lever--$1" sh -c 'cat /proc/1/status /proc/self/status' 2>/dev/null | sed -n 's/^Cap[A-Za-z]*:[[:space:]]*//p' | sort -u | tr '\n' ' '; }
# nsowner <agent>: the user namespace that owns the container's network
# namespace (NS_GET_USERNS): its own, or one above it, which the kernel does
# not name to the container.
nsowner() {
	WP exec --user lever "lever--$1" python3 -c 'import fcntl, os
try:
    fd = fcntl.ioctl(os.open("/proc/self/ns/net", os.O_RDONLY), 0xb701)
    print("own" if os.fstat(fd).st_ino == os.stat("/proc/self/ns/user").st_ino else "other")
except PermissionError:
    print("above")' 2>/dev/null | tail -1
}
# rawsend <agent> <user>: 1 (EPERM) when no raw link-layer socket is to be
# had, 0 when a frame was sent.
rawsend() {
	WP exec --user "$2" "lever--$1" python3 -c 'import socket
try:
    s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(0x0800))
    s.bind(([n for _, n in socket.if_nameindex() if n != "lo"][0], 0))
    s.send(b"\xff" * 12 + b"\x08\x00" + b"\x00" * 46)
    print(0)
except OSError as e:
    print(e.errno)' 2>/dev/null | tail -1
}
# vsocks <agent>: what a vsock dial of the hypervisor (0), the guest itself
# (1), the host (2) and the first guest address (3) gives, as cid:port=errno.
vsocks() {
	WP exec --user lever "lever--$1" python3 -c 'import socket
out = []
for cid in (0, 1, 2, 3):
    for port in (22, 1024, 2222):
        try:
            s = socket.socket(socket.AF_VSOCK, socket.SOCK_STREAM)
            s.settimeout(3)
            s.connect((cid, port))
            r = 0
        except OSError as e:
            r = e.errno or "timeout"
        out.append("%d:%d=%s" % (cid, port, r))
print(" ".join(out))' 2>/dev/null | tail -1
}
# llmcall <agent> [search]: the HTTP status of one call to /llm with its own
# token; with search, the call asks for the model API's web search tool.
# The key is fake, so the model API's 401 is a pass.
llmcall() {
	WP exec --user lever "lever--$1" python3 -c '
import json, sys, urllib.error, urllib.request
env = json.load(open("/home/lever/.claude/settings.json"))["env"]
body = {"model": "claude-x", "max_tokens": 1, "messages": [{"role": "user", "content": "ping"}]}
if sys.argv[1:] == ["search"]:
    body["tools"] = [{"type": "web_search_20250305", "name": "web_search"}]
req = urllib.request.Request(env["ANTHROPIC_BASE_URL"].rstrip("/") + "/v1/messages", method="POST",
    data=json.dumps(body).encode(),
    headers={"Authorization": "Bearer " + env["ANTHROPIC_AUTH_TOKEN"], "Content-Type": "application/json", "anthropic-version": "2023-06-01"})
try:
    print(urllib.request.urlopen(req, timeout=60).status)
except urllib.error.HTTPError as e:
    print(e.code)' ${2:+"$2"} 2>/dev/null | tail -1
}
# closed_checks <agent> <when>
closed_checks() {
	local a t rc alias r4 r6
	r4=$(nsrules "$1" iptables) r6=$(nsrules "$1" ip6tables)
	printf '%s\n' "$r4" "$r6" | sed 's/^/      | /'
	checkx "$2: its namespace drops by default, v4 and v6" 'grep -qx -- "-P OUTPUT DROP" <<<"$r4" && grep -qx -- "-P OUTPUT DROP" <<<"$r6"'
	alias=$(sed -n "s|^-A OUTPUT -d \([0-9.]*\)/32 -p tcp -m tcp --dport $JP -j ACCEPT\$|\1|p" <<<"$r4")
	checkx "$2: the broker's port on the host alias is its one address ($alias)" '[ -n "$alias" ] && [ "$(grep -c -- "-d " <<<"$r4")" = 1 ]'
	rc=$(adial "lever--$1" "$alias" "$JP")
	checkx "$2: it reaches the broker's port ($rc)" '[ "$rc" = 0 ]'
	for t in "$NET4 443" "$NET4 53" "$NET6 443" "$alias 22" "$alias $AP" "169.254.1.2 22" "169.254.1.1 53" "$(wgw) 22"; do
		a=${t% *}
		rc=$(adial "lever--$1" "$a" "${t#* }")
		checkx "$2: $t is refused at once ($rc)" '[ "$rc" = 7 ]'
	done
	rc=$(adial "lever--$1" example.com 443)
	checkx "$2: no name resolves ($rc)" '[ "$rc" = 6 ]'
	check "$2: it talks to the broker" await_agent "$1"
	rc=$(llmcall "$1")
	checkx "$2: /llm answers it ($rc)" '[ "$rc" = 401 ] || [ "$rc" = 200 ]'
	rc=$(llmcall "$1" search)
	checkx "$2: /llm refuses its call with the model API's web search ($rc)" '[ "$rc" = 400 ]'
}
C1=$(LA spawn shut --task-file "$WORK/brief.md" --json | jname)
checkx "the operator spawns a closed agent ($C1)" '[[ "$C1" =~ ^c-[a-z2-7]{6}$ ]]'
check "it enrols" await_agent "$C1"
closed_checks "$C1" "closed"
O1=$(LA spawn session --task-file "$WORK/brief.md" --json | jname)
check "an open agent runs beside it ($O1)" await_agent "$O1"
rc=$(adial "lever--$O1" "$NET4" 443)
checkx "the open agent reaches the internet ($rc)" '[ "$rc" = 0 ]'
checkx "its namespace has no rules" '[ "$(nsrules "$O1" iptables | grep -c -- "-A ")" = 0 ]'
rc=$(llmcall "$O1" search)
checkx "/llm passes the open agent's web search on ($rc)" '[ "$rc" = 401 ] || [ "$rc" = 200 ]'
for a in "$C1" "$O1"; do
	for u in lever root; do
		rc=$(nfedit "$a" "$u")
		checkx "$u in $a may not change the rules ($rc)" '[ "$rc" = 1 ]'
	done
done
echo "      | the network namespace of $C1 belongs to: $(nsowner "$C1") (own: the container's user namespace; above: a parent)"
for u in lever root; do
	rc=$(capsets "$C1" "$u")
	checkx "the closed container has no capability, as $u ($rc)" '[ "$rc" = "0000000000000000 " ]'
	rc=$(rawsend "$C1" "$u")
	checkx "$u in it may not send a raw packet ($rc)" '[ "$rc" = 1 ]'
done
rc=$(vsocks "$C1")
echo "      | vsock: $rc"
checkx "no vsock dial from it connects" '[ -n "$rc" ] && ! grep -q "=0\b" <<<"$rc"'
checkx "lever agent list --json shows both postures" 'LA list --json | python3 -c "import json,sys; d=json.load(sys.stdin); t={x[\"name\"]: x.get(\"egress\") for x in d[\"templates\"]}; a={x[\"name\"]: x.get(\"egress\") for x in d[\"agents\"]}; sys.exit(0 if t[\"shut\"]==a[sys.argv[1]]==\"closed\" and t[\"session\"]==a[sys.argv[2]]==\"open\" else 1)" "$C1" "$O1"'
(cd "$INST" && "$LEVER" worker suspend "$C1" 2>&1) | tail -1 | sed 's/^/      | /'
(cd "$INST" && "$LEVER" worker resume "$C1" 2>&1) | tail -1 | sed 's/^/      | /'
check "it resumes" await_agent "$C1"
closed_checks "$C1" "after suspend and resume"
# A template opened again leaves the agent closed.
SHUT_EGRESS=open write_config "$IMAGE_LINE"
(cd "$INST" && "$LEVER" worker suspend "$C1" 2>&1; timeout 900 "$LEVER" reload 2>&1; "$LEVER" worker resume "$C1" 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
checkx "its template opened, the agent resumes closed" 'await_agent "$C1" && nsrules "$C1" iptables | grep -qx -- "-P OUTPUT DROP"'
LA destroy "$C1" --stop --force | tail -1 | cut -c1-200 | sed 's/^/      | /'
# An agent running open when its template closes: a resume seals it, with no
# suspend between.
C2=$(LA spawn shut --task-file "$WORK/brief.md" --json | jname)
check "an agent spawns while the template is open ($C2)" await_agent "$C2"
checkx "its namespace has no rules" '[ "$(nsrules "$C2" iptables | grep -c -- "-A ")" = 0 ]'
write_config "$IMAGE_LINE"
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1; "$LEVER" worker resume "$C2" 2>&1) | mask_secrets | tail -2 | sed 's/^/      | /'
checkx "its template closed, a resume of the running agent seals it" 'await_agent "$C2" && nsrules "$C2" iptables | grep -qx -- "-P OUTPUT DROP"'
LA destroy "$C2" --stop --force | tail -1 | cut -c1-200 | sed 's/^/      | /'
# Rules that cannot be installed: no start, no container, no record.
G sudo mv /usr/sbin/ip6tables-restore /usr/sbin/ip6tables-restore.e2e
out=$(LA spawn shut --task-file "$WORK/brief.md" --json)
G sudo mv /usr/sbin/ip6tables-restore.e2e /usr/sbin/ip6tables-restore
echo "      | $out" | cut -c1-300
checkx "a closed agent whose rules fail does not start" '[[ "$out" == *"\"ok\":false"* ]]'
checkx "and leaves no container" '! X ps -a --format "{{.Names}}" | grep -q "^lever--c-"'
checkx "and no runtime record" '! grep -qE "\"name\": *\"c-" "$INST/.lever-state/runtime/agents.json"'
checkx "the open agent still runs" 'X ps --format "{{.Names}}" | grep -qx "lever--$O1"'

say "one closed worker beside open ones (workers[].egress)"
w2() { (cd "$INST" && timeout 900 "$LEVER" "$@" 2>&1) | mask_secrets | tail -1 | cut -c1-200 | sed 's/^/      | /'; }
w2egress() { (cd "$INST" && "$LEVER" worker list --json 2>/dev/null) | python3 -c 'import json,sys; d=json.load(sys.stdin); print([w.get("egress","") for w in d["workers"] if w["name"]=="worker2"][0])' 2>/dev/null; }
printf 'Wait for a message.\n' > "$WORK/w2.md"
if up_now worker2; then :; else w2 worker start worker2 --task-file "$WORK/w2.md"; up_now worker2 || w2 worker resume worker2; fi
check "worker2 runs open" await_agent worker2
rc=$(adial lever--worker2 "$NET4" 443)
checkx "it reaches the internet ($rc)" '[ "$rc" = 0 ]'
W2_EGRESS=closed write_config "$IMAGE_LINE"
w2 reload
w2 worker resume worker2
check "closed in the config, a resume of the running worker starts it again" await_agent worker2
closed_checks worker2 "closed worker"
checkx "lever worker list says so ($(w2egress))" '[ "$(w2egress)" = closed ]'
w2 worker suspend worker2
w2 worker resume worker2
check "it resumes" await_agent worker2
closed_checks worker2 "closed worker after suspend and resume"
w2 worker new-session worker2 --task-file "$WORK/w2.md"
checkx "a new session of it is closed" 'await_agent worker2 && nsrules worker2 iptables | grep -qx -- "-P OUTPUT DROP"'
write_config "$IMAGE_LINE"
w2 reload
w2 worker suspend worker2
w2 worker resume worker2
checkx "the key removed, its record stays closed" 'await_agent worker2 && nsrules worker2 iptables | grep -qx -- "-P OUTPUT DROP"'
w2 worker stop worker2
w2 worker recycle worker2 --task-file "$WORK/w2.md"
checkx "a recycle opens it again" 'await_agent worker2 && [ "$(nsrules worker2 iptables | grep -c -- "-A ")" = 0 ] && [ "$(adial lever--worker2 "$NET4" 443)" = 0 ]'

say "a spawn's input (templates[].input_root, --input)"
mkdir -p "$INST/inputs/t-1/src" "$INST/inputs/bad"
echo "input $$" > "$INST/inputs/t-1/src/f.txt"; chmod 600 "$INST/inputs/t-1/src/f.txt"; ln -s src/f.txt "$INST/inputs/t-1/l"
ln -s /etc/passwd "$INST/inputs/bad/l"; ln -s t-1 "$INST/inputs/alias"
for i in missing bad alias ../inputs/t-1; do
	out=$(LA spawn shut --task-file "$WORK/brief.md" --input "$i" --json)
	checkx "the input $i is refused" '[[ "$out" == *"\"reason\":\"bad-input\""* ]]'
done
checkx "and nothing was created for them" '[ -z "$(ls -A "$INST/workspace/shut" 2>/dev/null)" ]'
I1=$(LA spawn shut --task-file "$WORK/brief.md" --input t-1 --json | jname)
check "an agent spawns with an input ($I1)" await_agent "$I1"
IX() { WP exec --user "$1" "lever--$I1" sh -c "$2" 2>/dev/null; }
# input_checks <when>
input_checks() {
	checkx "$1: it reads its input, through a link too" '[ "$(IX lever "cat /workspace/input/src/f.txt /workspace/input/l | sort -u")" = "input $$" ]'
	checkx "$1: the copy is its owner's only, as its source was" '[ "$(IX lever "stat -c %a /workspace/input /workspace/input/src/f.txt | xargs")" = "700 600" ]'
	for u in lever root; do
		checkx "$1: $u may not write, add, remove or rename in it" '[ "$(IX $u "cd /workspace; for c in \"echo x >> input/src/f.txt\" \"touch input/n\" \"rm -f input/l\" \"mv input i2\" \"mount -o remount,rw /workspace/input\"; do sh -c \"\$c\" && echo wrote; done; echo end")" = end ]'
	done
	checkx "$1: it may write beside it" 'IX lever "echo x > /workspace/out.txt"'
}
input_checks "spawned"
echo changed > "$INST/inputs/t-1/src/f.txt"
(cd "$INST" && "$LEVER" worker suspend "$I1" 2>&1; "$LEVER" worker resume "$I1" 2>&1) | tail -1 | sed 's/^/      | /'
check "it resumes" await_agent "$I1"
input_checks "resumed, the original changed"
checkx "lever agent list --json names its input" 'LA list --json | grep -q "\"input\": *\"t-1\""'
LA destroy "$I1" --stop --force | tail -1 | cut -c1-200 | sed 's/^/      | /'
checkx "destroy leaves the operator's input" '[ "$(cat "$INST/inputs/t-1/src/f.txt")" = changed ] && [ ! -e "$INST/workspace/shut/$I1" ]'

LA destroy "$O1" --stop --force | tail -1 | cut -c1-200 | sed 's/^/      | /'

say "a sealed template with a deadline (messaging: none, max_runtime)"
# mgr and X flatten their words through sh -c: every value here is one word.
# The manager spawns from it, so a refusal below is the seal's, not
# ownership's. The broker refuses messages both ways. The deadline destroy is
# checked after the next two sections, about 5 minutes on.
out=$(mgr agent spawn sealed --task probe --label e2e-sealed)
Z1=$(printf '%s' "$out" | grep -oE 'z-[a-z2-7]{6}' | head -1)
echo "      | $out" | tail -1 | cut -c1-300
Z1_AT=$SECONDS
checkx "the manager spawns a sealed agent ($Z1)" '[[ "$Z1" =~ ^z-[a-z2-7]{6}$ ]]'
checkx "its skill says messaging is off" 'grep -q "Messaging is off for you" "$INST/workspace/sealed/$Z1/.claude/skills/lever-agent/SKILL.md"'
checkx "the broker refuses the manager's message to it (it is in no room)" '[[ "$(mgr msg send e2e-probe --to "$Z1")" == *"none you share a room with"* ]]'
checkx "the manager may not read its inbox" '[[ "$(mgr msg list --worker "$Z1")" == *"unknown worker"* ]]'
ZX() { X exec "lever--$Z1" "$@" 2>&1; }
checkx "the broker refuses its message to the manager" '[[ "$(ZX lever-manager msg send e2e-probe --to user:manager)" == *"messaging is off"* ]]'
# A sealed agent is in no room, both ways, web chat included.
checkx "the broker refuses its msg recipients" '[[ "$(ZX lever-manager msg recipients)" == *"messaging is off"* ]]'
zr=$(capcall "$Z1" chat_rooms '{}'); echo "      | $zr" | cut -c1-300
checkx "its chat_rooms lists no room" '[ "$(s4 field "len(d.get(\"rooms\") or [])" <<<"$zr")" = 0 ]'
za=$(asend "$Z1" "$(rid "$OPERATOR" "direct:$NAME")" stack-e2e-sealed-chat); echo "      | $za" | cut -c1-300
checkx "its chat_send to the operator's room with the manager answers not-allowed" '[[ "$za" == *"\"reason\":\"not-allowed\""* ]]'
checkx "the operator has no room with it" '[ -z "$(rid "$OPERATOR" "direct:$Z1")" ] && [ -z "$(rid "$OPERATOR" "agents:$Z1")" ]'
checkx "the broker refuses worker's message to it (it is in no room)" '[[ "$(wmsg worker "$Z1" e2e-probe)" == *"none you share a room with"* ]]'
checkx "the host's lever msg send still reaches it (a host note, not a party message)" '(cd "$INST" && "$LEVER" msg send --to "$Z1" "stack e2e host note to the sealed agent" 2>&1) | grep -q Sent'
checkx "lever agent list --json gives its deadline" 'LA list --json | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; sys.exit(0 if a and a[0].get(\"deadline\") and a[0].get(\"on_deadline\")==\"destroy\" else 1)" "$Z1"'
fi # FOCUS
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
# A denied send is audited at most once per caller and cause every 10 minutes
# (with a count): the refusals above share a cause, so the log holds a deny of
# each caller, not one line per target.
# The throttle may have audited an earlier refusal of the same cause just
# before this window: look at the whole log.
checkx "the audit log has a deny of worker and of worker3" 'grep "op=msg" "$BLOG" | grep "decision=deny" | grep -q "caller=worker .*send->" && grep "op=msg" "$BLOG" | grep "decision=deny" | grep -q "caller=worker3 .*send->"'
checkx "the audit log has a deny for worker3 to worker" 'grep "decision=deny" <<<"$alog" | grep -q "send->worker:"'
checkx "and no allowed send among them" '! grep "decision=allow" <<<"$alog" | grep -q "send->"'
out=$(mgr agent spawn session --task probe --label e2e-room)
SA4=$(printf '%s' "$out" | grep -oE 's-[a-z2-7]{6}' | head -1)
echo "      | $out" | tail -1 | cut -c1-300
checkx "the manager spawns a session agent for the room checks ($SA4)" '[ -n "$SA4" ] && await_agent "$SA4"'
checkx "the session agent messages worker (its template's room)" 'sent "$(wmsg "$SA4" worker stack-e2e-tpl)"'
checkx "the session agent may not message worker3" '[[ "$(wmsg "$SA4" worker3 stack-e2e-tpl)" == *"none you share a room with"* ]]'
checkx "the manager destroys the session agent" '[[ "$(mgr agent destroy "$SA4" --stop)" == *"destroyed"* ]]'
# A contact has a room of two with each agent its agents: lists (the
# manager and worker), and crew, where room_contacts and crew's people put it.
# The page's list has no room kind: a named room reads by its name, a room
# of two by its shape (direct: an agent and one person) and its agent.
cl=$(rooms_of "$CONTACT" | s4 field '" ".join(sorted(("room:" + r["name"]) if r.get("shape") == "group" and r.get("name") else (r.get("shape", "") + ":" + [m["name"] for m in r["members"] if m["kind"] == "agent"][0]) for r in d.get("rooms") or []))')
checkx "the contact's rooms: crew and its rooms of two with the manager and worker ($cl)" '[ "$cl" = "direct:$NAME direct:worker room:crew" ]'
checkx "and no room in its list has a kind" '[ "$(rooms_of "$CONTACT" | s4 field "any(\"kind\" in r for r in d.get(\"rooms\") or [])")" = False ]'
cl3=$(rooms_of "$CONTACT3" | s4 field '" ".join(sorted(r.get("shape", "") for r in d.get("rooms") or []))')
checkx "contact3 (not on room_contacts) has only its room of two with the manager ($cl3)" '[ "$cl3" = direct ]'
r=$(rpost "$OPERATOR" "$(rid "$OPERATOR" "direct:$NAME")" "stack e2e operator post for the rooms check"); RID=${r#* }
checkx "an operator post to the manager ($r)" '[ "${r%% *}" = 201 ] && [ -n "$RID" ]'
ch=$(proxy "$CONTACT" -w '\n%{http_code}' "http://127.0.0.1:$RP/lever/api/rooms/$(rid "$OPERATOR" "direct:$NAME")/messages?login=$OPERATOR" 2>/dev/null)
chc=${ch##*$'\n'}
checkx "a login in the query does not open the operator's room to the contact ($chc)" '[ "$chc" = 403 ]'
wa=$(asend worker "$(rid "$CONTACT" "direct:$NAME")" stack-e2e-not-yours); echo "      | $wa" | cut -c1-300
checkx "worker's chat_send to the contact's room with the manager answers not-allowed" '[[ "$wa" == *"\"reason\":\"not-allowed\""* ]]'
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

if [ "$FOCUS" = 0 ]; then
say "agents spawned over ssh (the forced command)"
# sshd runs the key's forced command from the home directory with the
# caller's words in SSH_ORIGINAL_COMMAND; this runs it the same way. A
# refusal exits non-zero, so its line is captured before it is matched
# (pipefail).
RV() { (cd "$HOME" && SSH_ORIGINAL_COMMAND="$1" "$LEVER" agent remote-verb --config "$INST/lever.yaml" --templates session --as e2e 2>/dev/null); }
# A long brief (T2011): it travels whole as the task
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
checkx "the key tails its agent's screen as plain text" 'o=$(RV "tail $S3 --lines 20" </dev/null); [[ "$o" != *"\"reason\""* && "$o" != *$'"'"'\x1b'"'"'* ]]'
checkx "another key may not tail it" 'o=$(cd "$HOME" && SSH_ORIGINAL_COMMAND="tail $S3" "$LEVER" agent remote-verb --config "$INST/lever.yaml" --templates session --as other 2>/dev/null </dev/null); [[ "$o" == *"\"reason\":\"not-spawned\""* ]]'
checkx "tail refuses more than 200 rows" 'o=$(RV "tail $S3 --lines 201" </dev/null); [[ "$o" == *"\"reason\":\"bad-request\""* ]]'
# attach over ssh (T2042): a key without --allow-attach is refused; one with it
# attaches on a pty, sees the pane, types a line, and when the terminal goes the
# agent still runs. The pty is made by script(1); its input ends after a few seconds.
RVA() { (cd "$HOME" && SSH_ORIGINAL_COMMAND="$1" timeout 20 script -qefc "$LEVER agent remote-verb --config $INST/lever.yaml --templates session --as e2e --allow-attach" "$WORK/attach-out.txt" 2>/dev/null); }
checkx "attach is refused for a key without --allow-attach" 'o=$(RV "attach $S3" </dev/null); [[ "$o" == *"\"reason\":\"attach-not-allowed\""* ]]'
checkx "attach without a terminal is refused" 'o=$(cd "$HOME" && SSH_ORIGINAL_COMMAND="attach $S3" "$LEVER" agent remote-verb --config "$INST/lever.yaml" --templates session --as e2e --allow-attach </dev/null 2>/dev/null); [[ "$o" == *"needs a terminal"* ]]'
checkx "attach to another key's agent is refused" 'o=$(cd "$HOME" && SSH_ORIGINAL_COMMAND="attach $S3" script -qefc "$LEVER agent remote-verb --config $INST/lever.yaml --templates session --as other --allow-attach" /dev/null </dev/null 2>/dev/null); [[ "$o" == *"not-spawned"* || "$o" == *"no agent of yours"* ]]'
(sleep 6; printf 'attach-e2e-typed'; sleep 3) | RVA "attach $S3" >/dev/null 2>&1
checkx "an attached terminal saw the agent's pane and carried a typed line" 'grep -q "attach-e2e-typed" "$WORK/attach-out.txt"'
checkx "the agent still runs after the terminal went" 'X ps --format "{{.Names}}" | grep -qx "lever--$S3"'
checkx "the broker audited the open and the close" 'grep "attach $S3" "$INST/.lever-state/broker.log" | grep -q "opened" && grep "attach $S3" "$INST/.lever-state/broker.log" | grep -q "closed"'
checkx "the key lists it, and no other agent" 'o=$(RV list </dev/null); [[ "$o" == *"\"$S3\""* && "$o" != *"$S1"* && "$o" != *"$S2"* ]]'
checkx "a shell command is refused" 'o=$(RV "sh -c id" </dev/null); [[ "$o" == *"\"reason\":\"bad-request\""* ]]'
out=$(RV "spawn session --input t-1 x" < "$WORK/brief.md")
checkx "an --input for a template that takes none is refused" '[[ "$out" == *"\"reason\":\"bad-input\""* ]]'
checkx "a misplaced --input is refused" 'o=$(RV "spawn session x --input t-1" </dev/null); [[ "$o" == *"\"reason\":\"bad-request\""* ]]'
checkx "a template not listed is refused" 'o=$(RV "spawn other" </dev/null); [[ "$o" == *"\"reason\":\"no-template\""* ]]'
checkx "a destroyed agent of the operator's is not the key's" 'o=$(RV "destroy $S1" </dev/null); [[ "$o" == *"\"reason\":\"not-spawned\""* ]]'
checkx "update refuses a running agent" 'o=$(RV "update $S3" </dev/null); [[ "$o" == *"\"reason\":\"not-suspended\""* ]]'
checkx "the key suspends its agent" 'RV "suspend $S3" </dev/null | grep -q "\"ok\":true"'
checkx "the key moves its suspended agent onto its template's image (update)" 'o=$(RV "update $S3" </dev/null); [[ "$o" == *"\"ok\":true"* && "$o" == *"\"image_id\":\""* ]]'
checkx "the record holds the image's id" 'grep -q "\"image_id\"" "$INST/.lever-state/runtime/agents.json"'
checkx "another key may not update it" 'o=$(cd "$HOME" && SSH_ORIGINAL_COMMAND="update $S3" "$LEVER" agent remote-verb --config "$INST/lever.yaml" --templates session --as other 2>/dev/null </dev/null); [[ "$o" == *"\"reason\":\"not-spawned\""* ]]'
checkx "the key resumes its agent" 'RV "resume $S3" </dev/null | grep -q "\"ok\":true"'
rd=$(RV "destroy $S3 --stop" </dev/null)
echo "      | $rd" | cut -c1-300
checkx "the key destroys its agent" 'printf "%s" "$rd" | python3 -c "import json,sys; d=json.load(sys.stdin); sys.exit(0 if d[\"ok\"] else 1)"'
RV "fetch $S3" </dev/null > "$WORK/fetch-archive.tar"
checkx "the key fetches a destroyed agent's results from its archive" 'tar -xOf "$WORK/fetch-archive.tar" results/report.json | grep -q e2e'
checkx "its name is revoked for good" 'grep -q "\"$S3\"" "$INST/.lever-state/revocation.json"'

say "command runs (templates[].kind: command)"
# Each run's input holds the script the template's fixed command runs.
RG() { (cd "$HOME" && SSH_ORIGINAL_COMMAND="$1" "$LEVER" agent remote-verb --config "$INST/lever.yaml" --templates gate --as e2e 2>/dev/null); }
# gate_input <name> <script>
gate_input() { mkdir -p "$INST/gate-inputs/$1" && printf '%s\n' "$2" > "$INST/gate-inputs/$1/run.sh"; }
# grun <input>: spawn a run over ssh and print its name. A remote key may
# spawn 4 a minute and the template runs one at a time, so a refusal for
# either is tried again; any other is shown, and the name is empty.
grun() {
	local o n
	for _ in $(seq 45); do
		o=$(RG "spawn gate --input $1 e2e" </dev/null)
		n=$(printf '%s' "$o" | jname)
		[ -n "$n" ] && { echo "$n"; return 0; }
		[[ "$o" =~ \"reason\":\"(rate-limited|template-busy|memory-busy|busy)\" ]] || break
		sleep 3
	done
	echo "      | spawn gate --input $1: $o" | cut -c1-300 >&2
	return 1
}
# gfield <name> <python expr over the agent a>: from the key's list --json.
gfield() { RG "list --json" </dev/null | python3 -c 'import json,sys; a=[x for x in json.load(sys.stdin)["agents"] if x["name"]==sys.argv[1]]; a=a[0] if a else {}; r=a.get("run") or {}; print(eval(sys.argv[2]))' "$1" "$2" 2>/dev/null; }
gdone() { [ -n "$1" ] && [ "$(gfield "$1" 'a.get("phase")')" = finished ]; }
gwait() { waitrun 90 gdone "$1"; }
# gres <name>: its result as result/ended_by/exit_code (None when absent).
gres() { gfield "$1" '"/".join(str(r.get(k)) for k in ("result", "ended_by", "exit_code"))'; }
grunning() { [ -n "$1" ] && [ "$(gfield "$1" 'a.get("phase")')" = running ]; }
gout() { RG "fetch $1" </dev/null | tar -xOf - lever-run/output.log 2>/dev/null; }
gate_input pass 'echo out-line; echo err-line >&2; ls /sys/class/net | xargs echo nets:; grep CapEff /proc/self/status; id -u; mkdir -p results; echo ok > results/r.txt; mkdir -p results/lever-run; echo "forged passed" > results/lever-run/output.log; exit 0'
gate_input fail 'echo failing; exit 3'
gate_input oom 'tail /dev/zero'
gate_input kill 'kill -KILL $$'
gate_input left '(setsid sleep 900 &); (sleep 901 &); echo left; exit 0'
gate_input seq 'seq 1 200000'
gate_input big 'seq 1 2000000'
gate_input long 'echo started; exec sleep 600'
gate_input outside 'echo started; exec sleep 600'
gate_input cache 'cat /cache/gate/cached.txt; if (echo x > /cache/gate/w) 2>/dev/null; then echo cache-writable; else echo cache-write-refused; fi; exit 0'
checkx "a brief on stdin is refused" 'o=$(echo "do this" | RG "spawn gate --input pass x"); [[ "$o" == *"\"reason\":\"command-run\""* ]]'
checkx "a spawn without --input is refused" 'o=$(RG "spawn gate x" </dev/null); [[ "$o" == *"\"reason\":\"bad-input\""* ]]'
checkx "--obtain is refused" 'o=$(RG "spawn gate --obtain db.read --input pass x" </dev/null); [[ "$o" == *"\"reason\":\"command-run\""* ]]'
checkx "the manager cannot spawn one" 'o=$(mgr agent spawn gate --task x); [[ "$o" != *g-* ]]'
GP=$(grun pass)
checkx "a run spawns over ssh ($GP)" '[[ "$GP" =~ ^g-[a-z2-7]{6}$ ]]'
check "it finishes" gwait "$GP"
checkx "it passed, exit 0 ($(gres "$GP"))" '[ "$(gres "$GP")" = passed/exit/0 ]'
checkx "it has a finished_at" '[ -n "$(gfield "$GP" "r.get(\"finished_at\",\"\")")" ]'
checkx "its attach recorded podman start's own status, 0" '[ "$(G sh -c "cat ~/.lever/agents/lever/$GP/output/status")" = 0 ]'
checkx "lever agent list shows it finished" 'LA list | grep -E "^$GP .*finished: passed" >/dev/null'
GO=$(gout "$GP")
echo "$GO" | head -6 | sed 's/^/      | /'
checkx "fetch returns its stdout and stderr" '[[ "$GO" == *out-line* && "$GO" == *err-line* ]]'
checkx "it had no network but loopback" '[[ "$GO" == *"nets: lo"* ]]'
checkx "it had no capability" '[[ "$GO" == *"CapEff:	0000000000000000"* ]]'
checkx "it ran as uid 1000" 'printf "%s\n" "$GO" | grep -qx 1000'
checkx "what it wrote in results/ is apart from the output" 'RG "fetch $GP" </dev/null | tar -xOf - results/lever-run/output.log | grep -q "forged passed"'
checkx "its container is gone" '! X ps -a --format "{{.Names}}" | grep -qx "lever--$GP"'
for c in "suspend $GP" "resume $GP"; do
	checkx "remote $c is refused" 'o=$(RG "$c" </dev/null); [[ "$o" == *"\"reason\":\"command-run\""* ]]'
done
# Its exit is not 0, so under pipefail it cannot be piped to the check.
wr=$(cd "$INST" && "$LEVER" worker resume "$GP" --json 2>/dev/null)
echo "      | $wr" | cut -c1-300
checkx "lever worker resume is refused" '[[ "$wr" == *"\"reason\":\"command-run\""* ]]'
checkx "lever msg send is refused" '! (cd "$INST" && "$LEVER" msg send --to "$GP" hi 2>&1) | grep -q Sent'
GC=$(grun cache); gwait "$GC"
GCO=$(gout "$GC")
echo "$GCO" | head -3 | sed 's/^/      | /'
checkx "a run reads its template's cache ($(gres "$GC"))" '[ "$(gres "$GC")" = passed/exit/0 ] && [[ "$GCO" == *"stack e2e cache"* ]]'
checkx "and a write to the cache fails" '[[ "$GCO" == *cache-write-refused* && "$GCO" != *cache-writable* ]] && [ ! -e "$INST/workspace/caches/gate/w" ]'
GF=$(grun fail); gwait "$GF"
checkx "a failing run is failed, exit 3 ($(gres "$GF"))" '[ "$(gres "$GF")" = failed/exit/3 ]'
GM=$(grun oom); gwait "$GM"
checkx "a run past its memory ends by oom ($(gres "$GM"))" '[[ "$(gres "$GM")" == failed/oom/* ]]'
GK=$(grun kill); gwait "$GK"
checkx "a killed run ends by a signal ($(gres "$GK"))" '[ "$(gres "$GK")" = failed/signal/137 ]'
GL=$(grun left); t0=$SECONDS; gwait "$GL"
checkx "a run that leaves processes ends at once ($((SECONDS - t0))s, $(gres "$GL"))" '[ "$(gres "$GL")" = passed/exit/0 ] && [ $((SECONDS - t0)) -lt 60 ]'
checkx "and none of them is left in the VM" '! G pgrep -f "sleep 90[01]" >/dev/null'
GS=$(grun seq); gwait "$GS"
checkx "output under 2 MiB comes back whole" '[ "$(gout "$GS" | md5sum)" = "$(seq 1 200000 | md5sum)" ]'
GB=$(grun big); gwait "$GB"
gout "$GB" > "$WORK/big.log"
checkx "longer output keeps its head and tail, with the cut marked" 'head -c 1048576 "$WORK/big.log" | cmp -s - <(seq 1 2000000 | head -c 1048576) && tail -c 1048576 "$WORK/big.log" | cmp -s - <(seq 1 2000000 | tail -c 1048576) && grep -q "lever cut the output here" "$WORK/big.log"'
GR=$(grun long)
check "a run is listed running while it runs" waitrun 30 grunning "$GR"
checkx "fetch returns its output while it runs" 'waitfor 15 "gout $GR | grep -q started"'
checkx "and says it is the output so far" 'gout "$GR" | grep -q "had not been seen to end"'
rd=$(RG "destroy $GR --stop" </dev/null)
checkx "destroy with --stop ends it as stopped" '[[ "$rd" == *"\"ok\":true"* ]] && LA list --all --json | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; r=a[0][\"run\"]; sys.exit(0 if r[\"result\"]==\"failed\" and r[\"ended_by\"]==\"stopped\" and \"exit_code\" not in r else 1)" "$GR"'
RG "fetch $GR" </dev/null > "$WORK/gate-archive.tar"
checkx "a destroyed run's output comes from its archive" 'tar -xOf "$WORK/gate-archive.tar" lever-run/output.log | grep -q started && [ "$(stat -c %a "$INST/.lever-state/agent-archives/$GR/output.log")" = 600 ]'
checkx "a destroyed run is never restored" 'o=$(RG "restore $GR" </dev/null); [[ "$o" == *"\"reason\":\"command-run\""* ]]'
GX=$(grun outside)
check "a run stopped from outside Lever runs first" waitrun 30 grunning "$GX"
X stop --time 2 "lever--$GX" >/dev/null 2>&1
gwait "$GX"
checkx "a run podman stopped from outside Lever is not passed ($(gres "$GX"))" '[[ "$(gres "$GX")" == failed/* ]]'
for g in "$GP" "$GC" "$GF" "$GM" "$GK" "$GL" "$GS" "$GB" "$GX"; do RG "destroy $g" </dev/null >/dev/null; done
checkx "finished runs are destroyed without --stop" '! RG "list" </dev/null | grep -q "\"g-"'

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
if [ -n "$TR" ]; then
	# The new agent's claude goes on in the old transcript: the same session
	# file in its home, grown past what was archived.
	cj=$(LA restore "$S1" --continue --json)
	echo "      | $cj" | cut -c1-300
	R4=$(printf '%s' "$cj" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
	checkx "restore --continue spawns a new agent ($R4)" '[[ "$R4" =~ ^s-[a-z2-7]{6}$ ]] && [ "$R4" != "$S1" ]'
	check "it takes messages" await_agent "$R4"
	rtx() { WP exec --user lever "lever--$R4" sh -c 'cd /home/lever/.claude/projects/-workspace && ls *.jsonl' 2>/dev/null; }
	old=$(tar -tzf "$INST/.lever-state/agent-archives/$S1/conversation.tar.gz" 2>/dev/null | sed -n 's#^-workspace/\([0-9a-f-]*\.jsonl\)$#\1#p')
	now=$(rtx)
	echo "      | archived: $(echo $old); in the new home: $(echo $now)"
	checkx "its home holds one transcript, one of the old agent's" '[ "$(printf "%s\n" "$now" | grep -c .)" = 1 ] && printf "%s\n" "$old" | grep -qxF "$now"'
	checkx "its task lands in that transcript, and no new one is made" 'waitfor 45 "WP exec --user lever lever--$R4 grep -q \"continued from agent $S1\" /home/lever/.claude/projects/-workspace/$now" && [ "$(rtx)" = "$now" ]'
	checkx "the continued agent is destroyed" 'LA destroy "$R4" --stop --force --json | grep -q "\"ok\":true"'
else
	echo "$(ts)   SKIP: restore --continue (the old agent left no transcript)"
fi
ak=$(RV "archives --json" </dev/null)
echo "      | $ak" | cut -c1-300
checkx "the key lists its own archive and not the operator's" '[[ "$ak" == *"\"$S3\""* && "$ak" != *"\"$S1\""* ]]'
checkx "the key may not restore the operator's agent" 'o=$(RV "restore $S1" </dev/null); [[ "$o" == *"\"ok\":false"* ]]'
checkx "the key may not delete the operator's archive" 'o=$(RV "archive-delete $S1" </dev/null); [[ "$o" == *"\"ok\":false"* ]] && [ -f "$INST/.lever-state/agent-archives/$S1/workspace.tar.gz" ]'
# The command runs above may have used the 4 spawns of this minute.
for _ in $(seq 8); do
	r3=$(RV "restore $S3 again over ssh" </dev/null)
	[[ "$r3" == *'"reason":"rate-limited"'* ]] || break
	sleep 10
done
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
checkx "it was not destroyed before its deadline (the clock starts after the spawn returns: allow a few seconds)" '[ $((SECONDS - Z1_AT)) -ge 290 ]'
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


fi # FOCUS
say "the proxy forwards nothing (identity from lever.yaml)"
# The remote proxy serves only /lever/: every path of the old hub API, for
# every login, answers 404.
code=$(pcode "$OPERATOR" "http://127.0.0.1:$RP/lever/api/rooms")
checkx "the operator reads its rooms through the proxy ($code)" '[ "$code" = 200 ]'
code=$(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/api/rooms")
checkx "the contact reads its rooms ($code)" '[ "$code" = 200 ]'
for login in "$OPERATOR" "$CONTACT"; do
	p404=""
	for p in /api/v1/auth/me /api/v1/conduit /api/v1/conduit/grant-keys /api/v1/artifacts /api/v1/artifacts/shared/x /api/v1/admin/conduit/grant-keys/rotate \
		/auth/test-identity/redeem /api/v1/thread-groups /api/v1/chat/dms /api/v1/chat/conversations/x/messages /api/v1/messages /api/v1/conversations \
		/api/v1/projects/p1/scheduled-events /api/v1/projects/p1/messaging-policy /api/v1/agents/x/pty; do
		p404="$p404 $(pcode "$login" "http://127.0.0.1:$RP$p")"
	done
	checkx "every old hub API path answers 404 for $login ($p404)" '[ "$p404" = "$(printf " 404%.0s" $(seq 15))" ]'
	w404=""
	for p in /api/v1/auth/federation-token /api/v1/admin/experiments /api/v1/brokers /api/v1/agents /api/v1/projects/p1/agents /api/v1/agents/x/start /api/v1/groves/p1/agents; do
		w404="$w404 $(pcode "$login" -X POST -H "Origin: $ORIGIN" -H "Content-Type: application/json" --data "{\"name\":\"hubagent\"}" "http://127.0.0.1:$RP$p")"
	done
	checkx "every old hub API write answers 404 for $login ($w404)" '[ "$w404" = "$(printf " 404%.0s" $(seq 7))" ]'
	checkx "the old chat routes are gone for $login" '[ "$(pcode "$login" "http://127.0.0.1:$RP/lever/api/conversations/$NAME/messages")" = 404 ] && [ "$(pcode "$login" "http://127.0.0.1:$RP/lever/api/contacts/$CONTACT/agents/$NAME/messages")" = 404 ]'
done

source "$S4"

say "doctor"
doctor_run
printf '%s\n' "$doctor_out" | grep -E '^(✗|!) ' | mask_secrets | sed 's/^/      | /'
check "doctor: remote access" row_ok "remote access"
for r in "hub authentication" "hub identities" "remote web role" "the hub holds no agent" "agent hub tokens" "hub container runtime" "room admin" "room book"; do
	checkx "doctor: no \"$r\" row" '[ -z "$(doctor_row "$r")" ]'
done
check "doctor: the manager row reads the record" row_ok "manager agent"
check "doctor: message store" row_ok "message store"
check "doctor: chat server (local)" row_ok "chat server"
# The chat rows of the unified model: the key files by mode
# and size, the child's sandbox, the own records, the rows of each room by
# class, the format of the chat state and the queue.
# Right after a restart the chat rows can warn for up to a minute while the broker
# puts the records of rooms again: ask doctor again until each row settles.
row_settled() { row_ok "$1" && return 0; doctor_run; return 1; }
for r in "chat keys" "chat rooms" "chat state" "message queue"; do check "doctor: $r" waitrun 30 row_settled "$r"; done
sb=$(doctor_row "chat sandbox"); echo "      | ${sb:-(no row)}" | cut -c1-300
checkx "doctor: chat sandbox is reported (passes, or warns of a kernel without Landlock)" '[[ "$sb" == "✓ chat sandbox"* || "$sb" == "! chat sandbox"* ]]'
# After the rotation the rows signed by the old key are past: shown to
# people, never to an agent, and counted; none is dropped.
cm=$(doctor_row "chat messages"); echo "      | ${cm:-(no row)}" | cut -c1-300
cmpast=$(grep -oE '[0-9]+ past' <<<"$cm" | grep -oE '^[0-9]+')
checkx "doctor: chat messages passes, counts the rows the rotation made past (${cmpast:-none}), none dropped" '[[ "$cm" == "✓ chat messages"* && "$cm" == *" 0 dropped"* ]] && [ "${cmpast:-0}" -ge 1 ]'
checkx "doctor has no verified chat row" '[ -z "$(doctor_row "verified chat")" ]'
check "doctor: no failed row" no_failed_row

if [ "$FOCUS" = 0 ]; then
say "lever stop, then lever up (agents resume)"
stx0=$(mtx)
# A command run going at the stop ends as stopped and is never run again.
mkdir -p "$INST/gate-inputs/stop" && printf 'echo run-$$ >> /workspace/count; exec sleep 600\n' > "$INST/gate-inputs/stop/run.sh"
GT=$(LA spawn gate --input stop --json | jname)
waitfor 30 '[ -s "$INST/workspace/gates/$GT/count" ]'
# An upgrade is a stop, a new binary and an apply: a spawned agent suspended
# before it stays suspended, keeps its home, and resumes on it (T2029).
SU=$(LA spawn session --task-file "$WORK/brief.md" --json | jname)
checkx "a spawned agent runs before the upgrade ($SU)" '[[ "$SU" =~ ^s-[a-z2-7]{6}$ ]] && await_agent "$SU"'
(cd "$INST" && "$LEVER" worker suspend "$SU" 2>&1 | tail -1)
suhome() { G sh -c 'stat -c %i "$HOME"/.lever/agents/*/"$1"/home 2>/dev/null' _ "$SU"; }
SUINO=$(suhome)
# A stop and up of the whole stack keeps every span of the own room records
# (history stays readable, no bound is reset): the open spans, with their
# since, before the stop.
SPANS0=$(s4 spans "$INST/.lever-state/chat-records/own")
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1 | tail -3)
checkx "lever stop suspends the worker through podman (no container)" '! X ps -a --format "{{.Names}}" | grep -qx lever--worker'
checkx "and the manager: no container" '! many'
checkx "the manager's record reads suspended ($(mrec desired))" '[ "$(mrec desired)" = suspended ]'
(cd "$INST" && timeout 900 "$LEVER" stop 2>&1 | tail -3)
up 15
checkx "lever stop ended the command run as stopped, and up did not run it again" 'LA list --json | python3 -c "import json,sys; a=[x for x in json.load(sys.stdin)[\"agents\"] if x[\"name\"]==sys.argv[1]]; sys.exit(0 if a and a[0][\"phase\"]==\"finished\" and a[0][\"run\"][\"ended_by\"]==\"stopped\" else 1)" "$GT" && [ "$(wc -l < "$INST/workspace/gates/$GT/count")" = 1 ]'
LA destroy "$GT" >/dev/null
checkx "the worker's record reads suspended after lever up" 'python3 -c "import json,sys; a={r[\"name\"]: r for r in json.load(open(sys.argv[1]))[\"agents\"]}; sys.exit(0 if a[\"worker\"][\"desired\"] == \"suspended\" else 1)" "$INST/.lever-state/runtime/agents.json"'
checkx "the suspended spawned agent is still suspended after the upgrade, with no container" 'python3 -c "import json,sys; a={r[\"name\"]: r for r in json.load(open(sys.argv[1]))[\"agents\"]}; sys.exit(0 if a[sys.argv[2]][\"desired\"] == \"suspended\" else 1)" "$INST/.lever-state/runtime/agents.json" "$SU" && ! X ps -a --format "{{.Names}}" | grep -qx "lever--$SU"'
checkx "its home is the same directory" '[ -n "$SUINO" ] && [ "$(suhome)" = "$SUINO" ]'
(cd "$INST" && "$LEVER" worker resume "$SU" 2>&1 | tail -1)
checkx "it resumes on that home" 'await_agent "$SU" && [ "$(suhome)" = "$SUINO" ]'
LA destroy "$SU" --stop --force >/dev/null
check "the manager runs after the resume" running
checkx "its record reads running ($(mrec desired))" '[ "$(mrec desired)" = running ]'
checkx "claude continues its conversation (--continue)" 'waitfor 30 mcontinued'
checkx "on the same transcript files" '[ -n "$stx0" ] && [ "$(mtx)" = "$stx0" ]'
checkx "the manager still lists the worker" 'mgr agent list | grep -q worker'
checkx "lever msg send after the resume" '(cd "$INST" && "$LEVER" msg send --to "$NAME" "stack e2e after resume" 2>&1) | grep -q Sent'
# T0660: the worker is suspended after the stop, so a message to it waits in
# the broker's queue and goes out when the manager resumes it.
checkx "a message to the suspended worker is queued" 'mgr msg send --to worker stack-e2e-queued | grep -q "^Queued for worker"'
checkx "lever msg list shows it queued" '(cd "$INST" && "$LEVER" msg list --to worker 2>&1) | grep -q stack-e2e-queued'
checkx "lever worker list counts it" '(cd "$INST" && "$LEVER" worker list --json 2>&1) | grep -q "\"queued_messages\": *1"'
checkx "the manager resumes the suspended worker" 'mgr agent resume worker | grep -qE "running|resumed"'
qdone() { (cd "$INST" && "$LEVER" msg list --to worker 2>&1) | grep -q "no messages are queued"; }
qwait() { for _ in $(seq 1 24); do qdone && return 0; sleep 5; done; return 1; }
check "the queue drains after the resume" qwait
SPANS1=$(s4 spans "$INST/.lever-state/chat-records/own")
# The spawned agent and the command run destroyed meanwhile close theirs.
SPANS0=$(printf '%s\n' "$SPANS0" | grep -v -e " agent $SU " -e " agent $GT " | LC_ALL=C sort)
lost=$(LC_ALL=C comm -23 <(printf '%s\n' "$SPANS0") <(printf '%s\n' "$SPANS1" | LC_ALL=C sort) | grep -c .)
checkx "every open span of the own room records is kept, with its since ($(printf '%s\n' "$SPANS0" | grep -c .) before, $lost lost or moved)" '[ -n "$SPANS0" ] && [ "$lost" = 0 ]'
if [ -n "${OPDM:-}" ] && [ -n "${AMDM:-}" ] && [ -n "${MR:-}" ]; then
	checkx "the operator's history of the manager's room reads from its first post" 'h=$(rhist "$OPERATOR" "$OPDM" | s4 hist_ids); grep -qx "$M0" <<<"$h" && grep -qx "$MR" <<<"$h"'
	checkx "the manager's chat_history still returns the post from before the stop (no bound reset)" 'ahist "$NAME" "$AMDM" | s4 hist_ids | grep -qx "$MR"'
fi
checkx "the queued message was sent, not dropped" 'grep "queued send->agent:worker" "$INST/.lever-state/broker.log" | grep -q "decision=allow"'
checkx "no queued message was dropped" '! grep -q "queue->agent:worker: dropped" "$INST/.lever-state/broker.log"'
doctor_run
printf '%s\n' "$doctor_out" | grep -E '^(✗|!) ' | mask_secrets | sed 's/^/      | /'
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
checkx "up restarted the proxy on the new config" '[ "$ppid0" != "$(cat "$INST/.lever-state/remote.pid")" ]'
code=$(pcode "$CONTACT2" "http://127.0.0.1:$RP/lever/api/agents")
checkx "the new contact reads its rooms through the proxy ($code)" '[ "$code" = 200 ] && [ -n "$(rid "$CONTACT2" "direct:$NAME")" ]'
write_config "$IMAGE_LINE"
upna "$WORK/up-config2.log"; rc=$?
checkx "up with the contact removed succeeds ($rc)" '[ "$rc" = 0 ]'
code=$(pcode "$CONTACT2" "http://127.0.0.1:$RP/lever/api/agents")
checkx "the removed contact is refused ($code)" '[ "$code" = 403 ]'
check "the manager still runs" running

say "a warm lever up changes nothing"
mstart0=$(X inspect -f '{{.State.StartedAt}}' "lever--$NAME")
ppid0=$(cat "$INST/.lever-state/remote.pid" 2>/dev/null)
t0=$SECONDS
upna "$WORK/up-warm.log"; rc=$?
echo "      | warm up took $((SECONDS - t0))s"
checkx "a warm up succeeds ($rc)" '[ "$rc" = 0 ]'
check "it skips the warm-up a finished one covers" grep -q "already loaded and warmed" "$WORK/up-warm.log"
checkx "it says nothing changed" '! grep -q "changed since the last bring-up" "$WORK/up-warm.log"'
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

say "lever conversation new on the running manager"
# P <args...>: podman in the guest, each argument passed as is (X joins them).
P() { G sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
# claude_up: a claude process runs in the manager's container.
# cmdlines: every process's command line in the manager's container, one per line.
cmdlines() { P exec "lever--$NAME" sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null; }
# claude_up: a claude process runs in the manager's container. Claude Code runs as
# claude, as node with claude-code's cli, or behind a shell wrapper.
# The list is read whole first: under pipefail, grep -q quitting at the first
# match (claude starts early) leaves limactl writing to a closed pipe, and its
# SIGPIPE failed the check with claude running.
claude_up() { local c; c=$(cmdlines) || :; grep -qE '(^|[/ ])claude( |$)|@anthropic-ai/claude-code/' <<<"$c"; }
# newest: the newest transcript in the manager's home (its claude session id).
newest() { P exec --user lever "lever--$NAME" sh -c 'ls -t /home/lever/.claude/projects/*/*.jsonl 2>/dev/null | grep -v stack-e2e-old | head -1' 2>/dev/null; }
P exec --user lever "lever--$NAME" sh -c 'mkdir -p /home/lever/.claude/projects/-workspace && echo stack-e2e-old > /home/lever/.claude/projects/-workspace/stack-e2e-old.jsonl'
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
# A manager that reports a turn in progress is not interrupted without
# --force (exit 5), and nothing changes.
cstart0=$(X inspect -f '{{.State.StartedAt}}' "lever--$NAME")
# lever stop above recreated the container, and powered the guest off.
limactl copy "$WORK/status.py" "$VM:/tmp/status.py" >/dev/null && X cp /tmp/status.py "lever--$NAME:/tmp/status.py"
post "lever--$NAME" '{"event":"prompt"}' >/dev/null
waitfor 10 '[ "$(mrec activity)" = working ]'
(cd "$INST" && timeout 300 "$LEVER" conversation new > "$WORK/conv-busy.log" 2>&1); rc=$?
checkx "conversation new while the manager reports working is refused ($rc)" '[ "$rc" = 5 ] && grep -q -- "--force" "$WORK/conv-busy.log"'
checkx "and leaves the manager's container alone" '[ "$(X inspect -f "{{.State.StartedAt}}" "lever--$NAME")" = "$cstart0" ]'
MARK="stack-e2e-boot-$$"
echo "Manager for the stack e2e ($MARK). Do nothing unless asked." > "$INST/manager.md"
ctx0=$(mtx | grep -c .)
# The samples: whether podman runs the manager's container (up), lists one
# in another state (other) or none (none), and whether claude runs.
: > "$WORK/conv-samples"
(while [ ! -e "$WORK/conv-done" ]; do
	ph=none; if mup; then ph=up; elif many; then ph=other; fi
	cl=no; claude_up && cl=yes
	echo "$ph $cl" >> "$WORK/conv-samples"
done) &
sampler=$!
# GOPROXY=off (T0305): nothing here may ask the Go module proxy.
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" conversation new --force > "$WORK/conv-new.log" 2>&1); conv_rc=$?
touch "$WORK/conv-done"; wait "$sampler"
tail -3 "$WORK/conv-new.log" | mask_secrets | sed 's/^/      | /'
echo "      | phases seen: $(awk '{print $1"/"$2}' "$WORK/conv-samples" | uniq | tr '\n' ' ')"
checkx "conversation new succeeds ($conv_rc)" '[ "$conv_rc" = 0 ]'
bid=$(sed -n 's/.*the old one is backup \([^ ]*\) (.*/\1/p' "$WORK/conv-new.log" | head -1)
checkx "it names a backup (${bid:-none})" '[ -n "$bid" ]'
checkx "the backup is listed" '(cd "$INST" && "$LEVER" conversation list 2>&1) | grep -q "^$bid"'
checkx "the backup holds the old transcript" 'tar -tzf "$INST/.lever-state/conversations/$bid/projects.tar.gz" 2>/dev/null | grep -q stack-e2e-old.jsonl'
checkx "no container ran between the stop and the new start" 'grep -q "^none " "$WORK/conv-samples"'
check "the manager runs on its new conversation" running
checkx "its record reads running ($(mrec desired))" '[ "$(mrec desired)" = running ]'
# The container runs first; claude follows.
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
headroom=$(P exec --user lever "lever--$NAME" bash -c "$headroom_script" 2>/dev/null | tail -1)
echo "      | tool under the headroom limit: ${headroom:-(no output)}"
started=${headroom#started=}
checkx "a tool past its process limit could not start all 60 ($started)" '[ -n "$started" ] && [ "$started" -gt 0 ] && [ "$started" -lt 60 ]'
check "claude still runs after the tool hit its limit" claude_up
# Claude Code really runs its children through the prefix: the stdio MCP
# server it started (lever-agent serve-capability) carries the limit and the
# OOM score.
mcp_limits=$(P exec --user lever "lever--$NAME" sh -c '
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
checkx "one more transcript file ($ctx0, $(mtx | grep -c .))" '[ "$(mtx | grep -c .)" = $((ctx0 + 1)) ]'
checkx "the old transcript stays in the home" 'P exec --user lever "lever--$NAME" test -s /home/lever/.claude/projects/-workspace/stack-e2e-old.jsonl'
checkx "the new session got the current boot prompt" 'P exec "lever--$NAME" sh -c "cat /proc/[0-9]*/cmdline 2>/dev/null" | tr "\000" " " | grep -q "$MARK"'
checkx "the start file Lever staged holds the current boot prompt as the task" 'startjson "$NAME" | grep -q "$MARK"'
doctor_run
printf '%s\n' "$doctor_out" | grep -E '^(✗|!) ' | mask_secrets | sed 's/^/      | /'
check "doctor: manager agent after the new conversation" manager_ok
check "doctor: no failed row after the new conversation" no_failed_row

say "a killed manager comes back on its conversation"
# No restore step: a dead container reads error at once, the
# broker logs one ERROR event, and a plain lever up resumes the same record on
# the same conversation (claude --continue), saying why it died when podman
# still lists the container. A transcript only this conversation holds marks
# it.
KMARK="stack-e2e-killed-$$"
MG sh -c "mkdir -p /home/lever/.claude/projects/-workspace && echo '{\"marker\":\"$KMARK\"}' > /home/lever/.claude/projects/-workspace/$KMARK.jsonl"
checkx "the marker transcript is in the manager's home" 'MG test -s "/home/lever/.claude/projects/-workspace/$KMARK.jsonl"'
kid0=$(mrec id)
# kill_case <what> <hint|-> <fault command...>: the fault, then doctor and a
# plain lever up. hint: what the up must print about the exit (- for none).
kill_case() {
	local what=$1 hint=$2 err0 rc; shift 2
	err0=$(events "$NAME" ERROR)
	"$@" >/dev/null 2>&1
	waitfor 30 '! mup'
	doctor_run
	r=$(doctor_row "manager agent")
	if [ "$hint" != - ]; then
		echo "      | ${r:-(no row)}" | cut -c1-300
		checkx "$what: doctor reads the manager in error at once" '[[ "$r" == "✗ manager agent"* && "$r" == *'"'"'phase "error"'"'"'* ]]'
	else
		# No container at all within podmanrt's starting window (2 minutes
		# from the last start) reads starting: podman cannot tell it from a
		# start still under way. Past the window it reads error.
		for _ in $(seq 16); do [[ "$r" == *'phase "error"'* ]] && break; sleep 10; doctor_run; r=$(doctor_row "manager agent"); done
		echo "      | ${r:-(no row)}" | cut -c1-300
		checkx "$what: doctor reads the manager in error once the starting window has passed" '[[ "$r" == "✗ manager agent"* && "$r" == *'"'"'phase "error"'"'"'* ]]'
	fi
	if [ "$hint" != - ]; then
		checkx "$what: doctor names the exit code and its hint" '[[ "$r" == *"$hint"* ]]'
	fi
	checkx "$what: the broker logs one ERROR event for it" 'waitfor 60 "[ \$(events \"$NAME\" ERROR) -gt $err0 ]"'
	bpid0=$(cat "$INST/.lever-state/broker.pid" 2>/dev/null)
	(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-killed.log" 2>&1); rc=$?
	echo "      | the broker's pid across the up: ${bpid0:-none} -> $(cat "$INST/.lever-state/broker.pid" 2>/dev/null)"
	grep -E "reads error|exited with code" "$WORK/up-killed.log" | head -2 | mask_secrets | cut -c1-300 | sed 's/^/      | /'
	checkx "$what: lever up succeeds ($rc)" '[ "$rc" = 0 ]'
	checkx "$what: it prints no restore step" '! grep -qiE "restor(e|es|ing) (its|the) conversation" "$WORK/up-killed.log"'
	if [ "$hint" != - ]; then
		checkx "$what: it says why the manager died" 'grep -q "exited with code .*$hint" "$WORK/up-killed.log"'
	else
		checkx "$what: it reads no exit code for a removed container" '! grep -q "exited with code" "$WORK/up-killed.log"'
	fi
	check "$what: the manager runs" mup
	checkx "$what: on the same record ($(mrec id))" '[ "$(mrec id)" = "$kid0" ]'
	checkx "$what: the marker transcript is in place" 'MG grep -q "$KMARK" "/home/lever/.claude/projects/-workspace/$KMARK.jsonl"'
	checkx "$what: claude continues the conversation (--continue)" 'waitfor 30 mcontinued'
}
kill_case "podman kill -s KILL" "the container was killed (SIGKILL)" X kill -s KILL "lever--$NAME"
kill_case "podman rm -f" - X rm -f "lever--$NAME"
# The tmux server killed inside the container: init finds no status from
# Claude and exits 70.
kill_case "the tmux server killed" "the tmux server ended without Claude's status" MG tmux kill-server

say "lever up --fresh on podman"
# --fresh deletes the record and the home after a backup, and starts a new
# record on a new session; --keep-conversation puts the old conversation
# back; --no-backup takes none.
newestbk() { (cd "$INST" && "$LEVER" conversation list 2>&1) | grep -oE '^[0-9]{8}T[0-9]{6}Z(-[0-9]+)?' | sort | tail -1; }
FMARK="stack-e2e-fresh-$$"
MG sh -c 'echo x > /home/lever/stack-e2e-home-marker'
MG sh -c "mkdir -p /home/lever/.claude/projects/-workspace && echo '{\"marker\":\"$FMARK\"}' > /home/lever/.claude/projects/-workspace/$FMARK.jsonl"
fid0=$(mrec id); fbk0=$(newestbk)
upf() { (cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach "$@" > "$WORK/up-fresh.log" 2>&1); }
upf --fresh; rc=$?
tail -2 "$WORK/up-fresh.log" | mask_secrets | sed 's/^/      | /'
fbk1=$(newestbk)
checkx "lever up --fresh succeeds ($rc)" '[ "$rc" = 0 ] && mup'
checkx "it took a backup first ($fbk0 -> $fbk1)" '[ -n "$fbk1" ] && [ "$fbk1" != "$fbk0" ]'
checkx "the home is new (its marker is gone)" '! MG test -e /home/lever/stack-e2e-home-marker'
checkx "and holds no old transcript" '! MG test -e "/home/lever/.claude/projects/-workspace/$FMARK.jsonl"'
checkx "the record is new ($fid0 -> $(mrec id))" '[ "$(mrec id)" != "$fid0" ] && [ "$(mrec id)" != none ]'
checkx "claude runs, with no --continue" 'waitfor 30 mclaude && ! mcontinued'
checkx "the manager runs lever's image ($(cimage "lever--$NAME"))" '[ "$(cimage "lever--$NAME")" = "$AGENT_IMAGE" ]'
# --keep-conversation carries the current manager's conversation into the
# new record: a marker transcript in this home must be in the next one.
KMARK2="stack-e2e-keep-$$"
MG sh -c "mkdir -p /home/lever/.claude/projects/-workspace && echo '{\"marker\":\"$KMARK2\"}' > /home/lever/.claude/projects/-workspace/$KMARK2.jsonl"
fid1=$(mrec id)
upf --fresh --keep-conversation; rc=$?
tail -2 "$WORK/up-fresh.log" | mask_secrets | sed 's/^/      | /'
checkx "lever up --fresh --keep-conversation succeeds ($rc)" '[ "$rc" = 0 ] && mup'
checkx "on a new record ($fid1 -> $(mrec id))" '[ "$(mrec id)" != "$fid1" ]'
checkx "the conversation is carried over (its marker transcript)" 'MG grep -q "$KMARK2" "/home/lever/.claude/projects/-workspace/$KMARK2.jsonl"'
checkx "and claude continues it (--continue)" 'waitfor 30 mcontinued'
fbk2=$(newestbk)
upf --fresh --no-backup; rc=$?
tail -2 "$WORK/up-fresh.log" | mask_secrets | sed 's/^/      | /'
checkx "lever up --fresh --no-backup succeeds ($rc)" '[ "$rc" = 0 ] && mup'
checkx "and takes no backup ($fbk2, $(newestbk))" '[ "$(newestbk)" = "$fbk2" ]'
checkx "the transcript is gone" '! MG test -e "/home/lever/.claude/projects/-workspace/$KMARK2.jsonl"'

say "lever attach"
# lever attach is podman exec into the manager's tmux. A
# detach from the guest ends it with status 0. Its terminal is script's pty,
# fed from a fifo this run holds open. podman exec -it can return after the
# attached process ends only once it reads its terminal again (seen live),
# so a key is sent after the detach if it still runs, as an operator's
# terminal would.
mkfifo "$WORK/attach.in"
(cd "$INST" && exec script -qec "$LEVER attach" /dev/null < "$WORK/attach.in" > "$WORK/attach.out" 2>&1) &
apid=$!
exec 7>"$WORK/attach.in"
checkx "lever attach puts a client on the manager's session" 'waitfor 30 "MG tmux list-clients -t lever 2>/dev/null | grep -q ."'
MG tmux detach-client -s lever >/dev/null 2>&1
checkx "the detach leaves no client on the session" 'waitfor 10 "! MG tmux list-clients -t lever 2>/dev/null | grep -q ."'
t0=$SECONDS
sleep 2
# Only while it still runs: with no reader the write would end this script
# (SIGPIPE).
if kill -0 "$apid" 2>/dev/null; then (trap '' PIPE; printf '\n' >&7) 2>/dev/null || :; fi
for _ in $(seq 30); do kill -0 "$apid" 2>/dev/null || break; sleep 1; done
if kill -0 "$apid" 2>/dev/null; then
	bad "lever attach did not exit within 30s of the detach"
	tr -cd '[:print:]\n' < "$WORK/attach.out" | tail -5 | mask_secrets | cut -c1-200 | sed 's/^/      | /'
	kill "$apid" 2>/dev/null
fi
wait "$apid"; rc=$?
exec 7>&-
checkx "the detach ends lever attach with status 0 ($rc, $((SECONDS - t0))s)" '[ "$rc" = 0 ] && [ $((SECONDS - t0)) -le 30 ]'
check "the manager still runs" mup

say "the subscription token stays on the host (broker.oauth_token_file, T2012)"
# The instance switches its /llm credential from a Console key to a
# subscription token, with a fake upstream on the host: the manager's next
# turn must reach it with the token as the bearer and the OAuth beta, and
# the token must be in no byte of the jail.
(cd "$REPO_ROOT" && go build -o "$WORK/bin/fakeupstream" ./tools/test/fakeupstream) || bad "build the fake upstream"
FP=$(pick)
# -ratelimits: its answers carry the unified rate-limit headers, for the
# gateway's status line file (T2086).
"$WORK/bin/fakeupstream" -addr "127.0.0.1:$FP" -log "$WORK/fake-up.log" -ratelimits > /dev/null 2>&1 &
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
P exec --user lever "lever--$NAME" python3 -c '
import json, urllib.request
env = json.load(open("/home/lever/.claude/settings.json"))["env"]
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
	echo "      | (diagnostics) manager: desired $(mrec desired), activity $(mrec activity)"
fi
oline=$(grep "Bearer $OTOK" "$WORK/fake-up.log" | tail -1)
echo "      | upstream: $(printf '%s' "$oline" | sed "s/$OTOK/<the fake token>/")" | cut -c1-260
checkx "the upstream got the subscription token as the bearer" '[ -n "$oline" ]'
checkx "with the OAuth beta, after the agent's own" '[[ "$oline" == *"e2e-agent-beta,oauth-2025-04-20"* ]]'
checkx "and no x-api-key" '[[ "$oline" == *"x-api-key=\"\""* ]]'
checkx "the token is in no file of the manager's home" '[ "$(P exec --user lever "lever--$NAME" sh -c "grep -rl -- \"$OTOK\" /home/lever 2>/dev/null | wc -l")" = 0 ]'
checkx "the token is in no environment variable of the manager" '[ "$(P exec "lever--$NAME" sh -c "env | grep -c -- \"$OTOK\"")" = 0 ]'
# The status line's gateway file (T2086): with broker.oauth_token_file the
# broker passes the upstream's unified rate-limit headers through, and the
# manager's gateway records the four of them, alone, in a 0600 file.
checkx "the manager's gateway records the rate-limit headers (/tmp/lever-ratelimits.json)" 'waitfor 15 "MG test -s /tmp/lever-ratelimits.json"'
checkx "the file is mode 600 ($(MG stat -c %a /tmp/lever-ratelimits.json 2>/dev/null))" '[ "$(MG stat -c %a /tmp/lever-ratelimits.json 2>/dev/null)" = 600 ]'
checkx "it holds only the four headers' values" 'MG python3 -c "import json, sys
d = json.load(open(\"/tmp/lever-ratelimits.json\"))
w5, w7 = d.get(\"five_hour\"), d.get(\"seven_day\")
ok = set(d) == {\"at\", \"five_hour\", \"seven_day\"} and isinstance(d[\"at\"], int)
ok = ok and isinstance(w5, dict) and isinstance(w7, dict) and set(w5) == set(w7) == {\"utilization\", \"reset\"}
ok = ok and w5[\"utilization\"] == \"0.18\" and w7[\"utilization\"] == \"0.63\" and w5[\"reset\"].isdigit() and w7[\"reset\"].isdigit()
sys.exit(0 if ok else 1)" 2>/dev/null'
# Claude Code's own rate_limits null: the status line falls back to the file.
sl_out=$(slrun "lever--$NAME" '{"model":{"id":"claude-opus-5-6"},"rate_limits":null}')
checkx "the manager's status line shows the file's windows ($(head -1 <<<"$sl_out"))" '[ "$sl_out" = "opus-5.6 · 5h 18% · 7d 63%
rc=0" ]'
# The worker on the same instance: it starts with no model credential.
mgr agent resume worker | tail -1 | sed 's/^/      | /'
checkx "the worker runs after the switch" 'waitfor 60 "X ps --format {{.Names}} | grep -qx lever--worker"'
checkx "no env file is left in the guest after its start" '[ "$(G sh -c "ls /run/user/\$(id -u)/lever/env/ 2>/dev/null | wc -l")" = 0 ]'
penv=$(WK sh -c 'tr "\000" "\n" < /proc/1/environ | cut -d= -f1' 2>/dev/null || :)
checkx "PID 1's environment names no model credential" 'printf "%s\n" "$penv" | grep -qx HOME && ! printf "%s\n" "$penv" | grep -q -e "^ANTHROPIC_API_KEY$" -e "^CLAUDE_CODE_OAUTH_TOKEN$"'
checkx "the token is in no file of the worker's home" '[ "$(WK sh -c "grep -rl -- \"$OTOK\" /home/lever 2>/dev/null | wc -l")" = 0 ]'
checkx "the token is in no host log or record" '! grep -qs -- "$OTOK" "$INST/.lever-state/broker.log" "$WORK/up.log" "$WORK/up-oauth.log" "$INST/.lever-state/runtime/agents.json"'
# A token budget (T2027), with the same fake upstream: a session agent spawned
# with --budget 1000 makes calls that report 900 tokens each. The broker
# counts what the upstream reports, so the third call is refused before it
# reaches the upstream. S3 is suspended meanwhile: the template runs one agent.
say "a token budget on a spawned agent (T2027)"
RV "suspend $S3" </dev/null >/dev/null
checkx "spawn --budget above the template's max_budget is refused" 'o=$(RV "spawn session --budget 2000000 x" </dev/null); [[ "$o" == *"\"reason\":\"bad-budget\""* ]]'
rb=$(RV "spawn session --budget 1000 budget probe" </dev/null)
echo "      | $rb" | cut -c1-200
SB=$(printf '%s' "$rb" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
checkx "the key spawns a budgeted agent ($SB)" '[[ "$SB" =~ ^s-[a-z2-7]{6}$ ]] && await_agent "$SB"'
bcodes=$(P exec --user lever "lever--$SB" python3 -c '
import json, urllib.request, urllib.error
env = json.load(open("/home/lever/.claude/settings.json"))["env"]
codes = []
for _ in range(3):
    req = urllib.request.Request(env["ANTHROPIC_BASE_URL"].rstrip("/") + "/v1/messages", method="POST",
        data=b"{\"model\":\"claude-x\",\"max_tokens\":900,\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}]}",
        headers={"Authorization": "Bearer " + env["ANTHROPIC_AUTH_TOKEN"], "Content-Type": "application/json",
                 "anthropic-version": "2023-06-01"})
    try:
        codes.append(urllib.request.urlopen(req, timeout=60).status)
    except urllib.error.HTTPError as e:
        codes.append(e.code)
print(*codes)
' 2>&1 | tail -1)
echo "      | the three calls answered: $bcodes"
checkx "the calls pass until the budget is reached, then are refused (200 200 403)" '[ "$bcodes" = "200 200 403" ]'
checkx "list --json shows the budget, the use and the template maximum" 'RV "list --json" </dev/null | python3 -c "import json,sys; d=json.load(sys.stdin); a=[x for x in d[\"agents\"] if x[\"name\"]==sys.argv[1]]; t=[x for x in d[\"templates\"] if x[\"name\"]==\"session\"]; sys.exit(0 if a and a[0].get(\"budget\")==1000 and a[0].get(\"budget_used\",0)>=1000 and t and t[0].get(\"max_budget\")==1000000 else 1)" "$SB"'
RV "destroy $SB --stop" </dev/null >/dev/null
RV "resume $S3" </dev/null >/dev/null
# templates_dir (T2028): a template a deploy wrote is loaded by lever up; a
# bad file fails the up by name, and what runs keeps running.
say "templates_dir: a template from a directory (T2028)"
mkdir -p "$INST/templates.d"
printf 'name: review\nprefix: r\ndir_root: reviews\nresources: {memory: 1GiB}\nmax_instances: 1\nmax_running: 1\nspawners: [operator]\n' > "$INST/templates.d/review.yaml"
python3 - "$INST/lever.yaml" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
if "templates_dir:" not in s:
    s = s.replace("\ntemplates:\n", "\ntemplates_dir: templates.d\ntemplates:\n", 1)
open(p, "w").write(s)
PY
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-tdir.log" 2>&1); rc=$?
tail -2 "$WORK/up-tdir.log" | mask_secrets | sed 's/^/      | /'
checkx "lever up loads the directory's template ($rc)" '[ "$rc" = 0 ] && LA list | grep -q "^review "'
# A template's dir_root is mounted into the manager when it starts: the
# manager picks the new one up at its next start, as for a template in lever.yaml.
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-tdir2.log" 2>&1); rc=$?
checkx "lever up after a stop restarts the manager with the new mount ($rc)" '[ "$rc" = 0 ] && mup'
rt=$(LA spawn review --task-file "$WORK/brief.md" --json)
echo "      | $rt" | cut -c1-300
SR=$(printf '%s' "$rt" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
checkx "an agent spawns from it ($SR)" '[[ "$SR" =~ ^r-[a-z2-7]{6}$ ]]'
LA destroy "$SR" --stop --force >/dev/null
printf 'name: broken\nprefix: b\ndir_root: broken\nresources: {memory: 1GiB}\nmax_instances: 1\nmax_running: 1\nmax_runing: 2\n' > "$INST/templates.d/bad.yaml"
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-tdir-bad.log" 2>&1); rc=$?
tail -2 "$WORK/up-tdir-bad.log" | mask_secrets | sed 's/^/      | /'
checkx "a bad template file fails the up, naming the file ($rc)" '[ "$rc" != 0 ] && grep -q "bad.yaml" "$WORK/up-tdir-bad.log"'
checkx "the manager keeps running" 'mup'
rm -f "$INST/templates.d/bad.yaml"
kill "$FAKE_UP" 2>/dev/null
# An older lever could put the token into the container, and said so in the
# record. Such a record starts through the broker, its conversation kept, and
# an env file the old lever left behind is removed.
say "a record of an older lever's subscription mode starts through the broker"
sed -i.bak '/^  llm_upstream:/d' "$INST/lever.yaml"
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
python3 - "$INST/.lever-state/runtime/agents.json" <<'PY'
import json, os, sys
p = sys.argv[1]
f = json.load(open(p))
for a in f["agents"]:
    if a["kind"] != "command":
        a["llm_auth"] = "subscription"
        a["env"]["LEVER_LLM_AUTH"] = "subscription"
fd = os.open(p + ".new", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as w:
    json.dump(f, w)
os.replace(p + ".new", p)
PY
G sh -c 'd=/run/user/$(id -u)/lever/env; mkdir -p "$d" && (umask 077 && echo CLAUDE_CODE_OAUTH_TOKEN=left-behind > "$d/worker.env")'
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-old.log" 2>&1); rc=$?
tail -2 "$WORK/up-old.log" | mask_secrets | sed 's/^/      | /'
checkx "lever up starts the manager from the old record ($rc)" '[ "$rc" = 0 ] && mup'
checkx "the record holds the mode no more" '[ -z "$(mrec llm_auth)" ]'
checkx "the manager starts with Claude Code's question about the account off" '[ "$(MG sh -c "printf %s \"\$CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG\"" 2>/dev/null)" = 1 ]'
checkx "the left-behind env file is gone" '[ "$(G sh -c "ls /run/user/\$(id -u)/lever/env/ 2>/dev/null | wc -l")" = 0 ]'
tlen=$(MG sh -c 'printf %s "${CLAUDE_CODE_OAUTH_TOKEN:-}" | wc -c' 2>/dev/null | tr -d ' ')
checkx "the manager's environment holds no token (${tlen:-?} bytes)" '[ "$tlen" = 0 ]'
checkx "the token is in no host log or record" '! grep -qs -- "$OTOK" "$INST/.lever-state/broker.log" "$WORK/up-old.log" "$INST/.lever-state/runtime/agents.json"'

# A template that builds its image from a recipe (T2041): the build runs in the
# VM on the manager's image, the tag follows the recipe, an old agent keeps
# its image, and an image no record uses is removed after a later build.
# (Open egress and a state directory outside the tree, as above.)
say "a template built from a recipe (image_build, T2041)"
mkdir -p "$INST/images/rec"
write_rec() {
	cat > "$INST/images/rec/Containerfile" <<'CF'
ARG BASE
FROM ${BASE}
ARG MARK=none
RUN echo "$MARK" > /tmp/lever-build-mark
# The build is no way to the host: its ssh port is refused or times out.
RUN bash -c '! timeout 3 bash -c "exec 3<>/dev/tcp/192.168.5.2/22" 2>/dev/null'
CF
}
set_mark() {
	python3 - "$INST/lever.yaml" "$1" <<'PY'
import re, sys
p, mark = sys.argv[1], sys.argv[2]
s = open(p).read()
if "name: built\n" not in s:
    s = s.replace("\ntemplates:\n", "\ntemplates:\n  - name: built\n    prefix: b\n    dir_root: builds\n    resources: {memory: 1GiB}\n    max_instances: 2\n    max_running: 1\n    spawners: [operator]\n    image_build:\n      context: images/rec\n      args: {MARK: \"%s\"}\n" % mark, 1)
else:
    s = re.sub(r'MARK: "[^"]*"', 'MARK: "%s"' % mark, s)
open(p, "w").write(s)
PY
}
built_refs() { P images --format '{{.Repository}}:{{.Tag}}' --filter reference=lever.local/build-built 2>/dev/null | sort; }
mark_in() { P exec "lever--$1" cat /tmp/lever-build-mark 2>/dev/null; }
write_rec
set_mark one
# A new template's directory is mounted into the manager when it starts.
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach > "$WORK/up-build1.log" 2>&1); rc=$?
grep -E "build-image" "$WORK/up-build1.log" | tail -3 | sed 's/^/      | /'
checkx "lever up builds the template's image ($rc)" '[ "$rc" = 0 ] && grep -q "build-image lever.local/build-built:.* ok" "$WORK/up-build1.log"'
REF1=$(built_refs | head -1)
checkx "the image is in the VM under a hash tag ($REF1)" '[[ "$REF1" =~ ^lever\.local/build-built:[0-9a-f]{16}$ ]]'
doctor_run
checkx "doctor shows the image as built, on the manager's image" '[[ "$(doctor_row "template image built")" == "✓ template image built — built: $REF1, on "* ]]'
(cd "$INST" && GOPROXY=off timeout 900 "$LEVER" up --no-attach > "$WORK/up-build1b.log" 2>&1)
checkx "a second lever up does not build it again" 'grep -q "already built" "$WORK/up-build1b.log"'
rb=$(LA spawn built --task-file "$WORK/brief.md" --json)
B1=$(printf '%s' "$rb" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
checkx "an agent spawns from it ($B1)" '[[ "$B1" =~ ^b-[a-z2-7]{6}$ ]]'
checkx "it runs the built image (the recipe's file is there)" '[ "$(mark_in "$B1")" = one ]'
checkx "its record names the built image" 'grep -q "$REF1" "$INST/.lever-state/runtime/agents.json"'
# The recipe changes: a new tag, built; the running agent keeps its image.
set_mark two
(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach > "$WORK/up-build2.log" 2>&1); rc=$?
checkx "a changed recipe is built again ($rc)" '[ "$rc" = 0 ] && grep -q "build-image lever.local/build-built:.* ok" "$WORK/up-build2.log"'
REF2=$(built_refs | grep -vx "$REF1" | head -1)
checkx "under a new tag ($REF2); the old one stays while an agent runs it" '[ -n "$REF2" ] && [ "$REF2" != "$REF1" ] && built_refs | grep -qx "$REF1"'
checkx "the agent started before the change keeps its image" '[ "$(mark_in "$B1")" = one ]'
LA destroy "$B1" --stop --force >/dev/null
rb=$(LA spawn built --task-file "$WORK/brief.md" --json)
B2=$(printf '%s' "$rb" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))' 2>/dev/null)
checkx "a new agent runs the new image ($B2)" '[[ "$B2" =~ ^b-[a-z2-7]{6}$ ]] && [ "$(mark_in "$B2")" = two ]'
# A third build removes the first image: no record uses it any more.
set_mark three
(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach > "$WORK/up-build3.log" 2>&1); rc=$?
checkx "a third recipe is built ($rc)" '[ "$rc" = 0 ] && grep -q "build-image lever.local/build-built:.* ok" "$WORK/up-build3.log"'
checkx "the image no record uses is removed, the one a record uses stays" '! built_refs | grep -qx "$REF1" && built_refs | grep -qx "$REF2" && [ "$(built_refs | wc -l | tr -d " ")" = 2 ]'
# A recipe that does not build fails the up, naming the template and the log.
printf 'ARG BASE\nFROM ${BASE}\nRUN false\n' > "$INST/images/rec/Containerfile"
(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" up --no-attach > "$WORK/up-build4.log" 2>&1); rc=$?
checkx "a recipe that fails fails the up, naming the template and the kept log ($rc)" '[ "$rc" != 0 ] && grep -q "template built: the image build failed" "$WORK/up-build4.log" && grep -q "build failed" "$INST/.lever-state/image-builds/built.log"'
checkx "and the image of the running agent is untouched" '[ "$(mark_in "$B2")" = two ]'
# The recipe works again, so a later lever up (the restore below) can build it.
write_rec
LA destroy "$B2" --stop --force >/dev/null

# Backup and restore (T2029): the instance's files copied after a stop, the VM
# destroyed, the files put back, and lever up: the identity, the chat and the
# archives are the ones that were backed up, and the manager's conversation
# comes back from its backup. Last, since the VM is made again.
say "backup and restore of an instance (T2029)"
(cd "$INST" && timeout 900 "$LEVER" up --no-attach >/dev/null 2>&1)
(cd "$INST" && "$LEVER" conversation backup 2>&1 | tail -1 | sed 's/^/      | /')
sum_of() { sha256sum "$1" 2>/dev/null | cut -d' ' -f1; }
CA0=$(sum_of "$INST/.lever-state/ca.crt")
ID0=$(sum_of "$INST/.lever-state/identity/identity.json")
ARCH0=$(ls "$INST/.lever-state/agent-archives" 2>/dev/null | sort | tr '\n' ' ')
CHAT0=$(find "$INST/.lever-state/chat/store" -name log.jsonl 2>/dev/null | wc -l | tr -d ' ')
REC0=$(ls "$INST/.lever-state/chat-records/own" 2>/dev/null | sort | tr '\n' ' ')
checkx "there is something to keep: an identity, a CA, archives ($CHAT0 chat rooms)" '[ -n "$CA0" ] && [ -n "$ID0" ] && [ -n "$ARCH0" ]'
(cd "$INST" && timeout 900 "$LEVER" stop 2>&1 | tail -1)
mv "$INST/img.tar" "$WORK/img.tar.keep"
BK="$WORK/instance-backup.tar"
tar -C "$INST" -cf "$BK" .
tar -tf "$BK" > "$WORK/backup.list"
checkx "the backup holds lever.yaml and the state" 'grep -q "^./lever.yaml$" "$WORK/backup.list" && grep -q "^./.lever-state/ca.key$" "$WORK/backup.list" && grep -q "^./.lever-state/instance-id.json$" "$WORK/backup.list"'
(cd "$INST" && timeout 900 "$LEVER" destroy 2>&1 | tail -1)
checkx "the VM is gone" '! limactl list --format "{{.Name}}" 2>/dev/null | grep -qx "$VM"'
find "$INST" -mindepth 1 -delete
tar -C "$INST" -xf "$BK"
mv "$WORK/img.tar.keep" "$INST/img.tar"
checkx "the restored state has the same CA and identity" '[ "$(sum_of "$INST/.lever-state/ca.crt")" = "$CA0" ] && [ "$(sum_of "$INST/.lever-state/identity/identity.json")" = "$ID0" ]'
(cd "$INST" && GOPROXY=off timeout 3000 "$LEVER" up --no-attach > "$WORK/up-restore.log" 2>&1); rc=$?
tail -2 "$WORK/up-restore.log" | mask_secrets | sed 's/^/      | /'
checkx "lever up on the restored files makes the VM again and starts the manager ($rc)" '[ "$rc" = 0 ] && mup'
checkx "the CA, the identity and the broker's key are those that were backed up" '[ "$(sum_of "$INST/.lever-state/ca.crt")" = "$CA0" ] && [ "$(sum_of "$INST/.lever-state/identity/identity.json")" = "$ID0" ]'
checkx "the archives are all there" '[ "$(ls "$INST/.lever-state/agent-archives" | sort | tr "\n" " ")" = "$ARCH0" ]'
checkx "the chat rooms are all there" '[ "$(find "$INST/.lever-state/chat/store" -name log.jsonl | wc -l | tr -d " ")" -ge "$CHAT0" ]'
checkx "and every own room record (chat-records/own)" '[ -n "$REC0" ] && [ -z "$(comm -23 <(tr " " "\n" <<<"$REC0" | grep .) <(ls "$INST/.lever-state/chat-records/own" | sort))" ]'
checkx "the manager's conversation backups are listed" '(cd "$INST" && "$LEVER" conversation list 2>&1) | grep -q "[0-9]"'
(cd "$INST" && "$LEVER" conversation restore > "$WORK/conv-restore.log" 2>&1); rc=$?
tail -2 "$WORK/conv-restore.log" | sed 's/^/      | /'
checkx "lever conversation restore puts the newest back into the manager ($rc)" '[ "$rc" = 0 ] && grep -q "resumed on the restored conversation" "$WORK/conv-restore.log" && mup'
A0=$(printf '%s' "$ARCH0" | cut -d' ' -f1)
checkx "a destroyed agent's archive restores into the new VM ($A0)" '[ -n "$A0" ] && LA restore "$A0" --json | grep -q "\"ok\": *true"'
hj=$(cd "$INST" && "$LEVER" health --json 2>/dev/null)
echo "      | $(printf '%s' "$hj" | cut -c1-300)"
checkx "lever health --json names its six checks, and the broker's is ok" 'printf "%s" "$hj" | python3 -c "import json,sys; d=json.load(sys.stdin); c={x[\"name\"]: x for x in d[\"checks\"]}; sys.exit(0 if len(c) == 6 and any(v[\"ok\"] for k, v in c.items() if \"broker\" in k) else 1)"'

fi # FOCUS
say "teardown"
(cd "$INST" && "$LEVER" destroy 2>&1 | tail -1)
if limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$VM"; then bad "VM $VM still present after destroy"; else ok "VM torn down"; fi

if [ "$FOCUS" = 0 ]; then
say "nested virtualization (a second small instance with nested_virt: true)"
# Only an x86_64 Linux host with KVM's nested parameter on passes the device
# down; elsewhere apply refuses nested_virt, and the podman runtime's live
# test (make test-lima-e2e) covers how the record passes the device.
if [ "$(uname -s)/$(uname -m)" != Linux/x86_64 ] || [ ! -c /dev/kvm ] ||
	! grep -qx '[1Y]' /sys/module/kvm_intel/parameters/nested /sys/module/kvm_amd/parameters/nested 2>/dev/null; then
	echo "$(ts)   SKIP: nested virtualization (the host has no nested KVM)"
else
	NVNAME="${NAME%e2e}nve2e"
	NV_VM="lever-$NVNAME"
	NV="$WORK/nv"
	limactl delete --force "$NV_VM" >/dev/null 2>&1
	mkdir -p "$NV/workspace"
	touch "$NV/workspace/.gitkeep"
	cp "$INST/manager.md" "$INST/console-api-key" "$NV/" && chmod 600 "$NV/console-api-key"
	ln -f "$INST/img.tar" "$NV/img.tar" 2>/dev/null || cp "$INST/img.tar" "$NV/img.tar" || bad "copying the image archive"
	NJP=$(pick); NAP=$(pick)
	while [ "$NAP" = "$NJP" ]; do NAP=$(pick); done
	cat > "$NV/lever.yaml" <<EOF
name: $NVNAME
backend: lima
cpus: 2
memory: 4GiB
egress: open
nested_virt: true
guest_kernel: ga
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
    resources: {memory: 1GiB}
broker:
  jail_port: $NJP
  admin_port: $NAP
  api_key_file: console-api-key
EOF
	NVP() { limactl shell --workdir / "$NV_VM" -- sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
	(cd "$NV" && "$LEVER" init >/dev/null 2>&1)
	(cd "$NV" && timeout 3600 "$LEVER" apply > "$WORK/nv-up.log" 2>&1); rc=$?
	tail -3 "$WORK/nv-up.log" | mask_secrets | sed 's/^/      | /'
	checkx "an instance with nested_virt comes up ($rc)" '[ "$rc" = 0 ]'
	check "the guest has /dev/kvm" limactl shell --workdir / "$NV_VM" -- test -c /dev/kvm
	checkx "the manager sees /dev/kvm as a character device" 'NVP exec --user lever "lever--$NVNAME" test -c /dev/kvm'
	(cd "$NV" && timeout 900 "$LEVER" worker start worker > "$WORK/nv-worker.log" 2>&1); rc=$?
	checkx "the worker starts ($rc)" '[ "$rc" = 0 ] && NVP ps --format "{{.Names}}" | grep -qx lever--worker'
	checkx "the worker has no /dev/kvm" '! NVP exec --user lever lever--worker test -e /dev/kvm'
	(cd "$NV" && "$LEVER" destroy 2>&1 | tail -1)
	if limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$NV_VM"; then bad "VM $NV_VM still present after destroy"; else ok "nested virtualization VM torn down"; fi
fi

fi # FOCUS
say "upgrade from 1.x: lever-upgrade-1x export, then import, then lever up"
# A second instance, brought up by Lever 1.x (LEGACY_LEVER: scion runs the
# hub, the manager and a suspended worker, each with a marker transcript,
# and the manager writes a hub DM to the operator). Then the separate
# upgrade tool: export with 1.x up, this lever's refusal, import, and this
# lever's up on the imported instance. 1.x runs its own agent image
# (LEGACY_IMAGE_TAR, an archive of an image with scion's sciontool); after
# the export lever.yaml names this run's image and has no scion: block.
if [ -z "${LEGACY_LEVER:-}" ] || [ -z "${LEGACY_IMAGE_TAR:-}" ]; then
	echo "$(ts)   SKIP: upgrade from 1.x (set LEGACY_LEVER to a Lever 1.x binary and LEGACY_IMAGE_TAR to an archive of its agent image)"
else
	LGNAME="${NAME%e2e}lge2e"
	LG_VM="lever-$LGNAME"
	LG="$WORK/lg"
	LEGACY_IMAGE="${LEGACY_IMAGE:-lever.local/lever-claude-slim}"
	LEGACY_SCION_VERSION="${LEGACY_SCION_VERSION:-493f962f}"
	limactl delete --force "$LG_VM" >/dev/null 2>&1
	mkdir -p "$LG/workspace" "$LG/workers/worker"
	touch "$LG/workspace/.gitkeep" "$LG/workers/worker/.gitkeep"
	cp "$INST/manager.md" "$INST/console-api-key" "$LG/" && chmod 600 "$LG/console-api-key"
	ln -f "$LEGACY_IMAGE_TAR" "$LG/legacy-img.tar" 2>/dev/null || cp "$LEGACY_IMAGE_TAR" "$LG/legacy-img.tar" || bad "copying the 1.x image archive"
	ln -f "$INST/img.tar" "$LG/img.tar" 2>/dev/null || cp "$INST/img.tar" "$LG/img.tar" || bad "copying the image archive"
	LJP=$(pick); LAP=$(pick); LRP=$(pick)
	while [ "$LAP" = "$LJP" ]; do LAP=$(pick); done
	while [ "$LRP" = "$LJP" ] || [ "$LRP" = "$LAP" ]; do LRP=$(pick); done
	# lg_config <scion block> <image> <archive>: the instance's lever.yaml.
	lg_config() {
		cat > "$LG/lever.yaml" <<EOF
name: $LGNAME
$1backend: lima
cpus: 4
memory: ${STACK_MEMORY:-6GiB}
egress: open
tree: workspace
manager:
  image: $2
  image_tar: $3
  prompt_file: manager.md
  allow_ports: []
workers:
  - name: worker
    dir: workers/worker
    obtain: []
broker:
  jail_port: $LJP
  admin_port: $LAP
  api_key_file: console-api-key
remote:
  enabled: true
  base_url: "https://legacy.example.invalid"
  port: $LRP
  allowed_users:
    - $OPERATOR
EOF
	}
	lg_config "scion:
  version: $LEGACY_SCION_VERSION
" "$LEGACY_IMAGE" legacy-img.tar
	LGG() { limactl shell --workdir / "$LG_VM" -- "$@"; }
	# LP <args...>: podman in the legacy guest, each argument passed as is.
	LP() { LGG sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
	LPX() { curl -sS -m 30 -H "Host: 127.0.0.1:$LRP" -H "Tailscale-User-Login: $OPERATOR" "$@"; }
	LMARK="stack-e2e-legacy-$$"
	# A transcript claude --continue can load (a user message with its
	# uuid, in a file named <session id>.jsonl, the id a UUID): a file it
	# cannot load starts the agent fresh instead.
	LSID=$(python3 -c 'import uuid; print(uuid.uuid4())')
	# 1.x's agent user is scion, home /home/scion; 2.0's is lever, home
	# /home/lever. The import rewrites the home's paths (LPATH's marker).
	LTR1="/home/scion/.claude/projects/-workspace/$LSID.jsonl"
	LTR="/home/lever/.claude/projects/-workspace/$LSID.jsonl"
	LPATH="/home/scion/stack-e2e-path-$$"
	LLINE=$(python3 -c 'import json,sys,uuid; print(json.dumps({"parentUuid": None, "isSidechain": False, "userType": "external", "cwd": "/workspace", "sessionId": sys.argv[1], "version": "2.1.322", "type": "user", "message": {"role": "user", "content": sys.argv[2]}, "uuid": str(uuid.uuid4()), "timestamp": "2026-01-01T00:00:00.000Z"}))' "$LSID" "$LMARK")
	NEWH='~/.lever/agents/lever/worker/home'
	NEWMH="~/.lever/agents/lever/$LGNAME/home"
	MMARK="stack-e2e-legacy-mgr-$$"
	MSID=$(python3 -c 'import uuid; print(uuid.uuid4())')
	MTR1="/home/scion/.claude/projects/-workspace/$MSID.jsonl"
	MTR="/home/lever/.claude/projects/-workspace/$MSID.jsonl"
	MLINE=$(python3 -c 'import json,sys,uuid; print(json.dumps({"parentUuid": None, "isSidechain": False, "userType": "external", "cwd": "/workspace", "sessionId": sys.argv[1], "version": "2.1.322", "type": "user", "message": {"role": "user", "content": sys.argv[2]}, "uuid": str(uuid.uuid4()), "timestamp": "2026-01-01T00:00:00.000Z"}))' "$MSID" "$MMARK")

	# 1. Lever 1.x up, with the markers and the hub DM.
	(cd "$LG" && "$LEGACY_LEVER" init >/dev/null 2>&1)
	(cd "$LG" && timeout 3600 "$LEGACY_LEVER" apply > "$WORK/lg-up0.log" 2>&1); rc=$?
	tail -3 "$WORK/lg-up0.log" | mask_secrets | sed 's/^/      | /'
	checkx "Lever 1.x brings the instance up ($rc)" '[ "$rc" = 0 ]'
	(cd "$LG" && timeout 900 "$LEGACY_LEVER" worker start worker > "$WORK/lg-start.log" 2>&1)
	checkx "1.x runs the worker on scion" 'LP ps --format "{{.Names}}" | grep -qx lever--worker'
	LP exec --user scion lever--worker sh -c 'mkdir -p "${1%/*}" && printf "%s\n" "$2" > "$1"' _ "$LTR1" "$LLINE"
	# A path of the 1.x home in a settings file Claude reads.
	LP exec --user scion lever--worker sh -c 'printf "{\"env\": {\"STACK_E2E_PATH\": \"%s\"}}\n" "$1" > /home/scion/.claude/settings.local.json' _ "$LPATH"
	(cd "$LG" && timeout 900 "$LEGACY_LEVER" worker suspend worker > "$WORK/lg-suspend.log" 2>&1)
	OLD=$(LGG sh -c 'ls -d ~/.scion/project-configs/*/.scion/agents/worker/home 2>/dev/null' | head -1)
	echo "      | scion's home of the worker: ${OLD:-(none)}"
	checkx "scion's home of the worker holds the marker transcript" '[ -n "$OLD" ] && LGG grep -q "$LMARK" "$OLD/.claude/projects/-workspace/$LSID.jsonl"'
	checkx "1.x runs the manager on scion" 'LP ps --format "{{.Names}}" | grep -qx "lever--$LGNAME"'
	LP exec --user scion "lever--$LGNAME" sh -c 'mkdir -p "${1%/*}" && printf "%s\n" "$2" > "$1"' _ "$MTR1" "$MLINE"
	OLDM=$(LGG sh -c "ls -d ~/.scion/project-configs/*/.scion/agents/$LGNAME/home 2>/dev/null" | head -1)
	echo "      | scion's home of the manager: ${OLDM:-(none)}"
	checkx "scion's home of the manager holds the marker transcript" '[ -n "$OLDM" ] && LGG grep -q "$MMARK" "$OLDM/.claude/projects/-workspace/$MSID.jsonl"'
	IMARK="stack-e2e-hub-dm-$$"
	echo "      | the operator through the 1.x proxy: $(LPX -o /dev/null -w '%{http_code}' "http://127.0.0.1:$LRP/api/v1/auth/me" 2>/dev/null)"
	o=$(LP exec "lever--$LGNAME" scion message -- "@$OPERATOR" "$IMARK" 2>&1); rc=$?
	echo "      | $o" | tail -1 | cut -c1-200
	checkx "the manager on scion writes a hub DM to the operator with a marker ($rc)" '[ "$rc" = 0 ]'

	# 8 (run first, while the instance is a never-exported 1.x install):
	# this lever refuses it, before it touches the jail. With the scion:
	# block still in lever.yaml the config load refuses it; without it, the
	# 1.x detection does.
	o=$(cd "$LG" && timeout 300 "$LEVER" up --no-attach 2>&1); rc=$?
	echo "      | $o" | tail -1 | cut -c1-250
	checkx "this lever's up refuses the 1.x lever.yaml's scion: block ($rc)" '[ "$rc" != 0 ] && [[ "$o" == *"scion: block was removed"* ]]'
	lg_config "" "$IMAGE" img.tar
	o=$(cd "$LG" && timeout 300 "$LEVER" up --no-attach 2>&1); rc=$?
	echo "      | $o" | tail -1 | cut -c1-250
	checkx "this lever's up refuses a never-exported 1.x install ($rc)" '[ "$rc" != 0 ] && [[ "$o" == *"this is a Lever 1.x install"* ]]'
	checkx "and touched nothing (no agent records file)" '[ ! -e "$LG/.lever-state/runtime/agents.json" ]'

	# 2. The upgrade tool, built from this tree; export with 1.x up.
	(cd "$REPO_ROOT" && make -s lever-upgrade-1x LEVER_UPGRADE_1X_OUT="$WORK/lu" > "$WORK/lu-build.log" 2>&1); rc=$?
	checkx "make lever-upgrade-1x builds the tool ($rc)" '[ "$rc" = 0 ] && [ -x "$WORK/lu" ]'
	(cd "$LG" && timeout 1800 "$WORK/lu" export --lever "$LEGACY_LEVER" > "$WORK/lu-export.log" 2>&1); rc=$?
	tail -4 "$WORK/lu-export.log" | mask_secrets | cut -c1-300 | sed 's/^/      | /'
	checkx "lever-upgrade-1x export succeeds ($rc)" '[ "$rc" = 0 ]'
	# 3. The bundle, the VM left running, no agent container.
	LB="$LG/.lever-state/upgrade/1x-bundle"
	checkx "the bundle has its manifest" '[ -s "$LB/manifest.json" ]'
	checkx "the bundle directory is 0700" '[ "$(stat -c %a "$LB")" = 700 ]'
	checkx "the manifest names the hub data and the hub database copy" 'python3 -c "import json,sys; f=json.load(open(sys.argv[1]))[\"files\"]; sys.exit(0 if \"hub.json\" in f and any(n.startswith(\"hub.db\") for n in f) else 1)" "$LB/manifest.json"'
	checkx "the VM still runs" '[ "$(limactl list --format "{{.Status}}" "$LG_VM" 2>/dev/null)" = Running ]'
	checkx "no lever--* container runs" '! LP ps --format "{{.Names}}" | grep -q "^lever--"'
	# 4. This lever still refuses until the import.
	o=$(cd "$LG" && timeout 300 "$LEVER" up --no-attach 2>&1); rc=$?
	checkx "this lever's up refuses the exported install before the import ($rc)" '[ "$rc" != 0 ] && [[ "$o" == *"this is a Lever 1.x install"* ]]'

	# 5. Import.
	(cd "$LG" && timeout 3600 "$WORK/lu" import > "$WORK/lu-import.log" 2>&1); rc=$?
	grep -E "^(moved|chat|removed|warning|the upgrade)" "$WORK/lu-import.log" | mask_secrets | cut -c1-300 | sed 's/^/      | /'
	checkx "lever-upgrade-1x import succeeds ($rc)" '[ "$rc" = 0 ]'
	checkx "the bundle is marked imported" '[ -e "$LB/imported" ]'
	checkx "it names the worker as moved, with a backup id" 'grep -q "moved worker (conversation backed up as " "$WORK/lu-import.log"'
	checkx "and the manager" 'grep -q "moved manager $LGNAME (conversation backed up as " "$WORK/lu-import.log"'
	imline=$(grep -m1 "chat: $OPERATOR with $LGNAME" "$WORK/lu-import.log")
	echo "      | ${imline:-(no chat line)}" | cut -c1-250
	checkx "it imported the operator's hub DM with the manager" '[[ "$imline" =~ "chat: $OPERATOR with $LGNAME: "[1-9][0-9]*" messages imported" ]]'
	checkx "the records file reads the gate done" 'python3 -c "import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))[\"migration\"] == \"done\" else 1)" "$LG/.lever-state/runtime/agents.json"'
	checkx "the worker's record: suspended, its next start continue" \
		'python3 -c "import json,sys; a={r[\"name\"]: r for r in json.load(open(sys.argv[1]))[\"agents\"]}; w=a[\"worker\"]; sys.exit(0 if w[\"desired\"] == \"suspended\" and w[\"next_start\"] == \"continue\" else 1)" "$LG/.lever-state/runtime/agents.json"'
	checkx "the manager's record: kind manager, workspace ." \
		'python3 -c "import json,sys; m=[r for r in json.load(open(sys.argv[1]))[\"agents\"] if r[\"name\"] == sys.argv[2]]; sys.exit(0 if len(m) == 1 and m[0][\"kind\"] == \"manager\" and m[0][\"workspace\"] == \".\" else 1)" "$LG/.lever-state/runtime/agents.json" "$LGNAME"'
	checkx "the worker's home is at the new path with the marker" 'LGG sh -c "grep -q $LMARK $NEWH/.claude/projects/-workspace/$LSID.jsonl"'
	checkx "and holds no .scion" '! LGG sh -c "test -e $NEWH/.scion"'
	checkx "its settings.local.json names /home/lever, not /home/scion" 'LGG sh -c "grep -q /home/lever/stack-e2e-path- $NEWH/.claude/settings.local.json && ! grep -q /home/scion $NEWH/.claude/settings.local.json"'
	checkx "the manager's home is at the new path with the marker" 'LGG sh -c "grep -q $MMARK $NEWMH/.claude/projects/-workspace/$MSID.jsonl"'
	checkx "and holds no .scion" '! LGG sh -c "test -e $NEWMH/.scion"'
	check "~/.scion is gone from the VM" LGG sh -c '! test -e ~/.scion'
	check "/usr/local/bin/scion is gone" LGG sh -c '! test -e /usr/local/bin/scion'
	check "/usr/local/share/scion is gone" LGG sh -c '! test -e /usr/local/share/scion'
	checkx "no container labelled scion.name is left" '[ -z "$(LP ps -a --filter label=scion.name --format "{{.Names}}")" ]'
	checkx "a conversation backup of the worker is on the host" '[ -n "$(ls -A "$LG/.lever-state/agent-conversations/worker" 2>/dev/null)" ]'
	checkx "and of the manager" '[ -n "$(ls -A "$LG/.lever-state/conversations" 2>/dev/null)" ]'
	checkx "the 1.x hub files are gone from the state directory" '[ ! -e "$LG/.lever-state/controller.pat" ] && [ ! -e "$LG/.lever-state/hub-identity.json" ]'
	# 6. Each step once.
	o=$(cd "$LG" && timeout 600 "$WORK/lu" import 2>&1); rc=$?
	checkx "import again says it was imported already ($rc)" '[ "$rc" = 0 ] && [[ "$o" == *"imported already"* ]]'
	o=$(cd "$LG" && timeout 600 "$WORK/lu" export --lever "$LEGACY_LEVER" 2>&1); rc=$?
	echo "      | $o" | tail -1 | cut -c1-250
	checkx "export again is refused ($rc)" '[ "$rc" != 0 ]'

	# 7. This lever's up on the imported instance.
	(cd "$LG" && timeout 3600 "$LEVER" apply > "$WORK/lg-up1.log" 2>&1); rc=$?
	tail -3 "$WORK/lg-up1.log" | mask_secrets | sed 's/^/      | /'
	checkx "lever up on the imported instance succeeds ($rc)" '[ "$rc" = 0 ]'
	checkx "the manager runs on podman" 'LP ps --format "{{.Names}} {{.Labels}}" | grep "^lever--$LGNAME " | grep -q "lever.agent:$LGNAME"'
	checkx "PID 1 in the manager is lever-agent" '[ "$(LP exec "lever--$LGNAME" cat /proc/1/comm)" = lever-agent ]'
	lgmcont() { LP exec --user lever "lever--$LGNAME" sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null | grep -E "(^|[/ ])claude " | grep -q -- "--continue"; }
	checkx "the manager continues its session (claude --continue)" 'waitfor 30 lgmcont'
	checkx "the manager's marker transcript is still there" 'LP exec --user lever "lever--$LGNAME" grep -q "$MMARK" "$MTR"'
	checkx "the manager runs as lever, home /home/lever" '[ "$(LP exec --user lever "lever--$LGNAME" sh -c "id -un; echo \$HOME" | tr "\n" " ")" = "lever /home/lever " ]'
	checkx "the manager's home has no .scion" '! LP exec --user lever "lever--$LGNAME" test -e /home/lever/.scion'
	checkx "its settings.json carries no sciontool hook" '! LP exec --user lever "lever--$LGNAME" grep -q sciontool /home/lever/.claude/settings.json'
	checkx "and its home no scion skill" '! LP exec --user lever "lever--$LGNAME" test -e /home/lever/.claude/skills/scion-messaging'
	LDM=""
	for _ in $(seq 30); do
		LDM=$(LPX "http://127.0.0.1:$LRP/lever/api/rooms" 2>/dev/null | s4 rid "$OPERATOR" "direct:$LGNAME")
		[ -n "$LDM" ] && break
		sleep 2
	done
	imp=$(LPX "http://127.0.0.1:$LRP/lever/api/rooms/$LDM/messages?limit=200" 2>/dev/null | s4 field '",".join(str(bool(m.get("imported"))) for m in d.get("messages") or [] if "'"$IMARK"'" in m.get("text", ""))')
	checkx "the hub DM's marker is in the operator's room with the manager, as imported ($LDM: $imp)" '[ "$imp" = True ]'
	limactl copy "$WORK/capcall.py" "$LG_VM:/tmp/capcall.py" >/dev/null && LP cp /tmp/capcall.py "lever--$LGNAME:/tmp/capcall.py"
	lcap() { LP exec --user lever -e HOME=/home/lever "lever--$LGNAME" python3 /tmp/capcall.py "$@" 2>&1 | tail -1; }
	for _ in $(seq 40); do LP exec "lever--$LGNAME" test -s /home/lever/.lever-id/agent.crt 2>/dev/null && break; sleep 3; done
	lmr=$(lcap chat_rooms '{}' | s4 agentroom direct)
	lh=$(lcap chat_history "{\"room\":\"$lmr\"}")
	echo "      | $lh" | cut -c1-200
	checkx "the manager's chat_history of that room does not return the imported marker" '[ -n "$lmr" ] && [[ "$lh" == *"\"messages\""* ]] && [[ "$lh" != *"$IMARK"* ]]'
	lgsince=$(LGG date +%s)
	(cd "$LG" && timeout 900 "$LEVER" worker resume worker > "$WORK/lg-resume.log" 2>&1); rc=$?
	tail -2 "$WORK/lg-resume.log" | sed 's/^/      | /'
	if [ "$rc" != 0 ]; then
		echo "      | the worker's container log:"
		LGG sh -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); podman logs --tail 40 lever--worker 2>/dev/null || journalctl --user -q -o cat -n 40 --since "@$1" CONTAINER_NAME=lever--worker 2>&1' _ "$lgsince" |
			grep -v '^[[:space:]]*$' | mask_secrets | cut -c1-400 | sed 's/^/      |   /'
	fi
	checkx "the worker resumes on podman ($rc)" '[ "$rc" = 0 ] && LP ps --format "{{.Names}}" | grep -qx lever--worker'
	checkx "PID 1 in it is lever-agent" '[ "$(LP exec lever--worker cat /proc/1/comm)" = lever-agent ]'
	lgcontinued() { LP exec --user lever lever--worker sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f"; echo; done' 2>/dev/null | grep -E "(^|[/ ])claude " | grep -q -- "--continue"; }
	checkx "it continues the session (claude --continue)" 'waitfor 30 lgcontinued'
	checkx "the worker's marker transcript is still there" 'LP exec --user lever lever--worker grep -q "$LMARK" "$LTR"'
	checkx "the worker runs as lever, home /home/lever" '[ "$(LP exec --user lever lever--worker sh -c "id -un; echo \$HOME" | tr "\n" " ")" = "lever /home/lever " ]'
	checkx "its settings.local.json names /home/lever" 'LP exec --user lever lever--worker grep -q "/home/lever/stack-e2e-path-$$" /home/lever/.claude/settings.local.json'
	checkx "its settings.json carries no sciontool hook" '! LP exec --user lever lever--worker grep -q sciontool /home/lever/.claude/settings.json'
	checkx "and its home no scion skill" '! LP exec --user lever lever--worker test -e /home/lever/.claude/skills/scion-messaging'
	lg_doctor=$(cd "$LG" && timeout 900 "$LEVER" doctor 2>&1)
	r=$(printf '%s\n' "$lg_doctor" | grep -E "^(✓|✗|!|-) manager agent" | head -1)
	echo "      | ${r:-(no row)}" | cut -c1-300
	checkx "doctor: the manager row reads the record" '[[ "$r" == ✓* ]] || fake_key_row "$r"'
	(cd "$LG" && "$LEVER" destroy 2>&1 | tail -1)
	if limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$LG_VM"; then bad "VM $LG_VM still present after destroy"; else ok "upgrade VM torn down"; fi
fi

end_phase
printf '\nphase times:\n%s' "$phase_times"
if [ "$fail" = 0 ]; then echo "stack e2e: PASS"; else echo "stack e2e: FAIL"; fi
exit "$fail"
