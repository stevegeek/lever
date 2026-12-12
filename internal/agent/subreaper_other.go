//go:build !linux

package agent

import "errors"

// becomeSubreaper is Linux only; init runs only in a Linux container.
func becomeSubreaper() error { return errors.New("child subreaper is Linux only") }
