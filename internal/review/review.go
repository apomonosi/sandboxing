// Package review implements review mode: a sandbox works on its own clone
// of a host project, and the host takes the agent's work back only when
// the user asks, as reviewed git objects or accepted files.
//
// The host project is mounted read-only at MountPoint. In the guest it is
// cloned to the project's own host path (so paths in the agent's output
// match the editor's), with HEAD detached at the commit it was cloned
// from. Each task is a branch agent/<task> checked out in its own worktree
// under <project>.agentctl/<task>, starting from a base commit recorded as
// refs/agentctl/bases/<task>. Nothing is pushed from the guest, and the
// host's .git and working tree are never writable from it.
//
// The guest is untrusted. What it reports (task lists, commit subjects,
// file names) is for display. Everything that gates a write on the host
// (which paths a fetched branch touches, whether a file to apply stays
// inside the project) is worked out on the host, by host git on objects
// it has already checked, or by the host's own filesystem. See
// vscode-extension.plan.md for the design.
package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// MountPoint is the guest path the reviewed project is mounted at,
// read-only. A mount at this guest path is what marks a sandbox as being
// in review mode.
const MountPoint = "/mnt/agentctl/review"

// DefaultTask is the task created when the review repository is set up.
const DefaultTask = "default"

// HostRefPrefix is where fetched task branches land in the host
// repository: refs/agentctl/<sandbox>/<task>. Outside refs/heads, so
// nothing checks them out or pushes them by accident.
const HostRefPrefix = "refs/agentctl/"

// ExecFunc runs a command in the sandbox, as `agentctl exec` would.
type ExecFunc func(ctx context.Context, opts provider.ExecOptions) (int, error)

// Layout is where review mode keeps things in the guest.
type Layout struct {
	// Mount is the read-only mount of the host project.
	Mount string
	// Repo is the guest clone: the project's host path.
	Repo string
	// Tasks holds one worktree per task.
	Tasks string
}

// LayoutFor returns the guest layout for a project at hostPath.
func LayoutFor(hostPath string) (Layout, error) {
	repo := path.Clean(strings.ReplaceAll(hostPath, `\`, "/"))
	if !path.IsAbs(repo) {
		return Layout{}, fmt.Errorf("review: project path %q isn't an absolute path the guest can use", hostPath)
	}
	if err := checkGuestRepoPath(repo); err != nil {
		return Layout{}, err
	}
	return Layout{Mount: MountPoint, Repo: repo, Tasks: repo + ".agentctl"}, nil
}

// Worktree returns a task's worktree path.
func (l Layout) Worktree(task string) string {
	return l.Tasks + "/" + task
}

// guestSystemDirs are guest directories the clone must not be created in
// or over: agentctl creates the clone's directory as root.
var guestSystemDirs = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32", "/mnt", "/proc", "/root", "/run", "/sbin", "/sys", "/usr", "/var"}

func checkGuestRepoPath(repo string) error {
	if repo == "/" || strings.Count(repo, "/") < 2 {
		return fmt.Errorf("review: project path %s is too close to / to clone to in the guest", repo)
	}
	for _, d := range guestSystemDirs {
		if repo == d || strings.HasPrefix(repo, d+"/") {
			return fmt.Errorf("review: project path %s is inside the guest system directory %s; review mode clones the project to its host path in the guest, so move it elsewhere", repo, d)
		}
	}
	return nil
}

var taskName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidateTask checks a task name: it becomes a branch name, a ref name
// and a directory, so it's kept to characters that are safe in all three.
func ValidateTask(task string) error {
	if !taskName.MatchString(task) || strings.Contains(task, "..") || strings.HasSuffix(task, ".lock") || strings.HasSuffix(task, ".") {
		return fmt.Errorf("task name %q: use lowercase letters, digits, '.', '-' and '_', starting with a letter or digit (at most 63 characters)", task)
	}
	return nil
}

// ValidateSandbox checks that a sandbox name can be part of a host ref.
func ValidateSandbox(name string) error {
	if err := ValidateTask(strings.ToLower(name)); err != nil || name != strings.ToLower(name) {
		return fmt.Errorf("review mode needs a sandbox name of lowercase letters, digits, '.', '-' and '_' (it becomes part of a git ref): %q", name)
	}
	return nil
}

var fromRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// validateFrom checks a --from ref name before it goes into a refspec:
// a leading '+' or a ':' would change what the refspec means.
func validateFrom(from string) error {
	if !fromRef.MatchString(from) || strings.Contains(from, "..") || strings.Contains(from, "//") || strings.HasSuffix(from, ".lock") || strings.HasSuffix(from, "/") {
		return fmt.Errorf("--from %q: give a branch or tag name in the host repository", from)
	}
	return nil
}

// maxOutput bounds how much a guest command's output is read into memory.
const maxOutput = 32 << 20

// errOutputTooLarge is returned when a guest command's output exceeds its
// limit.
var errOutputTooLarge = errors.New("review: the sandbox sent more output than expected")

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		return 0, errOutputTooLarge
	}
	return b.buf.Write(p)
}

// guestCmd is one run of a guest script.
type guestCmd struct {
	script string
	args   []string
	root   bool
	stdout io.Writer // nil: captured and returned
}

// run runs a POSIX sh script in the guest, as `sh -c script agentctl ARGS`,
// without a terminal so output arrives byte for byte, and with no stdin.
// Its stderr is kept for the error message on failure.
func run(ctx context.Context, ex ExecFunc, c guestCmd) ([]byte, error) {
	var out *limitedBuffer
	stdout := c.stdout
	if stdout == nil {
		out = &limitedBuffer{limit: maxOutput}
		stdout = out
	}
	stderr := &limitedBuffer{limit: 64 << 10}
	command := append([]string{"sh", "-c", c.script, "agentctl"}, c.args...)
	code, err := ex(ctx, provider.ExecOptions{
		Command: command,
		Stdin:   strings.NewReader(""),
		Stdout:  stdout,
		Stderr:  stderr,
		TTY:     provider.TTYDisable,
		Root:    c.root,
	})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		msg := strings.TrimSpace(sanitize(stderr.buf.String()))
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", code)
		}
		return nil, &GuestError{Code: code, Msg: msg}
	}
	if out == nil {
		return nil, nil
	}
	return out.buf.Bytes(), nil
}

// GuestError is a guest command that ran and failed.
type GuestError struct {
	Code int
	Msg  string
}

func (e *GuestError) Error() string { return "in the sandbox: " + e.Msg }

// sanitize makes guest-written text safe to print on a terminal: control
// characters other than newline and tab are shown escaped, so a commit
// subject or a file name can't carry terminal escape sequences.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			fmt.Fprintf(&b, "\\x%02x", r)
		case r == '�':
			b.WriteString("\\ufffd")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Sanitize is sanitize for callers outside the package.
func Sanitize(s string) string { return sanitize(s) }
