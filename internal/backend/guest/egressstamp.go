package guest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/stevegeek/lever/v2/internal/egress"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// EgressStampPath is the root-owned record that the LEVER_EGRESS rules were
// put in place in this guest boot: BootKeyScript's bootkey output. The rules
// live in the kernel and go with a reboot, which a guest also does by itself
// after a kernel crash, while the broker on the host runs on. Agents start
// only while the stamp names the running boot (CheckEgressStamp).
const EgressStampPath = "/run/lever-egress.stamp"

// The script stamps only rules that it finds in place itself, and else removes
// the stamp: a reboot between the rules' commit and this call leaves the new
// boot unstamped.
const writeEgressStampScript = "# lever-egress-stamp\n" + BootKeyScript + probeIptables + `set -e
umask 022
b=$(bootkey)
in_place() {
	"$1" -S OUTPUT | grep -qxF -- '` + egress.JumpRule + `' && "$1" -S ` + egress.Chain + ` | grep -q '^-A '
}
if ! in_place "$IPT" || ! in_place "$IP6T"; then
	rm -f ` + EgressStampPath + `
	echo "the ` + egress.Chain + ` rules are not in place" >&2
	exit 3
fi
printf '%s\n' "$b" > ` + EgressStampPath + `.tmp
mv -f ` + EgressStampPath + `.tmp ` + EgressStampPath + `
`

// WriteEgressStamp records that the egress rules are in place in this boot, or
// removes the record and fails when they are not.
func (g Guest) WriteEgressStamp(ctx context.Context) error {
	if _, err := g.RootRun(ctx, "/bin/bash", "-c", writeEgressStampScript, "lever-egress-stamp"); err != nil {
		return fmt.Errorf("egress: recording that the rules are in place: %w", err)
	}
	return nil
}

// EgressStamped reports whether the probe found this boot's egress stamp.
func (s *Snapshot) EgressStamped() bool {
	boot, ok := s.bootKey()
	if !ok {
		return false
	}
	out, ok := s.item("egressstamp")
	if !ok {
		return false
	}
	got, ok := ParseBootKey(out)
	return ok && got == boot
}

// ErrNoEgressRules is an agent start refused because nothing shows that the
// jail's network rules are in place in this guest boot.
var ErrNoEgressRules = errors.New("the jail's network rules are not in place: the jail VM has restarted since the last `lever start`, or could not be asked; run `lever start`")

// checkEgressStampScript needs no root: the stamp is world-readable. It must
// be a plain file of root's, so nothing the run user can write passes.
const checkEgressStampScript = BootKeyScript + `s=` + EgressStampPath + `
[ -f "$s" ] && [ ! -L "$s" ] && [ "$(/usr/bin/stat -c %u "$s")" = 0 ] || exit 3
b=$(bootkey) && [ -n "$b" ] && [ "$(/usr/bin/cat "$s")" = "$b" ] || exit 3
`

const egressStampTimeout = 30 * time.Second

// CheckEgressStamp is ErrNoEgressRules unless the egress rules were put in
// place in the guest's running boot; r runs in the guest as the run user. A
// check that cannot run is the same error.
func CheckEgressStamp(ctx context.Context, r proc.Runner) error {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, 4<<10), egressStampTimeout)
	defer cancel()
	if _, err := jail.RunGuestBounded(ctx, r, "sh", "-c", checkEgressStampScript, "lever-egress-check"); err != nil {
		return fmt.Errorf("%w (%v)", ErrNoEgressRules, err)
	}
	return nil
}
