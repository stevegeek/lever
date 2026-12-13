package host

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/state"
)

type oldSecretsDoer struct {
	me      string
	status  int // the DELETE answer
	deleted []string
}

func (d *oldSecretsDoer) Do(ctx context.Context, method, path string) (int, []byte, error) {
	return d.DoBody(ctx, method, path, nil)
}

func (d *oldSecretsDoer) DoBody(_ context.Context, method, path string, _ []byte) (int, []byte, error) {
	switch {
	case method == "GET" && path == "/api/v1/auth/me":
		return 200, []byte(`{"id":"` + d.me + `","email":"lever-controller@lever.local"}`), nil
	case method == "DELETE":
		d.deleted = append(d.deleted, path)
		return d.status, []byte(`{}`), nil
	}
	return 500, nil, nil
}

// The old model credentials are deleted once, as the recorded controller,
// and a failure is a warning that leaves the next apply to try again.
func TestRemoveOldHubSecrets(t *testing.T) {
	want := []string{"/api/v1/secrets/CLAUDE_CODE_OAUTH_TOKEN", "/api/v1/secrets/ANTHROPIC_API_KEY"}
	for _, tc := range []struct {
		name, me string
		status   int
		deletes  bool
		done     bool
	}{
		{"deleted", "c1", 204, true, true},
		{"already gone", "c1", 404, true, true},
		{"refused", "c1", 403, true, false},
		{"another user holds the address", "u9", 204, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.State{Dir: t.TempDir()}
			if err := st.SaveHubIdentity(state.HubIdentity{Version: state.HubIdentityVersion, Mode: state.HubModeFresh, ControllerID: "c1"}); err != nil {
				t.Fatal(err)
			}
			d := &oldSecretsDoer{me: tc.me, status: tc.status}
			var warned []string
			warn := func(f string, a ...any) { warned = append(warned, fmt.Sprintf(f, a...)) }
			removeOldHubSecrets(context.Background(), &hubapi.Client{T: d}, st, warn)
			if got := slices.Equal(d.deleted, want); got != tc.deletes {
				t.Fatalf("deleted %v", d.deleted)
			}
			_, err := os.Stat(hubSecretsRemovedFile(st))
			if (err == nil) != tc.done || (len(warned) == 0) != tc.done {
				t.Fatalf("marker err %v, warnings %q", err, warned)
			}
			// Once done, the next apply asks the hub nothing.
			d.deleted = nil
			removeOldHubSecrets(context.Background(), &hubapi.Client{T: d}, st, warn)
			if tc.done && len(d.deleted) != 0 {
				t.Fatalf("a second run deleted %v", d.deleted)
			}
		})
	}
}

// With no controller recorded nothing was ever stored as one: the step is
// done, silently, and asks the hub nothing, now or at the next apply.
func TestRemoveOldHubSecretsNoController(t *testing.T) {
	for name, rec := range map[string]*state.HubIdentity{
		"no record":     nil,
		"no controller": {Version: state.HubIdentityVersion, Mode: state.HubModeFresh},
	} {
		t.Run(name, func(t *testing.T) {
			st := state.State{Dir: t.TempDir()}
			if rec != nil {
				if err := st.SaveHubIdentity(*rec); err != nil {
					t.Fatal(err)
				}
			}
			d := &oldSecretsDoer{me: "c1", status: 204}
			var warned []string
			warn := func(f string, a ...any) { warned = append(warned, fmt.Sprintf(f, a...)) }
			removeOldHubSecrets(context.Background(), &hubapi.Client{T: d}, st, warn)
			if len(warned) != 0 || len(d.deleted) != 0 {
				t.Fatalf("warned %q, deleted %v", warned, d.deleted)
			}
			if _, err := os.Stat(hubSecretsRemovedFile(st)); err != nil {
				t.Fatalf("no done marker: %v", err)
			}
		})
	}
}
