package hubread

import "testing"

// identityFor gives each login its own hub user: an address as it is, any
// other login under IDEmailDomain.
func TestIdentityForUserIDs(t *testing.T) {
	if got := identityFor("usr_01HZX"); got.Email != "usr_01HZX@"+IDEmailDomain || got.Name != "usr_01HZX" || got.Subject != "lever-remote:usr_01HZX" {
		t.Fatalf("identityFor(user id) = %+v", got)
	}
	if got := identityFor("me@example.com"); got.Email != "me@example.com" {
		t.Fatalf("identityFor(email) = %+v", got)
	}
	for _, l := range []string{"me@example.com", "usr_01HZX", ""} {
		if got, want := identityFor(l).Email, HubEmailFor(l); got != want {
			t.Fatalf("identityFor(%q).Email = %q, HubEmailFor = %q", l, got, want)
		}
	}
}
