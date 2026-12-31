#!/usr/bin/env bash
# No-VM e2e of a hub with no jail (lever hub serve, config hub: {}) that runs
# the central chat server (chat.serve). Runs on the host alone: no Lima, no
# podman, no image. The hub in a temporary directory, its chat server the
# child it supervises (lever broker chat), and a stand-in member instance
# played by tools/test/sharedpost (an identity of its own, no lever.yaml),
# pinned by its card in chat.serve.instances.
#
# Covers: the hub's identity, its chat.instances entry (identity show --hub)
# and its chat server card (identity show --server); lever doctor passes with
# no limactl or podman (stubs on PATH that record a call); the page admits
# only a listed login, once, from the front's header (no header, an unlisted
# login, two headers, a comma-joined value and another Host are refused); no
# agent route exists; a room made through the page is a record the hub signs
# (0600 on disk) and the server serves the member, listing the member's
# agent; a person's post is read back on the page and by the member, signed
# by the hub's key; files go both ways between the page and the member with
# the same bytes, are viewed on the page unless the member closed that, and a
# refused type is refused at the upload; a message that waits for a member that is away runs
# its wake command, once in min_interval; the member's post shows on the hub's page, verified; an
# unlisted agent of the member and a forged signature are refused by the
# server; in a room with agents of two instances a plain @agent reaches the
# one agent of that name, and a name of both is refused; a room the member owns with the hub's login is shown on the hub's
# page and takes the login's post; the server refuses a member's record with
# another key for the hub or at an equal rev with other content; with
# remote.push, to the fake push service tools/test/pushrecv: hub serve refuses
# one test-host key without the other, a device subscribes and another address
# is refused, an agent's post pushes the room id and no text, a read or a
# refused post pushes nothing, a room the member owns pushes once until the
# login opens it, a device answered 410 goes, and a push service that is down
# holds up no post; the hub adds two TCP listeners (page and chat), on loopback, and no admin
# directory; the hub's peak resident memory under 200 messages with 3 event
# streams open (VmHWM, printed; over 64 MiB fails); the chat child killed
# with the member connected is started again on the same listener and key,
# and a post after it shows once; a second hub serve on the directory exits
# and leaves the first serving; lever start and lever stop refuse in one line
# and touch no backend; a hub config with a manager: key, chat off (a held
# identity lock) and a ca.key in the state directory each make hub serve
# exit non-zero; the child dies with its parent (SIGTERM and SIGKILL); an
# instance removed from chat.serve.instances has no connection after the
# restart; a restart keeps the rooms; deleting the room leaves the member a
# tombstone and no messages.
#
# Needs: Linux (/proc), Go, python3, curl, ss, flock. Takes a few minutes.
# Env: LEVER, SHAREDPOST and PUSHRECV (binaries to use; default: built into the work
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
CP=$(pick); RP=$(pick); PP=$(pick)
# The test push host in the hub's environment (LEVER_PUSH_TEST_HOSTS); "" is
# unset.
PUSH_AT=""

say "binaries"
mkdir -p "$WORK/bin"
if [ -z "${LEVER:-}" ] || [ -z "${SHAREDPOST:-}" ] || [ -z "${PUSHRECV:-}" ]; then
	(cd "$REPO_ROOT" && CGO_ENABLED=0 GOMEMLIMIT=2GiB go build -p 2 -o "$WORK/bin/" ./cmd/lever ./tools/test/sharedpost ./tools/test/pushrecv) || { bad "building lever, sharedpost and pushrecv"; exit 1; }
	LEVER="$WORK/bin/lever"
	SHAREDPOST="$WORK/bin/sharedpost"
	PUSHRECV="$WORK/bin/pushrecv"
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

say "the stand-in member's identity and card"
MEM="$WORK/member"
mkdir -p "$MEM" "$WORK/pins" && chmod 700 "$MEM"
out=$("$SHAREDPOST" -state "$MEM" -init -card-out "$WORK/pins/member.card.json" 2>&1); show "$out"
ID_M=$(printf '%s\n' "$out" | sed -n 's/^id //p')
FP_M=$(printf '%s\n' "$out" | sed -n 's/^fingerprint //p')
checkx "the member has an id, a fingerprint and a card" '[ -n "$ID_M" ] && [ -n "$FP_M" ] && [ -s "$WORK/pins/member.card.json" ]'
# A second stand-in: the other instance of a room of two, and the one the hub
# still serves when the member is removed (it must serve at least one).
OTH="$WORK/other"
mkdir -p "$OTH" && chmod 700 "$OTH"
out=$("$SHAREDPOST" -state "$OTH" -init -card-out "$WORK/pins/other.card.json" 2>&1); show "$out"
ID_O=$(printf '%s\n' "$out" | sed -n 's/^id //p')
FP_O=$(printf '%s\n' "$out" | sed -n 's/^fingerprint //p')
checkx "a second stand-in has an id, a fingerprint and a card" '[ -n "$ID_O" ] && [ -n "$FP_O" ] && [ -s "$WORK/pins/other.card.json" ]'
# sp <args...>: the member on the hub's chat server, pinned to its server card.
sp() { "$SHAREDPOST" -state "$MEM" -url "https://127.0.0.1:$CP" -server-card "$WORK/pins/relay.card.json" "$@" 2>&1; }

say "the hub's directory: lever.yaml read-only to the hub, no backend, no tree"
HUB="$WORK/hub"
HST="$HUB/.lever-state"
SERVE_HOST=hub.example.com
mkdir -p "$HUB"
# hubconf <dir> [extra top-level yaml] [served]: a hub's lever.yaml that runs
# the chat server for both stand-ins (served=none: for the second one only).
hubconf() {
	local served="    - { instance: \"$ID_M\", fingerprint: \"$FP_M\", card: $WORK/pins/member.card.json, name: lab, wake: { command: [$WORK/bin/wake, lab], min_interval: 1m } }"
	local other="    - { instance: \"$ID_O\", fingerprint: \"$FP_O\", card: $WORK/pins/other.card.json, name: other }"
	served="$served
$other"
	[ "${3:-}" = none ] && served=$other
	cat > "$1/lever.yaml" <<EOF
name: hube2e
hub: {}
chat:
  serve:
    listen: 127.0.0.1:$CP
    instances:
$served
remote:
  enabled: true
  base_url: https://$SERVE_HOST
  port: $RP
  files:
    enabled: true
  allowed_users:
    - alice@example.com
    - { login: bob@example.com, handle: bob }
${2:-}
EOF
	chmod 644 "$1/lever.yaml"
}
hubconf "$HUB"
# The member's wake command: it notes each run and its arguments.
mkdir -p "$WORK/bin"
printf '#!/bin/sh\necho "$@" >> "%s"\n' "$WORK/woken" > "$WORK/bin/wake"
chmod 755 "$WORK/bin/wake"
: > "$WORK/woken"

# hub_start: lever hub serve in the background (HUBPID); hub_stop: SIGTERM,
# and its exit code in HUBRC.
hub_env() { [ -z "$PUSH_AT" ] || export LEVER_PUSH_TEST_HOSTS="$PUSH_AT"; }
hub_start() {
	(cd / && hub_env && exec "$LEVER" hub serve "$HUB/lever.yaml") >> "$WORK/hub.log" 2>&1 &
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
hub_once() { OUT=$(cd / && hub_env && timeout "${1:-30}" "$LEVER" hub serve "$HUB/lever.yaml" 2>&1); RC=$?; }
# child_pid: the hub's chat server, the child it supervises
# (lever broker chat --instance <id>); "" when there is none.
child_pid() { [ -n "$HUBPID" ] && pgrep -P "$HUBPID" -f 'broker chat --instance' | head -1; }

say "the hub starts: its identity, its chat.instances entry and its chat server card"
# The TCP listeners on this host before the hub starts: the hub sets itself
# not dumpable, so ss cannot name its process; what it adds is compared.
listeners() { ss -Hltn 2>/dev/null | awk '{print $4}' | sort -u; }
# pushrecv_start: the fake push service, on one address for the whole run, so
# it is not counted as the hub's. "gone" is a device it answers 410.
pushrecv_start() {
	mkdir -p "$WORK/push"
	"$PUSHRECV" -listen "127.0.0.1:$PP" -ids alice,bob,gone -gone gone -out "$WORK/push" >> "$WORK/pushrecv.log" 2>&1 &
	RECVPID=$!
	PIDS+=("$RECVPID")
}
pushrecv_start
checkx "the fake push service listens" 'waitfor 10 port_busy "$PP"'
listeners > "$WORK/listen.before"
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
show "$hubshow"
checkx "lever identity show --hub prints the chat.instances entry with a join block" \
	'[[ "$hubshow" == *"instances:"* && "$hubshow" == *"instance: $ID_H"* && "$hubshow" == *"$FP_H"* && "$hubshow" == *"join:"* && "$hubshow" == *"agents:"* ]]'
server_card() { (cd "$HUB" && "$LEVER" identity card --server > "$WORK/pins/relay.card.json" 2>/dev/null) && [ -s "$WORK/pins/relay.card.json" ]; }
checkx "the hub's chat server card is written (identity card --server)" 'waitfor 30 server_card'
FPR_S=$(cd "$HUB" && "$LEVER" identity show --server 2>&1 | sed -n 's/^fingerprint: //p')
echo "      | chat server fingerprint $FPR_S"
checkx "the chat server has a fingerprint of its own, not the hub's" '[ -n "$FPR_S" ] && [ "$FPR_S" != "$FP_H" ]'
checkx "the server key is 0600 in identity/server/" '[ -n "$(find "$HST/identity/server" -maxdepth 1 -type f -perm 600 2>/dev/null | head -1)" ]'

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
for p in /lever/api/agents/x/info /lever/api/agents/x/live /lever/api/templates /lever/terminal/x /lever/go/x/chat; do
	checkx "no agent route: GET $p is 404" '[ "$(code alice@example.com GET "$p")" = 404 ]'
done
checkx "no agent route: POST wake is 404" '[ "$(code alice@example.com POST /lever/api/agents/x/wake -H "Content-Type: application/json" -d "{}")" = 404 ]'

say "lever doctor on the hub, with no limactl or podman"
# doctor_row <grep pattern>: a row of lever doctor, whatever its exit code.
doctor_row() { local out; out=$(cd "$HUB" && "$LEVER" doctor 2>&1); grep -q "$1" <<< "$out"; }
chat_up() { doctor_row "^✓ chat —"; }
checkx "the hub's chat is up (doctor's chat row passes)" 'waitfor 60 chat_up'
(cd "$HUB" && "$LEVER" doctor > "$WORK/doctor.txt" 2>&1); drc=$?
sed 's/^/      | /' "$WORK/doctor.txt" | cut -c1-220
checkx "lever doctor passes ($drc)" '[ "$drc" = 0 ]'
checkx "it has the hub's rows, the chat server child up, and no jail row" \
	'grep -q "^✓ hub —" "$WORK/doctor.txt" && grep -q "^✓ chat server child — up" "$WORK/doctor.txt" && ! grep -qiE "^. (vm|jail|image|podman|lima|manager)" "$WORK/doctor.txt"'
checkx "the chat server row says the hub runs it on a loopback address (a warning)" 'grep -q "^! chat server — central, run by this hub" "$WORK/doctor.txt"'
checkx "no room admin or room book row (both removed)" '! grep -qE "^. room (admin|book) —" "$WORK/doctor.txt"'
checkx "nothing called limactl or podman" '[ ! -e "$TOUCHED" ]'

say "a room made on the page, with the member's agent"
# roombody <name> <other login>: a room with the member's planner and both
# people of the hub.
roombody() { python3 -c 'import json, sys; print(json.dumps({"name": sys.argv[1], "people": [sys.argv[2]], "shared": [{"instance": sys.argv[3], "agents": ["planner"]}]}))' "$1" "$2" "$ID_M"; }
out=$(J alice@example.com POST /lever/api/rooms "$(roombody e2e-room bob@example.com)"); show "$out"
checkx "no room is made with an agent of an instance that sent no list (unchecked)" '[[ "$out" == *409 && "$out" == *unchecked* ]]'
out=$(sp -offer "helper=idle" -to-instance "$ID_H"); show "$out"
# listed <instance> <agent> <state>: the hub's form lists that agent, as connected.
listed() { H alice@example.com GET /lever/api/rooms/instances | python3 -c 'import json, sys
for x in json.load(sys.stdin)["instances"]:
    if x["id"] == sys.argv[1] and x.get("fresh") and any(a["name"] == sys.argv[2] and a["state"] == sys.argv[3] for a in x.get("offered", [])):
        sys.exit(0)
sys.exit(1)' "$1" "$2" "$3"; }
checkx "the page lists the agent the member offers" 'waitfor 40 listed "$ID_M" helper idle'
out=$(J alice@example.com POST /lever/api/rooms "$(roombody e2e-room bob@example.com)"); show "$out"
checkx "a name the member does not offer is refused (not-offered)" '[[ "$out" == *not-offered* ]]'
out=$(sp -offer "planner=idle" -to-instance "$ID_H"); show "$out"
checkx "the page lists its new offer" 'waitfor 40 listed "$ID_M" planner idle'
out=$(J alice@example.com POST /lever/api/rooms "$(roombody e2e-room bob@example.com)")
c=${out##*$'\n'}; out=${out%$'\n'*}; show "$c $out"
RID=$(printf '%s' "$out" | jf 'd.get("id", "")')
checkx "201, a room id the hub owns" '[ "$c" = 201 ] && [[ "$RID" =~ ^[0-9a-f-]{36}\.r[0-9a-f]{32}$ ]] && [ "${RID%%.*}" = "$ID_H" ]'
REC="$HST/chat-records/own/$RID.json"
echo "      | the hub's record: mode $(stat -c %a "$REC" 2>/dev/null), $(stat -c %s "$REC" 2>/dev/null) bytes"
checkx "the hub's own record of it is on disk, 0600" '[ -s "$REC" ] && [ "$(stat -c %a "$REC")" = 600 ]'
# srvrec <python expression over r>: the record of room RID the server
# serves the member (r is {} when it serves none).
srvrec() { sp -record -room "$RID" | head -1 | python3 -c 'import json, sys
try:
    r = json.load(sys.stdin)
except ValueError:
    r = {}
sys.exit(0 if eval(sys.argv[1], {}, {"r": r}) else 1)' "$1"; }
srv_made() {
	srvrec "(not r.get('deleted') and
[[a['name'] for a in m.get('agents', [])] for m in r.get('members', []) if m['instance'] == '$ID_M'] == [['planner']] and
[sorted(p['login'] for p in m.get('people', [])) for m in r.get('members', []) if m['instance'] == '$ID_H'] == [['alice@example.com', 'bob@example.com']])"
}
checkx "the server serves the member the record: the hub with alice and bob, the member with planner" 'srv_made'
rooms=$(H bob@example.com GET /lever/api/rooms)
checkx "another login of the hub sees it (every login is an operator)" '[[ "$rooms" == *"$RID"* ]]'

say "a person posts through the page; the page and the member read it"
# post <login> <room> <text> <key>: a person's post through the page; a
# whole-room post waits (503) while the room is not ready. Answers the last
# status.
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
# countmsg <room> <text>: how many rows of the page's history hold text.
countmsg() {
	hist "$1" | python3 -c 'import json, sys
try:
    ms = json.load(sys.stdin)["messages"]
except (ValueError, KeyError):
    ms = []
print(sum(1 for m in ms if sys.argv[1] in m.get("text", "")))' "$2"
}
checkx "the page's history shows it as alice's" 'hasmsg "$RID" "\"$P1\" in m.get(\"text\", \"\") and m.get(\"fromKind\") == \"user\""'
memread() { sp -read -room "${2:-$RID}" -verify-card "$WORK/pins/hub.card.json" | python3 -c 'import json, sys
ok = False
for line in sys.stdin:
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if sys.argv[1] in m.get("text", "") and m.get("verified") is True and m.get("from", "").startswith("user:"):
        ok = True
sys.exit(0 if ok else 1)' "$1"; }
checkx "the member reads it from the server, signed by the hub's key" 'memread "$P1"'

say "a message waits for the member while it is away: its wake command runs"
woken() { grep -cx lab "$WORK/woken" 2>/dev/null || true; }
# The member read its message; past the minute after which it counts as gone.
sleep 80
checkx "no run for a message the member has read" '[ "$(woken)" = 0 ]'
c=$(post alice@example.com "$RID" "hub-e2e-wake-$$ are you there" k-wake1); show "$c"
wake_ran() { [ "$(woken)" = 1 ]; }
checkx "the command runs once, with the argument from lever.yaml" 'waitfor 40 wake_ran && [ "$(cat "$WORK/woken")" = lab ]'
c=$(post alice@example.com "$RID" "hub-e2e-wake-$$ and now" k-wake2); show "$c"
sleep 22
checkx "a second message inside min_interval runs nothing" '[ "$(woken)" = 1 ]'
checkx "lever doctor shows the last run" 'doctor_row "^✓ wake commands — lab: last run .* UTC, exit 0"'

say "the member's agent posts; the hub's page shows it, verified"
M1="hub-e2e-member-$$"
out=$(sp -room "$RID" -from-agent planner -text "$M1 an answer from the member"); show "$out"
checkx "the server takes the member's post" '[[ "$out" == posted* ]]'
chk_page_member() { hasmsg "$RID" "\"$M1\" in m.get(\"text\", \"\") and m.get(\"fromKind\") == \"remote\" and m.get(\"from\") == \"planner\" and not m.get(\"unverified\")"; }
checkx "the hub's page shows it, from the member's agent, verified (the hub pins the member)" 'waitfor 30 chk_page_member'
M2="hub-e2e-unlisted-$$"
out=$(sp -room "$RID" -from-agent rogue -text "$M2"); show "$out"
checkx "an agent of the member the record does not list is refused by the server" '[[ "$out" == *"no open span in the room"* ]]'
M3="hub-e2e-forged-$$"
out=$(sp -room "$RID" -from-agent planner -signer stranger -text "$M3"); show "$out"
checkx "a post signed with another key is refused by the server" '[[ "$out" == *"does not verify"* ]]'
checkx "neither shows on the page" '! hasmsg "$RID" "\"$M2\" in m.get(\"text\", \"\") or \"$M3\" in m.get(\"text\", \"\")"'

say "files, from the page to the member and back"
mkdir -p "$WORK/files"
printf '\211PNG\r\n\032\nhub-e2e' > "$WORK/files/shot.png"
printf 'a,b\n1,2\n' > "$WORK/files/data.csv"
printf '<!doctype html><title>t</title><p>hub-e2e page' > "$WORK/files/page.html"
printf '<svg xmlns="http://www.w3.org/2000/svg"/>' > "$WORK/files/x.svg"
# fup <file>: alice uploads it for a message in RID; the answer and the status.
fup() { H alice@example.com POST "/lever/api/rooms/$RID/files" -H "Sec-Fetch-Site: same-origin" -H "X-Lever-Upload: 1" -F "file=@$1" -w '\n%{http_code}'; }
out=$(fup "$WORK/files/x.svg"); c=${out##*$'\n'}; show "$out"
checkx "an upload of a type that is never taken is refused" '[ "$c" = 415 ] && [[ "$out" == *extension* ]]'
out=$(fup "$WORK/files/shot.png"); c=${out##*$'\n'}; show "$out"
UP=$(printf '%s\n' "$out" | head -1 | jf 'd.get("id", "")')
checkx "an image is taken (201)" '[ "$c" = 201 ] && [ -n "$UP" ]'
F1="hub-e2e-files-$$"
out=$(J alice@example.com POST "/lever/api/rooms/$RID/messages" "{\"text\": \"$F1\", \"key\": \"k-f1\", \"files\": [\"$UP\"]}"); c=${out##*$'\n'}; show "$out"
checkx "the message that carries it is accepted" '[ "$c" = 201 ]'
out=$(J bob@example.com POST "/lever/api/rooms/$RID/messages" "{\"text\": \"x\", \"key\": \"k-f2\", \"files\": [\"$UP\"]}"); show "$out"
checkx "another login cannot send that upload" '[[ "$out" == *no-file* ]]'
# fileid <text>: the id of the room's message with text, as the member reads it.
fileid() { sp -read -room "$RID" | python3 -c 'import json, sys
for line in sys.stdin:
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if sys.argv[1] in m.get("text", ""):
        print(m["id"])
        break' "$1"; }
sp -get-file "$(fileid "$F1")" -room "$RID" > "$WORK/files/got.png"
checkx "the member reads the message, signed by the hub's key, and gets the same bytes" 'memread "$F1" && cmp "$WORK/files/shot.png" "$WORK/files/got.png"'
F2="hub-e2e-answer-$$"; F3="hub-e2e-closed-$$"
out=$(sp -room "$RID" -from-agent planner -text "$F2" -files "$WORK/files/data.csv,$WORK/files/page.html"); show "$out"
out=$(sp -room "$RID" -from-agent planner -text "$F3" -files "$WORK/files/page.html" -no-preview); show "$out"
chk_files() { hasmsg "$RID" "\"$F2\" in m.get(\"text\", \"\") and [(f[\"name\"], f[\"kind\"], f[\"preview\"]) for f in m.get(\"files\", [])] == [(\"data.csv\", \"csv\", True), (\"page.html\", \"page\", True)]"; }
checkx "the page lists the member's CSV and page, with previews" 'waitfor 30 chk_files'
chk_closed() { hasmsg "$RID" "\"$F3\" in m.get(\"text\", \"\") and m.get(\"previewsOff\") and [f[\"preview\"] for f in m.get(\"files\", [])] == [False]"; }
checkx "and the closed member's page without one" 'waitfor 30 chk_closed'
A2=$(fileid "$F2"); A3=$(fileid "$F3")
fget() { H alice@example.com GET "$1" -H "Sec-Fetch-Site: same-origin" "${@:2}"; }
fcode() { fget "$@" -o /dev/null -w '%{http_code}'; }
frame=(-H "Sec-Fetch-Mode: navigate" -H "Sec-Fetch-Dest: iframe")
fget "/lever/api/rooms/$RID/messages/$A2/files/0" > "$WORK/files/got.csv"
checkx "alice downloads the CSV, byte for byte" 'cmp "$WORK/files/data.csv" "$WORK/files/got.csv"'
checkx "and views it" '[ "$(fcode "/lever/api/rooms/$RID/messages/$A2/files/0/view")" = 200 ]'
fget "/lever/view/$RID/$A2/1" "${frame[@]}" -D "$WORK/files/head" > "$WORK/files/got.html"
checkx "the page's document loads in the frame, sandboxed" 'cmp "$WORK/files/page.html" "$WORK/files/got.html" && grep -qi "^content-security-policy: .*sandbox" "$WORK/files/head"'
checkx "and in no tab of its own (403)" '[ "$(fcode "/lever/view/$RID/$A2/1" -H "Sec-Fetch-Mode: navigate" -H "Sec-Fetch-Dest: document")" = 403 ]'
checkx "the closed member's file downloads, and has no view and no frame" \
	'[ "$(fcode "/lever/api/rooms/$RID/messages/$A3/files/0")" = 200 ] && [ "$(fcode "/lever/api/rooms/$RID/messages/$A3/files/0/view")" = 403 ] && [ "$(fcode "/lever/view/$RID/$A3/0" "${frame[@]}")" = 403 ]'

say "a room the member owns, with the hub's login: shown on the hub's page"
out=$(sp -put-room -agents planner -with-card "$WORK/pins/hub.card.json" -with-people alice@example.com); show "$out"
MRID=$(printf '%s\n' "$out" | sed -n 's/^put \([^ ]*\) rev 1$/\1/p')
checkx "the server takes the member's record (rev 1) of a room it owns" '[ -n "$MRID" ] && [ "${MRID%%.*}" = "$ID_M" ]'
chk_shown() { [[ "$(H alice@example.com GET /lever/api/rooms)" == *"$MRID"* ]]; }
checkx "within a join pass the hub's page lists it to alice" 'waitfor 90 chk_shown'
checkx "and not to bob, whom it does not list" '[[ "$(H bob@example.com GET /lever/api/rooms)" != *"$MRID"* ]]'
M4="hub-e2e-member-room-$$"
out=$(sp -room "$MRID" -from-agent planner -text "$M4 in the member's room"); show "$out"
chk_member_room() { hasmsg "$MRID" "\"$M4\" in m.get(\"text\", \"\") and m.get(\"fromKind\") == \"remote\" and not m.get(\"unverified\")"; }
checkx "the member's post there shows on alice's page, verified" 'waitfor 30 chk_member_room'
P2="hub-e2e-person-in-member-room-$$"
c=$(post alice@example.com "$MRID" "$P2 alice answers" k-p2); show "$c"
checkx "alice posts in the member's room ($c)" '[ "$c" = 200 ] || [ "$c" = 201 ]'
checkx "and the member reads it, signed by the hub's key" 'memread "$P2" "$MRID"'
out=$(sp -put-room -room "$MRID" -rev 1 -name renamed); show "$out"
checkx "the server refuses the member's record at an equal rev with other content (409)" '[[ "$out" == *"409"* ]]'
out=$(sp -put-room -agents planner -with-card "$WORK/pins/hub.card.json" -with-key-card "$WORK/pins/member.card.json" -with-people alice@example.com); show "$out"
checkx "and a record that lists the hub under another key (403)" '[[ "$out" == *"403"* ]]'

say "a room with agents of two instances: a plain @agent reaches the one of that name"
out=$("$SHAREDPOST" -state "$OTH" -url "https://127.0.0.1:$CP" -server-card "$WORK/pins/relay.card.json" -offer "planner=idle,scout=asleep" -to-instance "$ID_H" 2>&1); show "$out"
checkx "the other learns no offer made to the hub" '[[ "$out" == *instances* && "$out" != *planner* ]]'
checkx "the page lists the other's agents" 'waitfor 40 listed "$ID_O" scout asleep'
out=$(J alice@example.com POST /lever/api/rooms "$(python3 -c 'import json, sys; print(json.dumps({"name": "e2e-mention", "shared": [{"instance": sys.argv[1], "agents": ["planner"]}, {"instance": sys.argv[2], "agents": ["planner", "scout"]}]}))' "$ID_M" "$ID_O")")
NRID=$(printf '%s\n' "$out" | head -1 | jf 'd.get("id", "")')
checkx "a room with the member's planner and the other's planner and scout" '[ -n "$NRID" ]'
# rowto <text>: the addressees of the row with text, as the member reads it.
rowto() { sp -read -room "$NRID" | python3 -c 'import json, sys
for line in sys.stdin:
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if sys.argv[1] in m.get("text", ""):
        print(" ".join(sorted(m.get("to") or [])))
        break' "$1"; }
N1="hub-e2e-plain-$$"
c=$(post alice@example.com "$NRID" "@scout $N1" k-n1); to=$(rowto "$N1"); show "$c $to"
checkx "@scout is accepted and addressed to the other's scout alone" '[ "$c" = 201 ] && [ "$to" = "agent:$ID_O/scout" ]'
checkx "the page names it as addressed" 'hasmsg "$NRID" "\"$N1\" in m.get(\"text\", \"\") and m.get(\"to\") == [\"scout@other\"]"'
out=$(J alice@example.com POST "/lever/api/rooms/$NRID/messages" '{"text": "@planner which one", "key": "k-n2"}'); c=${out##*$'\n'}; show "$out"
checkx "@planner, an agent of both, is refused with the two forms that work" '[ "$c" = 400 ] && [[ "$out" == *"unknown_mention"* && "$out" == *"planner@lab"* && "$out" == *"planner@other"* ]]'
N3="hub-e2e-full-$$"
c=$(post alice@example.com "$NRID" "@planner@lab $N3" k-n3); to=$(rowto "$N3"); show "$c $to"
checkx "@planner@lab is addressed to the member's planner alone" '[ "$c" = 201 ] && [ "$to" = "agent:$ID_M/planner" ]'
N4="hub-e2e-reply-$$"
out=$(sp -room "$NRID" -from-agent planner -to-instance "$ID_H" -to-user alice@example.com -text "@alice $N4"); to=$(rowto "$N4"); show "$out $to"
checkx "the member's agent answers alice: addressed to her and to no agent" '[[ "$out" == posted* ]] && [ "$to" = "user:$ID_H/alice@example.com" ]'
chk_reply() { hasmsg "$NRID" "\"$N4\" in m.get(\"text\", \"\") and m.get(\"to\") == [\"alice\"] and not m.get(\"states\")"; }
checkx "her page shows it as said to her, with no delivery to an agent" 'waitfor 30 chk_reply'
N5="hub-e2e-reply-agent-$$"
out=$(sp -room "$NRID" -from-agent planner -to-instance "$ID_O" -to-agent scout -text "@scout $N5"); to=$(rowto "$N5"); show "$out $to"
checkx "and an answer to the other's scout is addressed to it alone" '[[ "$out" == posted* ]] && [ "$to" = "agent:$ID_O/scout" ]'

say "a member whose instance no longer has the agent reads as not joined"
out=$(sp -offer "helper=idle" -to-instance "$ID_H"); show "$out"
# njoin <word>: alice's list says that of the member's planner.
njoin() { H alice@example.com GET /lever/api/rooms | python3 -c 'import json, sys
for r in json.load(sys.stdin)["rooms"]:
    for m in r["members"]:
        if r["id"] == sys.argv[1] and m.get("instance") == sys.argv[2] and m.get("name") == "planner":
            sys.exit(0 if m.get("notJoined", "") == sys.argv[3] else 1)
sys.exit(1)' "$NRID" "$ID_M" "${1:-}"; }
checkx "it says so" 'waitfor 40 njoin no-agent'
out=$(sp -offer "planner=idle" -to-instance "$ID_H" -room "$NRID"); show "$out"
checkx "and no more once the agent takes part" 'waitfor 40 njoin'

say "the page shows the state another instance reports for its agent"
# statenow <state>: alice's list has the member's planner in that state.
statenow() { H alice@example.com GET /lever/api/rooms | python3 -c 'import json, sys
for r in json.load(sys.stdin)["rooms"]:
    for m in r["members"]:
        if r["id"] == sys.argv[1] and m.get("instance") == sys.argv[2] and m.get("name") == "planner":
            sys.exit(0 if m.get("state", "") == sys.argv[3] and (sys.argv[3] != "unreachable" or m.get("seen")) else 1)
sys.exit(1)' "$NRID" "$ID_M" "$1"; }
for st in idle working idle; do
	out=$(sp -room "$NRID" -states "planner=$st,secret=working"); show "$out"
	checkx "the member reports $st, and the page shows it" 'waitfor 15 statenow "$st"'
done
out=$(sp -room "$NRID" -states "planner=reading"); show "$out"
checkx "the server refuses any other word" '[[ "$out" == *"bad-request"* || "$out" == *"400"* ]]'
checkx "the member goes silent: unreachable within two minutes, with when it was last seen" 'waitfor 120 statenow unreachable'
out=$(sp -room "$NRID" -states planner=idle); show "$out"
checkx "it is back" 'waitfor 15 statenow idle'

say "notifications: one test-host key without the other stops hub serve"
# pushconf [test hosts]: the hub's lever.yaml with remote.push on.
pushconf() { hubconf "$HUB" "  push:
    enabled: true
    subject: mailto:op@example.com
${1:+    test_hosts: [\"$1\"]}"; }
checkx "with push off the worker and the key are 404" '[ "$(code alice@example.com GET /lever/sw.js)" = 404 ] && [ "$(code alice@example.com GET /lever/api/push/key)" = 404 ]'
hub_stop
pushconf "127.0.0.1:$PP"
hub_once 20
show "$OUT"
checkx "test_hosts in lever.yaml alone: non-zero" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *"TEST ONLY"* ]]'
pushconf
PUSH_AT="127.0.0.1:$PP"
hub_once 20
checkx "the environment variable alone: non-zero" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *"TEST ONLY"* ]]'
pushconf "127.0.0.1:$PP"
hub_start
checkx "with both the hub serves" 'waitfor 30 page_up && waitfor 60 chat_up'
checkx "and lever doctor fails its push row, TEST ONLY" 'doctor_row "^✗ push —.*TEST ONLY"'
checkx "the worker and the key are served" '[ "$(code alice@example.com GET /lever/sw.js)" = 200 ] && [ "$(H alice@example.com GET /lever/api/push/key | jf "len(d[\"key\"])")" = 87 ]'
checkx "push/ is 0700, its key 0600 ($(stat -c %s "$HST/push/vapid.key" 2>/dev/null) bytes)" '[ "$(stat -c %a "$HST/push")" = 700 ] && [ "$(stat -c %a "$HST/push/vapid.key")" = 600 ]'
CPID=$(child_pid)
checkx "the chat child has no push test variable it could read" '[ -n "$CPID" ] && ! tr "\0" "\n" 2>/dev/null < "/proc/$CPID/environ" | grep -q LEVER_PUSH'

say "a device subscribes; another address does not"
# subscribe <login> <id> [curl args]: the subscription pushrecv made for id.
subscribe() { local l=$1 id=$2; shift 2; code "$l" POST /lever/api/push/subscriptions -H "Content-Type: application/json" --data-binary "@$WORK/push/sub-$id.json" "$@"; }
# subat <endpoint>: alice's subscription with another endpoint.
subat() {
	python3 -c 'import json, sys; d = json.load(open(sys.argv[1])); d["endpoint"] = sys.argv[2]; json.dump(d, open(sys.argv[3], "w"))' \
		"$WORK/push/sub-alice.json" "$1" "$WORK/push/sub-other.json"
	subscribe alice@example.com other
}
checkx "from another origin: 403" '[ "$(curl -s -o /dev/null -w "%{http_code}" -X POST -H "Host: $SERVE_HOST" -H "Origin: https://evil.example.com" -H "Tailscale-User-Login: alice@example.com" -H "Content-Type: application/json" --data-binary "@$WORK/push/sub-alice.json" "http://127.0.0.1:$RP/lever/api/push/subscriptions")" = 403 ]'
checkx "another loopback port: 400" '[ "$(subat "http://127.0.0.1:$RP/push/alice")" = 400 ]'
checkx "a host that is no push service: 400" '[ "$(subat "https://example.com/")" = 400 ]'
checkx "alice's device: 201" '[ "$(subscribe alice@example.com alice)" = 201 ]'
checkx "bob's, one the push service no longer knows: 201" '[ "$(subscribe bob@example.com gone)" = 201 ]'
checkx "the subscriptions are 0600 ($(stat -c %s "$HST/push/subscriptions.json" 2>/dev/null) bytes)" '[ "$(stat -c %a "$HST/push/subscriptions.json")" = 600 ]'
# pstore <expression over s, the login's entry> <login>
pstore() { python3 -c 'import json, sys
s = json.load(open(sys.argv[1]))["logins"].get(sys.argv[3], {})
sys.exit(0 if eval(sys.argv[2], {}, {"s": s}) else 1)' "$HST/push/subscriptions.json" "$1" "$2"; }
baseline() { pstore "'$RID' in s.get('seen', {}) and '$MRID' in s.get('seen', {})" alice@example.com && pstore "'$RID' in s.get('seen', {})" bob@example.com; }
checkx "the first pass marks the rooms as seen" 'waitfor 90 baseline'
# pushes <id> [room]: how many pushes id's device got, for room.
pushes() { python3 -c 'import json, os, sys
n = 0
if os.path.exists(sys.argv[1]):
    for line in open(sys.argv[1]):
        d = json.loads(line)
        n += d["id"] == sys.argv[2] and d["vapid"] == "ok" and (sys.argv[3] == "" or d["payload"] in (json.dumps({"v": 1, "room": sys.argv[3], **x}, separators=(",", ":")) for x in ({}, {"new": True})))
print(n)' "$WORK/push/received.jsonl" "$1" "${2:-}"; }
checkx "and pushes nothing for what was there" '[ "$(pushes alice)" = 0 ]'

# push_state: what a failed check needs: the payloads received, the audit's
# push lines and the rooms' marks (ids and times, no key and no endpoint).
push_state() {
	local lines_py='import json, os, sys
for line in open(sys.argv[1]) if os.path.exists(sys.argv[1]) else []:
    d = json.loads(line)
    if d.get("method") == "PUSH" or "payload" in d:
        print({k: d[k] for k in d if k in ("time", "at", "ts_login", "id", "path", "decision", "status", "reason", "payload")})'
	{ python3 -c "$lines_py" "$HST/remote-audit.jsonl"; python3 -c "$lines_py" "$WORK/push/received.jsonl"
	python3 -c 'import json, sys
for l, e in json.load(open(sys.argv[1]))["logins"].items():
    print(l, len(e.get("subs") or []), {k: e.get(k) for k in ("seen", "opened", "knocked", "knocks")})' "$HST/push/subscriptions.json"; } 2>&1 | tail -n 40 | sed 's/^/      | /'
}
say "an agent's post pushes the room id, and nothing else"
agent_post() { [[ "$(sp -room "$1" -from-agent planner -text "$2")" == posted* ]]; }
# read_room <room>: alice reads all of it, as the page does.
read_room() {
	local id
	id=$(hist "$1" | jf 'd["messages"][-1]["id"]')
	[ "$(code alice@example.com POST "/lever/api/rooms/$1/read" -H "Content-Type: application/json" -d "{\"id\": \"$id\"}")" = 204 ]
}
N1="hub-e2e-push-$$"
checkx "the member's agent posts in the hub's room and in its own" 'agent_post "$RID" "$N1 one" && agent_post "$MRID" "$N1 two"'
one_each() { [ "$(pushes alice "$RID")" = 1 ] && [ "$(pushes alice "$MRID")" = 1 ]; }
checkx "alice's device gets one push for each, the room id only (the member's room is not opened)" 'waitfor 30 one_each'
[ "$fail" = 0 ] || push_state
dev_gone() { [ "$(pushes gone)" = 1 ] && pstore "not s.get('subs')" bob@example.com; }
checkx "the device answered 410 is removed" 'waitfor 30 dev_gone'
checkx "both agents post again, and alice reads the hub's room" 'agent_post "$RID" "$N1 three" && agent_post "$MRID" "$N1 four" && read_room "$RID"'
out=$(sp -room "$RID" -from-agent planner -signer stranger -text "$N1 forged"); show "$out"
checkx "the server refuses a forged post" '[[ "$out" == *"does not verify"* ]]'
sleep 70 # past the one push a minute of a room
checkx "a read message, a refused post and a second post in the unopened room push nothing" '[ "$(pushes alice)" = 2 ]'
[ "$fail" = 0 ] || push_state
checkx "the push of the unopened room says so, the other does not" 'grep -F "$MRID" "$WORK/push/received.jsonl" | grep -q "new.*true" && ! grep -F "$RID" "$WORK/push/received.jsonl" | grep -q "new.*true"'
checkx "alice opens the member's room" 'read_room "$MRID"'
opened() { pstore "'$MRID' in s.get('opened', [])" alice@example.com; }
checkx "which is recorded" 'waitfor 10 opened'
checkx "and the next post there pushes" 'agent_post "$MRID" "$N1 five" && waitfor 30 "[ \"\$(pushes alice \"$MRID\")\" = 2 ]"'
checkx "no message text, login or name reached the push service" '! grep -qE "$N1|example.com|planner|DECRYPT" "$WORK/push/received.jsonl"'

say "a push service that is down holds up nothing"
kill "$RECVPID" 2>/dev/null; wait "$RECVPID" 2>/dev/null
checkx "the member's agent posts" 'agent_post "$RID" "$N1 six"'
push_failed() { grep -q "\"push-failed\"" "$HST/remote-audit.jsonl"; }
c=$(code bob@example.com POST "/lever/api/rooms/$RID/messages" -m 2 -H "Content-Type: application/json" -d "{\"text\": \"$N1 seven\", \"key\": \"k-push-7\"}")
checkx "a page post is answered within 2 s ($c)" '[ "$c" = 200 ] || [ "$c" = 201 ]'
checkx "the failed push is in the audit" 'waitfor 30 push_failed'
checkx "with no endpoint path" '! grep -q "$PP/push/" "$HST/remote-audit.jsonl"'
pushrecv_start
checkx "the push service is back, and each login has a device for the load below" \
	'waitfor 10 port_busy "$PP" && [ "$(subscribe alice@example.com alice)" = 201 ] && [ "$(subscribe bob@example.com bob)" = 201 ]'

say "two TCP listeners on loopback, no admin directory, no agent state"
lst=$(listeners | comm -13 "$WORK/listen.before" -)
show "$lst"
checkx "the hub added exactly two TCP listeners: the page, 127.0.0.1:$RP, and chat, 127.0.0.1:$CP" \
	'[ "$(printf "%s\n" "$lst" | grep -c .)" = 2 ] && printf "%s\n" "$lst" | grep -qx "127.0.0.1:$RP" && printf "%s\n" "$lst" | grep -qx "127.0.0.1:$CP"'
CPID=$(child_pid)
echo "      | chat child: process ${CPID:-none}: $(tr '\0' ' ' < "/proc/$CPID/cmdline" 2>/dev/null | cut -c1-200)"
checkx "the chat server is a child of the hub, lever broker chat --instance <hub id>" '[ -n "$CPID" ] && tr "\0" " " < "/proc/$CPID/cmdline" | grep -q "broker chat --instance $ID_H"'
checkx "no admin directory and no admin socket anywhere in the state" '[ -z "$(find "$HST" -name "admin*" 2>/dev/null)" ]'
checkx "the state directory is 0700, the operator socket 0600" '[ "$(stat -c %a "$HST")" = 700 ] && [ "$(stat -c %a "$HST/operator.sock")" = 600 ]'
checkx "no ca.key, broker.key, runtime/, usage-ledger/, message-queue/, tools/ or directive.sock" \
	'(for f in ca.key broker.key runtime usage-ledger message-queue tools directive.sock; do [ ! -e "$HST/$f" ] || exit 1; done)'
checkx "the pid file names this process" '[ "$(cat "$HST/broker.pid" 2>/dev/null | tr -dc 0-9)" = "$HUBPID" ]'

say "footprint: 200 messages in 3 rooms with 3 event streams and a device for each login"
R2=$(J alice@example.com POST /lever/api/rooms "$(roombody e2e-two bob@example.com)" | head -1 | jf 'd.get("id", "")')
R3=$(J bob@example.com POST /lever/api/rooms "$(roombody e2e-three alice@example.com)" | head -1 | jf 'd.get("id", "")')
checkx "two more rooms" '[ -n "$R2" ] && [ -n "$R3" ]'
checkx "each takes a post" '[[ "$(post bob@example.com "$R2" warm-2 k-warm-2)" == 20[01] && "$(post alice@example.com "$R3" warm-3 k-warm-3)" == 20[01] ]]'
NP=${#PIDS[@]}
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
PA=$(pushes alice) PB=$(pushes bob)
checkx "each login's device got pushes ($PA, $PB)" '[ "$PA" -gt 2 ] && [ "$PB" -gt 0 ]'
HWM=$(sed -n 's/^VmHWM:[[:space:]]*\([0-9]*\) kB/\1/p' "/proc/$HUBPID/status")
RSS=$(sed -n 's/^VmRSS:[[:space:]]*\([0-9]*\) kB/\1/p' "/proc/$HUBPID/status")
FDS=$(ls "/proc/$HUBPID/fd" 2>/dev/null | wc -l)
[ "$FDS" = 0 ] && FDS="?" # not dumpable: its fd directory is not readable
THR=$(sed -n 's/^Threads:[[:space:]]*//p' "/proc/$HUBPID/status")
CHWM=$(sed -n 's/^VmHWM:[[:space:]]*\([0-9]*\) kB/\1/p' "/proc/$(child_pid)/status" 2>/dev/null)
echo "      | hub pid $HUBPID: peak resident (VmHWM) $HWM kB = $((HWM / 1024)) MiB; resident now (VmRSS) $RSS kB; $FDS open fds; $THR threads"
echo "      | chat child: peak resident (VmHWM) ${CHWM:-?} kB"
echo "HUB_FOOTPRINT vmhwm_kib=$HWM vmrss_kib=$RSS fds=$FDS child_vmhwm_kib=${CHWM:-}"
checkx "the hub's peak resident memory is under 64 MiB ($HWM kB)" '[ -n "$HWM" ] && [ "$HWM" -le "$HUB_RSS_LIMIT_KIB" ]'
checkx "the chat child's peak resident memory is under 64 MiB (${CHWM:-?} kB)" '[ -n "$CHWM" ] && [ "$CHWM" -le "$HUB_RSS_LIMIT_KIB" ]'
for p in "${PIDS[@]:$NP}"; do kill "$p" 2>/dev/null; done
PIDS=("${PIDS[@]:0:$NP}")

say "the chat child killed with the member connected"
CPID=$(child_pid)
starts() { python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("starts", 0))' "$HST/chat/child.json" 2>/dev/null; }
S0=$(starts)
kill -KILL "$CPID" 2>/dev/null
new_child() { local p; p=$(child_pid); [ -n "$p" ] && [ "$p" != "$CPID" ] && [ "$(starts)" -gt "${S0:-0}" ] 2>/dev/null; }
checkx "the hub starts a new child (process $CPID killed, starts was ${S0:-?})" 'waitfor 60 new_child'
checkx "the chat listener on 127.0.0.1:$CP is still bound" 'listeners | grep -qx "127.0.0.1:$CP"'
FPR_S2=$(cd "$HUB" && "$LEVER" identity show --server 2>&1 | sed -n 's/^fingerprint: //p')
checkx "the server key is the same (a hub's server key is stable)" '[ "$FPR_S2" = "$FPR_S" ]'
M5="hub-e2e-after-child-$$"
mem_post_again() { [[ "$(sp -room "$RID" -from-agent planner -text "$M5 after the restart")" == posted* ]]; }
checkx "the member connects again and posts" 'waitfor 30 mem_post_again'
chk_once() { [ "$(countmsg "$RID" "$M5")" = 1 ]; }
checkx "the hub's page shows that post once" 'waitfor 30 chk_once'
checkx "and the earlier history is all there" 'hasmsg "$RID" "\"$P1\" in m.get(\"text\", \"\")" && chk_page_member'

say "a second hub serve on the directory"
hub_once 20
show "$OUT"
checkx "exits non-zero, naming the running hub" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *"holds this hub"* ]]'
checkx "the first keeps its socket and serves" '[ -S "$HST/operator.sock" ] && kill -0 "$HUBPID" && [ "$(code alice@example.com GET /lever/chat)" = 200 ]'

say "the jail commands refuse a hub in one line and touch no backend"
for verb in start stop apply reload destroy health; do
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

say "SIGTERM stops the hub and its chat child"
CPID=$(child_pid)
hub_stop
checkx "it exits ($HUBRC) and removes its socket and pid file" '[ ! -e "$HST/operator.sock" ] && [ ! -e "$HST/broker.pid" ]'
child_gone() { [ -z "$CPID" ] || ! kill -0 "$CPID" 2>/dev/null; }
checkx "the chat child ($CPID) is gone with it" 'waitfor 10 child_gone'
checkx "nothing listens on its ports" '! port_busy "$RP" && ! port_busy "$CP"'

say "push off again: its files must go first"
hubconf "$HUB"
PUSH_AT=""
hub_once 20
show "$OUT"
checkx "hub serve refuses push/" '[ "$RC" != 0 ] && [ "$RC" != 124 ] && [[ "$OUT" == *"/push is not something a hub keeps"* ]]'
rm -rf "$HST/push"

say "the page's port taken: hub serve exits"
python3 -c 'import socket, sys, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(); time.sleep(90)' "$RP" &
HOLDPID=$!
PIDS+=("$HOLDPID")
waitfor 10 port_busy "$RP"
hub_once 60
show "$OUT"
checkx "non-zero, and it does not hang ($RC)" '[ "$RC" != 0 ] && [ "$RC" != 124 ]'
kill "$HOLDPID" 2>/dev/null; wait "$HOLDPID" 2>/dev/null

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

say "SIGKILL of the hub: the chat child dies with its parent"
hub_start
checkx "the hub serves again" 'waitfor 30 page_up'
have_child() { CPID=$(child_pid); [ -n "$CPID" ]; }
checkx "with a chat child" 'waitfor 30 have_child'
kill -KILL "$HUBPID" 2>/dev/null; wait "$HUBPID" 2>/dev/null; HUBPID=""
checkx "the chat child ($CPID) ends when its parent is killed" 'waitfor 15 child_gone'

say "an instance removed from chat.serve.instances has no connection after the restart"
hubconf "$HUB" "" none
hub_start
checkx "the hub serves (it cleared what the killed one left)" 'waitfor 30 page_up'
checkx "its chat is up" 'waitfor 60 chat_up'
out=$(sp -read -room "$RID"); rc=$?
show "$out"
checkx "the member's call fails before any answer ($rc)" '[ "$rc" != 0 ] && [[ "$out" != *"$P1"* ]]'
hub_stop
hubconf "$HUB"

say "a restart keeps the rooms"
hub_start
checkx "the hub serves again" 'waitfor 30 page_up'
chk_rooms_kept() { local r; r=$(H alice@example.com GET /lever/api/rooms); [[ "$r" == *"$RID"* && "$r" == *"$R2"* && "$r" == *"$R3"* ]]; }
checkx "the three rooms are listed" 'waitfor 30 chk_rooms_kept'
chk_page_person() { hasmsg "$RID" "\"$P1\" in m.get(\"text\", \"\")"; }
checkx "and the first room's history holds the person's and the member's posts" 'waitfor 30 "chk_page_person && chk_page_member"'
mem_reads_again() { memread "$P1"; }
checkx "the member, served again, reads it" 'waitfor 30 mem_reads_again'

say "deleting the room on the page leaves the member a tombstone"
c=$(code alice@example.com DELETE "/lever/api/rooms/$RID")
show "$c"
checkx "the page answers 200" '[ "$c" = 200 ]'
srv_deleted() { srvrec "r.get('deleted') is True"; }
checkx "the server serves the member the tombstone" 'waitfor 15 srv_deleted'
out=$(sp -read -room "$RID"); rc=$?
show "$out"
checkx "and no messages: the read is refused or empty ($rc)" '[[ "$out" != *"$P1"* && "$out" != *"$M1"* ]] && { [ "$rc" != 0 ] || [ -z "$(printf "%s" "$out" | grep "\"id\"")" ]; }'
checkx "the hub's own record of it is the tombstone" 'python3 -c "import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get(\"deleted\") is True else 1)" "$REC"'
checkx "nothing called limactl or podman, the whole run" '[ ! -e "$TOUCHED" ]'

echo
if [ "$fail" = 0 ]; then echo "$(ts) ALL PASSED"; else
	echo "$(ts) SOME FAILED"
	echo "      hub log (last 30 lines):"
	tail -n 30 "$WORK/hub.log" | sed 's/^/      | /'
fi
exit $fail
