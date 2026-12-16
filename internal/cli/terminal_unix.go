//go:build unix

package cli

import (
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/termfilter"
)

const ptySupported = true

// drainTimeout bounds how long agentctl waits, after the backend exits,
// for the last of its output: a process the backend left behind holding
// the pty (an ssh control master, say) would otherwise keep it open.
const drainTimeout = 2 * time.Second

// startFilteredPTY opens a pty for the backend and copies its output,
// filtered, to out. Keystrokes are forwarded, and the user's terminal is
// put in raw mode, only once the backend has started (SessionTTY.Started).
// Window size changes on out are copied to the pty.
func startFilteredPTY(in io.Reader, inTerm, out *os.File) (guardedStreams, error) {
	master, slave, err := pty.Open()
	if err != nil {
		return guardedStreams{}, err
	}
	_ = pty.InheritSize(out, slave)

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	resized := make(chan struct{})
	go func() {
		for range winch {
			_ = pty.InheritSize(out, slave)
		}
		close(resized)
	}()

	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(termfilter.New(out), master)
		close(drained)
	}()

	var (
		mu       sync.Mutex
		restore  func()
		started  bool
		finished bool
	)
	begin := func() {
		mu.Lock()
		defer mu.Unlock()
		if started || finished {
			return
		}
		started = true
		if inTerm != nil {
			fd := int(inTerm.Fd())
			if state, err := term.MakeRaw(fd); err == nil {
				restore = func() { _ = term.Restore(fd, state) }
			}
		}
		go func() {
			_, _ = io.Copy(master, in)
			if inTerm == nil {
				// Input came from a pipe or a file: pass its end on as
				// an end-of-file character for the remote terminal.
				_, _ = master.Write([]byte{4})
			}
		}()
	}

	closeFn := func() {
		mu.Lock()
		finished = true
		mu.Unlock()
		signal.Stop(winch)
		close(winch)
		<-resized
		// Once agentctl's own copy of the pty's terminal side is closed,
		// reading the other side returns what is left, then an error.
		_ = slave.Close()
		select {
		case <-drained:
		case <-time.After(drainTimeout):
		}
		_ = master.Close()
		mu.Lock()
		if restore != nil {
			restore()
		}
		mu.Unlock()
	}

	return guardedStreams{
		stdin:  provider.SessionTTY{File: slave, Started: begin},
		stdout: slave,
		stderr: slave,
		close:  closeFn,
	}, nil
}
