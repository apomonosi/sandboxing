package review

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
)

// The guest scripts below are POSIX sh, run as `sh -c SCRIPT agentctl
// ARGS...`, so every value reaches them as a positional parameter and is
// never spliced into shell source. They run as the sandbox's default
// user unless marked otherwise.
//
// The project mount is often owned by a user the guest doesn't know
// (Incus shows an unmapped host user as nobody), and git refuses to read
// such a repository. -c safe.directory covers the command it's given to
// but not the upload-pack git starts to read a local repository, which
// gets a cleaned environment: --upload-pack passes it there too. It is
// scoped to these commands; nothing is written to the guest's git config.

const checkScript = `
mount=$1 repo=$2
command -v git >/dev/null 2>&1 || { echo "git isn't installed in the sandbox, and review mode needs it: create the sandbox with --package git, or install it with agentctl exec --root" >&2; exit 3; }
[ -d "$mount" ] || { echo "the review mount $mount isn't there" >&2; exit 3; }
if [ -e "$repo/.git" ]; then echo exists; else printf '%s:%s\n' "$(id -u)" "$(id -g)"; fi
`

// mkdirScript runs as root: the clone lives at the project's host path,
// whose parents usually don't exist in the guest. It creates the two
// directories and hands them to the default user, refusing to take over a
// directory that already has something in it.
const mkdirScript = `
repo=$1 tasks=$2 owner=$3
for d in "$repo" "$tasks"; do
	if [ -e "$d" ] && [ -n "$(ls -A -- "$d" 2>/dev/null)" ]; then
		echo "$d already exists in the sandbox and isn't empty" >&2; exit 3
	fi
done
mkdir -p -- "$repo" "$tasks" && chown -- "$owner" "$repo" "$tasks"
`

const cloneScript = `
set -e
mount=$1 repo=$2 tasks=$3 task=$4
git -c safe.directory='*' clone -q --no-hardlinks --upload-pack="git -c safe.directory='*' upload-pack" -- "$mount" "$repo"
cd "$repo"
git update-ref "refs/agentctl/bases/$task" HEAD
git checkout -q --detach
git worktree add -q -b "agent/$task" "$tasks/$task" "refs/agentctl/bases/$task"
git rev-parse "refs/agentctl/bases/$task"
`

const newTaskScript = `
set -e
mount=$1 repo=$2 tasks=$3 task=$4 from=$5
cd "$repo"
if git rev-parse -q --verify "refs/heads/agent/$task" >/dev/null; then
	echo "task $task already exists" >&2; exit 3
fi
git -c safe.directory='*' fetch -q --no-tags --upload-pack="git -c safe.directory='*' upload-pack" -- "$mount" "+$from:refs/agentctl/bases/$task"
git worktree add -q -b "agent/$task" "$tasks/$task" "refs/agentctl/bases/$task"
git rev-parse "refs/agentctl/bases/$task"
`

const deleteTaskScript = `
set -e
repo=$1 tasks=$2 task=$3 force=$4
cd "$repo"
if [ -d "$tasks/$task" ]; then
	if [ "$force" = 1 ]; then git worktree remove --force "$tasks/$task"; else git worktree remove "$tasks/$task"; fi
fi
git worktree prune
git branch -q -D "agent/$task" 2>/dev/null || true
git update-ref -d "refs/agentctl/bases/$task" 2>/dev/null || true
`

// listScript prints, NUL-separated, for each task:
//
//	T name base tip
//	C (sha subject)* -
//	F (status path)* -
//	U (porcelain-entry)* -
//
// after a start marker (anything before it, such as a guest login
// profile's chatter, is skipped). "-" ends a section: it can't be a commit ID, a status letter or a
// porcelain entry, which is at least four characters.
const listScript = `
repo=$1 tasks=$2 only=$3
printf '%s\0' agentctl-tasks-v1
cd "$repo" 2>/dev/null || exit 0
git for-each-ref --format='%(refname:lstrip=3)' refs/agentctl/bases/ | while IFS= read -r t; do
	[ -z "$only" ] || [ "$t" = "$only" ] || continue
	base=$(git rev-parse -q --verify "refs/agentctl/bases/$t^{commit}") || continue
	tip=$(git rev-parse -q --verify "refs/heads/agent/$t^{commit}") || tip=
	printf 'T\0%s\0%s\0%s\0' "$t" "$base" "$tip"
	printf 'C\0'
	[ -z "$tip" ] || git log -z --format='%H%x00%s' "$base..$tip"
	printf '%s\0' - F
	[ -z "$tip" ] || git diff -z --name-status --no-renames "$base" "$tip"
	printf '%s\0' - U
	[ ! -d "$tasks/$t" ] || git -C "$tasks/$t" status -z --porcelain=v1 --no-renames --untracked-files=all
	printf '%s\0' -
done
`

const diffScript = `
repo=$1 tasks=$2 task=$3 mode=$4
shift 4
if [ "$mode" = worktree ]; then
	exec git -C "$tasks/$task" diff --no-color --no-ext-diff --no-textconv HEAD -- "$@"
fi
exec git -C "$repo" diff --no-color --no-ext-diff --no-textconv "refs/agentctl/bases/$task" "refs/heads/agent/$task" -- "$@"
`

const showScript = `
repo=$1 tasks=$2 task=$3 mode=$4 p=$5
if [ "$mode" = worktree ]; then
	exec cat -- "$tasks/$task/$p"
fi
ref="refs/heads/agent/$task"
[ "$mode" = base ] && ref="refs/agentctl/bases/$task"
exec git -C "$repo" cat-file blob "$ref:$p"
`

const bundleScript = `
repo=$1 task=$2
cd "$repo" || exit 4
base=$(git rev-parse -q --verify "refs/agentctl/bases/$task^{commit}") || { echo "no task $task" >&2; exit 4; }
tip=$(git rev-parse -q --verify "refs/heads/agent/$task^{commit}") || { echo "task $task has no branch" >&2; exit 4; }
[ "$base" != "$tip" ] || { echo "task $task has no commits yet" >&2; exit 5; }
exec git bundle create -q - "refs/agentctl/bases/$task..refs/heads/agent/$task"
`

// readScript prints one byte saying what the file is (F regular, X
// executable, D gone) and then its content. The host doesn't believe
// this: it only ever writes a regular file, inside the project, and
// decides the mode itself from the F/X answer, choosing between 0644 and
// 0755.
const readScript = `
wt=$1 p=$2
f="$wt/$p"
if [ -L "$f" ]; then echo "$p is a symlink in the sandbox" >&2; exit 6; fi
if [ ! -e "$f" ]; then printf D; exit 0; fi
if [ ! -f "$f" ]; then echo "$p isn't a regular file in the sandbox" >&2; exit 6; fi
if [ -x "$f" ]; then printf X; else printf F; fi
exec cat -- "$f"
`

const discardScript = `
set -e
wt=$1
shift
cd "$wt"
if [ $# -eq 0 ]; then
	git reset -q --hard HEAD
	git clean -q -fd
	exit 0
fi
for p in "$@"; do
	if git cat-file -e "HEAD:$p" 2>/dev/null; then
		git restore -q --staged --worktree --source=HEAD -- "$p"
	else
		git rm -q --cached -f --ignore-unmatch -- "$p"
		rm -f -- "$p"
	fi
done
`

// Setup makes sure the review repository exists in the guest, cloning
// the mounted project and creating DefaultTask if it doesn't. It reports
// whether it created it, and the base commit if so.
func Setup(ctx context.Context, ex ExecFunc, l Layout) (created bool, base string, err error) {
	out, err := run(ctx, ex, guestCmd{script: checkScript, args: []string{l.Mount, l.Repo}})
	if err != nil {
		return false, "", err
	}
	owner := lastLine(out)
	if owner == "exists" {
		return false, "", nil
	}
	if !regexp.MustCompile(`^[0-9]+:[0-9]+$`).MatchString(owner) {
		return false, "", fmt.Errorf("review: unexpected answer from the sandbox about its user: %q", sanitize(owner))
	}
	if _, err := run(ctx, ex, guestCmd{script: mkdirScript, args: []string{l.Repo, l.Tasks, owner}, root: true}); err != nil {
		return false, "", err
	}
	out, err = run(ctx, ex, guestCmd{script: cloneScript, args: []string{l.Mount, l.Repo, l.Tasks, DefaultTask}})
	if err != nil {
		return false, "", err
	}
	base, err = parseSHA(lastLine(out))
	return true, base, err
}

// NewTask creates a task branching from the host repository's from
// (a ref name; "" means its HEAD), fetched through the read-only mount,
// and returns its base commit.
func NewTask(ctx context.Context, ex ExecFunc, l Layout, task, from string) (string, error) {
	if err := ValidateTask(task); err != nil {
		return "", err
	}
	if from == "" {
		from = "HEAD"
	} else if err := validateFrom(from); err != nil {
		return "", err
	}
	out, err := run(ctx, ex, guestCmd{script: newTaskScript, args: []string{l.Mount, l.Repo, l.Tasks, task, from}})
	if err != nil {
		return "", err
	}
	return parseSHA(lastLine(out))
}

// DeleteTask removes a task's worktree, branch and base ref. Without
// force, git refuses to remove a worktree with uncommitted changes.
func DeleteTask(ctx context.Context, ex ExecFunc, l Layout, task string, force bool) error {
	if err := ValidateTask(task); err != nil {
		return err
	}
	f := "0"
	if force {
		f = "1"
	}
	_, err := run(ctx, ex, guestCmd{script: deleteTaskScript, args: []string{l.Repo, l.Tasks, task, f}})
	return err
}

// Task is one task as the sandbox reports it. Every string in it came
// from the sandbox: use it for display, and sanitize it before printing.
type Task struct {
	Name        string   `json:"name"`
	Worktree    string   `json:"worktree"`
	Base        string   `json:"base"`
	Tip         string   `json:"tip,omitempty"`
	Commits     []Commit `json:"commits"`
	Files       []File   `json:"files"`
	Uncommitted []File   `json:"uncommitted"`
}

// Commit is one commit on a task branch.
type Commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

// File is a changed path. Status is git's: one letter (A, M, D, ...) for
// committed changes, two (porcelain XY, "??" for untracked) for
// uncommitted ones. Protected names the protected-path pattern it
// matches, if any.
type File struct {
	Status    string `json:"status"`
	Path      string `json:"path"`
	Protected string `json:"protected,omitempty"`
}

// List reports the tasks in the guest, or just one if only is set. A
// sandbox whose review repository isn't set up yet has no tasks.
func List(ctx context.Context, ex ExecFunc, l Layout, only string) ([]Task, error) {
	if only != "" {
		if err := ValidateTask(only); err != nil {
			return nil, err
		}
	}
	out, err := run(ctx, ex, guestCmd{script: listScript, args: []string{l.Repo, l.Tasks, only}})
	if err != nil {
		return nil, err
	}
	tasks, err := parseList(out)
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		tasks[i].Worktree = l.Worktree(tasks[i].Name)
	}
	return tasks, nil
}

// lastLine returns the last non-empty line of a one-line answer. Lima
// runs guest commands through a login shell, so anything a guest profile
// prints comes first; the answer is always the last line.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

var shaRE = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func parseSHA(s string) (string, error) {
	if !shaRE.MatchString(s) {
		return "", fmt.Errorf("review: the sandbox answered with something that isn't a commit ID: %q", sanitize(truncate(s, 80)))
	}
	return s, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// maxPath bounds a path's length in a listing; nothing legitimate in a
// repository comes close.
const maxPath = 4096

// parseList parses listScript's output. It is strict: the sandbox wrote
// it, so anything that doesn't fit the format is an error, not a guess.
func parseList(out []byte) ([]Task, error) {
	const marker = "agentctl-tasks-v1\x00"
	at := bytes.Index(out, []byte(marker))
	if at < 0 {
		return nil, fmt.Errorf("review: the sandbox's task listing is missing its header")
	}
	out = out[at+len(marker):]
	toks := bytes.Split(out, []byte{0})
	if len(toks) > 0 && len(toks[len(toks)-1]) == 0 {
		toks = toks[:len(toks)-1]
	}
	i := 0
	next := func() (string, error) {
		if i >= len(toks) {
			return "", fmt.Errorf("review: the sandbox's task listing ended early")
		}
		t := string(toks[i])
		i++
		return t, nil
	}
	expect := func(want string) error {
		t, err := next()
		if err != nil {
			return err
		}
		if t != want {
			return fmt.Errorf("review: unexpected %q in the sandbox's task listing", sanitize(truncate(t, 40)))
		}
		return nil
	}
	var tasks []Task
	for i < len(toks) {
		if err := expect("T"); err != nil {
			return nil, err
		}
		var t Task
		var err error
		if t.Name, err = next(); err != nil {
			return nil, err
		}
		if err := ValidateTask(t.Name); err != nil {
			return nil, fmt.Errorf("review: the sandbox listed a task with an invalid name: %w", err)
		}
		base, err := next()
		if err != nil {
			return nil, err
		}
		if t.Base, err = parseSHA(base); err != nil {
			return nil, err
		}
		tip, err := next()
		if err != nil {
			return nil, err
		}
		if tip != "" {
			if t.Tip, err = parseSHA(tip); err != nil {
				return nil, err
			}
		}

		if err := expect("C"); err != nil {
			return nil, err
		}
		t.Commits = []Commit{}
		for {
			sha, err := next()
			if err != nil {
				return nil, err
			}
			if sha == "-" {
				break
			}
			if sha == "" {
				// Some git versions end the last `log -z` record
				// with a NUL, some don't; an empty token here is
				// that terminator.
				continue
			}
			if sha, err = parseSHA(sha); err != nil {
				return nil, err
			}
			subject, err := next()
			if err != nil {
				return nil, err
			}
			t.Commits = append(t.Commits, Commit{SHA: sha, Subject: truncate(subject, 500)})
		}

		if err := expect("F"); err != nil {
			return nil, err
		}
		t.Files = []File{}
		for {
			status, err := next()
			if err != nil {
				return nil, err
			}
			if status == "-" {
				break
			}
			p, err := next()
			if err != nil {
				return nil, err
			}
			if len(status) != 1 || status[0] < 'A' || status[0] > 'Z' || p == "" || len(p) > maxPath {
				return nil, fmt.Errorf("review: malformed changed-file entry in the sandbox's task listing")
			}
			t.Files = append(t.Files, File{Status: status, Path: p})
		}

		if err := expect("U"); err != nil {
			return nil, err
		}
		t.Uncommitted = []File{}
		for {
			e, err := next()
			if err != nil {
				return nil, err
			}
			if e == "-" {
				break
			}
			if len(e) < 4 || e[2] != ' ' || len(e) > maxPath+3 {
				return nil, fmt.Errorf("review: malformed status entry in the sandbox's task listing")
			}
			t.Uncommitted = append(t.Uncommitted, File{Status: e[:2], Path: e[3:]})
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// cleanRel checks a path given on the command line names something inside
// the project: relative, and not climbing out with "..".
func cleanRel(p string) (string, error) {
	c := path.Clean(strings.ReplaceAll(p, `\`, "/"))
	if c == "." || path.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("%q isn't a path inside the project", p)
	}
	return c, nil
}

// Diff writes a task's diff to w: committed changes (base..tip) or, with
// worktree, uncommitted ones. The output is the sandbox's: a caller
// printing it on a terminal must filter it.
func Diff(ctx context.Context, ex ExecFunc, l Layout, task string, worktree bool, paths []string, w io.Writer) error {
	if err := ValidateTask(task); err != nil {
		return err
	}
	mode := "committed"
	if worktree {
		mode = "worktree"
	}
	args := []string{l.Repo, l.Tasks, task, mode}
	for _, p := range paths {
		c, err := cleanRel(p)
		if err != nil {
			return err
		}
		args = append(args, c)
	}
	_, err := run(ctx, ex, guestCmd{script: diffScript, args: args, stdout: w})
	return err
}

// ShowFrom says which version of a file Show prints.
type ShowFrom int

const (
	// ShowTip: as of the task's last commit.
	ShowTip ShowFrom = iota
	// ShowBase: as of the commit the task started from.
	ShowBase
	// ShowWorktree: as it is in the task's worktree, uncommitted changes
	// included.
	ShowWorktree
)

// Show writes one file's content, as from says, to w.
func Show(ctx context.Context, ex ExecFunc, l Layout, task, p string, from ShowFrom, w io.Writer) error {
	if err := ValidateTask(task); err != nil {
		return err
	}
	c, err := cleanRel(p)
	if err != nil {
		return err
	}
	mode := map[ShowFrom]string{ShowTip: "committed", ShowBase: "base", ShowWorktree: "worktree"}[from]
	if mode == "" {
		return fmt.Errorf("review: unknown ShowFrom %d", from)
	}
	_, err = run(ctx, ex, guestCmd{script: showScript, args: []string{l.Repo, l.Tasks, task, mode, c}, stdout: w})
	return err
}

// Bundle writes a git bundle of the task's commits (base..tip) to w.
func Bundle(ctx context.Context, ex ExecFunc, l Layout, task string, w io.Writer) error {
	if err := ValidateTask(task); err != nil {
		return err
	}
	_, err := run(ctx, ex, guestCmd{script: bundleScript, args: []string{l.Repo, task}, stdout: w})
	return err
}

// Discard throws away uncommitted changes in a task's worktree: all of
// them, or just paths. It only touches the sandbox.
func Discard(ctx context.Context, ex ExecFunc, l Layout, task string, paths []string) error {
	if err := ValidateTask(task); err != nil {
		return err
	}
	args := []string{l.Worktree(task)}
	for _, p := range paths {
		c, err := cleanRel(p)
		if err != nil {
			return err
		}
		args = append(args, c)
	}
	_, err := run(ctx, ex, guestCmd{script: discardScript, args: args})
	return err
}

// maxApply bounds the size of one file brought out with Apply.
const maxApply = 64 << 20

// worktreeFile is a file read out of a task's worktree.
type worktreeFile struct {
	deleted    bool
	executable bool
	content    []byte
}

func readWorktreeFile(ctx context.Context, ex ExecFunc, l Layout, task, rel string) (worktreeFile, error) {
	buf := &limitedBuffer{limit: maxApply + 1}
	if _, err := run(ctx, ex, guestCmd{script: readScript, args: []string{l.Worktree(task), rel}, stdout: buf}); err != nil {
		if err == errOutputTooLarge {
			return worktreeFile{}, fmt.Errorf("%s is larger than %d MiB", rel, maxApply>>20)
		}
		return worktreeFile{}, err
	}
	b := buf.buf.Bytes()
	if len(b) == 0 {
		return worktreeFile{}, fmt.Errorf("review: no answer from the sandbox for %s", rel)
	}
	switch b[0] {
	case 'D':
		return worktreeFile{deleted: true}, nil
	case 'F':
		return worktreeFile{content: b[1:]}, nil
	case 'X':
		return worktreeFile{executable: true, content: b[1:]}, nil
	}
	return worktreeFile{}, fmt.Errorf("review: unexpected answer from the sandbox for %s", rel)
}
