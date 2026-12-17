# Review Mode

Review mode lets an agent work on a git project while nothing it does
reaches your copy until you take it out, as reviewed commits or accepted
files. The agent commits as freely as it likes in its own clone, and you
bring its branch out in one step.

```console
$ agentctl create work --image=images:ubuntu/24.04 --package git \
      --agent=claude --mount-review ~/src/app
agentctl: review: cloned /home/me/src/app at 3f2c1a9e0b7d into the sandbox; task "default" is checked out at /home/me/src/app.agentctl/default
$ agentctl exec -t --workdir /home/me/src/app.agentctl/default work -- claude
  ... the agent works and commits ...
$ agentctl changes list work
task default: 3 commit(s) on 3f2c1a9e0b7d, not fetched
  9c1e2f0a4b11 Add retry to the HTTP client
  ...
$ agentctl changes fetch work default
agentctl: fetched 3 commit(s) into refs/agentctl/work/default (in /home/me/src/app); your branch and files are unchanged
$ git -C ~/src/app log -p HEAD..refs/agentctl/work/default
$ agentctl changes merge work default
```

## Why not just mount the project writable?

A writable mount lets the sandbox write anything in the project,
including files your own tools run without asking: `.git/config` (a
`core.fsmonitor` entry runs on the next `git status`, which editors run by
themselves), hooks, `.vscode/` settings and `.envrc`. See
[Writable mounts and host tools](../admin/security-model.md#writable-mounts-and-host-tools).
In review mode the project is mounted **read-only**, and your repository's
`.git` and working tree are never writable from the sandbox.

## How it works

- `--mount-review <project>` (on `create` or `start`) mounts the top of a
  git repository read-only at `/mnt/agentctl/review` in the guest. Only
  one project per sandbox. The sandbox needs `git` (`--package git`).
- When the sandbox starts the first time, agentctl clones the project
  inside the guest **at the same path as on your machine**, so paths in
  the agent's output match your editor's. The clone gets your commits
  only: uncommitted and untracked files are left out, and agentctl lists
  them.
- Work happens in **tasks**. Each task is a branch `agent/<task>` with its
  own worktree at `<project>.agentctl/<task>`. A task called `default` is
  created with the clone; `agentctl task new <sandbox> <task>` starts
  another from your repository's current `HEAD` (or `--from <branch>`), so
  several agents can work in one sandbox without sharing files. The agent
  may start a task itself, when part of the work belongs on a branch of
  its own: it says so, and the task shows up like any other. A task it
  starts from its own unfetched commits can be fetched once the task
  those commits are on has been. It may also bring a subtask's work back
  into its own task (a merge, or a cherry-pick of just the subtask's
  commits when it started from your branch) and then remove the subtask,
  telling you so; it removes only tasks it started.
- The agent never needs git credentials: nothing is pushed from the
  sandbox.
- The agent is told all this: agentctl writes a short guide into the
  sandbox's agent instructions at every start (see
  [what the agent is told](agent-provisioning.md#what-the-agent-is-told-about-the-sandbox)).

## How the branches fit together

There are two repositories: **yours** on your machine, and the
**sandbox's clone** of it inside the VM. The agent only ever touches the
clone. Commits travel one way, from the clone into yours, and only when
you ask.

```text
 your repository (host)                      the sandbox's clone (VM)
 ──────────────────────                      ────────────────────────
 main ── A ── B                 clone at
                └─────────────────────────▶  agent/default ── B
                                 start                         └─ C ── D   (the agent commits)

                    changes fetch
 refs/agentctl/work/default ◀──────────────  agent/default (C, D)
   (a copy of C and D; your branch and files don't change)

                    changes merge (runs in YOUR repository)
 main ── A ── B ── C ── D       fast-forward: main moves to D
```

1. **Start.** The task branch `agent/<task>` begins at your branch's
   commit at that moment (B above). The agent commits on it in the
   sandbox.
2. **Fetch.** `changes fetch` copies the task's commits into your
   repository under `refs/agentctl/<sandbox>/<task>`. That is a ref, not
   a branch you have checked out: nothing in your working tree moves.
   Look at it with `git log -p HEAD..refs/agentctl/<sandbox>/<task>`.
3. **Merge.** `changes merge` runs **in your repository, on your machine**,
   into the branch you have checked out there, never inside the sandbox.
   It prints what it merges into what before doing it.

### When your branch has moved on

If you commit on your branch after the task started (E below), your
branch and the task have diverged, and a fast-forward is impossible:

```text
 main ── A ── B ── E                 (your new commit)
               └── C ── D            (the task, fetched)
```

`changes merge` then stops and says so, with the number of commits on
each side. You have two ways forward:

- **Keep both** with a merge commit:
  `agentctl changes merge <sandbox> <task> --merge-commit`. This makes
  a commit on your branch whose parents are E and D.
- **Start a fresh task** from where your branch is now:
  `agentctl task new <sandbox> <task>`. The new task begins at E, so its
  work will fast-forward later, as long as you don't commit on the branch
  in the meantime.

`changes list` warns about this ahead of time ("your branch main has 1 commit(s)
the task doesn't have"), and in VS Code the task shows *your branch moved
on* and *Merge into Current Branch* offers a merge commit directly.

The agent never sees your later commits: a task can't pull from your
repository. Rebasing the task is up to you, in your repository, on the
fetched ref.

## Bringing work out

| Command | What it does on your machine |
|---|---|
| `changes list <sandbox> [<task>]` | Nothing. Lists each task's commits, changed files and uncommitted files, as the sandbox reports them |
| `changes diff <sandbox> <task> [--uncommitted] [<path>...]` | Nothing. Prints the diff |
| `changes show <sandbox> <task> <path> [--base\|--uncommitted]` | Nothing. Prints one file as of the task's last commit, as of its start (`--base`), or as it is in its worktree |
| `changes fetch <sandbox> <task>` | Adds the task's commits to your repository as `refs/agentctl/<sandbox>/<task>`. Your branch, `HEAD` and files stay as they are |
| `changes merge <sandbox> <task>` | Fast-forwards your current branch to the fetched task, and stops with an explanation if your branch has moved on since the task started (`--merge-commit` for a merge commit instead) |
| `changes apply <sandbox> <task> <path>...` | Copies uncommitted files from the task's worktree into your project |
| `changes discard <sandbox> <task> [<path>...]` | Nothing; throws away uncommitted changes in the sandbox |

`changes diff` and `changes show` print the sandbox's bytes unchanged
when redirected, and with control characters escaped on a terminal, so
file content can't send escape sequences to it.

### What `fetch` checks

The sandbox sends its commits as a git bundle over the same channel
`agentctl exec` uses. A fetch only ever carries commits and branch names:
the sandbox's git configuration and hooks don't come with them. Every
object is checked with git's `fsck` before it enters your repository, so
a malformed one, such as a directory named `.git` in a tree, is rejected
and nothing is imported. (git skips that check when fetching straight
from a bundle, so agentctl unpacks it into a temporary repository first
and fetches from that.)

### Protected paths

What a fetch *can* carry is file content that becomes dangerous once you
check it out: editor settings, `.envrc`, `.gitattributes`, CI workflows.
These are **protected paths** (the built-in list is in the
[profile schema](../reference/profile-schema.md#protectedpaths); a profile
adds more with `mountPolicy.protectedPaths`, and the sandbox's own
profiles' paths are kept with it when it's created). `changes list` marks them,
`changes fetch` warns about them, and `changes merge` and `changes apply`
refuse them unless you pass `--allow-protected` after reviewing them. The
check before a merge is made by your own git on the fetched commits, not
on the sandbox's word.

`changes apply` never writes into `.git`, never writes through a symlink,
never replaces anything but a regular file, and only ever creates regular
files with mode `0644` or `0755`.

## Machine-readable output

`changes list --output json` is the interface the VS Code integration
reads. Its shape is versioned by `schemaVersion` (currently `1`):

```json
{
  "schemaVersion": 1,
  "sandbox": "work",
  "project": "/home/me/src/app",
  "repo": "/home/me/src/app",
  "hostBranch": "main",
  "tasks": [
    {
      "name": "default",
      "worktree": "/home/me/src/app.agentctl/default",
      "base": "3f2c1a9e…",
      "tip": "9c1e2f0a…",
      "commits": [{"sha": "9c1e2f0a…", "subject": "Add retry to the HTTP client"}],
      "files": [{"status": "M", "path": "client.go"}],
      "uncommitted": [{"status": "??", "path": "notes.txt"}],
      "hostRef": "refs/agentctl/work/default",
      "fetched": "",
      "hostAhead": 0
    }
  ]
}
```

Everything except `project`, `hostBranch`, `hostRef`, `fetched`,
`hostAhead` and `merged` comes from the sandbox: treat it as untrusted text.
`protected` appears on a file entry when it matches a protected-path
pattern. `hostBranch` is the branch checked out in your repository
(absent when `HEAD` is detached). `hostAhead` counts the commits on it
that the task (as fetched, or else its starting commit) doesn't have:
above 0, merging needs `--merge-commit`. It is absent when it can't be
worked out. `merged` is `true` once every commit the sandbox has on the
task has been fetched and is in your current branch (the text output says
"merged into branch main").

## Limits

- Changes you make in your project after a task started don't reach that
  task; start a new task to pick them up. Committing on your branch in the
  meantime means the task can only be merged with a merge commit (see
  [When your branch has moved on](#when-your-branch-has-moved-on)).
- `changes merge` merges what was fetched. If the agent committed since,
  fetch again.
- The project must be the top of a git repository with at least one
  commit, and its path must be one the guest can use (not under `/usr`,
  `/etc`, `/var`, `/mnt` and similar system directories).
