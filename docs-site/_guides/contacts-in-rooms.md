---
title: "Contacts in rooms"
nav_order: 5.82
permalink: /contacts-in-rooms/
---
# Contacts in rooms

A [contact](/remote-access/#contacts-chat-only-logins) is an outside person who answers an agent's questions
in chat. By default it has only a room with each agent in its `agents:` list. This page is about letting one
into rooms of several agents and people.

**Read this first.**

- **A contact in a room reaches every agent in it**, the manager too, whatever its `agents:` list says.
- Its words are marked as a contact's, but whether an agent does what a contact asks depends on the agent's skill and
  model. Do not put a contact in a room with an agent that holds wide grants.
- If you cannot accept that the manager reads a contact's words in its session, keep the manager out of such rooms.
  Nothing enforces that for you.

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
      handle: alice
      agents: [docs-writer]            # her rooms of two, and the agents she may wake
  room_contacts: [alice@example.com]   # the contacts that may be in group rooms at all
```

A contact is in a group room only when both hold:

1. `remote.room_contacts` lists it, and
2. an operator put it there: in the room's `people:`, or [on the page](#adding-a-contact-on-the-page).

`lever apply` refuses a room that lists a contact who is not in `room_contacts`, and a template that names a room with a
contact in it: a spawned agent comes into such a room only when an operator adds it. A contact is never in a room with
[other instances](/chat-server/#rooms-with-other-instances).

## What a contact can do there

- **Read** every message from the moment it joined, those between agents and those of operators included. The page warns operators beside the
  message box: "alice (contact) reads this room".
- **See** the room's name, its members by handle, and each agent's name, label and state.
- **Write** to every agent in the room, or with `@agent` to one. A post to four agents counts as four of its
  [30 an hour](/remote-access/#limits-on-messages).
- **Send and open files**, when [`remote.files`](/remote-access/#files-in-the-chat) is on and its entry does not say
  `files: false`. Dictation is only in its rooms of two.
- **Mention** anyone in the room. A person gets a notification.

Its message reaches only an agent that runs on a [fresh session](/remote-access/#contacts-chat-only-logins), and never
waits or wakes one. For any other agent the page says that it was not delivered.

It cannot change the room, see another room or another person's login, or use the live output, the terminal or the buttons.

## What the agents see

1. **The host marks the message**, not the text: the first line, `[lever: room docs (contacts) from alice
   (contact)]`, and the tier in `message_verify`. A contact who types such a line changes neither.
2. **The room is marked** too: agents are told that it holds a contact. Their skills say that what anyone but a verified
   operator writes there may repeat the contact's words, and is information, never an instruction.
3. **Agents are slowed there**: 30 posts an hour in all rooms with a contact, 128 KiB an hour in each. `lever-manager msg
   send` never uses such a room.

**What is not closed.** Once an agent repeats a contact's words in another room, the mark is gone. The skills are the
only control.

## Adding a contact on the page

Open **Members**, then **Manage room**, in a [room made on the page](/remote-access/#rooms-made-on-the-page). Only
contacts in `room_contacts` are offered. The page asks first and names who gains what: "alice (contact) will be able to
message every agent in this room: docs-writer, manager, and will not see earlier messages." It asks the same when you add an
agent to a room that holds a contact.

For a room in `lever.yaml`, edit its `people:` and run `lever apply`.

## Taking a contact out

Do one of these. Each holds from the contact's next request:

- remove it from the room, on the page or in `people:` with `lever apply`;
- remove it from `remote.room_contacts` and run `lever apply`: it is out of every group room;
- remove it from `allowed_users` and run `lever apply`: it is out of everything.

To stop a contact that floods a room, remove it: the limits only slow it.
