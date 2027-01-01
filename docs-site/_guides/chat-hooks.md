---
title: "Chat hooks"
nav_order: 5.825
permalink: /chat-hooks/
---
# Chat hooks

A **chat hook** lets a service of your own add links to the messages on the chat page. The service
reads the messages of the rooms you choose and answers with words to link: a ticket number becomes a link
to your ticket system, with the ticket's title shown when you point at it. Lever knows nothing of what the
words mean. It works on an instance's chat page and on [a hub's](/hub/).

A hook can only add a link and a line of text to words that are already in a message. It cannot change, hide or
send a message, and agents never see what it adds.

Hooks are off until you name one in `lever.yaml`:

```yaml
chat:
  hooks:
    - name: tickets
      socket: /run/user/1000/tickets/hook.sock
      rooms: [core, "<room id>"]
      # all_rooms: true      # every room, instead of rooms; read below first
      links: ["https://tickets.example.com/t/"]
```

Then restart the chat page: `lever apply` on an instance, or the hub's service. Each key is in the
[configuration reference](/reference/config/#chat).

## What to know before you turn one on

- **The service reads the messages** of the rooms you name, everybody's. Name only rooms it may read.
  A room of two has no name and is named by its id, and so is a room another instance owns. A room's name means
  only a room of this instance.
- **`all_rooms: true`, instead of `rooms`, is every room on the chat page**, those made later included: your rooms, direct
  chats, agents' own rooms, and rooms that an instance you added makes with yours. The service then reads what every operator
  writes, so use it only for a service you trust with all of it.
- **A room with a contact in it is left out** unless the hook has `contacts: true`. The contact then sees the links
  and their titles too. Once the contact has left, the hook reads the room, what the contact wrote included. A room that is no longer used is left out as well. Each call says whether the room holds a contact, so the service can leave titles out.
- **Links go only where you say.** An address that does not start with an entry of `links` is dropped. Such a link opens
  at once, in a new tab, with no "This link leaves Lever" question: list only addresses you trust.
- **The socket is the lock.** The service gets no login and no key from Lever. The socket must
  belong to the user Lever runs as, or to root, in a directory that nobody else can write to, outside the
  agents' tree. A service that runs as another user can take its socket from a
  systemd socket unit, which root makes, with `SocketUser=`, `SocketGroup=` and `SocketMode=` that let Lever's user connect.
- **A service that is slow or down costs only its links.** Messages show without waiting for it.

`lever doctor`'s *chat hooks* row says which rooms each hook reads and whether its service listens. The page's
log (`remote.log` in the state directory, or the hub service's journal) has a line when a hook starts to fail, when it answers again,
and when some of its links were dropped.

## The contract

Lever connects to the socket for each call and sends one HTTP/1.1 request at a time for each hook. (`lever doctor`
connects and sends nothing.)

```
POST /v1/annotate
Host: lever-hook
Content-Type: application/json
```

```json
{
  "v": 1,
  "hook": "tickets",
  "room": {"id": "<room id>", "name": "core", "contacts": false},
  "messages": [
    {"id": "<message id>", "from": "planner", "kind": "agent", "text": "T12 is done"},
    {"id": "<message id>", "from": "ana", "kind": "user", "text": "And T14?"}
  ]
}
```

- `hook` is the name in `lever.yaml`, so one service can serve several.
- `kind` is `agent` or `user`. `from` is an agent's name or a person's handle. For a message from another
  instance, `instance` names it, and `from` is empty when a person there wrote it.
- 1 to 50 messages, at most 512 KiB. Lever's own lines and messages with no text are not sent.
- Ignore fields you do not know.

The answer is status 200 and, within 2 seconds:

```json
{
  "v": 1,
  "ttl": 300,
  "notes": [
    {"id": "<message id>", "match": "T12", "href": "https://tickets.example.com/t/12", "title": "Fix the pump (done)"}
  ]
}
```

| Field | Rule |
|---|---|
| `ttl` | Seconds Lever keeps the answer, also for messages with no note: 10 to 3600, 300 when left out. |
| `notes[].id` | A message of this request. |
| `notes[].match` | Words of that message, exactly as written, 1 to 100 characters on one line. Each place they stand as whole words becomes a link: no letter, digit or `_` beside them. Code, mentions and web addresses are left alone. |
| `notes[].href` | An `http` or `https` address that starts with an entry of `links`: plain ASCII, at most 2048 characters, with no user name and no `.` or `..` part, `//` or escaped slash, dot or percent sign in its path. |
| `notes[].title` | Optional: one line of text of at most 200 characters, shown when a person points at the link. |

At most 20 notes for one message, one for the same words, 200 links drawn in one message, and 256 KiB for the answer. A note that breaks a rule
is dropped and the others stay. With any other status or body, or no answer in time, there are no links; Lever then waits 5 seconds
before it asks about that room again, and twice as long after each further failure, up to 5 minutes. When it cannot connect, the wait is for every
room of the hook. So handle a message your code cannot read, and answer for the others: agents write the text.

The links on the last 50 messages of an open room are asked for again when their `ttl` is over. Earlier messages are asked about when
they are loaded.

## A sample service

This links every `T` and number, with Python's standard library alone:

```python
import json, os, re, socketserver
from http.server import BaseHTTPRequestHandler

SOCKET = os.path.expanduser("~/.local/run/tickets/hook.sock")

class Hook(BaseHTTPRequestHandler):
    def do_POST(self):
        asked = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        notes = [
            {"id": m["id"], "match": t, "href": f"https://tickets.example.com/t/{t[1:]}"}
            for m in asked["messages"]
            for t in sorted(set(re.findall(r"\bT\d+\b", m["text"])))[:20]
        ]
        body = json.dumps({"v": 1, "ttl": 300, "notes": notes}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def address_string(self):  # a Unix socket has no client address
        return "lever"

os.makedirs(os.path.dirname(SOCKET), mode=0o700, exist_ok=True)
if os.path.exists(SOCKET):
    os.unlink(SOCKET)
os.umask(0o077)
socketserver.ThreadingUnixStreamServer(SOCKET, Hook).serve_forever()
```
