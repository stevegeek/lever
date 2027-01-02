---
title: "The jail"
nav_order: 5.1
parent: Security model
permalink: /security-model/jail/
---
Part of the [security model](/security-model/). Sections keep their original § numbers.

## 2. The jail

The container runtime and every agent run inside one **isolated VM**, on the configured
[backend](/reference/backends/) (OrbStack or Lima). The `lever` binary and its broker run on the
host and drive in. The jail provides two properties.

### 2.1 Filesystem: the secrets are not in the environment

The VM shares none of the host's files except **the project tree** (a single bind mount). Therefore:

- No mount made inside the jail can reach a host path outside the tree. `~/.ssh`, cloud credentials,
  Lever's own host-side state and the rest of the disk **are not in the VM's filesystem at all**.
- This **removes the secret from the environment** instead of fencing an attacker away from a secret
  that is present.

The tree is mounted in the jail at `/lever` (writable). Each agent container then gets only part
of it:

- **The manager:** the whole tree, with the `manager.read_only` mounts
  ([§5.1.1](/security-model/config-trust/)) and, under `nested_virt`, `/dev/kvm` (§2.4).
- **A worker:** its own `dir`, and the shared folders that list it
  ([§4.5](/security-model/worker-isolation/#45-opt-in-shared-folders)).
- **A spawned agent:** its own workspace, with its input directory mounted over itself read-only
  ([§4.6](/security-model/worker-isolation/#46-spawned-agents)), and its template's caches,
  read-only. Under its template's `nested_virt`, `/dev/kvm` too (§2.4).
- **Every agent:** its start directory (its enrolment ticket and its start file) read-only at
  `/run/lever`, from the guest run user's tmpfs, and its home at `/home/lever`, from
  `~/.lever/agents/<project>/<name>/home` in the VM. Neither comes from the tree, so no other agent
  can mount them.

Lever computes these paths, and the manager's tree mount sources, from the agent's name and the
tree at every use and never stores them, so a damaged record cannot aim a mount. Three checks keep
the mounts where they should be: on the host before every start, in the guest before
`podman create`, and from the guest kernel's mount table before the container runs anything. The
last one removes a container whose mounts differ.

### 2.2 Network: the LAN is unreachable; egress is allowlisted

Containers that use host networking share the *jail's* network namespace, not the host's.

- **The LAN is unreachable.** Other devices on the local network (router, NAS, other hosts) cannot
  be reached from the jail; only the host *itself* is, through a runtime alias. Explicit firewall
  rules drop the private and special-use ranges in both postures: `10/8`, `172.16/12`, `192.168/16`,
  **`169.254/16` (link-local/metadata)**, **`100.64/10` (CGNAT/Tailscale)**, and IPv6 `fe80::/10`
  and `fc00::/7` (`internal/egress/allowlist.go`). OrbStack's default routing for an isolated
  machine also keeps the LAN out; re-check that on OrbStack upgrades. It is *not* the
  `--isolate-network` mode, which would also cut the host alias the tools need.
- **The cloud metadata address is refused, not dropped.** `169.254.169.254/32` is REJECTed
  (`icmp-host-prohibited`) just before the `169.254/16` DROP, so a metadata lookup fails at once
  instead of timing out. Its ICMP answer travels over `lo`, so one narrow ACCEPT (`-o lo`, ICMP
  host-prohibited, conntrack `RELATED`) lets it through. It is the only REJECT in the chain.
  `lever acceptance` checks that the address answers "no route to host" while a neighbouring
  link-local address is still dropped.
- **Host loopback services are reachable through the alias** (`host.orb.internal` or
  `host.lima.internal`), which forwards to the host's `127.0.0.1` (on OrbStack over IPv4 and IPv6).
  This is how agents reach the broker without exposing it on the LAN. The alias exposes *all* host
  loopback, so the chain clamps it to the broker's jail port and the ports in `manager.allow_ports`.

**The postures.** The jail-wide **`egress:`** key chooses one:

- **`egress: open` (default):** `OUTPUT` default-ACCEPT. `LEVER_EGRESS` ACCEPTs the allowlisted
  ports on the alias and DROPs the rest of the alias and the private ranges above. **The public
  internet stays open**, for the model API and package installs. See the exfiltration caveat in
  [§8](/security-model/compromise/). On Lima it also ACCEPTs the addresses, ports and protocols on
  the alias where the guest's DNS is answered, read from the guest at apply time and scoped to those
  exact pairs; the closed posture never does. See
  [backends](/reference/backends/#lima--the-non-orbstack-path).
- **`egress: closed`:** the chain also ends in a **catch-all DROP** for both families. Loopback
  destinations (`127.0.0.0/8`, `::1`) are ACCEPTed first, so the jail's own processes keep working.
  Only loopback *destinations*: the guest's own address also leaves over `lo` (pasta's
  `--map-guest-addr` turns an agent's dial of `169.254.1.2` into one), and it falls to the
  private-range DROP. Agents reach the model through the broker.

**What a closed jail can still reach.** The broker's jail port, and **every host loopback port in
`manager.allow_ports`**: those stay open in both postures. A service on such a port that reaches the
internet is a way out, so keep the list empty in a closed instance unless you trust each service
with that. Replies on connections the host opened into the guest (Lever's own control connection)
also pass, in both postures.

**DNS under closed egress.** The catch-all DROP covers DNS, so an agent cannot resolve the alias.
Agents dial the broker by its **resolved alias IP**, and the broker's server certificate carries
that **IP as a SAN**, so TLS still validates (`internal/cap/ca/rotate.go NewServerCertSource`; the IP
reaches the broker in `$LEVER_HOST_ALIAS_IP`).

**How the chain is installed.** All Lever's jail rules live in a dedicated **`LEVER_EGRESS`**
iptables/ip6tables chain that `OUTPUT` jumps to, so a re-apply replaces only that chain and never
touches other rules.

- **The jump is `OUTPUT`'s first rule** in both families, and its only copy. A rule ahead of it
  (an ACCEPT, a RETURN, a goto) would decide packets before the chain saw them. Lever puts the jump
  first in one `iptables-restore` commit per family, so `OUTPUT` is never without it. Other `OUTPUT`
  rules are left where they are: behind the jump they cannot weaken it.
- **The replacement is atomic per address family.** One `iptables-restore --noflush` commit empties
  the chain and loads the whole new ruleset, so the old rules stay in force until the new ones are,
  and a failed commit leaves the old chain in place. IPv6 is committed first and IPv4 last: if the
  IPv6 commit fails, nothing changes; if the IPv4 commit fails, or the apply is interrupted between
  them, IPv6 has the new rules and IPv4 the old, and the error says so.

**Every bring-up verifies the chains; none assumes them.** On an `apply` or `start` of a provisioned
jail, lever reads both families' `LEVER_EGRESS` and `OUTPUT` listings in one guest call and compares
them, rule for rule and in order, with the ruleset it would commit (`internal/egress/listing.go`,
`guest.Snapshot.VerifyEgress`). It leaves them alone only when they match exactly in both families;
anything else (a missing chain, a rule added, removed or changed, another alias or other ports, a
half-applied posture) is rebuilt by the atomic commit above. The provisioning stamp only lets lever
skip re-installing packages and runtimes; it never stands in for the firewall.

The host alias is resolved under the old chain. When that lookup fails and the live IPv4 chain is
closed (its DROP blocks DNS by design), the aliases are read back from the live rules, each from its
own family, with a warning naming them. Under an open or absent chain a failed lookup fails the
apply.

**Limits of the jail-wide chain:**

- **It does not survive a guest reboot, so no agent starts until it is back.** The rules are not
  persisted in the guest, and a Lima guest reboots by itself after a kernel crash while the host's
  broker runs on. Once the rules are in place, lever writes the guest's boot id and pid 1's start time
  to `/run/lever-egress.stamp`, a file only root can write. Every start of an agent's or command run's
  container first compares it with the running boot. When it is missing, names another boot, or cannot
  be read, the start is refused (`jail-rules-missing`) and queued messages stay queued, until
  `lever start` or `lever apply` puts the rules back. Nothing runs in between: a reboot ends every
  container, and podman restarts none. The stamp says that lever put the rules in place in this boot,
  not that nobody removed them since; removing them takes root in the guest.
- **It reads the chains as `iptables -S` prints them.** On an nf_tables guest, a rule written into
  the chain with `nft` itself, in a form `iptables` cannot print back, may not show in that listing
  and is then not noticed. Writing such a rule takes root in the guest.
- **It is only as trustworthy as root in the guest.** On **Lima**, lever's root commands (the
  verification's read included) run as `limactl shell <vm> sudo ...` in the run user's session, and
  the run user has passwordless sudo: a process running as the run user in the VM is root there, and
  can make any root command lever runs, the verification and the full rebuild alike, report or do
  what it likes. On Lima the boundary against a compromised agent is the rootless container it runs
  in (and the VM around it), not the guest's run user. On **OrbStack** root commands run as
  `orb -u root`, without the run user.

**One closed worker or template.** `workers[].egress: closed` and `templates[].egress: closed` give
that worker, or each agent of that template, a second, narrower ruleset in its **own container's**
network namespace (`internal/egress/container.go`), in either posture:

- All three chains of the filter table default to DROP. Out, it ACCEPTs loopback and TCP to the host
  alias's IPv4 address on the broker's jail port only (not `manager.allow_ports`), and REJECTs the
  rest, over IPv4 and IPv6; in, only loopback and replies on that connection. The REJECT is answered
  inside the namespace, so nothing leaves it and a client fails at once.
- The alias address is the one the jail chain was built with, never read from a container.
  `LEVER_EGRESS` still applies to what leaves the guest, so this only narrows: a worker or a template
  cannot open a closed jail (refused at load).
- Lever installs it between `podman init`, which makes the namespace, and `podman start`, which runs
  the image's first process. It reads both families back and compares them with what it installed,
  and checks that the container's first process is the same before and after the start. On a failure
  it removes the container. Every start and resume makes a new namespace and does this again.
- Changing the rules takes `CAP_NET_ADMIN` over the namespace. A closed agent's container is created
  with `--cap-drop=all` and runs as an ordinary user, so none of its processes has that capability,
  and no setuid program gives it, whichever user namespace owns the network namespace.

Its limits:

- If the waiting first process dies between the last check and `podman start`, podman makes the
  container's namespace again, without rules, and the image runs open until the check after the
  start, moments later, removes it.
- If that removal fails, the container lives on: the start has failed, the agent is listed as
  `unproven` and not as closed, and the next resume reads the live rules, removes a container without
  them, and refuses when it cannot.
- The rules are IP rules. Raw link-layer packets, which they do not see, need `CAP_NET_RAW`, dropped
  with the rest. They say nothing about `AF_VSOCK`, the virtual machine's own socket family, which
  the stack e2e probes.
- A closed agent still reaches the model and the broker tools it was granted: a broker tool that
  fetches from the internet is a way out for it.

**The model API under closed egress.** The model API can itself reach out on an agent's behalf, so
the broker's `/llm` proxy holds a closed agent to requests that reach nowhere else
(`internal/broker/llmclosed.go`). An agent is closed here when the jail is, when its own or its
template's `egress` is, when its runtime record says so, or when its record cannot be read. The proxy
reads the body whole (at most 32 MiB, else 413) and refuses, with a 400 in the API's error shape,
logged and counted in the usage ledger:

- an encoded body;
- a `tools[]` entry whose `type` is anything but `custom` (no type is a client tool), so every
  server-side tool: `web_search_*`, `web_fetch_*`, `code_execution_*` and the rest;
- a top-level field outside a fixed list: `model`, `messages`, `system`, `max_tokens`, `metadata`,
  `stop_sequences`, `stream`, `temperature`, `top_k`, `top_p`, `tools`, `tool_choice`, `thinking`,
  `service_tier`, `context_management`, `output_config`, `output_format`. So `mcp_servers`, which the
  API dials, and `container` are refused, and a field the API adds later is refused until the list
  names it;
- any content `source` of type `url`, which the API would fetch;
- a body it cannot read as the API would: not UTF-8, not one JSON object, a key twice in one object,
  or nested past 256 levels.

`GET /v1/models` must carry no body. The only paths the proxy allows are the Messages API, its token
count and the model list, none of which reaches out besides. An open agent's bodies are not filtered.

**Enforcement** of the jail-wide posture lives in the jail's own network namespace. A
**non-privileged** agent container is in a separate namespace from the rules and cannot flush them;
reaching them takes a container or namespace escape, which reduces to the kernel and runtime caveats
in [§8](/security-model/compromise/).

### 2.3 Rootless podman (required)

Lever's own runtime starts every agent, the manager included, in **rootless podman**, and Lever
runs no Docker daemon in the guest. Rootless adds a user-namespace layer around every agent.

On an OrbStack isolated machine it is also the only runtime that works: the machine's seccomp filter
blocks the `bpf()` syscall, which a rootful OCI runtime (`runc`/`crun`) needs to program the
cgroup-v2 device controller, so rootful containers fail with
`bpf_prog_query(BPF_CGROUP_DEVICE) failed: operation not permitted`. This is the isolation hardening
itself, **not** a missing capability. A rootless runtime does not manage device cgroups, so it never
calls `bpf()`.

### 2.4 Substrates: the jail is a contract, not a product

A containment backend must provide a hypervisor boundary between the agent workload and the host
kernel (guarantee 0), no host filesystem beyond the project tree (§2.1), a network namespace Lever
controls with egress enforced in it (§2.2), and a host-reachable broker endpoint. The full contract,
the per-backend guarantee matrix and the Lima template mechanism are on the
[containment backends](/reference/backends/) page. Config validation rejects any backend name that is
not implemented, so a containment posture is never silently substituted.

**Lima operational notes:**

- **`nested_virt: true` widens the host kernel's exposure.** The host's nested SVM/VMX emulation
  is reachable from the guest (it has had CVEs, e.g. CVE-2021-29657). It is off by default; use it
  for dev instances only, and it needs an x86_64 Linux host (the qemu driver; config load refuses
  it on macOS). The top-level key gives `/dev/kvm` to the manager container, and
  `templates[].nested_virt` to the agents of that template: a bind of the guest's `/dev/kvm` to
  itself, a fixed path switched on by a boolean in the agent's record. The records of workers and
  command runs refuse it. So only those agents can reach the guest kernel's KVM ioctl surface. Before each
  start the runtime checks in the guest that `/dev/kvm` is a character device reached through no
  link, and refuses the start otherwise. The record follows the config, so the manager gains or
  loses the device at its next start (`lever stop`, then `lever start`), on the same conversation. A
  worker has no device node and cannot make one in its user namespace. The guest kernel is the boundary
  between agents, so a KVM bug would let an agent with the device break it; a bug in the host's
  nested emulation is a step further, out of the VM.
- **`templates[].nested_virt` puts that risk beside every other agent of the instance.** They share
  one guest kernel. An agent with `/dev/kvm` that exploits the guest's KVM code reaches the other
  agents' homes, workspaces and credentials, and one that crashes the kernel stops them all. The
  setting is off by default, is read from `lever.yaml` or `templates_dir` only, and cannot be given to
  a template the manager may spawn from unless the manager has the device itself. The guest's device is
  mode 0666 while any agent is configured to have it, but the mode gives it to no container: each has
  its own `/dev`, holds the node only when lever binds it there, and cannot make one in its user
  namespace. That rests on the guest's podman configuration, which no agent can write: lever confirms
  the mounts it planned, and does not look for a device that configuration adds. `lever doctor` asks
  the running manager and spawned agents which of them hold it.
  Taking the setting away applies at the agent's next start; the guest's mode goes back to 0660 at the
  next `lever start` when nothing else has it, so a running agent can then open the device no more, but
  keeps what it already has open. Use it for agents you trust as much as the rest of the instance,
  or in an instance of their own.
- **Lima's in-guest kernel attack surface is intentionally widened for rootless runtimes.**
  Provisioning re-enables the unprivileged user-namespace knob
  (`kernel.apparmor_restrict_unprivileged_userns=0`) that Ubuntu ≥ 23.10 disables by default, a
  prerequisite for rootless podman and pasta. This widens attack surface *inside the guest kernel*
  only; the hypervisor boundary (guarantee 0) is untouched. An escalation through this surface
  reaches VM root, not the host, consistent with the [§8](/security-model/compromise/) "containing
  runtime authority inside the jail" stance (in-jail privilege escalation is accepted; the jail's own
  bound is not).
- **The jail VM survives host reboots, and also `lever stop`.** It is destroyed only by `lever
  destroy` (`limactl delete --force`). `lever stop` (`limactl stop`) powers the VM off, its disk is
  preserved, and the next `lever start` resumes it. A long-lived instance therefore keeps the same
  guest state, and any in-guest compromise, across host restarts and stop/resume cycles until you
  destroy it.
- **The egress allowlist (§2.2) depends on the VM and rootless boundary above it.** It assumes the
  agent lacks `CAP_NET_ADMIN` in the VM's *init* network namespace, where enforcement lives. A
  container-to-VM-root escape would let the agent rewrite `LEVER_EGRESS` directly; that escape
  reduces to the kernel and runtime caveats in [§8](/security-model/compromise/).
- **A global Lima config can widen the containment surface beyond what Lever's template requests.**
  `~/.lima/_config/{default,override}.yaml`, if present on the host, is merged into every Lima
  instance's *realized* config, this one included, and could add a mount or port-forward the template
  never asked for. This is a host-operator supply-chain concern, not a guest-exploitable path. The
  backstop is the realized-config check (`Lima.verifyRealizedConfig`,
  `internal/backend/lima/lima.go`): `lever start` fails closed if the VM's merged config (mounts,
  port-forwards, containerd) does not match the template's intent, for an adopted VM and a fresh one.
- **Open-posture IPv6 caveat.** The alias-scoped ACCEPT and DROP rules (§2.2) are emitted only for a
  family whose alias resolved. `host.lima.internal` is typically IPv4-only, so under the open posture
  no IPv6 alias DROP is emitted. If a Lima version or host configuration ever resolves it to a
  *global-scope* IPv6 address, the open posture's protection depends on that address being picked up
  as the resolved IPv6 alias: the unconditional private-range drops (`fe80::/10`, `fc00::/7`) do not
  cover it. The closed posture's catch-all DROP covers IPv6 whatever the alias resolves to.

Both backends run the manager and all workers on **one shared guest kernel**
([§8](/security-model/compromise/)). An OrbStack machine also shares it with OrbStack's other
machines; a Lima VM has its own. Run `lever backends` for the matrix.
