package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apomonosi/sandboxing/internal/termfilter"
)

func TestCleanNotice(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Claude needs your permission", "Claude needs your permission"},
		{"  two\n\tlines  ", "two lines"},
		{"bidi\u202eevil\u202c ok", "bidievil ok"},
		{"esc\x1b[31m red", "esc[31m red"},
		{"bad\xffutf8", "badutf8"},
		{strings.Repeat("x", 300), strings.Repeat("x", 200) + "…"},
		{strings.Repeat("x", 200), strings.Repeat("x", 200)},
	}
	for _, tt := range tests {
		if got := cleanNotice(tt.in); got != tt.want {
			t.Errorf("cleanNotice(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestFileNotifier(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n.jsonl")
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	n := &fileNotifier{path: path, now: func() time.Time { return now }}
	n.notify(termfilter.Notice{Kind: "osc9", Text: "needs\x07 you"})
	n.notify(termfilter.Notice{Kind: "bell"}) // too soon: dropped
	now = now.Add(2 * time.Second)
	n.notify(termfilter.Notice{Kind: "bell"})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines: %q", len(lines), data)
	}
	var first noticeLine
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first != (noticeLine{Time: "2026-12-17T10:00:00Z", Kind: "osc9", Text: "needs you"}) {
		t.Errorf("first line %+v", first)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}

	// A full file gets nothing more.
	if err := os.WriteFile(path, make([]byte, maxNotifyFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	n.notify(termfilter.Notice{Kind: "bell"})
	if st, _ := os.Stat(path); st.Size() != maxNotifyFile+1 {
		t.Errorf("full file grew to %d", st.Size())
	}

	// Not a regular file: left alone.
	dir := filepath.Join(t.TempDir(), "d")
	_ = os.Mkdir(dir, 0o700)
	(&fileNotifier{path: dir, now: time.Now}).notify(termfilter.Notice{Kind: "bell"})
}
