package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// `agentctl files` lets the host look at and edit files inside a running
// sandbox, which is what the VS Code extension's Sandbox Files view is
// built on. Everything runs as the sandbox user through Exec, so it can
// reach exactly what the agent can, and nothing on the host. What comes
// back is the sandbox's: names and content are data, sanitized before
// they reach a terminal.

// filesSchemaVersion is the version of the files commands' JSON.
const filesSchemaVersion = 1

// maxFileSize bounds a file read or written through `files`.
const maxFileSize = 32 << 20

// maxGrepMatches bounds `files grep`'s answer.
const maxGrepMatches = 1000

// Every script prints a marker before its answer: Lima runs guest
// commands through a login shell, and whatever a guest profile prints
// comes first.
const (
	lsMarker   = "agentctl-ls-v1\x00"
	statMarker = "agentctl-stat-v1\x00"
	catMarker  = "agentctl-cat-v1\x00"
	grepMarker = "agentctl-grep-v1\x00"
)

// typeOf, in the scripts, prints one letter for what "$1" is: d a folder,
// f a file, l a link to a file (or a broken one), L a link to a folder, o
// anything else.
const typeOfFn = `typeof() {
	if [ -L "$1" ]; then
		if [ -d "$1" ]; then echo L; else echo l; fi
	elif [ -d "$1" ]; then echo d
	elif [ -f "$1" ]; then echo f
	else echo o
	fi
}
`

// lsScript prints, after the marker, the folder's path (a leading ~ is the
// sandbox user's home), then a NUL-separated "type name" pair per
// entry of folder $1, then "-", then one "size mtime" line per entry in
// the same order (from one stat call: no name ever passes through a
// line-based format).
const lsScript = typeOfFn + `d=$1
case $d in "~") d=$HOME ;; "~/"*) d=$HOME/${d#"~/"} ;; esac
cd -- "$d" 2>/dev/null || { [ -e "$d" ] && echo "$d isn't a folder you can open" >&2 || echo "$d doesn't exist" >&2; exit 3; }
printf 'agentctl-ls-v1\0%s\0' "$PWD"
set --
for f in * .[!.]* ..?*; do
	[ -e "$f" ] || [ -L "$f" ] || continue
	set -- "$@" "$f"
done
for f in "$@"; do printf '%s\0%s\0' "$(typeof "$f")" "$f"; done
printf '%s\0' -
[ $# -eq 0 ] || stat -c '%s %Y' -- "$@" 2>/dev/null
exit 0
`

// statScript prints, after the marker, "type\0size mtime" for $1, or
// "none\0" if there's nothing there.
const statScript = typeOfFn + `p=$1
printf 'agentctl-stat-v1\0'
if [ ! -e "$p" ] && [ ! -L "$p" ]; then printf 'none\0'; exit 0; fi
printf '%s\0' "$(typeof "$p")"
if [ -L "$p" ] && [ -e "$p" ]; then stat -L -c '%s %Y' -- "$p"; else stat -c '%s %Y' -- "$p"; fi
`

const catScript = `p=$1
if [ ! -e "$p" ]; then echo "$p doesn't exist" >&2; exit 4; fi
if [ ! -f "$p" ]; then echo "$p isn't a file" >&2; exit 3; fi
printf 'agentctl-cat-v1\0'
exec cat -- "$p"
`

// writeScript writes stdin to $1 (a leading ~/ is the home): in place if
// it exists (so its mode, owner and links stay), else as a new file in an
// existing folder. With $2 = new it refuses to replace anything.
const writeScript = `p=$1 how=$2
case $p in "~/"*) p=$HOME/${p#"~/"} ;; esac
d=$(dirname -- "$p")
if [ ! -d "$d" ]; then echo "$d doesn't exist" >&2; exit 4; fi
if [ -d "$p" ]; then echo "$p is a folder" >&2; exit 3; fi
if [ "$how" = new ] && { [ -e "$p" ] || [ -L "$p" ]; }; then echo "$p already exists" >&2; exit 5; fi
if [ -e "$p" ] && [ ! -f "$p" ]; then echo "$p isn't a file" >&2; exit 3; fi
cat > "$p"
`

// grepScript searches folder $1 (a leading ~ is the home) for $3 (fixed string unless $2 has r,
// case-insensitive if it has i): with git grep, tracked and untracked
// files but not ignored ones, in a git worktree; with grep -r elsewhere.
// After "z\0", matches come as "path\0line\0text\n" from git grep or
// "path\0line:text\n" from grep -Z; after "p\0", as "path:line:text\n" from
// a grep without -Z (busybox), split at the first ":<digits>:".
const grepScript = `d=$1 opts=$2 pat=$3 max=$4
case $d in "~") d=$HOME ;; "~/"*) d=$HOME/${d#"~/"} ;; esac
cd -- "$d" 2>/dev/null || { echo "$d isn't a folder you can open" >&2; exit 3; }
set -- -F
case $opts in *r*) set -- -E ;; esac
case $opts in *i*) set -- "$@" -i ;; esac
printf 'agentctl-grep-v1\0%s\0' "$PWD"
if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	printf 'z\0'
	git -c core.quotePath=false grep -n -I -z --untracked --no-color "$@" -e "$pat" -- . 2>/dev/null | head -n "$max"
elif echo x | grep -Z x >/dev/null 2>&1; then
	printf 'z\0'
	grep -r -n -I -Z "$@" -e "$pat" . 2>/dev/null | head -n "$max"
else
	printf 'p\0'
	grep -r -n "$@" -e "$pat" . 2>/dev/null | head -n "$max"
fi
exit 0
`

// fileEntry is one entry of a folder, or one path's stat.
type fileEntry struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // file, dir, link-file, link-dir, other
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // seconds since the epoch
}

type filesList struct {
	SchemaVersion int         `json:"schemaVersion"`
	Sandbox       string      `json:"sandbox"`
	Path          string      `json:"path"`
	Entries       []fileEntry `json:"entries"`
}

type filesStat struct {
	SchemaVersion int    `json:"schemaVersion"`
	Sandbox       string `json:"sandbox"`
	Path          string `json:"path"`
	Exists        bool   `json:"exists"`
	Type          string `json:"type,omitempty"`
	Size          int64  `json:"size"`
	MTime         int64  `json:"mtime"`
}

type grepMatch struct {
	Path string `json:"path"` // relative to the folder searched
	Line int    `json:"line"`
	Text string `json:"text"`
}

type filesGrep struct {
	SchemaVersion int         `json:"schemaVersion"`
	Sandbox       string      `json:"sandbox"`
	Path          string      `json:"path"`
	Pattern       string      `json:"pattern"`
	Matches       []grepMatch `json:"matches"`
	Truncated     bool        `json:"truncated"`
}

var typeNames = map[string]string{"f": "file", "d": "dir", "l": "link-file", "L": "link-dir", "o": "other"}

// guestPath checks a path given for the sandbox: absolute, and cleaned.
func guestPath(p string) (string, error) {
	return checkGuestPath(p, false)
}

// checkGuestPath is guestPath, also taking ~ or ~/... (the sandbox user's
// home) when tilde is set.
func checkGuestPath(p string, tilde bool) (string, error) {
	if tilde && (p == "~" || strings.HasPrefix(p, "~/")) {
		if strings.ContainsRune(p, 0) {
			return "", errors.New("a path can't contain a NUL byte")
		}
		if p == "~" {
			return p, nil
		}
		return "~/" + strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(p, "~/")), "/"), nil
	}
	if p == "" || !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%q isn't an absolute path in the sandbox", p)
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("a path can't contain a NUL byte")
	}
	return path.Clean(p), nil
}

// runFilesScript runs script in the sandbox with args, returns what it
// printed after marker, and turns a failure into an error carrying the
// script's message.
func runFilesScript(cmd *cobra.Command, p provider.Provider, name, script, marker string, stdin io.Reader, limit int, args ...string) ([]byte, error) {
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	out := &cappedBuffer{limit: limit + len(marker) + 64<<10}
	var errb cappedBuffer
	errb.limit = 16 << 10
	code, err := p.Exec(cmd.Context(), name, provider.ExecOptions{
		Command: append([]string{"sh", "-c", script, "agentctl"}, args...),
		Stdin:   stdin,
		Stdout:  out,
		Stderr:  &errb,
		TTY:     provider.TTYDisable,
	})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		msg := strings.TrimSpace(sanitizeText(errb.buf.String()))
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", code)
		}
		return nil, &filesError{code: code, msg: msg}
	}
	if out.over {
		return nil, fmt.Errorf("the answer from the sandbox is larger than %d MiB", limit>>20)
	}
	b := out.buf.Bytes()
	if marker == "" {
		return b, nil
	}
	at := bytes.Index(b, []byte(marker))
	if at < 0 {
		return nil, errors.New("the sandbox's answer is missing its header")
	}
	return b[at+len(marker):], nil
}

// filesError is a script that ran and refused: 3 wrong kind of thing, 4
// not found, 5 already exists.
type filesError struct {
	code int
	msg  string
}

func (e *filesError) Error() string { return "in the sandbox: " + e.msg }

type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); len(p) > room {
		c.over = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// sanitizeText shows control characters other than newline and tab
// escaped, and invalid UTF-8 as U+FFFD.
func sanitizeText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func parseSizeMTime(s string) (int64, int64, bool) {
	f := strings.Fields(s)
	if len(f) != 2 {
		return 0, 0, false
	}
	size, err1 := strconv.ParseInt(f[0], 10, 64)
	mtime, err2 := strconv.ParseInt(f[1], 10, 64)
	return size, mtime, err1 == nil && err2 == nil
}

// parseLs parses lsScript's answer. Names are the sandbox's: they can be
// anything but "/" and NUL, and a name that is "." or ".." or holds a "/"
// is refused rather than passed on.
func parseLs(b []byte) ([]fileEntry, error) {
	toks := bytes.Split(b, []byte{0})
	var entries []fileEntry
	i := 0
	for ; i < len(toks); i += 2 {
		t := string(toks[i])
		if t == "-" {
			break
		}
		if i+1 >= len(toks) {
			return nil, errors.New("the sandbox's folder listing ended early")
		}
		typ, ok := typeNames[t]
		name := string(toks[i+1])
		if !ok || name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			return nil, errors.New("malformed entry in the sandbox's folder listing")
		}
		entries = append(entries, fileEntry{Name: name, Type: typ})
	}
	if i >= len(toks) {
		return nil, errors.New("the sandbox's folder listing ended early")
	}
	rest := bytes.Join(toks[i+1:], nil)
	lines := strings.Split(strings.TrimSpace(string(rest)), "\n")
	if len(lines) == len(entries) {
		for k, l := range lines {
			entries[k].Size, entries[k].MTime, _ = parseSizeMTime(l)
		}
	}
	if entries == nil {
		entries = []fileEntry{}
	}
	return entries, nil
}

var plainGrepLine = regexp.MustCompile(`^(.+?):([0-9]+):`)

func parseGrep(b []byte) ([]grepMatch, error) {
	matches := []grepMatch{}
	kind, b, _ := bytes.Cut(b, []byte{0})
	if string(kind) != "z" && string(kind) != "p" {
		return nil, errors.New("malformed header in the sandbox's search results")
	}
	for _, rec := range bytes.Split(b, []byte{'\n'}) {
		if len(rec) == 0 {
			continue
		}
		var parts [][]byte
		if string(kind) == "p" {
			m := plainGrepLine.FindSubmatch(rec)
			if m == nil || bytes.IndexByte(rec, 0) >= 0 {
				return nil, errors.New("malformed match in the sandbox's search results")
			}
			parts = [][]byte{m[1], m[2], rec[len(m[0]):]}
		} else {
			parts = bytes.SplitN(rec, []byte{0}, 3)
		}
		if len(parts) == 2 { // grep: "line:text" after the name
			num, text, ok := bytes.Cut(parts[1], []byte{':'})
			if !ok {
				return nil, errors.New("malformed match in the sandbox's search results")
			}
			parts = [][]byte{parts[0], num, text}
		}
		if len(parts) != 3 {
			return nil, errors.New("malformed match in the sandbox's search results")
		}
		line, err := strconv.Atoi(string(parts[1]))
		if err != nil || line < 1 {
			return nil, errors.New("malformed line number in the sandbox's search results")
		}
		p := strings.TrimPrefix(string(parts[0]), "./")
		if p == "" || strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, "/../") {
			return nil, errors.New("malformed path in the sandbox's search results")
		}
		text := string(parts[2])
		if len(text) > 500 {
			cut := 500
			for cut > 0 && !utf8.RuneStart(text[cut]) {
				cut--
			}
			text = text[:cut] + "…"
		}
		matches = append(matches, grepMatch{Path: p, Line: line, Text: strings.ToValidUTF8(text, "\uFFFD")})
	}
	return matches, nil
}

func newFilesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "files",
		Short: "Look at and edit files inside a running sandbox",
		Long: `Look at and edit files inside a running sandbox, as the sandbox user: the
same files the agent sees, nothing on this machine. The VS Code extension's
Sandbox Files view is built on these. Paths are absolute paths in the
sandbox.`,
	}

	ls := &cobra.Command{
		Use:   "ls <sandbox> <folder>",
		Short: "List a folder in the sandbox (~ is the sandbox user's home)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			dir, err := checkGuestPath(args[1], true)
			if err != nil {
				return err
			}
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			b, err := runFilesScript(cmd, p, name, lsScript, lsMarker, nil, 16<<20, dir)
			if err != nil {
				return err
			}
			resolved, b, _ := bytes.Cut(b, []byte{0})
			if dir, err = guestPath(string(resolved)); err != nil {
				return fmt.Errorf("the sandbox answered with a folder that isn't an absolute path: %w", err)
			}
			entries, err := parseLs(b)
			if err != nil {
				return err
			}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), filesList{SchemaVersion: filesSchemaVersion, Sandbox: name, Path: dir, Entries: entries})
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			for _, e := range entries {
				n := sanitizeText(e.Name)
				if e.Type == "dir" || e.Type == "link-dir" {
					n += "/"
				}
				fmt.Fprintf(tw, "%s\t%d\t%s\n", n, e.Size, e.Type)
			}
			return tw.Flush()
		},
	}

	stat := &cobra.Command{
		Use:   "stat <sandbox> <path>",
		Short: "Say what is at a path in the sandbox",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			pth, err := guestPath(args[1])
			if err != nil {
				return err
			}
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			b, err := runFilesScript(cmd, p, name, statScript, statMarker, nil, 64<<10, pth)
			if err != nil {
				return err
			}
			st := filesStat{SchemaVersion: filesSchemaVersion, Sandbox: name, Path: pth}
			typ, rest, _ := bytes.Cut(b, []byte{0})
			if string(typ) != "none" {
				t, ok := typeNames[string(typ)]
				if !ok {
					return errors.New("malformed answer from the sandbox")
				}
				st.Exists, st.Type = true, t
				st.Size, st.MTime, _ = parseSizeMTime(string(rest))
			}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), st)
			}
			if !st.Exists {
				fmt.Fprintf(cmd.OutOrStdout(), "%s: nothing there\n", sanitizeText(pth))
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s, %d bytes\n", sanitizeText(pth), st.Type, st.Size)
			return nil
		},
	}

	cat := &cobra.Command{
		Use:   "cat <sandbox> <file>",
		Short: fmt.Sprintf("Print a file from the sandbox (at most %d MiB)", maxFileSize>>20),
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			pth, err := guestPath(args[1])
			if err != nil {
				return err
			}
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			b, err := runFilesScript(cmd, p, name, catScript, catMarker, nil, maxFileSize, pth)
			if err != nil {
				return err
			}
			_, err = terminalSafe(cmd.OutOrStdout()).Write(b)
			return err
		},
	}

	write := &cobra.Command{
		Use:   "write <sandbox> <file>",
		Short: "Write stdin to a file in the sandbox, replacing its content",
		Long: `Write stdin to a file in the sandbox. An existing file is overwritten in
place, keeping its mode; a new one is created in an existing folder. With
--new, an existing file is an error. ~/ at the start of <file> is the
sandbox user's home.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			pth, err := checkGuestPath(args[1], true)
			if err != nil {
				return err
			}
			if pth == "~" {
				return errors.New("~ is a folder")
			}
			data, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxFileSize+1))
			if err != nil {
				return err
			}
			if len(data) > maxFileSize {
				return fmt.Errorf("the file is larger than %d MiB", maxFileSize>>20)
			}
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			how := "replace"
			if n, _ := cmd.Flags().GetBool("new"); n {
				how = "new"
			}
			_, err = runFilesScript(cmd, p, name, writeScript, "", bytes.NewReader(data), 64<<10, pth, how)
			return err
		},
	}
	write.Flags().Bool("new", false, "refuse to replace an existing file")

	grep := &cobra.Command{
		Use:     "grep <sandbox> <folder> <text>",
		Example: `  agentctl files grep demo ~ TODO`,
		Short:   "Search the files under a folder in the sandbox",
		Long: fmt.Sprintf(`Search the files under a folder in the sandbox for a fixed string (a
regular expression with --regex). In a git worktree it searches tracked and
untracked files, skipping ignored ones, with git grep; elsewhere, everything
with grep -r. Binary files are skipped. At most %d matches.`, maxGrepMatches),
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, text := args[0], args[2]
			dir, err := checkGuestPath(args[1], true)
			if err != nil {
				return err
			}
			if text == "" || strings.ContainsAny(text, "\x00\n") {
				return errors.New("the search text must be one non-empty line")
			}
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			opts := ""
			if r, _ := cmd.Flags().GetBool("regex"); r {
				opts += "r"
			}
			if i, _ := cmd.Flags().GetBool("ignore-case"); i {
				opts += "i"
			}
			b, err := runFilesScript(cmd, p, name, grepScript, grepMarker, nil, 16<<20, dir, opts, text, strconv.Itoa(maxGrepMatches+1))
			if err != nil {
				return err
			}
			resolved, b, _ := bytes.Cut(b, []byte{0})
			if dir, err = guestPath(string(resolved)); err != nil {
				return fmt.Errorf("the sandbox answered with a folder that isn't an absolute path: %w", err)
			}
			matches, err := parseGrep(b)
			if err != nil {
				return err
			}
			res := filesGrep{SchemaVersion: filesSchemaVersion, Sandbox: name, Path: dir, Pattern: text, Matches: matches}
			if len(matches) > maxGrepMatches {
				res.Matches, res.Truncated = matches[:maxGrepMatches], true
			}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			for _, m := range res.Matches {
				fmt.Fprintf(cmd.OutOrStdout(), "%s:%d:%s\n", sanitizeText(m.Path), m.Line, sanitizeText(m.Text))
			}
			if res.Truncated {
				fmt.Fprintf(cmd.ErrOrStderr(), "agentctl: showing the first %d matches\n", maxGrepMatches)
			}
			return nil
		},
	}
	grep.Flags().Bool("regex", false, "the text is an extended regular expression")
	grep.Flags().BoolP("ignore-case", "i", false, "ignore case")

	cmd.AddCommand(ls, stat, cat, write, grep)
	return cmd
}
