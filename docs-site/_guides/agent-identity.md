---
title: "Agent identity & certificates"
nav_order: 4.5
permalink: /agent-identity/
---
# Agent identity & certificates

Every call an agent makes to the capability broker (a capability, a brokered tool, `/llm`, a message) is
**mTLS, with the agent's own certificate**. Every capability token is bound to that certificate's name. It lives for
**24 hours**, so a stolen agent key is of use for a day at most; revoking the agent cuts it off at once
([security model §6](/security-model/credentials/)).

You do nothing for this in normal use. Read on to understand a failure, or to write a program that calls the broker from
inside an agent.

## Enrolment, once

1. The broker makes a **single-use ticket** for the agent. It is mounted read-only at `/run/lever`, in that agent's
   container only, never in the project tree.
2. The agent makes its key pair **inside its container** and sends a signing request with the ticket. The private key
   never leaves the container.
3. The broker signs the certificate. The ticket is bound to the agent's name, so it cannot get a certificate for another
   one, and it cannot be used twice. An unused ticket expires after 10 minutes.

## Renewal, every 12 hours

`lever-agent init`, the container's first process, keeps a renewer running that replaces the certificate every 12 hours.
The broker renews its own 24-hour certificate in the same way.

**A long-running client of the broker must read the certificate again for each new connection.** One that reads it
once works for 24 hours and then fails on every call, while the broker is healthy. A command that runs once may read
it once.

## The two long-running clients

{% raw %}
```mermaid
graph LR
    subgraph container[Agent container]
        CC["Claude Code<br/>holds no certificate"]
        GW["lever-agent gateway<br/>127.0.0.1:8462"]
        SC["lever-agent serve-capability"]
        RN["renewer<br/>every 12h"]
        LEAF[("certificate and key<br/>24h")]
    end
    BK["Capability broker (host)"]
    CC -->|"loopback: brokered tools, /llm"| GW
    CC -->|"MCP over stdio"| SC
    GW ==>|mTLS| BK
    SC ==>|mTLS| BK
    RN -->|writes| LEAF
    GW -.->|reads for each connection| LEAF
    SC -.->|reads for each connection| LEAF
```
{% endraw %}

- **The gateway.** Claude Code reads a client certificate only when it starts, so it cannot follow one that changes. It
  holds none: its tool calls and its model calls go to the gateway on loopback, which adds the certificate.
- **The capability server** gives Claude the `lever-capability` tools (capabilities, chat, `message_verify`) and calls
  the broker itself.

## When every brokered tool fails at once

Run `lever doctor` on the host. If the broker is healthy and only one agent fails, restart that agent: it keeps its
conversation.

## Identity and operator directives

[Operator directives](/operator-directives/) are bound to an agent's name and to its enrolment, so a directive for one
life of an agent does not hold for the next ([§11.4](/security-model/operator-directives/)).
