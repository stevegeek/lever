---
title: "Operator directives"
nav_order: 5.75
---
# Operator directives: an authenticated channel to a running agent

Agents authenticate machines (mTLS, capability tokens), not humans. `lever msg`, a relayed email and
a file in the tree all arrive as text that an attacker could also write, so a hardened agent refuses
sensitive instructions from them. An operator directive is a **signed, host-verified artifact** that
an agent can treat as the operator's word: it gets an opaque pointer, and fetches the content over
its own authenticated channel. The model never checks a signature; all cryptography is host-side.

A directive **grants no new capability**. The agent makes the call through its ordinary capability
path, under the existing grant checks, and the broker does **not** enforce the bound action at
tool-call time: see [§11.1](/security-model/operator-directives/). The threat model is in
[security model §11](/security-model/operator-directives/).

## Setup

**1. Make a key**, outside the mounted tree, and gitignore the private half:

```bash
ssh-keygen -t ed25519 -f operator          # writes operator (private) + operator.pub
```

**2. List it** in an `allowed_signers` file at the instance root, under the fixed principal
`operator@<instance-name>`:

```
operator@myapp ssh-ed25519 AAAA...   # <type> <keydata> copied from operator.pub
```

**3. Name both in `lever.yaml`:**

```yaml
operator:
  allowed_signers: operator_allowed_signers   # inside the instance root, outside tree:
  signing_key: /abs/path/to/operator          # default private key `lever directive send` signs with
  directive_expiry: 10m                       # optional; default 10m
  directive_expiry_max: 24h                   # optional; default 24h, which is also the hard cap
```

The block is optional; with `allowed_signers` unset the channel is disabled. `signing_key` may be
anywhere on the host outside the tree. Every key is in the [config
reference](/reference/config/#operator).

**4. Apply and test** before you need it:

```bash
lever apply
lever directive selftest
# selftest OK: signing key verifies against the broker's allowed_signers
```

`lever doctor` reports an *operator directives* check: unconfigured is a pass; once configured it
verifies that `allowed_signers` has at least one key, that `ssh-keygen` is on `PATH` and, if the
broker is up, that the directive socket exists.

**Keep the key safe:** on your own machine or hardware-backed, with no SSH agent forwarded to the
broker host, and two or more keys under the principal so that a lost one never locks you out.
Editing `allowed_signers` takes effect at once. Detail:
[§11.5](/security-model/operator-directives/#115-key-posture).

## Using it

```bash
# advisory instruction: no host enforcement, keep it rare
lever directive send manager --instruction "Hold all outbound email until I'm back online at 6pm."

# fully-bound tool call: args fixed at signing time
lever directive send worker-a --action '{"kind":"tool_call","tool":"db","op":"read","args":{"table":"orders"},"arg_binding":"exact","uses":1}'

# list what's outstanding
lever directive list --state active

# revoke one before it's consumed
lever directive revoke <directive-id>
```

`<agent>` is the manager (`manager` or the app name), a declared worker or a spawned agent. `send`
prints the exact statement bytes it is about to sign before it sends anything.

- **`--expires`** defaults to `operator.directive_expiry` and may not exceed
  `operator.directive_expiry_max`. The lifetime counts from the send time, not from `--not-before`.
- **`--not-before RFC3339`** sets the start of validity (default: now). A start more than 2 minutes in
  the future is refused, so the flag only absorbs clock skew.
- **`--key PATH`** overrides `operator.signing_key`.

The other flags are in the [CLI reference](/reference/cli/).

**When a send is refused.** The broker stores nothing when the target is not enrolled yet, when it is
not running (bring it up and send again), or when a `tool_call` or `approval` names a tool the broker
does not know. If the notice does not reach the agent, the broker revokes the directive and `send`
exits non-zero with the next step to take.

## Directive kinds

| Kind | Shape | Trust level |
|---|---|---|
| `tool_call` | `tool`, `op` and `args` all fixed at signing (`arg_binding: "exact"`, `uses: 1`), so injected text has no argument to steer. | Authenticated intent; **not enforced at call time**. |
| `approval` | Permits a call the agent's *standing* grants already allow but policy flagged for operator sign-off. | The same. No approval gate at call time exists. |
| `instruction` | Free-text advisory guidance. | The lowest: the operator's steer, never authority that overrides a refusal of a sensitive or outbound action. Keep it rare. |

## How it works, end to end

1. **Sign.** `lever directive send` asks the broker for the target's current `{cn, generation}`,
   builds a canonical JSON statement (target, validity window, action) and signs it with the SSH
   key, namespace `lever-operator-directive@lever.dev`.
2. **Submit.** The exact signed bytes go to the broker over a **0600 Unix socket** in the instance
   state directory.
3. **Verify and store.** The broker verifies the signature with `ssh-keygen -Y verify` against
   `allowed_signers`, parses the *exact* received bytes, validates instance, window and target, and
   stores the directive `active`.
4. **Deliver a pointer.** The agent gets only a notice: the directive id, the `directive_consume` call
   form and a ref that `message_verify` can check. The content never travels in the message channel.
5. **Preview (optional).** `directive_preview(id)` returns the action without consuming it.
6. **Consume.** If the agent decides to act, it calls `directive_consume(id)`. The broker returns the
   action **only if** the caller's mTLS-verified CN and current enrolment generation match the target,
   the directive is active and it is inside its window, and flips it to `consumed` in the same step.

Every miss (unknown id, wrong target, stale generation, already consumed, expired) returns the same
byte-identical `{"error":"not found"}`. A revoked caller gets `403`, a rate-limited one `429`. A
read-only `directive_check(id)` exists too, with the same gate and the same miss.

State persists to `.lever-state/directives.json`, and consume, submit and preview fail closed on a
persistence error. The states are `active`, `consumed`, `revoked`, `expired` and `invalidated`; the
last is set when the target enrols again, since a directive binds to one
[enrolment](/security-model/operator-directives/), not to a name.

### Preview before consume

`directive_consume` is single use, so without a preview "read the request" and "commit to it" are the
same step. A preview has the same gate and the same miss as consume, so it shows nothing that a
consume at the same moment would refuse.

- **Reply:** `{"id", "kind", "consumed": false, "preview": {…action…}, "expires_at",
  "previews_remaining", "note"}`.
- **It is not authority.** The content is under `preview`, never under `action` or `advisory_text`,
  and the reply holds no token and no grant. Only a `directive_consume` result is operator
  authority.
- **Cap:** 5 previews per directive. After that the target gets `429 {"error":"preview limit
  reached: …"}`; the directive is still consumable.
- **Audit:** `directives.log` gets `previewed` (caller, id, kind, count), `preview_denied` for a
  refused lookup and `preview_capped` for a capped call; a malformed, rate-limited or disabled call
  is in `broker.log` only. The `consumed` line records how many previews came first, and
  `lever directive list` shows `previews`.

## What this does NOT do

- It does not grant any capability the target did not already hold.
- It does not make an agent follow an `instruction`, and does not stop one that acts on a preview.
- It does not authenticate manager-to-worker messages. Sign a directive for the worker directly:
  authority does not launder through the manager.
- It does not hide directive ids; ids are public. It protects the content and the single-use,
  target-bound consumption.
- It does not tell two instances of one **name** apart: see
  [§11.6](/security-model/operator-directives/).
