package scion

import (
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/proc"
)

func TestAttachArgvNotRun(t *testing.T) {
	f := proc.NewFakeRunner()
	c := New(f, Options{Bin: "scion"})
	argv := c.AttachArgv("a", "/g/a")
	want := []string{"scion", "attach", "a", "-g", "/g/a"}
	if strings.Join(argv, " ") != strings.Join(want, " ") {
		t.Fatalf("argv=%v", argv)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("AttachArgv must NOT execute anything")
	}
}

// TestAttachArgvNeverEmbedsHubToken: the attach argv lands on a host command
// line that ps shows to every local user, so the controller PAT must not
// appear in it.
func TestAttachArgvNeverEmbedsHubToken(t *testing.T) {
	f := proc.NewFakeRunner()
	c := New(f, Options{Bin: "scion", HubTokenSource: func() string { return "pat123" }})
	argv := c.AttachArgv("a", "/g/a")
	want := []string{"scion", "attach", "a", "-g", "/g/a"}
	if strings.Join(argv, " ") != strings.Join(want, " ") {
		t.Fatalf("argv=%v, want=%v", argv, want)
	}
	if got := c.HubToken(); got != "pat123" {
		t.Fatalf("HubToken() = %q, want the lazy source's value", got)
	}
}

// TestAttachArgvOmitsHubTokenWhenEmpty: no token means no env prefix at all.
func TestAttachArgvOmitsHubTokenWhenEmpty(t *testing.T) {
	f := proc.NewFakeRunner()
	c := New(f, Options{Bin: "scion"})
	argv := c.AttachArgv("a", "/g/a")
	for _, tok := range argv {
		if strings.HasPrefix(tok, "SCION_HUB_TOKEN=") || tok == "env" {
			t.Fatalf("argv=%v should not contain an env/SCION_HUB_TOKEN prefix when no token set", argv)
		}
	}
}

// TestAttachArgvPinsTheHubEndpoint: attach execs scion directly, so it must
// carry the endpoint itself rather than fall back to the jail's persisted one
// (see AttachArgv).
func TestAttachArgvPinsTheHubEndpoint(t *testing.T) {
	c := New(proc.NewFakeRunner(), Options{HubEndpoint: "http://127.0.0.1:8080"})
	argv := strings.Join(c.AttachArgv("a", "/g/a"), " ")
	if !strings.Contains(argv, "SCION_HUB_ENDPOINT=http://127.0.0.1:8080") {
		t.Fatalf("attach argv must pin the hub endpoint, got %q", argv)
	}
	if !strings.HasPrefix(argv, "env ") {
		t.Fatalf("env assignments must lead the argv, got %q", argv)
	}
}

// The endpoint rides an `env` prefix and the scion command follows it; the
// token does not ride along (see TestAttachArgvNeverEmbedsHubToken).
func TestAttachArgvCarriesEndpointWithoutToken(t *testing.T) {
	c := New(proc.NewFakeRunner(), Options{
		HubEndpoint:    "http://127.0.0.1:8080",
		HubTokenSource: func() string { return "tok" },
	})
	argv := c.AttachArgv("a", "/g/a")
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "SCION_HUB_ENDPOINT=http://127.0.0.1:8080") {
		t.Fatalf("the endpoint assignment must be present, got %q", joined)
	}
	if strings.Contains(joined, "tok") {
		t.Fatalf("the token must not be present, got %q", joined)
	}
	if i := indexOf(argv, "attach"); i < 0 || argv[i-1] != "scion" {
		t.Fatalf("the scion attach command must follow the env prefix, got %q", joined)
	}
}

func indexOf(argv []string, want string) int {
	for i, a := range argv {
		if a == want {
			return i
		}
	}
	return -1
}

// With neither a token nor an endpoint there is no env prefix at all.
func TestAttachArgvHasNoEnvPrefixWhenNothingToPin(t *testing.T) {
	c := New(proc.NewFakeRunner(), Options{})
	argv := c.AttachArgv("a", "/g/a")
	if argv[0] == "env" {
		t.Fatalf("no env assignments means no env prefix, got %q", strings.Join(argv, " "))
	}
}
