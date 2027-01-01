package main

import (
	"os"

	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/cli/host"
)

func main() {
	os.Exit(cli.Execute(host.NewRoot(), os.Stderr))
}
