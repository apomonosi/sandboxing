//go:build !unix

package provider

import "syscall"

// sessionAttr is a no-op where there are no ptys to filter through.
func sessionAttr() *syscall.SysProcAttr { return nil }
