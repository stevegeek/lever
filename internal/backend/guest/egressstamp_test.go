package guest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/egress"
)

// The stamp the write script leaves passes the check script in the same boot,
// and no other stamp does. Both scripts run for real, with the path moved to a
// temp dir and, for the check, root's uid replaced by this user's.
func TestEgressStampScripts(t *testing.T) {
	if _, err := os.Stat("/proc/sys/kernel/random/boot_id"); err != nil {
		t.Skip("no /proc boot id here")
	}
	dir := t.TempDir()
	stamp := filepath.Join(dir, "egress.stamp")
	// iptables answers -S OUTPUT and -S LEVER_EGRESS from two files.
	ipt := filepath.Join(dir, "iptables")
	output, chain := filepath.Join(dir, "OUTPUT"), filepath.Join(dir, egress.Chain)
	put := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	put(ipt, "#!/bin/sh\nexec cat '"+dir+"'/\"$2\"\n", 0o755)
	uid, err := exec.Command("id", "-u").Output()
	if err != nil {
		t.Fatal(err)
	}
	at := func(script, owner string) string {
		out := strings.ReplaceAll(script, EgressStampPath, stamp)
		out = strings.ReplaceAll(out, probeIptables, "IPT='"+ipt+"'; IP6T='"+ipt+"'\n")
		if owner != "" {
			was := out
			if out = strings.Replace(out, `"$s")" = 0 ]`, `"$s")" = `+owner+` ]`, 1); out == was {
				t.Fatal("the check script has no owner test")
			}
		}
		return out
	}
	mine := strings.TrimSpace(string(uid))
	check := func(owner string) error {
		return exec.Command("sh", "-c", at(checkEgressStampScript, owner), "lever-egress-check").Run()
	}
	if check(mine) == nil {
		t.Fatal("a guest without a stamp passed")
	}
	write := func() error {
		out, err := exec.Command("/bin/bash", "-c", at(writeEgressStampScript, ""), "lever-egress-stamp").CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	const noJump, emptyChain = "-P OUTPUT ACCEPT\n", "-N " + egress.Chain + "\n"
	jump, rules := noJump+egress.JumpRule+"\n", emptyChain+"-A "+egress.Chain+" -j DROP\n"
	put(output, jump, 0o644)
	put(chain, rules, 0o644)
	if err := write(); err != nil {
		t.Fatalf("write script: %v", err)
	}
	// Rules that are not in place are never stamped, and an old stamp goes.
	for name, lack := range map[string]func(){
		"no jump":     func() { put(output, noJump, 0o644) },
		"empty chain": func() { put(chain, emptyChain, 0o644) },
		"no chain":    func() { _ = os.Remove(chain) },
	} {
		lack()
		if write() == nil || check(mine) == nil {
			t.Errorf("%s: stamped", name)
		}
		put(output, jump, 0o644)
		put(chain, rules, 0o644)
		if err := write(); err != nil {
			t.Fatalf("%s: once back: %v", name, err)
		}
	}
	if err := check(mine); err != nil {
		t.Fatalf("this boot's stamp was refused: %v", err)
	}
	if fi, err := os.Stat(stamp); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("stamp mode: %v %v", fi, err)
	}
	if other := "4294967294"; check(other) == nil {
		t.Fatal("a stamp of another owner passed")
	}
	good, err := os.ReadFile(stamp)
	if err != nil {
		t.Fatal(err)
	}

	boot, err := exec.Command("/bin/bash", "-c", BootKeyScript+"bootkey").Output()
	if err != nil {
		t.Fatal(err)
	}
	snap := func(stamp string) bool {
		return (&Snapshot{items: map[string]probeItem{
			"boot": {out: strings.TrimRight(string(boot), "\n")}, "egressstamp": {out: strings.TrimRight(stamp, "\n")},
		}}).EgressStamped()
	}
	if !snap(string(good)) {
		t.Fatal("the probe does not accept this boot's stamp")
	}

	for name, body := range map[string]string{
		"another boot": "4c1d7a64-0b1e-4c55-9d2e-d0e1f2a3b4c5\n42\n",
		"empty":        "",
		"more":         string(good) + "x\n",
	} {
		if err := os.WriteFile(stamp, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if check(mine) == nil {
			t.Errorf("a stamp of %s passed the check", name)
		}
		if snap(body) {
			t.Errorf("a stamp of %s passed the probe", name)
		}
	}

	real := stamp + ".real"
	if err := os.WriteFile(real, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, stamp); err != nil {
		t.Fatal(err)
	}
	if check(mine) == nil {
		t.Error("a link to a good stamp passed")
	}
}
