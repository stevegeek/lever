package egress

import (
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
)

var testBroker = netip.MustParseAddrPort("192.168.5.2:8443")

const containerV4 = `*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:OUTPUT DROP [0:0]
-A INPUT -i lo -j ACCEPT
-A INPUT -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
-A OUTPUT -o lo -j ACCEPT
-A OUTPUT -d 192.168.5.2/32 -p tcp -m tcp --dport 8443 -j ACCEPT
-A OUTPUT -j REJECT --reject-with icmp-host-prohibited
COMMIT
`

const containerV6 = `*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:OUTPUT DROP [0:0]
-A INPUT -i lo -j ACCEPT
-A OUTPUT -o lo -j ACCEPT
-A OUTPUT -p tcp -j REJECT --reject-with tcp-reset
-A OUTPUT -j REJECT --reject-with icmp6-adm-prohibited
COMMIT
`

func TestContainerRestoreInputGolden(t *testing.T) {
	for f, want := range map[Family]string{IPv4: containerV4, IPv6: containerV6} {
		if got, err := ContainerRestoreInput(testBroker, f); err != nil || got != want {
			t.Errorf("family %v: %v\n%s", f, err, got)
		}
	}
}

func TestContainerRulesNeedABroker(t *testing.T) {
	for _, s := range []string{"0.0.0.0:8443", "127.0.0.1:8443", "224.0.0.1:8443", "192.168.5.2:0", "[fd07::fe]:8443", "[::ffff:192.168.5.2]:8443"} {
		if _, err := ContainerRestoreInput(netip.MustParseAddrPort(s), IPv4); err == nil {
			t.Errorf("%s accepted", s)
		}
	}
	if _, err := ContainerRestoreInput(netip.AddrPort{}, IPv6); err == nil {
		t.Error("the zero address accepted")
	}
	if ContainerListingMatches(netip.AddrPort{}, IPv4, "") {
		t.Error("an empty listing matches the zero address")
	}
}

func TestContainerListingMatches(t *testing.T) {
	want, err := ContainerListing(testBroker, IPv4)
	if err != nil {
		t.Fatal(err)
	}
	good := strings.Join(want, "\n") + "\n"
	if !ContainerListingMatches(testBroker, IPv4, good) {
		t.Fatal("the ruleset does not match itself")
	}
	for name, live := range map[string]string{
		"empty":           "",
		"untouched table": "-P INPUT ACCEPT\n-P FORWARD ACCEPT\n-P OUTPUT ACCEPT\n",
		"open policy":     strings.Replace(good, "-P OUTPUT DROP", "-P OUTPUT ACCEPT", 1),
		"rule missing":    strings.Replace(good, "-A OUTPUT -j REJECT --reject-with icmp-host-prohibited\n", "", 1),
		"rule added":      good + "-A OUTPUT -j ACCEPT\n",
		"chain added":     strings.Replace(good, "-A INPUT -i lo", "-N X\n-A INPUT -i lo", 1),
		"other port":      strings.Replace(good, "8443", "8444", 1),
		"other address":   strings.Replace(good, "192.168.5.2", "192.168.5.3", 1),
	} {
		if ContainerListingMatches(testBroker, IPv4, live) {
			t.Errorf("%s: matches", name)
		}
	}
	if ContainerListingMatches(testBroker, IPv6, good) {
		t.Error("the IPv4 listing matches IPv6")
	}
}

// TestContainerRulesLoad loads both families with the real iptables in a
// throwaway network namespace of an unprivileged user namespace, and checks
// the read-back. Skipped where the host allows no such namespace or has no
// iptables.
func TestContainerRulesLoad(t *testing.T) {
	for _, bin := range []string{"unshare", "ip", "iptables", "ip6tables", "iptables-restore", "ip6tables-restore"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("no %s", bin)
		}
	}
	if err := exec.Command("unshare", "-rn", "iptables", "-S").Run(); err != nil {
		t.Skipf("no unprivileged network namespace with iptables here: %v", err)
	}
	dir := t.TempDir()
	for name, f := range map[string]Family{"v4": IPv4, "v6": IPv6} {
		in, err := ContainerRestoreInput(testBroker, f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+name, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command("unshare", "-rn", "sh", "-ec", `ip link set lo up
iptables-restore < "$1/v4"; ip6tables-restore < "$1/v6"
iptables -S > "$1/v4.live"; ip6tables -S > "$1/v6.live"`, "sh", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name, f := range map[string]Family{"v4": IPv4, "v6": IPv6} {
		live, err := os.ReadFile(dir + "/" + name + ".live")
		if err != nil {
			t.Fatal(err)
		}
		if !ContainerListingMatches(testBroker, f, string(live)) {
			t.Errorf("%s: the read-back differs:\n%s", name, live)
		}
	}
}
