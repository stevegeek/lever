#!/usr/bin/env bash
# No-VM e2e of a hub with no jail (lever hub serve, config hub: {}). Runs on
# the host alone: no Lima, no podman, no image. A central chat server
# (requests: true) in a temporary directory, a hub beside it that reaches
# the server's admin socket, and a stand-in member instance played by
# tools/test/sharedpost (an identity of its own, no lever.yaml).
#
# Covers: the hub and the member ask to connect and are approved by their
# fingerprints; lever doctor passes with no limactl or podman (stubs on PATH
# that record a call); the page admits only a listed login, once, from the
# front's header (no header, an unlisted login, two headers, a comma-joined
# value and another Host are refused); no agent route exists; a shared room
# made through the page is on the server with the hub (no agents) and the
# member; a person's post is read back on the page and by the member, signed
# by the hub's key; the member's post shows on the hub's page (the shared
# feed); the process holds one TCP listener, on loopback, and its state has
# no CA, broker key or agent state; the hub's peak resident memory under 200
# messages with 3 event streams open (VmHWM, printed; over 64 MiB fails);
# a second hub serve on the directory exits and leaves the first serving;
# lever up and lever stop refuse in one line and touch no backend; a hub
# config with a manager: key, chat off (a held identity lock) and a ca.key
# in the state directory each make hub serve exit non-zero; a restart keeps
# the rooms; deleting the room deletes it on the server.
#
# Needs: Linux (/proc), Go, python3, curl, ss, flock. Takes a few minutes.
# Env: LEVER and SHAREDPOST (binaries to use; default: built into the work
# directory), KEEP=1 (leave the work directory).
set -uo pipefail

REPO_ROOT="${E2E_REPO_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
HUB_RSS_LIMIT_KIB=$((64 * 1024))

ts() { date -u +%H:%M:%SZ; }
fail=0
say() { printf '\n%s === %s ===\n' "$(ts)" "$*"; }
ok() { printf '%s   PASS: %s\n' "$(ts)" "$*"; }
bad() { printf '%s   FAIL: %s\n' "$(ts)" "$*"; fail=1; }
checkx() { local what=$1; shift; if eval "$*"; then ok "$what"; else bad "$what"; fi; }
waitfor() { local n=$1; shift; for _ in $(seq "$n"); do eval "$*" && return 0; sleep 1; done; return 1; }
show() { printf '%s\n' "$*" | head -c 400 | sed 's/^/      | /'; echo; }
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

[ "$(uname -s)" = Linux ] || { echo "hub-e2e: Linux only (it reads /proc)"; exit 1; }
for c in python3 curl ss flock; do command -v $c >/dev/null 2>&1 || { echo "hub-e2e: $c not found"; exit 1; }; done
WORK="$(mktemp -d /tmp/hube2e.XXXXXX)"
PIDS=()
HUBPID=""
cleanup() {
	rc=$?
	for p in "${PIDS[@]}" $HUBPID; do kill "$p" 2>/dev/null; done
	wait 2>/dev/null
	if [ "${KEEP:-0}" = 1 ]; then echo "KEEP=1: leaving $WORK"; else rm -rf "$WORK"; fi
	exit $rc
}
trap cleanup EXIT

port_busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
USED=" "
pick() { local p; while :; do p=$((21000 + RANDOM % 8000)); port_busy $p || [[ "$USED" == *" $p "* ]] || break; done; USED="$USED$p "; echo $p; }
CP=$(pick); WP_=$(pick); RP=$(pick)

say "binaries"
mkdir -p "$WORK/bin"
if [ -z "${LEVER:-}" ] || [ -z "${SHAREDPOST:-}" ]; then
	(cd "$REPO_ROOT" && CGO_ENABLED=0 GOMEMLIMIT=2GiB go build -p 2 -o "$WORK/bin/" ./cmd/lever ./tools/test/sharedpost) || { bad "building lever and sharedpost"; exit 1; }
	LEVER="$WORK/bin/lever"
	SHAREDPOST="$WORK/bin/sharedpost"
fi
"$LEVER" version | head -1 | sed 's/^/      | /'
# Stubs that record any call: a hub must reach neither.
STUB="$WORK/stub"
TOUCHED="$WORK/backend-touched"
mkdir -p "$STUB"
for b in limactl podman docker orb orbctl; do
	printf '#!/bin/sh\necho "%s $*" >> "%s"\nexit 1\n' "$b" "$TOUCHED" > "$STUB/$b"
	chmod 755 "$STUB/$b"
done
export PATH="$STUB:$PATH" LEVER_PROGRESS=plain
checkx "limactl and podman on PATH are the recording stubs" '[ "$(command -v limactl)" = "$STUB/limactl" ] && [ "$(command -v podman)" = "$STUB/podman" ]'

# server_up: the central chat server (requests: true, admin page on), its
# card and fingerprint (FPR_S), its admin web token (TOKEN).
SRV="$WORK/srv"
CFG="$SRV/chat-server.yaml"
server_up() {
	mkdir -p "$SRV/state" "$WORK/pins"
	chmod 700 "$SRV" "$SRV/state"
	cat > "$CFG" <<EOF
listen: 127.0.0.1:$CP
state: $SRV/state
name: relay
requests: true
admin_listen: 127.0.0.1:$WP_
EOF
	chmod 600 "$CFG"
	"$LEVER" chat serve --config "$CFG" > "$SRV/serve.log" 2>&1 &
	PIDS+=($!)
	waitfor 30 '[ -S "$SRV/state/admin/admin.sock" ]'
	"$LEVER" chat card --config "$CFG" > "$WORK/pins/relay.card.json" 2> "$SRV/card.err"
	FPR_S=$(grep -oE '([0-9a-f]{4} ){7}[0-9a-f]{4}' "$SRV/card.err" | head -1)
	TOKEN=$(cat "$SRV/state/admin-token" 2>/dev/null)
}
adm() { "$LEVER" chat admin "$@" --config "$CFG" 2>&1; }
API="http://127.0.0.1:$WP_/admin/v1/state"
# srvroom <python expression over r>: room RID in the server's state (r is
# None when the server does not hold it).
srvroom() {
	curl -s -H "Authorization: Bearer $TOKEN" "$API" | python3 -c 'import json, sys
try:
    rs = json.load(sys.stdin).get("rooms") or []
except (ValueError, AttributeError):
    sys.exit(2)
r = next((x for x in rs if x.get("id") == sys.argv[2]), None)
sys.exit(0 if eval(sys.argv[1], {}, {"r": r}) else 1)' "$1" "$RID"
}

say "the central chat server (requests: true)"
server_up
echo "      | server fingerprint: $FPR_S"
checkx "the server runs, its card and fingerprint are printed" '[ -S "$SRV/state/admin/admin.sock" ] && [ -s "$WORK/pins/relay.card.json" ] && [ -n "$FPR_S" ]'

say "the stand-in member asks to connect"
MEM="$WORK/member"
mkdir -p "$MEM" && chmod 700 "$MEM"
sp() { "$SHAREDPOST" -state "$MEM" -url "https://127.0.0.1:$CP" -server-card "$WORK/pins/relay.card.json" "$@" 2>&1; }
out=$(sp -connect); show "$out"
ID_M=$(printf '%s\n' "$out" | sed -n 's/^id //p')
FP_M=$(printf '%s\n' "$out" | sed -n 's/^fingerprint //p')
checkx "the member has an id and a fingerprint, and its request waits" '[ -n "$ID_M" ] && [ -n "$FP_M" ] && [[ "$out" == *"state pending"* ]]'

say "the hub's directory: lever.yaml read-only to the hub, no backend, no tree"
HUB="$WORK/hub"
HST="$HUB/.lever-state"
SERVE_HOST=hub.example.com
mkdir -p "$HUB"
# hubconf <dir> [extra top-level yaml]: a hub's lever.yaml.
hubconf() {
	cat > "$1/lever.yaml" <<EOF
name: hube2e
hub: {}
chat:
  server:
    url: https://127.0.0.1:$CP
    card: $WORK/pins/relay.card.json
    fingerprint: "$FPR_S"
    admin_socket: $SRV/state/admin/admin.sock
  instances:
    - { instance: "$ID_M", fingerprint: "$FP_M" }
remote:
  enabled: true
  base_url: https://$SERVE_HOST
  port: $RP
  allowed_users:
    - alice@example.com
    - { login: bob@example.com, handle: bob }
${2:-}
EOF
	chmod 644 "$1/lever.yaml"
}
hubconf "$HUB"

# hub_start: lever hub serve in the background (HUBPID); hub_stop: SIGTERM,
# and its exit code in HUBRC.
hub_start() {
	(cd / && exec "$LEVER" hub serve "$HUB/lever.yaml") >> "$WORK/hub.log" 2>&1 &
	HUBPID=$!
}
hub_stop() {
	kill -TERM "$HUBPID" 2>/dev/null
	for _ in $(seq 30); do kill -0 "$HUBPID" 2>/dev/null || break; sleep 0.5; done
	wait "$HUBPID" 2>/dev/null
	HUBRC=$?
	HUBPID=""
}
# hub_once [timeout]: one hub serve in the foreground (OUT, RC).
hub_once() { OUT=$(cd / && timeout "${1:-30}" "$LEVER" hub serve "$HUB/lever.yaml" 2>&1); RC=$?; }

say "the hub starts and asks to connect"
hub_start
opsock_up() { [ -S "$HST/operator.sock" ]; }
checkx "the hub makes its identity and its operator socket" 'waitfor 30 opsock_up'
idshow=$(cd "$HUB" && "$LEVER" identity show 2>&1)
ID_H=$(printf '%s\n' "$idshow" | sed '/^fingerprint: /,$d' | jf 'd.get("id", "")')
FP_H=$(printf '%s\n' "$idshow" | sed -n 's/^fingerprint: //p')
(cd "$HUB" && "$LEVER" identity card > "$WORK/pins/hub.card.json" 2>/dev/null)
echo "      | hub $ID_H, fingerprint $FP_H"
checkx "lever identity show and card work on a hub" '[ -n "$ID_H" ] && [ -n "$FP_H" ] && [ -s "$WORK/pins/hub.card.json" ]'
hubshow=$(cd "$HUB" && "$LEVER" identity show --hub 2>&1)
checkx "lever identity show --hub prints the chat.hub block for agent instances" '[[ "$hubshow" == *"$ID_H"* && "$hubshow" == *"hub:"* ]]'
lst=""
for _ in $(seq 30); do lst=$(adm list); [[ "$lst" == *"$ID_H"* ]] && break; sleep 1; done
checkx "the server lists the hub's request" '[[ "$lst" == *"$ID_H"* && "$lst" == *"$ID_M"* ]]'

say "approval by fingerprint"
out=$(adm approve "$ID_H" "0000 0000 0000 0000 0000 0000 0000 0000"); rc=$?
checkx "a wrong fingerprint is refused" '[ "$rc" != 0 ]'
out=$(adm approve "$ID_H" "$FP_H"); show "$out"
checkx "the hub is approved by its fingerprint" '[[ "$out" == *approved* ]]'
out=$(adm approve "$ID_M" "$FP_M"); show "$out"
checkx "the member is approved by its fingerprint" '[[ "$out" == *approved* ]]'

# H <login|-> <method> <path> [curl args...]: a request to the hub's page as
# the front sends it (Host and Origin of base_url, the login header).
H() {
	local login=$1 m=$2 p=$3 hdr=()
	shift 3
	[ "$login" != - ] && hdr=(-H "Tailscale-User-Login: $login")
	curl -sS -X "$m" -H "Host: $SERVE_HOST" -H "Origin: https://$SERVE_HOST" "${hdr[@]}" "$@" "http://127.0.0.1:$RP$p"
}
code() { H "$@" -o /dev/null -w '%{http_code}'; }
J() { local login=$1 m=$2 p=$3 body=$4; H "$login" "$m" "$p" -H "Content-Type: application/json" --data-binary "$body" -w '\n%{http_code}'; }

say "the page: one listed login, from the front's header"
page_up() { [ "$(code alice@example.com GET /lever/chat)" = 200 ]; }
checkx "the page answers 200 for a listed login" 'waitfor 30 page_up'
checkx "no login header: 403" '[ "$(code - GET /lever/api/agents)" = 403 ]'
checkx "an unlisted login: 403" '[ "$(code mallory@example.com GET /lever/api/agents)" = 403 ]'
checkx "two login headers: 403" '[ "$(code alice@example.com GET /lever/api/agents -H "Tailscale-User-Login: bob@example.com")" = 403 ]'
checkx "a comma-joined login: 403" '[ "$(code "alice@example.com,bob@example.com" GET /lever/api/agents)" = 403 ]'
checkx "another Host: 403" '[ "$(curl -s -o /dev/null -w %{http_code} -H "Host: evil.example.com" -H "Tailscale-User-Login: alice@example.com" "http://127.0.0.1:$RP/lever/api/agents")" = 403 ]'
ag=$(H alice@example.com GET /lever/api/agents); show "$ag"
checkx "the agent list is empty, the login an operator" '[ "$(printf "%s" "$ag" | jf "len(d[\"agents\"]) == 0 and d.get(\"tier\") == \"operator\"")" = True ]'
for p in /lever/api/agents/x/info /lever/api/agents/x/live /lever/api/files/x /lever/api/templates /lever/terminal/x /lever/go/x/chat; do
	checkx "no agent route: GET $p is 404" '[ "$(code alice@example.com GET "$p")" = 404 ]'
done
checkx "no agent route: POST wake is 404" '[ "$(code alice@example.com POST /lever/api/agents/x/wake -H "Content-Type: application/json" -d "{}")" = 404 ]'

say "lever doctor on the hub, with no limactl or podman"
chat_up() { (cd "$HUB" && "$LEVER" doctor 2>&1) | grep -q "^✓ chat —"; }
checkx "the hub's chat is up (doctor's chat row passes)" 'waitfor 60 chat_up'
(cd "$HUB" && "$LEVER" doctor > "$WORK/doctor.txt" 2>&1); drc=$?
sed 's/^/      | /' "$WORK/doctor.txt" | cut -c1-220
checkx "lever doctor passes ($drc)" '[ "$drc" = 0 ]'
checkx "it has the hub's rows and no jail row" 'grep -q "^✓ hub —" "$WORK/doctor.txt" && grep -q "^✓ room admin —" "$WORK/doctor.txt" && ! grep -qiE "^. (vm|jail|image|podman|lima|manager)" "$WORK/doctor.txt"'
checkx "nothing called limactl or podman" '[ ! -e "$TOUCHED" ]'

say "a shared room made on the page, with the member's agent"
# roombody <name> <other login>: a shared room with the member's planner and
# both people of the hub.
roombody() { python3 -c 'import json, sys; print(json.dumps({"name": sys.argv[1], "people": [sys.argv[2]], "shared": [{"instance": sys.argv[3], "agents": ["planner"]}]}))' "$1" "$2" "$ID_M"; }
out=$(J alice@example.com POST /lever/api/rooms "$(roombody e2e-room bob@example.com)")
c=${out##*$'\n'}; out=${out%$'\n'*}; show "$c $out"
RID=$(printf '%s' "$out" | jf 'd.get("id", "")')
checkx "201, a room with a server room id" '[ "$c" = 201 ] && [[ "$RID" =~ ^[0-9a-f-]{36}\.r[0-9a-f]{32}$ ]]'
checkx "the server holds it, made by the hub, the hub (no agents) and the member (planner) its members" \
	'srvroom "r is not None and r.get(\"hub\") == \"$ID_H\" and sorted((m[\"instance\"], tuple(m.get(\"agents\") or ())) for m in r[\"members\"]) == sorted([(\"$ID_H\", ()), (\"$ID_M\", (\"planner\",))])"'
checkx "the hub's room book holds it" 'grep -rqF "$RID" "$HST/rooms"'
rooms=$(H bob@example.com GET /lever/api/rooms)
checkx "another login of the hub sees it (every login is an operator)" '[[ "$rooms" == *"$RID"* ]]'

say "a person posts through the page; the page and the member read it"
# post <login> <room> <text> <key>: a person's post through the page; a
# whole-room post waits (503) until the hub has read the room's members from
# the server, a few seconds after the room is made. Answers the last status.
post() {
	local c
	for _ in $(seq 20); do
		c=$(code "$1" POST "/lever/api/rooms/$2/messages" -H "Content-Type: application/json" \
			--data-binary "$(python3 -c 'import json, sys; print(json.dumps({"text": sys.argv[1], "key": sys.argv[2]}))' "$3" "$4")")
		[ "$c" = 503 ] || break
		sleep 1
	done
	echo "$c"
}
P1="hub-e2e-person-$$"
c=$(post alice@example.com "$RID" "$P1 hello from the hub" k-p1); show "$c"
checkx "the post is accepted" '[ "$c" = 200 ] || [ "$c" = 201 ]'
hist() { H "${2:-alice@example.com}" GET "/lever/api/rooms/$1/messages"; }
hasmsg() {
	hist "$1" "${3:-}" | python3 -c 'import json, sys
try:
    ms = json.load(sys.stdin)["messages"]
except (ValueError, KeyError):
    sys.exit(2)
sys.exit(0 if any(eval(sys.argv[1], {}, {"m": m}) for m in ms) else 1)' "$2"
}
checkx "the page's history shows it as alice's" 'hasmsg "$RID" "\"$P1\" in m.get(\"text\", \"\") and m.get(\"fromKind\") == \"user\""'
memread() { sp -read -room "$RID" -verify-card "$WORK/pins/hub.card.json"; }
chk_member_reads() { memread | python3 -c 'import json, sys
ok = False
for line in sys.stdin:
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if sys.argv[1] in m.get("text", "") and m.get("verified") is True and m.get("from", "").startswith("user:"):
        ok = True
sys.exit(0 if ok else 1)' "$P1"; }
checkx "the member reads it from the server, signed by the hub's key" 'chk_member_reads'

say "the member's agent posts; the hub's page shows it (the shared feed)"
M1="hub-e2e-member-$$"
out=$(sp -room "$RID" -from-agent planner -text "$M1 an answer from the member"); show "$out"
checkx "the server takes the member's post" '[[ "$out" == posted* ]]'
chk_page_member() { hasmsg "$RID" "\"$M1\" in m.get(\"text\", \"\") and m.get(\"fromKind\") == \"remote\" and m.get(\"from\") == \"planner\" and not m.get(\"unverified\")"; }
checkx "the hub's page shows it, from the member's agent, verified (the hub pins the member)" 'waitfor 30 chk_page_member'
M2="hub-e2e-unlisted-$$"
out=$(sp -room "$RID" -from-agent rogue -text "$M2"); show "$out"
checkx "an agent of the member the room does not list is refused by the server" '[[ "$out" == *"not allowed in this room"* ]]'
M3="hub-e2e-forged-$$"
out=$(sp -room "$RID" -from-agent planner -signer stranger -text "$M3"); show "$out"
checkx "a post signed with another key is refused by the server" '[[ "$out" == *"does not verify"* ]]'
checkx "neither shows on the page" '! hasmsg "$RID" "\"$M2\" in m.get(\"text\", \"\") or \"$M3\" in m.get(\"text\", \"\")"'

say "one process, one TCP listener on loopback, no agent state"
lst=$(ss -Hltnp 2>/dev/null | grep "pid=$HUBPID,")
show "$lst"
checkx "the hub holds exactly one TCP listener, 127.0.0.1:$RP" '[ "$(printf "%s\n" "$lst" | grep -c .)" = 1 ] && [[ "$lst" == *"127.0.0.1:$RP "* ]]'
checkx "the state directory is 0700, the operator socket 0600" '[ "$(stat -c %a "$HST")" = 700 ] && [ "$(stat -c %a "$HST/operator.sock")" = 600 ]'
checkx "no ca.key, broker.key, runtime/, usage-ledger/, message-queue/, tools/ or directive.sock" \
	'(for f in ca.key broker.key runtime usage-ledger message-queue tools directive.sock; do [ ! -e "$HST/$f" ] || exit 1; done)'
checkx "the pid file names this process" '[ "$(cat "$HST/broker.pid" 2>/dev/null | tr -dc 0-9)" = "$HUBPID" ]'

say "footprint: 200 messages in 3 rooms with 3 event streams open"
R2=$(J alice@example.com POST /lever/api/rooms "$(roombody e2e-two bob@example.com)" | head -1 | jf 'd.get("id", "")')
R3=$(J bob@example.com POST /lever/api/rooms "$(roombody e2e-three alice@example.com)" | head -1 | jf 'd.get("id", "")')
checkx "two more shared rooms" '[ -n "$R2" ] && [ -n "$R3" ]'
checkx "each takes a post once the hub has read its members" '[[ "$(post bob@example.com "$R2" warm-2 k-warm-2)" == 20[01] && "$(post alice@example.com "$R3" warm-3 k-warm-3)" == 20[01] ]]'
for i in 1 2 3; do
	who=alice@example.com; [ $i = 2 ] && who=bob@example.com
	H "$who" GET /lever/api/rooms > /dev/null
	H "$who" GET /lever/api/events -N --max-time 600 > "$WORK/events$i.txt" 2>/dev/null &
	PIDS+=($!)
done
sleep 2
ROOMS=("$RID" "$R2" "$R3")
posted=0
t0=$(date +%s)
for i in $(seq 200); do
	who=alice@example.com; [ $((i % 2)) = 0 ] && who=bob@example.com
	r=${ROOMS[$((i % 3))]}
	c=$(code "$who" POST "/lever/api/rooms/$r/messages" -H "Content-Type: application/json" \
		--data-binary "{\"text\": \"load $i $(printf 'x%.0s' $(seq 200))\", \"key\": \"k-load-$i\"}")
	case $c in 200 | 201) posted=$((posted + 1)) ;; *) [ "$posted" -lt 3 ] && echo "      | post $i: $c" ;; esac
	if [ $((i % 20)) = 0 ]; then sp -room "$r" -from-agent planner -text "member load $i" > /dev/null; fi
done
echo "      | $posted of 200 posted in $(( $(date +%s) - t0 )) s"
checkx "all 200 posts are taken" '[ "$posted" = 200 ]'
for r in "${ROOMS[@]}"; do hist "$r" > /dev/null; hist "$r" bob@example.com > /dev/null; done
sleep 6
checkx "every event stream got an event for each message" '(for i in 1 2 3; do [ "$(grep -c "^event: " "$WORK/events$i.txt")" -ge 200 ] || exit 1; done)'
HWM=$(sed -n 's/^VmHWM:[[:space:]]*\([0-9]*\) kB/\1/p' "/proc/$HUBPID/status")
RSS=$(sed -n 's/^VmRSS:[[:space:]]*\([0-9]*\) kB/\1/p' "/proc/$HUBPID/status")
FDS=$(ls "/proc/$HUBPID/fd" 2>/dev/null | wc -l)
THR=$(sed -n 's/^Threads:[[:space:]]*//p' "/proc/$HUBPID/status")
echo "      | hub pid $HUBPID: peak resident (VmHWM) $HWM kB = $((HWM / 1024)) MiB; resident now (VmRSS) $RSS kB; $FDS open fds; $THR threads"
echo "HUB_FOOTPRINT vmhwm_kib=$HWM vmrss_kib=$RSS fds=$FDS"
checkx "the hub's peak resident memory is under 64 MiB ($HWM kB)" '[ -n "$HWM" ] && [ "$HWM" -le "$HUB_RSS_LIMIT_KIB" ]'
for p in "${PIDS[@]:1}"; do kill "$p" 2>/dev/null; done
PIDS=("${PIDS[0]}")

say "doctor counts the rooms the hub made on the server"
ra=$(cd "$HUB" && "$LEVER" doctor 2>&1 | grep -E "^(✓|✗|!|-) room admin —")
show "$ra"
checkx "the room admin row: 3 rooms made by this hub, all in its room book" '[[ "$ra" == "✓ room admin —"* && "$ra" == *"3 rooms made by this instance, all in its room book"* ]]'

say "a second hub serve on the directory"
hub_once 20
show "$OUT"
checkx "exits non-zero, naming the running hub" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *"holds this hub"* ]]'
checkx "the first keeps its socket and serves" '[ -S "$HST/operator.sock" ] && kill -0 "$HUBPID" && [ "$(code alice@example.com GET /lever/chat)" = 200 ]'

say "the jail commands refuse a hub in one line and touch no backend"
for verb in up stop apply reload destroy health; do
	OUT=$(cd "$HUB" && timeout 60 "$LEVER" $verb 2>&1); RC=$?
	show "$OUT"
	checkx "lever $verb: non-zero, one line, naming the hub" '[ "$RC" != 0 ] && [ "$(printf "%s\n" "$OUT" | grep -c .)" = 1 ] && [[ "$OUT" == *hub* ]]'
done
checkx "nothing called limactl or podman" '[ ! -e "$TOUCHED" ]'
checkx "and the hub still serves" 'kill -0 "$HUBPID" && [ "$(code alice@example.com GET /lever/chat)" = 200 ]'

say "a hub config with a manager: key is refused at load"
mkdir -p "$WORK/badhub"
hubconf "$WORK/badhub" "manager:
  image: lever.local/lever-claude"
OUT=$(cd / && timeout 30 "$LEVER" hub serve "$WORK/badhub/lever.yaml" 2>&1); RC=$?
show "$OUT"
checkx "hub serve exits non-zero and names the key" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *manager* ]]'
checkx "and makes no state" '[ ! -e "$WORK/badhub/.lever-state" ]'

say "SIGTERM stops the hub"
hub_stop
checkx "it exits ($HUBRC) and removes its socket and pid file" '[ ! -e "$HST/operator.sock" ] && [ ! -e "$HST/broker.pid" ]'
checkx "nothing listens on its port" '! port_busy "$RP"'

say "chat off: a held identity lock makes hub serve exit non-zero"
flock -o "$HST/identity/lock" sleep 60 &
LOCKPID=$!
PIDS+=($LOCKPID)
sleep 0.5
hub_once 30
show "$OUT"
checkx "it exits non-zero with 'hub: chat is off: <reason>'" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *"hub: chat is off: "* ]]'
checkx "the reason names the identity lock, never lever stop" '[[ "$OUT" == *"identity lock"* && "$OUT" != *"lever stop"* ]]'
kill "$LOCKPID" 2>/dev/null; wait "$LOCKPID" 2>/dev/null

say "a ca.key in the state directory makes hub serve refuse"
: > "$HST/ca.key"; chmod 600 "$HST/ca.key"
hub_once 30
show "$OUT"
checkx "it exits non-zero naming ca.key" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *ca.key* ]]'
rm -f "$HST/ca.key"

say "a restart keeps the rooms"
hub_start
checkx "the hub serves again" 'waitfor 30 page_up'
chk_rooms_kept() { local r; r=$(H alice@example.com GET /lever/api/rooms); [[ "$r" == *"$RID"* && "$r" == *"$R2"* && "$r" == *"$R3"* ]]; }
checkx "the three rooms are listed" 'waitfor 30 chk_rooms_kept'
chk_page_person() { hasmsg "$RID" "\"$P1\" in m.get(\"text\", \"\")"; }
checkx "and the first room's history holds the person's and the member's posts" 'waitfor 30 "chk_page_person && chk_page_member"'

say "deleting the room on the page deletes it on the server"
c=$(code alice@example.com DELETE "/lever/api/rooms/$RID")
show "$c"
checkx "the page answers 200" '[ "$c" = 200 ]'
checkx "the server no longer holds it" 'srvroom "r is None"'
checkx "nothing called limactl or podman, the whole run" '[ ! -e "$TOUCHED" ]'

echo
if [ "$fail" = 0 ]; then echo "$(ts) ALL PASSED"; else
	echo "$(ts) SOME FAILED"
	echo "      hub log (last 30 lines):"
	tail -n 30 "$WORK/hub.log" | sed 's/^/      | /'
fi
exit $fail
