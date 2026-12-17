package cli

import (
	"io"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/termfilter"
)

// guardedStreams are the stdin/stdout/stderr that exec and shell give a
// backend in place of the user's own, plus a func that undoes the set-up
// once the backend has exited.
type guardedStreams struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	close          func()
}

// guardTerminal keeps the sandbox from writing raw escape sequences to the
// user's terminal. Terminals act on some of them: VS Code's integrated
// terminal reads and writes the system clipboard on OSC 52 with no setting
// to turn it off, and other OSC, DCS and APC sequences reach terminal
// features the sandbox has no business with (see internal/termfilter).
//
// Output that goes to a terminal is passed through termfilter. When the
// command gets a terminal of its own (an interactive shell, exec -t), the
// backend is given a local pty and agentctl copies between it and the
// user's terminal, filtering on the way out; otherwise the output streams
// are simply wrapped. Output that doesn't go to a terminal (a pipe, a
// file) is passed through byte for byte: exec -T is meant for that.
//
// notify, if not nil, is told of the notifications (a bell, OSC 9, 99,
// 777) in output that is filtered.
func guardTerminal(cmd *cobra.Command, mode provider.TTYMode, notify func(termfilter.Notice)) (guardedStreams, error) {
	in, out, errOut := cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
	outTerm, inTerm := terminalFile(out), terminalFile(in)
	filter := func(w io.Writer) *termfilter.Writer {
		f := termfilter.New(w)
		f.Notify = notify
		return f
	}
	if outTerm != nil && mode != provider.TTYDisable && (inTerm != nil || mode == provider.TTYForce) && ptySupported {
		return startFilteredPTY(in, inTerm, filter(outTerm), outTerm)
	}
	s := guardedStreams{stdin: in, stdout: out, stderr: errOut, close: func() {}}
	if outTerm != nil {
		s.stdout = filter(out)
	}
	if terminalFile(errOut) != nil {
		s.stderr = filter(errOut)
	}
	return s, nil
}

// terminalFile returns v as an *os.File if it is a terminal, else nil.
func terminalFile(v any) *os.File {
	f, ok := v.(*os.File)
	if !ok || f == nil || !term.IsTerminal(int(f.Fd())) {
		return nil
	}
	return f
}
