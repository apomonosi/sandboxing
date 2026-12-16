# VS Code Extension

The extension in [`editors/vscode/`](https://github.com/apomonosi/sandboxing/tree/main/editors/vscode)
runs agentctl for you from VS Code: create a sandbox for the open folder,
talk to the agent in an editor tab, and review what it commits as diffs.
It is a front end to the `agentctl` CLI and adds no access of its own: every
action is an `agentctl` command, and what agentctl refuses, the extension
can't do either.

## What it does

- **Sandboxes view.** Every sandbox `agentctl list` shows, with its status,
  [mode](cli-reference.md#agentctl-list-alias-ls-agentctl-status-name)
  (`review`, `live`, `isolated`) and network confinement result. Start,
  stop, delete, open a shell, change its network access.
- **Open This Folder in a Sandbox.** Asks for a name, a mode, an agent, an
  image, a profile and network access, then shows what the sandbox will get (`create --plan`) before
  creating it: every host it may reach, grouped by what added it (the
  agent, a preset, the profile), whether the local network is blocked, and
  which host directories it sees and whether it can write to them.
- **Agent terminals.** In a review sandbox, *New Task* creates the branch
  `agent/<task>` in the sandbox and opens the agent's own interface in an
  editor tab, running in that task's worktree. One terminal per task; open
  as many tasks as you like in one sandbox.
- **Sandbox Changes view.** Each task's commits, its changed files
  (protected paths first, marked), and the files it hasn't committed yet,
  refreshed every 15 seconds while the view is open. Click a file for a
  diff. *Fetch Branch* copies a task's commits into your repository
  (as `refs/agentctl/<sandbox>/<task>`, without touching your files), and
  *Merge into Current Branch* merges them into the branch checked out in
  your workspace, on your machine. If you have committed on that branch
  since the task started, the task shows *your branch moved on* and the
  merge offers a merge commit; hover over a task for the whole path its
  commits take. See [How the branches fit together](review-mode.md#how-the-branches-fit-together).
  Uncommitted files can be accepted one by one or discarded in the sandbox.

### Network access

A sandbox's allowlist is set when it's created, and can be changed later
with *Edit Network Access…* on the sandbox (right-click in the Sandboxes
view): checked entries stay or are added, unchecked ones are revoked, and
a dialog shows the change before it's applied. It applies to the running
sandbox from its next connection (`agentctl network`, see the
[CLI reference](cli-reference.md#network)). The wizard's *Network access*
step offers:

- **Presets:** `apt`, `pypi`, `npm`, `github` and the other built-in groups
  (`agentctl profile presets`). The chosen agent's own hosts are added
  without asking.
- **Hosts:** anything `--allow` takes: `host`, `host:443`,
  `https://pypi.corp.example.com`, `10.1.2.3:8000`. Separate entries with
  spaces.
- **A server on your network, by name** (`--allow-lan-host`),
  `host:port`.
- **Whole local network** (`--allow-lan`), off by default.

For an internal service such as an inference endpoint:

- If its hostname resolves to a public address, add the hostname.
- If it's on your local network and must be called by name (most HTTPS
  servers: the certificate names it), use **Add a server on your network,
  by name** with `host:port` (`llm.corp.example:443`). The address the
  name resolves to gets through the LAN block on that port, and the rest
  of the LAN stays blocked. Use it for names on DNS you trust: whoever
  controls the name decides which LAN host that is.
- If it's on your local network and can be called by address, add its
  **IP address with ports** (`10.1.2.3:8000`). That one address gets
  through the LAN block, and the rest of the LAN stays blocked. A LAN
  address without ports is refused.
- Only if neither works, allow the whole local network, which opens every
  private address on every port.

Entries you use everywhere go in the `agentctl.allow` and
`agentctl.allowPresets` user settings, and are offered for every new
sandbox; the extension also remembers each folder's last choice. An
organisation can ship a profile with its internal hosts already allowed
and choose it in the wizard's *Profile* step. Check the plan dialog before
you confirm: it lists every reachable host and what added it.

Review mode is the default and the one to use: see [Review Mode](review-mode.md)
for how it works underneath.

## Installing

The extension isn't on the Marketplace yet. Build it from the repository,
in `editors/vscode`:

```bash
cd editors/vscode
```

```bash
npm ci && npx @vscode/vsce package
```

```bash
code --install-extension agentctl-*.vsix
```

It needs an `agentctl` with JSON schema 1 (`agentctl version --output json`).
Set `agentctl.path` in your **user** settings if `agentctl` isn't on `PATH`.

## Settings

| Setting | Default | |
|---|---|---|
| `agentctl.path` | `agentctl` | The binary: a name on `PATH` or an absolute path |
| `agentctl.provider` | (agentctl's own config) | Passed as `--provider` |
| `agentctl.defaultImage` | (asked) | Image for new sandboxes |
| `agentctl.allow` | none | Allow entries offered for every new sandbox, e.g. `["10.1.2.3:8000", "inference.corp.example.com:443"]` |
| `agentctl.allowPresets` | none | Presets offered for every new sandbox, e.g. `["apt", "pypi"]` |
| `agentctl.agentCommands` | `claude`, `codex`, … | The command an agent terminal runs, per agent, as an argument list |
| `agentctl.refreshSeconds` | `15` | Sandbox Changes refresh interval; `0` for manual |

All of them are read from user settings only. A value in a workspace's
`.vscode/settings.json` is ignored: a repository you cloned must not choose
which binary the extension runs, or what runs in an agent terminal.

## Security

The extension is designed so that installing it doesn't widen what a
sandbox can do.

- **Nothing runs in the sandbox but the agent.** No VS Code server, no
  extensions in the guest. VS Code treats a remote extension host and the
  local window as one trust boundary, so a guest-side server would give the
  sandbox a way into your machine.
- **Review mode keeps your files read-only.** The agent's commits come out
  as a git bundle that agentctl checks object by object, and reach your
  branch only when you merge. Protected paths (git configuration and hooks,
  CI, editor settings, `.envrc`) need a second confirmation, in the
  extension and in the CLI.
- **Arguments, never command lines.** Every call is an argument list with
  no shell, and every name or path that came from the sandbox goes after
  `--`, so a file the agent named `--allow-protected` is a file name.
- **Terminal output is filtered.** Agent terminals and shells go through
  agentctl's [escape-sequence filter](../admin/security-model.md#terminal-output):
  the sandbox can't read or write your clipboard through VS Code's
  terminal. Treat links it prints like links in an email.
- **Sandbox text is shown as text.** Task names, commit subjects and file
  paths have control and bidirectional-override characters replaced before
  they're shown.
- **Restricted Mode.** In an untrusted workspace you can list, start, stop
  and open sandboxes, but not create one for the folder or fetch, merge or
  accept changes into it: those run git there, and a repository can
  configure git to run commands.
- **No `sudo`.** Setting up Incus or Lima is left to you; *Set Up agentctl*
  opens the [installation guide](installation.md).

## Limits

- The agent's interface is its terminal UI; a chat panel is later work.
- Windows: agentctl's Hyper-V backend isn't implemented, and without a pty
  to filter through, agent terminals there get no terminal of their own.
- The extension's tests cover its agentctl client, its parsing of every
  JSON document against what the CLI really prints, and its display logic.
  Tests that drive it inside a running VS Code don't exist yet.
