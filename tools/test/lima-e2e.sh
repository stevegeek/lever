#!/usr/bin/env bash
# Live lima-backend e2e: bring a jail VM up, pass the `lever acceptance`
# capability checks under both egress postures, assert the guest port-forward
# suppression the template depends on, prove a closed-egress re-bring-up
# never reopens egress, then tear down. Non-interactive; needs Lima >= 2.0.
#
# It does not run a full `lever apply` (manager image, worker dispatch): `lever
# acceptance` does its own broker-only bring-up with no container image. It
# covers the live-only lima paths unit tests cannot: `limactl create/start
# --tty=false`, flag and stdin forwarding through `limactl shell`,
# host.lima.internal resolution, passwordless sudo and header-free
# `limactl list --format`.
#
# Host ports (the broker's jail and admin ports, the db tool's backend, and the
# suppression check's port, which must be free on the host too) are picked
# free on 127.0.0.1 unless set, so a run never lands on another instance's
# ports. An explicitly set port that is in use stops the run before anything
# starts.
#
# Env overrides: LIMA_E2E_NAME (default limae2e; must end in e2e), JAIL_PORT,
# ADMIN_PORT, TOOL_PORT, SUPPRESS_PORT, KEEP=1 (skip teardown
# for inspection), IMAGE_TAR (a docker archive of the agent image, IMAGE
# default lever.local/lever-claude: runs the podman runtime's live
# test in the guest; unset, that check is one SKIP line). On failure the end of the broker and tool logs is printed
# (masked), with or without KEEP=1.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
# Not NAME: an operator's shell may hold a NAME for a real instance, whose VM
# this run would delete.
NAME="${LIMA_E2E_NAME:-limae2e}"
case $NAME in
*e2e) ;;
*) echo "LIMA_E2E_NAME=$NAME: the name must end in e2e (this run deletes the VM lever-<name>)"; exit 2 ;;
esac
MACHINE="lever-${NAME}"
LEVER="${LEVER:-$HOME/.local/bin/lever}"

# Ports are chosen before anything is created, so a refusal leaves nothing to
# clean up.
port_busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# port_holder <port>: the process listening on <port>, as best the host can tell.
port_holder() {
  local out=""
  if command -v lsof >/dev/null 2>&1; then
    out="$(lsof -nP -iTCP:"$1" -sTCP:LISTEN -Fpc 2>/dev/null | awk '
      /^p/ && !p { p = substr($0, 2) } /^c/ && !c { c = substr($0, 2) }
      END { if (p) printf "pid %s (%s)", p, c }')"
  fi
  if [ -z "$out" ] && command -v ss >/dev/null 2>&1; then
    out="$(ss -ltnpH "sport = :$1" 2>/dev/null | sed -n 's/.*users:(\(.*\))$/\1/p' | head -1)"
  fi
  echo "${out:-an unknown process (lsof/ss could not tell)}"
}

# pick_port <var>: keep <var> when set (refusing to start if it is in use),
# else set it to a free port at or above $next_port not already taken by this
# run.
picked=" "
next_port=$((20000 + RANDOM % 9000))
pick_port() {
  local var="$1" val="${!1:-}"
  if [ -n "$val" ]; then
    if port_busy "$val"; then
      echo "$var=$val is in use on 127.0.0.1 by $(port_holder "$val"); stop it or pick another port"
      exit 1
    fi
  else
    val=$next_port
    while port_busy "$val" || [[ "$picked" == *" $val "* ]]; do
      val=$((val + 1))
      [ "$val" -lt 65000 ] || { echo "no free port found for $var"; exit 1; }
    done
    next_port=$((val + 1))
  fi
  picked="$picked$val "
  printf -v "$var" '%s' "$val"
}
for v in JAIL_PORT ADMIN_PORT TOOL_PORT SUPPRESS_PORT; do pick_port "$v"; done
if [ "$(printf '%s\n' "$JAIL_PORT" "$ADMIN_PORT" "$TOOL_PORT" "$SUPPRESS_PORT" | sort -u | wc -l)" -ne 4 ]; then
  echo "JAIL_PORT, ADMIN_PORT, TOOL_PORT and SUPPRESS_PORT must differ:$picked"; exit 1
fi


# Put the real Go toolchain first on PATH: lever runs `go` from the instance
# dir, where an asdf-style shim finds no .tool-versions and exits 126.
export PATH="$(cd "$REPO_ROOT" && go env GOROOT)/bin:$PATH"

command -v limactl >/dev/null 2>&1 || { echo "limactl not found (brew install lima)"; exit 1; }
# Lima's vz VMs run the host's native arch; build the in-guest lever-agent to match.
case "$(uname -m)" in
  arm64|aarch64) GUESTARCH=arm64 ;;
  x86_64|amd64)  GUESTARCH=amd64 ;;
  *) echo "unsupported host arch $(uname -m)"; exit 1 ;;
esac

WORK="$(mktemp -d "${TMPDIR:-/tmp}/lima-e2e.XXXXXX")"
INST="$WORK/instance"
BIN="$WORK/bin"
fail=0

# Every line carries the time and each phase its duration, so a slow run
# shows where the time went. lever prints its bring-up steps as plain
# timestamped lines (LEVER_PROGRESS=plain).
export LEVER_PROGRESS="${LEVER_PROGRESS:-plain}"
# UTC, like lever's log lines, so a line here and one in a log tail compare.
ts()   { date -u +%H:%M:%SZ; }
phase_name=""; phase_start=$SECONDS; phase_times=""
end_phase() {
  [ -n "$phase_name" ] || return 0
  d=$((SECONDS - phase_start))
  printf '%s --- %s took %ds\n' "$(ts)" "$phase_name" "$d"
  phase_times="$phase_times$(printf '  %5ds  %s' "$d" "$phase_name")
"
}
say()  { end_phase; phase_name="$*"; phase_start=$SECONDS; printf '\n%s === %s ===\n' "$(ts)" "$*"; }
ok()   { printf '%s   PASS: %s\n' "$(ts)" "$*"; }
bad()  { printf '%s   FAIL: %s\n' "$(ts)" "$*"; fail=1; }

# mask_secrets hides anything shaped like a credential, on top of lever's own
# masking: every shape lever's redaction masks (tools/test/mask_test.go keeps
# the two in step), plus PEM private keys, URL user info and the value of any
# secret/token/password/key field. perl, because BSD sed has no
# case-insensitive substitution; without perl nothing is printed rather than
# something unmasked.
mask_secrets() {
  if ! command -v perl >/dev/null 2>&1; then
    echo "      | (perl not found: log not shown unmasked)"
    return 0
  fi
  perl -pe '
    s/(^|\s)(-e|--env)([ =])([A-Za-z_][A-Za-z0-9_]*=)\S*/$1$2$3$4***/g;
    s/sk-ant-[A-Za-z0-9_-]+/sk-ant-***/g;
    s/\b(gh[pousr]_|github_pat_)[A-Za-z0-9_]+/$1***/g;
    s/(authorization["\x27]?\s*[:=]\s*).*/$1***/gi;
    s/(bearer\s+)[A-Za-z0-9._~+\/=-]+/$1***/gi;
    s/\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*/***jwt***/g;
    s#(://)[^/\s:@]+:[^/\s@]+@#$1***@#g;
    $k = 1 if /-----BEGIN [A-Z ]*PRIVATE KEY-----/;
    if ($k) { $k = 0 if /-----END [A-Z ]*PRIVATE KEY-----/; $_ = "[private key masked]\n"; }
    s/((?:secret|token|password|passwd|credential|private[_-]?key|api[_-]?key)[A-Za-z_-]*["\x27]?\s*[:=]\s*["\x27]?)[^"\x27\s,}]+/$1***/gi;
    s/(--?[a-z0-9-]*(?:secret|token|password)[a-z0-9-]*)(?<!-file)(?<!-path)(?<!-dir)(?<!-env)(?<!-name)\s+[^\s-]\S*/$1 ***/gi;
  '
}

# show_logs prints the end of the broker and tool logs, masked, so a failed
# run explains itself without KEEP=1. The exit trap prints them on a failed
# run unless a failed acceptance already did.
logs_shown=""
show_logs() {
  logs_shown=1
  st="$INST/.lever-state"
  for f in "$st/broker.out.log" "$st/broker.log" "$st"/tool-logs/*.log; do
    [ -f "$f" ] || continue
    printf '%s   --- last lines of %s:\n' "$(ts)" "${f#$WORK/}"
    tail -n 30 "$f" | mask_secrets | sed 's/^/      | /'
  done
}

# Set by the clean slate: until then the VM by this name is not this run's.
slate=0
cleanup() {
  rc=$?
  if { [ "$rc" != "0" ] || [ "$fail" != "0" ]; } && [ -z "$logs_shown" ]; then
    show_logs
  fi
  if [ "${KEEP:-0}" = "1" ]; then
    echo "KEEP=1: leaving VM $MACHINE + broker up; work dir $WORK"
    return
  fi
  pkill -f "lever broker serve.*$INST" 2>/dev/null
  [ "$slate" = 1 ] && limactl delete --force "$MACHINE" >/dev/null 2>&1
  rm -rf "$WORK"
}
trap cleanup EXIT

say "lima $(limactl --version 2>&1 | head -1)"
echo "host ports: jail $JAIL_PORT, admin $ADMIN_PORT, db tool $TOOL_PORT, suppression check $SUPPRESS_PORT"

# lever-tool-db runs as a host subprocess of the broker, addressed by an
# absolute path so the broker's minimal PATH is irrelevant. lever-agent is
# copied into the guest by the acceptance setup.
say "build lever-tool-db (host) + lever-agent (linux/$GUESTARCH)"
mkdir -p "$BIN"
# Stamp the versions the Makefile stamps (LEVER_AGENT_LDFLAGS /
# LEVER_TOOL_DB_LDFLAGS) so the MCP serverInfo matches a `make` build.
LEVER_VERSION="$(sed -n 's/^const Version = "\(.*\)"/\1/p' "$REPO_ROOT/internal/cli/root.go")"
( cd "$REPO_ROOT" && CGO_ENABLED=0 go build -ldflags "-X main.Version=$LEVER_VERSION" -o "$BIN/lever-tool-db" ./cmd/lever-tool-db ) || { echo "build lever-tool-db failed"; exit 1; }
( cd "$REPO_ROOT" && GOOS=linux GOARCH="$GUESTARCH" CGO_ENABLED=0 go build -ldflags "-X github.com/stevegeek/lever/internal/agent.Version=$LEVER_VERSION" -o "$BIN/lever-agent" ./cmd/lever-agent ) || { echo "build lever-agent failed"; exit 1; }
export LEVER_AGENT_BIN="$BIN/lever-agent"
( cd "$REPO_ROOT" && GOOS=linux GOARCH="$GUESTARCH" CGO_ENABLED=0 go build -o "$BIN/loopprobe" ./tools/test/loopprobe ) || { echo "build loopprobe failed"; exit 1; }

# The acceptance fixture (manager, executor worker `worker`, `db` tool) on
# backend: lima, with an absolute tool path and a dummy 0600 api-key file for
# the closed (api-key) posture.
say "build instance $INST"
mkdir -p "$INST/workspace" "$INST/workers/worker"
touch "$INST/workspace/.gitkeep" "$INST/workers/worker/.gitkeep"
cat > "$INST/manager.md" <<'EOF'
Manager: bring up the worker and delegate db.read to it for the acceptance run.
EOF
# Dummy key: acceptance routes no LLM; it satisfies api-key validation.
printf 'sk-ant-FAKE-lima-e2e-%s' "$$" > "$INST/console-api-key"
chmod 600 "$INST/console-api-key"

# write_config <open|closed>: open is a subscription broker with open
# egress; closed is an api-key broker with closed egress (catch-all DROP).
write_config() {
  local posture="$1" authblock egressline
  if [ "$posture" = closed ]; then
    authblock=$'  llm_auth: api-key\n  api_key_file: console-api-key'
    egressline='egress: closed'
  else
    authblock='  llm_auth: subscription'
    egressline='egress: open'
  fi
  cat > "$INST/lever.yaml" <<EOF
name: $NAME
backend: lima
$egressline
tree: workspace
manager:
  image: lever.local/lever-claude
  prompt_file: manager.md
  allow_ports: []
  delegate:
    - tool: db
      op: read
      to: [worker]
workers:
  - name: worker
    dir: workers/worker
    obtain: []
broker:
  jail_port: $JAIL_PORT
  admin_port: $ADMIN_PORT
$authblock
  tools:
    - name: db
      command: [$BIN/lever-tool-db, -dsn, "file:$INST/ref.db"]
      backend: 127.0.0.1:$TOOL_PORT
      operations:
        - name: read
          caveat_param:
            table: table
            filter: filter
      allowed_values:
        table: [A, B]
EOF
}

say "clean slate"
slate=1
pkill -f "lever broker serve.*$INST" 2>/dev/null
limactl delete --force "$MACHINE" >/dev/null 2>&1 && echo "deleted stale $MACHINE"

egress_closed_in_guest() {
  limactl shell "$MACHINE" sudo iptables -S LEVER_EGRESS 2>/dev/null | grep -qE '^-A LEVER_EGRESS -j DROP'
}

# egress_one_reject_in_guest: the chain's only REJECT, in either family, is
# the metadata /32; everything else it refuses is a DROP.
egress_one_reject_in_guest() {
  local v4 v6
  v4=$(limactl shell "$MACHINE" sudo iptables -S LEVER_EGRESS 2>/dev/null | grep -e '-j REJECT')
  v6=$(limactl shell "$MACHINE" sudo ip6tables -S LEVER_EGRESS 2>/dev/null | grep -e '-j REJECT')
  [ "$v4" = "-A LEVER_EGRESS -d 169.254.169.254/32 -j REJECT --reject-with icmp-host-prohibited" ] && [ -z "$v6" ]
}

# stop_broker stops the host-side broker via its PID file (fallback: pattern)
# before the idempotent re-run, leaving the VM and its egress chain intact,
# so ApplyEgress on the re-run still takes the no-reopen skip path.
stop_broker() {
  local pidf="$INST/.lever-state/broker.pid"
  [ -f "$pidf" ] && kill "$(cat "$pidf")" 2>/dev/null || true
  pkill -f "lever broker serve.*$INST" 2>/dev/null || true
  sleep 1
}

# run_acceptance brings up the current-posture instance and runs the checks,
# leaving the broker running. A re-run against that broker exercises the
# idempotent bootstrap latch; a posture switch uses an explicit `lever down`
# first.
run_acceptance() {
  if ( cd "$INST" && "$LEVER" acceptance ); then
    return 0
  fi
  show_logs
  return 1
}

# loopback_unreachable <posture>: a keep-id container started by the run
# user with Lever's pasta drop-in cannot connect to the guest's loopback, on a
# port a listener holds there: neither through pasta's
# guest address 169.254.1.2 nor host.containers.internal, and its own
# 127.0.0.1 is its own. The probe is a static binary imported as a one-file
# image; the listener is a python one on the guest's 127.0.0.1.
loopback_unreachable() {
  local posture=$1 out
  limactl copy "$BIN/loopprobe" "$MACHINE:/tmp/lever-loopprobe" >/dev/null || { bad "copying the loopback probe into the guest ($posture)"; return; }
  out=$(limactl shell "$MACHINE" -- sh -s <<'SH' 2>&1
export XDG_RUNTIME_DIR=/run/user/$(id -u)
port=18631
while ss -ltnH | awk '{print $4}' | grep -q ":$port\$"; do port=$((port + 1)); done
setsid nohup python3 -m http.server --bind 127.0.0.1 "$port" >/dev/null 2>&1 < /dev/null &
lpid=$!
for _ in 1 2 3 4 5 6 7 8 9 10; do ss -ltnH | awk '{print $4}' | grep -qx "127.0.0.1:$port" && break; sleep 0.5; done
ss -ltnH | awk '{print $4}' | grep -qx "127.0.0.1:$port" && echo "listening=127.0.0.1:$port"
python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 3).close(); print("guest-self=ok")' "$port" 2>/dev/null
if ! podman image exists localhost/lever-loopprobe-e2e:1; then
  d=$(mktemp -d); mkdir -p "$d/etc"; cp /tmp/lever-loopprobe "$d/probe"; chmod 755 "$d/probe"
  tar -C "$d" -c . | podman import -q - localhost/lever-loopprobe-e2e:1 >/dev/null
  rm -rf "$d"
fi
podman run --rm --userns=keep-id localhost/lever-loopprobe-e2e:1 /probe "169.254.1.2:$port" "host.containers.internal:$port" "127.0.0.1:$port" 2>&1
kill "$lpid" 2>/dev/null
podman rmi -f localhost/lever-loopprobe-e2e:1 >/dev/null 2>&1
rm -f /tmp/lever-loopprobe
SH
)
  printf '%s\n' "$out" | sed 's/^/      | /'
  if ! printf '%s\n' "$out" | grep -q '^listening=' || ! printf '%s\n' "$out" | grep -qx 'guest-self=ok'; then
    bad "loopback probe ($posture): no listener on the guest's loopback, so the check would test nothing"
  elif [ "$(printf '%s\n' "$out" | grep -c '^refused ')" != 3 ]; then
    bad "a keep-id container reaches the guest's loopback, or the probe did not run ($posture egress)"
  else
    ok "a keep-id container cannot connect to the guest's loopback (169.254.1.2, host.containers.internal, its own 127.0.0.1) ($posture egress)"
  fi
}

# 1. Open posture: full VM bring-up (slow: apt, podman), then the
#    acceptance checks.
say "OPEN posture: lever acceptance (first bring-up — several minutes)"
write_config open
if run_acceptance; then ok "acceptance PASSED (open egress)"; else bad "acceptance FAILED (open egress)"; fi
if egress_one_reject_in_guest; then ok "LEVER_EGRESS rejects only the metadata /32 (open egress)"; else bad "LEVER_EGRESS REJECT rules are not exactly the metadata /32 (open egress)"; fi
# Provisioning installs and starts no dockerd (agents run on podman).
if limactl shell "$MACHINE" pgrep -x dockerd >/dev/null 2>&1; then bad "a dockerd runs in the guest"; else ok "no dockerd in the guest"; fi
say "no route from a container to the guest's loopback (open egress)"
loopback_unreachable open

# Rooms, on the broker the acceptance run left up: the acceptance identities
# call the jail port over mTLS from the guest. This bring-up has no
# running agent and no remote proxy, so a send the rooms allow cannot be
# delivered here, and there is no web post to make (the stack e2e covers
# those). What this proves is the rooms decision on a real jail, and the
# chat tools' answers below.
say "rooms: the worker may reach the manager and no name outside its rooms"
# jail_call <role> <path> <json> [max]: "<status> <body>" for one jail call
# made with the acceptance identity of <role> (manager or worker), the body
# cut to max characters (default 400).
jail_call() {
  limactl shell "$MACHINE" -- sudo python3 - "$1" "$2" "$3" "$JAIL_PORT" "${4:-400}" <<'PY'
import json, os, ssl, sys, urllib.error, urllib.request
role, path, body, port, cut = sys.argv[1:6]
cut = int(cut)
d = "/tmp/lever-acceptance/%s/.lever-id" % role
try:
    url = json.load(open("/lever/.lever/bootstrap.json")).get("broker_url", "")
except (OSError, ValueError):
    url = ""
url = url or "https://host.lima.internal:%s" % port
try:
    ctx = ssl.create_default_context(cafile=os.path.join(d, "ca.crt"))
    ctx.load_cert_chain(os.path.join(d, "agent.crt"), os.path.join(d, "agent.key"))
    req = urllib.request.Request(url.rstrip("/") + path, data=body.encode(), method="POST",
                                 headers={"Content-Type": "application/json"})
    r = urllib.request.urlopen(req, timeout=20, context=ctx)
    print(r.status, r.read().decode()[:cut].replace("\n", " "))
except urllib.error.HTTPError as e:
    print(e.code, e.read().decode()[:cut].replace("\n", " "))
except Exception as e:
    print("000", type(e).__name__)
PY
}
out=$(jail_call worker /msg/recipients '{}' 2>&1)
echo "      | worker's recipients: $out" | cut -c1-300
if [[ "$out" == "200 "* && "$out" == *'"user:manager"'* ]]; then ok "the worker's recipients name the manager (their room)"; else bad "the worker's recipients do not name the manager"; fi
out=$(jail_call worker /msg/send '{"to":"user:manager","body":"lima-e2e room probe"}' 2>&1)
echo "      | worker to the manager: $out" | cut -c1-300
# Not delivered (no agent runs here): any answer but the rooms refusal passes.
if [[ "$out" != "000 "* && "$out" != "403 "* && "$out" != *"share a room"* ]]; then ok "the worker's message to the manager passes the rooms check"; else bad "the worker's message to the manager was refused"; fi
out=$(jail_call worker /msg/send '{"to":"nosuchagent","body":"lima-e2e room probe"}' 2>&1)
echo "      | worker to a name outside its rooms: $out" | cut -c1-300
if [[ "$out" == "403 "* && "$out" == *"none you share a room with"* ]]; then ok "the worker's message to a name outside its rooms is refused"; else bad "the worker's message to a name outside its rooms was not refused as unknown"; fi

# The agent tools on the unified chat model (design 4.6, jail ABI 38), with
# the acceptance identities. chat_rooms lists every room in one form, with
# no kind. A chat_send in a standing room is stored on the local chat
# server only with the room's record, which the broker writes first, 0600,
# under .lever-state/chat-records/own (proved by mode and size only). Then
# a worker name purged and enrolled again reads nothing of the room from
# before (checked after the closed bring-up), and message_verify answers an
# unknown ref as before. Host python3 reads the JSON answers.
say "chat: rooms with no kind, a post is a record on the local server, message_verify"
# json_eval <json> <python expression over d>: the expression's value.
json_eval() { python3 -c 'import json, sys; d = json.loads(sys.argv[1]); print(eval(sys.argv[2]))' "$1" "$2" 2>/dev/null; }
# body_of <"status body">: the body.
body_of() { printf '%s' "${1#* }"; }
# file_mode_size <file>: "<octal mode> <bytes>" (GNU or BSD stat).
file_mode_size() { stat -c '%a %s' "$1" 2>/dev/null || stat -f '%Lp %z' "$1" 2>/dev/null; }
chat_room_id=""
chat_before_purge=""
if ! command -v python3 >/dev/null 2>&1; then
  bad "python3 not found on the host: the chat checks cannot read the answers"
else
  out=$(jail_call worker /chat/rooms '{}' 200000 2>&1)
  echo "      | worker's chat_rooms: $out" | cut -c1-300
  body=$(body_of "$out")
  if [[ "$out" == "200 "* ]] && [ "$(json_eval "$body" 'len(d["rooms"]) > 0 and all("kind" not in r and "room_id" in r and "members" in r for r in d["rooms"])')" = "True" ]; then
    ok "chat_rooms lists the worker's rooms in one form, none with a kind"
  else
    bad "chat_rooms: no rooms, or a room with a kind or without room_id and members"
  fi
  # The manager's handle in a room is the instance's manager name (not the
  # acceptance identity "manager"): the member of the worker's room that is an
  # agent and is not the worker.
  chat_mgr=$(json_eval "$body" '[m["handle"] for r in d["rooms"] for m in r["members"] if m["kind"] == "agent" and m["handle"] != "worker"][0]')
  chat_room_id=$(json_eval "$body" '[r["room_id"] for r in d["rooms"] if {"handle": "'"$chat_mgr"'", "kind": "agent"} in r["members"]][0]')
  if [ -n "$chat_room_id" ] && [ "$(json_eval "$body" '[r.get("name", "") for r in d["rooms"] if r["room_id"] == "'"$chat_room_id"'"][0] == ""')" = "True" ]; then
    ok "the worker's room with the manager is listed by id, with no name"
  else
    bad "chat_rooms lists no room of the worker with the manager, or gives it a name"
  fi
fi
if [ -n "$chat_room_id" ]; then
  out=$(jail_call worker /chat/send '{"room":"'"$chat_room_id"'","text":"@'"$chat_mgr"' lima-e2e record probe"}' 2>&1)
  echo "      | worker's chat_send: $out" | cut -c1-300
  sent_id=$(json_eval "$(body_of "$out")" 'd["id"] if d.get("ok") else ""')
  if [[ "$out" == "200 "* && -n "$sent_id" ]]; then ok "chat_send in the standing room is stored"; else bad "chat_send in the standing room was not stored"; fi
  rec="$INST/.lever-state/chat-records/own/$chat_room_id.json"
  ms=$(file_mode_size "$rec")
  if [[ "$ms" =~ ^600\ [1-9][0-9]*$ ]]; then ok "the room's record is on disk before the server took the post ($ms)"; else bad "no 0600 record for the room (${ms:-missing})"; fi
  out=$(jail_call manager /chat/history '{"room":"'"$chat_room_id"'"}' 200000 2>&1)
  if [[ "$out" == "200 "* && -n "$sent_id" ]] && [ "$(json_eval "$(body_of "$out")" '"'"$sent_id"'" in [m["id"] for m in d["messages"]]')" = "True" ]; then
    ok "the manager reads the post from the local server"
  else
    bad "the manager's chat_history does not hold the post: $(printf '%s' "$out" | cut -c1-200)"
  fi
  # A name reused after a purge reads nothing from before: the manager posts,
  # the worker reads it, the purge supersedes the worker's certificate, and
  # the worker enrolled by the next bring-up must not read it (below).
  out=$(jail_call manager /chat/send '{"room":"'"$chat_room_id"'","text":"@worker lima-e2e before the purge"}' 2>&1)
  chat_before_purge=$(json_eval "$(body_of "$out")" 'd["id"] if d.get("ok") else ""')
  out=$(jail_call worker /chat/history '{"room":"'"$chat_room_id"'"}' 200000 2>&1)
  if [ -n "$chat_before_purge" ] && [[ "$out" == "200 "* ]] && [ "$(json_eval "$(body_of "$out")" '"'"$chat_before_purge"'" in [m["id"] for m in d["messages"]]')" = "True" ]; then
    ok "the worker reads the manager's post before the purge"
  else
    bad "the worker does not read the manager's post before the purge: $(printf '%s' "$out" | cut -c1-200)"
    chat_before_purge=""
  fi
  purgeout=$( cd "$INST" && "$LEVER" worker purge worker --force 2>&1 ); prc=$?
  printf '%s\n' "$purgeout" | sed 's/^/      | /'
  if [ "$prc" = "0" ]; then ok "lever worker purge worker"; else bad "lever worker purge worker (exit $prc)"; chat_before_purge=""; fi
  out=$(jail_call worker /chat/history '{"room":"'"$chat_room_id"'"}' 2>&1)
  if [[ "$out" == "403 "* ]]; then ok "the purged worker's certificate reads nothing"; else bad "the purged worker's certificate was not refused: $(printf '%s' "$out" | cut -c1-200)"; fi
fi
out=$(jail_call manager /message/verify '{"ref":"0123456789abcdef0123456789abcdef"}' 2>&1)
echo "      | message_verify of an unknown ref: $out" | cut -c1-300
if [[ "$out" == "200 "* ]] && [ "$(json_eval "$(body_of "$out")" 'd["result"]')" = "none" ]; then ok "message_verify answers an unknown ref with none"; else bad "message_verify did not answer an unknown ref with none"; fi
# The guest keeps the core of a crashed process named "tmux: server" (and
# drops other dumps), root only, even with the process's core size limit at
# 0. Two python processes stand in: one renames itself and segfaults, a decoy
# segfaults under its own name. A second "tmux: server" crash right after is
# dropped (one kept core a minute), and the kernel runs one core handler at a
# time (core_pipe_limit=1).
core_capture_in_guest() {
  limactl shell "$MACHINE" -- sh -s <<'SH'
set -u
d=/var/lib/lever/cores
sudo sh -c "rm -f $d/core.tmux.*" || exit 1
ulimit -c 0
python3 -c 'import os, signal; os.kill(os.getpid(), signal.SIGSEGV)' 2>/dev/null
python3 -c 'import ctypes, os, signal; ctypes.CDLL(None).prctl(15, b"tmux: server", 0, 0, 0); os.kill(os.getpid(), signal.SIGSEGV)' 2>/dev/null
i=0
while [ "$i" -lt 20 ]; do
  n=$(sudo sh -c "ls $d" 2>/dev/null | grep -c '^core\.tmux\.[0-9]*\.[0-9]*$')
  [ "$n" -ge 1 ] && break
  sleep 0.5; i=$((i+1))
done
python3 -c 'import ctypes, os, signal; ctypes.CDLL(None).prctl(15, b"tmux: server", 0, 0, 0); os.kill(os.getpid(), signal.SIGSEGV)' 2>/dev/null
sleep 1
echo "pattern=$(cat /proc/sys/kernel/core_pattern)"
echo "pipelimit=$(cat /proc/sys/kernel/core_pipe_limit)"
echo "cores=$n"
echo "after=$(sudo sh -c "ls $d" 2>/dev/null | grep -c '^core\.tmux\.[0-9]*\.[0-9]*$')"
echo "dir=$(sudo stat -c '%a %U' $d)"
echo "file=$(sudo sh -c "stat -c '%a %U %s' $d/core.tmux.*" 2>/dev/null | head -1)"
sudo sh -c "rm -f $d/core.tmux.*"
SH
}
core_out=$(core_capture_in_guest 2>&1)
if printf '%s\n' "$core_out" | grep -q '^pattern=|/usr/local/libexec/lever-core-handler %P %t %e$' &&
  printf '%s\n' "$core_out" | grep -q '^pipelimit=1$' &&
  printf '%s\n' "$core_out" | grep -q '^cores=1$' &&
  printf '%s\n' "$core_out" | grep -q '^after=1$' &&
  printf '%s\n' "$core_out" | grep -q '^dir=700 root$' &&
  printf '%s\n' "$core_out" | grep -Eq '^file=600 root [1-9][0-9]*$'; then
  ok "the guest keeps a crashed tmux server's core, root only, drops the decoy's and a second within the minute"
else
  bad "guest tmux core capture: $(printf '%s' "$core_out" | tr '\n' ' ')"
fi

# What it proves: internal/apply/guardlive_vm_test.go (TestReadOnlyGuardLiveInRealGuest).
say "read-only guard live check (keep-id containers over the tree mount)"
guardout="$WORK/guard.out"
( cd "$REPO_ROOT" && LEVER_GUARD_VM_PREFIX="limactl,shell,$MACHINE" \
    LEVER_GUARD_TREE_HOST="$INST/workspace" LEVER_GUARD_TREE_GUEST=/lever \
    go test -tags integration -count=1 -timeout 10m -v \
      -run '^TestReadOnlyGuardLiveInRealGuest$' ./internal/apply/ ) > "$guardout" 2>&1
mask_secrets < "$guardout" | sed 's/^/      | /'
# A test killed before its own cleanup leaves these behind, and later steps
# mount the same workspace.
rm -rf "$INST"/workspace/guard-e2e-*
limactl shell "$MACHINE" -- sh -s <<'SH' 2>&1 | sed 's/^/      | leftover removed: /'
export XDG_RUNTIME_DIR=/run/user/$(id -u)
podman ps -a --format '{{.Names}}' | grep '^lever-guard-e2e-' | xargs -r podman rm -f -t 0
podman images --format '{{.Repository}}' | grep '^localhost/lever-guard-e2e-' | xargs -r podman rmi -f
SH
guard_stages=$(sed -nE 's/^ *[A-Za-z0-9_]+_test\.go:[0-9]+: (.* on the host): (followed by the mount|reported) \(tree mount ([^)]*)\).*/\1: \2 (\3)/p' "$guardout" |
  awk 'NR>1{printf "; "}{printf "%s",$0}')
if grep -q '^--- PASS: TestReadOnlyGuardLiveInRealGuest' "$guardout"; then
  ok "read-only guard: namespaces as required, real mounts held, nested namespace refused, moved directory reported; ${guard_stages:-no host-replace stage seen}"
else
  bad "read-only guard live check (output above)"
fi

# What it proves: internal/podmanrt/live_vm_test.go
# (TestPodmanRuntimeLiveInRealGuest): keep-id ownership of the home and the
# workspace, a start's argv and staging, tmux session and window names,
# deliveries with none lost, suspend, resume, stop, a kill that reads error,
# delete, and the env file gone after a start; then the manager's record over
# the whole tree: its read-only entry and pins held, an entry swapped for a
# link refused, a reshape taking effect at the next start, and the KVM device
# when the guest has one. It needs an image with sh and tmux: the agent image,
# from IMAGE_TAR.
say "podman runtime live check (Lever's own agent runtime)"
if [ -z "${IMAGE_TAR:-}" ]; then
  echo "$(date -u +%H:%M:%SZ)   SKIP: podman runtime live check (set IMAGE_TAR to the agent image archive)"
else
  case "$(uname -m)" in arm64|aarch64) rt_arch=arm64 ;; *) rt_arch=amd64 ;; esac
  rt_image="${IMAGE:-lever.local/lever-claude}:$rt_arch"
  rtout="$WORK/podmanrt.out"
  if limactl copy "$IMAGE_TAR" "$MACHINE:/tmp/podmanrt-e2e.tar" >/dev/null &&
    limactl shell "$MACHINE" -- sh -c 'XDG_RUNTIME_DIR=/run/user/$(id -u) podman load -q -i /tmp/podmanrt-e2e.tar >/dev/null; rm -f /tmp/podmanrt-e2e.tar'; then
    ( cd "$REPO_ROOT" && LEVER_PODMANRT_VM_PREFIX="limactl,shell,$MACHINE" LEVER_PODMANRT_IMAGE="$rt_image" \
        LEVER_PODMANRT_TREE_HOST="$INST/workspace" LEVER_PODMANRT_TREE_GUEST=/lever \
        go test -tags integration -count=1 -timeout 15m -v \
          -run '^TestPodmanRuntimeLiveInRealGuest$' ./internal/podmanrt/ ) > "$rtout" 2>&1
    mask_secrets < "$rtout" | tail -40 | sed 's/^/      | /'
  else
    echo "loading $IMAGE_TAR into the guest failed" > "$rtout"
  fi
  # A test killed before its own cleanup leaves these behind.
  rm -rf "$INST"/workspace/podmanrt-e2e-*
  limactl shell "$MACHINE" -- sh -s <<'SH' 2>&1 | sed 's/^/      | leftover removed: /'
export XDG_RUNTIME_DIR=/run/user/$(id -u)
podman ps -a --format '{{.Names}}' | grep '^pmrte2e[0-9a-f]*--' | xargs -r podman rm -f -t 0
podman images --format '{{.Repository}}' | grep '^localhost/lever-podmanrt-e2e-' | xargs -r podman rmi -f
SH
  if grep -q '^--- PASS: TestPodmanRuntimeLiveInRealGuest' "$rtout"; then
    ok "podman runtime: keep-id ownership, start, delivery, suspend, resume, stop, a kill that reads error, delete; the manager's tree mounts held, a swapped entry refused, a reshape taking effect, the KVM device when present"
  else
    bad "podman runtime live check (output above)"
  fi
fi

# 2. Guest port-forward suppression: a guest 0.0.0.0 listener must not be
#    reachable on the host loopback (stock lima would forward it; the
#    template's ignore rules suppress that).
say "guest port-forward suppression (host loopback must NOT see a guest listener)"
# One backgrounded `limactl shell` runs an inline python that binds a raw
# 0.0.0.0 socket, verifies it is listening, prints GUEST_BOUND and holds the
# port for the probe window, so the check is never vacuous. Readiness is read
# from that output on the host: rapid `limactl shell` polling contends on
# the shared SSH ControlMaster and returns spurious 255s. curl exit 7
# (refused) is a pass; any connect (exit 0/52/28) is a failure.
suppout="$WORK/supp.out"; : > "$suppout"
( limactl shell "$MACHINE" -- python3 - "$SUPPRESS_PORT" <<'PY' > "$suppout" 2>&1
import socket, sys, threading, time
port = int(sys.argv[1])
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", port)); s.listen(5)
def serve():
    while True:
        try:
            c, _ = s.accept(); c.close()
        except OSError:
            break
threading.Thread(target=serve, daemon=True).start()
socket.create_connection(("127.0.0.1", port), timeout=3).close()  # self-verify bound
print("GUEST_BOUND", flush=True)
time.sleep(25)
PY
) &
supp_pid=$!
bound=""
for _ in $(seq 1 20); do grep -q GUEST_BOUND "$suppout" 2>/dev/null && { bound=1; break; }; sleep 1; done
if [ -n "$bound" ]; then
  curl -sS -m 3 -o /dev/null "http://127.0.0.1:$SUPPRESS_PORT/" 2>/dev/null; hrc=$?
  if [ "$hrc" = "7" ]; then
    ok "guest listener NOT reachable on host loopback (forwarding suppressed)"
  else
    bad "guest listener reachable on host loopback (curl exit $hrc — port-forward NOT suppressed)"
  fi
else
  bad "guest listener never came up in-VM — suppression check vacuous"
fi
kill "$supp_pid" 2>/dev/null || true
limactl shell "$MACHINE" -- sh -c "pkill -f 'python3 -' 2>/dev/null" 2>/dev/null || true

# 3. Switch to closed posture. Changing egress on a live instance is
#    unsupported (it would briefly reopen egress), so `lever down` then a
#    fresh bring-up; the persisted broker CA is reused. Under closed egress
#    guest DNS is dropped and agents reach the broker by alias IP.
say "switch posture: lever down (open) then bring up CLOSED"
( cd "$INST" && "$LEVER" down ) || bad "lever down (open) failed"
write_config closed
if run_acceptance; then ok "acceptance PASSED (closed egress)"; else bad "acceptance FAILED (closed egress)"; fi
if egress_closed_in_guest; then ok "LEVER_EGRESS chain is closed (catch-all DROP present)"; else bad "closed posture did not install the catch-all DROP"; fi
# The worker enrolled again under the purged name is in the same standing
# room and reads nothing said there before the purge.
if [ -n "$chat_room_id" ] && [ -n "$chat_before_purge" ]; then
  out=$(jail_call worker /chat/rooms '{}' 200000 2>&1)
  if [[ "$out" == "200 "* ]] && [ "$(json_eval "$(body_of "$out")" '"'"$chat_room_id"'" in [r["room_id"] for r in d["rooms"]]')" = "True" ]; then
    out=$(jail_call worker /chat/history '{"room":"'"$chat_room_id"'"}' 200000 2>&1)
    if [[ "$out" == "200 "* ]] && [ "$(json_eval "$(body_of "$out")" '"'"$chat_before_purge"'" not in [m["id"] for m in d["messages"]]')" = "True" ]; then
      ok "the worker enrolled again under the purged name reads nothing from before the purge"
    else
      bad "the worker enrolled again reads the room from before the purge: $(printf '%s' "$out" | cut -c1-200)"
    fi
  else
    bad "the worker enrolled again is not in its room with the manager: $(printf '%s' "$out" | cut -c1-200)"
  fi
fi
if egress_one_reject_in_guest; then ok "LEVER_EGRESS rejects only the metadata /32 (closed egress)"; else bad "LEVER_EGRESS REJECT rules are not exactly the metadata /32 (closed egress)"; fi
say "no route from a container to the guest's loopback (closed egress)"
loopback_unreachable closed

# 4. Idempotent closed re-apply: re-run the gate without tearing down,
#    against the running broker and the live closed chain. ApplyEgress must
#    skip the flush/rebuild, the chain must stay closed throughout, and the
#    checks must still pass.
say "idempotent closed re-apply (egress must stay closed; I2)"
egress_closed_in_guest && echo "  pre: chain closed" || bad "pre-condition: chain not closed before re-apply"
stop_broker
if run_acceptance; then ok "acceptance PASSED on closed re-apply (idempotent)"; else bad "acceptance FAILED on closed re-apply"; fi
if egress_closed_in_guest; then ok "LEVER_EGRESS still closed after re-apply (egress never reopened)"; else bad "egress chain not closed after re-apply"; fi

# 5. Log lines: every line the broker and its tool wrote, across all three
#    bring-ups, has lever's one shape, and the dummy API key appears in none.
say "log lines: one shape, no credential"
logline_re='^time=[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z level=(DEBUG|INFO|WARN|ERROR) msg=.* component=[a-z0-9-]+( |$)'
st="$INST/.lever-state"
key="$(cat "$INST/console-api-key")"
for f in "$st/broker.out.log" "$st/broker.log" "$st"/tool-logs/*.log; do
  [ -f "$f" ] || { bad "no ${f#$WORK/}"; continue; }
  odd="$(grep -vE "$logline_re" "$f" | grep -c .)"
  if [ "$odd" = "0" ]; then
    ok "$(grep -c . "$f") lines in lever's log shape: ${f#$WORK/}"
  else
    bad "$odd lines not in lever's log shape: ${f#$WORK/}"
    grep -vE "$logline_re" "$f" | grep . | head -n 5 | mask_secrets | sed 's/^/      | /'
  fi
  if grep -qF "$key" "$f"; then bad "the API key appears in ${f#$WORK/}"; fi
done

# 5b. Tree backup: the guest writes hostile names and objects into the tree,
#     `lever stop` snapshots it with the VM off, the host then damages the
#     tree, and diff, log, restore and verify must tell the truth without
#     following anything out of the tree.
say "tree backup: stop snapshot, host damage, diff, log, restore, verify"
printf 'tree_backup: {enabled: true}\n' >> "$INST/lever.yaml"
TREE="$INST/workspace"
guest_tree_out=$(limactl shell "$MACHINE" -- sh -s <<'SH' 2>&1
set -u
cd /lever || exit 1
mkdir -p docs sub/x/.lever
printf 'alpha\nbeta\n' > docs/a.md
printf 'odd name\n' > "$(printf 'odd\377name')"
ln -s /etc/passwd evil
printf 'not a ticket\n' > sub/x/.lever/secret
mkfifo pipe 2>/dev/null && echo fifo=yes || echo fifo=no
printf 'hidden\n' > locked && chmod 000 locked
echo state=$(find /lever -name .lever-state | wc -l)
SH
)
printf '%s\n' "$guest_tree_out" | sed 's/^/      | /'
if printf '%s\n' "$guest_tree_out" | grep -q '^state=0$'; then ok "no .lever-state visible in the guest's tree"; else bad "the guest sees a .lever-state in the tree"; fi
if ( cd "$INST" && "$LEVER" tree path ) >/dev/null 2>&1; then ok "lever tree path: the state directory is outside the tree by identity"; else bad "lever tree path refused the placement"; fi
mkdir -p "$WORK/orig"
cp "$TREE/docs/a.md" "$WORK/orig/a.md"; cp "$TREE/sub/x/.lever/secret" "$WORK/orig/secret"
stopout="$WORK/stop.out"
( cd "$INST" && "$LEVER" stop ) > "$stopout" 2>&1; src=$?
sed 's/^/      | /' "$stopout" | mask_secrets
if [ "$src" = "0" ] && grep -q '^tree snapshot [0-9TZ-]*: complete' "$stopout"; then ok "lever stop took a complete tree snapshot"; else bad "lever stop (exit $src) printed no complete tree snapshot line"; fi
listout="$( cd "$INST" && "$LEVER" tree list 2>&1 )"
printf '%s\n' "$listout" | sed 's/^/      | /'
if [ "$(printf '%s\n' "$listout" | grep -c ' stop  *vm-off  *complete')" = "1" ]; then ok "one stop, vm-off snapshot listed"; else bad "tree list does not show exactly one vm-off stop snapshot"; fi
rm -f "$TREE/docs/a.md"
rm -rf "$TREE/sub" && ln -s "$HOME" "$TREE/sub"
( cd "$INST" && "$LEVER" tree snapshot ) > "$WORK/snap.out" 2>&1; snrc=$?
sed 's/^/      | /' "$WORK/snap.out"
if [ "$snrc" = "0" ]; then ok "lever tree snapshot exit 0 (an unreadable file does not make it incomplete)"; else bad "lever tree snapshot exit $snrc"; fi
diffout="$( cd "$INST" && "$LEVER" tree diff latest~1 2>&1 )"
printf '%s\n' "$diffout" | head -n 40 | sed 's/^/      | /'
printf '%s\n' "$diffout" | grep -q '^D docs/a.md' && ok "diff: D docs/a.md" || bad "diff: no D docs/a.md"
printf '%s\n' "$diffout" | grep -q '^T sub' && ok "diff: T sub" || bad "diff: no T sub"
printf '%s\n' "$diffout" | grep -qF '"odd\xffname"' && bad "diff shows the unchanged \\xff name" || ok "diff: the unchanged \\xff name is not reported"
printf '%s\n' "$diffout" | grep -qE '^[AMLP?] sub/' && bad "diff reports entries below the sub link (content from \$HOME?)" || ok "diff: nothing below the sub link (no \$HOME content)"
lsout="$( cd "$INST" && "$LEVER" tree ls latest~1 2>&1 )"
printf '%s\n' "$lsout" | grep -qF '"odd\xffname"' && ok "ls: the \\xff name is quoted" || bad "ls: the \\xff name is not quoted as \"odd\\xffname\""
logout="$( cd "$INST" && "$LEVER" tree log -- docs/a.md 2>&1 )"
printf '%s\n' "$logout" | sed 's/^/      | /'
printf '%s\n' "$logout" | grep -q '  D  absent' && ok "log -- docs/a.md shows the deletion" || bad "log -- docs/a.md does not show the deletion"
restout="$WORK/restore.out"
( cd "$INST" && "$LEVER" tree restore latest~1 --to "$WORK/restored" ) > "$restout" 2>&1; rrc=$?
sed 's/^/      | /' "$restout"
R="$WORK/restored"
[ "$rrc" != "0" ] && ok "restore exits non-zero (the unreadable entry)" || bad "restore exit 0 despite an unreadable entry"
cmp -s "$R/docs/a.md" "$WORK/orig/a.md" && ok "restored docs/a.md matches" || bad "restored docs/a.md differs"
cmp -s "$R/sub/x/.lever/secret" "$WORK/orig/secret" && ok "restored sub/x/.lever/secret matches" || bad "restored sub/x/.lever/secret differs"
[ -e "$R/evil" ] || [ -L "$R/evil" ] && bad "the evil link was created" || ok "the evil link was not created"
grep -q 'evil' "$restout" && ok "the evil link is reported" || bad "the evil link is not reported"
[ -p "$R/pipe" ] && bad "a FIFO was restored" || ok "no FIFO restored"
grep -q 'locked' "$restout" && ok "the unreadable entry is reported" || bad "the unreadable entry is not reported"
[ -e "$R.lever-partial" ] && bad "a .lever-partial was left behind" || ok "no .lever-partial left behind"
( cd "$INST" && "$LEVER" tree verify ) > "$WORK/verify.out" 2>&1 && ok "lever tree verify passes" || { bad "lever tree verify failed"; sed 's/^/      | /' "$WORK/verify.out"; }
rm -f "$TREE/sub"

say "teardown"
pkill -f "lever broker serve.*$INST" 2>/dev/null
if ( cd "$INST" && "$LEVER" down ); then
  if limactl list --format '{{.Name}} {{.Status}}' | grep -q "^$MACHINE "; then
    bad "VM $MACHINE still present after lever down"
  else
    ok "VM torn down"
  fi
  ntree="$( cd "$INST" && "$LEVER" tree list 2>/dev/null | grep -c '^[0-9]\{8\}T' )"
  [ "$ntree" = "3" ] && ok "lever down added a destroy snapshot (3 listed)" || bad "tree list shows $ntree snapshots after lever down, want 3"
else
  bad "lever down failed"
fi

end_phase; phase_name=""
say "result"
printf 'phase times:\n%s' "$phase_times"
if [ "$fail" = "0" ]; then echo "lima e2e: PASS"; else echo "lima e2e: FAIL"; fi
exit "$fail"
