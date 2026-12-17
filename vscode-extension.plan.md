# VS Code Integration — Design Notes

**Status:** Phases 0–2 are built: the CLI side in `internal/review`,
`internal/cli` and `internal/termfilter`, the extension in
`editors/vscode/` (see `docs/user/vscode.md`). Phase 3 (distribution,
chat panel) is not started. The phase status notes below are as of
2026-12-16 and kept as the record of what was decided.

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
2. On the host: `git bundle verify`, then a two-step import, because git
   doesn't fsck a fetch straight from a bundle (Phase 0, spike 1). First
   unbundle into a temporary bare repository that borrows the host
   repository's objects through `objects/info/alternates`. Then
   `git fetch file://<tmp> import:refs/agentctl/<sandbox>/<task>` with
   `fetch.fsckObjects=true`, so malformed objects such as a tree entry
   named `.git` are rejected, and `--no-recurse-submodules`.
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
- **Terminal escape filter:** when `shell` or `exec -t` gives the guest a
  TTY, agentctl puts a local pty between the backend command and the
  user's terminal, copies guest output through a filter that drops OSC 52
  and every OSC not on an allowlist, and relays window resizes (Phase 0,
  spike 2). Unix hosts first.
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

#### Phase 1 status (2026-12-16)

Done on `claude/trusting-allen-vla0uo`, unit-tested here; nothing has run
against a real Incus or Lima VM yet (no `/dev/kvm` in this environment).

- Done: exec `--workdir`/`-t`/`-T` (and `shell --workdir`); `--mount-review`;
  `task new|list|delete`; `changes list|diff|show|fetch|merge|apply|discard`
  (`changes list` rather than `changes <name>`, with `--output json`,
  `schemaVersion: 1`); `mountPolicy.allowWritable`/`protectedPaths`; the
  git-config check; the docs fix.
- Terminal escape filter: broader than planned. Output that goes to a
  terminal is filtered even when the command has no TTY of its own (piped
  input, `-T`), since a clipboard sequence works either way. The local pty
  is used only when the command gets a terminal. Windows: wrapped streams
  and no pty, so no interactive terminal there until the Hyper-V backend
  is real.
- Later done: `agentctl version` reports the `jsonSchema` the `list` and
  `status` JSON follow, and the extension checks it.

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

#### Phase 2 status (2026-12-16)

The extension is in `editors/vscode/` (TypeScript, no runtime
dependencies). It packages with `vsce`. It has not been run inside
VS Code here: this environment can't download VS Code.

- CLI additions it needed: `agentctl version` (with `jsonSchema`), `mode`
  and `reviewProject` in `list`/`status` JSON, `create --plan`, and
  `changes show --base`.
- Done: the Sandboxes view, the create wizard (shows `create --plan`
  before creating), agent terminals (one per task, in an editor tab), the
  Sandbox Changes view (diffs, fetch, merge, accept and discard per file,
  with protected-path confirmations), settings read from user scope only,
  `untrustedWorkspaces: limited`, argv only, sandbox-supplied positional
  arguments after `--`, and control/bidi characters stripped from labels.
- Tests: the agentctl client against a stub binary, parsers against the
  CLI's real JSON (checked-in fixtures, plus a fresh set from the Go
  `TestJSONContract` in CI), and display logic. Go tests check that every
  argv shape the extension uses works, including a flag-shaped file name
  after `--`.
- Not done: `@vscode/test-electron` tests inside VS Code (needs a VS Code
  download, which isn't possible from here); a setup walkthrough beyond a
  link to the installation guide.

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

## Phase 0 results (2026-12-16)

Run in a cloud container without KVM, so no Incus or Lima guest could
boot. Git behaviour was tested locally, backend and VS Code behaviour were
read from their source, and what needs a real VM is marked as not run.

### 1. Bundle round trip: works, but fsck needs a two-step import

- A bundle of guest commits, streamed over a pipe and fetched into a host
  repository, brought exactly the commits (binary files intact) and
  nothing else. `HEAD` and the working tree were unchanged, the guest's
  `core.fsmonitor` and hooks did not cross, and no host code ran.
- **`transfer.fsckObjects`/`fetch.fsckObjects` are not applied to a fetch
  from a bundle** (git 2.43). A bundle with a tree entry named `.git`
  (the classic checkout-time attack) was accepted. Fix, tested: unbundle
  into a temporary bare repository whose `objects/info/alternates` points
  at the host repository's objects (so the bundle's base commit resolves),
  then fetch from it over `file://`. That path goes through `index-pack`
  with fsck: the malicious bundle was rejected (`fsck error in packed
  object`) and a clean one accepted. fsck only checks objects the host
  doesn't already have, so the import never trusts an earlier unchecked
  fetch.
- **Binary safety (source reading):** agentctl's runner copies stdout
  untouched. `incus exec` is non-interactive unless stdin *and* stdout are
  terminals; `limactl shell` adds `ssh -t` only when stdout is a terminal.
  So `changes fetch`, which reads into a file, gets no TTY. Caveat: Lima
  runs commands through a login shell, so a guest `~/.profile` that prints
  corrupts the stream. That is not a security problem (the stream is
  untrusted anyway), but `changes fetch` must report a failed `git bundle
  verify` clearly. Not yet confirmed against a live guest.

### 2. VS Code terminal: the sandbox can read and write the host clipboard

Read from VS Code `main` (`ae4751cb`), not yet confirmed in a running
VS Code.

- **OSC 52 (high).** VS Code loads xterm.js's clipboard addon with
  `readText`/`writeText` wired straight to the system clipboard, and no
  setting gates it. A process printing `ESC ] 52 ; c ; ? BEL` gets the
  host clipboard typed back into its own input; any other payload
  replaces the clipboard. That is a host-to-guest leak (passwords, tokens)
  and a guest-to-host write, from any program in the sandbox, with no
  click. This affects `agentctl shell` run in VS Code's terminal today,
  and some other terminal emulators.
  **Mitigation (added to Phase 1):** when agentctl gives a guest a TTY
  (`shell`, `exec -t`), it puts a local pty between the backend and the
  user's terminal and filters guest output: OSC 52 always dropped; only an
  allowlist of harmless OSCs (window title, colours, hyperlinks with
  `http`/`https` targets, progress) passed. This protects every terminal,
  not just VS Code's.
- **Links (lower).** `terminal.integrated.allowedLinkSchemes` defaults to
  `file`, `http`, `https`, `mailto`, `vscode`, `vscode-insiders`.
  `vscode://<extension>/…` calls extension URI handlers on the host. These
  need a click, and plain text is linkified without OSC 8, so filtering
  can't remove them all. Docs: treat links printed by a sandbox like links
  in an email.
- **Shell integration (OSC 633, low).** Command and environment reports
  count as trusted only with a per-terminal nonce. agentctl never forwards
  the host environment, so the guest never learns it.

### 3. Claude Code extension via `claudeProcessWrapper`: still blocked

The extension itself (a Marketplace download) was not reachable from
here. Its protocol, from `@anthropic-ai/claude-agent-sdk` 0.3.348, shows
the CLI **sends requests to the host side**: `mcp_message` (calls into any
in-process MCP server the extension registered), `hook_callback`,
`can_use_tool`, `elicitation` and user-dialog requests. A compromised
guest CLI can invoke any of the extension's in-process tools with
arguments of its choosing. Option 3 stays off until those tools are
known. To find out, on a machine with the extension: point
`claudeProcessWrapper` at a script that logs stdin and stdout and then
`exec "$@"`. The `initialize` message lists `sdkMcpServers` and hooks, and
a `tools/list` over `mcp_message` lists their tools. Repeat on every
extension release.

### 4. Overlayfs over the read-only mount: not run

Needs a VM. Only matters for non-git projects; `rsync` is the fallback.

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
