package scion

import (
	"testing"
)

func TestRedactArgs(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"secret set", []string{"hub", "secret", "set", "K", "V"}, "hub secret set K ***"},
		// Flags must stay visible.
		{"env set --secret", []string{"hub", "env", "set", "--secret", "--always", "K", "V"},
			"hub env set --secret --always K ***"},
		// Base64 padding must not be mistaken for a KEY=VALUE separator.
		{"padded value", []string{"hub", "env", "set", "--secret", "K", "c2VjcmV0=="},
			"hub env set --secret K ***"},
		{"KEY=VALUE form", []string{"hub", "env", "set", "--secret", "K=V"},
			"hub env set --secret K=***"},
		// Non-secret env writes stay legible: the value is not a credential.
		{"env set plain", []string{"hub", "env", "set", "--project", "--always", "K=V"},
			"hub env set --project --always K=V"},
		{"unrelated", []string{"list", "--global"}, "list --global"},
	}
	for _, tc := range cases {
		if got := redactArgs(tc.args); got != tc.want {
			t.Errorf("%s: redactArgs = %q, want %q", tc.name, got, tc.want)
		}
	}
}
