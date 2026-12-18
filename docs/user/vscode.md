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
  stop, delete, open a shell, change its network access. Expand a sandbox
  to see the folders on your machine it can use, each marked writable or
  read-only, with *Reveal in File Manager* and *Open Folder in New Window*.
- **Open This Folder in a Sandbox.** Asks for a name, a mode, an agent, an
  image, a profile, extra folders and network access, then shows what the
  sandbox will get (`create --plan`) before creating it: every host it may
  reach, grouped by what added it (the agent, a preset, the profile),
  whether the local network is blocked, and which host directories it sees
  and whether it can write to them. The image step lists common images in
  your backend's spelling (`agentctl image suggest`): Lima templates such
  as `template://ubuntu-lts`, or Incus images such as `images:ubuntu/24.04`.
  For Lima, the list is checked against the templates your Lima has, and
  your last choice comes first. *Another image…* takes any other reference.
- **Agent terminals.** In a review sandbox, *New Task* creates the branch
  `agent/<task>` in the sandbox and opens the agent's own interface in an
  editor tab, running in that task's worktree. One terminal per task; open
  as many tasks as you like in one sandbox.
- **Needs-you alerts.** When an agent asks its terminal for attention (a
  notification, or the bell) while you're looking elsewhere, VS Code shows
  a notification with *Show Agent*, and the task gets a bell and "needs
  you" in Sandbox Changes until you look at its terminal. At most one
  notification per task every 30 seconds; `agentctl.agentAlerts` turns off
  the bell or all of it. Agents differ in what they send: Claude Code
  sends one when its `preferredNotifChannel` is `iterm2` or
  `terminal_bell`, Codex with `tui.notifications` on, and
  [pi-subagents](agent-provisioning.md#pi-packages-and-pi-subagents) when
  one of its runs waits for your answer.
- **Sandbox Changes view.** Each task's commits, its changed files
  (protected paths first, marked with a shield; the others badged M, A, D
  or U as in Source Control), and the files it hasn't committed yet,
  refreshed every 15 seconds while the view is open. Click a file for a
  diff, or *Review All Changes* on a task for every file side by side.
  Each task's icon shows how far it has got (no commits, to fetch, ready
  to merge, your branch moved on, merged), and its first row, **Next:**,
  does the next step. The status bar and a badge on the agentctl icon
  count the tasks waiting to be fetched or merged. *Fetch Task Commits* copies a task's commits into your repository
  (as `refs/agentctl/<sandbox>/<task>`, without touching your files), and
  *Merge Task into Current Branch* merges them into the branch checked out in
  your workspace, on your machine. If you have committed on that branch
  since the task started, the task shows *your branch moved on* and the
  merge offers a merge commit; hover over a task for the whole path its
  commits take. See [How the branches fit together](review-mode.md#how-the-branches-fit-together).
  Uncommitted files can be accepted or discarded in the sandbox, one at a
  time or several selected at once.
- **Review notes for the agent.** In a task's diff, click **+** beside a
  line on the right-hand side (or select several lines first) and write
  what should change; files of a task's worktree opened from Sandbox Files
  take notes too. *Send Review Notes to Agent* (on a note, or right-click
  the task) writes every note on that task, with the file, line and the
  line's text, to `~/.agentctl/review-notes-<task>.md` in the sandbox, and
  types a request to read it into the agent's prompt, opening its terminal
  if need be. It doesn't press Enter: add to it or send it as it is. Notes
  live in the window until sent, and are cleared once they are.
- **The same actions everywhere.** As elsewhere in VS Code, every action
  is on the item's right-click menu as well as its icons, and in the
  Command Palette as `agentctl: …`, where it acts on what's selected in the
  agentctl views or asks which sandbox, task or files.
- **Get Started.** A walkthrough (Help → Welcome, or *Get Started* in the
  views' menus) explains the steps, with the branch diagram.

### Scratch and test-case folders

Large test cases and their outputs (a CFD case and its post-processed
results, say) usually live outside the repository. The wizard's *Folders*
step gives the sandbox:

- the **profile's folders**, checked: the default profile's own workspace
  (`~/agentctl/workspaces/<name>` at `/workspace`, writable), or the
  scratch and data folders an organisation's profile declares with
  `mounts:` (see [Profiles](profiles-and-policies.md));
- a **scratch folder** you pick, writable, for outputs you open on your
  machine (ParaView, FieldView);
- a **folder of test cases** you pick, read-only, which the agent reads
  but can't change.

A folder you pick is mounted at the same path in the sandbox as on your
machine, so a path the agent prints opens here unchanged. agentctl checks
every folder against the profile's mount policy (an organisation can
confine folders to `allowedRoots`, or forbid writable ones with
`allowWritable: false`). The extension also refuses:

- a folder that overlaps the project, which would undo review mode's
  read-only mount;
- a writable folder inside a git repository, where the sandbox could
  write hooks or configuration your git would run.

Files in a writable folder were written by the agent. Data files (VTK,
EnSight, CGNS, HDF5, CSV) are fine to open. Files that run code when
opened, such as ParaView state (`.pvsm`) and Python or shell scripts,
are worth reading first. On macOS, Lima's shared folders are slower than
the VM's own disk: for a large run, have the agent run it on the VM's disk
(`/home/<you>.linux` or `/tmp`) and copy the results into the scratch
folder.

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

### API keys and other secrets

A profile can put an agent's configuration into the sandbox, such as pi's
`~/.pi/agent/models.json`, and name the secrets it needs, such as the
model provider's API key; see
[Files and secrets](../reference/profile-schema.md#files-and-secrets). The
plan dialog lists both. After you confirm it, the wizard asks for each
secret in a password box (leave it empty to skip), before anything is
created, and gives the values to the sandbox once it runs, before the
agent terminal opens. They go to agentctl on its stdin, never as an
argument, and end up only in the sandbox, as
`~/.agentctl/secrets/<NAME>`.

- **Remember in my keychain** (off unless you pick it) keeps the value in
  VS Code's SecretStorage, which is your OS keychain, under the secret's
  name: the next sandbox that asks for the same secret offers it. *Forget
  a Secret Saved in the Keychain…* removes it again.
- **Set Secret…** on a running sandbox (right-click, or the key icon on a
  sandbox whose profile declares secrets) sets or replaces one later. It
  shows which are set, never their values.

The agent can read its secrets: that's what they're for. Use a key that is
yours, revocable and budgeted, not a shared one.

### On-premise models

The wizard asks for the agent after the profile. A profile that keeps
code to on-premise models (`agents.allowed`, see
[On-Premise Models](on-premise-models.md)) offers only its agents, and
the plan dialog shows the hosts it denies and any it left out. When the
profile names a model endpoint, the models are fetched as soon as its key
is set; *Refresh Models* (right-click a running sandbox, or its sparkle
icon) fetches them again after the endpoint changes.

### Sandbox Files

The **Sandbox Files** view shows the files inside each running sandbox as
an expandable tree, the way the Explorer shows yours:

- each review task's worktree (what the agent is working on),
- the folders the sandbox has from this machine, such as `/workspace`,
- the sandbox user's home folder.

Click a file to open it in an ordinary editor tab. Saving writes it in
the sandbox, as the sandbox user: in review mode your edits come out like
the agent's, by committing in the worktree and fetching. Open editors
reload when the agent changes the file (VS Code checks the visible ones
every few seconds); if you have unsaved edits, VS Code asks before saving
over the sandbox's version. Create, rename and delete files from the
sandbox's terminal: the view doesn't do those.

**Search in Sandbox…** (the magnifier on a folder, or in the view's title
bar) searches the files under a folder and lists the matches; pick one to
open the file at that line. It is case-insensitive unless the text has a
capital letter; start it with `re:` for a regular expression. In a git
worktree it skips ignored files.

The sandbox's files are not a workspace folder, on purpose: VS Code would
then apply their `.vscode/settings.json` and `tasks.json`, which the agent
can write. That is also why the Explorer, the Search view and `Ctrl+P`
don't include them: those work on workspace folders only.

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

It needs an `agentctl` with JSON schema 1 (`agentctl version --output json`),
built from the same commit as the extension or later. When it starts, the
extension asks agentctl which features it has; if agentctl is older, a
warning names what won't work (for instance sending review notes) until
you update it and reload the window.
Set `agentctl.path` in your **user** settings if `agentctl` isn't on `PATH`.

## Settings

| Setting | Default | |
|---|---|---|
| `agentctl.path` | `agentctl` | The binary: a name on `PATH` or an absolute path |
| `agentctl.provider` | (agentctl's own config) | Passed as `--provider` |
| `agentctl.defaultImage` | (asked, from a list) | Image for new sandboxes; set it to skip the image step |
| `agentctl.allow` | none | Allow entries offered for every new sandbox, e.g. `["10.1.2.3:8000", "inference.corp.example.com:443"]` |
| `agentctl.allowPresets` | none | Presets offered for every new sandbox, e.g. `["apt", "pypi"]` |
| `agentctl.agentCommands` | `claude`, `codex`, … | The command an agent terminal runs, per agent, as an argument list |
| `agentctl.agentAlerts` | `all` | Agent notifications to show: `all`, `messages` (not the bell) or `off` |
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
- **Review notes only go in.** They are written to a file in the sandbox
  and typed into the agent's prompt; nothing comes back out that way.
- **An agent's alert is only a message.** Its notifications reach VS Code
  through a file agentctl writes, cut short, cleaned and rate-limited; the
  extension shows the text and does nothing else with it.
- **Sandbox files are read through agentctl, as the sandbox user.** The
  Sandbox Files view runs `agentctl files`, which reaches what the agent
  reaches and nothing on your machine; the files are never a workspace
  folder, so their editor settings and tasks don't apply.
- **Sandbox text is shown as text.** Task names, commit subjects and file
  paths have control and bidirectional-override characters replaced before
  they're shown.
- **Restricted Mode.** In an untrusted workspace you can list, start, stop
  and open sandboxes, but not create one for the folder or fetch, merge or
  accept changes into it: those run git there, and a repository can
  configure git to run commands.
- **Secrets stay out of argv, logs and settings.** A secret goes to
  agentctl over stdin; it's stored on your machine only if you tick
  *Remember*, and then only in the OS keychain.
- **No `sudo`.** Setting up Incus or Lima is left to you; *Set Up agentctl*
  opens the [installation guide](installation.md).

## Limits

- The agent's interface is its terminal UI; a chat panel is later work.
- Windows: agentctl's Hyper-V backend isn't implemented, and without a pty
  to filter through, agent terminals there get no terminal of their own.
- The extension's tests cover its agentctl client, its parsing of every
  JSON document against what the CLI really prints, its display logic, and
  that every command is declared, registered and on a right-click menu.
  Tests that drive it inside a running VS Code don't exist yet.
