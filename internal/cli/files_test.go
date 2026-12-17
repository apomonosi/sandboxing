package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

// filesGuest creates and starts a sandbox whose "guest" is this machine,
// and returns it with a folder to look at.
func filesGuest(t *testing.T) (localGuest, string) {
	t.Helper()
	useIsolatedConfig(t)
	t.Setenv("HOME", t.TempDir())
	p := localGuest{fake.New()}
	if out, err := executeProvider(t, p, "create", "demo", "--image=ubuntu", "--mount-none"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if out, err := executeProvider(t, p, "start", "demo"); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	dir := t.TempDir()
	for p, c := range map[string]string{
		"main.go":           "package main\n\nfunc main() {\n\tprintln(\"needle\")\n}\n",
		"sub/deep.txt":      "a\nNeedle here\n",
		".hidden":           "x",
		"..odd":             "y",
		"name with spaces":  "z",
		"bin.dat":           "needle\x00binary",
		"sub/inner/x.txt":   "",
		"ignored/needle.go": "needle\n",
	} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("sub", filepath.Join(dir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "broken")); err != nil {
		t.Fatal(err)
	}
	return p, dir
}

func TestFiles_Ls(t *testing.T) {
	p, dir := filesGuest(t)
	out, err := executeProvider(t, p, "--output", "json", "files", "ls", "demo", dir)
	if err != nil {
		t.Fatalf("ls: %v\n%s", err, out)
	}
	var l filesList
	if err := json.Unmarshal([]byte(out), &l); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := map[string]fileEntry{}
	for _, e := range l.Entries {
		got[e.Name] = e
	}
	want := map[string]string{
		"main.go": "file", "sub": "dir", ".hidden": "file", "..odd": "file", "name with spaces": "file",
		"linkdir": "link-dir", "broken": "link-file", "bin.dat": "file", "ignored": "dir",
	}
	if len(got) != len(want) {
		t.Errorf("entries = %+v, want %d", l.Entries, len(want))
	}
	for n, typ := range want {
		if got[n].Type != typ {
			t.Errorf("%s: type %q, want %q", n, got[n].Type, typ)
		}
	}
	if e := got["main.go"]; e.Size != 49 || e.MTime == 0 {
		t.Errorf("main.go = %+v, want size 49 and an mtime", e)
	}

	home := os.Getenv("HOME")
	if err := os.WriteFile(filepath.Join(home, "in-home"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = executeProvider(t, p, "--output", "json", "files", "ls", "demo", "~")
	if err != nil || !strings.Contains(out, `"path": "`+home+`"`) || !strings.Contains(out, `"in-home"`) {
		t.Errorf("ls ~ = %v\n%s", err, out)
	}

	empty := t.TempDir()
	out, err = executeProvider(t, p, "--output", "json", "files", "ls", "demo", empty)
	if err != nil || !strings.Contains(out, `"entries": []`) {
		t.Errorf("ls of an empty folder = %v\n%s", err, out)
	}
	if _, err := executeProvider(t, p, "files", "ls", "demo", filepath.Join(dir, "nope")); err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Errorf("ls of a missing folder = %v", err)
	}
	if _, err := executeProvider(t, p, "files", "ls", "demo", "relative"); err == nil {
		t.Error("ls accepted a relative path")
	}
}

func TestFiles_StatCatWrite(t *testing.T) {
	p, dir := filesGuest(t)
	stat := func(path string) filesStat {
		t.Helper()
		out, err := executeProvider(t, p, "--output", "json", "files", "stat", "demo", path)
		if err != nil {
			t.Fatalf("stat %s: %v\n%s", path, err, out)
		}
		var st filesStat
		if err := json.Unmarshal([]byte(out), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := stat(filepath.Join(dir, "main.go")); !st.Exists || st.Type != "file" || st.Size != 49 {
		t.Errorf("stat main.go = %+v", st)
	}
	if st := stat(filepath.Join(dir, "linkdir")); st.Type != "link-dir" {
		t.Errorf("stat linkdir = %+v", st)
	}
	if st := stat(filepath.Join(dir, "nope")); st.Exists {
		t.Errorf("stat of nothing = %+v", st)
	}

	out, err := executeProvider(t, p, "files", "cat", "demo", filepath.Join(dir, "bin.dat"))
	if err != nil || out != "needle\x00binary" {
		t.Errorf("cat = %q, %v (want the bytes unchanged when not on a terminal)", out, err)
	}
	if _, err := executeProvider(t, p, "files", "cat", "demo", filepath.Join(dir, "sub")); err == nil || !strings.Contains(err.Error(), "isn't a file") {
		t.Errorf("cat of a folder = %v", err)
	}

	target := filepath.Join(dir, "main.go")
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := executeStdin(t, p, "new content\n", "files", "write", "demo", target); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(target); string(data) != "new content\n" {
		t.Errorf("after write: %q", data)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o755 {
		t.Errorf("write changed the mode to %o", fi.Mode().Perm())
	}
	if _, err := executeStdin(t, p, "x", "files", "write", "--new", "demo", target); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("write --new over a file = %v", err)
	}
	fresh := filepath.Join(dir, "sub", "fresh.txt")
	if _, err := executeStdin(t, p, "hello", "files", "write", "--new", "demo", fresh); err != nil {
		t.Errorf("write --new: %v", err)
	}
	if _, err := executeStdin(t, p, "x", "files", "write", "demo", filepath.Join(dir, "nodir", "f")); err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Errorf("write into a missing folder = %v", err)
	}
	if _, err := executeStdin(t, p, "notes", "files", "write", "demo", "~/notes.md"); err != nil {
		t.Errorf("write ~/notes.md: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "notes.md")); string(data) != "notes" {
		t.Errorf("~/notes.md holds %q", data)
	}
	if _, err := executeStdin(t, p, "x", "files", "write", "demo", "~"); err == nil {
		t.Error("write ~ was accepted")
	}
}

func TestFiles_Grep(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	p, dir := filesGuest(t)
	grep := func(args ...string) filesGrep {
		t.Helper()
		out, err := executeProvider(t, p, append([]string{"--output", "json", "files", "grep", "demo"}, args...)...)
		if err != nil {
			t.Fatalf("grep %v: %v\n%s", args, err, out)
		}
		var g filesGrep
		if err := json.Unmarshal([]byte(out), &g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	paths := func(g filesGrep) string {
		var s []string
		for _, m := range g.Matches {
			s = append(s, m.Path)
		}
		return strings.Join(s, ",")
	}

	// Not a git repository: plain grep, binary files skipped.
	g := grep(dir, "needle")
	if got := paths(g); got != "ignored/needle.go,main.go" && got != "main.go,ignored/needle.go" {
		t.Errorf("grep without git = %q", got)
	}
	if g := grep("-i", dir, "NEEDLE"); len(g.Matches) != 3 {
		t.Errorf("grep -i = %+v", g.Matches)
	}

	// A git worktree: git grep, ignored files skipped, untracked ones found.
	for _, args := range [][]string{{"init", "-q"}, {"add", "main.go"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g = grep("-i", dir, "needle")
	if got := paths(g); got != "main.go,sub/deep.txt" {
		t.Errorf("git grep = %q, want main.go and sub/deep.txt", got)
	}
	for _, m := range g.Matches {
		if m.Path == "main.go" && (m.Line != 4 || !strings.Contains(m.Text, "println")) {
			t.Errorf("match = %+v", m)
		}
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "notes.txt"), []byte("needle in home\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if g := grep("~", "needle"); g.Path != os.Getenv("HOME") || paths(g) != "notes.txt" {
		t.Errorf("grep ~ = %s %+v", g.Path, g.Matches)
	}
	if g := grep("--regex", dir, "Need+le h"); paths(g) != "sub/deep.txt" {
		t.Errorf("grep --regex = %+v", g.Matches)
	}
}

func TestParseGrep_Plain(t *testing.T) {
	got, err := parseGrep([]byte("p\x00./a b.txt:12:x: y\n./sub/c:3:z\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (grepMatch{Path: "a b.txt", Line: 12, Text: "x: y"}) || got[1] != (grepMatch{Path: "sub/c", Line: 3, Text: "z"}) {
		t.Errorf("parseGrep plain = %+v", got)
	}
}

func TestParseLs_RejectsBadNames(t *testing.T) {
	for _, in := range []string{"f\x00a/b\x00-\x00", "f\x00..\x00-\x00", "x\x00a\x00-\x00", "f\x00a\x00"} {
		if _, err := parseLs([]byte(in)); err == nil {
			t.Errorf("parseLs(%q) accepted it", in)
		}
	}
}

func TestParseGrep_RejectsEscapingPaths(t *testing.T) {
	for _, in := range []string{"z\x00../x\x001\x00t\n", "z\x00/etc/passwd\x001\x00t\n", "z\x00a/../../b\x001\x00t\n", "z\x00a\x00zero\x00t\n", "p\x00../x:1:t\n", "x\x00a\x001\x00t\n"} {
		if _, err := parseGrep([]byte(in)); err == nil {
			t.Errorf("parseGrep(%q) accepted it", in)
		}
	}
}
