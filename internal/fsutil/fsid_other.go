//go:build !linux && !darwin

package fsutil

import "os"

// FSID is 0 here: callers fall back to st_dev.
func FSID(*os.File) (uint64, error) { return 0, nil }
