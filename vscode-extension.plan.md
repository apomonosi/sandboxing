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

### Review mode (default)

The project is mounted **read-only** at the **same path** in the guest as
on the host. A `guestPath` left out already defaults to the canonical host
path in `internal/profile/mount.go`, so paths in the agent's output, error
messages and diffs match the editor's. Inside the guest an overlayfs
(lower = the read-only mount, upper = guest-local disk) is mounted over
that path. The agent sees an ordinary writable checkout, but its writes
land on guest disk.

The extension shows those writes as they happen in a **Sandbox Changes**
view, a source-control-style list fed by `agentctl changes`. Each file
opens in VS Code's diff editor (host file vs. sandbox version, served by a
read-only virtual document provider). The user accepts or rejects per file
(per hunk later). Accepting runs `agentctl changes apply`, which writes on
the host with these checks:

- the target resolves (symlinks included) inside the mounted root;
- regular files only: no symlinks, devices or FIFOs created, no mode bits
  beyond `0644`/`0755`;
- **protected paths** (`.git/`, `.vscode/`, `.devcontainer/`, `.envrc`,
  `*.code-workspace`, plus a profile-configurable list) are never applied
  in bulk. Each needs its own explicit confirmation that shows the
  content.

The guest-side `.git` lives in the overlay too, so the agent can commit
freely. Those commits stay in the guest; the host repository receives
only the accepted working-tree files.

This is **stricter than today's writable-mount workflow**: every host write
is an explicit, reviewed act. It is also the closest match to what users
like about Copilot/Claude Code in VS Code, where edits show up as diffs to
accept.

If overlayfs doesn't work on a backend's mount type (Phase 0 spike), the
fallback is a copy into guest disk at session start (`rsync` from the
read-only mount). Same UX, more disk use, and changes made on the host
afterwards don't show up in the guest.

### Live mode (opt-in, loud)

Today's writable mount, for users who want the agent editing the files
open in their editor. The extension only enables it after a confirmation
that names the risk above. It refuses while the window is a trusted
workspace unless the user ticks a per-sandbox "I understand" checkbox. The
status bar then shows the mode permanently. The extension doesn't
add any guarding here beyond what agentctl does: Live mode is the existing
writable mount, chosen on purpose.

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
| Host files visible to guest | named mounts, writable if asked | project read-only at its host path | Narrower than the writable mount most users would use today. |
| Guest writes to host | writable mount, any time | only files the user accepts, via `agentctl changes apply`, protected paths confirmed one by one | New, narrow, and gated. Live mode keeps today's behaviour, opt-in. |
| Guest → host channels | `exec`/`shell` stdio | same, read by an extension that treats it as data | No SSH, no VS Code server, no port/socket forwards, no auth forwarding. |
| Host network | none for agentctl | extension may download the agentctl release binary (github.com) on the host | Host-side only; checksum + signature verified (Phase 3). |
| Host env/credentials into guest | none | none: the wrapper and terminals don't forward host env | API keys stay a separate, unbuilt feature (`agent-provisioning.md`). |

## Phases

### Phase 0 — spikes (throwaway branches, results recorded here)

1. **Overlay over the read-only mount** on Incus (virtiofs, and its 9p
   fallback) and Lima (virtiofs on `vz`, reverse-sshfs/9p on QEMU): does
   overlayfs accept it as a lower dir, and does it see host changes? If
   not, use the copy-in fallback.
2. **VS Code terminal and untrusted escape sequences:** OSC 52, OSC 8
   with `command:`/`file:` targets, OSC 633/133. Write down what reaches
   the host.
3. **`claudeCode.claudeProcessWrapper` audit:** does it work end to end
   through `agentctl exec`? Which control/MCP requests does the extension
   serve to the CLI, and can the IDE tools be turned off? Verdict: enable,
   enable with tools off, or drop option 3.

### Phase 1 — agentctl CLI (useful on its own, Go, unit-testable here)

- `exec --workdir <guest dir>` and `exec -t/--tty` (Incus `--cwd`/`-t`,
  `limactl shell --workdir`), with `--preview` support.
- `--mount-review <dir>` on `create`/`start`: read-only same-path mount
  plus the guest overlay; recorded so `status` shows "review" mounts.
- `agentctl changes <name> [--json]` (list changed/added/deleted files with
  hashes), `changes diff <name> [path]`,
  `changes apply <name> <path>... [--allow-protected]`,
  `changes discard <name> [path]`. Containment, file-type and
  protected-path checks live here, not in the extension, so CLI users get
  them too.
- A documented, versioned JSON schema for `list`, `status` and `changes`
  (the extension's only API).
- **Docs fix, independent of the plugin:** add the writable-mount
  host-tool risk (`core.fsmonitor`, hooks, `.vscode`, direnv) to
  `security-model.md` and `profiles-and-policies.md`.

### Phase 2 — the extension (`editors/vscode/`, TypeScript)

- **Sandboxes view:** list/status, start/stop/delete, confinement
  verdict, active mounts and mode, all from `--output json`.
- **"Open this folder in a sandbox":** a create wizard that shows the
  resolved policy (allowlist with presets expanded, mounts, mode) before
  running `create`, plus a "what this adds" line for every `--agent` or
  preset.
- **Agent terminal** (option 1) and a **Sandbox Changes** view with diff
  and accept/reject (Review mode).
- **Hardening of the extension itself:**
  - `agentctl.path` and every security-relevant setting read only from
    user/machine scope, never workspace scope. Otherwise a cloned repo's
    `.vscode/settings.json` could point the extension at its own binary.
  - Declared `untrustedWorkspaces: limited`, so it works in Restricted
    Mode.
  - Never runs `sudo`. Provider setup (Incus/Lima) is a walkthrough that
    shows the commands.
  - Exec arguments passed as argv, never through a shell.
- Tests: unit tests for the JSON client and protected-path UI logic;
  `@vscode/test-electron` against the `fake` provider.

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

## Open questions

1. Is Review mode's "guest commits stay in the guest" acceptable, or do
   users need the agent's commits brought out (`git bundle` + reviewed
   fetch on the host, never a writable `.git`)?
2. Protected-path list: built in plus a profile field
   (`mountPolicy.protectedPaths`)? Should an org profile be able to forbid
   Live mode?
3. Where does the extension live: in this repo (`editors/vscode/`, shared
   CI and versioning) or a separate repo?
4. Should agentctl detect and warn about an existing writable mount whose
   `.git/config` carries `core.fsmonitor`/`hooksPath`, as a cheap guard for
   Live mode and plain CLI users?
