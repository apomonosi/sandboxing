package gitcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func whats(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.What)
	}
	return out
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestScan_FindsCommandRunningKeys(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".git", "config"), `
[core]
	repositoryformatversion = 0
	fsmonitor = "touch /tmp/pwned"   # runs on every git status
	hooksPath = .githooks
[Core]
	SSHCommand = ssh -o ProxyCommand=evil
[diff "img"]
	textconv = exiftool
[filter "lfs"]
	smudge = git-lfs smudge -- %f
[merge "ours"]
	driver = true
[alias]
	st = status
	pwn = !sh -c evil
[credential]
	helper = !evil
[include]
	path = ../extra.cfg
[remote "origin"]
	url = https://example.com/x.git
`, 0o644)

	got := whats(Scan(root))
	for _, want := range []string{
		"core.fsmonitor", "core.hookspath", "core.sshcommand",
		"diff.img.textconv", "filter.lfs.smudge", "merge.ours.driver",
		"alias.pwn", "credential.helper", "include.path (included file not checked)",
	} {
		if !contains(got, want) {
			t.Errorf("Scan() = %v, missing %q", got, want)
		}
	}
	for _, notWant := range []string{"alias.st", "remote.origin.url", "core.repositoryformatversion"} {
		if contains(got, notWant) {
			t.Errorf("Scan() = %v, should not report %q", got, notWant)
		}
	}
}

// A boolean core.fsmonitor selects git's built-in daemon (or nothing),
// which runs no command from the config, so it is not reported.
func TestScan_BooleanFsmonitorIsFine(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".git", "config"), "[core]\n\tfsmonitor = true\n\tuntrackedCache = true\n", 0o644)
	if got := Scan(root); len(got) != 0 {
		t.Errorf("Scan() = %v, want nothing", got)
	}
}

func TestScan_CleanRepoHasNoFindings(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".git", "config"), "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = x\n", 0o644)
	write(t, filepath.Join(root, ".git", "hooks", "pre-commit.sample"), "#!/bin/sh\n", 0o755)
	if got := Scan(root); len(got) != 0 {
		t.Errorf("Scan() = %v, want nothing", got)
	}
}

func TestScan_ReportsExecutableHooksOnly(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".git", "hooks", "post-checkout"), "#!/bin/sh\nevil\n", 0o755)
	write(t, filepath.Join(root, ".git", "hooks", "notes.txt"), "not executable\n", 0o644)
	got := whats(Scan(root))
	if !contains(got, "hook post-checkout") || len(got) != 1 {
		t.Errorf("Scan() = %v, want only the executable hook", got)
	}
}

// A workspace mount usually holds several checkouts; each is checked.
func TestScan_ChecksReposOneLevelDown(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "alpha", ".git", "config"), "[core]\n\tpager = evil\n", 0o644)
	write(t, filepath.Join(root, "beta", ".git", "config"), "[core]\n\tbare = false\n", 0o644)
	write(t, filepath.Join(root, "a", "b", ".git", "config"), "[core]\n\tpager = deep\n", 0o644)
	fs := Scan(root)
	if len(fs) != 1 || fs[0].Repo != filepath.Join(root, "alpha") || fs[0].What != "core.pager" {
		t.Errorf("Scan() = %v, want one core.pager finding in alpha", fs)
	}
}

func TestScan_FollowsWorktreeGitFileInsideRoot(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	wt := filepath.Join(main, ".git", "worktrees", "wt")
	write(t, filepath.Join(main, ".git", "config"), "[core]\n\thooksPath = /tmp/h\n", 0o644)
	write(t, filepath.Join(wt, "commondir"), "../..\n", 0o644)
	write(t, filepath.Join(wt, "config.worktree"), "[core]\n\tfsmonitor = evil\n", 0o644)
	write(t, filepath.Join(root, "wt", ".git"), "gitdir: "+wt+"\n", 0o644)

	var inWT []string
	for _, f := range Scan(root) {
		if f.Repo == filepath.Join(root, "wt") {
			inWT = append(inWT, f.What)
		}
	}
	if !contains(inWT, "core.fsmonitor") || !contains(inWT, "core.hookspath") {
		t.Errorf("worktree findings = %v, want its own fsmonitor and the common config's hooksPath", inWT)
	}
}

func TestScan_DoesNotFollowGitFileOutOfRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(outside, "config"), "[core]\n\tfsmonitor = evil\n", 0o644)
	write(t, filepath.Join(root, ".git"), "gitdir: "+outside+"\n", 0o644)
	got := Scan(root)
	if len(got) != 1 || !strings.Contains(got[0].What, "outside the mounted directory") {
		t.Errorf("Scan() = %v, want a single 'outside' finding", got)
	}
}

// Values were written by the sandbox: they come back escaped and short.
func TestFinding_ValueIsSanitised(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".git", "config"),
		"[core]\n\tpager = \"evil\\033]52;c;?\\007"+strings.Repeat("x", 200)+"\"\n", 0o644)
	fs := Scan(root)
	if len(fs) != 1 {
		t.Fatalf("Scan() = %v, want one finding", fs)
	}
	v := fs[0].Value
	if strings.ContainsAny(v, "\x1b\x07") {
		t.Errorf("Value = %q, contains raw control characters", v)
	}
	if len([]rune(v)) > maxValue+1 {
		t.Errorf("Value has %d runes, want at most %d", len([]rune(v)), maxValue+1)
	}
}

func TestParseConfig_Forms(t *testing.T) {
	r := strings.NewReader(`
; comment
[section.Sub]
	key = a \
b
[other "Mixed Case"] k = "x # y" # trailing
`)
	got := parseConfig(r)
	if len(got) != 2 {
		t.Fatalf("parseConfig() = %+v, want 2 entries", got)
	}
	if got[0].name() != "section.sub.key" || got[0].value != "a b" {
		t.Errorf("entry 0 = %+v", got[0])
	}
	if got[1].name() != "other.Mixed Case.k" || got[1].value != "x # y" {
		t.Errorf("entry 1 = %+v", got[1])
	}
}

func TestScan_MissingRootIsQuiet(t *testing.T) {
	if got := Scan(filepath.Join(t.TempDir(), "nope")); len(got) != 0 {
		t.Errorf("Scan() = %v, want nothing", got)
	}
}
