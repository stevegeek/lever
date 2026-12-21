#!/usr/bin/env bash
# Live Lima e2e of shared rooms (T2031, T2067): two Lever instances, each on
# its own Lima VM with a manager and one worker, and one central chat server
# on the host (requests: true, the admin web page on). Covers: an instance
# that asks to connect and is approved by its fingerprint (a wrong one is
# refused); a shared room with an agent of each instance; a post each way,
# delivered to a running agent as information, and read back with
# message_verify (result remote, with the instance and agent); a stopped agent skipped;
# a forged message (a key that is not the sender's) and an agent the room
# does not list dropped; a removed member's post refused; and `lever doctor`
# counting what was delivered and dropped.
#
# The hub (T2083): A becomes a hub (chat.server.admin_socket, B pinned in
# chat.instances) and makes a room with B's agent through its operator
# route; B joins it with only chat.instances and chat.hub, under a name
# derived from the room's id. A pinned operator's post arrives as the
# operator's (message_verify says so) and is written to the operator record
# (0600); another login of A arrives as information; a wrong pin of A's key,
# and a third member the server adds, make B leave the room; a stopped agent
# is not woken; deleting the room deletes its messages on the server. The
# third member is a card made for the test and pinned in chat-server.yaml
# before the server starts (it never connects).
#
# Needs: Lima >= 2.0, Go, python3, curl, and IMAGE_TAR (a docker archive
# holding the agent image) or IMAGE_CACHE (the archive a stack e2e saved).
# Two VMs run at once: SHARED_MEMORY (default 3GiB) each.
#
# Env: IMAGE_TAR | IMAGE_CACHE, IMAGE (default lever.local/lever-claude),
# LEVER (default ~/.local/bin/lever), SHARED_MEMORY, KEEP=1 (leave the VMs
# and the work dir).
set -uo pipefail

REPO_ROOT="${E2E_REPO_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
NAME_A=sharedae2e
NAME_B=sharedbe2e
VM_A="lever-$NAME_A"
VM_B="lever-$NAME_B"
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
[ -x "$LEVER" ] || { echo "$LEVER not found (make install)"; exit 1; }
WORK="$(mktemp -d /tmp/lsh.XXXXXX)"
slate=0
cleanup() {
	rc=$?
	if [ "${KEEP:-0}" = 1 ]; then echo "KEEP=1: leaving $VM_A, $VM_B and $WORK"; return; fi
	pkill -f "(broker|remote) serve .*$WORK/" 2>/dev/null
	pkill -f "chat serve --config $WORK/" 2>/dev/null
	if [ "$slate" = 1 ]; then
		limactl delete --force "$VM_A" >/dev/null 2>&1
		limactl delete --force "$VM_B" >/dev/null 2>&1
	fi
	rm -rf "$WORK"
	exit $rc
}
trap cleanup EXIT
export PATH="$(cd "$REPO_ROOT" && go env GOROOT)/bin:$PATH" LEVER_PROGRESS=plain

port_busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
USED=" "
pick() { local p; while :; do p=$((21000 + RANDOM % 8000)); port_busy $p || [[ "$USED" == *" $p "* ]] || break; done; USED="$USED$p "; echo $p; }
JPA=$(pick); APA=$(pick); JPB=$(pick); APB=$(pick); CP=$(pick); WP_=$(pick); RPA=$(pick); RPB=$(pick)

case "$(uname -m)" in arm64|aarch64) ARCH=arm64 ;; *) ARCH=amd64 ;; esac
AGENT_IMAGE="lever.local/$AGENT_NAME:$ARCH"
LEVER_VERSION="$(sed -n 's/^const Version = "\(.*\)"/\1/p' "$REPO_ROOT/internal/cli/root.go")"
JAIL_ABI="$(sed -n 's/^const JailABI = \([0-9]*\)$/\1/p' "$REPO_ROOT/internal/jailabi/jailabi.go")"

# The instance the helpers act on: use A or use B.
use() {
	case $1 in
	A) VM=$VM_A; INST=$WORK/a; NAME=$NAME_A; AG=ann; LET=A ;;
	B) VM=$VM_B; INST=$WORK/b; NAME=$NAME_B; AG=bob; LET=B ;;
	esac
	ST="$INST/.lever-state"
}
G() { limactl shell --workdir / "$VM" -- "$@"; }
PA() { G sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) exec podman "$@"' _ "$@"; }
X() { G sh -c "XDG_RUNTIME_DIR=/run/user/\$(id -u) podman $*"; }
waitfor() { local n=$1; shift; for _ in $(seq "$n"); do eval "$*" && return 0; sleep 2; done; return 1; }
up_now() { X ps --format '{{.Names}}' | grep -qx "lever--$1"; }
LW() { (cd "$INST" && timeout 900 "$LEVER" worker "$@" 2>&1); }
up() { (cd "$INST" && timeout 3600 "$LEVER" apply 2>&1 | tee "$WORK/up-$LET.log" | mask_secrets | tail -${1:-15}); }
await_agent() { for _ in $(seq 60); do X exec "lever--$1" lever-manager msg recipients >/dev/null 2>&1 && return 0; sleep 3; done; return 1; }
# claude_ready <agent>: Claude Code in the agent's pane shows its input
# prompt. A message that arrives before it does is not delivered (the
# broker's delivery says so and the feed does not retry), so the checks wait.
claude_ready() {
	PA exec --user lever "lever--$1" sh -c 'tmux capture-pane -p -t lever:agent 2>/dev/null' 2>/dev/null | grep -q "bypass permissions"
}
ensure_running() {
	up_now "$1" || LW start "$1" | tail -1 | sed 's/^/      | /'
	await_agent "$1"
	waitfor 60 claude_ready "$1"
}
# inpane <agent> <text>: the agent's pane, or its transcripts, hold the text.
inpane() {
	PA exec --user lever "lever--$1" sh -c 'tmux capture-pane -p -J -t lever:agent -S -5000 2>/dev/null | grep -qF -- "$1" ||
		grep -lqF -- "$1" /home/lever/.claude/projects/*/*.jsonl 2>/dev/null' _ "$2" 2>/dev/null
}
# paneref <agent> <marker>: the ref= of the delivery whose text holds marker.
paneref() {
	PA exec --user lever "lever--$1" sh -c 'tmux capture-pane -p -J -t lever:agent -S -5000 2>/dev/null' 2>/dev/null |
		python3 -c 'import re, sys
t = sys.stdin.read()
i = t.find(sys.argv[1])
m = None
if i >= 0:
    for m in re.finditer(r"ref=([A-Za-z0-9._~-]+)", t[:i]):
        pass
print(m.group(1) if m else "")' "$2"
}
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
capcall() {
	local a=$1; shift
	limactl copy "$WORK/capcall.py" "$VM:/tmp/capcall.py" >/dev/null
	PA exec "lever--$a" test -f /tmp/capcall.py 2>/dev/null || X cp /tmp/capcall.py "lever--$a:/tmp/capcall.py"
	PA exec --user lever -e HOME=/home/lever "lever--$a" python3 /tmp/capcall.py "$@" 2>&1 | tail -1
}
averify() { capcall "$1" message_verify "$(python3 -c 'import json, sys; print(json.dumps({"ref": sys.argv[1]}))' "$2")"; }
asend() { capcall "$1" chat_send "$(python3 -c 'import json, sys; print(json.dumps({"room": sys.argv[1], "text": sys.argv[2]}))' "$2" "$3")"; }

# The central server and its admin socket.
SRV="$WORK/srv"
CFG="$SRV/chat-server.yaml"
adm() { "$LEVER" chat admin "$@" --config "$CFG" 2>&1; }
# doctor_row <instance> <prefix>: a row of `lever doctor` for the instance.
doctor_rows() { (cd "$INST" && timeout 900 "$LEVER" doctor 2>&1) | mask_secrets; }

say "build (lever $LEVER_VERSION, jail ABI $JAIL_ABI, $ARCH)"
echo "lever: $("$LEVER" version 2>&1 | head -1)"
mkdir -p "$WORK/bin"
(cd "$REPO_ROOT" && GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$WORK/bin/lever-agent" ./cmd/lever-agent) || exit 1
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

# hex16 <instance id>: the instance as a delivery's first line names it,
# the first 16 hex digits of its id.
hex16() { local d=${1//-/}; printf '%s' "${d:0:16}"; }

say "a third identity, served but never connected (the hub room's third member)"
# Only its card is needed: the server serves the instances chat-server.yaml
# pins from its start, so the card is pinned there before the server runs.
CDIR="$WORK/c"
mkdir -p "$CDIR/workspace" "$SRV"
chmod 700 "$SRV"
cat > "$CDIR/lever.yaml" <<EOF
name: sharedce2e
backend: lima
tree: workspace
manager:
  image: $IMAGE
broker:
  llm_auth: api-key
  api_key_file: console-api-key
EOF
printf 'sk-ant-FAKE-shared-c-%s' "$$" > "$CDIR/console-api-key"; chmod 600 "$CDIR/console-api-key"
(cd "$CDIR" && "$LEVER" identity new >/dev/null 2>&1 && "$LEVER" identity card > "$SRV/c.card.json" 2>/dev/null)
cshow=$(cd "$CDIR" && "$LEVER" identity show 2>&1)
ID_C=$(printf '%s\n' "$cshow" | sed '/^fingerprint: /,$d' | jf 'd.get("id", "")')
FP_C=$(printf '%s\n' "$cshow" | sed -n 's/^fingerprint: //p')
echo "      | instance C $ID_C, fingerprint $FP_C"
checkx "the third identity has a card, an id and a fingerprint" '[ -s "$SRV/c.card.json" ] && [ -n "$ID_C" ] && [ -n "$FP_C" ]'

say "the central chat server (requests: true, admin page on)"
mkdir -p "$SRV/state" "$WORK/pins"
chmod 700 "$SRV" "$SRV/state"
cat > "$CFG" <<EOF
listen: 127.0.0.1:$CP
state: $SRV/state
name: relay
requests: true
admin_listen: 127.0.0.1:$WP_
instances:
  - card: c.card.json
    fingerprint: "$FP_C"
EOF
chmod 600 "$CFG"
"$LEVER" chat serve --config "$CFG" > "$SRV/serve.log" 2>&1 &
for _ in $(seq 40); do [ -S "$SRV/state/admin/admin.sock" ] && break; sleep 0.5; done
checkx "the server runs and its admin socket is 0600" '[ -S "$SRV/state/admin/admin.sock" ] && [ "$(stat -c %a "$SRV/state/admin/admin.sock")" = 600 ]'
"$LEVER" chat card --config "$CFG" > "$WORK/pins/relay.card.json" 2> "$SRV/card.err"
FPR_S=$(sed -n 's/^fingerprint: *//p' "$SRV/card.err" | head -1)
[ -n "$FPR_S" ] || FPR_S=$(grep -oE '([0-9a-f]{4} ){7}[0-9a-f]{4}' "$SRV/card.err" | head -1)
echo "      | server fingerprint: $FPR_S"
checkx "the server's card and fingerprint are printed" '[ -s "$WORK/pins/relay.card.json" ] && [ -n "$FPR_S" ]'

# conf <A|B> [shared] [hub|badhub]: lever.yaml of an instance. With hub, A
# is a hub (the server's admin socket, B pinned) and B joins A's rooms (A
# pinned, chat.hub); badhub pins A on B with a fingerprint that is not A's.
conf() {
	use "$1"
	local jp ap rp person users operators="" IMG_LINE="" ROOMS_BLOCK="" REMOTE_BLOCK="" SERVER_EXTRA="" CHAT_EXTRA="" afp
	if [ "$1" = A ]; then person=alice@a.test; rp=$RPA; else person=bob@b.test; rp=$RPB; fi
	[ "$1" = A ] && [ "${2:-}" = shared ] && operators="
      operators: [{ instance: \"${ID[B]}\", login: bob@b.test, fingerprint: \"${FP[B]}\" }]"
	# Each instance has a person in the room. A counts B's person as its
	# operator there; B lists nobody, so A's person is information to B.
	# carol is a second operator of A, whom B's chat.hub does not list.
	users="    - $person"
	[ "$1" = A ] && users="$users
    - carol@a.test"
	REMOTE_BLOCK="remote:
  enabled: true
  base_url: \"https://shared-$1.example.invalid\"
  port: $rp
  allowed_users:
$users"
	case "$1:${3:-}" in
	A:hub)
		SERVER_EXTRA="    admin_socket: $SRV/state/admin/admin.sock"
		CHAT_EXTRA="  instances:
    - { instance: \"${ID[B]}\", fingerprint: \"${FP[B]}\" }"
		;;
	B:hub | B:badhub)
		afp=${FP[A]}
		[ "$3" = badhub ] && afp="0000 0000 0000 0000 0000 0000 0000 0000"
		CHAT_EXTRA="  instances:
    - { instance: \"${ID[A]}\", fingerprint: \"$afp\" }
  hub:
    instance: \"${ID[A]}\"
    operators: [alice@a.test]
    agents: [bob]"
		;;
	esac
	[ "${2:-}" = shared ] && ROOMS_BLOCK="rooms:
  - name: ops
    members: [$AG]
    people: [$person]
    shared:
      id: \"$RID\"$operators"
	[ -f "$INST/img.tar" ] && IMG_LINE="  image_tar: img.tar"
	if [ "$1" = A ]; then jp=$JPA; ap=$APA; else jp=$JPB; ap=$APB; fi
	cat > "$INST/lever.yaml" <<EOF
name: $NAME
backend: lima
cpus: 2
memory: ${SHARED_MEMORY:-3GiB}
egress: open
tree: workspace
manager:
  image: $IMAGE
$IMG_LINE
  prompt_file: manager.md
  allow_ports: []
  resources: {memory: 768MiB}
workers:
  - name: $AG
    dir: workers/$AG
    obtain: []
    resources: {memory: 768MiB}
$ROOMS_BLOCK
$REMOTE_BLOCK
chat:
  server:
    url: https://127.0.0.1:$CP
    card: pins/relay.card.json
    fingerprint: "$FPR_S"
$SERVER_EXTRA
$CHAT_EXTRA
broker:
  jail_port: $jp
  admin_port: $ap
  llm_auth: api-key
  api_key_file: console-api-key
EOF
}
for L in A B; do
	use $L
	mkdir -p "$INST/workspace" "$INST/workers/$AG" "$INST/pins"
	touch "$INST/workspace/.gitkeep" "$INST/workers/$AG/.gitkeep"
	echo "Manager for the shared rooms e2e. Do nothing unless asked." > "$INST/manager.md"
	printf 'sk-ant-FAKE-shared-%s' "$$" > "$INST/console-api-key"; chmod 600 "$INST/console-api-key"
	[ -z "${IMAGE_TAR:-}" ] || ln -f "$IMAGE_TAR" "$INST/img.tar" 2>/dev/null || cp "$IMAGE_TAR" "$INST/img.tar"
	cp "$WORK/pins/relay.card.json" "$INST/pins/relay.card.json"
	conf $L
done

say "two instances come up, each asking the server to connect"
slate=1
if [ -z "${IMAGE_TAR:-}" ]; then
	# No archive for this tree: the first instance's VM builds the image
	# (the guest needs to reach Debian, npm and Docker Hub), and the archive
	# serves both instances and, with IMAGE_CACHE, the next run.
	use A
	limactl delete --force "$VM" >/dev/null 2>&1
	(cd "$INST" && "$LEVER" init >/dev/null 2>&1)
	up 8
	limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$VM" || { bad "no VM after the first up"; exit 1; }
	C="$WORK/ctx"; mkdir -p "$C/base" "$C/lever/bin" "$C/lever/toolshell"
	(cd "$REPO_ROOT" &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$C/lever/bin/lever-agent" ./cmd/lever-agent &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -ldflags "-X main.Version=$LEVER_VERSION" -o "$C/lever/bin/lever-tool-db" ./cmd/lever-tool-db &&
		GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -o "$C/lever/bin/lever-manager" ./cmd/lever-manager) || { bad "building lever's in-jail binaries"; exit 1; }
	cp "$REPO_ROOT/cmd/lever-agent/toolshell/toolshell" "$C/lever/toolshell/toolshell"; chmod 0755 "$C/lever/toolshell/toolshell"
	cp "$REPO_ROOT/image/lever-claude/Dockerfile" "$C/lever/Dockerfile"
	cp "$REPO_ROOT/image/lever-agent/Dockerfile" "$C/base/Dockerfile"
	G rm -rf /tmp/sharedctx
	limactl copy -r "$C" "$VM:/tmp/sharedctx" >/dev/null || { bad "copying the image context"; exit 1; }
	if G bash -c "cd /tmp/sharedctx/base && podman build --platform linux/$ARCH -t lever-agent-base:$ARCH . >/tmp/shared-build.log 2>&1 &&
		cd /tmp/sharedctx/lever && podman build --platform linux/$ARCH --build-arg LEVER_BASE=lever-agent-base:$ARCH --build-arg LEVER_VERSION=$LEVER_VERSION --build-arg LEVER_JAIL_ABI=$JAIL_ABI -t $IMAGE:$ARCH . >>/tmp/shared-build.log 2>&1"; then
		ok "agent image built in the guest"
	else
		G tail -n 20 /tmp/shared-build.log | sed 's/^/      | /'
		bad "agent image build"; exit 1
	fi
	G rm -rf /tmp/sharedctx
	G podman save -m --format docker-archive -o /tmp/shared-img.tar "$IMAGE:$ARCH" >/dev/null 2>&1 &&
		limactl copy "$VM:/tmp/shared-img.tar" "$INST/img.tar" >/dev/null || { bad "saving the agent image"; exit 1; }
	G rm -f /tmp/shared-img.tar
	IMAGE_TAR="$INST/img.tar"
	if [ -n "${IMAGE_CACHE:-}" ]; then
		cp "$INST/img.tar" "$IMAGE_CACHE.tmp" && mv "$IMAGE_CACHE.tmp" "$IMAGE_CACHE" && image_key > "$IMAGE_CACHE.key" && ok "agent image archive cached at $IMAGE_CACHE"
	fi
	ln -f "$INST/img.tar" "$WORK/b/img.tar" 2>/dev/null || cp "$INST/img.tar" "$WORK/b/img.tar"
	conf A
	conf B
fi
for L in A B; do
	use $L
	[ "$L" = A ] && [ -n "$(limactl list --format '{{.Name}}' 2>/dev/null | grep -x "$VM")" ] || { limactl delete --force "$VM" >/dev/null 2>&1; (cd "$INST" && "$LEVER" init >/dev/null 2>&1); }
	up 12
	checkx "instance $L: the manager runs" 'up_now "$NAME"'
done
declare -A ID FP
for L in A B; do
	use $L
	idshow=$(cd "$INST" && "$LEVER" identity show 2>&1)
	ID[$L]=$(printf '%s\n' "$idshow" | sed '/^fingerprint: /,$d' | jf 'd.get("id", "")')
	FP[$L]=$(printf '%s\n' "$idshow" | sed -n 's/^fingerprint: //p')
	echo "      | instance $L ${ID[$L]}, fingerprint ${FP[$L]}"
done
checkx "both instances have distinct ids and fingerprints" '[ -n "${ID[A]}" ] && [ -n "${ID[B]}" ] && [ "${ID[A]}" != "${ID[B]}" ] && [ -n "${FP[A]}" ]'
lst=""
for _ in $(seq 40); do lst=$(adm list); [[ "$lst" == *"${ID[A]}"* && "$lst" == *"${ID[B]}"* ]] && break; sleep 3; done
printf '%s\n' "$lst" | sed 's/^/      | /' | cut -c1-200
checkx "the server lists both requests, waiting" '[[ "$lst" == *"${ID[A]}"* && "$lst" == *"${ID[B]}"* ]]'
use A
doctor_rows > "$WORK/doctor-pending.txt"
dr=$(grep -E "^(✓|✗|!|-) chat —" "$WORK/doctor-pending.txt" | head -1)
echo "      | ${dr:-(no row)}" | cut -c1-400
checkx "doctor's chat row says A is waiting for the server's operator to approve it" '[[ "$dr" == *"waiting for the chat server"* && "$dr" == *"${FP[A]}"* ]]'

say "approval by fingerprint"
out=$(adm approve "${ID[A]}" "0000 0000 0000 0000 0000 0000 0000 0000"); rc=$?
echo "      | ${out:0:200}"
checkx "approving with a wrong fingerprint is refused ($rc)" '[ "$rc" != 0 ]'
out=$(adm approve "${ID[A]}" "${FP[A]}"); echo "      | ${out:0:200}"
checkx "approving A by its fingerprint works" '[[ "$out" == *approved* ]]'
out=$(adm approve "${ID[B]}" "$(printf '%s' "${FP[B]}" | tr 'a-f' 'A-F' | tr -d ' ')"); echo "      | ${out:0:200}"
checkx "B's fingerprint is accepted in upper case without spaces" '[[ "$out" == *approved* ]]'

say "the admin web page"
WURL=$("$LEVER" chat admin web --config "$CFG" 2>&1 | grep -oE 'http://[^ ]+' | head -1)
TOKEN=${WURL##*#}
echo "      | page at ${WURL%%#*} (token ${#TOKEN} chars; mode $(stat -c %a "$SRV/state/admin-token" 2>/dev/null))"
checkx "the token file is 0600" '[ "$(stat -c %a "$SRV/state/admin-token")" = 600 ]'
checkx "the page loads" '[ "$(curl -s -o /dev/null -w %{http_code} "${WURL%%#*}")" = 200 ]'
API="http://127.0.0.1:$WP_/admin/v1/state"
checkx "its API refuses a call with no token (401)" '[ "$(curl -s -o /dev/null -w %{http_code} "$API")" = 401 ]'
checkx "and one with a wrong token (401)" '[ "$(curl -s -o /dev/null -w %{http_code} -H "Authorization: Bearer wrong" "$API")" = 401 ]'
checkx "and a request that names another origin, even with the token (403)" '[ "$(curl -s -o /dev/null -w %{http_code} -H "Origin: http://evil.example" -H "Authorization: Bearer $TOKEN" "$API")" = 403 ]'
checkx "and a request for another host name (403)" '[ "$(curl -s -o /dev/null -w %{http_code} -H "Host: evil.example" -H "Authorization: Bearer $TOKEN" "$API")" = 403 ]'
st=$(curl -s -H "Authorization: Bearer $TOKEN" "$API")
checkx "with the token it answers the state, both instances served" '[[ "$st" == *"${ID[A]}"* && "$st" == *"${ID[B]}"* ]]'

say "a shared room with an agent of each instance"
RID=$(adm room create ops | grep -oE '[0-9a-f-]{36}\.r[0-9a-f]+' | head -1)
echo "      | room $RID"
checkx "the room has an id" '[ -n "$RID" ]'
out=$(adm room add "$RID" "${ID[A]}" ann); echo "      | ${out:0:200}"
out2=$(adm room add "$RID" "${ID[B]}" bob); echo "      | ${out2:0:200}"
checkx "both instances are in it, with an agent each" '[[ "$out" != *rror* && "$out2" != *rror* ]]'
for L in A B; do
	conf $L shared
	use $L
	up 6
done
for L in A B; do use $L; ensure_running "$AG"; checkx "instance $L: its agent $AG runs" 'up_now "$AG"'; done

say "a post each way reaches the running agent as information"
use A
MA="shared-e2e-from-ann-$$"
r=$(asend ann ops "$MA"); echo "      | ${r:0:250}"
use B
checkx "bob's pane holds ann's post" 'waitfor 30 inpane bob "$MA"'
# B pins no key of A yet (chat.instances), so the line says so.
checkx "with the shared-room marker naming ann and the instance (16 hex digits, key not pinned)" 'inpane bob "shared room ops from agent ann of instance $(hex16 "${ID[A]}") (remote, key not pinned)"'
checkx "and the line that says it is information" 'inpane bob "information"'
REF=$(paneref bob "$MA"); echo "      | ref=$REF"
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "message_verify answers result remote, with the instance and agent (and not lever)" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"instance\":\"${ID[A]}\""* && "$v" == *"\"agent\":\"ann\""* && "$v" != *"\"result\":\"lever\""* ]]'
use B
MB="shared-e2e-from-bob-$$"
r=$(asend bob ops "$MB"); echo "      | ${r:0:250}"
use A
checkx "ann's pane holds bob's post" 'waitfor 30 inpane ann "$MB"'
REF=$(paneref ann "$MB")
v=$(averify ann "$REF"); echo "      | ${v:0:300}"
checkx "and for bob's post the instance and agent are B's and bob" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"instance\":\"${ID[B]}\""* && "$v" == *"\"agent\":\"bob\""* ]]'

say "naming one agent of the other instance: @agent@instance"
use A
MQ="shared-e2e-named-$$"
r=$(asend ann ops "@bob@$NAME_B $MQ"); echo "      | ${r:0:250}"
use B
checkx "bob gets it, named by the other instance's name" 'waitfor 30 inpane bob "$MQ"'
use A
r=$(asend ann ops "@bob@nowhere-e2e hi"); echo "      | ${r:0:300}"
checkx "an instance no member has is refused, listing what can be named" '[[ "$r" == *"unknown_mention"* && "$r" == *"bob@$NAME_B"* ]]'
r=$(asend ann ops "@bob hi"); echo "      | ${r:0:300}"
checkx "a bare @bob (a foreign agent) is refused, and the refusal teaches @agent@instance" '[[ "$r" == *"unknown_mention"* && "$r" == *"@agent@instance"* ]]'

say "people of both instances take part in the room"
# A person's post goes through the broker's operator socket, as the remote
# proxy would send it: psend <A|B> <text> <key>.
psend() {
	local who=alice@a.test st="$WORK/a/.lever-state"
	[ "$1" = B ] && who=bob@b.test && st="$WORK/b/.lever-state"
	curl -sS --unix-socket "$st/operator.sock" -X POST http://lever/operator/chat/send \
		-d "$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "room": sys.argv[2], "text": sys.argv[3], "key": sys.argv[4]}))' "$who" "$RID" "$2" "$3")"
}
# phist <A|B> [room]: the person's page history of a room (default the
# configured room).
phist() {
	local who=alice@a.test st="$WORK/a/.lever-state" room=${2:-$RID}
	[ "$1" = B ] && who=bob@b.test && st="$WORK/b/.lever-state"
	curl -sS --unix-socket "$st/operator.sock" -G http://lever/operator/chat/history --data-urlencode "login=$who" --data-urlencode "room=$room"
}
PA_="person-a-$$"; PB_="person-b-$$"
r=$(psend A "$PA_ ship the page first" kpa1); echo "      | ${r:0:200}"
use B
checkx "alice (instance A) posts once and bob (an agent of B) gets it" 'waitfor 30 inpane bob "$PA_"'
REF=$(paneref bob "$PA_")
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "as a person of A, information only (B lists nobody as its operator)" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"person\":\"alice@a.test\""* && "$v" == *"\"instance\":\"${ID[A]}\""* && "$v" != *"\"tier\""* ]]'
checkx "the pane's first line says so" 'inpane bob "from person alice@a.test of instance $(hex16 "${ID[A]}") (remote, key not pinned)"'
r=$(psend B "$PB_ ship the page first" kpb1); echo "      | ${r:0:200}"
use A
checkx "bob (instance B) posts once and ann (an agent of A) gets it" 'waitfor 30 inpane ann "$PB_"'
REF=$(paneref ann "$PB_")
v=$(averify ann "$REF"); echo "      | ${v:0:300}"
checkx "as A's operator: A's own config lists that instance and login" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"person\":\"bob@b.test\""* && "$v" == *"\"tier\":\"operator\""* ]]'
use B
AB_="answer-from-bob-$$"
r=$(asend bob ops "$AB_"); echo "      | ${r:0:200}"
use A
AA_="answer-from-ann-$$"
r=$(asend ann ops "$AA_"); echo "      | ${r:0:200}"
# hasmsg <A|B> <python expression over m> [room]: the person's page history
# of that instance has a message m for which the expression is true.
hasmsg() {
	phist "$1" "${3:-}" | python3 -c 'import json, sys
try:
    ms = json.load(sys.stdin)["messages"]
except (ValueError, KeyError):
    sys.exit(2)
sys.exit(0 if any(eval(sys.argv[1], {}, {"m": m}) for m in ms) else 1)' "$2"
}
chk_a_sees_bob() { hasmsg A "m.get('from_kind') == 'remote' and m.get('from') == 'bob' and m.get('instance') == '$NAME_B' and '$AB_' in m.get('text', '')"; }
chk_b_sees_alice() { hasmsg B "m.get('person') == 'alice@a.test' and '$PA_' in m.get('text', '')"; }
chk_b_sees_ann() { hasmsg B "m.get('from_kind') == 'remote' and m.get('from') == 'ann' and '$AA_' in m.get('text', '')"; }
chk_a_marks_bob() { hasmsg A "m.get('person') == 'bob@b.test' and m.get('tier') == 'operator'"; }
chk_b_marks_alice() { hasmsg B "m.get('person') == 'alice@a.test' and m.get('tier') == 'operator'"; }
checkx "alice's page (A) shows bob's answer, as an agent of B" 'waitfor 30 chk_a_sees_bob'
checkx "bob's page (B) shows alice's post as her" 'waitfor 30 chk_b_sees_alice'
checkx "and ann's answer, as an agent of A" 'waitfor 30 chk_b_sees_ann'
checkx "A's page marks bob's post as from an operator here" 'chk_a_marks_bob'
checkx "B's page does not mark alice's post (B lists nobody)" '! chk_b_marks_alice'
chk_b_unverified_ann() { hasmsg B "m.get('from_kind') == 'remote' and m.get('from') == 'ann' and m.get('unverified') is True"; }
checkx "B's page marks ann's answer unverified (B pins no key of A yet)" 'chk_b_unverified_ann'

say "a stopped agent is skipped, never queued or woken"
use B
LW stop bob | tail -1 | sed 's/^/      | /'
checkx "bob is stopped" '! up_now bob'
use A
MS="shared-e2e-while-bob-stopped-$$"
r=$(asend ann ops "$MS"); echo "      | ${r:0:250}"
sleep 25
use B
checkx "the post did not start bob" '! up_now bob'
ensure_running bob
sleep 25
checkx "bob started later has never been given it" '! inpane bob "$MS"'

# The server checks both itself (a member's signature, the agents a room lists),
# so a hostile member cannot get either as far as another instance's broker. The
# broker's own drop of a bad signature, an unlisted sender, a stale or repeated
# message is covered in process (TestSharedFeedRefusals): reaching it takes a
# server that stores what it should refuse.
say "a forged message and an agent the room does not list are refused by the server"
cd "$REPO_ROOT" && go build -o "$WORK/bin/sharedpost" ./tools/test/sharedpost || { bad "building sharedpost"; exit 1; }
sp() { "$WORK/bin/sharedpost" -state "$WORK/a/.lever-state" -url "https://127.0.0.1:$CP" -server-card "$WORK/pins/relay.card.json" -room "$RID" -to-instance "${ID[B]}" -to-agent bob "$@" 2>&1; }
MF="shared-e2e-forged-$$"; MU="shared-e2e-unlisted-$$"; MC="shared-e2e-control-$$"
r=$(sp -from-agent ann -signer stranger -text "$MF"); echo "      | $r"
checkx "the server refuses a message signed with another key" '[[ "$r" == *"the signature does not verify"* ]]'
r=$(sp -from-agent rogue -signer own -text "$MU"); echo "      | $r"
checkx "and one from an agent of A the room does not list" '[[ "$r" == *"not allowed in this room"* ]]'
r=$(sp -from-agent ann -signer own -text "$MC"); echo "      | $r"
use B
checkx "a genuine message from ann after them is delivered" 'waitfor 30 inpane bob "$MC"'
checkx "the forged one never reaches bob" '! inpane bob "$MF"'
checkx "nor the unlisted agent's" '! inpane bob "$MU"'

say "doctor counts what was delivered and dropped"
use B
doctor_rows > "$WORK/doctor-b.txt"
cr=$(grep -E "^(✓|✗|!|-) chat —" "$WORK/doctor-b.txt" | head -1)
echo "      | ${cr:-(no row)}" | cut -c1-500
checkx "B's chat row names the shared room, nothing dropped (the server refused them)" '[[ "$cr" == *"shared room ops: "* && "$cr" == *", 0 dropped"* ]]'
checkx "and its delivered count (ann's whole-room post, the named one, alice's and the control)" '[[ "$cr" == *"4 delivered"* ]]'
checkx "no check of the run's doctor fails but the manager's fake-key turn" '! grep -E "^✗ " "$WORK/doctor-b.txt" | grep -v "manager agent" | grep -q .'

# The hub (T2083). A becomes a hub: it reaches the server's admin socket on
# this host and pins B's key; B pins A's key and names A in chat.hub. The
# room is made through A's operator route, as the chat page's form sends it.
# opsock <A|B> <curl args...>: a call on the instance's operator socket, as
# the remote proxy makes it.
opsock() {
	local st="$WORK/a/.lever-state"
	[ "$1" = B ] && st="$WORK/b/.lever-state"
	shift
	curl -sS --unix-socket "$st/operator.sock" "$@"
}
# hsend <login> <text> <key>: a person of A posts in the hub's room.
hsend() {
	opsock A -X POST http://lever/operator/chat/send \
		-d "$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "room": sys.argv[2], "text": sys.argv[3], "key": sys.argv[4]}))' "$1" "$HRID" "$2" "$3")"
}
# hubst <python expression over h>: B's broker status (what doctor's chat
# row reads) has hub_rooms h for which the expression is true.
hubst() {
	opsock B http://lever/operator/chat/dropped | python3 -c 'import json, sys
try:
    h = json.load(sys.stdin).get("hub_rooms") or {}
except (ValueError, AttributeError):
    sys.exit(2)
sys.exit(0 if eval(sys.argv[1], {}, {"h": h}) else 1)' "$1"
}
# srvroom <python expression over r>: the hub's room in the server's state
# (r is None when the server does not hold it).
srvroom() {
	curl -s -H "Authorization: Bearer $TOKEN" "$API" | python3 -c 'import json, sys
try:
    rs = json.load(sys.stdin).get("rooms") or []
except (ValueError, AttributeError):
    sys.exit(2)
r = next((x for x in rs if x.get("id") == sys.argv[2]), None)
sys.exit(0 if eval(sys.argv[1], {}, {"r": r}) else 1)' "$1" "$HRID"
}
# The status checks waitfor runs (it evaluates its arguments again, so
# each is a function with none).
hub_in() { hubst "h.get('joined') == 1 and h.get('hub_key') == 'match'"; }
hub_badkey() { hubst "h.get('joined') == 0 and h.get('hub_key') == 'mismatch'"; }
hub_third() { hubst "h.get('joined') == 0 and (h.get('ignored') or {}).get('third-member') == 1"; }
hub_out() { hubst "h.get('joined') == 0"; }
# chatrow <A|B>: the instance's doctor chat row.
chatrow() { use "$1"; doctor_rows | grep -E "^(✓|✗|!|-) chat —" | head -1; }

say "a hub: A makes rooms on the chat server, B joins them with chat.hub"
conf A shared hub
conf B shared hub
for L in A B; do use $L; up 6; done
for L in A B; do use $L; ensure_running "$AG"; checkx "instance $L: its agent $AG runs" 'up_now "$AG"'; done
use A
doctor_rows > "$WORK/doctor-hub-a.txt"
ra=$(grep -E "^(✓|✗|!|-) room admin —" "$WORK/doctor-hub-a.txt" | head -1)
echo "      | ${ra:-(no row)}" | cut -c1-400
checkx "A's doctor: the room admin row passes, the socket answers as the pinned server" '[[ "$ra" == "✓ room admin —"* && "$ra" == *"answers as the pinned server"* ]]'
ins=$(opsock A -G http://lever/operator/rooms/instances --data-urlencode "login=alice@a.test")
echo "      | ${ins:0:300}"
chk_ins() {
	printf '%s' "$ins" | python3 -c 'import json, sys
try:
    xs = {x["id"]: x for x in json.load(sys.stdin)["instances"]}
except (ValueError, KeyError, TypeError):
    sys.exit(2)
b, c = xs.get(sys.argv[1]), xs.get(sys.argv[2])
sys.exit(0 if b and b.get("pinned") is True and c and c.get("pinned") is False else 1)' "${ID[B]}" "$ID_C"
}
checkx "A's instance list (the form's picker) shows B pinned and C not pinned" 'chk_ins'

say "a hub operator makes a room with B's agent through A's operator route"
body=$(python3 -c 'import json, sys; print(json.dumps({"login": "alice@a.test", "name": "hubroom", "people": ["carol@a.test"], "shared": [{"instance": sys.argv[1], "agents": ["bob"]}]}))' "${ID[B]}")
out=$(opsock A -w '\n%{http_code}' -X POST http://lever/operator/rooms/create -d "$body")
code=${out##*$'\n'}
out=${out%$'\n'*}
echo "      | $code ${out:0:300}"
HRID=$(printf '%s' "$out" | jf 'd.get("id", "")')
HSHARED=$(printf '%s' "$out" | jf 'd.get("shared", False)')
HUB_NAME="hub-${HRID##*.r}"
HUB_NAME=${HUB_NAME:0:16}
echo "      | room $HRID, B names it $HUB_NAME"
HRID_RE='^[0-9a-f-]{36}\.r[0-9a-f]{32}$'
checkx "201, a shared room with a server room id" '[ "$code" = 201 ] && [ "$HSHARED" = True ] && [[ "$HRID" =~ $HRID_RE ]]'
chk_srv_made() { srvroom "r is not None and r.get('hub') == '${ID[A]}' and sorted((m['instance'], tuple(m.get('agents') or ())) for m in r['members']) == sorted([('${ID[A]}', ()), ('${ID[B]}', ('bob',))])"; }
checkx "the server holds it, made by A, with A (no agent) and B (bob) as its only members" 'chk_srv_made'
checkx "A's room book holds the server's id" 'grep -rqF "$HRID" "$WORK/a/.lever-state/rooms"'

say "B joins the hub's room with no rooms[] entry"
checkx "within a directory read B's broker has joined one hub room, the hub's key matching its pin" 'waitfor 60 hub_in'
cr=$(chatrow B)
echo "      | ${cr:-(no row)}" | cut -c1-500
checkx "B's doctor chat row says so" '[[ "$cr" == *"hub rooms: 1 joined"* && "$cr" == *"key matches its pin"* ]]'
use B
rooms=$(capcall bob chat_rooms '{}'); echo "      | ${rooms:0:300}"
chk_hubname() {
	printf '%s' "$rooms" | python3 -c 'import json, sys
try:
    rs = json.load(sys.stdin)["rooms"]
except (ValueError, KeyError, TypeError):
    sys.exit(2)
sys.exit(0 if any(r.get("room_id") == sys.argv[1] and r.get("name") == sys.argv[2] and r.get("kind") == "room" for r in rs) else 1)' "$HRID" "$HUB_NAME"
}
checkx "bob's chat_rooms lists it as $HUB_NAME, kind room" 'chk_hubname'
checkx "and never by the name typed on A" '[[ "$rooms" != *hubroom* ]]'

say "a pinned operator of the hub posts: B's agent gets it as its operator's"
H1="hub-operator-$$"
r=$(hsend alice@a.test "$H1 the first hub note" kh1); echo "      | ${r:0:200}"
use B
checkx "bob gets alice's post in the hub room" 'waitfor 30 inpane bob "$H1"'
checkx "its first line names the derived room and A by 16 hex digits, key pinned" 'inpane bob "shared room $HUB_NAME from person alice@a.test of instance $(hex16 "${ID[A]}") (remote)"'
checkx "and its second line says B's config lists her as its operator here" 'inpane bob "lists as its operator in this room"'
REF=$(paneref bob "$H1")
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "message_verify: remote, alice of A, tier operator" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"person\":\"alice@a.test\""* && "$v" == *"\"instance\":\"${ID[A]}\""* && "$v" == *"\"tier\":\"operator\""* ]]'
SEEN="$WORK/b/.lever-state/chat-operator-seen.json"
echo "      | operator record: mode $(stat -c %a "$SEEN" 2>/dev/null), $(stat -c %s "$SEEN" 2>/dev/null) bytes"
checkx "B's operator record holds it, 0600" '[ -s "$SEEN" ] && [ "$(stat -c %a "$SEEN")" = 600 ]'
use B
doctor_rows > "$WORK/doctor-hub-b.txt"
orow=$(grep -E "^(✓|✗|!|-) operator record —" "$WORK/doctor-hub-b.txt" | head -1)
echo "      | ${orow:-(no row)}" | cut -c1-300
checkx "and B's doctor operator record row passes" '[[ "$orow" == "✓ operator record —"* ]]'

say "another login of the hub, not in chat.hub.operators, is information"
H2="hub-carol-$$"
r=$(hsend carol@a.test "$H2 a note from carol" kh2); echo "      | ${r:0:200}"
use B
checkx "bob gets carol's post" 'waitfor 30 inpane bob "$H2"'
REF=$(paneref bob "$H2")
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "message_verify: remote, carol of A, no tier" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"person\":\"carol@a.test\""* && "$v" != *"\"tier\""* ]]'

say "B's agent answers in the hub room; the hub's page shows it, verified"
H3="hub-answer-$$"
use B
r=$(asend bob "$HUB_NAME" "$H3"); echo "      | ${r:0:250}"
checkx "bob posts in the hub room by its derived name" '[[ "$r" == *"\"ok\":true"* ]]'
chk_a_sees_hub_answer() { hasmsg A "m.get('from_kind') == 'remote' and m.get('from') == 'bob' and '$H3' in m.get('text', '') and not m.get('unverified')" "$HRID"; }
checkx "alice's page (A) shows it from B's agent, not unverified (A pins B)" 'waitfor 30 chk_a_sees_hub_answer'

say "a wrong pin of the hub's key: B joins nothing and gets nothing"
conf B shared badhub
use B
up 6
ensure_running bob
checkx "B's broker leaves the room: the hub's key does not match its pin" 'waitfor 60 hub_badkey'
cr=$(chatrow B)
echo "      | ${cr:-(no row)}" | cut -c1-500
checkx "B's doctor fails the chat row and says why" '[[ "$cr" == "✗ chat —"* && "$cr" == *"not the one chat.instances pins"* ]]'
H4="hub-wrong-key-$$"
r=$(hsend alice@a.test "$H4 said while the pin is wrong" kh4); echo "      | ${r:0:200}"
sleep 25
use B
checkx "alice's post is not delivered to bob" '! inpane bob "$H4"'
conf B shared hub
use B
up 6
ensure_running bob
checkx "with the right pin again B joins the room again" 'waitfor 60 hub_in'

say "a third member the server adds makes B leave the room"
out=$(adm room add "$HRID" "$ID_C" cat); echo "      | ${out:0:200}"
checkx "the server's operator adds C (served, never connected) to the hub's room" '[[ "$out" != *rror* ]]'
checkx "B leaves it, counted as third-member" 'waitfor 60 hub_third'
H5="hub-third-member-$$"
r=$(hsend alice@a.test "$H5 said while C is in the room" kh5); echo "      | ${r:0:200}"
sleep 25
use B
checkx "alice's post is not delivered to bob" '! inpane bob "$H5"'
out=$(adm room remove "$HRID" "$ID_C"); echo "      | ${out:0:200}"
checkx "with C removed B joins again" 'waitfor 60 hub_in'
H6="hub-rejoined-$$"
r=$(hsend alice@a.test "$H6 said after B joined again" kh6); echo "      | ${r:0:200}"
use B
checkx "a new post of alice reaches bob" 'waitfor 30 inpane bob "$H6"'
# On a failure, say why the hub's broker refused (its audit line).
if ! inpane bob "$H6"; then grep 'op=chat' "$WORK/a/.lever-state/broker.log" 2>/dev/null | grep 'decision=error' | tail -3 | cut -c1-300 | sed 's/^/      | hub audit: /'; fi
checkx "but nothing said while B was out of the room" '! inpane bob "$H4" && ! inpane bob "$H5"'

say "a stopped agent of B is not woken by the hub room"
use B
LW stop bob | tail -1 | sed 's/^/      | /'
checkx "bob is stopped" '! up_now bob'
H7="hub-while-stopped-$$"
r=$(hsend alice@a.test "$H7 said while bob is stopped" kh7); echo "      | ${r:0:200}"
sleep 25
use B
checkx "the post did not start bob" '! up_now bob'
ensure_running bob
sleep 25
checkx "bob started later has never been given it" '! inpane bob "$H7"'

say "deleting the hub's room deletes it on the server, with its messages"
SDIR="$SRV/state/shared/$(printf '%s' "$HRID" | sha256sum | cut -c1-32)"
checkx "the shared store holds the room's messages" '[ -d "$SDIR" ]'
dbody=$(python3 -c 'import json, sys; print(json.dumps({"login": "alice@a.test", "room": sys.argv[1]}))' "$HRID")
code=$(opsock A -o /dev/null -w '%{http_code}' -X POST http://lever/operator/rooms/delete -d "$dbody")
echo "      | $code"
checkx "A's operator deletes it on A's route (204)" '[ "$code" = 204 ]'
checkx "the server no longer holds it" 'srvroom "r is None"'
checkx "and its messages are gone from the shared store" '[ ! -e "$SDIR" ]'
checkx "B leaves it" 'waitfor 60 hub_out'
use B
rooms=$(capcall bob chat_rooms '{}')
checkx "and bob's chat_rooms no longer lists it" '[[ -n "$rooms" && "$rooms" != *"$HUB_NAME"* ]]'

say "a removed member's posts are refused, and nothing more reaches it"
out=$(adm room remove "$RID" "${ID[B]}"); echo "      | ${out:0:200}"
use B
MR="shared-e2e-after-removal-$$"
r=$(asend bob ops "$MR"); echo "      | ${r:0:250}"
checkx "bob's post to the room is refused" '[[ "$r" != *"\"ok\":true"* ]]'
use A
checkx "ann never sees it" '! inpane ann "$MR"'
MA2="shared-e2e-to-removed-$$"
r=$(asend ann ops "$MA2"); echo "      | ${r:0:250}"
sleep 25
use B
checkx "and bob gets nothing more from ann" '! inpane bob "$MA2"'

echo
if [ "$fail" = 0 ]; then echo "$(ts) ALL PASSED"; else echo "$(ts) SOME FAILED"; fi
exit $fail
