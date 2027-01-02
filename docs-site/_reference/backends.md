---
title: Containment backends
nav_order: 2
---
# Containment backends

A **containment backend** is the substrate that provides Lever's jail. Choose one with the
[`backend`](/reference/config/#top-level) key: `orbstack` on a Mac with OrbStack, `lima` on any other
Mac or on Linux.

## The jail contract

Every backend provides all of these:

0. **A hypervisor boundary between the agents and the host's kernel.** Agents run arbitrary,
   potentially adversarial code. A network, mount or user namespace is not a substitute: one kernel
   exploit would reach everything that shares the kernel. Lever accepts no backend without a VM.
1. **No host files** beyond the project tree.
2. **A network namespace Lever controls**, so that the egress rules hold *outside* the agents'
   containers.
3. **Egress enforced in that namespace**, not by the agent behaving.
4. **A broker endpoint on the host** that the jail can reach, for capability, model and tool traffic.

See [security model §2.4](/security-model/jail/#24-substrates-the-jail-is-a-contract-not-a-product).

## Implemented

`lever backends` prints this table:

| Backend | Kernel | FS bounded by | Egress enforced at | Version-fragile |
|---|---|---|---|---|
| `orbstack` | shared | isolated machine: no host files + project tree mounted at `/lever` | jail netns iptables/ip6tables | true |
| `lima` | separate | VM: no host files + project tree mounted at `/lever` | jail netns iptables/ip6tables | true |

On both, the manager and all workers share the guest's **one kernel**, so a container escape reaches
the whole jail ([security model §8](/security-model/compromise/)).

### `orbstack` — reference

macOS on Apple Silicon with [OrbStack](https://orbstack.dev). Rootless podman and every agent run
inside one OrbStack **isolated machine**, which shares no host files and has its own network
namespace. Lever creates it on Ubuntu 26.04 LTS; an existing machine keeps the release it was created
with. The host alias is `host.orb.internal`.

### `lima` — the non-OrbStack path

A [Lima](https://lima-vm.io) VM, on macOS (`vz`) and Linux (QEMU/KVM), with a kernel of its own. It
boots an Ubuntu 26.04 LTS cloud image pinned by URL and sha256. Needs **Lima 2.0.0 or later**, checked
at every bring-up: an older one forwards guest ports to the host whatever Lever configures. The host
alias is `host.lima.internal`.

Lever uses its own VM template, which differs from Lima's in three ways:

- **One writable mount**, the project tree at `/lever`. Lima's read-only mount of your home is not
  there.
- **No automatic port forwarding to the host.** Lima forwards every guest listener to the host's
  `127.0.0.1` by default, so a jailed agent could pose as a local service there.
- **Lima's containerd is off.** Lever installs rootless podman itself.

**DNS.** Under `egress: open` the guest resolves names through the host's own resolver, VPN and
split DNS included: Lever allows exactly the resolver's address and port. Under `egress: closed` DNS
is dropped, and agents reach the broker by address. `lever doctor`'s *guest DNS* row checks it.

**Nested virtualization (`nested_virt`).** On an x86_64 Linux host, `nested_virt: true` gives the manager
container `/dev/kvm`, so the manager can run KVM guests (for example Lima, to test lever itself).
Workers do not get the device; the agents of a template with
[`templates[].nested_virt`](/reference/config/#templates) do, in the same way. Apply refuses on a host that is not x86_64, and when the
host's `kvm_amd`/`kvm_intel` `nested` parameter is off. The template renders `vmOpts.qemu.cpuType: host`, which Lima reads at
create time only: an existing VM without `/dev/kvm` needs a recreate. Inside the guest, lever writes a udev rule
(`/etc/udev/rules.d/65-lever-kvm.rules`, mode 0666). lever passes the device to the manager's
`podman run` as a bind of the guest's `/dev/kvm` to itself (rootless podman turns a `--device`
into the same bind mount), after checking that it is a character device reached through no
symbolic link. It is applied at the manager's next start: `lever stop && lever start` gives an
existing manager the device or takes it away, on the same conversation. When the
key is off and no template has it, apply removes the rule and sets the device back to mode 0660. `lever doctor` has a *nested virt* row. The key is rejected on OrbStack and on darwin.
With `nested_virt` the guest kernel defaults to Ubuntu's HWE kernel (`guest_kernel`), and every
Lima guest is set to reboot rather than hang on a kernel crash; see
[nested virtualization](/operations/#nested-virtualization).
See the [`nested_virt` config row](/reference/config/) for the full contract.

**Sizing.** `cpus`, `memory` and `disk` size the VM when it is created; changing them later needs a
new VM, or `limactl disk resize` for the disk. Unset, `cpus` and `memory` are Lima's defaults (4 vCPUs
and 4 GiB, or fewer on a smaller host) and `disk` is `24GiB`. They and the other Lima-only keys are in the
[config reference](/reference/config/#top-level). See
[system requirements and sizing](/getting-started/requirements/) for numbers and a small-machine
profile.
