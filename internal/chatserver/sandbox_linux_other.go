//go:build linux && !amd64

package chatserver

// deniedArch are the calls of this arch alone that the filter refuses:
// none (arm64 has no fork or vfork; other arches get no filter).
var deniedArch []uintptr
