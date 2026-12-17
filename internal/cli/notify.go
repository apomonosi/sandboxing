package cli

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/apomonosi/sandboxing/internal/termfilter"
)

const (
	// notifyGap is the least time between two lines in a notify file: a
	// program ringing the bell in a loop costs one line a second at most.
	notifyGap = time.Second
	// maxNotifyFile is the size past which a notify file gets no more
	// lines. Whoever reads it is expected to empty it now and then.
	maxNotifyFile = 256 << 10
	// maxNoticeText bounds a notice's text, in runes.
	maxNoticeText = 200
)

// noticeLine is one line of a notify file.
type noticeLine struct {
	Time string `json:"time"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// fileNotifier appends the notifications a sandbox's terminal output asks
// for to a file on the host, one JSON object a line, for an editor to
// show (exec --notify-file). The sandbox chooses the text and nothing
// else: the line's shape, the file and how often it is written are
// agentctl's, and the text is cut short and stripped of control and
// formatting characters.
type fileNotifier struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
	last time.Time
}

func (n *fileNotifier) notify(nt termfilter.Notice) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	if !n.last.IsZero() && now.Sub(n.last) < notifyGap {
		return
	}
	line, err := json.Marshal(noticeLine{Time: now.UTC().Format(time.RFC3339), Kind: nt.Kind, Text: cleanNotice(nt.Text)})
	if err != nil {
		return
	}
	f, err := os.OpenFile(n.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > maxNotifyFile {
		return
	}
	if _, err := f.Write(append(line, '\n')); err == nil {
		n.last = now
	}
}

// cleanNotice makes text from the sandbox fit for a one-line notification:
// valid UTF-8, no control or formatting characters (bidirectional
// overrides among them), runs of space as one space, at most
// maxNoticeText runes.
func cleanNotice(s string) string {
	var b strings.Builder
	n := 0
	space := false
	for len(s) > 0 && n < maxNoticeText {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		switch {
		case r == utf8.RuneError && size <= 1:
			continue
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || !unicode.IsPrint(r):
			continue
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		b.WriteRune(r)
		n++
	}
	if len(s) > 0 && n >= maxNoticeText {
		return strings.TrimRight(b.String(), " ") + "…"
	}
	return b.String()
}
