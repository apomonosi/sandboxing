package provider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
)

// Runner executes an OS-native CLI command. Every real provider (Incus's
// `incus`, Lima's `limactl`, Hyper-V's PowerShell cmdlets) shells out to
// its backend's own CLI rather than linking a backend-specific SDK — this
// keeps agentctl's dependency footprint small and keeps the three
// providers architecturally consistent with each other. Providers accept a
// Runner in their constructor so tests can inject a fake one instead of
// executing real binaries.
type Runner interface {
	// Run executes a command to completion and captures its output —
	// suitable for one-shot lifecycle/query commands (init, start, stop,
	// list, ...).
	Run(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)

	// RunStream executes a command with stdin/stdout/stderr connected
	// live to the given streams, for interactive or long-running use
	// (exec, shell). Returns the process's exit code and any error
	// starting/waiting for it.
	RunStream(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) (exitCode int, err error)
}

// ExecRunner is the production Runner: it actually executes the named
// binary via os/exec.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func (ExecRunner) RunStream(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if t, ok := stdin.(SessionTTY); ok {
		// The backend gets the pty as its controlling terminal in a
		// session of its own, so it gets SIGWINCH and job-control
		// signals from that pty and not from the user's real terminal.
		cmd.Stdin = t.File
		cmd.SysProcAttr = sessionAttr()
	} else {
		cmd.Stdin = stdin
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Start()
	if err == nil {
		if t, ok := stdin.(SessionTTY); ok && t.Started != nil {
			t.Started()
		}
		err = cmd.Wait()
	}
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return -1, err
}

// SessionTTY wraps the terminal side of a pty that agentctl puts between
// a backend and the user's terminal, to filter what the sandbox writes
// to it (see internal/termfilter). Passed as stdin to RunStream, it makes
// the backend a session leader with that pty as its controlling terminal.
//
// Started, if set, is called once the backend is running: the caller then
// puts the user's terminal in raw mode and starts forwarding keystrokes,
// so that nothing typed earlier (while agentctl waits for the guest) is
// swallowed or queued for the sandbox.
type SessionTTY struct {
	*os.File
	Started func()
}
