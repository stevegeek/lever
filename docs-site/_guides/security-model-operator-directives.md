---
title: "Operator directives"
nav_order: 5.7
parent: Security model
permalink: /security-model/operator-directives/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 11. Operator directives: an authenticated human channel

Every human-to-agent instruction (`lever msg`, a relayed email, a file dropped in the tree) arrives as
text, and a correctly hardened agent is *right* to refuse a sensitive one. Operator directives give
the operator a channel an agent can treat as authoritative **without that becoming a prompt-injection
backdoor**.

The load-bearing constraint: the model's own judgment cannot be the security boundary for a feature
whose purpose is to override that judgment. Authoritative-*sounding* prose is exactly what a prompt
injection also produces. So the override is a **signed, host-verified artifact**, delivered as a
pointer and fetched by the agent over its own authenticated channel. The model never checks a
signature; all cryptography is host-side. How to set it up and use it is in the
[operator directives](/operator-directives/) guide.

### 11.1 Three layers and the limit of each

| Layer | Where | What it does |
|---|---|---|
| 1. Delivery gate | Broker, host-side | A forged, unsigned, or altered directive never reaches an agent's inbox. This is a real cryptographic property over the signed artifact. |
| 2. Agent-side live verification | Agent, over its own mTLS channel to the broker | Stops low-effort in-context spoofing by binding consumption to the caller's verified identity. Depends on per-agent network-namespace isolation ([§4.3](/security-model/worker-isolation/)): without it, co-resident agents would share a gateway loopback and this binding would not be trustworthy. |
| 3. Host-enforced action binding | Broker, at tool-call time | **Not implemented.** The broker does not enforce the bound action when the tool is called; execution goes through the agent's ordinary capability path (see scope note). |

> **Scope.** The shipped mechanism delivers authenticated, integrity-protected, replay-proof
> **delivery and verification** of an operator-signed action bound to a specific target agent. It
> does **not** enforce that action at tool-call time. On consume, the broker returns the
> validated action descriptor to the agent, which then makes the call through its ordinary
> capability path — still subject to every existing host-side grant check (`rules.MayObtain` at
> mint, `token.Verify` at call, [§6.2](/security-model/credentials/)). **A directive therefore grants no new capability.**
> Its value is that the request is *provably from the operator*, which lets a hardened agent act on
> operator intent it would otherwise refuse for lack of a verifiable requester — for actions already
> within its standing grants. For the `tool_call` and `approval` kinds, the *execution* boundary
> is model discipline (bar-raising, not host-enforced); call-time enforcement and `approval`'s
> operator-approval gate are not implemented.

The three [kinds](/operator-directives/#directive-kinds) differ in what injected text could steer: a
`tool_call` fixes tool, op and args at signing; an `approval` never elevates beyond standing grants;
an `instruction` is free text with **no host enforcement**, the lowest-trust kind, never authority
that overrides a refusal of a sensitive or outbound action.

### 11.2 Trust model

**Trusted:** the host-side broker, the host CLI, the host filesystem, and each agent's own mTLS
channel to the broker (per-agent netns, [§4.3](/security-model/worker-isolation/)).

**Treated as hostile:** everything inside the jail — any agent (manager or worker),
anything readable from a container. Attackers in this model can inject arbitrary text into any
agent's context and can observe delivered notifications and directive ids; **ids are treated as
public**, not secret.

**Out of scope:** host compromise (as throughout this security model), and the model being
*persuaded* to act within the host's already-permitted actions — precisely why Layer 3 (§11.1)
matters, and why delivery alone does not defend against it.

### 11.3 Mechanism, in brief

The steps are in [the guide](/operator-directives/#how-it-works-end-to-end). What each one protects:

- **The signature is the trust boundary.** The broker verifies it against `allowed_signers` (fixed
  principal, fixed namespace, only exit 0 accepted) over the exact received bytes and parses those
  same bytes, rejecting duplicate JSON keys, so no re-serialize step can smuggle a mismatch through.
- **The socket is defence in depth.** Admin operations arrive on a 0600 Unix socket in the instance
  state directory, unreachable from inside the jail. Every one that carries a statement or an envelope
  (send, list, revoke, selftest) is operator-signed all the same. The read-only `/directive/resolve`
  lookup of an agent's `{cn, generation}` is gated by the socket's mode alone and returns no
  authority.
- **Only a pointer is delivered.** No action content transits the message channel. The broker refuses
  the send, and stores nothing, while the target is not running; if the notice still fails to go out,
  it revokes the directive, so no active directive exists that its target was never told about.
- **Consume is an atomic compare-and-swap** on the caller's verified identity, current generation
  (§11.4), state and time window. Every miss returns a byte-identical opaque `{"error":"not found"}`:
  there is no existence, target or state oracle.
- **A preview is not operator origin.** It passes the same gate with the same miss, returns no token
  or grant, and never sets the consumed state, which any later call-time enforcement (Layer 3) must
  key on. Each is audited and counted, at most 5 per directive.

### 11.4 Identity binding: `{cn, generation}`

A directive binds to the target agent's mTLS **CN plus enrolment generation**, not to a recyclable
slug name. The broker keeps a persistent per-CN generation counter:

- **Bumped** on every genuine `/enrol` — a new occupant of a recycled agent slug — which
  invalidates the predecessor's still-active directives.
- **Established** (set to 1 if unset) on `/renew`, because an agent that restarts with a persisted
  certificate refreshes via `/renew` and never re-hits `/enrol`. Renew never *bumps* the counter —
  that would invalidate an agent's own directives on every routine 12h leaf refresh
  ([§6.3](/security-model/credentials/)).

Consume requires the caller's *live* CN and current generation to match the directive's
`target_agent`, so one agent cannot consume a directive addressed to another, and a recycled slug
cannot inherit a predecessor's pending directives. This gate is only as trustworthy as the mTLS
identity behind it, which is why it depends on the per-agent network namespace of
[§4.3](/security-model/worker-isolation/): with a shared gateway loopback, a compromised sibling
could present as another agent's identity.

### 11.5 Key posture

- **Default, recommended:** the signing key lives on the operator's own machine, or is
  hardware-backed (touch-to-sign). Host compromise then does not imply operator-key compromise, and
  signatures carry real non-repudiation.
- **Key stored on the broker host** is equivalent to "the operator's own machine" *only when that
  host genuinely is the operator's own machine* (e.g. a single-user workstation running the
  instance). Its effective trust reduces to "whoever can invoke the CLI or read the key file on that
  host," it is not hardware-backed, and a compromised host-side tool subprocess could read it.
  Reasonable on a personal workstation.
- **SSH agent forwarding to the broker host is forbidden.** A forwarded agent is a signing oracle: a
  compromised host could use it to sign arbitrary directives without ever extracting the key
  material.
- **Live revocation and break-glass.** Revoking a key is an edit to the `allowed_signers` file — the
  broker shells out to `ssh-keygen -Y verify` per call, so an edit takes effect immediately, no
  restart. `allowed_signers` `valid-after`/`valid-before` can also time-box a key without an edit.
  Because a single lost or rotated key must never lock the operator out, **multiple keys under the
  one operator principal (≥2) is the recommended default**, and `lever directive selftest`
  round-trips a self-signed test directive to catch an `allowed_signers` misconfiguration before it
  matters.

### 11.6 Threat model: attack, defence, residual

| Attack | Defence / mechanism |
|---|---|
| Forged directive placed in an agent's inbox | Layer 1 — never verifies, never stored, never delivered (§11.1). |
| Cross-agent consume (agent A consumes a directive addressed to agent B) | mTLS CN + generation gate at consume; depends on per-agent netns (§11.4, [§4.3](/security-model/worker-isolation/)). |
| In-context spoof — injected text claiming to be a "verified directive" | Structured, bound actions plus the "only a `directive_consume` you emitted yourself, this turn" rule — enforced for bound actions (`tool_call`/`approval`), only bar-raising for `instruction`. |
| Continuation / boundary confusion (attacker text appended after a real consume) | Bound actions carry no free text and the agent acts only on the *returned* action, never on surrounding text. |
| Token or id swap | The action acted on comes only from the consume response — nothing lives outside the signed statement for an attacker to substitute. |
| Replay of an observed directive id | Single-use atomic compare-and-swap plus persistent tombstones plus expiry. |
| Replay after a broker restart | Directive state, tombstones, and per-CN generations persist to disk with atomic writes, loaded before the broker starts. |
| Cross-agent redirection via slug recycling | `{cn, generation}` binding; re-enrolment bumps the generation and invalidates the predecessor's directives (§11.4). |
| Cross-instance replay | The signed statement carries `instance`, the app's **name**, and the broker refuses another name. Two instances of the same name that trust the same key are not told apart by it; what is left is the target's CN and generation. Give instances that share a key different names. |
| Manager→worker authority laundering | Authority does not launder — a directive that must reach a worker is signed for that worker directly; a manager's own message is manager-tier, never operator-tier. |
| Something in the jail reads a directive id off the wire | The broker delivers the pointer into the agent's pane through Lever's runtime. Ids are treated as public anyway, and nothing acted-on ever travels with the pointer. |
| Notification flood (spam ids at an agent) | Per-agent rate limiting; the bootstrap carve-out treats a flood of ids as inert, not a work queue. |
| `directive_check` used as an existence/target oracle | Target-gated, same opaque not-found response as consume. |
| `directive_preview` used as an oracle or to read another agent's directive | Same gate and same opaque not-found as consume; only the target at the current generation reads content. The over-cap `429` is reachable only after that gate. |
| Previewed content treated as authority, or acted on repeatedly without a consume | The reply is marked not consumed and has a different shape from a consume result; the bootstrap rule stays "only a `directive_consume` you emitted this turn". Previews are capped per directive and audited, so content read without a consume is visible to the operator. Bar-raising for all kinds until Layer 3. |
| Stolen operator signing key | Live revocation via `allowed_signers` edit, short default expiry (10m, hard-capped 24h), ≥2 keys recommended, hardware touch-to-sign for the strongest posture (§11.5). |
| `allowed_signers` misconfiguration / operator lockout | `lever directive selftest` plus the multi-key recommendation (§11.5). |

**Residuals:**

- `tool_call`/`approval` execution is model discipline, not host-enforced; Layer 3 (§11.1)
  is not implemented.
- With `directive_preview`, directive content can reach its target without a consume event. The
  audit signal for that is the `previewed` line, not `consumed`. An agent that acts on a preview
  without consuming breaks the bootstrap rule; the host does not stop it (same residual as above).
- The "this turn, you emitted it" property that the bootstrap carve-out relies on depends on the
  harness rendering tool results distinguishably from message text — bar-raising, not a proof.
- The pointer reaches the agent as text in its pane, so whatever can type into that pane (the
  agent itself, an operator's `lever attach`) can hide or delay it around a genuine consume;
  `lever directive list` surfaces a notified-but-never-consumed directive so this is at least
  detectable, not silent.
- A worker-targeted directive is consumable only by that worker: a worker's enrolment
  ticket is staged in the guest runtime dir and mounted into that worker's container alone
  ([§4.1](/security-model/worker-isolation/)), so the manager cannot redeem it and hold the
  worker's CN and generation.

### 11.7 Where this fits

Directives depend on the [jail](/security-model/jail/) (§2) and on the [per-agent network
namespace](/security-model/worker-isolation/) (§4.3), without which the mTLS identity that consume
binds to would not be trustworthy. What a consumed action's *execution* goes through is the
capability broker ([§6](/security-model/credentials/)): a directive authenticates the requester, it
does not widen what the requester may do.
