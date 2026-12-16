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
  several agents can work in one sandbox without sharing files.
- The agent never needs git credentials: nothing is pushed from the
  sandbox.

## Bringing work out

| Command | What it does on your machine |
|---|---|
| `changes list <sandbox> [<task>]` | Nothing. Lists each task's commits, changed files and uncommitted files, as the sandbox reports them |
| `changes diff <sandbox> <task> [--uncommitted] [<path>...]` | Nothing. Prints the diff |
| `changes show <sandbox> <task> <path> [--base\|--uncommitted]` | Nothing. Prints one file as of the task's last commit, as of its start (`--base`), or as it is in its worktree |
| `changes fetch <sandbox> <task>` | Adds the task's commits to your repository as `refs/agentctl/<sandbox>/<task>`. Your branch, `HEAD` and files stay as they are |
| `changes merge <sandbox> <task>` | Fast-forwards your current branch to the fetched task (`--merge-commit` for a merge commit instead) |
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
adds more with `mountPolicy.protectedPaths`). `changes list` marks them,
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
      "fetched": ""
    }
  ]
}
```

Everything except `project`, `hostRef` and `fetched` comes from the
sandbox: treat it as untrusted text. `protected` appears on a file entry
when it matches a protected-path pattern.

## Limits

- Changes you make in your project after a task started don't reach that
  task; start a new task to pick them up.
- `changes merge` merges what was fetched. If the agent committed since,
  fetch again.
- The project must be the top of a git repository with at least one
  commit, and its path must be one the guest can use (not under `/usr`,
  `/etc`, `/var`, `/mnt` and similar system directories).
