package hubapi

import (
	"context"
	"net/http"
	"testing"
)

func TestDeleteUserSecret(t *testing.T) {
	key := "DELETE /api/v1/secrets/ANTHROPIC_API_KEY"
	for _, tc := range []struct {
		status int
		ok     bool
	}{{204, true}, {404, true}, {403, false}, {500, false}} {
		f := &fakeDoer{replies: map[string]reply{key: {status: tc.status, body: `{}`}}}
		err := (&Client{T: f}).DeleteUserSecret(context.Background(), "ANTHROPIC_API_KEY")
		if (err == nil) != tc.ok {
			t.Errorf("status %d: err %v, want ok %v", tc.status, err, tc.ok)
		}
		if len(f.calls) != 1 || f.calls[0] != key {
			t.Errorf("status %d: calls %v", tc.status, f.calls)
		}
	}
	if err := AssertionPathAllowed(http.MethodDelete, "/api/v1/secrets/CLAUDE_CODE_OAUTH_TOKEN"); err != nil {
		t.Fatalf("assertion path refused: %v", err)
	}
	if err := (&Client{T: &fakeDoer{}}).DeleteUserSecret(context.Background(), ""); err == nil {
		t.Fatal("an empty key must fail")
	}
}
