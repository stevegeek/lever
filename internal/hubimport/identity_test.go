package hubimport

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
)

// HubUserEmails must agree with identityFor, so the hub users recorded are
// the ones the login driver signs in.
func TestIdentityForUserIDs(t *testing.T) {
	if got := identityFor("usr_01HZX"); got.Email != "usr_01HZX@"+IDEmailDomain || got.Name != "usr_01HZX" || got.Subject != "lever-remote:usr_01HZX" {
		t.Fatalf("identityFor(user id) = %+v", got)
	}
	if got := identityFor("me@example.com"); got.Email != "me@example.com" {
		t.Fatalf("identityFor(email) = %+v", got)
	}
	got := HubUserEmails([]string{"me@example.com", "usr_01HZX"})
	if len(got) != 2 || got[0] != "me@example.com" || got[1] != "usr_01HZX@"+IDEmailDomain {
		t.Fatalf("HubUserEmails = %v", got)
	}
}

// config refuses allowed_users that alias the synthesized addresses, which
// works only while both packages name the same domain and placeholder.
func TestIDEmailDomainAgreesWithConfig(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  base_url: \"https://h.ts.net\"\n  allowed_users: [%q]\n"
	for _, addr := range []string{"alice@" + IDEmailDomain, unnamedOperatorEmail} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "tree"), 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "lever.yaml")
		body := strings.Replace(base, "%q", strconv.Quote(addr), 1) + "broker:\n  llm_auth: subscription\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadNoHostChecks(p); err == nil || !strings.Contains(err.Error(), "allowed_users") {
			t.Fatalf("config accepted %q (err=%v); its synthesized-address guard has drifted from hubimport", addr, err)
		}
	}
}
