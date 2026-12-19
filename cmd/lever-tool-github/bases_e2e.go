//go:build e2estub

package main

import "flag"

// TEST-ONLY: a binary built with -tags e2estub takes GitHub's addresses from
// -e2e-github-api and -e2e-github-web, so the stack e2e can point it at a stub
// on the host (the broker starts a tool with a minimal environment, so a flag
// is the way in). The release build (no tag) has neither flag.
func init() {
	allowHTTPGit = true
	extraFlags = func(fs *flag.FlagSet) {
		fs.StringVar(&apiBase, "e2e-github-api", apiBase, "TEST ONLY: the App API's base URL")
		fs.StringVar(&webBase, "e2e-github-web", webBase, "TEST ONLY: the git and web host's base URL")
	}
}
