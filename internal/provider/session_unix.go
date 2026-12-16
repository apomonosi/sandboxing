//go:build unix

package provider

import "syscall"

// sessionAttr starts the child in a new session with its stdin (fd 0) as
// controlling terminal.
func sessionAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
}
