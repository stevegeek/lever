//go:build !unix

package chathook

import "io/fs"

func trusted(fs.FileInfo) bool { return false }
