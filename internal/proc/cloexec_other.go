//go:build !linux

package proc

// CloseOnExecInherited marks every descriptor above 2 close-on-exec (see
// the Linux file): here by a walk of /dev/fd.
func CloseOnExecInherited() { closeOnExecWalk("/dev/fd") }
