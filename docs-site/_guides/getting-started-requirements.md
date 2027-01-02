---
title: "System requirements & sizing"
nav_order: 2.05
parent: Getting started
permalink: /getting-started/requirements/
---
# System requirements & sizing

What a host needs to run a lever instance, how to size the jail for your agents, and a profile for
small machines. The times and sizes are typical values, not guarantees. `lever doctor`'s
*last bring-up* row shows the total and the slowest steps of your own last `apply` or `start`, and
`LEVER_TRACE=1` times every command.

## Host requirements

| | Minimum | Recommended |
|---|---|---|
| CPU | 2 cores | 4 cores or more |
| RAM | 8 GB (jail VM 3-4 GiB) | 16 GB (jail VM 6-8 GiB, for 3 or more workers at once) |
| Free disk | 30 GB | 50 GB or more |
| Disk type | SSD. A hard disk works, but the first image load takes many minutes | NVMe SSD |
| Network | Needed for the first boot (see [what the first boot downloads](#what-the-first-boot-downloads)) and for the agents' model calls | |

The host keeps the jail VM's memory for as long as the VM runs, so leave the host itself 2-4 GB
beside it.

## Where the memory goes

All agents run in one VM (Lima) or machine (OrbStack). Its memory holds:

| Part | Memory |
|---|---|
| The Ubuntu guest itself | 0.2-0.3 GB (less with `guest_profile: small`) |
| Each agent (manager or worker): Claude Code and lever's sidecars | 0.3-0.6 GB idle; 1 GB or more in a long session |
| Each agent's work (builds, test suites, language servers) | 0.2-0.5 GB, often more |

A starting point for the jail VM's `memory`:

| Agents running at once | VM memory |
|---|---|
| Manager + 1 worker | 3 GiB at the least, 4 GiB to be comfortable |
| Manager + 2 workers | 4 GiB with `guest_profile: small` and per-agent limits, else 5 GiB |
| Each further worker | + 1 GiB, more for heavy workloads |

`memory` below 2 GiB is refused. CPU matters less: agents mostly wait on the model, with bursts for
builds and tests. Lever limits each container to 2 CPUs unless you set `resources.cpu`. A CPU limit
only slows a container, so on a host that runs nothing else you can give the VM all of the host's
threads (`cpus`) and set `cpu: none` on each agent.

## Disk

- **The agent image** is the largest item: about 1 GB, more for an instance image that adds
  toolchains. It is stored three times (the host's Docker store, the jail's podman store, and
  podman's copy for the rootless user), and more while an old and a new image coexist.
- **The Lima VM disk** is sparse and grows up to `disk` (default `24GiB`). The Ubuntu cloud image
  Lima caches on the host is about 0.9 GB.
- **On the host:** the instance's `.lever-state` (logs, ledgers and the chat store, small).

## What the first boot downloads

- **Lima:** the Ubuntu 26.04 LTS cloud image (about 0.9 GB), once per host. **OrbStack:**
  OrbStack's Ubuntu 26.04 (`ubuntu:resolute`) machine image.
- **In the guest, with apt:** `podman`, `uidmap`, `passt`, `fuse-overlayfs`, `dbus-user-session`,
  `iptables`, `curl` and `netcat-openbsd` when any is missing, and the
  guest release's HWE kernel (`linux-generic-hwe-26.04`) with `guest_kernel: hwe`.
- **The agent image** is not downloaded by the jail: `lever start` copies it in from the host. Building
  it with `make lever-image` downloads its base image, Debian packages and Claude Code.

With `egress: closed` the first boot works the same: lever installs the packages before it applies the
egress rules. Afterwards the guest cannot reach the Ubuntu mirrors.

## Typical bring-up times

| | Lima | OrbStack |
|---|---|---|
| First boot (new VM, packages, image load) | 10-15 minutes | somewhat less: no VM image to fetch |
| `lever start` after `lever stop` (VM boot, manager resume) | 1.5-2 minutes | about 1 minute |
| `lever start` with the manager running (check and attach) | 5-15 seconds | a few seconds |
| A worker start | 10-30 seconds | 10-30 seconds |

The VM boot takes 20-40 seconds on Lima and a few seconds on OrbStack. A changed agent image adds its
load time to the next apply, minutes on a slow disk.

## The `examples/lever-dev` sizing is not a guide

`examples/lever-dev` sets `cpus: 8`, `memory: 24GiB` and `disk: 120GiB` because its manager runs
`nested_virt` and starts whole Lima VMs inside the jail to test lever itself. An ordinary instance
needs a fraction of that; start from the tables above.

## Cap a manager that runs heavy work

Unset, `manager.resources` leaves the manager container without a memory limit. When the manager
itself runs nested VMs (`nested_virt`) or large builds and test suites, a runaway job can then use
up the whole guest: the guest's kernel kills whatever it picks (a worker, podman), or the
guest stalls or panics under memory pressure. Set
[`manager.resources`](/reference/config/#manager) so that the out-of-memory kill stays inside the
manager's container and the guest and the workers keep running:

```yaml
cpus: 8
memory: 24GiB
nested_virt: true
manager:
  resources: { memory: 18GiB, cpu: "6" }
```

For a guest sized like `examples/lever-dev` (24 GiB and 8 CPUs, a manager that starts Lima VMs
and compiles large Go packages), 18 GiB and 6 CPUs leave about
6 GiB and 2 CPUs for the guest and a worker. Size the limit as the guest's `memory` minus the guest and the workers
you run at once (the table [above](#where-the-memory-goes)); a nested VM's memory counts against
the manager's limit, since its QEMU runs inside the manager's container. Limit the jobs too where
you can (`GOMEMLIMIT`, a build's parallelism), so that one build does not take the manager with
it.

A change to the limits reaches the manager at its next start: `lever stop && lever start` applies
it, on the same conversation.

These limits do not stop the *host* from swapping the VM's memory out, which can hang the guest: see
[keeping the VM out of host swap](/operations/#keeping-the-vm-out-of-host-swap).

## A small-machine profile

For a 2-core host with 8 GB of RAM and an SSD, running a manager and one or two workers (Lima):

```yaml
cpus: 2
memory: 4GiB
guest_profile: small        # trim the guest's services, add zram swap
manager:
  image: lever.local/lever-claude
  resources: { memory: 1536MiB, cpu: "1.5" }
workers:
  - name: worker
    dir: workers/worker
    resources: { memory: 1GiB, cpu: "1" }
broker:
  max_running_workers: 1
```

What each part does:

- **`guest_profile: small`** disables guest services a jail does not use, which saves memory and CPU,
  and adds zram swap (half of the VM's memory, compressed in RAM), so a short memory spike swaps
  instead of the kernel killing an agent. `lever doctor`'s *guest swap* row warns when that swap is
  not on. The guest then no longer installs security updates by itself: update it now and then
  (`limactl shell lever-<name> sudo apt-get update`, then `... apt-get upgrade`). The full contract is
  in the [`guest_profile` row](/reference/config/#top-level).
- **`resources`** caps each agent container. A worker that hits its memory limit is killed alone and
  does not take the manager with it. A change reaches the manager at its next start
  (`lever stop && lever start`, on the same conversation), and a worker only when it is recycled, or
  purged and started again.
- **`broker.max_running_workers`** makes the broker refuse another worker with a message the manager
  can act on (suspend or stop one first), instead of letting the VM run out of memory.

The broker also counts memory limits: all running workers' `resources.memory` must fit in `memory`
less the manager's limit and 1 GiB for the guest
([`broker.memory_budget`](/reference/config/#broker)). Here that is 1.5 GiB, so a second worker needs
`max_running_workers: 2` and `resources.memory` of 768 MiB or less on each.

`cpus` and `memory` apply only when Lima creates the VM. When an existing VM differs, `lever apply` and
`lever start` warn, and the *VM size* row of `lever doctor` and `lever health` fails. To recreate the VM
and keep the manager's conversation: `lever conversation backup`, `lever destroy`, `lever start`, then
`lever conversation restore`. Workers' conversations go with the VM. `guest_profile` applies to an
existing VM at the next `apply` or `start`.

On OrbStack, set the memory and CPU limits in OrbStack's own settings. `resources` and
`max_running_workers` work there too; `cpus`, `memory` and `guest_profile` are Lima only.
