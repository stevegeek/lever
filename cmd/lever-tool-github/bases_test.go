//go:build !e2estub

package main

import "testing"

// The release build has no way to point the tool at another GitHub: the e2e
// flags exist only under the e2estub tag, and the addresses are GitHub's.
func TestReleaseBuildHasNoGitHubOverride(t *testing.T) {
	if apiBase != "https://api.github.com" || webBase != "https://github.com" {
		t.Fatalf("addresses %q %q", apiBase, webBase)
	}
	if allowHTTPGit {
		t.Fatal("plain http git in the release build")
	}
	if extraFlags != nil {
		t.Fatal("extra flags in the release build")
	}
	_, err := parseFlags([]string{"-e2e-github-api", "http://127.0.0.1:1"})
	if err == nil {
		t.Fatal("-e2e-github-api was accepted")
	}
}
