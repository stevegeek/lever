---
title: "Credentials & capabilities"
nav_order: 5.4
parent: Security model
permalink: /security-model/credentials/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 6. Credential blast radius, and the capability broker

**The risk.** A model credential in a container is ambient, shared and long-lived: with open internet
egress ([§8](/security-model/compromise/)), one prompt-injected agent could read it and use the
operator's account beyond the jail. So Lever puts none there, and no setting does: every agent, the
manager included, reaches the model through the broker.

**The mechanism.** A host-side capability broker holds the raw credential and never projects it
into a container. Agents present their mTLS identity and exchange it for a short-TTL, CN-bound,
typed Ed25519-signed capability token (`internal/cap/token`) scoped to what their policy allows.
Constraints are fixed at mint; there is no holder-side attenuation. The broker is reachable only via
the allowlisted host alias and is the sole minter, so a worker's token is strictly weaker than the
manager's and a delegated token is an online mint, never an offline hand-off. §6.1 covers the
model; §6.2 lists what the broker enforces.

### 6.1 The model credential

An agent holds only a short-lived, CN-bound `capability(llm)` token and routes the model through the
broker `/llm` proxy, which strips the token and injects the real credential host-side. **`egress:
closed`** on one worker or one template then seals that agent's outbound network to the broker
alone. On the whole instance it leaves the broker and the host ports in `manager.allow_ports`
([§2.2](/security-model/jail/)).

**The Claude Code environment.** The boot command drops `CLAUDE_CODE_OAUTH_TOKEN` and
`CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST` from the environment Claude Code starts with, so an image that
sets one cannot take an agent off this path.

**A Console key: `broker.api_key_file`.** Sent upstream as `x-api-key`.

**A subscription token: `broker.oauth_token_file`.** The `/llm` proxy rebuilds the upstream request
from an allowlist of headers with `Authorization: Bearer <token>` and the OAuth beta, and passes back
only an allowlist of answer headers (the rate-limit headers among them; no organization id, cookie or
trailer), so no account identity of the subscription reaches an agent. The token is read from its
`0600` file on every call (`internal/broker/llmproxy.go`), so rotating it needs no restart and a file
that loses its mode fails closed.

**Residual.** Every agent's calls are the credential owner's usage: a compromised agent can spend it
through its capability until the agent is revoked or its budget is reached.

### 6.2 What the broker enforces

The capability model itself (identities, minting, delegation, revocation) is described in
[capabilities](/capabilities/). The properties the code enforces:

- **Capabilities are mTLS-CN-bound and non-transferable.** Every token carries an intrinsic check
  `caller == bound_agent` (`internal/cap/token/token.go`); the broker authenticates the caller from
  its verified client-cert CN and fails closed without one (`ca.RequireAgent`, called first on
  `/request`, `/llm` and every brokered tool route). A stolen token is useless without that agent's
  private key, which is generated in the container and never leaves it.
- **Per-call epoch and revocation are the real cut, not the TTL.** The grant TTL (24h by default;
  `broker.grant_ttl`) is only a backstop. On **every** call the broker re-checks the live revocation
  set and `MinEpoch` (`/revoke` and `/bump-epoch`, persisted across restarts), so revoking an agent
  or bumping the epoch denies its outstanding tokens immediately, for the `/llm` proxy and for
  first-party tool calls.
- **Constraints can only narrow, and only the broker mints.** `/request` validates each requested
  constraint against the tool's `AllowedValues` (fail closed) and bakes it into the signed token as
  an equality check on that request parameter, so the capability is usable only for that exact value.
  There is no offline way to widen a token, and a tampered token fails Ed25519 signature
  verification.
- **Forged identity headers are scrubbed.** The broker deletes every inbound `X-Lever-*` header
  before processing a tool call (`internal/broker/gateway.go`), then sets `X-Lever-Caller` itself
  from the verified CN.
- **The admin surface is loopback-only, and unauthenticated.** `/register`, `/revoke`, `/bump-epoch`,
  `/bootstrap`, `/epoch` and `/worker-ticket` are protected solely by the loopback bind:
  `Broker.ServeListeners` **refuses to serve** unless the listener it was handed reports a loopback
  address. Any process on the host can call them. The jail is kept from them by the egress chain
  alone, since the host alias reaches all host loopback; see the guest-reboot limit in
  [§2.2](/security-model/jail/).
- **Operator actions are not on the admin port at all.** The routes that write host records for the
  operator or act for the operator (`lever msg send`'s operator note, `lever worker resume`, and the
  chat page's rooms, wake, live output, terminal, buttons, room changes, agent starts and agent
  states) sit on a 0600 unix socket (`.lever-state/operator.sock`), and `ServeListeners` refuses any
  other listener type for it.
- **The jail listener's `GET /version` answers the host lever's version and nothing else.** Any live
  agent identity gets `{"version", "jail_abi"}`: what `lever version` prints (the release and the
  build's commit) and the host's Jail ABI, so `lever-manager version` can tell an agent whether its
  image matches the host. A request without a client certificate, or from a revoked identity, gets
  403. The answer carries no instance id, config hash or path. It does tell an agent the host's exact
  build, and so which fixes the host lever lacks.
- **Manager identities come from two places only.** `/bootstrap`, called by `lever` on the host,
  issues one manager-enrolment ticket per broker process; every later call returns 403
  (`internal/broker/bootstrap.go`). `apply` restarts the broker when it needs the route again. The
  broker's healer issues another ticket when a client proves the key of a manager certificate that
  has lapsed naturally, unless `broker.auto_reenrol` is `off`: never for a revoked identity, at most
  three attempts, ten minutes apart. Both tickets are one-use and go to the manager's own start
  directory in the guest. See [Agent identity & certificates](/agent-identity/).
- **No model credential reaches an agent.** Lever's runtime passes no `ANTHROPIC_API_KEY` and no
  OAuth token to any container, the manager's included.
- **Operator directives authenticate the requester; they mint no capability.** An agent can verify
  that an instruction came from the operator's SSH signing key. A consumed directive hands the agent
  a validated action *descriptor*; the agent still executes it through the ordinary capability path
  of this section, with the same checks at mint and at call. Delivery and verification are enforced;
  call-time enforcement is not. See [§11](/security-model/operator-directives/).

**External MCP servers (broker-fronted).** A `broker.tools` entry with `external: true` is a host
server the broker *fronts but does not spawn*: it registers from config, is gated on the broker's
mTLS listener like any third-party tool (token verified, then **stripped** — the server never sees a
capability), and has no per-server `allow_ports` hole and no `.mcp.json` pointing at the host alias.
Its boundaries:

- **`gate: coarse` is wholesale trust.** One wildcard capability (`{tool,"*"}`) admits every
  MCP call the server exposes, including destructive ones. It is honored *only* for a
  declared-coarse tool — the broker picks the required op per tool, so a wildcard token can
  never satisfy a `fine` tool — and the audit log records the real MCP tool called either
  way. Put sensitive servers behind `gate: fine`.
- **The loopback-backend guard closes a LAN bypass.** The broker proxies host-side, so a
  non-loopback `backend` would hand a jailed agent a path to other hosts *through the
  broker*, circumventing the jail's LAN-drop egress. Config validation rejects it unless the
  tool sets `allow_non_loopback: true`. A first-party tool's backend must be loopback, with no
  opt-out.
- **A service-host tool reaches one pinned machine only.** A tool with `host:` goes to its [service
  host](/service-hosts/) over mutual TLS: the broker presents a client key the jail never sees and
  accepts only the server key `lever.yaml` pins, and the service host enforces its own ceiling of
  tools and operations and holds the credentials. See the [threat
  model](/service-hosts/#threat-model).
- **The gate protects the *jailed agent's* path, nothing more.** Any other host-local
  process can still hit the server's `127.0.0.1` port directly — host processes are already
  inside the host trust boundary; the broker does not claim to sandbox them from each other.

**Host-side tools.** `lever-tool-github` reads a GitHub App private key (regular file, mode exactly
0600, owned by the broker user) and mints 1 h installation tokens, each narrowed to one repository
and the permissions of one operation; it refuses to start when the key or its `-state` directory is
inside `-tree`. It is a first-party broker tool: the agent holds only a capability token, which the
broker verifies and forwards and the tool verifies again. See the [github tool](/github-tool/)
guide. `lever-tool-whisper` holds no credential, but it is a first-party host tool on the same
terms: its `transcribe` operation reads WAV files from the tree root's `.lever-files/whisper/`
(which only the manager can write) for any agent holding the capability. See the [whisper
tool](/whisper-tool/) guide. `lever-tool-tts` holds no credential either; its only operation,
`voices`, is read-only. See the [tts tool](/tts-tool/) guide.

### 6.3 Leaf rotation and the re-read invariant

The mTLS identity this section rests on is a **24h leaf** signed at enrolment; the short life bounds
the exposure window of a leaked agent key to a day. Every long-lived broker client must re-read the
rotating leaf per TLS handshake. The lifecycle (enrolment, renewal, the two long-lived clients, and
the failure mode when the invariant is broken) is on [Agent identity &
certificates](/agent-identity/).
