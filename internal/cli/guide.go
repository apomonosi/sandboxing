package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/review"
)

// The sandbox guide tells the agent inside where it is: how its work gets
// out (review, live or isolated), the review layout, the network and
// secret rules. agentctl rewrites it at every start, so it follows the
// sandbox's mounts and profiles; it holds no secret and nothing the agent
// couldn't find out by looking around, only the explanation.
//
// It goes to ~/.agentctl/SANDBOX.md, which agentctl owns, and into the
// global instructions file of each harness the sandbox may run, between
// marker lines: the rest of such a file is the user's and is kept.

// guideFile is where the whole guide is written, relative to the home.
const guideFile = ".agentctl/SANDBOX.md"

const (
	guideBegin = "<!-- agentctl:sandbox-guide:begin (rewritten by agentctl at every start; edits here are lost) -->"
	guideEnd   = "<!-- agentctl:sandbox-guide:end -->"
)

// guideHarnesses are the global instructions files each agent reads,
// relative to the home: every session of that agent starts with it.
var guideHarnesses = []struct{ agent, path string }{
	{"claude", ".claude/CLAUDE.md"},
	{"codex", ".codex/AGENTS.md"},
	{"gemini", ".gemini/GEMINI.md"},
	{"opencode", ".config/opencode/AGENTS.md"},
	{"pi", ".pi/agent/AGENTS.md"},
}

// writeGuideScript writes stdin to ~/$1. With $2 = whole the file becomes
// stdin; with $2 = block, stdin (a block between marker lines $3 and $4)
// goes at the top of the file and any earlier block is removed, the rest
// kept. A link or directory there is left alone. Runs as the sandbox
// user.
const writeGuideScript = `set -e
f="$HOME/$1" how=$2 b=$3 e=$4
if [ -L "$f" ] || [ -d "$f" ]; then echo kept; exit 0; fi
mkdir -p "$(dirname "$f")"
tmp="$f.agentctl-tmp.$$"
{
	cat
	if [ "$how" = block ] && [ -f "$f" ]; then
		awk -v b="$b" -v e="$e" '
			$0 == b { skip = 1; next }
			$0 == e { skip = 0; next }
			skip { next }
			!seen && $0 == "" { next }
			{ if (!seen) print ""; seen = 1; print }
		' "$f"
	fi
} > "$tmp"
if [ -f "$f" ]; then chmod "$(stat -c %a "$f")" "$tmp" 2>/dev/null || true; fi
mv "$tmp" "$f"
echo written
`

// guideInput is what the guide is written from.
type guideInput struct {
	name   string
	mounts []provider.Mount
	rec    sandboxRecord
}

// renderGuide returns the guide's Markdown.
func renderGuide(in guideInput) string {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }

	mode := sandboxMode(in.mounts)
	p("# You are working in an agentctl sandbox")
	p("")
	p("This is a VM (sandbox %q) that agentctl created on the user's machine (the host). It limits which", in.name)
	p("files and network hosts you can reach. The user drives it from the host, often from VS Code, and")
	p("brings your work out themselves. You can't run agentctl from in here: where a step needs it, tell")
	p("the user the command.")
	p("")

	switch mode {
	case ModeReview:
		m, _ := reviewMount(in.mounts)
		l, err := reviewLayout(m.HostPath)
		if err != nil {
			l = review.Layout{Mount: review.MountPoint, Repo: m.HostPath, Tasks: m.HostPath + ".agentctl"}
		}
		p("## Review mode: how your work gets out")
		p("")
		p("- The host project is mounted read-only at `%s`. Don't try to change it.", l.Mount)
		p("- `%s` is a clone of it. Each task is a git worktree under `%s/`: task `<task>` is", l.Repo, l.Tasks)
		p("  `%s/<task>`, on branch `agent/<task>`, starting from the commit in", l.Tasks)
		p("  `refs/agentctl/bases/<task>`. The first task is `%s`, at `%s`.", review.DefaultTask, l.Worktree(review.DefaultTask))
		p("- Work in your task's worktree (your session normally starts in it) and stay on its branch. Leave")
		p("  other tasks' worktrees and branches, and the existing refs under `refs/agentctl/`, alone, except")
		p("  subtasks you started yourself, as described below.")
		p("- **Commit your work** on the task branch, in small commits with clear messages. The user fetches")
		p("  the branch's commits to the host (`agentctl changes fetch %s <task>`), reviews them there and", in.name)
		p("  merges them into their own branch. That merge is theirs to do, on the host.")
		p("- Commits are what normally comes out. Uncommitted changes stay in the sandbox, though the user can")
		p("  copy single files out. Say so when you stop with work left uncommitted.")
		p("- There is no remote you can push to, and none is needed: don't add remotes or try `git push`.")
		p("- Once the user has fetched commits, don't rewrite them (no rebase, amend or reset of fetched")
		p("  commits): add new commits instead.")
		p("- Changes to git hooks and config, CI pipelines, and editor or devcontainer settings (`.github/`,")
		p("  `.gitlab-ci.yml`, `.vscode/`, `.devcontainer/`, `.husky/`, ...) need the user's separate approval")
		p("  to leave the sandbox. Touch them only when the task needs it, and say that you did.")
		p("- The clone has the host's commits, not its uncommitted files. If something seems missing, ask.")
		p("- The user may leave review notes on lines of your changes in `~/.agentctl/review-notes-<task>.md`.")
		p("  When asked to, read the file, address each note (or say why not), and commit.")
		p("")
		p("### Starting a subtask")
		p("")
		p("When part of the work is better done on a branch of its own (an independent fix, an experiment")
		p("to try beside the main approach, work for a second agent), you may start a new task yourself.")
		p("Don't for every small step: each task is a branch the user reviews and merges separately.")
		p("")
		p("A task is three things in `%s`: a base ref `refs/agentctl/bases/<task>` (the commit it starts", l.Repo)
		p("from), a branch `agent/<task>`, and a worktree `%s/<task>`. Make all three, or the user won't", l.Tasks)
		p("see it. Task names are lowercase letters, digits, `.`, `-` and `_`, starting with a letter or")
		p("digit, at most 63 characters; pick one that isn't taken (`git -C %s branch --list 'agent/*'`).", l.Repo)
		p("")
		p("Start it from the host's current commit (preferred: the user can merge it on its own):")
		p("")
		p("```sh")
		p("t=<task>")
		p(`git -C %s -c safe.directory='*' fetch -q --no-tags --upload-pack="git -c safe.directory='*' upload-pack" \`, l.Repo)
		p(`  %s "+HEAD:refs/agentctl/bases/$t"`, l.Mount)
		p(`git -C %s worktree add -q -b "agent/$t" "%s/$t" "refs/agentctl/bases/$t"`, l.Repo, l.Tasks)
		p("```")
		p("")
		p("or from a commit on your own task, when it builds on your work:")
		p("")
		p("```sh")
		p("t=<task>")
		p(`git -C %s update-ref "refs/agentctl/bases/$t" <commit>`, l.Repo)
		p(`git -C %s worktree add -q -b "agent/$t" "%s/$t" "refs/agentctl/bases/$t"`, l.Repo, l.Tasks)
		p("```")
		p("")
		p("A task started from your own commits can only be fetched once the user has fetched the task")
		p("those commits are on: say so. Never point a base ref at a commit that isn't in either place.")
		p("")
		p("Then tell the user the task's name and what it is for. It shows up in their Sandbox Changes view;")
		p("you can work in its worktree yourself, or they can start another agent in it from there. The")
		p("user can also start tasks: `agentctl task new %s <task>`.", in.name)
		p("")
		p("### Bringing a subtask back into your task")
		p("")
		p("When a subtask's work belongs with yours, you may bring it into your own task, so it comes out")
		p("with it. In your own task's worktree, for a subtask started from a commit on your task, merge it:")
		p("")
		p("```sh")
		p(`git merge --no-edit "agent/<sub>"`)
		p("```")
		p("")
		p("For a subtask started from the host's commit, replay just its own commits onto your branch (the")
		p("subtask's branch is left as it is):")
		p("")
		p("```sh")
		p(`git cherry-pick "refs/agentctl/bases/<sub>..agent/<sub>"`)
		p("```")
		p("")
		p("Don't `git merge` such a subtask: that would also bring in host commits your task didn't start")
		p("from, and the user would see them as yours. Resolve conflicts in your worktree and commit.")
		p("Rebasing a subtask's own branch (`git rebase --onto agent/<your task> refs/agentctl/bases/<sub>")
		p("agent/<sub>`, then `git merge --ff-only agent/<sub>`) is fine too, but only while the user hasn't")
		p("fetched the subtask; if they may have, use the commands above, which rewrite nothing.")
		p("")
		p("Once its work is in your task, remove the subtask so the user doesn't review it twice, and tell")
		p("them you did. Only remove tasks you started yourself, never the user's:")
		p("")
		p("```sh")
		p("t=<sub>")
		p(`git -C %s worktree remove "%s/$t"`, l.Repo, l.Tasks)
		p(`git -C %s branch -D "agent/$t"`, l.Repo)
		p(`git -C %s update-ref -d "refs/agentctl/bases/$t"`, l.Repo)
		p("```")
	case ModeLive:
		p("## Live mode: you edit the user's files directly")
		p("")
		p("The writable folders below are the user's own folders on the host: whatever you change there")
		p("changes on the host at once, with no review step. Be careful with deletions and bulk rewrites,")
		p("and let the user commit unless they ask you to.")
	default:
		p("## Isolated mode")
		p("")
		p("No host folder is writable from here: your work stays in the sandbox unless the user copies it")
		p("out. Keep it somewhere easy to find and say where it is.")
	}

	p("")
	p("## Folders from the host")
	p("")
	if len(in.mounts) == 0 {
		p("None.")
	}
	for _, m := range in.mounts {
		access := "read-only"
		if m.Writable {
			access = "writable"
		}
		what := ""
		if m.GuestPath == review.MountPoint {
			what = " (the project under review)"
		}
		p("- `%s`: %s%s", m.GuestPath, access, what)
	}
	p("")
	p("Everything else in the VM is yours to use and is lost when the sandbox is deleted.")

	p("")
	p("## Network")
	p("")
	p("Outbound traffic goes only to hosts the user allowed (package registries, the model endpoint and")
	p("the like). If a request is refused or times out on a host that isn't allowed, don't try to get")
	p("around it (other hosts, proxies, tunnels): tell the user which host you need and why. They can")
	p("allow it with `agentctl network allow %s <host>`.", in.name)
	if len(in.rec.Deny) > 0 {
		p("")
		p("This sandbox is for **on-premise models only**: the code must not go to cloud AI services, and")
		p("their hosts are blocked for good. Don't send code or data to such services by any route.")
	}

	if len(in.rec.Secrets) > 0 {
		p("")
		p("## Secrets")
		p("")
		p("The user's secrets are files in `~/%s/`, set from the host with `agentctl secret set`:", profile.SecretsDir)
		p("")
		for _, s := range in.rec.Secrets {
			if s.Description != "" {
				p("- `%s`: %s", s.Name, s.Description)
			} else {
				p("- `%s`", s.Name)
			}
		}
		p("")
		p("Use them only for what they are for. Never print, log or commit a secret's value, or copy it")
		p("anywhere else.")
	}

	if len(in.rec.ModelProviders) > 0 {
		p("")
		p("## Models")
		p("")
		p("The model endpoints below are configured for the agent harnesses here. `~/.agentctl/models.json`")
		p("lists their models; the user refreshes them with `agentctl models sync %s`.", in.name)
		p("")
		for _, mp := range in.rec.ModelProviders {
			label := mp.ID
			if mp.Name != "" {
				label = mp.Name + " (`" + mp.ID + "`)"
			} else {
				label = "`" + mp.ID + "`"
			}
			p("- %s at %s", label, mp.BaseURL)
		}
	}

	if slices.ContainsFunc(in.rec.PiPackages, isSubagents) {
		p("")
		p("## Subagents (pi-subagents)")
		p("")
		p("pi here has pi-subagents: the `subagent` tools start child pi sessions (scout, worker, reviewer,")
		p("oracle, ...). They run in this sandbox, with the same files, network and model as you.")
		p("")
		if mode == ModeReview {
			p("- Use subagents for help within your task: a scout to search, a reviewer to check your")
			p("  changes, workers on parts of the change. Their work comes back into your task's worktree, and")
			p("  reaches the user as your task's commits.")
			p("- Give workers that write in parallel `worktree: true`, so each gets a worktree of its own;")
			p("  apply what they return in your task's worktree, and commit there. Their worktrees and branches")
			p("  stay in the sandbox: only `agent/<task>` branches reach the user.")
			p("- Start an agentctl subtask (above) instead when the work should reach the user as a task of its")
			p("  own, to review and merge separately.")
		} else {
			p("- Use subagents for help with your work: a scout to search, a reviewer to check your changes,")
			p("  workers on parts of the change. Give workers that write in parallel `worktree: true`.")
		}
		p("- Session sharing, external machines and panes are turned off (in")
		p("  `~/%s`): they reach outside the sandbox. Leave them off.", subagentsConfigPath)
		p("- The `researcher` and `evidence-auditor` agents need web access the sandbox may not have; if")
		p("  their requests are refused, tell the user which hosts they need instead of working around it.")
	}

	if in.rec.Agents != nil {
		p("")
		p("## Agents")
		p("")
		allowed := append([]string{}, *in.rec.Agents...)
		sort.Strings(allowed)
		if len(allowed) == 0 {
			p("The profile allows no agent harness in this sandbox.")
		} else {
			p("The profile allows only these agent harnesses here: %s.", strings.Join(allowed, ", "))
		}
	}
	return b.String()
}

// guideTargets returns the harness files to put the guide in: those of
// the agents the sandbox may run.
func guideTargets(rec sandboxRecord) []string {
	var out []string
	for _, h := range guideHarnesses {
		if rec.Agents != nil && !contains(*rec.Agents, h.agent) {
			continue
		}
		out = append(out, h.path)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ensureGuide writes the sandbox guide into the running guest. A failure
// is a warning: the sandbox works without it.
func ensureGuide(ctx context.Context, w io.Writer, p provider.Provider, name string, mounts []provider.Mount) {
	rec, err := loadRecord(name)
	if err != nil {
		fmt.Fprintf(w, "agentctl: warning: sandbox guide not written: %v\n", err)
		return
	}
	guide := renderGuide(guideInput{name: name, mounts: mounts, rec: rec})
	write := func(rel, how, content string) (bool, error) {
		var out, errb bytes.Buffer
		code, err := p.Exec(ctx, name, provider.ExecOptions{
			Command: []string{"sh", "-c", writeGuideScript, "agentctl", rel, how, guideBegin, guideEnd},
			Stdin:   strings.NewReader(content),
			Stdout:  &out,
			Stderr:  &errb,
			TTY:     provider.TTYDisable,
		})
		if err == nil && code != 0 {
			err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errb.String()))
		}
		return err == nil && strings.Contains(out.String(), "written"), err
	}
	if _, err := write(guideFile, "whole", guide); err != nil {
		fmt.Fprintf(w, "agentctl: warning: writing ~/%s into the sandbox: %v\n", guideFile, err)
		return
	}
	block := guideBegin + "\n" + guide + guideEnd + "\n"
	var skipped []string
	for _, rel := range guideTargets(rec) {
		ok, err := write(rel, "block", block)
		if err != nil {
			fmt.Fprintf(w, "agentctl: warning: adding the sandbox guide to ~/%s: %v\n", rel, err)
		} else if !ok {
			skipped = append(skipped, "~/"+rel)
		}
	}
	if len(skipped) > 0 {
		fmt.Fprintf(w, "agentctl: left %s alone (a link or directory); the sandbox guide is in ~/%s\n", strings.Join(skipped, ", "), guideFile)
	}
}
