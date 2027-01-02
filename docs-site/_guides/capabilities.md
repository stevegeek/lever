---
title: Capabilities
nav_order: 6
---
# Capabilities: how agents get authority

Agents hold no ambient authority: no API keys in the environment, no open ports to host
services. Everything an agent may do outside its own workspace is a revocable, identity-bound
**capability token** minted by the host-side **broker**; every use is checked and audited.

To set up a tool step by step, see [give agents MCP tools](/getting-started/mcp-tools/). For the
config keys, see the [config reference](/reference/config/). For the threat model, see
[security model §6](/security-model/credentials/).

## Identities: enrolment

Every agent container proves who it is before it can ask for anything:

1. At first boot, `lever-agent init` (the container's first process) generates a key pair **inside
   the container**. The private key never leaves it.
2. It enrols with the broker using a **one-shot bootstrap ticket** the host staged for exactly
   this agent.
3. The broker issues an mTLS client certificate whose **CN is the agent's identity**: `manager`
   for the manager, the worker's name for a worker.

Every later request the agent makes to the broker is authenticated by that certificate. See
[agent identity](/agent-identity/) for renewal.

## Tokens: minting

A capability token is signed by the broker (Ed25519) and names the **tool**, the **operation**, the
agent it is **bound to**, optional **constraints** and the issue **epoch**. It works only over the
mTLS session of the agent it names. It expires after `broker.grant_ttl` (default `24h`), and every
call also checks the epoch and the revocation state, so a revocation does not wait for the expiry.

Agents mint through the **`lever-capability`** MCP server, which every agent container has
([its other tools](/tools/#levers-own-agent-tools) mint nothing):

- `request {tool, op}` mints a token bound to the caller. The agent's `obtain:` list in
  `lever.yaml` decides whether it may have it. The result text is the token.
- `delegate {tool, op, to}` mints a token bound to *another* agent, to hand off. The caller's
  `delegate:` list decides which capabilities it may mint and for whom. The caller need not hold
  the capability itself.

With both, extra `key=value` arguments become constraints fixed in the token. Nobody can change a
token after it is minted.

An `external: true` tool has one of two **gate grains** (`gate:` in its config entry). A first-party
tool is always `fine`.

- `coarse`: one capability covers the whole tool. Mint requests become `op: "*"`, and any operation
  passes.
- `fine` (default): the token names one operation, and `allowed_values` can pin parameters when it
  is minted (for example a `db` capability valid only for `table: users`). A `"*"` token does not
  pass for a fine-gated tool.

### Limiting a grant to values: one tool for several templates

A grant may list the values its holder's tokens are limited to, so a single tool serves several agents
or templates, each held to its own repositories, projects or tables. Only the grants are shown here;
a template has [other required keys](/reference/config/):

```yaml
templates:
  - name: site
    obtain:
      - {tool: github, op: push, values: {repo: [your-org/site]}}
  - name: api
    obtain:
      - {tool: github, op: push, values: {repo: [your-org/api]}}
```

- For each key listed, a token minted with that grant must carry that constraint with one of the
  values. A request that leaves the key out, or names another value, is refused
  (`the grant of ... does not allow`).
- A grant with no `values` is limited only by the tool's own `allowed_values`.
- The limit also holds for a token another agent delegates to the holder.
- A template the manager may spawn must hold no more than the manager does: where the manager's
  grant lists values, the template's must list the same key with some of them.
- If the operation declares its `params`, the keys must be among them. A coarse tool declares none,
  so there a key that no call carries makes the token unusable.
- List a `(tool, op)` once per agent when you use values.

## Using a token: calling a brokered tool

The broker fronts each brokered tool, yours and [the ones lever ships](/tools/), at `/mcp/<name>/`.
The agent passes the token as an extra **`_capability`** string argument on the tool call; the broker
adds this argument to every tool's schema. The broker then:

1. authenticates the caller's certificate,
2. verifies the token: signature, expiry, epoch, tool and operation, that it is bound to the caller,
   and its constraints,
3. removes `_capability` and forwards the call. External servers never see tokens. First-party
   tools receive the token and check it again,
4. writes a `broker.decision` line (allow or deny, with the reason) to `.lever-state/broker.log`.

**When a call is refused** the agent gets a bare `forbidden` (HTTP 403). The reason, such as
`missing capability`, an expired token or a wrong binding, is only in `broker.log`. The agent's fix is
to mint a new token, attach it and try again; if that fails too, read the log. A refused `request` or
`delegate` does tell the agent the reason.

**The token passes through the model's context**, and so through transcripts and logs. That is safe:
it works only with the private key of the container it is bound to. A leaked token shows which tool
and operation an agent was granted, and gives no authority.

**The tool is told who is calling.** On every call the broker sets three request headers itself,
after removing any the agent sent:

| Header | Value |
|---|---|
| `X-Lever-Agent` | the calling agent's name |
| `X-Lever-Template` | its template, when it was spawned from one |
| `X-Lever-Workspace` | the host path of its workspace; the instance tree for the manager |

First-party and external tools get them, so one tool can act for the agent that calls it (for example,
pick that agent's own folder). A [service host](/service-hosts/) gets them too, but does not pass them
on to the MCP servers behind it. They say who is calling; the token still decides what the call may do.
A tool should trust them only when the call comes from the broker: first-party tools check the
broker's secret header, and you should keep an external tool's port reachable by the broker only. The
workspace header tells a third-party tool a path on your host.

## Operator directives are not a capability grant

[Operator directives](/operator-directives/) authenticate *who is asking*; they do not widen
*what the agent may do*. A consumed directive returns an action descriptor, and the agent still
mints and calls under the same `obtain:` and `delegate:` lists.

## The LLM as a capability

An agent's model access is a capability too. Every agent, the manager included, holds only a
`capability(llm)` token, granted automatically and renewed before it expires. The broker's `/llm`
endpoint verifies and strips it, adds the real credential on the host, and streams to the upstream:
`https://api.anthropic.com`, or the proxy you name in
[`broker.llm_upstream`](/reference/config/). The real credential is in no container.

### Who pays: a Console key or a subscription

Set exactly one of the two under `broker:`. Both are `0600` files the broker reads on the host.
`egress: closed`, token budgets, the usage ledger and `lever revoke` work the same with either.

| | `api_key_file` | `oauth_token_file` |
|---|---|---|
| Holds | an Anthropic Console key | a Claude subscription's token (`claude setup-token`) |
| Cost | Console API billing, per token | your Claude subscription: all agents share its limits |
| Status line | no 5-hour and 7-day figures | shows them |
| Rotating it | restart the broker | write the file: it is read on every call |

## Revocation

All of these act on the host:

- **Expiry.** A token dies after `broker.grant_ttl`.
- **`lever revoke <agent>`** cuts that agent off at once, and the cut survives a broker restart. It is
  enforced by the caller's identity on every path: tool calls and `/llm`, minting and delegating,
  messages, worker dispatch, teardown and listing, enrolment tickets, tool listing and certificate
  renewal. Removing a worker from the config is *not* a revocation: see
  [operations](/operations/#changing-config-on-a-running-instance).
- **`lever broker bump-epoch`** makes every outstanding token of every agent invalid at once.
- **`lever worker purge`** (and a recycle) cuts off the certificates of the record it deleted: every
  client certificate of that name issued before the purge is refused, and its unspent enrolment
  tickets are dropped. Unlike after `lever revoke`, the name stays usable and enrols afresh at its
  next start. A delete that fails or is not confirmed leaves the certificates alone, since the record
  may still be resumed.
- **`lever agent destroy`** (and `lever-manager agent destroy`) ends a
  [spawned agent](/operations/#spawned-agents). It drops the agent's grants and revokes its name
  before it touches the workspace or the record; a revocation that is not saved stops the destroy.
  The name is never used again.

A spawned agent's grants are its template's, from its spawn until it is destroyed. A `delegate` to
`template:<name>` holds only for that template's active agents, and the manager's only for those it
spawned.

## Teaching agents the flow

Agents do not know any of this by themselves. `lever init` writes **operator skills** into your
instance tree: SKILL.md files that teach the manager and each worker to mint and attach a token, to
read refusals, and to know when to ask the operator. Run it once per instance, and again after an
upgrade; see [getting started](/getting-started/first-run/#4-scaffold-the-operator-skills-lever-init).
