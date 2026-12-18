//go:build unix

package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/termfilter"
)

// syncBuf collects what the fake user terminal receives.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// userTerminal stands in for the terminal agentctl runs in: cmd's input
// and output are the terminal side of a pty whose other side the test
// reads and writes.
func userTerminal(t *testing.T, rows, cols uint16) (*cobra.Command, *os.File, *syncBuf) {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { master.Close(); slave.Close() })
	if err := pty.Setsize(slave, &pty.Winsize{Rows: rows, Cols: cols}); err != nil {
		t.Fatal(err)
	}
	seen := &syncBuf{}
	go io.Copy(seen, master)
	cmd := &cobra.Command{}
	cmd.SetIn(slave)
	cmd.SetOut(slave)
	cmd.SetErr(slave)
	return cmd, master, seen
}

func waitFor(t *testing.T, seen *syncBuf, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(seen.String(), want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("terminal never showed %q; got %q", want, seen.String())
}

// The backend gets a terminal of its own, of the user's terminal's size;
// what it prints reaches the user without the clipboard sequence; and
// what the user types reaches it.
func TestGuardTerminal_PTY(t *testing.T) {
	cmd, master, seen := userTerminal(t, 33, 101)
	streams, err := guardTerminal(cmd, provider.TTYAuto, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := streams.stdin.(provider.SessionTTY); !ok {
		t.Fatalf("stdin is %T, want a SessionTTY", streams.stdin)
	}
	script := `[ -t 0 ] && [ -t 1 ] && echo is-a-tty; stty size; printf 'A\033]52;c;?\007B\n'; read line; echo "got:$line"; echo "size:$(stty size)"`
	done := make(chan int, 1)
	go func() {
		code, err := provider.ExecRunner{}.RunStream(context.Background(), "sh", []string{"-c", script}, streams.stdin, streams.stdout, streams.stderr)
		if err != nil {
			t.Error(err)
		}
		done <- code
	}()
	waitFor(t, seen, "AB")
	// The user resizes their window; the terminal sends SIGWINCH.
	if err := pty.Setsize(cmd.InOrStdin().(*os.File), &pty.Winsize{Rows: 40, Cols: 120}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := master.Write([]byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("backend didn't exit")
	}
	streams.close()
	waitFor(t, seen, "got:hello")
	out := seen.String()
	waitFor(t, seen, "size:40 120")
	for _, want := range []string{"is-a-tty", "33 101"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "52;") {
		t.Errorf("clipboard sequence reached the terminal: %q", out)
	}
}

// With -T the backend gets no terminal, and the output that still goes
// to the user's terminal is filtered.
func TestGuardTerminal_NoTTYStillFilters(t *testing.T) {
	cmd, _, seen := userTerminal(t, 24, 80)
	streams, err := guardTerminal(cmd, provider.TTYDisable, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer streams.close()
	code, err := provider.ExecRunner{}.RunStream(context.Background(), "sh",
		[]string{"-c", `[ -t 1 ] || echo not-a-tty; printf 'A\033]52;c;?\007B\n' >&2`},
		strings.NewReader(""), streams.stdout, streams.stderr)
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	waitFor(t, seen, "AB")
	waitFor(t, seen, "not-a-tty")
	if strings.Contains(seen.String(), "52;") {
		t.Errorf("clipboard sequence reached the terminal: %q", seen.String())
	}
}

// Output that isn't going to a terminal passes byte for byte.
func TestGuardTerminal_PipePassesThrough(t *testing.T) {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	streams, err := guardTerminal(cmd, provider.TTYAuto, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer streams.close()
	if streams.stdout != io.Writer(&out) {
		t.Errorf("stdout was wrapped: %T", streams.stdout)
	}
}

// A notification in the backend's output reaches notify, and not the
// user's terminal.
func TestGuardTerminal_Notify(t *testing.T) {
	cmd, _, seen := userTerminal(t, 24, 80)
	got := make(chan termfilter.Notice, 4)
	streams, err := guardTerminal(cmd, provider.TTYAuto, func(n termfilter.Notice) { got <- n })
	if err != nil {
		t.Fatal(err)
	}
	code, err := provider.ExecRunner{}.RunStream(context.Background(), "sh", []string{"-c", `printf 'A\033]9;needs you\007B\n'`}, streams.stdin, streams.stdout, streams.stderr)
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	streams.close()
	waitFor(t, seen, "AB")
	select {
	case n := <-got:
		if n != (termfilter.Notice{Kind: "osc9", Text: "needs you"}) {
			t.Errorf("notice %+v", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no notice")
	}
	if strings.Contains(seen.String(), "9;") {
		t.Errorf("notification sequence reached the terminal: %q", seen.String())
	}
}
