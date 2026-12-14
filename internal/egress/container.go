package egress

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
)

// A sealed container's own ruleset: the filter table of its network
// namespace, installed from the guest before anything of its image runs.
// The namespace belongs to the run user's user namespace, the parent of the
// container's, so nothing in the container can change it whatever it runs
// as. The jail's own chain still applies to what leaves the guest.
//
// Every policy is DROP and every refusal is a REJECT answered inside the
// namespace: no packet leaves it, and a client fails at once instead of
// waiting for a timeout. The broker is dialled by its IPv4 address
// (DispatchConfig.BrokerURL), so IPv6 has no ACCEPT but loopback.
//
// The lines are written exactly as `iptables -S` prints them, so one text is
// both the input and the expected read-back.

// containerPolicies are the built-in chains' policies in `-S` order.
var containerPolicies = []string{"-P INPUT DROP", "-P FORWARD DROP", "-P OUTPUT DROP"}

// errContainerBroker refuses a ruleset with no broker to allow.
var errContainerBroker = errors.New("egress: a sealed container needs the broker's IPv4 address and port")

// ContainerListing is what `iptables -S` (or ip6tables) prints in a sealed
// container's network namespace: the policies, then the rules.
func ContainerListing(broker netip.AddrPort, f Family) ([]string, error) {
	a := broker.Addr()
	if !broker.IsValid() || !a.Is4() || a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() || broker.Port() == 0 {
		return nil, errContainerBroker
	}
	out := append([]string{}, containerPolicies...)
	if f == IPv6 {
		return append(out,
			"-A INPUT -i lo -j ACCEPT",
			"-A OUTPUT -o lo -j ACCEPT",
			// An ICMPv6 answer alone leaves a TCP dial retrying for a second.
			"-A OUTPUT -p tcp -j REJECT --reject-with tcp-reset",
			"-A OUTPUT -j REJECT --reject-with icmp6-adm-prohibited",
		), nil
	}
	return append(out,
		"-A INPUT -i lo -j ACCEPT",
		"-A INPUT -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
		"-A OUTPUT -o lo -j ACCEPT",
		"-A OUTPUT -d "+a.String()+"/32 -p tcp -m tcp --dport "+strconv.Itoa(int(broker.Port()))+" -j ACCEPT",
		"-A OUTPUT -j REJECT --reject-with icmp-host-prohibited",
	), nil
}

// ContainerRestoreInput is the same ruleset as iptables-restore input: one
// commit that replaces the whole filter table, or fails and changes nothing.
func ContainerRestoreInput(broker netip.AddrPort, f Family) (string, error) {
	lines, err := ContainerListing(broker, f)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("*filter\n")
	for _, l := range lines {
		if p, ok := strings.CutPrefix(l, "-P "); ok {
			l = ":" + p + " [0:0]"
		}
		b.WriteString(l + "\n")
	}
	b.WriteString("COMMIT\n")
	return b.String(), nil
}

// ContainerListingMatches reports whether live (`iptables -S` for family f)
// is exactly the sealed ruleset for broker. Blank lines are ignored; any
// other difference, one more chain or rule included, is a mismatch.
func ContainerListingMatches(broker netip.AddrPort, f Family, live string) bool {
	want, err := ContainerListing(broker, f)
	if err != nil {
		return false
	}
	i := 0
	for _, line := range strings.Split(live, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if i >= len(want) || line != want[i] {
			return false
		}
		i++
	}
	return i == len(want)
}
