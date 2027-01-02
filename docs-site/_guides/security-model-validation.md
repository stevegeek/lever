---
title: "Validation"
nav_order: 5.6
parent: Security model
permalink: /security-model/validation/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## Coverage

Validated (by hand or by an automated gate):

- Containment primitives (§9 below).
- Capability broker, mTLS enrolment, CN-bound capability minting, the six-check `lever acceptance`
  gate.
- Api-key `/llm` strip-and-inject path end-to-end (`make test-apikey-e2e`, OrbStack): the manager's
  claude turn, under rootless podman, routes through the broker, which verifies the capability
  token, strips it, and injects the real (fake-upstream) Console key host-side. The same script
  checks that the real key is in no file under the container home, that the container has no
  `ANTHROPIC_API_KEY`, and, under `egress: closed`, that the jail reaches the
  broker's jail port but not its admin port or the public internet. The script has not been run
  against Lever's runtime (OrbStack).
- Container boot enrols the agent and registers the broker tools over mTLS.
- Mid-session leaf rotation: the agent's leaf is renewed every 12h and every long-lived broker
  client re-reads it per handshake ([§6.3](/security-model/credentials/), [agent
  identity](/agent-identity/)).
- The `lima` backend (`make test-lima-e2e`), on a real VM on a Linux host (QEMU, 9p) so far; not yet
  run under vz/virtiofs:
  - the six `lever acceptance` checks under both egress postures, guest port-forward suppression,
    idempotent closed re-bring-up, and teardown;
  - the manager read-only guard's guest-side live check against rootless keep-id containers:
    namespace ownership, a nested first process refused, the tree mount's pins matched by mount root
    and inode, a directory moved in the guest reported, and one replaced on the host reported or
    followed by its mount (followed on 9p, read-only kept);
  - every line of the broker's and the tools' logs is in lever's log shape, with the test API key in
    none of them.

Not validated:

- Parts of `templates[].egress: closed` and of a spawn's `--input` in a VM. The stack e2e
  (`tools/test/lima-stack-e2e.sh`) checks them. Its checks of the seal, of `/llm`, of suspend and
  resume, of failing rules and of the read-only input have passed in a Lima VM; those of the
  container's capabilities, raw packets, `AF_VSOCK`, the input's modes and a running agent whose
  template closes have not been run. The unit tests load the ruleset and read it back with the real
  iptables in a throwaway network namespace.
- `workers[].egress: closed` in a VM. A closed worker's container is made and sealed by the same code
  as a closed template's agent; the unit tests check that each start and resume of one goes through
  it.
- An agent started by the broker after a guest reboot, before the next `lever start`: nothing checks
  the jail's egress chain there ([§2.2](/security-model/jail/)).
- The in-container claude driving a first-party tool (`/mcp/db/`) end-to-end.
- A running session's pickup of a rotated LLM bearer token (`ANTHROPIC_AUTH_TOKEN`):
  `renewOnce` rewrites `settings.json`, but Claude reads it once at startup.
- A live acceptance check for the §4 isolation guarantee against a real agent start (sibling
  subdirectories, a stray ancestor `.git`). The mechanism is implemented; `lever acceptance` does
  not exercise it.
- The project-tree mount's allow side (exactly the chosen tree is present and nothing else), and
  the manager's MCP reachability.

## 9. Validation evidence

Validated by hand on macOS + OrbStack (Apple Silicon). What was demonstrated:

- **The escape exists without the jail.** From inside an ordinary agent container (no host
  filesystem, no Docker socket), a request to an orchestrator that did no path validation named
  an **arbitrary host path**; starting an agent then drove the container runtime to bind-mount a
  sensitive host directory into a new container, whose files were readable. This is the threat
  the jail closes: even where an agent could drive the code that starts containers, there is no
  host filesystem outside the project tree for it to mount ([§2.1](/security-model/jail/)).
- **Filesystem containment holds with the jail.** An isolated machine has no host home; the host
  secret directories are absent, so the same escape mounts nothing.
- **LAN unreachable; host loopback reachable and clampable.** From inside the jail the LAN router
  was unreachable (100% packet loss) while a host loopback tool server answered via the alias (over
  both IPv4 and IPv6); an egress allowlist then permitted one tool port and dropped the rest, and
  the rule also held for a rootless `--network=host` container; agents run under pasta, whose
  egress re-emerges on the same `OUTPUT` chain ([§4.3](/security-model/worker-isolation/)).
- **The runtime runs inside the jail.** Rootless podman runs containers (native `overlayfs`).

> Validation was performed by checking reachability and file presence by size/permission, never by
> printing secret contents.
