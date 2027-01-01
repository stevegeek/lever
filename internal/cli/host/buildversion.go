package host

import (
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
)

// A template's built image is named after Lever's version (config.BuildVersion).
func init() { config.BuildVersion = cli.Version }
