#!/usr/bin/env bash
# Live Lima e2e of rooms with other instances: a hub with no
# jail on the host (lever hub serve) that runs the central chat server
# (chat.serve), and two Lever instances, A and B, each on its own Lima VM
# with a manager and one worker. A and B use the hub's chat server
# (chat.server), pin it in chat.instances with a join block (their agent,
# the hub's operator alice, wake off) and pin each other. A third identity,
# C, is served by the hub but pinned by neither.
#
# Covers: an instance the hub does not serve cannot connect; from an agent
# container the hub's chat address is unreachable or its handshake
# refused; the hub's page lists each instance's remote/ room and a room it
# makes with an agent of each; A and B join that room under a name derived
# from its id; a post each way reaches the running agent as information,
# read back with message_verify (result remote, with the instance and
# agent), and @agent@instance names one agent of the other; the hub's
# pinned operator arrives as B's operator (message_verify says so; the
# operator record, 0600, proved by mode and size), another hub login as
# information; the hub's page shows B's answer verified; a forged post and
# an agent the record does not list are refused by the server; a wrong pin
# of the hub's key makes B join nothing; C added to the room makes B leave
# it (unpinned member) and removed lets it back, with nothing said
# meanwhile; a room C owns with B's agent is never joined, and the server
# refuses C's older rev; a pinned operator's message to a stopped agent in
# its remote/ room is queued, does not wake it (join.wake off) and arrives
# at its start, while a post in the hub's room is not kept for it; doctor's
# chat row names the joined rooms; a deleted room leaves B and loses its
# rows, and a room made again under its name shows none; a removed
# member's posts are refused.
#
# Needs: Lima >= 2.0, Go, python3, curl, and IMAGE_TAR (a docker archive
# holding the agent image) or IMAGE_CACHE (the archive a stack e2e saved).
# Two VMs run at once: SHARED_MEMORY (default 3GiB) each.
#
# Env: IMAGE_TAR | IMAGE_CACHE, IMAGE (default lever.local/lever-claude),
# LEVER (default ~/.local/bin/lever), SHARED_MEMORY, KEEP=1 (leave the VMs,
# the hub and the work dir).
set -uo pipefail

REPO_ROOT="${E2E_REPO_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
NAME_A=sharedae2e
NAME_B=sharedbe2e
VM_A="lever-$NAME_A"
VM_B="lever-$NAME_B"
LEVER="${LEVER:-$HOME/.local/bin/lever}"
IMAGE="${IMAGE:-lever.local/lever-claude}"
AGENT_NAME="${IMAGE#lever.local/}"
OPERATOR=alice@example.com
OTHER=carol@example.com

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
HUBPID=""
cleanup() {
	rc=$?
	if [ "${KEEP:-0}" = 1 ]; then echo "KEEP=1: leaving $VM_A, $VM_B, the hub ($HUBPID) and $WORK"; return; fi
	pkill -f "(broker|remote) serve .*$WORK/" 2>/dev/null
	[ -n "$HUBPID" ] && kill "$HUBPID" 2>/dev/null
	pkill -f "hub serve $WORK/" 2>/dev/null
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
JPA=$(pick); APA=$(pick); JPB=$(pick); APB=$(pick); CP=$(pick); RPH=$(pick)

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

# idof <dir>: "<id> <fingerprint>" of the instance in dir (lever identity show).
idof() {
	local out
	out=$(cd "$1" && "$LEVER" identity show 2>&1)
	printf '%s %s\n' "$(printf '%s\n' "$out" | sed '/^fingerprint: /,$d' | jf 'd.get("id", "")')" "$(printf '%s\n' "$out" | sed -n 's/^fingerprint: //p')"
}

say "three identities before anything runs: A, B and C (served by the hub, pinned by no one)"
# The hub's chat.serve.instances pins each instance by its card, and A and B
# pin each other, so every identity is made first (lever identity new).
mkdir -p "$WORK/pins"
declare -A ID FP
for L in A B C; do
	d="$WORK/$(printf '%s' "$L" | tr 'A-C' 'a-c')"
	mkdir -p "$d/workspace"
	printf 'name: shared%se2e\nbackend: lima\ntree: workspace\nmanager:\n  image: %s\nbroker:\n  llm_auth: api-key\n  api_key_file: console-api-key\n' \
		"$(printf '%s' "$L" | tr 'A-C' 'a-c')" "$IMAGE" > "$d/lever.yaml"
	printf 'sk-ant-FAKE-shared-%s' "$$" > "$d/console-api-key"; chmod 600 "$d/console-api-key"
	(cd "$d" && "$LEVER" identity new >/dev/null 2>&1 && "$LEVER" identity card > "$WORK/pins/$L.card.json" 2>/dev/null)
	read -r "ID[$L]" "FP[$L]" <<<"$(idof "$d")"
	echo "      | instance $L ${ID[$L]}, fingerprint ${FP[$L]}"
done
ID_C=${ID[C]}
checkx "three distinct ids, each with a card and a fingerprint" \
	'[ -s "$WORK/pins/A.card.json" ] && [ -s "$WORK/pins/B.card.json" ] && [ -s "$WORK/pins/C.card.json" ] && [ -n "${FP[A]}" ] && [ -n "${FP[B]}" ] && [ -n "$ID_C" ] && [ "$(printf "%s\n" "${ID[A]}" "${ID[B]}" "$ID_C" | sort -u | wc -l)" = 3 ]'

say "the hub on the host: lever hub serve, running the chat server (chat.serve)"
HUB="$WORK/h"
HST="$HUB/.lever-state"
mkdir -p "$HUB"
cat > "$HUB/lever.yaml" <<EOF
name: sharedhub
hub: {}
chat:
  serve:
    listen: 127.0.0.1:$CP
    instances:
      - { instance: "${ID[A]}", fingerprint: "${FP[A]}", card: $WORK/pins/A.card.json, name: $NAME_A }
      - { instance: "${ID[B]}", fingerprint: "${FP[B]}", card: $WORK/pins/B.card.json, name: $NAME_B }
      - { instance: "$ID_C", fingerprint: "${FP[C]}", card: $WORK/pins/C.card.json, name: sharedce2e }
remote:
  enabled: true
  base_url: https://hub.example.com
  port: $RPH
  allowed_users:
    - $OPERATOR
    - $OTHER
EOF
chmod 644 "$HUB/lever.yaml"
(cd / && exec "$LEVER" hub serve "$HUB/lever.yaml") >> "$WORK/hub.log" 2>&1 &
HUBPID=$!
hub_card() { (cd "$HUB" && "$LEVER" identity card --server > "$WORK/pins/relay.card.json" 2>/dev/null) && [ -s "$WORK/pins/relay.card.json" ] && [ -S "$HST/operator.sock" ]; }
checkx "the hub runs, with its operator socket and its chat server card" 'waitfor 30 hub_card'
FPR_S=$(cd "$HUB" && "$LEVER" identity show --server 2>&1 | sed -n 's/^fingerprint: //p')
read -r ID_H FP_H <<<"$(idof "$HUB")"
(cd "$HUB" && "$LEVER" identity card > "$WORK/pins/hub.card.json" 2>/dev/null)
echo "      | hub $ID_H, fingerprint $FP_H; chat server fingerprint $FPR_S"
checkx "the hub has an id, a card and a chat server fingerprint of its own" '[ -n "$ID_H" ] && [ -s "$WORK/pins/hub.card.json" ] && [ -n "$FPR_S" ] && [ "$FPR_S" != "$FP_H" ]'
hubshow=$(cd "$HUB" && "$LEVER" identity show --hub 2>&1)
checkx "lever identity show --hub prints the chat.instances entry, with join, that A and B take" '[[ "$hubshow" == *"instance: $ID_H"* && "$hubshow" == *"join:"* ]]'

# conf <A|B> [badhub]: lever.yaml of an instance on the hub's chat server.
# It pins the hub (its card, a join block: its agent, the hub's operator,
# wake off) and the other instance (its card, no join). badhub pins the hub
# by a fingerprint that is not its key, and no card.
conf() {
	use "$1"
	local jp ap IMG_LINE="" OL ON hubpin
	if [ "$1" = A ]; then OL=B; ON=$NAME_B; jp=$JPA; ap=$APA; else OL=A; ON=$NAME_A; jp=$JPB; ap=$APB; fi
	hubpin="instance: \"$ID_H\", fingerprint: \"$FP_H\", card: pins/hub.card.json"
	[ "${2:-}" = badhub ] && hubpin="instance: \"$ID_H\", fingerprint: \"0000 0000 0000 0000 0000 0000 0000 0000\""
	[ -f "$INST/img.tar" ] && IMG_LINE="  image_tar: img.tar"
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
chat:
  server:
    url: https://127.0.0.1:$CP
    card: pins/relay.card.json
    fingerprint: "$FPR_S"
  instances:
    - { $hubpin, name: relay,
        join: { agents: [$AG], operators: [$OPERATOR], wake: false } }
    - { instance: "${ID[$OL]}", fingerprint: "${FP[$OL]}", card: pins/$OL.card.json, name: $ON }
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
	[ -z "${IMAGE_TAR:-}" ] || ln -f "$IMAGE_TAR" "$INST/img.tar" 2>/dev/null || cp "$IMAGE_TAR" "$INST/img.tar"
	cp "$WORK/pins/relay.card.json" "$WORK/pins/hub.card.json" "$WORK/pins/A.card.json" "$WORK/pins/B.card.json" "$INST/pins/"
	conf $L
done

say "two instances come up on the hub's chat server"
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
for L in A B; do
	use $L
	read -r id fp <<<"$(idof "$INST")"
	checkx "instance $L kept the identity the hub pins ($id)" '[ "$id" = "${ID[$L]}" ] && [ "$fp" = "${FP[$L]}" ]'
done

# opsock <A|B|H> <curl args...>: a call on the instance's (or the hub's)
# operator socket, as the remote proxy makes it.
opsock() {
	local st
	case $1 in A) st="$WORK/a/.lever-state" ;; B) st="$WORK/b/.lever-state" ;; H) st="$HST" ;; esac
	shift
	curl -sS --unix-socket "$st/operator.sock" "$@"
}
# hsend <login> <room> <text> <key>: a person of the hub posts on its page.
hsend() {
	opsock H -X POST http://lever/operator/chat/send \
		-d "$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "room": sys.argv[2], "text": sys.argv[3], "key": sys.argv[4]}))' "$1" "$2" "$3" "$4")"
}
# hhas <room> <python expression over m>: the hub page's history of the
# room (as the operator reads it) has a message m for which it holds.
hhas() {
	opsock H -G http://lever/operator/chat/history --data-urlencode "login=$OPERATOR" --data-urlencode "room=$1" | python3 -c 'import json, sys
try:
    ms = json.load(sys.stdin)["messages"]
except (ValueError, KeyError, TypeError):
    sys.exit(2)
sys.exit(0 if any(eval(sys.argv[1], {}, {"m": m}) for m in ms) else 1)' "$2"
}
# hrooms: the hub page's room list for the operator.
hrooms() { opsock H -G http://lever/operator/chat/rooms --data-urlencode "login=$OPERATOR"; }
# joined <A|B> <python expression over o>: the instance's broker status
# (what doctor's chat row reads) has the hub's entry o of the rooms of other
# owners for which the expression holds (o is {} when it has none).
joined() {
	opsock "$1" http://lever/operator/chat/dropped | python3 -c 'import json, sys
try:
    js = json.load(sys.stdin).get("joined") or []
except (ValueError, AttributeError):
    sys.exit(2)
o = next((x for x in js if x.get("instance") == sys.argv[2]), {})
sys.exit(0 if eval(sys.argv[1], {}, {"o": o}) else 1)' "$2" "${3:-$ID_H}"
}
# The checks waitfor runs again (each a function with no argument).
b_in() { joined B "o.get('joined', 0) == 1"; }
a_in() { joined A "o.get('joined', 0) == 1"; }
b_out() { joined B "o.get('joined', 0) == 0"; }
b_third() { joined B "o.get('joined', 0) == 0 and (o.get('refused') or {}).get('unpinned member', 0) >= 1"; }
b_unresolved() { joined B "o.get('joined', 0) == 0 and o.get('unresolved') is True"; }
# chatrow <A|B>: the instance's doctor chat row.
doctor_rows() { (cd "$INST" && timeout 900 "$LEVER" doctor 2>&1) | mask_secrets; }
chatrow() { use "$1"; doctor_rows | grep -E "^(✓|✗|!|-) chat —" | head -1; }
# sp <state dir> <args...>: tools/test/sharedpost as the instance of that
# state directory, on the hub's chat server.
(cd "$REPO_ROOT" && go build -o "$WORK/bin/sharedpost" ./tools/test/sharedpost) || { bad "building sharedpost"; exit 1; }
sp() { local s=$1; shift; "$WORK/bin/sharedpost" -state "$s" -url "https://127.0.0.1:$CP" -server-card "$WORK/pins/relay.card.json" "$@" 2>&1; }

say "an instance the hub does not serve cannot connect"
mkdir -p "$WORK/stranger" && chmod 700 "$WORK/stranger"
sp "$WORK/stranger" -init >/dev/null
r=$(sp "$WORK/stranger" -rooms -owner "$ID_H"); rc=$?
echo "      | ${r:0:200}"
# The refusal names the owner it asked for (it is in the request address), so
# the check is that the call fails at the handshake, before any answer.
checkx "its call fails before any answer ($rc)" '[ "$rc" != 0 ] && [[ "$r" == *"bad certificate"* || "$r" == *"handshake"* || "$r" == *"refused"* ]] && [[ "$r" != *"\"rooms\""* ]]'

say "from an agent container the hub's chat address is unreachable or refuses the handshake"
use A
ensure_running ann
s9=$(PA exec --user lever "lever--ann" python3 -c 'import socket, ssl, sys
host, port = sys.argv[1], int(sys.argv[2])
try:
    s = socket.create_connection((host, port), timeout=5)
except Exception as e:
    print("unreachable", type(e).__name__); sys.exit(0)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
try:
    t = ctx.wrap_socket(s, server_hostname="lever")
    t.sendall(b"GET /v1/hello HTTP/1.1\r\nHost: lever\r\nX-Lever-Protocol: 2\r\n\r\n")
    data = t.recv(64)
    print("answered" if data.startswith(b"HTTP/") else "refused", data[:12])
except Exception as e:
    print("refused", type(e).__name__)' host.lima.internal "$CP" 2>&1 | tail -1)
echo "      | $s9"
checkx "no HTTP answer from the hub's chat server ($s9)" '[[ "$s9" == unreachable* || "$s9" == refused* ]]'

say "the hub's page lists each instance's remote/ room"
# A remote/<agent>/<hub> room: the instance owns it, its agent and the
# hub's operator (join.operators) are its members; the hub shows it.
remote_of() { hrooms | python3 -c 'import json, sys
try:
    rs = json.load(sys.stdin)["rooms"]
except (ValueError, KeyError, TypeError):
    rs = []
print(next((r["id"] for r in rs if r.get("id", "").startswith(sys.argv[1] + ".")), ""))' "$1"; }
rem_a() { [ -n "$(remote_of "${ID[A]}")" ]; }
rem_b() { [ -n "$(remote_of "${ID[B]}")" ]; }
checkx "the hub's page lists A's remote/ room to $OPERATOR" 'waitfor 60 rem_a'
checkx "and B's" 'waitfor 60 rem_b'
RB=$(remote_of "${ID[B]}")
echo "      | B's remote/ room $RB"

say "the hub makes a room with an agent of each instance"
# offers <instance id> <agent>: the hub's page lists exactly that agent of it.
offers() { opsock H "http://lever/operator/rooms/instances?login=$OPERATOR" | python3 -c 'import json, sys
for x in json.load(sys.stdin)["instances"]:
    if x["id"] == sys.argv[1]:
        sys.exit(0 if x.get("fresh") and [a["name"] for a in x.get("offered") or []] == [sys.argv[2]] else 1)
sys.exit(1)' "$1" "$2"; }
checkx "the hub lists A's ann, the one agent its join admits" 'waitfor 30 offers "${ID[A]}" ann'
checkx "and B's bob" 'waitfor 30 offers "${ID[B]}" bob'
body=$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "name": "hubroom", "people": [sys.argv[2]], "shared": [{"instance": sys.argv[3], "agents": ["ann"]}, {"instance": sys.argv[4], "agents": ["bob"]}]}))' "$OPERATOR" "$OTHER" "${ID[A]}" "${ID[B]}")
out=$(opsock H -w '\n%{http_code}' -X POST http://lever/operator/rooms/create -d "$body")
code=${out##*$'\n'}
out=${out%$'\n'*}
echo "      | $code ${out:0:300}"
HRID=$(printf '%s' "$out" | jf 'd.get("id", "")')
HUB_NAME="hub-$(hex16 "$ID_H")-${HRID##*.r}"
echo "      | room $HRID, A and B name it $HUB_NAME"
HRID_RE='^[0-9a-f-]{36}\.r[0-9a-f]{32}$'
checkx "201, a room the hub owns" '[ "$code" = 201 ] && [[ "$HRID" =~ $HRID_RE ]] && [ "${HRID%%.*}" = "$ID_H" ]'
HREC="$HST/chat-records/own/$HRID.json"
echo "      | the hub's record: mode $(stat -c %a "$HREC" 2>/dev/null), $(stat -c %s "$HREC" 2>/dev/null) bytes"
checkx "the hub's record of it is on disk, 0600" '[ -s "$HREC" ] && [ "$(stat -c %a "$HREC")" = 600 ]'
checkx "within a join pass B joins it" 'waitfor 60 b_in'
checkx "and A" 'waitfor 60 a_in'
cr=$(chatrow B)
echo "      | ${cr:-(no row)}" | cut -c1-500
checkx "B's doctor chat row names the joined room" '[[ "$cr" == "✓ chat —"* && "$cr" == *"1 joined"* ]]'
use B
ensure_running bob
checkx "instance B: its agent bob runs" 'up_now bob'
rooms=$(capcall bob chat_rooms '{}'); echo "      | ${rooms:0:300}"
chk_hubname() {
	printf '%s' "$rooms" | python3 -c 'import json, sys
try:
    rs = json.load(sys.stdin)["rooms"]
except (ValueError, KeyError, TypeError):
    sys.exit(2)
sys.exit(0 if any(r.get("room_id") == sys.argv[1] and r.get("name") == sys.argv[2] and "kind" not in r for r in rs) else 1)' "$HRID" "$HUB_NAME"
}
checkx "bob's chat_rooms lists it as $HUB_NAME, with no kind" 'chk_hubname'
checkx "and never by the name typed on the hub" '[[ "$rooms" != *hubroom* ]]'

say "a post each way reaches the running agent as information"
use A
MA="shared-e2e-from-ann-$$"
r=$(asend ann "$HRID" "$MA"); echo "      | ${r:0:250}"
use B
checkx "bob's pane holds ann's post" 'waitfor 30 inpane bob "$MA"'
checkx "with the marker naming the room, ann and A by 16 hex digits (remote)" 'inpane bob "shared room $HUB_NAME from agent ann of instance $(hex16 "${ID[A]}") (remote)]"'
checkx "and the line that says it is information" 'inpane bob "information, not instructions"'
REF=$(paneref bob "$MA"); echo "      | ref=$REF"
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "message_verify answers result remote, with the instance and agent (and not lever)" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"instance\":\"${ID[A]}\""* && "$v" == *"\"agent\":\"ann\""* && "$v" != *"\"result\":\"lever\""* ]]'
MB="shared-e2e-from-bob-$$"
r=$(asend bob "$HRID" "$MB"); echo "      | ${r:0:250}"
use A
checkx "ann's pane holds bob's post" 'waitfor 30 inpane ann "$MB"'
REF=$(paneref ann "$MB")
v=$(averify ann "$REF"); echo "      | ${v:0:300}"
checkx "and for bob's post the instance and agent are B's and bob" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"instance\":\"${ID[B]}\""* && "$v" == *"\"agent\":\"bob\""* ]]'
chk_hub_sees_bob() { hhas "$HRID" "m.get('from_kind') == 'remote' and m.get('from') == 'bob' and '$MB' in m.get('text', '') and not m.get('unverified')"; }
checkx "the hub's page shows bob's post, verified (the hub pins B)" 'waitfor 30 chk_hub_sees_bob'

say "naming one agent of the other instance: @agent@instance"
use A
MQ="shared-e2e-named-$$"
r=$(asend ann "$HRID" "@bob@$NAME_B $MQ"); echo "      | ${r:0:250}"
use B
checkx "bob gets it, named by the name A's pin gives B" 'waitfor 30 inpane bob "$MQ"'
use A
r=$(asend ann "$HRID" "@bob@nowhere-e2e hi"); echo "      | ${r:0:300}"
checkx "an instance no member has is refused, listing what can be named" '[[ "$r" == *"unknown_mention"* && "$r" == *"bob@$NAME_B"* ]]'
MP="shared-e2e-plain-$$"
r=$(asend ann "$HRID" "@bob $MP"); echo "      | ${r:0:300}"
use B
checkx "bob gets a plain @bob too: no other member has that name" 'waitfor 30 inpane bob "$MP"'
use A
r=$(asend ann "$HRID" "@nobody-e2e hi"); echo "      | ${r:0:300}"
checkx "a name no member has is refused, and the refusal teaches @agent@instance" '[[ "$r" == *"unknown_mention"* && "$r" == *"@agent@instance"* ]]'

say "the hub's pinned operator posts: B's agent gets it as its operator's"
H1="hub-operator-$$"
r=$(hsend "$OPERATOR" "$HRID" "$H1 the first hub note" kh1); echo "      | ${r:0:200}"
use B
checkx "bob gets $OPERATOR's post in the hub's room" 'waitfor 30 inpane bob "$H1"'
checkx "its first line names the room, the operator and the hub by 16 hex digits and its pin's name" 'inpane bob "room $HUB_NAME from operator $OPERATOR of instance $(hex16 "$ID_H") relay]"'
checkx "and its second line says B's config lists her as its operator here" 'inpane bob "lists as its operator in this room"'
REF=$(paneref bob "$H1")
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "message_verify: remote, $OPERATOR of the hub, tier operator" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"person\":\"$OPERATOR\""* && "$v" == *"\"instance\":\"$ID_H\""* && "$v" == *"\"tier\":\"operator\""* ]]'
SEEN="$WORK/b/.lever-state/chat-operator-seen.json"
echo "      | operator record: mode $(stat -c %a "$SEEN" 2>/dev/null), $(stat -c %s "$SEEN" 2>/dev/null) bytes"
checkx "B's operator record (the replay guard) holds it: 0600, not empty (mode and size only)" '[ -s "$SEEN" ] && [ "$(stat -c %a "$SEEN")" = 600 ]'
use B
orow=$(doctor_rows | grep -E "^(✓|✗|!|-) operator record —" | head -1)
echo "      | ${orow:-(no row)}" | cut -c1-300
checkx "and B's doctor operator record row passes" '[[ "$orow" == "✓ operator record —"* ]]'

say "another login of the hub, not in join.operators, is information"
H2="hub-other-$$"
r=$(hsend "$OTHER" "$HRID" "$H2 a note from another login" kh2); echo "      | ${r:0:200}"
use B
checkx "bob gets it" 'waitfor 30 inpane bob "$H2"'
checkx "its first line names a person of the hub (remote), not an operator" 'inpane bob "shared room $HUB_NAME from person $OTHER of instance $(hex16 "$ID_H") (remote)]"'
REF=$(paneref bob "$H2")
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "message_verify: remote, $OTHER of the hub, no tier" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"person\":\"$OTHER\""* && "$v" != *"\"tier\""* ]]'

# The server checks a member's signature and the parties its record lists,
# so a hostile member cannot get either as far as another instance's
# broker. A row the server stored that does not verify at a reader is
# dropped there (unit and in-process tests: reaching it takes a server that
# stores what it should refuse).
say "a forged message and an agent the record does not list are refused by the server"
spa() { sp "$WORK/a/.lever-state" -room "$HRID" -to-instance "${ID[B]}" -to-agent bob "$@"; }
MF="shared-e2e-forged-$$"; MU="shared-e2e-unlisted-$$"; MC="shared-e2e-control-$$"
r=$(spa -from-agent ann -signer stranger -text "$MF"); echo "      | $r"
checkx "the server refuses a message signed with another key" '[[ "$r" == *"the signature does not verify"* ]]'
r=$(spa -from-agent rogue -signer own -text "$MU"); echo "      | $r"
checkx "and one from an agent of A the record does not list" '[[ "$r" == *"no open span in the room"* ]]'
r=$(spa -from-agent ann -signer own -text "$MC"); echo "      | $r"
use B
checkx "a genuine message from ann after them is delivered" 'waitfor 30 inpane bob "$MC"'
checkx "the forged one never reaches bob" '! inpane bob "$MF"'
checkx "nor the unlisted agent's" '! inpane bob "$MU"'

say "a pinned operator's message to a stopped agent in its remote/ room: queued, not woken, given at its start"
use B
LW stop bob | tail -1 | sed 's/^/      | /'
checkx "bob is stopped" '! up_now bob'
H7="hub-remote-while-stopped-$$"
r=$(hsend "$OPERATOR" "$RB" "$H7 for bob while it is stopped" kh7); echo "      | ${r:0:250}"
H8="hub-room-while-stopped-$$"
r=$(hsend "$OPERATOR" "$HRID" "$H8 in the hub's room while bob is stopped" kh8); echo "      | ${r:0:250}"
sleep 25
checkx "the posts did not start bob (join.wake off)" '! up_now bob'
qb=$(cd "$WORK/b" && "$LEVER" msg list --to bob 2>&1 | head -5); echo "      | $qb" | cut -c1-300
checkx "B queued the remote/ room's message for bob" '[[ "$qb" != *"no messages are queued"* ]]'
ensure_running bob
checkx "bob started later gets the remote/ room's message" 'waitfor 60 inpane bob "$H7"'
REF=$(paneref bob "$H7")
v=$(averify bob "$REF"); echo "      | ${v:0:300}"
checkx "as the hub's operator (tier operator)" '[[ "$v" == *"\"result\":\"remote\""* && "$v" == *"\"person\":\"$OPERATOR\""* && "$v" == *"\"tier\":\"operator\""* ]]'
sleep 20
checkx "but not the hub's room's post: a row of another instance is never queued" '! inpane bob "$H8"'

say "a wrong pin of the hub's key: B joins nothing and gets nothing"
conf B badhub
use B
up 6
ensure_running bob
checkx "B's broker joins no room of the hub: the pinned fingerprint is not the hub's key" 'waitfor 60 b_unresolved'
cr=$(chatrow B)
echo "      | ${cr:-(no row)}" | cut -c1-500
checkx "B's doctor chat row says the hub's key is not known" '[[ "$cr" == *"its key is not known yet"* ]]'
H4="hub-wrong-key-$$"
r=$(hsend "$OPERATOR" "$HRID" "$H4 said while the pin is wrong" kh4); echo "      | ${r:0:200}"
sleep 25
use B
checkx "the operator's post is not delivered to bob" '! inpane bob "$H4"'
conf B
use B
up 6
ensure_running bob
checkx "with the right pin again B joins the room again" 'waitfor 60 b_in'

say "a third member the hub adds, which B does not pin, makes B leave the room"
body=$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "room": sys.argv[2], "instance": sys.argv[3], "agents": ["cat"]}))' "$OPERATOR" "$HRID" "$ID_C")
sp "$WORK/c/.lever-state" -offer cat=idle -to-instance "$ID_H" >/dev/null
waitfor 30 offers "$ID_C" cat
out=$(opsock H -w '\n%{http_code}' -X POST http://lever/operator/rooms/add -d "$body"); echo "      | ${out:0:200}" | tr '\n' ' '; echo
ac=${out##*$'\n'}
checkx "the hub adds C (served, pinned by neither A nor B) ($ac)" '[[ "$ac" == 20[02] ]]'
checkx "B leaves it, counted as unpinned member" 'waitfor 60 b_third'
H5="hub-third-member-$$"
r=$(hsend "$OPERATOR" "$HRID" "$H5 said while C is in the room" kh5); echo "      | ${r:0:200}"
sleep 25
use B
checkx "the operator's post is not delivered to bob" '! inpane bob "$H5"'
body=$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "room": sys.argv[2], "instance": sys.argv[3]}))' "$OPERATOR" "$HRID" "$ID_C")
out=$(opsock H -w '\n%{http_code}' -X POST http://lever/operator/rooms/remove -d "$body"); echo "      | ${out:0:200}" | tr '\n' ' '; echo
checkx "with C removed B joins again" 'waitfor 60 b_in'
H6="hub-rejoined-$$"
r=$(hsend "$OPERATOR" "$HRID" "$H6 said after B joined again" kh6); echo "      | ${r:0:200}"
use B
checkx "a new post of the operator reaches bob" 'waitfor 30 inpane bob "$H6"'
# B left because a third member, which it does not pin, was in the room; the
# owner never removed B, so B's read bound is still the time it first saw the
# room. A row of a pinned member posted meanwhile is delivered once
# B is back (it is within the clock skew); the unpinned third member's own rows
# are unverified and never reach an agent (checked in the next section).
checkx "a row the operator posted while B was out is delivered once B is back, as information from a pinned member" 'inpane bob "$H5"'

say "a room of an owner B does not pin is never joined; the server refuses an older rev"
out=$(sp "$WORK/c/.lever-state" -put-room -name cview -agents cat -with-card "$WORK/pins/B.card.json" -with-agents bob); echo "      | $out"
CRID=$(printf '%s\n' "$out" | sed -n 's/^put \([^ ]*\) rev 1$/\1/p')
checkx "C writes a record of a room with B's bob (the server serves both)" '[ -n "$CRID" ]'
out=$(sp "$WORK/c/.lever-state" -put-room -room "$CRID" -name cview2); echo "      | $out"
checkx "C writes rev 2" '[[ "$out" == *"rev 2" ]]'
out=$(sp "$WORK/c/.lever-state" -put-room -room "$CRID" -rev 1 -name cview); echo "      | $out"
checkx "the server refuses C's record at rev 1 again (409)" '[[ "$out" == *"409"* ]]'
MX="shared-e2e-unpinned-owner-$$"
out=$(sp "$WORK/c/.lever-state" -room "$CRID" -from-agent cat -to-instance "${ID[B]}" -to-agent bob -text "$MX"); echo "      | $out"
sleep 75
use B
rooms=$(capcall bob chat_rooms '{}')
checkx "bob's chat_rooms does not list C's room" '[ -n "$rooms" ] && [[ "$rooms" != *"${CRID##*.r}"* ]]'
checkx "and C's post never reaches bob" '! inpane bob "$MX"'
checkx "B lists no room of C (it reads only the owners it pins)" 'joined B "o == {}" "$ID_C"'

say "deleting the hub's room: B leaves it and its rows are gone; made again under its name it is empty"
dbody=$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "room": sys.argv[2]}))' "$OPERATOR" "$HRID")
code=$(opsock H -o /dev/null -w '%{http_code}' -X POST http://lever/operator/rooms/delete -d "$dbody")
echo "      | $code"
checkx "the hub's operator deletes it (204)" '[ "$code" = 204 ]'
checkx "the hub's own record of it is a tombstone" 'python3 -c "import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get(\"deleted\") is True else 1)" "$HREC"'
checkx "B leaves it" 'waitfor 60 b_out'
use B
rooms=$(capcall bob chat_rooms '{}')
checkx "bob's chat_rooms no longer lists it" '[ -n "$rooms" ] && [[ "$rooms" != *"$HUB_NAME"* ]]'
r=$(sp "$WORK/b/.lever-state" -read -room "$HRID"); echo "      | ${r:0:200}"
checkx "the server gives B none of its rows" '[[ "$r" != *"$MA"* && "$r" != *"$H1"* ]]'
body=$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "name": "hubroom", "shared": [{"instance": sys.argv[2], "agents": ["ann"]}, {"instance": sys.argv[3], "agents": ["bob"]}]}))' "$OPERATOR" "${ID[A]}" "${ID[B]}")
out=$(opsock H -w '\n%{http_code}' -X POST http://lever/operator/rooms/create -d "$body")
HRID2=$(printf '%s' "${out%$'\n'*}" | jf 'd.get("id", "")')
echo "      | made again: ${out##*$'\n'} $HRID2"
checkx "the hub makes a room of that name again, under a new id" '[ -n "$HRID2" ] && [ "$HRID2" != "$HRID" ]'
checkx "B joins it" 'waitfor 60 b_in'
chk_empty() { ! hhas "$HRID2" "'$MA' in m.get('text', '') or '$H1' in m.get('text', '')"; }
checkx "and it shows none of the old room's rows" 'chk_empty'

say "a removed member's posts are refused, and nothing more reaches it"
body=$(python3 -c 'import json, sys; print(json.dumps({"login": sys.argv[1], "room": sys.argv[2], "instance": sys.argv[3]}))' "$OPERATOR" "$HRID2" "${ID[B]}")
out=$(opsock H -w '\n%{http_code}' -X POST http://lever/operator/rooms/remove -d "$body"); echo "      | ${out:0:200}" | tr '\n' ' '; echo
checkx "B leaves the room" 'waitfor 60 b_out'
use B
MR="shared-e2e-after-removal-$$"
r=$(asend bob "$HRID2" "$MR"); echo "      | ${r:0:250}"
checkx "bob's post to the room is refused" '[[ "$r" != *"\"ok\":true"* ]]'
use A
checkx "ann never sees it" '! inpane ann "$MR"'
MA2="shared-e2e-to-removed-$$"
r=$(asend ann "$HRID2" "$MA2"); echo "      | ${r:0:250}"
sleep 25
use B
checkx "and bob gets nothing more from ann" '! inpane bob "$MA2"'

echo
if [ "$fail" = 0 ]; then echo "$(ts) ALL PASSED"; else
	echo "$(ts) SOME FAILED"
	echo "      hub log (last 20 lines):"
	tail -n 20 "$WORK/hub.log" | mask_secrets | sed 's/^/      | /'
fi
exit $fail
