# VS Code Integration — Design Notes (Plan, Not Yet Implemented)

**Status:** Plan only. Nothing here is built. Phase 0 is a set of spikes
whose results decide whether Phases 1–3 go ahead as written; the open
questions at the bottom must be settled first.

## Goal

Make agentctl about as easy to install and use from VS Code as Dev
Containers or the Copilot / Claude Code extensions: pick a project, get a
sandboxed agent, talk to it in a panel, and watch and act on its changes in
the editor. Do this **without weakening agentctl's threat model** (see
`docs/admin/security-model.md`): VM isolation against host escape,
default-deny egress with LAN blocked, host files visible only when named,
and no other channels from the guest to the host (no SSH agent, no X11, no
reverse socket forwards, no `copyToHost`). Where the integration needs more
access than agentctl grants today, this document names it so the decision
is made on purpose.

## The constraint that shapes everything: never run VS Code in the guest

The obvious design copies Dev Containers: run the VS Code server inside the
sandbox over Remote-SSH (or a custom resolver), and the agent vendors'
own extensions (Claude Code, Copilot Chat, ...) run there too. **That is
ruled out.** It would add a guest-to-host channel stronger than every one
agentctl refuses today:

- **Microsoft treats the VS Code server and the client as one trust
  boundary.** The Remote-SSH documentation tells users to connect only to
  hosts they trust, and published write-ups show a remote extension host
  opening a *local* terminal and typing commands into it. Running code in
  the guest's extension host therefore means running code on the host. An
  agent we sandbox because we don't trust it would get exactly the host
  escape the VM is there to prevent.
- **Remote extensions can request the client's auth sessions**
  (`vscode.authentication`), such as the GitHub token Copilot uses. Git
  askpass forwarding passes the host's git credentials in, and Remote-SSH
  can forward the SSH agent. agentctl removes each of these one by one for
  Lima today.
- **Dev Containers by default** copies `~/.gitconfig`, forwards the git
  credential helper and the SSH agent socket, and forwards ports
  automatically.

So the rule for this design: **VS Code, and every extension it runs, stays
on the host. The guest talks to the host through only two channels: the
stdio of an `agentctl exec`/`shell` process, and the files it writes into a
mount.** Both exist today. Everything below treats what comes over them as
untrusted data, never as instructions or code.

## The second constraint: a writable mount in a trusted VS Code window is host code execution

agentctl already supports writable mounts and documents them as "a two-way
channel out of the sandbox". What it doesn't say is how short the path from
"the agent can write my project" to "the agent runs code on my host" is
once host tools open the project:

- `.git/config` → `core.fsmonitor = <cmd>` runs `<cmd>` on the next host
  `git status`. VS Code's Git extension runs that automatically in a
  trusted workspace (CVE-2021-43891 is why VS Code now waits for trust).
  `.git/hooks/*` run on commit/checkout.
- `.vscode/settings.json` (`git.path`, `terminal.integrated.*`,
  interpreter paths), `.vscode/tasks.json` (`runOn: folderOpen`),
  `.vscode/launch.json`, `*.code-workspace`, `.devcontainer/`.
- `.envrc` (direnv), `package.json` scripts, `Makefile`, `pre-commit`
  config, and other files a human runs without reading.

This affects agentctl today, plugin or no plugin (tracked separately as a
docs fix in Phase 1). A plugin that opens the mounted project in a trusted
window and keeps a Git view on it would make the risk automatic. So the
default workflow below **doesn't give the guest a writable mount at all**.

## Workflow modes

### Review mode (default): the agent commits in the guest, you review the branch

This matches how agentctl is already used in practice: the agent works in a
repository checked out *inside* the sandbox and makes several atomic
commits per turn. Reviewing each one separately would be tedious, so the
unit of review is **the branch**, not a commit or a file. The host's
`.git` is never writable from the guest.

**Setup** (`create`/`start --mount-review <project>`):

1. The host project is mounted **read-only** at a staging path in the
   guest (`/mnt/agentctl/src`).
2. agentctl clones it into guest disk **at the same path as on the host**,
   so paths in the agent's output and diffs match the editor's, from the
   host's current `HEAD`. If the host has uncommitted changes, agentctl
   starts anyway and prints which files were left out: the agent only ever
   sees committed work.
   Each task gets its own branch `agent/<task>` in its own git worktree
   (`<project>.agentctl/<task>` in the guest), so several agents or tasks
   can run in one sandbox without sharing a working tree.
   `agentctl task new <name> <task>` adds one. The first is created at
   setup.
3. The agent works and commits there as it does today. It never needs git
   credentials: nothing is pushed from the guest.

**Watching:** the extension's **Sandbox Changes** view polls `agentctl
changes <name> --json` and lists, per task branch, the agent's commits as
they appear (ahead of the base), plus any uncommitted files. One click opens the **whole
range** (base..tip) in VS Code's multi-file diff editor; drilling into a
single commit is there if wanted, not required. Contents come from
`agentctl changes diff` through a read-only virtual document provider: the
host never checks anything out to show them.

**Bringing it out** (`agentctl changes fetch <name> <task>`), one action
for the whole branch:

1. In the guest: `git bundle create - <base>..agent/<task>`, streamed
   to the host over `exec` stdout. That is the existing stdio channel, so
   no new channel opens.
2. On the host: `git bundle verify`, then
   `git fetch <bundle> agent/<task>:refs/agentctl/<sandbox>/<task>`
   with `transfer.fsckObjects=true` (reject malformed objects) and
   `--no-recurse-submodules`.
3. Nothing else happens. No checkout, no merge, no change to `HEAD` or the
   working tree. The user then merges, rebases or cherry-picks that ref
   like any remote branch, or uses `agentctl changes merge` (`--ff-only`).

**Why fetching is acceptable when a writable `.git` isn't:**

- A fetch moves only objects and refs. `.git/config`, hooks and the
  `fsmonitor` setting are not part of history, so the routes to host code
  execution described above can't cross this way.
- What's left is git's ordinary "fetch from an untrusted remote" threat
  model, the same as fetching a stranger's pull request. Keep host git up
  to date; it has had CVEs there.
- What *can* cross is file content that becomes dangerous once checked
  out: `.vscode/`, `.envrc`, `.gitattributes`, `.gitmodules`, hooks
  directories such as `.husky/`, CI workflows, build scripts. Before fetch
  and again before merge, `agentctl changes` flags commits in the range
  that touch any **protected path** (built-in list plus a profile field),
  and the extension shows those first. That is the same judgement as
  merging any outside contribution, made explicit.

**Uncommitted files and non-git projects** use a per-file path instead.
`agentctl changes apply <name> <path>...` writes accepted files onto the
host with these checks:

- the target resolves (symlinks included) inside the project root;
- regular files only: no symlinks, devices or FIFOs created, no mode bits
  beyond `0644`/`0755`;
- protected paths are never applied in bulk. Each needs its own explicit
  confirmation that shows the content.

For non-git projects the guest copy comes from `rsync` (or an overlayfs
over the read-only mount, if Phase 0 shows that works) instead of a clone.

This is **stricter than today's writable-mount workflow**: nothing reaches
the host's repository or working tree without an explicit action, and
those actions only cover the agent's history and files, never the
configuration that makes host tools run code. The agent keeps its
multi-commit workflow.

### Live mode (opt-in, loud)

Today's writable mount, for users who want the agent editing the files
open in their editor. The extension only enables it after a confirmation
that names the risk above. It refuses while the window is a trusted
workspace unless the user ticks a per-sandbox "I understand" checkbox. The
status bar then shows the mode permanently. The extension doesn't
add any guarding here beyond what agentctl does: Live mode is the existing
writable mount, chosen on purpose.

An org can forbid it: a new `mountPolicy.allowWritable: false` in an
org-distributed profile refuses writable mounts. That covers the CLI's
`--mount …:w` and `--mount-writable` as well as the extension, and like the
rest of `mountPolicy` a layered profile can tighten it but never loosen it.

## Talking to the agent

Three options, in order of how much new trust they need:

1. **Agent TUI in an editor-area terminal (Phase 2, baseline).** A VS Code
   terminal running `agentctl exec -t <name> --workdir <project> -- <agent>`.
   This is `agentctl shell` in a different terminal emulator, so nothing
   new is trusted, except VS Code-specific escape sequences from the guest
   stream: OSC 8 links, OSC 52 clipboard, OSC 633 shell integration. Phase
   0 checks how VS Code's terminal handles these. If any of them reaches
   past the terminal, the extension turns it off for its sandbox terminals
   or filters the stream.
2. **Our own chat panel (Phase 3).** A webview that drives the agent's
   headless JSON mode over `agentctl exec` stdio (`claude -p
   --input-format stream-json --output-format stream-json`, `codex exec
   --json`, `gemini --output-format stream-json`). Everything coming in is
   untrusted: a strict CSP, sanitized markdown, no `command:` URIs, no
   HTML. File edits still go through Review mode rather than through the
   panel. Because the VM is the boundary, the agent's own permission
   prompts can be relaxed inside it, a real usability gain over running
   agents on the host. This costs one adapter per agent.
3. **The vendor's own extension, pointed at the guest (only after vetting
   in Phase 0).** Claude Code's VS Code extension has
   `claudeCode.claudeProcessWrapper`. The extension runs the wrapper with
   the bundled CLI's path as the first argument, so an `agentctl` wrapper
   could drop that and run the guest's `claude` over `agentctl exec` stdio.
   That gives the vendor's polished chat UI with no VS Code code in the
   guest. **But it's only safe if nothing the CLI can send over that stdio
   makes the host extension act on the host.** The extension serves
   IDE-integration requests to the CLI (open/diff files, diagnostics,
   possibly notebook code execution). A compromised guest CLI would be
   calling those. So this option is off unless Phase 0 shows the request
   set is harmless or can be turned off, and it has to be rechecked on
   every vendor release. It also inherits the wrapper's reported bugs
   (ignored in terminal mode, unresponsive in some setups) and the risk of
   the extension and the guest CLI drifting to incompatible versions.

## Additional access, decided explicitly

| Access | Today | With the plugin (default) | Decision |
|---|---|---|---|
| Guest egress | profile allowlist + `--agent` preset | **unchanged** | No new hosts. VS Code server/extension downloads never happen in the guest. |
| Host files visible to guest | named mounts, writable if asked | project read-only, at a staging path | Narrower than the writable mount most users would use today. |
| Guest writes to host | writable mount, any time | (a) the agent's branch, fetched as a git bundle into `refs/agentctl/…` when the user asks: objects and refs only, never config or hooks; (b) accepted uncommitted files, protected paths confirmed one by one | New, narrow, and gated. Live mode keeps today's behaviour: opt-in, and an org can forbid it. |
| Guest → host channels | `exec`/`shell` stdio | same, read by an extension that treats it as data | No SSH, no VS Code server, no port/socket forwards, no auth forwarding. |
| Host network | none for agentctl | extension may download the agentctl release binary (github.com) on the host | Host-side only; checksum + signature verified (Phase 3). |
| Host env/credentials into guest | none | none: the wrapper and terminals don't forward host env | API keys stay a separate, unbuilt feature (`agent-provisioning.md`). |

## Phases

### Phase 0 — spikes (throwaway branches, results recorded here)

1. **Clone and bundle round trip** on Incus and Lima: clone time of a
   large repository from the read-only mount into guest disk, and whether
   a `git bundle` streamed over `exec` stdout arrives byte-for-byte intact
   (`incus exec` and `limactl shell` both carry binary stdout, but
   confirm, including with `-t` off).
2. **VS Code terminal and untrusted escape sequences:** OSC 52, OSC 8
   with `command:`/`file:` targets, OSC 633/133. Write down what reaches
   the host.
3. **`claudeCode.claudeProcessWrapper` audit** (lower priority, since the
   terminal comes first): does it work end to end through `agentctl exec`?
   Which control/MCP requests does the extension serve to the CLI, and can
   the IDE tools be turned off? Verdict: enable, enable with tools off, or
   drop option 3.
4. **Overlayfs over the read-only mount** (non-git projects only):
   virtiofs/9p on Incus, virtiofs/reverse-sshfs on Lima. If it fails, use
   `rsync`.

### Phase 1 — agentctl CLI (useful on its own, Go, unit-testable here)

- `exec --workdir <guest dir>` and `exec -t/--tty` (Incus `--cwd`/`-t`,
  `limactl shell --workdir`), with `--preview` support.
- `--mount-review <dir>` on `create`/`start`: the read-only staging mount
  plus the guest clone, with a warning listing uncommitted host files left
  out; recorded so `status` shows the mode, base commit and task branches.
- `agentctl task new|list|delete <name> [<task>]`: one `agent/<task>`
  branch and guest worktree per task. `exec`/`shell --task <task>` start in
  that worktree.
- `agentctl changes`:
  - `changes <name> [<task>] [--json]`: per task, commits ahead of the
    base, protected-path hits per commit, uncommitted files.
  - `changes diff <name> <task> [<rev-range>|<path>]`
  - `changes fetch <name> <task>`: bundle to `refs/agentctl/<name>/<task>`,
    hardened as described in Review mode.
  - `changes merge <name> <task> [--ff-only]`
  - `changes apply <name> <task> <path>... [--allow-protected]` and
    `changes discard <name> <task> [path]` for uncommitted files.

  Containment, file-type, fsck and protected-path checks live in agentctl,
  not in the extension, so CLI users get them too.
- `mountPolicy.allowWritable` (org can forbid Live mode / writable mounts)
  and `mountPolicy.protectedPaths` (extends the built-in list).
- **Git-config check on writable mounts:** on `start` and `status`, read
  `.git/config` in each writable mount (and the worktree `config.worktree`)
  and warn if it sets `core.fsmonitor`, `core.hooksPath`, `core.sshCommand`,
  `core.pager`/`core.editor`, `diff.*.textconv`, `filter.*` or `alias.*`
  with a `!` command. It's a warning, not a refusal (watchman-style
  fsmonitor setups are legitimate), and it catches the obvious cases, not
  every route the docs fix describes.
- A documented, versioned JSON schema for `list`, `status` and `changes`
  (the extension's only API).
- **Docs fix, independent of the plugin:** add the writable-mount
  host-tool risk (`core.fsmonitor`, hooks, `.vscode`, direnv) to
  `security-model.md` and `profiles-and-policies.md`.

### Phase 2 — the extension (`editors/vscode/` in this repo, TypeScript)

- **Sandboxes view:** list/status, start/stop/delete, confinement
  verdict, active mounts and mode, all from `--output json`.
- **"Open this folder in a sandbox":** a create wizard that shows the
  resolved policy (allowlist with presets expanded, mounts, mode) before
  running `create`, plus a "what this adds" line for every `--agent` or
  preset.
- **Agent terminal** (option 1): the agent's own TUI in an editor-area
  terminal, one per task, started in that task's worktree. "New task"
  creates the branch and opens its terminal.
- **Sandbox Changes view:** grouped by task, the agent's commits as they land, the
  whole-range diff, protected-path hits first, then "Fetch branch" and
  "Merge". Uncommitted files get per-file accept/reject.
- **Hardening of the extension itself:**
  - `agentctl.path` and every security-relevant setting read only from
    user/machine scope, never workspace scope. Otherwise a cloned repo's
    `.vscode/settings.json` could point the extension at its own binary.
  - Declared `untrustedWorkspaces: limited`, so it works in Restricted
    Mode.
  - Never runs `sudo`. Provider setup (Incus/Lima) is a walkthrough that
    shows the commands.
  - Exec arguments passed as argv, never through a shell.
- CI: the extension builds and tests in this repo's workflows. Unit tests
  for the JSON client and protected-path UI logic; `@vscode/test-electron`
  against the `fake` provider.

### Phase 3 — distribution and richer chat

- A release workflow for the agentctl binary (goreleaser: checksums,
  signatures/provenance). The extension offers to download a verified
  binary, or uses `go install` / a package manager.
- Publish to the VS Code Marketplace and Open VSX (VSCodium, Cursor).
- Chat panel (option 2) for one agent first, probably Claude Code's
  stream-json mode. Option 3 only if Phase 0 cleared it.

## Usability gain vs. cost

The gain is real: no CLI flags to remember, policy shown before it
applies, one-click agent terminal, and edits reviewed as diffs in the
editor. That last one is new safety as well as convenience. The honest
gap against Dev Containers is that the agent vendors' extensions can't run
*inside* the sandbox, and only maybe (Phase 0) drive it from outside. The
chat UI is a terminal until Phase 3. Phases 1–2 are moderate work, mostly
CLI plumbing and a standard tree-view/diff extension, with no change to
the enforcement core.

## Decisions taken

1. **Review mode is the default, and the unit of review is the agent's
   branch.** The agent commits freely in a guest clone. The host fetches
   the branch as a bundle on request. The host's `.git` and working tree
   are never writable from the guest.
2. **Live mode is opt-in, with a loud warning, and an org profile can
   forbid it** (`mountPolicy.allowWritable: false`).
3. **Terminal first** for talking to the agent; our own chat panel in
   Phase 3; the vendor-extension bridge only if its Phase 0 audit passes.
4. **The extension lives in this repo** under `editors/vscode/`,
   versioned and tested with the agentctl JSON output it depends on.
5. **Uncommitted host changes are left out.** A review sandbox starts from
   `HEAD` and lists the uncommitted files it didn't bring in.
6. **Several task branches per sandbox,** each `agent/<task>` in its own
   guest worktree, so parallel tasks share one VM, policy and toolchain.
   Tasks that need different policies use different sandboxes.
7. **agentctl warns, without refusing, when a writable mount's git config
   sets keys that run commands** (`core.fsmonitor`, `core.hooksPath`,
   ...), on `start` and `status`.

## Open questions

None for now. Phase 0 results may raise new ones.
