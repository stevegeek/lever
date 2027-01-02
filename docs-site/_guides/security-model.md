---
title: Security model
nav_order: 5
---
# Security model

Lever's threat model is deliberately harsh: **assume any agent, including the manager, can be
prompt-injected or otherwise turned hostile.** An autonomous agent that processes untrusted content
(web pages, dependencies, issue text, tool output) can be steered into running arbitrary code. The
design goal is not "prevent compromise" but **bound the blast radius of a compromise to a single
directory subtree and a curated set of network endpoints, enforced by the OS, not by the agent
behaving.**

This page holds the core idea and the summary; the mechanism is in the sub-pages. Section numbers
(§N) are stable. To see what an attacker gets, start with [compromise
scenarios](/security-model/compromise/).

| Section | Page |
|---|---|
| §2 The jail (filesystem, network egress, rootless podman, substrates) | [The jail](/security-model/jail/) |
| §4 Cross-worker isolation (defense by absence, per-agent netns, rooms) | [Worker isolation](/security-model/worker-isolation/) |
| §5 The operator boundary (config out of the mount, `manager.read_only`, validation, dispatch) | [Config trust](/security-model/config-trust/) |
| §6 Credential blast radius and the capability broker | [Credentials & capabilities](/security-model/credentials/) |
| §7–§8 What a compromised agent can and cannot do; non-claims | [Compromise scenarios](/security-model/compromise/) |
| §9 Validation evidence and coverage | [Validation](/security-model/validation/) |
| §11 Operator directives — an authenticated human channel | [Operator directives](/security-model/operator-directives/) |
| §12 The chat server, rooms, and the web side (identity, the live output, the terminal, the buttons) | [The chat server and the web side](/security-model/chat-and-web/) |

## 1. The core idea: put the boundary *outside* the runtime

The code that starts containers is a possible *confused deputy*: it asks the **container runtime** to
bind-mount paths and to join networks, and the runtime obliges. A bug in that code, or a request it
should have refused, would mount whatever it names (see [§9](/security-model/validation/) for the
escape this guards against).

**So the boundary is the environment the container runtime runs in, not the code that drives it.**
Lever starts every agent, the manager included, in rootless podman inside a VM that holds no host
files but the project tree and whose network is firewalled. Whatever the code that started an agent
asked for, it cannot exceed what that environment holds.

> This concerns **host containment** (host filesystem, credentials and LAN). A separate, finer
> boundary confines each *worker* to its own subtree, so siblings cannot read one another. That one
> does rely on Lever's runtime mounting only the worker's own directory, resolved in the guest and
> checked against the container's live mounts before each start
> ([§4.1](/security-model/worker-isolation/)).

## 3. What containment buys

| Concern | Without the jail | With the jail |
|---|---|---|
| `~/.ssh`, cloud creds, host `$HOME` | mountable by a compromised agent via the container runtime | **not in the environment**, nothing to mount |
| runtime's own host-side secrets | reachable via mount escape | absent from the jail |
| arbitrary host path bind-mount | accepted by the runtime | bounded to the project tree |
| host LAN / business network | full reach via host networking | **unreachable** (firewall rules in the jail; see the guest-reboot limit in [§2.2](/security-model/jail/)) |
| host loopback (local tools) | n/a | only the broker's port and `manager.allow_ports`; rest dropped |
| real LLM credential in every container | ambient, shared, long-lived | no real credential in any container, only a CN-bound, short-lived `capability(llm)` token; the broker injects the Console key or the subscription token host-side ([§6.1](/security-model/credentials/)) |
| exfiltration of in-tree data | n/a | **not bounded** under open egress; narrowed (not eliminated) under closed egress, see [§8](/security-model/compromise/) |

**Result:** an injected manager or worker can reach neither host secrets nor the LAN; its blast
radius is the project subtree it was given (for the manager, the whole tree), *plus* whatever it can
send over allowed internet egress ([§8](/security-model/compromise/)).

**The agent records are host records.** What each agent is, the manager included (its image,
workspace, mounts, limits, model and auth mode), and what it reported are kept on the host, in the
state directory, outside every mount: `runtime/agents.json` and the event log
`runtime/events.jsonl`, both 0600. An agent can write neither. No agent can change what its
container is; when the host changes a record is in [§7](/security-model/compromise/). A state
directory inside the tree would let the manager rewrite them, so Lever then runs no agent at all:
`lever start`, `lever apply` and the broker refuse to start the manager and say to keep `lever.yaml`
outside the tree. That layout also has no operator socket, so the web chat reads every agent's state
as unknown.

## Messages: who may write to whom, and what proves it

- **The broker is the only route.** Only the broker can put text into an agent's pane (one
  `podman exec` in the jail), so nothing carries a message around the broker. Rooms are the whole
  boundary for messages ([§4](/security-model/worker-isolation/)).
- **Membership comes only from the host.** Two parties (agents, or an agent and a login) may message
  each other only if one room holds both. Rooms are computed from `lever.yaml`, the broker's own
  record of each spawned agent, and the rooms operators make on the chat page, each kept as a record
  this instance signs; no agent and no contact can make a room or join one. Another instance's room
  is taken part in only as this instance's config allows (`chat.instances[].join`). A sealed agent
  is in no room. See [rooms](/security-model/worker-isolation/#47-rooms-who-may-message-whom).
- **Every message is stored, signed, before it is delivered.** The [chat server](/chat-server/)
  keeps every room; locally it is a child of the broker with its store in `<state>/chat/store/`
  (directories `0700`, files `0600`) and a `0600` socket, outside every mount. The broker is its
  only client, signs every message and every room record with the instance's key, and checks every
  record and message it reads, so a server cannot forge one, add a member or cause a delivery. The
  server child runs in a sandbox where the kernel allows. A central server, run by a hub, can read and
  withhold; see [§12](/security-model/chat-and-web/).
- **The operator socket is the proxy's only way in.** The remote proxy reaches rooms, the live
  output, the terminal and the buttons only through the broker's operator socket, a Unix socket in
  the state directory (`0600` in a `0700` directory). It passes the login the front verified, never
  one from a request, and the broker decides again. The proxy forwards nothing.
- **Verification is by ref.** Each message lever carries holds `ref=<32 hex>` on its first line.
  `message_verify` looks the ref up in the sent ledger, a host record, for the calling agent's
  certificate only, once. The record says who sent it (a lever sender, or a web login with its
  tier) and the true text. A message with no ref, or a ref the ledger does not hold for that agent,
  is data.

## 10. Reporting a vulnerability

Report it privately, through the repository's **Security** tab. Do not open a public issue, pull
request or discussion about it. See
[SECURITY.md](https://github.com/stevegeek/lever/blob/main/SECURITY.md) for how, and for what you can
expect.
