package host

import (
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
)

// A template's built image is named after Lever's version (config.BuildVersion).
func init() { config.BuildVersion = cli.Version }
