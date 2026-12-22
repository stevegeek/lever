"""Helpers of the stack e2e's stage 4 sections (tools/test/lima-stack-e2e.sh):
small JSON readers the shell calls, so no check parses JSON in sed.

    python3 stack-e2e-s4.py <command> <args...>

Every command prints its answer on stdout ("" when there is none) and exits 0,
so a missing value fails the check that reads it, not the helper.
"""
import json
import os
import sys


def load(text):
    try:
        return json.loads(text)
    except ValueError:
        return {}


def rid(login, spec, rooms_json):
    """The id of a room in a page room list, by its members and name (the
    list has no room kind): room:<name> (a named room: configured, made on
    the page or retired), direct:<agent> (the login's own room with the
    agent, when the list is an operator's: its member list carries logins;
    the broker names it "direct"), agents:<agent> (the agent's room with the
    manager; the broker names it "manager room").  A room:<name> lookup is
    never answered by those two display names."""
    rooms = load(rooms_json).get("rooms") or []
    form, _, name = spec.partition(":")
    for r in rooms:
        ms = r.get("members") or []
        agents = [m.get("name") for m in ms if m.get("kind") == "agent"]
        people = [m for m in ms if m.get("kind") == "user"]
        logins = [m.get("login") for m in people if m.get("login")]
        if form == "room" and r.get("name") == name and r.get("shape") == "group":
            return r.get("id", "")
        if form == "direct" and r.get("shape") == "direct" and r.get("name") in ("", None, "direct") and agents == [name] \
                and len(people) == 1 and (not logins or login in logins):
            return r.get("id", "")
        if form == "agents" and r.get("shape") == "agents" and r.get("name") in ("", None, "manager room") and name in agents and not people:
            return r.get("id", "")
    return ""


def own_spans(records_dir):
    """The open spans of every own room record (chat-records/own): one line
    "<room> <instance> <agent|person> <name> <since>" each, sorted. The
    record holds public keys and names only; no secret."""
    out = []
    try:
        names = sorted(os.listdir(records_dir))
    except OSError:
        return out
    for n in names:
        if not n.endswith(".json"):
            continue
        try:
            d = json.load(open(os.path.join(records_dir, n), encoding="utf-8"))
        except (OSError, ValueError):
            continue
        if not isinstance(d, dict) or d.get("deleted"):
            continue
        for m in d.get("members") or []:
            for kind, field, key in (("agent", "agents", "name"), ("person", "people", "login")):
                for p in m.get(field) or []:
                    if not p.get("until"):
                        out.append("%s %s %s %s %s" % (d.get("id", ""), m.get("instance", ""), kind, p.get(key, ""), p.get("since", "")))
    return sorted(out)


def ref(ledger, agent, msg_id):
    """The sent-ledger ref of the message's delivery to the agent."""
    out = ""
    try:
        names = sorted(os.listdir(ledger))
    except OSError:
        return ""
    for n in names:
        if not n.endswith(".jsonl"):
            continue
        try:
            lines = open(os.path.join(ledger, n), encoding="utf-8").read().splitlines()
        except OSError:
            continue
        for line in lines:
            d = load(line)
            if not isinstance(d, dict) or d.get("op") != "send":
                continue
            post = d.get("post") or {}
            if post.get("msg_id") != msg_id:
                continue
            if d.get("slug") == agent or str(d.get("recipient", "")).endswith(agent):
                out = d.get("id", "")
    return out


def main():
    cmd, args = sys.argv[1], sys.argv[2:]
    if cmd == "rid":
        print(rid(args[0], args[1], sys.stdin.read()))
    elif cmd == "ref":
        print(ref(args[0], args[1], args[2]))
    elif cmd == "agentroom":
        # agentroom <direct|agents|named> [name] [tier] [handle]: a room_id
        # from a chat_rooms answer, which has no room kind, by members and
        # name: direct, the agent's room with one person (of the tier,
        # operator by default, and the handle, none by default); agents, its
        # room with the manager or a worker (agents only, no name); named,
        # the room of that name.
        d = load(sys.stdin.read())
        form = args[0]
        tier = args[2] if len(args) > 2 else "operator"
        handle = args[3] if len(args) > 3 else "-"
        for r in d.get("rooms") or []:
            ms = r.get("members") or []
            people = [m for m in ms if m.get("kind") != "agent"]
            if form == "named":
                if not (len(args) > 1 and args[1] and r.get("name") == args[1]):
                    continue
            elif r.get("name"):
                continue
            elif form == "direct":
                # The person: of the tier, and with the handle when one is
                # given ("-" for none: the operator, whose derived handle is
                # reserved).
                if len(people) != 1 or people[0].get("tier") != tier or (people[0].get("handle") or "-") != handle:
                    continue
            elif form == "agents":
                if people:
                    continue
            else:
                continue
            print(r.get("room_id", ""))
            return
        print("")
    elif cmd == "spans":
        # spans <chat-records/own>: the open spans of the own records.
        print("\n".join(own_spans(args[0])))
    elif cmd == "rec":
        # rec <record file> <python expression over d>: a field of a room
        # record (public data: ids, names, times, public keys).
        try:
            d = json.load(open(args[0], encoding="utf-8"))
        except (OSError, ValueError):
            d = {}
        try:
            v = eval(args[1], {}, {"d": d})
        except Exception:
            v = ""
        print("" if v is None else v)
    elif cmd == "hist_ids":
        # The ids of a page (page history JSON) or a chat_history answer.
        d = load(sys.stdin.read())
        print("\n".join(m.get("id", "") for m in d.get("messages") or []))
    elif cmd == "hist_texts":
        d = load(sys.stdin.read())
        print("\n".join(m.get("text", "").replace("\n", " ") for m in d.get("messages") or []))
    elif cmd == "systems":
        # The texts of the system lines of a page history.
        d = load(sys.stdin.read())
        print("\n".join(m.get("text", "") for m in d.get("messages") or [] if m.get("kind") == "system"))
    elif cmd == "state":
        # state <agent>: the delivery state of the agent in a post's answer.
        d = load(sys.stdin.read())
        print(((d.get("message") or {}).get("states") or {}).get(args[0], ""))
    elif cmd == "states":
        d = load(sys.stdin.read())
        s = (d.get("message") or {}).get("states") or {}
        print(" ".join("%s=%s" % (k, s[k]) for k in sorted(s)))
    elif cmd == "msgid":
        d = load(sys.stdin.read())
        print((d.get("message") or {}).get("id", "") or d.get("id", ""))
    elif cmd == "field":
        # field <python expression over d>
        d = load(sys.stdin.read())
        try:
            v = eval(args[0], {}, {"d": d})
        except Exception:
            v = ""
        print("" if v is None else v)
    elif cmd == "logins":
        # The logins in a JSON text but the reader's own (args[0]).
        text = sys.stdin.read()
        import re
        found = sorted(set(re.findall(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[a-z]+", text)) - {args[0]})
        print(" ".join(found))
    elif cmd == "roomunread":
        # roomunread <room id>: a page room list's unread count of the room.
        d = load(sys.stdin.read())
        for r in d.get("rooms") or []:
            if r.get("id") == args[0]:
                print(r.get("unread", 0))
                return
        print("")
    elif cmd == "unread":
        # unread <room id>: the agent's unread count of the room in a
        # chat_rooms answer ("" when the room is not listed).
        d = load(sys.stdin.read())
        for r in d.get("rooms") or []:
            if r.get("room_id") == args[0]:
                print(r.get("unread", ""))
                return
        print("")
    else:
        sys.exit("unknown command " + cmd)


if __name__ == "__main__":
    main()
