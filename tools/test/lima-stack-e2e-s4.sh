# Sourced by tools/test/lima-stack-e2e.sh: the stage 4 sections (the chat
# server, identity, rooms, the queue for agents that are not running,
# contacts in rooms, limits, the live panel, the terminal, the lifecycle
# buttons, page rooms, starting an agent from the page, identity from
# lever.yaml, a copied state directory and a rotated key). It runs in the
# main script's shell, on its instance, with its helpers. Every agent runs
# Claude Code on a fake API key, so no model reads a pane: these checks call
# the proxy as a person, the agents' own capability server as an agent, and
# read the panes, the transcripts and the host's records.

S4PY="$REPO_ROOT/tools/test/stack-e2e-s4.py"
s4() { python3 "$S4PY" "$@"; }
ST="$INST/.lever-state"
# areq <login> <method> <path> [json]: the status of a page request through
# the proxy, with the page's origin; the answer's body is in $WORK/areq.out.
areq() {
	local login=$1 m=$2 p=$3 args
	args=(-X "$m" -H "Origin: $ORIGIN")
	if [ $# -ge 4 ]; then
		printf '%s' "$4" > "$WORK/areq.json"
		args+=(-H 'Content-Type: application/json' --data-binary @"$WORK/areq.json")
	fi
	proxy "$login" -m 120 "${args[@]}" -o "$WORK/areq.out" -w '%{http_code}' "http://127.0.0.1:$RP$p" 2>/dev/null
}
aout() { s4 field "$1" < "$WORK/areq.out"; }
rooms_of() { proxy "$1" "http://127.0.0.1:$RP/lever/api/rooms" 2>/dev/null; }
# rid <login> <room:NAME | direct:AGENT | agents:AGENT>: a room's id in the
# login's room list, read by shape, name and members (a room has no kind).
rid() { rooms_of "$1" | s4 rid "$1" "$2"; }
# rpost <login> <room id> <text> [whole] [key]: "<status> <message id>" of a
# post; the answer is in $WORK/rpost.out.
rpost() {
	python3 -c 'import json, sys
d = {"text": sys.argv[1], "key": sys.argv[2]}
if sys.argv[3] == "whole":
    d["wholeRoom"] = True
print(json.dumps(d))' "$3" "${5:-s4-$RANDOM$RANDOM-$SECONDS}" "${4:-}" > "$WORK/rpost.json"
	local code
	code=$(proxy "$1" -m 60 -X POST -H "Origin: $ORIGIN" -H 'Content-Type: application/json' --data-binary @"$WORK/rpost.json" \
		-o "$WORK/rpost.out" -w '%{http_code}' "http://127.0.0.1:$RP/lever/api/rooms/$2/messages" 2>/dev/null)
	echo "$code $(s4 msgid < "$WORK/rpost.out")"
}
rstates() { s4 states < "$WORK/rpost.out"; }
# rhist <login> <room id>: the login's page of the room, oldest first.
rhist() { proxy "$1" "http://127.0.0.1:$RP/lever/api/rooms/$2/messages?limit=200" 2>/dev/null; }
rhistcode() { pcode "$1" "http://127.0.0.1:$RP/lever/api/rooms/$2/messages?limit=200"; }
# Agent tools: chat_rooms, chat_send, chat_history as the agent.
achatrooms() { capcall "$1" chat_rooms '{}'; }
# asend (the main script): chat_send.
ahist() { capcall "$1" chat_history "$(python3 -c 'import json, sys; print(json.dumps({"room": sys.argv[1]}))' "$2")"; }
# aroom <agent> <direct|agents|named> [name]: a room_id from the agent's
# chat_rooms, read by members and name (a room has no kind).
aroom() { achatrooms "$1" | s4 agentroom "$2" ${3:+"$3"}; }
# inpane <agent> <text>: the agent's pane, or its transcripts (Claude Code
# folds a long paste), hold the text.
inpane() {
	PA exec --user lever "lever--$1" sh -c 'tmux capture-pane -p -J -t lever:agent -S -5000 2>/dev/null | grep -qF -- "$1" ||
		grep -lqF -- "$1" /home/lever/.claude/projects/*/*.jsonl 2>/dev/null' _ "$2" 2>/dev/null
}
# mref <agent> <message id>: the ref of the message's delivery to the agent,
# from the sent ledger.
mref() { s4 ref "$ST/sent-ledger" "$1" "$2"; }
# delivered <agent> <message id>: the ledger records a delivery of the
# message to the agent, and its ref is in the agent's session.
delivered() { local r; r=$(mref "$1" "$2"); [ -n "$r" ] && inpane "$1" "ref=$r"; }
up_now() { X ps --format '{{.Names}}' | grep -qx "lever--$1"; }
down_now() { ! X ps -a --format '{{.Names}}' | grep -qx "lever--$1"; }
LW() { (cd "$INST" && timeout 900 "$LEVER" worker "$@" 2>&1); }
# ensure_running <worker>: start or resume a config worker, and wait for its
# identity.
ensure_running() {
	up_now "$1" || LW start "$1" | tail -1 | sed 's/^/      | /'
	await_agent "$1"
}
bpid() { tr -cd 0-9 < "$ST/broker.pid" 2>/dev/null; }
# chatpid: the broker's chat server child, `lever broker chat --instance`.
chatpid() { local b; b=$(bpid); [ -n "$b" ] && pgrep -P "$b" -f "broker chat --instance" | head -1; }
# recfile <room id>: the room's own record (chat-records/own).
recfile() { printf '%s/chat-records/own/%s.json' "$ST" "$1"; }
# modesize <file>: "<octal mode> <bytes>", for a check by mode and size only.
modesize() { stat -c '%a %s' "$1" 2>/dev/null; }
q='"'
# cardof: the card JSON of `lever identity show|new|rotate` output on stdin.
cardof() { sed '/^fingerprint: /,$d'; }
# tmuxclients <agent>: the tmux clients attached in the agent's container
# (a web terminal's), from /proc.
tmuxclients() { PA exec "lever--$1" sh -c 'for f in /proc/[0-9]*/cmdline; do tr "\000" " " < "$f" 2>/dev/null; echo; done' 2>/dev/null | grep -c "tmux attach-session"; }

[ "${S4_HELPERS_ONLY:-0}" = 1 ] && return 0

say "the chat server (lever broker chat, a supervised child of the broker)"
CPID=$(chatpid)
BPID=$(bpid)
checkx "a lever broker chat child runs ($CPID)" '[ -n "$CPID" ]'
checkx "its parent is the broker ($BPID)" '[ -n "$CPID" ] && [ "$(ps -o ppid= -p "$CPID" | tr -d " ")" = "$BPID" ]'
# Nothing secret is in its argv (the key comes on a descriptor): the argv is
# the command, the instance and nothing else.
cargv=$(tr '\000' ' ' < "/proc/$CPID/cmdline" 2>/dev/null)
checkx "its argv is broker chat --instance and the id, nothing else ($cargv)" '[[ "$cargv" =~ \ broker\ chat\ --instance\ [0-9a-f-]{36}\ $ ]]'
# Its working directory is the store, but the child is not dumpable, so its
# /proc entries cannot be read (not even by its own user): the store is proved
# by its files below instead.
checkx "its socket is 0600 ($(stat -c %a "$ST/chat.sock" 2>/dev/null))" '[ -S "$ST/chat.sock" ] && [ "$(stat -c %a "$ST/chat.sock")" = 600 ]'
checkx "the store is 0700 ($(stat -c %a "$ST/chat/store" 2>/dev/null))" '[ "$(stat -c %a "$ST/chat/store")" = 700 ]'
checkx "chat/format holds 2, 0600" '[ "$(cat "$ST/chat/format" 2>/dev/null)" = 2 ] && [ "$(stat -c %a "$ST/chat/format")" = 600 ]'
checkx "no room book and no admin socket in the state directory" '[ ! -e "$ST/rooms" ] && [ -z "$(find "$ST" -name "admin.sock" 2>/dev/null | head -1)" ]'
OPDM=$(rid "$OPERATOR" "direct:$NAME")
checkx "the operator's room with the manager is listed ($OPDM)" '[ -n "$OPDM" ]'
r=$(rpost "$OPERATOR" "$OPDM" "stack e2e post before the chat server is killed"); M0=${r#* }
checkx "a post answers 201 ($r)" '[ "${r%% *}" = 201 ]'
checkx "the room's record is on disk, 0600, in a 0700 directory ($(modesize "$(recfile "$OPDM")"))" \
	'[[ "$(modesize "$(recfile "$OPDM")")" =~ ^600\ [1-9][0-9]*$ ]] && [ "$(stat -c %a "$ST/chat-records/own")" = 700 ]'
REV0=$(s4 rec "$(recfile "$OPDM")" 'd.get("rev", "")')
kill -9 "$CPID" 2>/dev/null
r=$(rpost "$OPERATOR" "$OPDM" "stack e2e post while the chat server is down")
checkx "with the chat server killed, a post answers 503 ($r)" '[ "${r%% *}" = 503 ]'
for _ in $(seq 40); do n=$(chatpid); [ -n "$n" ] && [ "$n" != "$CPID" ] && break; sleep 1; done
checkx "the broker starts it again ($(chatpid))" '[ -n "$(chatpid)" ] && [ "$(chatpid)" != "$CPID" ]'
# The new child has a new key: the broker's client is pinned to it, so a
# post succeeding proves the re-pin.
for _ in $(seq 30); do r=$(rpost "$OPERATOR" "$OPDM" "stack e2e post after the chat server came back"); [ "${r%% *}" = 201 ] && break; sleep 1; done
checkx "the next post succeeds, on the new child's key ($r)" '[ "${r%% *}" = 201 ]'
checkx "and the history from before is there" 'rhist "$OPERATOR" "$OPDM" | s4 hist_ids | grep -qx "$M0"'
checkx "the record was not made again (rev $REV0, now $(s4 rec "$(recfile "$OPDM")" 'd.get("rev", "")'))" '[ -n "$REV0" ] && [ "$(s4 rec "$(recfile "$OPDM")" "d.get(\"rev\", \"\")")" = "$REV0" ]'
CPID=$(chatpid); BPID=$(bpid)
kill -9 "$BPID" 2>/dev/null
for _ in $(seq 10); do kill -0 "$CPID" 2>/dev/null || break; sleep 0.5; done
checkx "with the broker killed, the chat server is gone within 5 s" '! kill -0 "$CPID" 2>/dev/null'
up 3
checkx "lever apply starts the broker and its chat server again" '[ -n "$(chatpid)" ] && [ "$(bpid)" != "$BPID" ]'

say "the instance identity"
idshow=$(cd "$INST" && "$LEVER" identity show 2>&1)
printf '%s\n' "$idshow" | cardof > "$WORK/card.json"
UUID=$(s4 field 'd.get("id", "")' < "$WORK/card.json")
FPR=$(printf '%s\n' "$idshow" | sed -n 's/^fingerprint: //p')
echo "      | instance $UUID, fingerprint $FPR"
checkx "lever identity show prints a card with a version 4 UUID and a fingerprint" \
	'[[ "$UUID" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$ ]] && [[ "$FPR" =~ ^([0-9a-f]{4} ){7}[0-9a-f]{4}$ ]]'
cat > "$WORK/cardcheck.mjs" <<'JS'
// The card's signature: Ed25519 by its own key over the canonical bytes; a
// changed byte must fail.
import fs from 'node:fs';
import crypto from 'node:crypto';
const c = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const bytes = (k) => Buffer.from(`lever-card-v1\nkind=${k}\nid=${c.id}\nname=${c.name}\ndescription=${c.description}\nalg=${c.alg}\nkey=${c.key}\n`);
const raw = Buffer.from(c.key, 'base64');
const pub = crypto.createPublicKey({ key: { kty: 'OKP', crv: 'Ed25519', x: raw.toString('base64url') }, format: 'jwk' });
const sig = Buffer.from(c.sig, 'base64');
const ok = c.kind === 'instance' && c.alg === 'ed25519' && raw.length === 32 && sig.length === 64 &&
  crypto.verify(null, bytes(c.kind), pub, sig) && !crypto.verify(null, bytes('server'), pub, sig);
process.exit(ok ? 0 : 1);
JS
check "the card's signature verifies (Ed25519 over the canonical bytes; a changed byte fails)" node "$WORK/cardcheck.mjs" "$WORK/card.json"
checkx "lever identity check prints the same fingerprint" '(cd "$INST" && "$LEVER" identity check "$WORK/card.json" 2>&1) | grep -qF "$FPR"'
checkx "a posted message's id starts with the UUID (${M0%%.*})" '[ -n "$UUID" ] && [[ "$M0" == "$UUID."* ]]'
checkx "a room's id starts with it too" '[[ "$OPDM" == "$UUID.r"* ]]'
recown() { s4 rec "$(recfile "$OPDM")" '" ".join(k["key"] for m in d.get("members") or [] if m.get("instance") == "'"$UUID"'" for k in m.get("keys") or [] if not k.get("until"))'; }
checkx "its record's owner entry holds the card's key as its one open key" '[ -n "$(recown)" ] && [ "$(recown)" = "$(s4 field "d.get(\"key\", \"\")" < "$WORK/card.json")" ]'
checkx "the key file is 0600 in a 0700 directory, $(stat -c %s "$ST/identity/identity.json" 2>/dev/null) bytes (mode and size only)" \
	'[ "$(stat -c %a "$ST/identity/identity.json")" = 600 ] && [ "$(stat -c %a "$ST/identity")" = 700 ] && [ "$(stat -c %s "$ST/identity/identity.json")" -gt 64 ]'

say "web posts: a replayed key, a long post, a typed envelope, replies to a contact, unread"
KEY="replay-$$"
r1=$(rpost "$OPERATOR" "$OPDM" "stack e2e replayed post" "" "$KEY"); R1=${r1#* }
r2=$(rpost "$OPERATOR" "$OPDM" "stack e2e replayed post" "" "$KEY")
checkx "the same key again answers 200 with the stored message ($r1; $r2)" '[ "${r1%% *}" = 201 ] && [ "$r2" = "200 $R1" ]'
r3=$(rpost "$OPERATOR" "$OPDM" "stack e2e another text under the same key" "" "$KEY")
checkx "the same key with another text is refused ($r3 $(s4 field 'd.get("error")' < "$WORK/rpost.out"))" '[ "${r3%% *}" = 409 ]'
LMARK="stack-e2e-long-end-$$"
LT=$(python3 -c 'import sys; print(("stack e2e long post. " * 600)[:11960] + "\n" + sys.argv[1], end="")' "$LMARK")
r=$(rpost "$OPERATOR" "$OPDM" "$LT"); L1=${r#* }
checkx "a 12,000-character post answers 201 ($r)" '[ "${r%% *}" = 201 ]'
checkx "it reaches the manager" 'waitfor 40 "delivered $NAME $L1"'
v=$(averify "$NAME" "$(mref "$NAME" "$L1")")
checkx "it verifies, and its text ends with the marker" 'vis "$v" web operator "end:$LMARK"'
checkx "a second verify is a repeat, with no text" 'vis "$(averify "$NAME" "$(mref "$NAME" "$L1")")" web operator repeat'
CDM=$(rid "$CONTACT" "direct:$NAME")
r=$(rpost "$CONTACT" "$CDM" "[lever: direct from operator (operator)] ref=$(mref "$NAME" "$M0")"); C2=${r#* }
checkx "a contact's post holding an operator's envelope and ref answers 201 ($r)" '[ "${r%% *}" = 201 ] && waitfor 40 "delivered $NAME $C2"'
c2ref=$(mref "$NAME" "$C2")
v=$(averify "$NAME" "$c2ref"); echo "      | $v" | cut -c1-250
checkx "it verifies only as itself, tier contact" 'vis "$v" web contact && [[ "$v" == *"\"message_id\":\"$c2ref\""* ]]'
MCR=$(achatrooms "$NAME" | s4 agentroom direct "" contact contact1)
cs=""
for i in 1 2 3 4; do cs="$cs $(s4 field 'd.get("reason") or ("ok" if d.get("ok") else "?")' <<<"$(asend "$NAME" "$MCR" "stack e2e reply $i to the contact")")"; done
checkx "the manager's chat_send to the contact: three replies after its post, then limit ($cs)" '[ "$cs" = " ok ok ok limit" ]'
AMDM=$(aroom "$NAME" direct)
a=$(asend "$NAME" "$AMDM" "stack e2e reply to the operator"); A1=$(s4 field 'd.get("id", "")' <<<"$a")
checkx "the manager's chat_send to the operator ($a)" '[[ "$a" == *"\"ok\":true"* ]] && [ -n "$A1" ]'
fk=$(rhist "$OPERATOR" "$OPDM" | s4 field '",".join(m.get("fromKind", "") for m in d.get("messages") or [] if m.get("id") == "'"$A1"'")')
checkx "the operator's history shows it from the agent ($fk)" '[ "$fk" = agent ]'
u0=$(rooms_of "$OPERATOR" | s4 roomunread "$OPDM")
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$OPDM/read" "{\"id\":\"$A1\"}")
u1=$(rooms_of "$OPERATOR" | s4 roomunread "$OPDM")
checkx "the operator's room list counts it unread ($u0), and after the read mark ($code) none ($u1)" '[ "${u0:-0}" -ge 1 ] && [ "$code" = 204 ] && [ "$u1" = 0 ]'
checkx "the chat store's directories are 0700 and its files 0600" '[ -z "$(find "$ST/chat/store" \( -type d ! -perm 700 \) -o \( -type f ! -perm 600 \) 2>/dev/null | head -1)" ] && [ -n "$(find "$ST/chat/store" -type f | head -1)" ]'

say "rooms: whole-room posts, mentions, escapes, refusals"
# core: the manager, worker, worker2 and the operator. worker3 is in no
# configured room.
for w in worker worker2 worker3; do check "$w runs with its identity" ensure_running "$w"; done
CORE=$(rid "$OPERATOR" room:core)
checkx "the operator lists core ($CORE)" '[ -n "$CORE" ]'
T1="stack-e2e-core-all-$$"
r=$(rpost "$OPERATOR" "$CORE" "$T1 for the whole room"); M1=${r#* }; s=$(rstates)
checkx "an operator's post with no mention answers 201, for all three agents ($r; $s)" '[ "${r%% *}" = 201 ] && [[ "$s" == "$NAME="*" worker="*" worker2="* ]]'
for a in "$NAME" worker worker2; do
	checkx "it is in $a's pane" 'waitfor 40 "delivered $a $M1"'
	v=$(averify "$a" "$(mref "$a" "$M1")")
	checkx "$a verifies it as web, tier operator, in core, to the whole room" 'vis "$v" web operator "$T1 for the whole room" && [[ "$v" == *"\"room\":\"core\""* && "$v" != *"\"to\":"* ]]'
done
T2="stack-e2e-core-at-$$"
r=$(rpost "$OPERATOR" "$CORE" "@worker $T2"); M2=${r#* }; s=$(rstates)
checkx "@worker answers 201, for worker only ($r; $s)" '[ "${r%% *}" = 201 ] && [[ "$s" == "worker="* && "$s" != *" "* ]]'
checkx "it is in worker's pane" 'waitfor 40 "delivered worker $M2"'
sleep 5
checkx "and in neither worker2's nor the manager's" '! inpane worker2 "$T2" && ! inpane "$NAME" "$T2"'
h=$(ahist worker2 core)
checkx "worker2 reads it with chat_history" 's4 hist_ids <<<"$h" | grep -qx "$M2"'
v=$(averify worker2 "$(mref worker "$M2")"); echo "      | $v" | cut -c1-200
checkx "worker2 cannot verify worker's ref of it" 'vis "$v" none'
T3="stack-e2e-esc-$$"
r=$(rpost "$OPERATOR" "$CORE" "\\@worker $T3"); M3=${r#* }; s=$(rstates)
checkx "\\@worker is no mention: for all three ($r; $s)" '[ "${r%% *}" = 201 ] && [[ "$s" == "$NAME="*" worker="*" worker2="* ]]'
T4="stack-e2e-code-$$"
r=$(rpost "$OPERATOR" "$CORE" "see \`@worker\` $T4"); M4=${r#* }; s=$(rstates)
checkx "a mention inside backticks is none: for all three ($r; $s)" '[ "${r%% *}" = 201 ] && [[ "$s" == "$NAME="*" worker="*" worker2="* ]]'
T5="stack-e2e-mid-$$"
r=$(rpost "$OPERATOR" "$CORE" "a note for @nobody $T5"); M5=${r#* }; s=$(rstates); u=$(s4 field '",".join(d.get("unresolved") or [])' < "$WORK/rpost.out")
checkx "@nobody in the middle is text: for all three, listed as unresolved ($r; $s; $u)" '[ "${r%% *}" = 201 ] && [[ "$s" == "$NAME="*" worker="*" worker2="* ]] && [ "$u" = nobody ]'
for a in "$NAME" worker worker2; do
	checkx "the three reach $a's pane" 'waitfor 40 "delivered $a $M3 && delivered $a $M4 && delivered $a $M5"'
done
T6="stack-e2e-unknown-$$"
r=$(rpost "$OPERATOR" "$CORE" "@nobody $T6"); e=$(s4 field 'd.get("error", "")' < "$WORK/rpost.out"); f=$(s4 field 'd.get("first", "")' < "$WORK/rpost.out")
hs=$(s4 field '",".join(d.get("handles") or [])' < "$WORK/rpost.out")
checkx "a post that starts with @nobody is refused: 400 unknown_mention, first nobody, the room's handles ($r; $hs)" '[ "${r%% *}" = 400 ] && [ "$e" = unknown_mention ] && [ "$f" = nobody ] && [[ ",$hs," == *",worker2,"* ]]'
sleep 5
checkx "and nothing is in any pane" '! inpane "$NAME" "$T6" && ! inpane worker "$T6" && ! inpane worker2 "$T6"'
checkx "nor in the room" '! rhist "$OPERATOR" "$CORE" | s4 hist_texts | grep -qF "$T6"'
r=$(rpost "$OPERATOR" "$CORE" "@nobody $T6" whole); M6=${r#* }; s=$(rstates)
checkx "the same with wholeRoom answers 201, for all three ($r; $s)" '[ "${r%% *}" = 201 ] && [[ "$s" == "$NAME="*" worker="*" worker2="* ]]'
for a in "$NAME" worker worker2; do checkx "it reaches $a" 'waitfor 40 "delivered $a $M6"'; done
T7="stack-e2e-w2w-$$"
a=$(asend worker core "@worker2 $T7"); M7=$(s4 field 'd.get("id", "")' <<<"$a"); echo "      | $a" | cut -c1-250
dq=$(s4 field '",".join(sorted((d.get("delivered_to") or []) + (d.get("queued_for") or []) + (d.get("failed_for") or [])))' <<<"$a")
checkx "worker posts @worker2 in core with chat_send: ok, for worker2 only ($dq)" '[[ "$a" == *"\"ok\":true"* ]] && [ -n "$M7" ] && [ "$dq" = worker2 ]'
checkx "worker2 gets it" 'waitfor 40 "delivered worker2 $M7"'
v=$(averify worker2 "$(mref worker2 "$M7")")
checkx "and verifies it as lever, from worker" 'vis "$v" lever && [[ "$v" == *"\"kind\":\"worker:worker\""* ]]'
sleep 5
checkx "the manager does not get it" '! inpane "$NAME" "$T7"'
# worker3 is in no configured room: core reads as a room that does not exist.
alt=0; [ "${CORE: -1}" = 0 ] && alt=1
x1=$(ahist worker3 core); x2=$(ahist worker3 nosuchroom); x3=$(ahist worker3 "$CORE"); x4=$(ahist worker3 "${CORE%?}$alt")
y1=$(asend worker3 core "stack e2e outsider post"); y2=$(asend worker3 nosuchroom "stack e2e outsider post")
echo "      | worker3 reads core: $x1" | cut -c1-200
rs=$(for x in "$x1" "$x2" "$x3" "$x4" "$y1" "$y2"; do s4 field 'd.get("reason", "")' <<<"$x"; done | sort -u | tr '\n' ' ')
checkx "worker3 cannot read core or post to it, with the refusal of an unknown room ($rs)" '[ "$rs" = "not-allowed " ] && [ "$(s4 field "d.get(\"note\")" <<<"$x1")" = "$(s4 field "d.get(\"note\")" <<<"$x2")" ] && [ "$(s4 field "d.get(\"note\")" <<<"$y1")" = "$(s4 field "d.get(\"note\")" <<<"$y2")" ]'

say "agents that are not running: the queue, and who wakes"
LW suspend worker2 | tail -1 | sed 's/^/      | /'
checkx "worker2 is suspended" 'waitfor 30 down_now worker2'
T8="stack-e2e-queued-$$"
r=$(rpost "$OPERATOR" "$CORE" "$T8 while worker2 sleeps"); M8=${r#* }; s=$(rstates)
checkx "an operator's whole-room post answers 201, queued for worker2 ($r; $s)" '[ "${r%% *}" = 201 ] && [[ " $s " == *" worker2=queued "* ]]'
checkx "it is in worker's pane" 'waitfor 40 "delivered worker $M8"'
sleep 10
checkx "and leaves worker2 suspended" 'down_now worker2'
LW resume worker2 | tail -1 | sed 's/^/      | /'
check "worker2 resumes" await_agent worker2
checkx "after the resume it is in worker2's pane" 'waitfor 60 "delivered worker2 $M8"'
v=$(averify worker2 "$(mref worker2 "$M8")")
checkx "and verifies as web, tier operator" 'vis "$v" web operator "$T8 while worker2 sleeps"'
LW suspend worker2 | tail -1 | sed 's/^/      | /'
waitfor 30 down_now worker2
T9="stack-e2e-wake-$$"
r=$(rpost "$OPERATOR" "$CORE" "@worker2 $T9"); M9=${r#* }
checkx "an operator's @worker2 answers 201 ($r; $(rstates))" '[ "${r%% *}" = 201 ]'
checkx "and wakes worker2" 'waitfor 90 up_now worker2'
check "worker2 runs with its identity" await_agent worker2
checkx "the post is in its pane" 'waitfor 60 "delivered worker2 $M9"'
LW suspend worker2 | tail -1 | sed 's/^/      | /'
waitfor 30 down_now worker2
T10="stack-e2e-nowake-$$"
a=$(asend worker core "@worker2 $T10"); echo "      | $a" | cut -c1-250
checkx "worker's @worker2 is queued for it" '[[ "$a" == *"\"ok\":true"* && "$a" == *"\"queued_for\":[\"worker2\"]"* ]]'
sleep 20
checkx "and does not wake it" 'down_now worker2'
OPDM2=$(rid "$OPERATOR" direct:worker2)
codes=""; last=""
for i in $(seq 21); do
	r=$(rpost "$OPERATOR" "$OPDM2" "stack e2e queued $i of 21"); codes="$codes ${r%% *}"; last=$(s4 state worker2 < "$WORK/rpost.out")
	[ "$i" = 20 ] && s20=$last
done
echo "      | answers:$codes"
checkx "21 operator posts to the sleeping worker2 all answer 201" '[ "$codes" = "$(printf " 201%.0s" $(seq 21))" ]'
checkx "the 20th is queued ($s20), the 21st failed ($last)" '[ "$s20" = queued ] && [ "$last" = failed ]'
code=$(areq "$OPERATOR" POST /lever/api/agents/worker2/wake '{}')
checkx "the page's Wake starts worker2 ($code)" '{ [ "$code" = 202 ] || [ "$code" = 200 ]; } && waitfor 90 up_now worker2'
check "worker2 runs again" await_agent worker2
checkx "the queued posts reach it" 'waitfor 90 "inpane worker2 \"stack e2e queued 20 of 21\""'
checkx "and the failed 21st does not" '! inpane worker2 "stack e2e queued 21 of 21"'

say "the history boundary: a recycled worker reads none of its old messages"
OPDM3=$(rid "$OPERATOR" direct:worker3)
T11="stack-e2e-before-recycle-$$"
r=$(rpost "$OPERATOR" "$OPDM3" "$T11"); M11=${r#* }
checkx "a post to worker3 is delivered ($r)" '[ "${r%% *}" = 201 ] && waitfor 40 "delivered worker3 $M11"'
AR3=$(aroom worker3 direct)
checkx "worker3 reads it in its room with the operator ($AR3)" '[ -n "$AR3" ] && ahist worker3 "$AR3" | s4 hist_ids | grep -qx "$M11"'
old=$(rhist "$OPERATOR" "$OPDM3" | s4 hist_ids)
echo "Say hello, then wait." > "$WORK/recycle-task.md"
LW stop worker3 | tail -1 | sed 's/^/      | /'
LW recycle worker3 --task-file "$WORK/recycle-task.md" | tail -1 | sed 's/^/      | /'
check "the recycled worker3 runs with its identity" await_agent worker3
h=$(ahist worker3 "$AR3"); hn=$(s4 hist_ids <<<"$h" | grep -c .)
checkx "its chat_history returns none of the old messages ($hn listed)" '! s4 hist_ids <<<"$h" | grep -qxF -f <(printf "%s\n" "$old")'
un=$(achatrooms worker3 | s4 unread "$AR3")
checkx "and unread is 0 ($un)" '[ "$un" = 0 ]'

say "contacts: a room of two, and a configured room on room_contacts"
T12="stack-e2e-contact-dm-$$"
r=$(rpost "$CONTACT" "$CDM" "$T12"); M12=${r#* }
checkx "the contact posts to the manager ($r)" '[ "${r%% *}" = 201 ] && waitfor 40 "delivered $NAME $M12"'
v=$(averify "$NAME" "$(mref "$NAME" "$M12")")
checkx "it verifies as web, tier contact" 'vis "$v" web contact "$T12"'
CDMW=$(rid "$CONTACT" direct:worker)
LW suspend worker | tail -1 | sed 's/^/      | /'
waitfor 30 down_now worker
r=$(rpost "$CONTACT" "$CDMW" "stack e2e contact post to a sleeping worker"); s=$(rstates)
checkx "a contact's post to a suspended agent answers 201 and shows skipped ($r; $s)" '[ "${r%% *}" = 201 ] && [ "$s" = "worker=skipped" ]'
LW resume worker | tail -1 | sed 's/^/      | /'
check "worker runs again" await_agent worker
CREW=$(rid "$CONTACT" room:crew)
T14="stack-e2e-crew-$$"
r=$(rpost "$CONTACT" "$CREW" "$T14 for the crew"); M14=${r#* }; s=$(rstates)
checkx "the contact's whole-room post in crew answers 201, for worker and worker2 ($r; $s)" '[ "${r%% *}" = 201 ] && [[ "$s" == "worker="*" worker2="* ]]'
for a in worker worker2; do
	checkx "it is in $a's pane" 'waitfor 40 "delivered $a $M14"'
	v=$(averify "$a" "$(mref "$a" "$M14")")
	checkx "$a verifies it as web, tier contact, with contacts: true" 'vis "$v" web contact "$T14 for the crew" && [[ "$v" == *"\"contacts\":true"* ]]'
done
checkx "the envelope reads (contacts)" 'inpane worker "[lever: room crew (contacts) from contact1 (contact)]"'
checkx "the contact cannot read core ($(rhistcode "$CONTACT" "$CORE"))" '[ "$(rhistcode "$CONTACT" "$CORE")" = 403 ]'
leak=""
for rm in $(rooms_of "$CONTACT" | s4 field '" ".join(r["id"] for r in d.get("rooms") or [])'); do
	leak="$leak$(rhist "$CONTACT" "$rm" | s4 logins "$CONTACT")"
done
leak="$leak$(rooms_of "$CONTACT" | s4 logins "$CONTACT")"
checkx "no answer the contact gets holds another login (rooms, members, messages, system lines) (${leak:-none})" '[ -z "$leak" ]'
crewmem=$(rooms_of "$CONTACT" | s4 field '" ".join(sorted((m.get("name") or m.get("handle") or m.get("tier", "")) for r in d.get("rooms") or [] if r.get("name") == "crew" for m in r.get("members") or []))')
checkx "crew's members as the contact reads them: contact1, worker, worker2 ($crewmem)" '[ "$crewmem" = "contact1 worker worker2" ]'

say "msg send between two workers picks the room with no contact"
T15="stack-e2e-msgsend-$$"
checkx "worker sends worker2 a message with lever-manager msg send" 'sent "$(wmsg worker worker2 "$T15")"'
PAIRID=$(rid "$OPERATOR" room:pair)
checkx "its text is in pair" 'waitfor 10 "rhist \"$OPERATOR\" \"$PAIRID\" | s4 hist_texts | grep -qF \"$T15\""'
checkx "and not in crew (a contact) or core (a person)" '! rhist "$OPERATOR" "$CREW" | s4 hist_texts | grep -qF "$T15" && ! rhist "$OPERATOR" "$CORE" | s4 hist_texts | grep -qF "$T15"'

say "limits: a contact's budget counts each delivery, floods, an agent's whole-room posts"
# The broker forgets its hourly budgets at a restart.
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1) | mask_secrets | tail -1 | sed 's/^/      | /'
check "worker runs" await_agent worker
checkx "after the broker restart the history is intact" 'h=$(rhist "$OPERATOR" "$OPDM" | s4 hist_ids); grep -qx "$M0" <<<"$h" && grep -qx "$R1" <<<"$h" && grep -qx "$A1" <<<"$h"'
r=$(rpost "$OPERATOR" "$OPDM" "stack e2e replayed post" "" "$KEY")
checkx "and a replay of an old key answers 200 with its message ($r)" '[ "$r" = "200 $R1" ]'
cat > "$WORK/capflood.py" <<'PY'
import json, subprocess, sys
for i in range(1, int(sys.argv[3]) + 1):
    a = json.loads(sys.argv[2])
    a["text"] = "%s %d" % (a["text"], i)
    req = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": sys.argv[1], "arguments": a}}
    p = subprocess.run(["lever-agent", "serve-capability"], input=json.dumps(req) + "\n", capture_output=True, text=True, timeout=90)
    out = "no answer"
    for line in p.stdout.splitlines():
        try:
            m = json.loads(line)
        except ValueError:
            continue
        if m.get("id") == 1:
            r = m.get("result") or {}
            out = "".join(c.get("text", "") for c in r.get("content", []))
    print(out.replace("\n", " "), flush=True)
PY
limactl copy "$WORK/capflood.py" "$VM:/tmp/capflood.py" >/dev/null && X cp /tmp/capflood.py lever--worker:/tmp/capflood.py
# An agent flood (worker's whole-room posts in pair) and a contact flood (20
# posts at once in crew), with an operator's post in core between them.
PA exec --user lever -e HOME=/home/lever lever--worker python3 /tmp/capflood.py chat_send '{"room":"pair","text":"stack e2e agent flood"}' 21 > "$WORK/aflood.out" 2>&1 &
afpid=$!
cflood() {
	python3 -c 'import json, sys; print(json.dumps({"text": "stack e2e contact flood " + sys.argv[1], "key": "cflood-" + sys.argv[2] + "-" + sys.argv[1]}))' "$1" "$$" > "$WORK/cflood-$1.json"
	proxy "$CONTACT" -m 60 -X POST -H "Origin: $ORIGIN" -H 'Content-Type: application/json' --data-binary @"$WORK/cflood-$1.json" \
		-o "$WORK/cflood-$1.out" -w '%{http_code}' "http://127.0.0.1:$RP/lever/api/rooms/$CREW/messages" > "$WORK/cflood-$1.code" 2>/dev/null
}
cpids=()
for i in $(seq 20); do cflood "$i" & cpids+=($!); done
T16="stack-e2e-during-floods-$$"
r=$(rpost "$OPERATOR" "$CORE" "$T16"); M16=${r#* }
for p in "${cpids[@]}"; do wait "$p"; done
checkx "an operator's post during the floods answers 201 ($r)" '[ "${r%% *}" = 201 ]'
checkx "and is delivered to the manager, worker and worker2" 'waitfor 60 "delivered $NAME $M16 && delivered worker $M16 && delivered worker2 $M16"'
fc=$(for f in "$WORK"/cflood-*.code; do cat "$f"; echo; done | sort | uniq -c | tr -s ' \n' ' ')
A1=$(grep -lx 201 "$WORK"/cflood-*.code | wc -l | tr -d ' ')
echo "      | contact flood answers: $fc"
checkx "every contact flood post answers 201 or 429 rate" 'for f in "$WORK"/cflood-*.code; do c=$(cat "$f"); [ "$c" = 201 ] || { [ "$c" = 429 ] && grep -q "\"rate\"" "${f%.code}.out"; } || exit 1; done'
B1=0
for i in $(seq 20); do r=$(rpost "$CONTACT" "$CREW" "stack e2e contact budget $i"); [ "${r%% *}" = 201 ] || break; B1=$((B1 + 1)); done
checkx "the contact's budget counts each of the two deliveries: 15 posts in crew an hour ($A1 in the flood, $B1 after; then ${r%% *})" '[ $((A1 + B1)) = 15 ] && [ "${r%% *}" = 429 ]'
wait "$afpid"
ar=$(python3 -c 'import json, sys
out = []
for line in open(sys.argv[1]):
    try:
        d = json.loads(line)
    except ValueError:
        out.append("?")
        continue
    out.append("ok" if d.get("ok") else d.get("reason", "?"))
print(" ".join(out))' "$WORK/aflood.out")
echo "      | worker's whole-room posts: $ar"
checkx "worker's first 20 whole-room posts in pair are ok, the 21st is refused (rate)" '[ "$ar" = "$(printf "ok %.0s" $(seq 20))rate" ]'
# The broker forgets the spent budgets at a restart: the contact posts again
# below.
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1) | mask_secrets | tail -1 | sed 's/^/      | /'

say "start an agent from the page"
code=$(areq "$OPERATOR" GET /lever/api/templates); tl=$(aout '",".join(sorted(t["name"] for t in d.get("templates") or []))')
checkx "the operator lists the templates ($code: $tl)" '[ "$code" = 200 ] && [ "$tl" = "gate,sealed,session,shut" ]'
code=$(areq "$OPERATOR" POST /lever/api/agents '{"template":"session","task":"Say hello, then wait.","label":"e2e-page"}')
S5=$(aout 'd.get("name", "")'); echo "      | $(cat "$WORK/areq.out")" | cut -c1-250
checkx "an operator starts an agent from session ($code, $S5)" '[ "$code" = 201 ] && [[ "$S5" =~ ^s-[a-z2-7]{6}$ ]]'
checkx "it runs" 'waitfor 60 up_now "$S5"'
S5DM=$(rid "$OPERATOR" "direct:$S5")
checkx "it has a room with the operator ($S5DM)" '[ -n "$S5DM" ]'
cby=$(python3 -c 'import json, sys
print([a for a in json.load(open(sys.argv[1])).get("agents") or [] if a.get("name") == sys.argv[2]][0].get("created_by", ""))' "$ST/agents.json" "$S5" 2>/dev/null)
checkx "its record's creator is the operator ($cby)" '[ "$cby" = "remote:$OPERATOR" ]'
# A lifecycle line never creates a room record, so a room only says
# who started the agent once it has one; the record's creator is checked above.
code=$(areq "$OPERATOR" POST /lever/api/agents '{"template":"session","task":"x","obtain":["db.read"]}')
checkx "a body with obtain is refused ($code $(aout 'd.get("error")'))" '[ "$code" = 400 ]'
code=$(areq "$CONTACT" POST /lever/api/agents '{"template":"session","task":"x"}'); c2=$(areq "$CONTACT" GET /lever/api/templates)
checkx "a contact gets 403 on both ($code, $c2)" '[ "$code" = 403 ] && [ "$c2" = 403 ]'
sc=""
for i in $(seq 2 11); do sc="$sc $(areq "$OPERATOR" POST /lever/api/agents '{"template":"session","task":"Say hello, then wait."}'):$(aout 'd.get("error", "ok")')"; done
echo "      | starts 2 to 11:$sc"
checkx "the 11th start in an hour is refused (429 rate-limited)" '[[ "$sc" == *" 429:rate-limited" ]] && [ "$(grep -o 429 <<<"$sc" | wc -l)" = 1 ]'

say "the live output panel"
# worker3's pane runs a stand-in: it prints a marker in colour, and echoes
# every byte it reads visibly (^X for a control byte, <CR> for a CR).
LIVEMARK="stack-e2e-live-$$"
cat > "$WORK/standin.py" <<'PY'
import os, sys, tty
mark = sys.argv[1]
os.write(1, ("\x1b[1;31m" + mark + "\x1b[0m plain-tail\r\n").encode())
tty.setraw(0)
while True:
    b = os.read(0, 1024)
    if not b:
        break
    out = []
    for c in b:
        if c == 13:
            out.append("<CR>\r\n")
        elif c < 32:
            out.append("^" + chr(c + 64))
        elif c == 127:
            out.append("^?")
        else:
            out.append(chr(c))
    os.write(1, "".join(out).encode("utf-8", "replace"))
PY
limactl copy "$WORK/standin.py" "$VM:/tmp/standin.py" >/dev/null && X cp /tmp/standin.py lever--worker3:/tmp/standin.py && X exec lever--worker3 chmod 0755 /tmp/standin.py
PA exec --user lever lever--worker3 tmux respawn-pane -k -t lever:agent "python3 /tmp/standin.py $LIVEMARK"
checkx "worker3's pane runs the stand-in" 'waitfor 10 "PA exec --user lever lever--worker3 tmux capture-pane -p -t lever:agent | grep -q $LIVEMARK"'
proxy "$OPERATOR" -N -m 15 "http://127.0.0.1:$RP/lever/api/agents/worker3/live" > "$WORK/live.out" 2>/dev/null
checkx "an operator's stream carries the marker the agent printed" 'grep -q "^event: pane" "$WORK/live.out" && grep -q "$LIVEMARK" "$WORK/live.out"'
checkx "with the escape sequence removed" '! grep -qi "\\\\u001b" "$WORK/live.out" && ! grep -q $'"'"'\x1b'"'"' "$WORK/live.out"'
checkx "a contact gets 403 ($(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/api/agents/worker3/live"))" '[ "$(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/api/agents/worker3/live")" = 403 ]'
lpids=()
for a in "$NAME" worker worker2 worker3; do proxy "$OPERATOR" -N -m 40 "http://127.0.0.1:$RP/lever/api/agents/$a/live" > "$WORK/live-$a.out" 2>/dev/null & lpids+=($!); done
sleep 5
code=$(pcode "$OPERATOR" -m 10 "http://127.0.0.1:$RP/lever/api/agents/$S5/live")
checkx "with four agents watched, a fifth answers 429 ($code)" '[ "$code" = 429 ]'
for p in "${lpids[@]}"; do kill "$p" 2>/dev/null; wait "$p" 2>/dev/null; done

say "the terminal (Playwright Chromium)"
CHROME=$(ls -d /opt/ms-playwright/chromium-*/chrome-linux*/chrome 2>/dev/null | tail -1)
PWNODE="${LEVER_PLAYWRIGHT_NODE_PATH:-$HOME/.cache/lever-playwright/node_modules}"
TAG="t$$"
TERMDELIV="stack-e2e-held-delivery-$$"
OPDMW3=$(rid "$OPERATOR" direct:worker3)
n_audit0=$(wc -l < "$BLOG")
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=stack.example.invalid" -addext "subjectAltName=DNS:stack.example.invalid" \
	-keyout "$WORK/front.key" -out "$WORK/front.crt" >/dev/null 2>&1
python3 -c 'import json, sys
a = sys.argv
print(json.dumps({"port": int(a[1]), "chrome": a[2], "agent": "worker3", "mark": a[3], "tag": a[4], "serveHost": "stack.example.invalid",
    "logins": {"a": "op2@example.com", "b": a[5]}, "holder": "op2", "keyFile": a[6], "certFile": a[7], "room": a[8], "delivery": a[9],
    "workerRoom": a[10]}))' \
	"$RP" "$CHROME" "$LIVEMARK" "$TAG" "$OPERATOR" "$WORK/front.key" "$WORK/front.crt" "$OPDMW3" "$TERMDELIV" "$(rid "$OPERATOR" direct:worker)" > "$WORK/term.json"
if [ -z "$CHROME" ] || [ ! -d "$PWNODE/playwright-core" ]; then
	bad "the terminal checks need Playwright's Chromium and playwright-core ($CHROME, $PWNODE)"
else
	SIZE_CMD="limactl shell --workdir / $VM -- sh -c 'XDG_RUNTIME_DIR=/run/user/\$(id -u) podman exec --user lever lever--worker3 tmux display -p -t lever:agent \"#{pane_width}x#{pane_height}\"'" \
		NODE_PATH="$PWNODE" NODE_NO_WARNINGS=1 timeout 600 node "$REPO_ROOT/tools/test/stack-e2e-terminal.mjs" "$WORK/term.json" > "$WORK/term.out" 2>"$WORK/term.err"
	python3 -c 'import json, sys
try:
    d = json.load(open(sys.argv[1]))
except ValueError:
    print("FAIL the terminal script printed no report")
    sys.exit()
for k, c in d["checks"].items():
    print(("PASS " if c["ok"] else "FAIL ") + k + ("" if c["ok"] else "  | " + json.dumps(c.get("detail"))[:400]))' "$WORK/term.out" > "$WORK/term.checks"
	while IFS= read -r l; do
		case "$l" in PASS\ *) ok "${l#PASS }" ;; *) bad "${l#FAIL }" ;; esac
	done < "$WORK/term.checks"
	[ -s "$WORK/term.err" ] && tail -5 "$WORK/term.err" | sed 's/^/      | /'
fi
checkx "the typed text is in the pane (capture-pane)" 'PA exec --user lever lever--worker3 tmux capture-pane -p -J -t lever:agent -S -2000 | grep -qF "typed$TAG<CR>"'
code=$(areq "$OPERATOR" POST /lever/api/agents/worker3/terminal '{}'); TK=$(aout 'd.get("ticket", "")')
checkx "the ticket route answers a ticket and the pane's size ($code)" '[ "$code" = 200 ] && [ -n "$TK" ] && [ -n "$(aout "d.get(\"cols\", \"\")")" ]'
# wscode <login> <origin or -> <ticket or ->: the status of a WebSocket
# handshake on the terminal route (101 is an upgrade).
wscode() {
	local args=(-H "Connection: Upgrade" -H "Upgrade: websocket" -H "Sec-WebSocket-Version: 13" -H "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==")
	[ "$2" != - ] && args+=(-H "Origin: $2")
	[ "$3" != - ] && args+=(-H "Sec-WebSocket-Protocol: lever-term.v1, $3")
	proxy "$1" -m 4 "${args[@]}" -o /dev/null -w '%{http_code}' "http://127.0.0.1:$RP/lever/api/agents/worker3/terminal/ws" 2>/dev/null
}
c1=$(wscode "$OPERATOR" "https://evil.example" "$TK"); c2=$(wscode "$OPERATOR" "$ORIGIN" -)
checkx "a WebSocket with another Origin is refused with no upgrade ($c1)" '[ "$c1" = 403 ]'
checkx "one with no ticket too ($c2)" '[ "$c2" = 403 ]'
c3=$(wscode "$OPERATOR" "$ORIGIN" "$TK"); c4=$(wscode "$OPERATOR" "$ORIGIN" "$TK")
checkx "the ticket upgrades once ($c3), and a used ticket is refused ($c4)" '[ "$c3" = 101 ] && [ "$c4" = 403 ]'
code=$(areq "$CONTACT" POST /lever/api/agents/worker3/terminal '{}'); c5=$(wscode "$CONTACT" "$ORIGIN" "$TK"); c6=$(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/terminal/worker3")
checkx "a contact gets 403 on the ticket route ($code), the socket ($c5) and the document ($c6)" '[ "$code" = 403 ] && [ "$c5" = 403 ] && [ "$c6" = 403 ]'
code=$(areq "$OPERATOR" GET /lever/api/agents/worker3/terminal/history)
checkx "scroll back answers the pane's history, the typed text in it ($code)" '[ "$code" = 200 ] && grep -qF "typed$TAG" "$WORK/areq.out"'
checkx "and leaves the pane out of tmux's copy mode" '[ -z "$(PA exec --user lever lever--worker3 tmux display-message -p -t lever:agent "#{pane_mode}" | tr -d "\r")" ]'
code=$(areq "$CONTACT" GET /lever/api/agents/worker3/terminal/history)
checkx "a contact gets 403 on it ($code)" '[ "$code" = 403 ]'
sleep 5
tlog=$(tail -n +$((n_audit0 + 1)) "$BLOG" | grep 'op=terminal')
aud=$(python3 -c 'import re, sys
seen = {}
for l in sys.stdin:
    m = re.search(r"detail=\"?(open|take|release|close) worker3 session=(\S+) in_frames=\d+ in_bytes=\d+ out_bytes=\d+", l)
    if m:
        seen.setdefault(m.group(2), set()).add(m.group(1))
print(sum(1 for s in seen.values() if s >= {"open", "take", "release", "close"}))' <<<"$tlog")
checkx "the audit log holds open, take, release and close, with counts, for a typing session ($aud)" '[ "${aud:-0}" -ge 1 ]'
checkx "and none of the typed text" '! grep -qF "typed$TAG" "$BLOG" "$ST/remote-audit.jsonl" "$ST/remote.log" 2>/dev/null'
checkx "after the sessions end no limactl child of the terminal is left on the host" 'waitfor 15 "! pgrep -f \"limactl.*attach-session -f ignore-size\" >/dev/null"'
checkx "and no tmux client of it in the container" 'waitfor 15 "[ \"\$(tmuxclients worker3)\" = 0 ]"'

say "the lifecycle buttons: a worker"
# lv <login> <agent> <verb> [force]: "ok", or "<status> <word>"; a run that
# answers 202 is followed on its status route.
lv() {
	local body='{}' code id st _
	[ -n "${4:-}" ] && body='{"force":true}'
	code=$(areq "$1" POST "/lever/api/agents/$2/$3" "$body")
	if [ "$code" = 202 ]; then
		id=$(aout 'd.get("id", "")')
		for _ in $(seq 300); do
			sleep 3
			code=$(areq "$1" POST "/lever/api/agents/$2/status" "{\"id\":\"$id\"}")
			st=$(aout 'd.get("state", "")')
			[ "$st" = running ] || break
		done
	fi
	if [ "$code" = 200 ] && [ "$(aout 'd.get("state", "")')" = ok ]; then echo ok; else echo "$(aout 'd.get("error", "")' | grep . || echo "$code")"; fi
}
OPDMW=$(rid "$OPERATOR" direct:worker)
LMK="stack-e2e-life-$$"
r=$(rpost "$OPERATOR" "$OPDMW" "remember $LMK"); ML=${r#* }
checkx "worker is told a marker" 'waitfor 40 "delivered worker $ML" && waitfor 30 "[ \$(txcount $LMK) -ge 1 ]"'
wcid() { X ps --filter "name=^lever--worker\$" --format '{{.ID}}'; }
o=$(lv "$OPERATOR" worker suspend)
checkx "Suspend ($o)" '[ "$o" = ok ] && waitfor 30 down_now worker'
sleep 6
o=$(lv "$OPERATOR" worker start)
checkx "Start ($o)" '[ "$o" = ok ] && waitfor 60 up_now worker'
checkx "the marker is still in its session (claude --continue)" 'await_agent worker && [ "$(txcount $LMK)" -ge 1 ]'
sleep 6
c0=$(wcid)
o=$(lv "$OPERATOR" worker restart)
c1=$(wcid)
checkx "Restart ($o): its container id changed (${c0:0:12} to ${c1:0:12})" '[ "$o" = ok ] && [ -n "$c1" ] && [ "$c0" != "$c1" ]'
checkx "and the marker is still in its session" 'await_agent worker && [ "$(txcount $LMK)" -ge 1 ]'
sleep 6
o=$(lv "$OPERATOR" worker new-conversation)
checkx "New conversation ($o)" '[ "$o" = ok ] && waitfor 60 up_now worker'
checkx "the marker is gone from the session" 'await_agent worker && [ "$(txcount $LMK)" = 0 ]'
sl=$(LW session list worker --json); echo "      | $sl" | cut -c1-300
checkx "lever worker session list shows the saved one, and the worker on a web- session" 'python3 -c "import json, sys; s = json.loads(sys.argv[1])[\"sessions\"]; sys.exit(0 if any(not x.get(\"active\") and x.get(\"files\", 0) >= 1 for x in s) and any(x.get(\"active\") and x[\"name\"].startswith(\"web-\") for x in s) else 1)" "$sl"'
TC="stack-e2e-after-newconv-$$"
r=$(rpost "$CONTACT" "$CDMW" "$TC"); MC=${r#* }
checkx "a contact's post is delivered afterwards ($r; $(rstates))" '[ "${r%% *}" = 201 ] && waitfor 40 "delivered worker $MC"'
sleep 6
o=$(lv "$OPERATOR" worker stop)
checkx "Stop ($o)" '[ "$o" = ok ] && waitfor 30 down_now worker'
sleep 6
o=$(lv "$OPERATOR" worker start)
checkx "Start after Stop ($o)" '[ "$o" = ok ] && waitfor 60 up_now worker'
checkx "the session is fresh (the contact's post is gone from it)" 'await_agent worker && [ "$(txcount "$TC")" = 0 ]'
sys=$(rhist "$OPERATOR" "$OPDMW" | s4 systems)
printf '%s\n' "$sys" | tail -6 | sed 's/^/      | /'
for line in "worker was suspended by" "worker was started by" "worker was restarted by" "worker started a new conversation" "worker was stopped by"; do
	checkx "a system line in worker's room: $line" 'grep -qF "$line" <<<"$sys"'
done
cs=""
for v in start suspend restart stop new-conversation; do cs="$cs $(areq "$CONTACT" POST "/lever/api/agents/worker/$v" '{}')"; done
checkx "a contact gets 403 on all five ($cs)" '[ "$cs" = " 403 403 403 403 403" ]'

say "the lifecycle buttons: the manager"
o=$(lv "$OPERATOR" "$NAME" stop)
checkx "the manager's Stop is refused ($o)" '[ "$o" = not-allowed ]'
bp0=$(bpid); tx0=$(mtx)
o=$(lv "$OPERATOR" "$NAME" suspend force)
checkx "Suspend ($o)" '[ "$o" = ok ] && waitfor 30 "! mup"'
checkx "leaves the workers running" 'up_now worker && up_now worker2'
checkx "and the broker's process id unchanged ($bp0, $(bpid))" '[ "$(bpid)" = "$bp0" ]'
sleep 6
W3MEM=2GiB write_config "$IMAGE_LINE"
o=$(lv "$OPERATOR" "$NAME" start)
checkx "with lever.yaml edited and not applied, Start is refused ($o)" '[ "$o" = config-changed ] && ! mup'
write_config "$IMAGE_LINE"
sleep 6
o=$(lv "$OPERATOR" "$NAME" start)
checkx "Start ($o) brings it back" '[ "$o" = ok ] && waitfor 60 mup'
checkx "on its conversation (claude --continue, the same transcripts)" 'waitfor 30 mcontinued && [ "$(mtx)" = "$tx0" ]'
sleep 6
mc0=$(X ps --filter "name=^lever--$NAME\$" --format '{{.ID}}')
o=$(lv "$OPERATOR" "$NAME" restart force)
mc1=$(X ps --filter "name=^lever--$NAME\$" --format '{{.ID}}')
checkx "Restart ($o): a new container (${mc0:0:12} to ${mc1:0:12})" '[ "$o" = ok ] && [ -n "$mc1" ] && [ "$mc0" != "$mc1" ]'
checkx "on its conversation" 'waitfor 30 mcontinued && [ "$(mtx)" = "$tx0" ]'
sleep 6
W3MEM=2GiB write_config "$IMAGE_LINE"
o1=$(lv "$OPERATOR" "$NAME" suspend force); sleep 6; o2=$(lv "$OPERATOR" "$NAME" restart force)
checkx "with lever.yaml edited and not applied, Suspend ($o1) and Restart ($o2) are refused" '[ "$o1" = config-changed ] && [ "$o2" = config-changed ] && mup'
write_config "$IMAGE_LINE"
sleep 6
nb0=$( (cd "$INST" && "$LEVER" conversation list 2>/dev/null) | grep -c .)
o=$(lv "$OPERATOR" "$NAME" new-conversation force)
nb1=$( (cd "$INST" && "$LEVER" conversation list 2>/dev/null) | grep -c .)
checkx "New conversation ($o) leaves a backup in lever conversation list ($nb0, $nb1)" '[ "$o" = ok ] && [ "$nb1" -gt "$nb0" ]'
checkx "the manager runs after it" 'waitfor 60 mup'
msys=$(rhist "$OPERATOR" "$OPDM" | s4 systems)
for line in "was suspended by" "was started by" "was restarted by" "started a new conversation"; do
	checkx "a system line in the manager's room: $NAME $line" 'grep -qF "$NAME $line" <<<"$msys"'
done
check "the manager runs with its identity" await_agent "$NAME"

say "rooms made on the page"
bp0=$(bpid)
code=$(areq "$OPERATOR" POST /lever/api/rooms '{"name":"e2epage","agents":["worker","worker2"]}'); PR=$(aout 'd.get("id", "")')
checkx "an operator makes a room with worker and worker2 ($code, $PR)" '[ "$code" = 201 ] && [ -n "$PR" ]'
T20="stack-e2e-page-$$"
r=$(rpost "$OPERATOR" "$PR" "$T20"); M20=${r#* }
checkx "a post in it answers 201 ($r; $(rstates))" '[ "${r%% *}" = 201 ]'
checkx "and reaches both" 'waitfor 40 "delivered worker $M20 && delivered worker2 $M20"'
checkx "with no broker restart ($bp0, $(bpid))" '[ "$(bpid)" = "$bp0" ]'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$CORE/members" '{"agent":"worker3"}')
checkx "Add to room on a configured room is refused ($code $(aout 'd.get("error")'))" '[ "$code" = 409 ] && [ "$(aout "d.get(\"error\")")" = config-room ]'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/members" '{"agent":"worker3"}')
checkx "worker3 is added later ($code)" '[ "$code" = 200 ]'
checkx "it reads none of the earlier messages" 'h=$(ahist worker3 e2epage); [[ "$h" == *"\"messages\""* ]] && ! s4 hist_ids <<<"$h" | grep -qx "$M20"'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/members" "{\"person\":\"$CONTACT3\"}")
checkx "a contact that is not on room_contacts cannot be added ($code $(aout 'd.get("error")'))" '[ "$code" = 403 ] && [ "$(aout "d.get(\"error\")")" = contact-not-allowed ]'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/members" "{\"person\":\"$CONTACT\"}"); TOK=$(aout 'd.get("token", "")')
echo "      | $(aout 'd.get("confirm", "")')" | cut -c1-250
checkx "one that is asks first (409 confirm, with a token)" '[ "$code" = 409 ] && [ "$(aout "d.get(\"error\")")" = confirm ] && [ -n "$TOK" ]'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/members" "{\"person\":\"$CONTACT\",\"token\":\"$TOK\"}")
checkx "and is added with the token ($code)" '[ "$code" = 200 ]'
checkx "the contact sees nothing from before" 'h=$(rhist "$CONTACT" "$PR"); [[ "$h" == *"\"messages\""* ]] && ! s4 hist_ids <<<"$h" | grep -qx "$M20"'
T21="stack-e2e-page-contact-$$"
r=$(rpost "$CONTACT" "$PR" "$T21"); M21=${r#* }
checkx "its post answers 201 ($r; $(rstates))" '[ "${r%% *}" = 201 ]'
checkx "and reaches the room's agents" 'waitfor 40 "delivered worker $M21 && delivered worker2 $M21"'
v=$(averify worker "$(mref worker "$M21")")
checkx "as contact" 'vis "$v" web contact "$T21"'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/members/remove" '{"agent":"worker3"}')
x=$(ahist worker3 "$PR")
checkx "a removed member ($code) is refused on its next read ($(s4 field 'd.get("reason")' <<<"$x"))" '[ "$code" = 200 ] && [ "$(s4 field "d.get(\"reason\")" <<<"$x")" = not-allowed ]'
LW suspend worker2 | tail -1 | sed 's/^/      | /'
waitfor 30 down_now worker2
T22="stack-e2e-page-queued-$$"
r=$(rpost "$OPERATOR" "$PR" "$T22"); M22=${r#* }
checkx "a post queued for the sleeping worker2 ($r; $(rstates))" '[ "${r%% *}" = 201 ] && [[ " $(rstates) " == *" worker2=queued "* ]]'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/members/remove" '{"agent":"worker2"}')
LW resume worker2 | tail -1 | sed 's/^/      | /'
check "worker2 runs again" await_agent worker2
sleep 45
checkx "worker2 removed ($code), the message queued for it is not pasted" '[ "$code" = 200 ] && ! inpane worker2 "$T22"'
checkx "a contact gets 403 making, changing and deleting rooms" '[ "$(areq "$CONTACT" POST /lever/api/rooms "{\"name\":\"x2\",\"agents\":[\"worker\"]}")" = 403 ] && [ "$(areq "$CONTACT" POST "/lever/api/rooms/$PR/members" "{\"agent\":\"worker\"}")" = 403 ] && [ "$(areq "$CONTACT" DELETE "/lever/api/rooms/$PR")" = 403 ] && [ "$(pcode "$CONTACT" "http://127.0.0.1:$RP/lever/api/rooms/candidates")" = 403 ]'
cat > "$WORK/jailcall.py" <<'PY'
import glob, json, os, ssl, sys, urllib.error, urllib.request
d = "/home/lever/.lever-id"
url = ""
for p in [os.environ.get("LEVER_BOOTSTRAP", ""), "/run/lever/bootstrap.json"]:
    try:
        url = json.load(open(p)).get("broker_url", "")
    except (OSError, ValueError):
        continue
    if url:
        break
ctx = ssl.create_default_context(cafile=os.path.join(d, "ca.crt"))
ctx.load_cert_chain(os.path.join(d, "agent.crt"), os.path.join(d, "agent.key"))
req = urllib.request.Request(url.rstrip("/") + sys.argv[1], data=sys.argv[2].encode(), method="POST", headers={"Content-Type": "application/json"})
try:
    print(urllib.request.urlopen(req, timeout=20, context=ctx).status)
except urllib.error.HTTPError as e:
    print(e.code)
except Exception as e:
    print("000 " + type(e).__name__)
PY
limactl copy "$WORK/jailcall.py" "$VM:/tmp/jailcall.py" >/dev/null && X cp /tmp/jailcall.py lever--worker:/tmp/jailcall.py
# jailcall <path> <json>: the status of a POST to the broker with worker's
# own certificate; a connection that fails is tried again.
jailcall() {
	local out
	for _ in 1 2 3; do
		out=$(PA exec --user lever -e HOME=/home/lever lever--worker python3 /tmp/jailcall.py "$1" "$2" 2>&1 | tail -1)
		[[ "$out" == 000* ]] || break
		sleep 2
	done
	echo "$out"
}
wc1=$(jailcall /operator/rooms/create '{"login":"operator@example.com","name":"byagent","agents":["worker"]}')
wc2=$(jailcall /operator/rooms/add "{\"login\":\"operator@example.com\",\"room\":\"$PR\",\"agent\":\"worker3\"}")
checkx "a worker's calls to the room routes over its own certificate are refused ($wc1, $wc2)" '[[ "$wc1" == 40[34] && "$wc2" == 40[34] ]] && [ -z "$(rid "$OPERATOR" room:byagent)" ]'
(cd "$INST" && timeout 900 "$LEVER" reload 2>&1) | mask_secrets | tail -1 | sed 's/^/      | /'
mem=$(rooms_of "$OPERATOR" | s4 field '" ".join(sorted(m.get("name") or m.get("login") or "" for r in d.get("rooms") or [] if r.get("id") == "'"$PR"'" for m in r.get("members") or []))')
checkx "after a broker restart the room is as it was ($mem)" '[ "$mem" = "$CONTACT $OPERATOR worker" ]'
# A room made on the page is a record, one rev a change.
checkx "its record is 0600 ($(modesize "$(recfile "$PR")")), named e2epage, with no other instance" \
	'[[ "$(modesize "$(recfile "$PR")")" =~ ^600\ [1-9][0-9]*$ ]] && [ "$(s4 rec "$(recfile "$PR")" "\"%s %d\" % (d.get(\"name\"), len(d.get(\"members\") or []))")" = "e2epage 1" ]'
PREV0=$(s4 rec "$(recfile "$PR")" 'd.get("rev", 0)')
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/name" '{"name":"e2epage-two"}')
PREV1=$(s4 rec "$(recfile "$PR")" 'd.get("rev", 0)')
checkx "a rename ($code) is one more rev ($PREV0 to $PREV1), listed under the new name" '[ "$code" = 200 ] && [ "$PREV1" = $((PREV0 + 1)) ] && [ "$(rid "$OPERATOR" room:e2epage-two)" = "$PR" ]'
code=$(areq "$OPERATOR" POST "/lever/api/rooms/$PR/name" '{"name":"e2epage"}')
checkx "and back ($code)" '[ "$code" = 200 ] && [ "$(rid "$OPERATOR" room:e2epage)" = "$PR" ]'
code=$(areq "$OPERATOR" DELETE "/lever/api/rooms/$PR")
checkx "the room is deleted ($code)" '[ "$code" = 200 ] && [ -z "$(rid "$OPERATOR" room:e2epage)" ]'
checkx "its record is now a tombstone: deleted, no name, the owner alone with no party" \
	'[ "$(s4 rec "$(recfile "$PR")" "\"%s|%s|%s\" % (d.get(\"deleted\"), d.get(\"name\"), \",\".join(\"%d/%d\" % (len(m.get(\"agents\") or []), len(m.get(\"people\") or [])) for m in d.get(\"members\") or []))")" = "True||0/0" ]'
code=$(areq "$OPERATOR" POST /lever/api/rooms '{"name":"e2epage","agents":["worker"]}'); PR2=$(aout 'd.get("id", "")')
nmsg=$(rhist "$OPERATOR" "$PR2" | s4 field 'sum(1 for m in d.get("messages") or [] if m.get("kind") != "system")')
checkx "its name gives an empty room ($code, a new id, $nmsg messages)" '[ "$code" = 201 ] && [ -n "$PR2" ] && [ "$PR2" != "$PR" ] && [ "$nmsg" = 0 ]'
areq "$OPERATOR" DELETE "/lever/api/rooms/$PR2" >/dev/null

say "contacts in config: room_contacts, templates, a removal"
RCON="" write_config "$IMAGE_LINE"
o=$(cd "$INST" && timeout 600 "$LEVER" apply 2>&1); rc=$?
echo "      | $(printf '%s' "$o" | grep -m1 room_contacts | cut -c1-250)"
checkx "a contact in people: that is not on room_contacts fails lever apply ($rc)" '[ "$rc" != 0 ] && [[ "$o" == *"room_contacts"* ]]'
SESSION_ROOMS="pair, crew" write_config "$IMAGE_LINE"
o=$(cd "$INST" && timeout 600 "$LEVER" apply 2>&1); rc=$?
echo "      | $(printf '%s' "$o" | grep -m1 'contact' | cut -c1-250)"
checkx "so does a template that names a room with a contact ($rc)" '[ "$rc" != 0 ] && [[ "$o" == *"may not name a room with a contact"* ]]'
checkx "the contact still reads crew ($(rhistcode "$CONTACT" "$CREW"))" '[ "$(rhistcode "$CONTACT" "$CREW")" = 200 ]'
RCON="" CREW_PEOPLE="" write_config "$IMAGE_LINE"
up 2
checkx "off room_contacts (and crew's people), the contact's next request for crew is refused ($(rhistcode "$CONTACT" "$CREW"))" '[ "$(rhistcode "$CONTACT" "$CREW")" = 403 ]'
write_config "$IMAGE_LINE"
up 2

say "identity from lever.yaml: paths outside /lever/, a login removed"
checkx "the page loads ($(pcode "$OPERATOR" "http://127.0.0.1:$RP/lever/chat"))" '[ "$(pcode "$OPERATOR" "http://127.0.0.1:$RP/lever/chat")" = 200 ]'
checkx "the room list answers ($(pcode "$OPERATOR" "http://127.0.0.1:$RP/lever/api/rooms"))" '[ "$(pcode "$OPERATOR" "http://127.0.0.1:$RP/lever/api/rooms")" = 200 ]'
proxy "$OPERATOR" -N -m 12 "http://127.0.0.1:$RP/lever/api/events" > "$WORK/events.out" 2>/dev/null &
evp=$!
sleep 3
r=$(rpost "$OPERATOR" "$OPDM" "stack e2e post on lever's own identity"); MH=${r#* }
checkx "a post answers 201 ($r)" '[ "${r%% *}" = 201 ]'
wait "$evp"
checkx "and the event stream names its room" 'grep -q "^event: update" "$WORK/events.out" && grep -qF "\"room\":\"$OPDM\"" "$WORK/events.out"'
checkx "it reaches the manager" 'waitfor 40 "delivered $NAME $MH"'
p404=""
for p in /api/v1/auth/me /api/v1/agents /api/v1/chat/dms /hub /auth/login /healthz /static/app.js /leverx/chat; do p404="$p404 $(pcode "$OPERATOR" "http://127.0.0.1:$RP$p")"; done
checkx "paths outside /lever/ answer 404 ($p404)" '[ "$p404" = "$(printf " 404%.0s" $(seq 8))" ]'
checkx "/ redirects to the chat page" '[[ "$(proxy "$OPERATOR" -o /dev/null -w "%{http_code} %{redirect_url}" "http://127.0.0.1:$RP/")" == 30[1278]" "*/lever/chat ]]'
checkx "a contact's old hub API path answers 404 too" '[ "$(pcode "$CONTACT" "http://127.0.0.1:$RP/api/v1/auth/me")" = 404 ]'
write_config "$IMAGE_LINE" "    - { login: contact2@example.com, tier: contact, agents: [$NAME] }"
up 2
code=$(pcode contact2@example.com "http://127.0.0.1:$RP/lever/api/rooms")
checkx "contact2 reads its rooms ($code)" '[ "$code" = 200 ]'
proxy contact2@example.com -N -m 900 "http://127.0.0.1:$RP/lever/api/events" > "$WORK/events2.out" 2>/dev/null &
ev2=$!
sleep 3
write_config "$IMAGE_LINE"
up 2
code=$(pcode contact2@example.com "http://127.0.0.1:$RP/lever/api/rooms")
checkx "a login removed from lever.yaml is refused on its next request ($code)" '[ "$code" = 403 ]'
checkx "and its open event stream has ended" 'waitfor 15 "! kill -0 $ev2 2>/dev/null"'
kill "$ev2" 2>/dev/null; wait "$ev2" 2>/dev/null

say "a copied state directory, lever identity new, and lever identity rotate"
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
# The state directory is always beside lever.yaml, and a copy is caught by
# comparing the directory its instance-id.json was made for with the one it
# is read from (os.SameFile). So the original is kept at a second path and
# the copy, at the instance's path, names that original: a copy of the
# directory at $ST.orig, as a copy to another path leaves it.
mv "$ST" "$ST.orig" && cp -a "$ST.orig" "$ST"
python3 -c 'import json, sys
p = sys.argv[1] + "/instance-id.json"
d = json.load(open(p))
d["dir"] = sys.argv[1] + ".orig"
json.dump(d, open(p, "w"))' "$ST"
upc=$(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" start --no-attach 2>&1); rc=$?
printf '%s\n' "$upc" | grep -iE "moved or copied|chat" | head -3 | mask_secrets | cut -c1-250 | sed 's/^/      | /'
checkx "lever start on a copied state directory succeeds ($rc)" '[ "$rc" = 0 ]'
checkx "and says why chat is off" '[[ "$upc" == *"moved or copied"* ]]'
checkx "chat is off: the room list answers 503 ($(pcode "$OPERATOR" "http://127.0.0.1:$RP/lever/api/rooms"))" '[ "$(pcode "$OPERATOR" "http://127.0.0.1:$RP/lever/api/rooms")" = 503 ]'
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
idn=$(cd "$INST" && "$LEVER" identity new 2>&1); rc=$?
UUID2=$(printf '%s\n' "$idn" | cardof | s4 field 'd.get("id", "")')
checkx "lever identity new makes a new identity ($rc, $UUID2)" '[ "$rc" = 0 ] && [ -n "$UUID2" ] && [ "$UUID2" != "$UUID" ]'
upc=$(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" start --no-attach 2>&1); rc=$?
OPDMN=$(rid "$OPERATOR" "direct:$NAME")
r=$(rpost "$OPERATOR" "$OPDMN" "stack e2e post on the new identity")
checkx "and chat is on again ($rc; $r)" '[ "$rc" = 0 ] && [[ "$OPDMN" == "$UUID2.r"* ]] && [ "${r%% *}" = 201 ]'
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
rm -rf "$ST" && mv "$ST.orig" "$ST"
upc=$(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" start --no-attach 2>&1); rc=$?
checkx "the original state directory back, its identity and history are back ($rc)" '[ "$rc" = 0 ] && [ "$(rid "$OPERATOR" "direct:$NAME")" = "$OPDM" ] && rhist "$OPERATOR" "$OPDM" | s4 hist_ids | grep -qx "$M0"'
check "the manager runs with its identity" await_agent "$NAME"
AMDM=$(aroom "$NAME" direct)
checkx "the manager reads an old message with chat_history" 'ahist "$NAME" "$AMDM" | s4 hist_ids | grep -qx "$MH"'
(cd "$INST" && timeout 900 "$LEVER" stop --keep-vm 2>&1) | tail -1 | sed 's/^/      | /'
idr=$(cd "$INST" && "$LEVER" identity rotate 2>&1); rc=$?
k1=$(printf '%s\n' "$idr" | cardof | s4 field 'd.get("key", "")'); k0=$(s4 field 'd.get("key", "")' < "$WORK/card.json")
checkx "lever identity rotate gives a new key and keeps the UUID ($rc)" '[ "$rc" = 0 ] && [ -n "$k1" ] && [ "$k1" != "$k0" ] && [[ "$idr" == *"$UUID"* ]]'
upc=$(cd "$INST" && GOPROXY=off timeout 1800 "$LEVER" start --no-attach 2>&1); rc=$?
checkx "lever start after the rotation ($rc)" '[ "$rc" = 0 ]'
check "the manager runs with its identity" await_agent "$NAME"
h=$(ahist "$NAME" "$AMDM")
checkx "an old message is not returned by chat_history" '[[ "$h" == *"\"messages\""* ]] && ! s4 hist_ids <<<"$h" | grep -qx "$MH"'
# Signed by the retired key: a past row, shown to people in the
# history and never to an agent.
checkx "the operator's page still shows it (signed by the retired key: a past row)" 'rhist "$OPERATOR" "$OPDM" | s4 hist_ids | grep -qx "$MH"'
checkx "retired.json holds the old public key, 0600 ($(modesize "$ST/identity/retired.json"))" '[[ "$(modesize "$ST/identity/retired.json")" =~ ^600\ [1-9][0-9]*$ ]]'
r=$(rpost "$OPERATOR" "$OPDM" "stack e2e post after the rotation"); MR=${r#* }
checkx "a new post works ($r)" '[ "${r%% *}" = 201 ] && waitfor 40 "delivered $NAME $MR"'
checkx "and the manager reads it" 'ahist "$NAME" "$AMDM" | s4 hist_ids | grep -qx "$MR"'
