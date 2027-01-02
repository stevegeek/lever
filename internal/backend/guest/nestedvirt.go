package guest

import (
	"context"
	"fmt"
)

// KVMUdevRulePath makes /dev/kvm usable by the rootless run user in the
// guest. Only the containers lever binds it into hold the device: the
// manager's and a template's agents', each under its own nested_virt. Any
// other has no /dev/kvm node and cannot make one in its user namespace, so
// the mode gives it nothing. A kvm group would need --group-add plumbing in the runtime.
const KVMUdevRulePath = "/etc/udev/rules.d/65-lever-kvm.rules"

// static_node makes udevd apply the mode to the static /dev/kvm node each
// time it starts (at boot, and when a package upgrade restarts it); without
// it the stock rule's 0660 wins then.
const kvmUdevRule = `KERNEL=="kvm", MODE="0666", OPTIONS+="static_node=kvm"`

const kvmOnRootScript = `set -e
if ! test -c /dev/kvm; then
  echo "lever: no /dev/kvm in the jail VM" >&2
  exit 4
fi
printf '%s\n' '` + kvmUdevRule + `' > ` + KVMUdevRulePath + `
chmod 0666 /dev/kvm
`

// kvmOffRootScript also takes the device back to 0660 for the current boot:
// removing the rule alone leaves it 0666 until the next reboot.
const kvmOffRootScript = `rm -f ` + KVMUdevRulePath + `
if test -c /dev/kvm; then chmod 0660 /dev/kvm; fi
exit 0
`

// EnsureNestedVirt converges the guest's nested-virt setup: on, it checks
// the jail VM has /dev/kvm and makes it usable by the run user; off, it
// removes the rule and sets the device back to 0660. Idempotent. Lima only:
// the caller gates it.
func (g Guest) EnsureNestedVirt(ctx context.Context, on bool) error {
	rootScript := kvmOffRootScript
	if on {
		rootScript = kvmOnRootScript
	}
	if res, err := g.RootRun(ctx, "bash", "-lc", rootScript); err != nil || res.Code != 0 {
		if err == nil {
			err = fmt.Errorf("exit %d: %s", res.Code, quoteStderr(res))
		}
		if on {
			return fmt.Errorf("nested_virt: the jail VM has no usable /dev/kvm: it was created before nested_virt, or the host nested module is off; recreate the VM: `lever conversation backup`, then `lever destroy` (alias `down`; deletes the VM and the conversation) and `lever start`, then `lever conversation restore`: %w", err)
		}
		return fmt.Errorf("nested_virt off: remove udev rule: %w", err)
	}
	return nil
}
