//go:build !linux

package brokerctl

import "syscall"

// chatChildAttr starts the chat server child in its own process group
// (killGroup). There is no Pdeathsig here: the child ends when its
// standard input does.
func chatChildAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
