//go:build linux

package brokerctl

import "syscall"

// chatChildAttr starts the chat server child in its own process group
// (killGroup) and has the kernel kill it when this process ends.
func chatChildAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
