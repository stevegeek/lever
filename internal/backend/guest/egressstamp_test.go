package guest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The stamp the write script leaves passes the check script in the same boot,
// and no other stamp does. Both scripts run for real, with the path moved to a
// temp dir and, for the check, root's uid replaced by this user's.
func TestEgressStampScripts(t *testing.T) {
	if _, err := os.Stat("/proc/sys/kernel/random/boot_id"); err != nil {
		t.Skip("no /proc boot id here")
	}
	stamp := filepath.Join(t.TempDir(), "egress.stamp")
	uid, err := exec.Command("id", "-u").Output()
	if err != nil {
		t.Fatal(err)
	}
	at := func(script, owner string) string {
		out := strings.ReplaceAll(script, EgressStampPath, stamp)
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
	if out, err := exec.Command("/bin/bash", "-c", at(writeEgressStampScript, ""), "lever-egress-stamp").CombinedOutput(); err != nil {
		t.Fatalf("write script: %v: %s", err, out)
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
