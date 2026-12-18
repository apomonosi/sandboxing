package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/review"
	"github.com/apomonosi/sandboxing/internal/spec"
)

// reviewLayout maps a project's host path to the guest layout. A
// variable so tests can run the guest side on this machine, somewhere
// other than the host project itself.
var reviewLayout = review.LayoutFor

// reviewMount returns the review mount in mounts, if there is one.
func reviewMount(mounts []provider.Mount) (provider.Mount, bool) {
	for _, m := range mounts {
		if m.GuestPath == review.MountPoint {
			return m, true
		}
	}
	return provider.Mount{}, false
}

// checkReviewMount validates a mount set's review mount, if it has one,
// before anything is created or started: the project must be the top of
// a git repository with a commit, the sandbox name must fit in a git ref,
// the mount must be read-only (a --mount at the review path can't make it
// writable), and the project's path must be one the guest can clone to.
func checkReviewMount(ctx context.Context, name string, mounts []provider.Mount) error {
	m, ok := reviewMount(mounts)
	if !ok {
		return nil
	}
	if m.Writable {
		return fmt.Errorf("the review mount (%s) must be read-only: review mode exists so that nothing from the sandbox reaches the project without you fetching it", review.MountPoint)
	}
	if err := review.ValidateSandbox(name); err != nil {
		return err
	}
	if _, err := reviewLayout(m.HostPath); err != nil {
		return err
	}
	return review.CheckProject(ctx, m.HostPath)
}

// reviewOut is where review setup reports what it did: stdout, or
// stderr under --output json so stdout stays one JSON document.
func reviewOut(cmd *cobra.Command) io.Writer {
	if jsonOutput(cmd) {
		return cmd.ErrOrStderr()
	}
	return cmd.OutOrStdout()
}

// guestExec returns a review.ExecFunc that runs commands in the sandbox.
func guestExec(p provider.Provider, name string) review.ExecFunc {
	return func(ctx context.Context, opts provider.ExecOptions) (int, error) {
		return p.Exec(ctx, name, opts)
	}
}

// ensureReview sets up the review repository in a running sandbox with a
// review mount: on its first start, it clones the project. It says what
// it did, and which uncommitted host files the clone doesn't have.
func ensureReview(ctx context.Context, w io.Writer, p provider.Provider, name string, mounts []provider.Mount) error {
	m, ok := reviewMount(mounts)
	if !ok {
		return nil
	}
	l, err := reviewLayout(m.HostPath)
	if err != nil {
		return err
	}
	created, base, err := review.Setup(ctx, guestExec(p, name), l)
	if err != nil {
		return fmt.Errorf("setting up review mode: %w", err)
	}
	if !created {
		return nil
	}
	fmt.Fprintf(w, "agentctl: review: cloned %s at %s into the sandbox; task %q is checked out at %s\n",
		m.HostPath, short(base), review.DefaultTask, l.Worktree(review.DefaultTask))
	warnUncommitted(ctx, w, m.HostPath)
	return nil
}

func warnUncommitted(ctx context.Context, w io.Writer, project string) {
	files, err := review.Uncommitted(ctx, project)
	if err != nil || len(files) == 0 {
		return
	}
	shown := files
	if len(shown) > 8 {
		shown = shown[:8]
	}
	fmt.Fprintf(w, "agentctl: review: %d uncommitted file(s) in %s were left out (the sandbox only gets commits): %s",
		len(files), project, strings.Join(shown, ", "))
	if len(files) > len(shown) {
		fmt.Fprintf(w, ", and %d more", len(files)-len(shown))
	}
	fmt.Fprintln(w)
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// reviewTarget is what a task/changes command works on.
type reviewTarget struct {
	p       provider.Provider
	name    string
	project string // host path
	layout  review.Layout
	exec    review.ExecFunc
}

func resolveReview(cmd *cobra.Command, name string) (*reviewTarget, error) {
	p, providerName, err := resolveProvider(cmd)
	if err != nil {
		return nil, err
	}
	if err := gateOrBlock(cmd.OutOrStdout(), providerName, p.Capabilities().Get(provider.FeatureExec), forcePartial(cmd)); err != nil {
		return nil, err
	}
	if err := review.ValidateSandbox(name); err != nil {
		return nil, err
	}
	inst, err := p.Status(cmd.Context(), name)
	if err != nil {
		return nil, err
	}
	m, ok := reviewMount(inst.Mounts)
	if !ok {
		return nil, fmt.Errorf("sandbox %q isn't in review mode: start it with --mount-review <project>", name)
	}
	if inst.Status != provider.StatusRunning {
		return nil, fmt.Errorf("sandbox %q isn't running: start it first (agentctl start %s)", name, name)
	}
	l, err := reviewLayout(m.HostPath)
	if err != nil {
		return nil, err
	}
	return &reviewTarget{p: p, name: name, project: m.HostPath, layout: l, exec: guestExec(p, name)}, nil
}

// protectedPatterns resolves the protected-path patterns for a sandbox:
// those of the profiles named with --profile (or the default profile),
// plus those of the profiles the sandbox was created with, as its record
// keeps them. A pattern is only ever added, so running a command with
// another --profile can't drop one the sandbox's own profiles set.
func protectedPatterns(cmd *cobra.Command, sandbox string) ([]string, error) {
	profiles, _ := cmd.Flags().GetStringSlice("profile")
	profiles = profilesOrDefault(cmd, profiles)
	policy, err := spec.ResolvePolicy(profiles, profileDirFlag(cmd), profile.Policy{})
	if err != nil {
		return nil, err
	}
	rec, err := loadRecord(sandbox)
	if err != nil {
		return nil, err
	}
	mp := policy.MountPolicy
	mp.ProtectedPaths = append(append([]string(nil), mp.ProtectedPaths...), rec.ProtectedPaths...)
	return profile.ProtectedPathPatterns(mp), nil
}

func addProtectedProfileFlag(cmd *cobra.Command) {
	cmd.Flags().StringSlice("profile", nil, "more profile(s) whose mountPolicy.protectedPaths apply (default: the default profile); the sandbox's own profiles' always do")
}

// terminalSafe wraps w so that, when it is a terminal, the sandbox's
// bytes can't carry escape sequences to it. Redirected output passes
// through untouched, byte for byte.
func terminalSafe(w io.Writer) io.Writer {
	f, ok := w.(*os.File)
	if !ok {
		return w
	}
	if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return w
	}
	return sanitizingWriter{w}
}

type sanitizingWriter struct{ w io.Writer }

func (s sanitizingWriter) Write(p []byte) (int, error) {
	var b strings.Builder
	for _, c := range p {
		switch {
		case c == '\n' || c == '\t':
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", c)
		default:
			b.WriteByte(c)
		}
	}
	if _, err := io.WriteString(s.w, b.String()); err != nil {
		return 0, err
	}
	return len(p), nil
}

func newTaskCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "Manage a review sandbox's tasks: one agent branch and worktree each",
	}
	newCmd := &cobra.Command{
		Use:   "new <name> <task>",
		Short: "Start a task on a new agent/<task> branch, from the host's HEAD (or --from)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			from, _ := cmd.Flags().GetString("from")
			base, err := review.NewTask(cmd.Context(), t.exec, t.layout, args[1], from)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agentctl: task %q starts at %s, checked out at %s\n", args[1], short(base), t.layout.Worktree(args[1]))
			if from == "" {
				warnUncommitted(cmd.Context(), cmd.OutOrStdout(), t.project)
			}
			return nil
		},
	}
	newCmd.Flags().String("from", "", "branch or tag in the host repository to start from (default: its HEAD)")

	listCmd := &cobra.Command{
		Use:   "list <name>",
		Short: "List a review sandbox's tasks",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			tasks, err := review.List(cmd.Context(), t.exec, t.layout, "")
			if err != nil {
				return err
			}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), tasks)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "TASK\tCOMMITS\tUNCOMMITTED\tWORKTREE")
			for _, tk := range tasks {
				fmt.Fprintf(tw, "%s\t%d\t%d\t%s\n", tk.Name, len(tk.Commits), len(tk.Uncommitted), review.Sanitize(tk.Worktree))
			}
			return tw.Flush()
		},
	}

	deleteCmd := &cobra.Command{
		Use:   "delete <name> <task>",
		Short: "Delete a task's branch and worktree in the sandbox",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			force, _ := cmd.Flags().GetBool("force")
			if !force {
				tasks, err := review.List(cmd.Context(), t.exec, t.layout, args[1])
				if err != nil {
					return err
				}
				if len(tasks) == 1 && tasks[0].Tip != "" && tasks[0].Tip != tasks[0].Base &&
					review.ResolveHostRef(cmd.Context(), t.project, review.HostRef(t.name, args[1])) != tasks[0].Tip {
					return fmt.Errorf("task %q has commits that haven't been fetched (agentctl changes fetch %s %s); pass --force to delete them anyway", args[1], t.name, args[1])
				}
			}
			if err := review.DeleteTask(cmd.Context(), t.exec, t.layout, args[1], force); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agentctl: deleted task %q in the sandbox\n", args[1])
			return nil
		},
	}
	deleteCmd.Flags().Bool("force", false, "delete even with uncommitted changes or unfetched commits")

	cmd.AddCommand(newCmd, listCmd, deleteCmd)
	return cmd
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// branchLabel names the project's current branch for a message.
func branchLabel(branch string) string {
	if branch == "" {
		return "your detached HEAD"
	}
	return "your branch " + branch
}

// divergedError explains why a fast-forward can't happen: the project's
// branch got commits after the task started from it.
func divergedError(sandbox, task, branch string, ahead, commits int, base string) error {
	return fmt.Errorf(`can't fast-forward: %s has moved on since task %q started.

  The task started from %s and added %d commit(s) on branch agent/%s in the sandbox.
  Since then %s got %d commit(s) the task doesn't have, so the two have diverged.

Choose one:
  - keep both lines of work with a merge commit:
      agentctl changes merge %s %s --merge-commit
  - or have the agent start again from where your branch is now:
      agentctl task new %s <new-task>`,
		branchLabel(branch), task, short(base), commits, task, branchLabel(branch), ahead,
		sandbox, task, sandbox)
}

// changesListing is `changes list --output json`. Versioned: the VS Code
// extension reads it.
type changesListing struct {
	SchemaVersion int    `json:"schemaVersion"`
	Sandbox       string `json:"sandbox"`
	Project       string `json:"project"`
	Repo          string `json:"repo"`
	// HostBranch is the branch checked out in the project, which merge
	// moves ("" when HEAD is detached).
	HostBranch string       `json:"hostBranch,omitempty"`
	Tasks      []taskStatus `json:"tasks"`
}

type taskStatus struct {
	review.Task
	// HostRef is where `changes fetch` puts the task, and Fetched the
	// commit it points at now ("" if never fetched).
	HostRef string `json:"hostRef"`
	Fetched string `json:"fetched,omitempty"`
	// HostAhead counts the commits on the project's current branch that
	// the task (its fetched tip, or else the commit it started from)
	// doesn't have. Above 0, the branch has moved on since the task began,
	// so it can't fast-forward and merging needs a merge commit. Absent
	// when it can't be told.
	HostAhead *int `json:"hostAhead,omitempty"`
	// Merged is true when the task has commits and all of them, as the
	// sandbox has them now, are in the project's current branch.
	Merged bool `json:"merged,omitempty"`
}

// hostAhead is review.HostAhead for a listed task: against what was
// fetched, else the task's start.
func hostAhead(ctx context.Context, project string, tk taskStatus) *int {
	from := tk.Fetched
	if from == "" {
		from = tk.Base
	}
	n, ok := review.HostAhead(ctx, project, from)
	if !ok {
		return nil
	}
	return &n
}

func changesListRunE(cmd *cobra.Command, args []string) error {
	t, err := resolveReview(cmd, args[0])
	if err != nil {
		return err
	}
	only := ""
	if len(args) > 1 {
		only = args[1]
	}
	patterns, err := protectedPatterns(cmd, t.name)
	if err != nil {
		return err
	}
	tasks, err := review.List(cmd.Context(), t.exec, t.layout, only)
	if err != nil {
		return err
	}
	listing := changesListing{SchemaVersion: 1, Sandbox: t.name, Project: t.project, Repo: t.layout.Repo,
		HostBranch: review.CurrentBranch(cmd.Context(), t.project), Tasks: []taskStatus{}}
	for _, tk := range tasks {
		for i := range tk.Files {
			tk.Files[i].Protected = profile.MatchProtected(tk.Files[i].Path, patterns)
		}
		for i := range tk.Uncommitted {
			tk.Uncommitted[i].Protected = profile.MatchProtected(tk.Uncommitted[i].Path, patterns)
		}
		ref := review.HostRef(t.name, tk.Name)
		ts := taskStatus{Task: tk, HostRef: ref, Fetched: review.ResolveHostRef(cmd.Context(), t.project, ref)}
		ts.HostAhead = hostAhead(cmd.Context(), t.project, ts)
		ts.Merged = tk.Tip != "" && tk.Tip != tk.Base && ts.Fetched == tk.Tip && review.InHead(cmd.Context(), t.project, tk.Tip)
		listing.Tasks = append(listing.Tasks, ts)
	}
	if jsonOutput(cmd) {
		return writeJSON(cmd.OutOrStdout(), listing)
	}
	w := cmd.OutOrStdout()
	if len(listing.Tasks) == 0 {
		fmt.Fprintln(w, "no tasks (the review repository is set up when the sandbox starts)")
	} else {
		fmt.Fprintf(w, "Each task is branch agent/<task> in the sandbox's own clone; `changes fetch` copies it to %s, and `changes merge` merges that into %s.\n",
			review.HostRef(t.name, "<task>"), branchLabel(listing.HostBranch))
	}
	for _, tk := range listing.Tasks {
		state := "not fetched"
		switch {
		case tk.Tip == "" || tk.Tip == tk.Base:
			state = "no commits"
		case tk.Merged:
			state = "merged into " + strings.TrimPrefix(branchLabel(listing.HostBranch), "your ")
		case tk.Fetched == tk.Tip:
			state = "fetched"
		case tk.Fetched != "":
			state = "fetched, sandbox has newer commits"
		}
		fmt.Fprintf(w, "task %s: %d commit(s) on %s, %s\n", tk.Name, len(tk.Commits), short(tk.Base), state)
		if tk.HostAhead != nil && *tk.HostAhead > 0 && len(tk.Commits) > 0 {
			fmt.Fprintf(w, "  %s has %d commit(s) the task doesn't have, so merging it needs a merge commit (--merge-commit)\n", branchLabel(listing.HostBranch), *tk.HostAhead)
		}
		for _, c := range tk.Commits {
			fmt.Fprintf(w, "  %s %s\n", short(c.SHA), review.Sanitize(c.Subject))
		}
		printFiles(w, "changed", tk.Files)
		printFiles(w, "uncommitted", tk.Uncommitted)
	}
	return nil
}

func printFiles(w io.Writer, label string, files []review.File) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintf(w, "  %s:\n", label)
	for _, f := range files {
		mark := ""
		if f.Protected != "" {
			mark = "   PROTECTED (" + f.Protected + ")"
		}
		fmt.Fprintf(w, "    %-2s %s%s\n", f.Status, review.Sanitize(f.Path), mark)
	}
}

func newChangesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "changes",
		Short: "See and bring out a review sandbox's work",
		Long: `See and bring out what the agent did in a review sandbox (see --mount-review).

The sandbox works on its own clone of the project. Nothing it does reaches
the project until you fetch its commits, which lands them in
refs/agentctl/<sandbox>/<task> after checking every object, and then merge
them, or apply single uncommitted files.`,
	}

	list := &cobra.Command{
		Use:   "list <name> [<task>]",
		Short: "List each task's commits, changed files and uncommitted files",
		Args:  cobra.RangeArgs(1, 2),
		RunE:  changesListRunE,
	}
	addProtectedProfileFlag(list)

	diff := &cobra.Command{
		Use:   "diff <name> <task> [<path>...]",
		Short: "Show a task's diff from its base (or, with --uncommitted, its uncommitted changes)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			unc, _ := cmd.Flags().GetBool("uncommitted")
			return review.Diff(cmd.Context(), t.exec, t.layout, args[1], unc, args[2:], terminalSafe(cmd.OutOrStdout()))
		},
	}
	diff.Flags().Bool("uncommitted", false, "show uncommitted changes in the task's worktree instead")

	show := &cobra.Command{
		Use:   "show <name> <task> <path>",
		Short: "Print one file as of the task's last commit (or its start, with --base, or its worktree, with --uncommitted)",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			unc, _ := cmd.Flags().GetBool("uncommitted")
			base, _ := cmd.Flags().GetBool("base")
			if unc && base {
				return fmt.Errorf("--uncommitted and --base can't be used together")
			}
			from := review.ShowTip
			switch {
			case unc:
				from = review.ShowWorktree
			case base:
				from = review.ShowBase
			}
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			return review.Show(cmd.Context(), t.exec, t.layout, args[1], args[2], from, terminalSafe(cmd.OutOrStdout()))
		},
	}
	show.Flags().Bool("uncommitted", false, "print the file as it is in the worktree")
	show.Flags().Bool("base", false, "print the file as of the commit the task started from")

	fetch := &cobra.Command{
		Use:   "fetch <name> <task>",
		Short: "Bring a task's commits into the project as refs/agentctl/<name>/<task>, checking every object",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			task := args[1]
			if err := review.ValidateTask(task); err != nil {
				return err
			}
			patterns, err := protectedPatterns(cmd, t.name)
			if err != nil {
				return err
			}
			f, err := os.CreateTemp("", "agentctl-*.bundle")
			if err != nil {
				return err
			}
			defer os.Remove(f.Name())
			err = review.Bundle(cmd.Context(), t.exec, t.layout, task, f)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			ref := review.HostRef(t.name, task)
			if _, err := review.Import(cmd.Context(), t.project, f.Name(), task, ref); err != nil {
				return err
			}
			r, err := review.Describe(cmd.Context(), t.project, ref, patterns)
			if err != nil {
				return err
			}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), struct {
					Ref string `json:"ref"`
					review.Range
				}{ref, r})
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "agentctl: fetched %d commit(s) into %s (in %s); your branch and files are unchanged\n", len(r.Commits), ref, t.project)
			for _, c := range r.Commits {
				fmt.Fprintf(w, "  %s %s\n", short(c.SHA), review.Sanitize(c.Subject))
			}
			renderProtected(w, r)
			fmt.Fprintf(w, "Review it with `git log -p HEAD..%s`, then `agentctl changes merge %s %s`.\n", ref, t.name, task)
			return nil
		},
	}
	addProtectedProfileFlag(fetch)

	merge := &cobra.Command{
		Use:   "merge <name> <task>",
		Short: "Merge a fetched task into the project's current branch (fast-forward only by default)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			task := args[1]
			if err := review.ValidateTask(task); err != nil {
				return err
			}
			patterns, err := protectedPatterns(cmd, t.name)
			if err != nil {
				return err
			}
			ref := review.HostRef(t.name, task)
			r, err := review.Describe(cmd.Context(), t.project, ref, patterns)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			allow, _ := cmd.Flags().GetBool("allow-protected")
			if len(r.Protected()) > 0 && !allow {
				renderProtected(w, r)
				return fmt.Errorf("not merging: %s changes protected paths; review them (git log -p HEAD..%s) and re-run with --allow-protected", ref, ref)
			}
			if len(r.Commits) == 0 {
				fmt.Fprintf(w, "agentctl: nothing to merge: %s is already in HEAD\n", ref)
				return nil
			}
			if tasks, err := review.List(cmd.Context(), t.exec, t.layout, task); err == nil && len(tasks) == 1 && tasks[0].Tip != "" && tasks[0].Tip != r.Tip {
				fmt.Fprintf(w, "agentctl: note: the sandbox has commits on task %q that weren't fetched; merging what was fetched (%s)\n", task, short(r.Tip))
			}
			mergeCommit, _ := cmd.Flags().GetBool("merge-commit")
			branch := review.CurrentBranch(cmd.Context(), t.project)
			ahead, known := review.HostAhead(cmd.Context(), t.project, r.Tip)
			if known && ahead > 0 && !mergeCommit {
				return divergedError(t.name, task, branch, ahead, len(r.Commits), r.Base)
			}
			how := "fast-forward"
			if mergeCommit {
				how = "merge commit"
			}
			fmt.Fprintf(w, "agentctl: merging task %q (%d commit(s), fetched as %s) into %s in %s, by %s\n",
				task, len(r.Commits), ref, branchLabel(branch), t.project, how)
			if branch == "" {
				fmt.Fprintln(w, "agentctl: note: HEAD is detached, so no branch will point at the result; create one with `git switch -c <name>`")
			}
			return review.Merge(cmd.Context(), t.project, ref, mergeCommit, w)
		},
	}
	merge.Flags().Bool("merge-commit", false, "always create a merge commit instead of fast-forwarding")
	merge.Flags().Bool("allow-protected", false, "merge even though the task changes protected paths")
	addProtectedProfileFlag(merge)

	apply := &cobra.Command{
		Use:   "apply <name> <task> <path>...",
		Short: "Copy uncommitted files from a task's worktree into the project",
		Args:  cobra.MinimumNArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			patterns, err := protectedPatterns(cmd, t.name)
			if err != nil {
				return err
			}
			allow, _ := cmd.Flags().GetBool("allow-protected")
			done, err := review.Apply(cmd.Context(), t.exec, t.layout, args[1], t.project, args[2:], patterns, allow)
			for _, d := range done {
				fmt.Fprintf(cmd.OutOrStdout(), "agentctl: applied %s\n", d)
			}
			return err
		},
	}
	apply.Flags().Bool("allow-protected", false, "apply protected paths too (name them one by one)")
	addProtectedProfileFlag(apply)

	discard := &cobra.Command{
		Use:   "discard <name> <task> [<path>...]",
		Short: "Throw away uncommitted changes in a task's worktree (all, or just the paths named)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReview(cmd, args[0])
			if err != nil {
				return err
			}
			return review.Discard(cmd.Context(), t.exec, t.layout, args[1], args[2:])
		},
	}

	cmd.AddCommand(list, diff, show, fetch, merge, apply, discard)
	return cmd
}

func renderProtected(w io.Writer, r review.Range) {
	prot := r.Protected()
	if len(prot) == 0 {
		return
	}
	fmt.Fprintf(w, "agentctl: WARNING %d changed file(s) are protected paths, which host tools act on by themselves:\n", len(prot))
	for _, f := range prot {
		fmt.Fprintf(w, "  %s %s   (%s)\n", f.Status, review.Sanitize(f.Path), f.Protected)
	}
}
