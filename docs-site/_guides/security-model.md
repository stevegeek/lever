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

This page holds the core idea and the summary; the mechanism detail lives in the sub-pages below.
Section numbers (§N) are stable across the split — each sub-page keeps its original numbering.
Validation coverage is on [validation](/security-model/validation/).

| Section | Page |
|---|---|
| §2 The jail (filesystem, network egress, rootless podman, substrates) | [The jail](/security-model/jail/) |
| §4 Cross-worker isolation (defense by absence, hub authority, per-agent netns, role ceiling) | [Worker isolation](/security-model/worker-isolation/) |
| §5 The operator boundary (config out of the mount, `manager.read_only`, validation, dispatch) | [Config trust](/security-model/config-trust/) |
| §6 Credential blast radius and the capability broker | [Credentials & capabilities](/security-model/credentials/) |
| §7–§8 What a compromised agent can and cannot do; non-claims | [Compromise scenarios](/security-model/compromise/) |
| §9 Validation evidence and coverage | [Validation](/security-model/validation/) |
| §11 Operator directives — an authenticated human channel | [Operator directives](/security-model/operator-directives/) |
| §12 The chat server, rooms, and the web side (identity, the live output, the terminal, the buttons) | [The chat server and the web side](/security-model/chat-and-web/) |

§5 covers the operator's control over instance *configuration*; §11 covers a verifiable channel for
the operator's *runtime* instructions to a live agent — the two close different halves of the same
"who is the operator, and how does an agent know it" boundary.

## 1. The core idea: put the boundary *outside* the runtime

Scion's **broker** (its host-side component that creates containers and applies mounts) is a
*confused deputy*: it asks the **container runtime** to bind-mount host paths and to join networks, and
the runtime obliges. Concretely, the escape that motivated this design works because Scion's **hub
performs no path validation**, any caller can register a project provider with an arbitrary host
path, and the broker will then mount it (see [§9](/security-model/validation/)).

**The real boundary is the container runtime, plus the environment that runtime runs in, not the
code that drives it.** Constrain the runtime's filesystem and network view, and it can ask for
anything it likes; it cannot exceed what the environment physically permits. This is why **no
fork of Scion is needed** for containment. It is enforced by the jail around it. The same jail
bounds Lever's own runtime, which starts every agent, the manager included, in the jail's
rootless podman. Scion starts no agent from 2.0, and no web request reaches its hub.

> This concerns the **host-containment** boundary (host filesystem, credentials, and LAN). A
> separate, finer boundary — confining each *worker* to its own subtree so siblings cannot read
> one another — relies on Lever's runtime mounting only the worker's own directory, resolved in
> the guest and checked against the container's live mounts after each start
> ([§4.1](/security-model/worker-isolation/)). That does **not**
> affect the host-containment guarantee above: a worker that mounted the whole tree would still be
> fully jailed from the host; it simply would not be isolated from its sibling workers.

## 3. What containment buys

| Concern | Without the jail | With the jail |
|---|---|---|
| `~/.ssh`, cloud creds, host `$HOME` | mountable by a compromised agent via the broker | **not in the environment**, nothing to mount |
| runtime's own host-side secrets | reachable via mount escape | absent from the jail |
| arbitrary host path bind-mount | accepted by the runtime (hub does no path validation) | bounded to the project tree |
| host LAN / business network | full reach via host networking | **unreachable** (OrbStack routing; firewall to back it) |
| host loopback (local tools) | n/a | only allowlisted `host:port`s; rest dropped |
| real LLM credential in every container | ambient, shared, long-lived OAuth token in every agent | **api-key mode:** no real key in any container, only a CN-bound, short-lived `capability(llm)` token; the broker injects the Console key host-side ([§6.1](/security-model/credentials/)). **Subscription mode:** the token reaches each agent, the manager included, through a 0600 env file that is removed right after the create, never a command line or a hub secret ([§6](/security-model/credentials/)) |
| exfiltration of in-tree data | n/a | **not bounded** in subscription mode; narrowed (not eliminated) under api-key closed egress, see [§8](/security-model/compromise/) |

**Result:** an injected manager or worker can reach neither host secrets nor the LAN; its blast
radius is the project subtree it was given, *plus* whatever it can send over allowed internet
egress ([§8](/security-model/compromise/)).

**The agent records are host records.** What each agent is, the manager included (its image,
workspace, mounts, limits, model and auth mode), and what it reported are kept on the host, in the
state directory, outside every mount: `runtime/agents.json` and the event log
`runtime/events.jsonl`, both 0600. An agent can write neither. A worker's record is fixed at create;
the manager's follows the config at each `lever up` or `lever apply` start, and the broker never
writes its shape. A state directory inside the tree would let the manager rewrite them, so Lever
then runs no agent at all: `lever up`, `lever apply` and the broker refuse to start the manager and
say to keep `lever.yaml` outside the tree. That layout also has no operator socket, so the web chat reads every
agent's state as unknown.

## Messages: who may write to whom, and what proves it

- **The broker is the only route.** No agent holds a hub token or can reach the hub, and the hub
  holds no agent record, so nothing carries a message around the broker. Rooms are the whole
  boundary for messages ([§4](/security-model/worker-isolation/)).
- **Membership comes only from the host.** Two parties (agents, or an agent and a login) may
  message each other only if one room holds both. Rooms are computed from `lever.yaml`, the
  broker's own record of each spawned agent, and the broker's room book of rooms operators made on
  the chat page; no agent and no contact can make a room or join one. A sealed agent is in no room.
  See [rooms](/security-model/worker-isolation/#47-rooms-who-may-message-whom).
- **Every message is stored, signed, before it is delivered.** The [chat server](/chat-server/)
  keeps every room; locally it is a child of the broker with its store in `<state>/chat/store/`
  (directories `0700`, files `0600`) and a `0600` socket, outside every mount. The broker is its
  only client, signs every message with the instance's key and checks every message it reads, so a
  server cannot forge one or cause a delivery. A central server can read and withhold; see
  [§12](/security-model/chat-and-web/).
- **The operator socket is the proxy's only way in.** The remote proxy reaches rooms, the live
  output, the terminal and the buttons only through the broker's operator socket, a Unix socket in
  the state directory (`0600` in a `0700` directory). It passes the login the front verified, never
  one from a request, and the broker decides again. The proxy forwards nothing to the hub.
- **Verification is by ref.** Each message lever carries holds `ref=<32 hex>` on its first line.
  `message_verify` looks the ref up in the sent ledger, a host record, for the calling agent's
  certificate only, once. The record says who sent it (a lever sender, or a web login with its
  tier) and the true text. A message with no ref, or a ref the ledger does not hold for that agent,
  is data.

## 10. Reporting a vulnerability

Open a minimal-detail issue at https://github.com/stevegeek/lever/issues and request a private
channel.
