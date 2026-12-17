package review

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
)

// gitEnv isolates every git run in these tests from the machine's own
// configuration and gives commits an identity.
func gitEnv(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	for k, v := range map[string]string{
		"HOME":                home,
		"GIT_CONFIG_GLOBAL":   filepath.Join(home, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(k, v)
	}
}

// localExec runs "guest" commands on this machine: the scripts and git
// are real, only the VM isn't. Root is ignored (the test user owns
// everything already).
func localExec(t *testing.T) ExecFunc {
	return func(ctx context.Context, opts provider.ExecOptions) (int, error) {
		if opts.TTY != provider.TTYDisable {
			t.Errorf("guest command %v asked for TTY mode %v, want TTYDisable", opts.Command, opts.TTY)
		}
		cmd := exec.CommandContext(ctx, opts.Command[0], opts.Command[1:]...)
		cmd.Dir = opts.Workdir
		cmd.Stdin, cmd.Stdout, cmd.Stderr = opts.Stdin, opts.Stdout, opts.Stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), nil
		}
		if err != nil {
			return -1, err
		}
		return 0, nil
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	host string // host project
	l    Layout
	ex   ExecFunc
	ctx  context.Context
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	gitEnv(t)
	host := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(host, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, host, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(host, "README.md"), "hello\n")
	git(t, host, "add", ".")
	git(t, host, "commit", "-q", "-m", "base")
	guest := filepath.Join(t.TempDir(), "guest", "proj")
	return fixture{
		host: host,
		l:    Layout{Mount: host, Repo: guest, Tasks: guest + ".agentctl"},
		ex:   localExec(t),
		ctx:  context.Background(),
	}
}

func (f fixture) setup(t *testing.T) string {
	t.Helper()
	created, base, err := Setup(f.ctx, f.ex, f.l)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if !created {
		t.Fatal("Setup: created = false on a fresh guest")
	}
	return base
}

// agentCommit makes a commit in a task's worktree, as the agent would.
func (f fixture) agentCommit(t *testing.T, task string, files map[string]string, msg string) {
	t.Helper()
	wt := f.l.Worktree(task)
	for p, c := range files {
		writeFile(t, filepath.Join(wt, p), c)
	}
	git(t, wt, "add", "-A")
	git(t, wt, "commit", "-q", "-m", msg)
}

func TestReview_EndToEnd(t *testing.T) {
	f := newFixture(t)
	hostHead := git(t, f.host, "rev-parse", "HEAD")

	base := f.setup(t)
	if base != hostHead {
		t.Errorf("Setup base = %s, want the host HEAD %s", base, hostHead)
	}
	if created, _, err := Setup(f.ctx, f.ex, f.l); err != nil || created {
		t.Errorf("second Setup = (%v, %v), want (false, nil)", created, err)
	}

	f.agentCommit(t, DefaultTask, map[string]string{"main.go": "package main\n"}, "add main")
	f.agentCommit(t, DefaultTask, map[string]string{".vscode/settings.json": `{"git.path":"/tmp/evil"}`}, "editor settings")
	writeFile(t, filepath.Join(f.l.Worktree(DefaultTask), "notes.txt"), "wip\n")

	tasks, err := List(f.ctx, f.ex, f.l, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Name != DefaultTask {
		t.Fatalf("List = %+v, want just the default task", tasks)
	}
	tk := tasks[0]
	if len(tk.Commits) != 2 || tk.Commits[0].Subject != "editor settings" || tk.Base != base {
		t.Errorf("task = %+v, want two commits on the base", tk)
	}
	if len(tk.Files) != 2 || len(tk.Uncommitted) != 1 || tk.Uncommitted[0].Status != "??" || tk.Uncommitted[0].Path != "notes.txt" {
		t.Errorf("files = %+v, uncommitted = %+v", tk.Files, tk.Uncommitted)
	}

	// Bring the branch out.
	bundle := filepath.Join(t.TempDir(), "b.bundle")
	out, err := os.Create(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := Bundle(f.ctx, f.ex, f.l, DefaultTask, out); err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	out.Close()
	ref := HostRef("demo", DefaultTask)
	tip, err := Import(f.ctx, f.host, bundle, DefaultTask, ref)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if tip != tk.Tip {
		t.Errorf("imported tip %s, want the guest's %s", tip, tk.Tip)
	}
	if got := git(t, f.host, "rev-parse", "HEAD"); got != hostHead {
		t.Errorf("Import moved the host HEAD to %s", got)
	}
	if got := git(t, f.host, "status", "--porcelain"); got != "" {
		t.Errorf("Import touched the host working tree: %q", got)
	}

	r, err := Describe(f.ctx, f.host, ref, profile.DefaultProtectedPaths)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if len(r.Commits) != 2 || len(r.Protected()) != 1 || r.Protected()[0].Path != ".vscode/settings.json" {
		t.Errorf("Describe = %+v, want 2 commits and .vscode/settings.json protected", r)
	}

	var mergeOut bytes.Buffer
	if err := Merge(f.ctx, f.host, ref, false, &mergeOut); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if got := git(t, f.host, "rev-parse", "HEAD"); got != tip {
		t.Errorf("after Merge HEAD = %s, want %s", got, tip)
	}

	// A new task starts from the host's HEAD as it is now.
	nb, err := NewTask(f.ctx, f.ex, f.l, "t2", "")
	if err != nil {
		t.Fatalf("NewTask: %v", err)
	}
	if nb != tip {
		t.Errorf("NewTask base = %s, want the host's new HEAD %s", nb, tip)
	}
	if _, err := NewTask(f.ctx, f.ex, f.l, "t2", ""); err == nil {
		t.Error("NewTask for an existing task succeeded")
	}

	// A task with no commits can't be bundled.
	if err := Bundle(f.ctx, f.ex, f.l, "t2", &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no commits") {
		t.Errorf("Bundle(empty task) = %v, want a 'no commits' error", err)
	}

	if err := DeleteTask(f.ctx, f.ex, f.l, "t2", false); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if tasks, _ := List(f.ctx, f.ex, f.l, ""); len(tasks) != 1 {
		t.Errorf("after DeleteTask, List = %+v, want only the default task", tasks)
	}
}

func TestReview_ApplyAndDiscardUncommitted(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	wt := f.l.Worktree(DefaultTask)
	writeFile(t, filepath.Join(wt, "src", "new.go"), "package src\n")
	writeFile(t, filepath.Join(wt, "run.sh"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(wt, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(wt, "README.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, ".envrc"), "evil\n")

	done, err := Apply(f.ctx, f.ex, f.l, DefaultTask, f.host, []string{"src/new.go", "run.sh", "README.md"}, profile.DefaultProtectedPaths, false)
	if err != nil {
		t.Fatalf("Apply: %v (done %v)", err, done)
	}
	if b, _ := os.ReadFile(filepath.Join(f.host, "src", "new.go")); string(b) != "package src\n" {
		t.Errorf("src/new.go = %q", b)
	}
	if info, _ := os.Stat(filepath.Join(f.host, "run.sh")); info == nil || info.Mode().Perm() != 0o755 {
		t.Errorf("run.sh mode = %v, want 0755", info)
	}
	if _, err := os.Stat(filepath.Join(f.host, "README.md")); !os.IsNotExist(err) {
		t.Errorf("README.md still on the host after applying its deletion: %v", err)
	}

	if _, err := Apply(f.ctx, f.ex, f.l, DefaultTask, f.host, []string{".envrc"}, profile.DefaultProtectedPaths, false); err == nil {
		t.Error("Apply(.envrc) without --allow-protected succeeded")
	}
	if _, err := Apply(f.ctx, f.ex, f.l, DefaultTask, f.host, []string{".envrc"}, profile.DefaultProtectedPaths, true); err != nil {
		t.Errorf("Apply(.envrc, allowProtected) = %v", err)
	}

	if err := Discard(f.ctx, f.ex, f.l, DefaultTask, nil); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	tasks, err := List(f.ctx, f.ex, f.l, DefaultTask)
	if err != nil || len(tasks) != 1 || len(tasks[0].Uncommitted) != 0 {
		t.Errorf("after Discard, List = %+v, %v; want no uncommitted files", tasks, err)
	}
}

// Apply never writes into .git, through a symlink, over a non-regular
// file, or out of the project, whatever the sandbox says.
func TestApply_Refusals(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	wt := f.l.Worktree(DefaultTask)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(f.host, "link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, "link", "x.txt"), "x\n")
	writeFile(t, filepath.Join(wt, "dir", "f"), "x\n")
	if err := os.MkdirAll(filepath.Join(f.host, "dir", "f"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{
		".git/hooks/pre-commit", ".GIT/config", "sub/.git/config",
		"../escape", "/etc/passwd", "link/x.txt", "dir/f",
		".gi​t/config",
	} {
		if _, err := Apply(f.ctx, f.ex, f.l, DefaultTask, f.host, []string{p}, nil, true); err == nil {
			t.Errorf("Apply(%q) succeeded, want a refusal", p)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("something was written through the symlink: %v", entries)
	}
}

// The heart of the import design: a bundle carrying a tree entry named
// .git must be rejected, even though git doesn't fsck a fetch straight
// from a bundle.
func TestImport_RejectsMaliciousTree(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	repo := f.l.Repo
	evilBlob := hashObject(t, repo, "blob", []byte("[core]\n\tfsmonitor = evil\n"))
	inner := hashObject(t, repo, "tree", treeEntry("100644", "config", evilBlob))
	top := hashObject(t, repo, "tree", treeEntry("40000", ".git", inner))
	parent := git(t, repo, "rev-parse", "refs/agentctl/bases/"+DefaultTask)
	commit := git(t, repo, "commit-tree", top, "-p", parent, "-m", "evil")
	git(t, repo, "update-ref", "refs/heads/agent/"+DefaultTask, commit)

	bundle := filepath.Join(t.TempDir(), "evil.bundle")
	out, _ := os.Create(bundle)
	if err := Bundle(f.ctx, f.ex, f.l, DefaultTask, out); err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	out.Close()

	ref := HostRef("demo", DefaultTask)
	_, err := Import(f.ctx, f.host, bundle, DefaultTask, ref)
	if err == nil {
		t.Fatal("Import accepted a tree with a .git entry")
	}
	if !strings.Contains(err.Error(), "fsck") {
		t.Errorf("Import error = %v, want it to come from fsck", err)
	}
	if sha := ResolveHostRef(f.ctx, f.host, ref); sha != "" {
		t.Errorf("Import created %s = %s despite failing", ref, sha)
	}
	if _, err := exec.Command("git", "-C", f.host, "cat-file", "-e", commit).CombinedOutput(); err == nil {
		t.Error("the malicious commit is in the host's object store")
	}
}

func TestImport_RejectsGarbage(t *testing.T) {
	f := newFixture(t)
	bad := filepath.Join(t.TempDir(), "bad.bundle")
	writeFile(t, bad, "# v2 git bundle\nnot really\n")
	if _, err := Import(f.ctx, f.host, bad, DefaultTask, HostRef("demo", DefaultTask)); err == nil {
		t.Error("Import accepted a garbage bundle")
	}
}

func hashObject(t *testing.T, repo, typ string, content []byte) string {
	t.Helper()
	cmd := exec.Command("git", "-C", repo, "hash-object", "-t", typ, "-w", "--stdin", "--literally")
	cmd.Stdin = bytes.NewReader(content)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hash-object: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func treeEntry(mode, name, sha string) []byte {
	raw := make([]byte, 20)
	for i := 0; i < 20; i++ {
		var b byte
		for _, c := range sha[2*i : 2*i+2] {
			b <<= 4
			if c >= 'a' {
				b |= byte(c-'a') + 10
			} else {
				b |= byte(c - '0')
			}
		}
		raw[i] = b
	}
	return append([]byte(mode+" "+name+"\x00"), raw...)
}

func TestSetup_NeedsGitAndMount(t *testing.T) {
	f := newFixture(t)
	f.l.Mount = filepath.Join(t.TempDir(), "missing")
	if _, _, err := Setup(f.ctx, f.ex, f.l); err == nil || !strings.Contains(err.Error(), "review mount") {
		t.Errorf("Setup without the mount = %v, want an error naming the review mount", err)
	}
}

// TestSetup_ProjectOwnedByAnotherUser: on Incus the project mount shows up
// owned by a user the guest doesn't map (nobody), and git refuses to read
// a repository it doesn't own unless safe.directory reaches upload-pack
// too. Changing the owner needs root, so this runs only as root.
func TestSetup_ProjectOwnedByAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to give the project to another user")
	}
	f := newFixture(t)
	hostHead := git(t, f.host, "rev-parse", "HEAD")
	if out, err := exec.Command("chown", "-R", "65534:65534", f.host).CombinedOutput(); err != nil {
		t.Skipf("chown: %v\n%s", err, out)
	}
	if base := f.setup(t); base != hostHead {
		t.Errorf("Setup base = %s, want the host's HEAD %s", base, hostHead)
	}
	base, err := NewTask(f.ctx, f.ex, f.l, "second", "")
	if err != nil {
		t.Fatalf("NewTask from a project owned by another user: %v", err)
	}
	if base != hostHead {
		t.Errorf("NewTask base = %s, want %s", base, hostHead)
	}
}

func TestSetup_RefusesNonEmptyTarget(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.l.Repo, "something"), "x")
	if _, _, err := Setup(f.ctx, f.ex, f.l); err == nil || !strings.Contains(err.Error(), "isn't empty") {
		t.Errorf("Setup over a non-empty directory = %v, want a refusal", err)
	}
}

func TestParseList_RejectsMalformed(t *testing.T) {
	sha := strings.Repeat("a", 40)
	good := "noise from a profile\nagentctl-tasks-v1\x00T\x00default\x00" + sha + "\x00" + sha + "\x00C\x00-\x00F\x00-\x00U\x00-\x00"
	if _, err := parseList([]byte(good)); err != nil {
		t.Fatalf("parseList(good) = %v", err)
	}
	if _, err := parseList([]byte("T\x00")); err == nil {
		t.Error("parseList without the header succeeded")
	}
	for name, in := range map[string]string{
		"bad sha":       "T\x00default\x00nope\x00\x00C\x00-\x00F\x00-\x00U\x00-\x00",
		"bad task name": "T\x00../x\x00" + sha + "\x00\x00C\x00-\x00F\x00-\x00U\x00-\x00",
		"truncated":     "T\x00default\x00" + sha + "\x00",
		"bad status":    "T\x00default\x00" + sha + "\x00\x00C\x00-\x00F\x00xx\x00p\x00-\x00U\x00-\x00",
		"bad porcelain": "T\x00default\x00" + sha + "\x00\x00C\x00-\x00F\x00-\x00U\x00ab\x00-\x00",
		"stray token":   "X\x00",
	} {
		if _, err := parseList([]byte("agentctl-tasks-v1\x00" + in)); err == nil {
			t.Errorf("parseList(%s) succeeded, want an error", name)
		}
	}
}

func TestValidateTaskAndFrom(t *testing.T) {
	for _, ok := range []string{"default", "fix-123", "a.b_c"} {
		if err := ValidateTask(ok); err != nil {
			t.Errorf("ValidateTask(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-x", "A", "a/b", "a..b", "x.lock", "a b", strings.Repeat("a", 64)} {
		if err := ValidateTask(bad); err == nil {
			t.Errorf("ValidateTask(%q) = nil, want an error", bad)
		}
	}
	for _, ok := range []string{"main", "feature/x", "v1.2"} {
		if err := validateFrom(ok); err != nil {
			t.Errorf("validateFrom(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"+main", "a:b", "-x", "a..b", "x/", "a b"} {
		if err := validateFrom(bad); err == nil {
			t.Errorf("validateFrom(%q) = nil, want an error", bad)
		}
	}
}

func TestLayoutFor(t *testing.T) {
	l, err := LayoutFor("/home/me/src/app")
	if err != nil || l.Repo != "/home/me/src/app" || l.Tasks != "/home/me/src/app.agentctl" || l.Mount != MountPoint {
		t.Errorf("LayoutFor() = %+v, %v", l, err)
	}
	for _, bad := range []string{"relative", "/", "/etc/x", "/usr/local/src/app", "/mnt/data/app", "/root/app"} {
		if _, err := LayoutFor(bad); err == nil {
			t.Errorf("LayoutFor(%q) = nil error, want a refusal", bad)
		}
	}
}

func TestSanitize(t *testing.T) {
	if got := Sanitize("ok\tline\n\x1b]52;c;?\x07"); strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("Sanitize left control characters: %q", got)
	}
}
