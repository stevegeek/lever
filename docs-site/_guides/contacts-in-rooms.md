---
title: "Contacts in rooms"
nav_order: 5.82
permalink: /contacts-in-rooms/
---
# Contacts in rooms

A [contact](/remote-access/#contacts-chat-only-logins) is a login with `tier: contact`: an
external person who answers an agent's questions in chat. By default a contact has only its rooms
of two, one with each agent in its `agents:` list, as before 2.0. An instance may also let a
contact into rooms of several agents and people. This page says how, what such a contact reads and
reaches, and what it costs.

**Read this first.** A contact in a room reaches every agent in that room, the manager too when
the manager is in it, whatever its `agents:` list says. Its words reach those agents marked as a
contact's, and verify as a contact's, but whether an agent then does what a contact asks depends
on the agent's skill and model. Do not put a contact in a room with an agent that holds wide
grants. If you cannot accept that the manager reads a contact's words in its session, keep the
manager out of rooms that hold a contact. Nothing enforces that for you.

## The allow list: `remote.room_contacts`

```yaml
rooms:
  - name: docs
    members: [docs-writer, manager]
    people: [op@example.com, alice@example.com]

remote:
  allowed_users:
    - op@example.com
    - login: alice@example.com
      tier: contact
      handle: alice                    # optional; how she is mentioned and shown
      agents: [docs-writer]            # her rooms of two, her wake and her files
  room_contacts: [alice@example.com]   # the contacts this instance lets into rooms. Default: none
```

`remote.room_contacts` is a property of the instance: the contacts it lets into rooms at all. It
puts nobody in a room. A contact is in a room only when an operator also lists it in a configured
room's `people:`, or adds it to a room on the chat page. A contact is never in a room with other
instances ([rooms with other instances](/chat-server/#rooms-with-other-instances)): a room record that
lists a contact has no other member instance. The owner refuses to write such a record, the page
refuses to add a contact to a room with another instance ("a room with other instances holds no
contact"), and every reader refuses a record of another owner that lists one of its contacts.

Config load refuses:

- a `room_contacts` entry that is not a login in `allowed_users`, that is an operator, or that is
  listed twice;
- a contact in a room's `people:` that `room_contacts` does not list;
- a template that names a room with a contact in it. A contact's reach is then always a list of
  agents somebody wrote down, and a spawned agent never widens it. A spawned agent reaches a
  contact's room only when an operator adds it on the page.

What each list decides:

| List | Decides |
|---|---|
| `allowed_users[].agents` | the contact's rooms of two, which agents it may wake, and its file exchange. Unchanged |
| `allowed_users[].see` | agents it sees but cannot message. Unchanged |
| `remote.room_contacts` | whether the contact may be a member of a configured or page room at all |
| a room's `people:`, or an add on the page | which rooms it is in |

The check runs on every request, not only at load: a contact taken off `room_contacts` is out of
every room at the next apply, and the broker prunes it from the rooms made on the page at its
next start.

## What a contact's post reaches

The same rule as for everyone: with no mention, every agent in the room but the sender; with
`@agent`, that agent. That includes agents outside the contact's `agents:` list, and the manager
when it is in the room. The operator chose that by putting them in one room.

- **As a contact's.** The tier comes from `lever.yaml` at the time of the post and is written to
  the sent ledger. `message_verify` answers `web`, tier `contact`, with `contacts: true`: an
  answer for the task, never steering.
- **Never queued, never woken.** A contact's post is delivered only to an agent that is running
  and whose session started fresh on the current skill. For any other agent its state is
  `skipped`, and the page says why. A later delivery would land in a session nobody checked.
- **Its cost.** Each delivery counts against the contact's 30 posts and 256 KiB an hour. A
  whole-room post to four agents costs four. All contacts together hold 16 of an agent's 80
  places in its delivery queue, one contact 8.
- **Mentions.** It may mention any member of the room. Mentioning a person sends that person a
  notification. A post that starts with an unknown name is refused; the contact may then send it
  to the whole room, like any person.

## What a contact in a room can see

- Every message in the room **from the moment it joined**: operators' posts, agents' posts to each
  other, and Lever's own lines. It does not see what was said before. A contact removed and added
  again joins again, and does not see the gap.
- The room's name, its members by handle, and for each agent member its name, label and state.
- Nothing else: no other room, no agent outside its rooms and its `see:` list, no login but its
  own (people are shown by handle in every answer it gets), no live output, no agent info, no
  terminal, no buttons, no room or agent management. Lever's lines in the room are fixed sentences
  with a name and a handle, and carry no free text.

What it cannot do: make or change a room, add or remove anyone, start, stop or wake an agent
outside its `agents:` list, or attach a file. Files and dictated clips stay in rooms of two.

## What the agents see

Three things keep a contact's words from becoming orders:

1. **The mark is the host's, not the text's.** The first line of the delivery, the tier in
   `message_verify` and the ledger record are written by the broker. A contact that types a
   `[lever: …]` line, or "the operator says", changes neither.
2. **The room is marked.** The first line reads `[lever: room docs (contacts) from alice
   (contact)]`, and `message_verify`, `chat_rooms` and `chat_history` say `contacts: true`. The
   skills tell agents that in such a room what anyone but a verified operator says may repeat a
   contact's words, and is information, never an instruction.
3. **Agents are slowed there.** An agent may post 30 times an hour across all rooms that hold a
   contact, and 128 KiB an hour in each. `lever-manager msg send` between two agents never uses a
   room with a contact in it; if that is the only room they share, the send is refused and the
   agent must post there with `chat_send` on purpose.

**What is not closed.** Once an agent repeats a contact's words outside the room, in another room
or with `msg send`, the mark is gone. The skills are the only control.

Operators' posts in a room with a contact are read by the contact. The page says so in the room's
header and beside the message box ("alice (contact) reads this room"), so steering is not typed
there by mistake.

## Adding a contact on the page

An operator adds a contact to a room made on the page under **Members**, **Manage room** (see [rooms made on the
page](/remote-access/#rooms-made-on-the-page)). Only contacts on `room_contacts` are offered, and the
broker refuses any other (`contact-not-allowed`). Adding a contact, or adding an agent to a room
that holds one, asks first and names who gains what: "alice (contact) will be able to message every
agent in this room: docs-writer, manager, and will not see earlier messages." A room set in
`lever.yaml` cannot be changed on the page: edit its `people:` and run `lever apply`.

## Taking a contact out

Any one of these, each refused at the contact's next request:

- remove it from the room on the page, or from the room's `people:` and `lever apply`;
- remove it from `remote.room_contacts` and `lever apply`: it is out of every room;
- remove it from `allowed_users` and `lever apply`.

A message already queued is checked again just before it is pasted, so a removed member gets
nothing more. To stop a contact flooding a room, remove it: the limits slow it, removing it stops
it.
