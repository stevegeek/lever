package main

import "flag"

// The addresses of GitHub's API and of its git and web host. They are fixed
// in the release binary; only a build with the e2estub tag (bases_e2e.go, for
// the stack e2e's stub GitHub) can change them.
var (
	apiBase = "https://api.github.com"
	webBase = "https://github.com"
)

// allowHTTPGit lets git use plain http: false in the release build, true only
// with the e2estub tag, whose stub GitHub listens on loopback without TLS.
var allowHTTPGit = false

// extraFlags adds flags to the tool's flag set; nil in the release build.
var extraFlags func(*flag.FlagSet)
