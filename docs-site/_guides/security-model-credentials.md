---
title: "Credentials & capabilities"
nav_order: 5.4
parent: Security model
permalink: /security-model/credentials/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 6. Credential blast radius, and the capability broker

**The exposure (subscription mode).** Every agent receives the credential read from
`manager.credential_file` as `CLAUDE_CODE_OAUTH_TOKEN` in its container's environment. Lever's own
runtime reads the file on the host at each start of every agent, the manager included, and passes
it through an env file (below). Every agent therefore holds the real, long-lived OAuth token. Combined with open internet egress for
the model API ([§8](/security-model/compromise/)), a single prompt-injected worker can read the
token and exfiltrate it, impersonating the operator's account beyond the jail. The token is ambient,
shared, and long-lived: the highest-value secret in the system. This applies to `llm_auth: subscription` only (§6.1).

**How the token travels.** The runtime reads the token from `manager.credential_file` at
each start and refuses one that is empty or holds a line break or control character. A fixed
script in the VM writes it from stdin to `/run/user/<uid>/lever/env/<agent>.env` (mode 0600, in a
0700 directory on the run user's tmpfs); it never appears on a host or guest command line.
`podman create --env-file` reads it, and the runtime removes the file right after `podman create`
returns, on success and on failure, before the container is initialized or started. If the removal
fails, the container is removed with `--force` and the start fails. A broker that stops between the
staging and the removal leaves the file behind, so the broker removes the whole env directory when
it starts, before it serves any start. A failed create's error output is never quoted in a wire
answer.

**Residual.** The token is in the container's environment, so the agent can read it (it must, to
use it). Podman also keeps a container's environment in its own state on the VM's disk until the
container is removed. Suspend, stop and delete all remove an agent's container. Lever never prints a container's environment (`podman inspect` is not run for
it). The fix is `broker.oauth_token_file` in an api-key instance (§6.1), which keeps the token on
the host.

**The mechanism.** A host-side capability broker holds the raw credential and never projects it
into a container. Agents present their mTLS identity and exchange it for a short-TTL, CN-bound,
typed Ed25519-signed capability token (`internal/cap/token`) scoped to what their policy allows.
Constraints are fixed at mint; there is no holder-side attenuation. The broker is reachable only via
the allowlisted host alias and is the sole minter, so a worker's token is strictly weaker than the
manager's and a delegated token is an online mint, never an offline hand-off. §6.1 covers the
api-key mode and the mixed-instance residual; §6.2 lists what the broker enforces.

### 6.1 Api-key mode and the mixed-instance residual

An agent in **`llm_auth: api-key`** mode (the default) holds only
a short-lived, CN-bound `capability(llm)` token and routes the model through the broker `/llm` proxy,
which strips the token and injects the real Console key host-side. Such an agent **never receives a
real Anthropic credential**. Adding **`egress: closed`** (valid only for a uniformly api-key instance)
then seals outbound network to the broker alone ([§2.2](/security-model/jail/)), closing the §6 blast radius entirely for that
instance. `egress: closed` on a worker or a template does the same for that worker, or that template's
agents, alone.

**Mixed instances are unsupported, rejected at config validation.** The instance's `egress` is jail-wide: a
subscription agent needs open egress, so in a *mixed* instance `egress: closed` could not seal the
api-key agents, and any of them could reach `api.anthropic.com` directly.

**No placeholder.** The manager's token travels like a worker's, through its env
file at each start (§6, above); api-key mode sets no placeholder key.

**A subscription token without the exposure: `broker.oauth_token_file`.** An all-api-key instance
may give the broker a Claude subscription OAuth token instead of a Console key. Nothing changes in
the jail: each agent still holds only its `capability(llm)` token, `egress: closed` still seals the
network to the broker, and the token is in no container. The `/llm` proxy
verifies the capability as before, then rebuilds the upstream request from an allowlist of headers
with `Authorization: Bearer <token>` and the OAuth beta, and passes back only an allowlist of answer
headers (the rate-limit headers among them, so an agent sees how near the subscription is to its
limits; no organization id, cookie or trailer), so no account identity of the subscription reaches
an agent. The token is read
from its `0600` file on every call (`internal/broker/llmproxy.go`), so rotating it needs no restart
and a file that loses its mode fails closed. The residual is the subscription's own: every agent's
calls are the subscription owner's usage, and a compromised agent can spend it through its
capability as it can a Console key's.

### 6.2 What the broker enforces

The capability model itself — identities, minting, delegation, revocation — is described in
[capabilities.md](/capabilities/). This section lists the shipped, code-enforced properties, the
*how* behind §6.1:

- **Capabilities are mTLS-CN-bound and non-transferable.** Every token carries an intrinsic check
  `caller == bound_agent` (`internal/cap/token/token.go`); the broker authenticates the caller from its
  verified client-cert CN and fails closed without one (`ca.RequireAgent`, called first on `/request`,
  `/llm`, and every brokered tool route). A stolen token is useless without that agent's
  in-container private key, which is generated in the container and never leaves it.
- **Per-call epoch + revocation is the real cut, not the TTL.** A generous grant TTL (24h by default;
  `broker.grant_ttl` overrides it) is only a backstop; on **every** call the broker re-checks the live revocation set and `MinEpoch`
  (`/revoke` and `/bump-epoch`, persisted across restarts and seeded at construction). Revoking an
  agent or bumping the epoch denies its outstanding tokens immediately, this is verified for both the
  `/llm` proxy and first-party tool calls.
- **Constraints can only narrow, and only the broker mints.** `/request` validates each requested
  constraint against the tool's `AllowedValues` (fail closed) and bakes it into the signed token as an
  equality check on that request parameter (`internal/cap/token`), so the minted capability is usable
  only for that exact value. The broker is the sole minter, there is no offline way to widen a token,
  and any tampered token fails Ed25519 signature verification.
- **Forged identity headers are scrubbed.** The broker deletes every inbound `X-Lever-*` header before
  processing a tool call (`internal/broker/gateway.go`), then sets `X-Lever-Caller` itself from the
  verified CN, a jail agent cannot forge broker-internal context.
- **The admin surface is loopback-only.** `/register`, `/revoke`, `/bump-epoch`, `/bootstrap`, `/epoch`,
  `/worker-ticket` are unauthenticated and protected solely by binding to loopback. `brokerctl.bindListeners` binds it
  at `127.0.0.1`, and `Broker.ServeListeners` then **refuses to serve** unless the listener it was
  handed reports a loopback address — the one enforcement point, fail-closed, so any future caller
  that binds the admin listener elsewhere is rejected rather than trusted. The jail reaches the
  broker only via the *separate* mTLS jail listener, never the admin port. The routes that write
  host records for the operator or act for the operator (`lever msg send`'s operator note,
  `lever worker resume`, the chat page's rooms, wake, live output, terminal, buttons, room changes
and agent starts, agent states) are not on
  the admin port at all: they sit on a 0600 unix
  socket (`.lever-state/operator.sock`), and `ServeListeners` refuses any other listener type
  for it.
- **The jail listener's `GET /version` answers the host lever's version and nothing else.** Any live
  agent identity (the manager or a worker, no capability) gets `{"version", "jail_abi"}`: what
  `lever version` prints (the release and the build's commit) and the host's Jail ABI, so
  `lever-manager version` can tell an agent whether its image matches the host. A request without a
  client certificate, or from a revoked identity, gets 403. The route is on the mTLS jail listener
  only, not the admin port or the unix sockets, and its answer carries no instance id, config hash
  or path (the loopback `/epoch` keeps those). It does tell an agent the host's exact build, and so
  which fixes the host lever lacks.
- **`/bootstrap` is single-use.** The first manager-enrolment ticket latches the broker; every later
  `/bootstrap` returns 403 (`internal/broker/bootstrap.go`). `apply` tolerates that 403 so re-apply is
  idempotent, but the latch bounds manager-identity minting to one per broker process.
- **No model credential reaches an agent in api-key mode.** Lever's runtime passes no
  `ANTHROPIC_API_KEY`, placeholder or real, and no OAuth token to an api-key agent, the manager
  included; it holds only its `capability(llm)` token.
- **Operator directives authenticate the requester; they mint no capability.** A separate,
  operator-signed channel lets an agent verify that an instruction genuinely came from the human
  operator (its own SSH signing key, held to a similar host-side trust posture as the credentials
  above — own-machine or hardware-backed by default). A consumed directive only ever hands the agent
  a validated action *descriptor*; the agent still executes it through the ordinary capability path
  described in this section, subject to the same `MayObtain`-at-mint and `token.Verify`-at-call
  checks. See [Operator directives](/security-model/operator-directives/) (§11) for the full threat
  model and scope (delivery and verification are enforced; call-time enforcement is not).

**External MCP servers (broker-fronted).** A `broker.tools` entry with `external: true` is a
host server the broker *fronts but does not spawn*: it registers from config, is gated on the
broker's mTLS listener like any third-party tool (token verified, then **stripped** — the server
never sees a capability), and has no per-server `allow_ports` hole and no `.mcp.json` pointing at the host alias. Three
boundaries:

- **`gate: coarse` is wholesale trust.** One wildcard capability (`{tool,"*"}`) admits every
  MCP call the server exposes, including destructive ones. It is honored *only* for a
  declared-coarse tool — the broker picks the required op per tool, so a wildcard token can
  never satisfy a `fine` tool — and the audit log records the real MCP tool called either
  way. Put sensitive servers behind `gate: fine`.
- **The loopback-backend guard closes a LAN bypass.** The broker proxies host-side, so a
  non-loopback `backend` would hand a jailed agent a path to other hosts *through the
  broker*, circumventing the jail's LAN-drop egress. Config validation rejects it unless the
  tool sets `allow_non_loopback: true` (an explicit, reviewed opt-in).
- **A service-host tool reaches one pinned machine only.** A tool with `host:` goes to its
  [service host](/service-hosts/) over mutual TLS: the broker presents a client key the jail never
  sees and accepts only the server key `lever.yaml` pins, and the service host enforces its own
  ceiling of tools and operations and holds the credentials. See the
  [threat model](/service-hosts/#threat-model).
- **The gate protects the *jailed agent's* path, nothing more.** Any other host-local
  process can still hit the server's `127.0.0.1` port directly — host processes are already
  inside the host trust boundary; the broker does not claim to sandbox them from each other.

**Host-side tool credentials (`github`).** The github tool holds its
credential on the host and never projects it. `lever-tool-github` reads a GitHub App private key
(regular file, mode exactly 0600, owned by the broker user) and mints 1 h installation tokens, each
narrowed to one repository and the permissions of one operation; it refuses to start when the key
or its `-state` directory is inside `-tree`. It is a first-party broker tool: the agent holds only a
capability token, which the broker verifies and forwards and the tool verifies again. See the
[github tool](/github-tool/) guide. `lever-tool-whisper` holds no credential, but it is a
first-party host tool on the same terms: its `transcribe` operation reads WAV files from the tree
root's `.lever-files/whisper/` (which only the manager can write) for any agent holding the
capability. See the [whisper tool](/whisper-tool/) guide. `lever-tool-tts` holds no credential
either; its only operation, `voices`, is read-only. See the [tts tool](/tts-tool/) guide.

**No second seam.** The capability broker above is the audited seam for agent lifecycle. No
agent, the manager included, holds a token or socket that starts, stops or reconfigures an agent:
only `lever` and the broker on the host run `podman` in the jail
([§4.2, §4.3](/security-model/worker-isolation/)).

### 6.3 Leaf rotation and the re-read invariant

The mTLS identity this section rests on is a **24h leaf** signed at enrolment; the short life
bounds the exposure window of a leaked agent key to a day, backstopping the per-call epoch +
revocation that is the real cut (§6.2). Every long-lived broker client must re-read the rotating
leaf per TLS handshake. The lifecycle (enrolment, renewal, the two long-lived clients, and the
failure mode when the invariant is broken) is on [Agent identity & certificates](/agent-identity/).
