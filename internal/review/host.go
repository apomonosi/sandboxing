package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/apomonosi/sandboxing/internal/profile"
)

// hostGit runs git on the host, in dir. core.fsmonitor is forced off on
// every call: the project may have been mounted writable at some point,
// and agentctl's own git commands shouldn't be what runs a planted one.
func hostGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return hostGitIO(ctx, dir, nil, args...)
}

func hostGitIO(ctx context.Context, dir string, stdout io.Writer, args ...string) ([]byte, error) {
	full := append([]string{"-C", dir, "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	if stdout != nil {
		cmd.Stdout = stdout
	}
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			msg := strings.TrimSpace(errBuf.String())
			if msg == "" {
				msg = err.Error()
			}
			return nil, fmt.Errorf("git %s: %s", args[0], msg)
		}
		return nil, fmt.Errorf("running git on the host: %w", err)
	}
	return out.Bytes(), nil
}

// CheckProject checks that dir is the top of a git working tree with at
// least one commit. Review mode clones the whole repository, so a
// subdirectory would be confusing: the guest would get more than was
// named.
func CheckProject(ctx context.Context, dir string) error {
	out, err := hostGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("--mount-review %s: not a git repository (%w)", dir, err)
	}
	top, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return err
	}
	canon, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if top != canon {
		return fmt.Errorf("--mount-review %s: name the top of the repository (%s), not a directory inside it", dir, top)
	}
	if _, err := hostGit(ctx, dir, "rev-parse", "-q", "--verify", "HEAD^{commit}"); err != nil {
		return fmt.Errorf("--mount-review %s: the repository has no commits yet", dir)
	}
	return nil
}

// Uncommitted lists the host project's modified and untracked files:
// what a fresh review clone won't have.
func Uncommitted(ctx context.Context, dir string) ([]string, error) {
	out, err := hostGit(ctx, dir, "status", "-z", "--porcelain=v1", "--no-renames", "--untracked-files=normal")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range bytes.Split(out, []byte{0}) {
		if len(e) > 3 {
			paths = append(paths, string(e[3:]))
		}
	}
	return paths, nil
}

// HostRef returns the host ref a sandbox's task is fetched into.
func HostRef(sandbox, task string) string {
	return HostRefPrefix + sandbox + "/" + task
}

// ResolveHostRef returns the commit a host ref points at, or "" if it
// doesn't exist.
func ResolveHostRef(ctx context.Context, dir, ref string) string {
	out, err := hostGit(ctx, dir, "rev-parse", "-q", "--verify", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Import brings the commits in bundlePath (a bundle of
// refs/heads/agent/<task>, from Bundle) into the host repository at dir as
// ref, and returns the commit ref now points at.
//
// It takes two steps because git doesn't check objects it fetches from a
// bundle, even with fetch.fsckObjects set: a bundle with a malicious tree
// (an entry named .git, say) would be accepted as-is. So the bundle is
// first unpacked into a throwaway bare repository that borrows the host
// repository's objects through objects/info/alternates (read-only; that's
// how the bundle's base commit resolves), and the host then fetches from
// that over file://, which goes through index-pack with fsck. Only objects
// the host doesn't already have are transferred, so every object that
// arrives is checked.
func Import(ctx context.Context, dir, bundlePath, task, ref string) (string, error) {
	out, err := hostGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	objects := filepath.Join(strings.TrimSpace(string(out)), "objects")

	tmp, err := os.MkdirTemp("", "agentctl-import-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if _, err := hostGit(ctx, tmp, "init", "-q", "--bare", "."); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, "objects", "info", "alternates"), []byte(objects+"\n"), 0o644); err != nil {
		return "", err
	}
	src := "refs/heads/agent/" + task
	if _, err := hostGit(ctx, tmp, "bundle", "verify", "-q", bundlePath); err != nil {
		return "", fmt.Errorf("the sandbox sent something that isn't a usable bundle of %s: %w", src, err)
	}
	if _, err := hostGit(ctx, tmp, "fetch", "-q", "--no-write-fetch-head", "--no-tags", bundlePath, src+":refs/heads/import"); err != nil {
		return "", fmt.Errorf("unpacking the sandbox's bundle: %w", err)
	}
	if _, err := hostGit(ctx, dir,
		"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true",
		"fetch", "-q", "--no-write-fetch-head", "--no-tags", "--no-recurse-submodules",
		"file://"+filepath.ToSlash(tmp), "+refs/heads/import:"+ref); err != nil {
		return "", fmt.Errorf("checking and importing the sandbox's commits (rejected, nothing was imported): %w", err)
	}
	if sha := ResolveHostRef(ctx, dir, ref); sha != "" {
		return sha, nil
	}
	return "", fmt.Errorf("importing the sandbox's commits: %s wasn't created", ref)
}

// Range describes an imported task branch, worked out by host git from
// objects that passed fsck.
type Range struct {
	// Base is where the branch leaves the host's HEAD (their merge base).
	Base    string   `json:"base"`
	Tip     string   `json:"tip"`
	Commits []Commit `json:"commits"`
	Files   []File   `json:"files"`
}

// Protected returns the changed files that match a protected-path pattern.
func (r Range) Protected() []File {
	var out []File
	for _, f := range r.Files {
		if f.Protected != "" {
			out = append(out, f)
		}
	}
	return out
}

// Describe works out what merging ref into the host's HEAD would bring:
// its commits and changed files, each file checked against patterns.
func Describe(ctx context.Context, dir, ref string, patterns []string) (Range, error) {
	var r Range
	tip := ResolveHostRef(ctx, dir, ref)
	if tip == "" {
		return r, fmt.Errorf("%s doesn't exist in %s: fetch the task first (agentctl changes fetch)", ref, dir)
	}
	r.Tip = tip
	out, err := hostGit(ctx, dir, "merge-base", "HEAD", tip)
	if err != nil {
		return r, fmt.Errorf("%s shares no history with HEAD: %w", ref, err)
	}
	r.Base = strings.TrimSpace(string(out))

	out, err = hostGit(ctx, dir, "log", "-z", "--format=%H%x00%s", r.Base+".."+tip)
	if err != nil {
		return r, err
	}
	toks := splitNUL(out)
	for i := 0; i+1 < len(toks); i += 2 {
		r.Commits = append(r.Commits, Commit{SHA: toks[i], Subject: toks[i+1]})
	}

	out, err = hostGit(ctx, dir, "diff", "-z", "--name-status", "--no-renames", "--no-ext-diff", "--no-textconv", r.Base, tip)
	if err != nil {
		return r, err
	}
	toks = splitNUL(out)
	for i := 0; i+1 < len(toks); i += 2 {
		r.Files = append(r.Files, File{Status: toks[i], Path: toks[i+1], Protected: profile.MatchProtected(toks[i+1], patterns)})
	}
	return r, nil
}

func splitNUL(b []byte) []string {
	var out []string
	for _, t := range bytes.Split(b, []byte{0}) {
		if len(t) > 0 {
			out = append(out, string(t))
		}
	}
	return out
}

// CurrentBranch returns the host repository's checked-out branch, or ""
// when HEAD is detached.
func CurrentBranch(ctx context.Context, dir string) string {
	out, err := hostGit(ctx, dir, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// HostAhead counts the commits on the host's HEAD that commit doesn't
// have: for a task's start or fetched tip, the commits made on your branch
// since, which keep it from fast-forwarding to the task. ok is false when
// commit isn't a commit in the host repository (commit comes from the
// sandbox, so it is checked rather than trusted).
func HostAhead(ctx context.Context, dir, commit string) (n int, ok bool) {
	if !isHexID(commit) {
		return 0, false
	}
	if ResolveHostRef(ctx, dir, commit) == "" {
		return 0, false
	}
	out, err := hostGit(ctx, dir, "rev-list", "--count", commit+"..HEAD")
	if err != nil {
		return 0, false
	}
	n, err = strconv.Atoi(strings.TrimSpace(string(out)))
	return n, err == nil
}

// InHead reports whether commit, a commit in the host repository, is
// already part of HEAD: a task whose tip is has been merged.
func InHead(ctx context.Context, dir, commit string) bool {
	if !isHexID(commit) {
		return false
	}
	_, err := hostGit(ctx, dir, "merge-base", "--is-ancestor", commit, "HEAD")
	return err == nil
}

func isHexID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Merge merges ref into the host's current branch: fast-forward only
// unless mergeCommit is set, in which case it always makes a merge commit.
// git's output goes to w.
func Merge(ctx context.Context, dir, ref string, mergeCommit bool, w io.Writer) error {
	args := []string{"merge", "--ff-only", ref}
	if mergeCommit {
		args = []string{"merge", "--no-ff", "--no-edit", ref}
	}
	_, err := hostGitIO(ctx, dir, w, args...)
	return err
}

// Apply brings uncommitted files out of a task's worktree into the host
// project at root, one by one. Each must stay inside root: no ".." in the
// path, no symlink anywhere on the way (an existing one could point out of
// the project), and the file itself is only ever written as a regular file
// with mode 0644 or 0755. Nothing is ever written into a .git directory,
// protected or not. A file deleted in the worktree is removed from the
// host, if it is a regular file there.
func Apply(ctx context.Context, ex ExecFunc, l Layout, task, root string, rels []string, patterns []string, allowProtected bool) ([]string, error) {
	if err := ValidateTask(task); err != nil {
		return nil, err
	}
	canonRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	var cleaned []string
	for _, r := range rels {
		c, err := checkApplyPath(r)
		if err != nil {
			return nil, err
		}
		if pat := profile.MatchProtected(c, patterns); pat != "" && !allowProtected {
			return nil, fmt.Errorf("%s is a protected path (%s): review it with `agentctl changes show --worktree` and apply it on its own with --allow-protected", c, pat)
		}
		cleaned = append(cleaned, c)
	}
	var done []string
	for _, c := range cleaned {
		f, err := readWorktreeFile(ctx, ex, l, task, c)
		if err != nil {
			return done, fmt.Errorf("%s: %w", c, err)
		}
		if err := writeProjectFile(canonRoot, c, f); err != nil {
			return done, fmt.Errorf("%s: %w", c, err)
		}
		done = append(done, c)
	}
	return done, nil
}

// checkApplyPath rejects a path Apply must never write, before anything
// is read from the sandbox.
func checkApplyPath(p string) (string, error) {
	c, err := cleanRel(p)
	if err != nil {
		return "", err
	}
	for _, seg := range strings.Split(c, "/") {
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("%s is inside .git, which is never written from a sandbox", c)
		}
		for _, r := range seg {
			// Control and format characters (zero-width joiners and
			// the like): macOS and Windows filesystems ignore some of
			// them, so ".git" with one in it can be .git on disk.
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return "", fmt.Errorf("%q has a control or invisible character in it", p)
			}
		}
	}
	return c, nil
}

func writeProjectFile(root, rel string, f worktreeFile) error {
	segs := strings.Split(rel, "/")
	dir := root
	for _, seg := range segs[:len(segs)-1] {
		next := filepath.Join(dir, seg)
		info, err := os.Lstat(next)
		switch {
		case os.IsNotExist(err):
			if f.deleted {
				return nil
			}
			if err := os.Mkdir(next, 0o755); err != nil {
				return err
			}
		case err != nil:
			return err
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink on the host, so it isn't written through", next)
		case !info.IsDir():
			return fmt.Errorf("%s isn't a directory on the host", next)
		}
		dir = next
	}
	target := filepath.Join(dir, segs[len(segs)-1])
	info, err := os.Lstat(target)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if exists && !info.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a regular file on the host, so it isn't replaced", target)
	}
	if f.deleted {
		if exists {
			return os.Remove(target)
		}
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".agentctl-apply-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(f.content); err != nil {
		tmp.Close()
		return err
	}
	mode := os.FileMode(0o644)
	if f.executable {
		mode = 0o755
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}
