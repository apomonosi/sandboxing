//go:build !unix

package cli

import (
	"errors"
	"io"
	"os"
)

// No ptys here: guardTerminal wraps the output streams instead, which
// means a backend that wants a terminal doesn't get one.
const ptySupported = false

func startFilteredPTY(io.Reader, *os.File, io.Writer, *os.File) (guardedStreams, error) {
	return guardedStreams{}, errors.New("no pty support on this platform")
}
