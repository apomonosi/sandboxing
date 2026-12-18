# CLI Reference

## Exit codes

Every `agentctl` command uses the same exit code convention, so scripts and
CI can branch on it instead of parsing text:

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Generic runtime error |
| `2` | Capability gap: the feature is **not available** or **under development** on the active provider |
| `3` | A **manual workaround** exists but wasn't applied (re-run with `--force-partial` after applying it, or apply it and re-run) |

Pass `--output=json` on any command to get machine-readable output, including
structured capability-gate outcomes (`status`, `feature`, `message`, `plan`,
`tracking_url`) instead of the human-readable text.

## Global flags

| Flag | Purpose |
|---|---|
| `--provider <name>` | Override the configured provider for this invocation |
| `--output <table\|json>` | Output format (default `table`) |
| `--profile-dir <path>` | Override the configured org-distributed profile directory |
| `--force-partial` | Proceed past a `ManualWorkaround` capability gap, accepting reduced protection |
| `--preview` / `--dry-run` | Print the backend command(s) this would run, instead of running them — see [Preview Mode](preview-mode.md) |

## Lifecycle

### `agentctl create <name>`

Creates an instance without starting it.

| Flag | Purpose |
|---|---|
| `--image <ref>` | Image reference (mutually exclusive with `--spec`) |
| `--spec <file>` | Path to a Spec YAML document (see [Profile Schema](../reference/profile-schema.md)) |
| `--profile <name>` | Named profile to apply (repeatable) |
| `--allow <entry>` | Egress allowlist entry: `host[:port,port]`, `*.domain[:ports]`, an IP address (`[v6]:port` with brackets), or an `http(s)://` URL, which allows its host on its port. One entry per flag (repeatable); hosts only, not URL paths. An IP address in a private range with ports set is permitted even under `--deny-lan` — see [Egress allowlist](profiles-and-policies.md#egress-allowlist) |
| `--allow-preset <name>` | Allow a built-in group of hosts: package sources and git hosts (`apt`, `apk`, `pypi`, `npm`, `github`, `gitlab`) or a coding agent's (`claude`, `codex`, `cursor`, `gemini`, `opencode`, `pi`, the same hosts `--agent` allows). Repeatable or comma-separated — see [Allowing package sources and git hosts](profiles-and-policies.md#allowing-package-sources-and-git-hosts) |
| `--allow-file <path>` | Add the entries of an [allow file](profiles-and-policies.md#allow-files), one `--allow` entry per line (repeatable) |
| `--deny-lan` / `--allow-lan` | Block (default) or allow LAN egress |
| `--allow-lan-host <host:port>` | Let one server on your local network be reached by name: the LAN address the name resolves to is reachable on those ports while the rest of the LAN stays blocked. Ports required, no wildcards. Repeatable — see [Egress allowlist](profiles-and-policies.md#egress-allowlist) |
| `--no-network-policy` | Apply no network ACL at all (unrestricted egress) — an explicit, loudly-warned escape hatch for debugging a sandbox that has locked itself out; see [Troubleshooting](troubleshooting.md#nothing-in-the-sandbox-can-reach-the-network--curl-fails-during-an-agent-install) |
| `--port <host:guest[/proto]>` | Publish a port (repeatable) |
| `--mount <hostPath[:guestPath][:w\|:ro]>` | Expose a host directory, read-only unless `:w` (repeatable) |
| `--mount-only <spec>` | Like `--mount`, but replaces the profile's mounts instead of adding to them |
| `--mount-none` | Expose no host directories at all |
| `--mount-writable` | Make every mount writable (never the review mount) |
| `--mount-review <dir>` | Review mode: mount this git project read-only; the sandbox works on its own clone and you bring its commits out with `agentctl changes` — see [Review Mode](review-mode.md) |
| `--cpu-cores`, `--memory`, `--disk-size` | Resource overrides |
| `--agent <name>` | Just-in-time install a coding agent (`claude`, `codex`, `cursor`, `gemini`, `opencode`, `pi`) — implies `start`; see [Agent Provisioning](agent-provisioning.md) |
| `--plan` | Print the policy the sandbox would get and create nothing: its mode, every egress allowlist entry with where it came from (`allow`, `preset:<name>`, `agent:<name>`), LAN access, published ports, mounts and packages. With `--output json`, a document with `schemaVersion` |
| `--package <name>` | Install a tool into the guest during create, before any `--agent` install (repeatable). Portable names — run `agentctl profile packages` for the table. Requesting packages defers the network ACL until after they're installed; see [Packages](../reference/profile-schema.md#packages) |

Supports `--preview`/`--dry-run` (see [Preview Mode](preview-mode.md)); with
`--agent` set, preview only shows the `create` command itself — the implied
`start` and the install step aren't previewed and don't run under
`--preview` either, since preview returns before `create` actually executes.

### `agentctl start <name>`

Starts a stopped instance, and is also where a sandbox is rebound to a
different project — mounts are a per-boot property.

| Flag | Purpose |
|---|---|
| `--mount`, `--mount-only`, `--mount-none`, `--mount-writable`, `--mount-review` | Same as on `create`; rebinds the instance's host directories for this boot onward |
| `--profile <name>` | Named profile whose `mountPolicy` constrains `--mount` (repeatable) |

Mounts are **sticky**: passing no mount flag reuses whatever was applied last,
rather than resetting the instance to its profile's defaults. The active set is
printed on every start. On Lima under macOS, the next line reports the
start-time network confinement check (`network confinement verified` or `not
verified`); `create --agent` prints the same line when it starts the instance. See
[Host filesystem access](profiles-and-policies.md#host-filesystem-access).

### `agentctl stop <name> [--force] [--timeout <secs>]` / `agentctl delete <name> [--force]`

Standard lifecycle transitions. Both support `--preview`/`--dry-run`, as does
`start`.

### `agentctl list` (alias `ls`) / `agentctl status <name>`

Show instances. `status` shows one instance's detail (IPs, image, profiles,
created time, and — on Lima under macOS, for a running instance agentctl
started confined — the result of the start-time network confinement check:
`verified` or `unverified`; also `confinement` under `--output json`).
Both also show the sandbox's **mode**: `review` (a project mounted read-only for
review; other folders, such as a writable scratch folder, may sit beside
it), `live` (no project under review, at least one writable mount) or
`isolated`; under `--output json`, `mode` and, for a review sandbox,
`reviewProject`.

### `agentctl version`

Prints agentctl's version. With `--output json`, also `jsonSchema`: the
version of every `--output json` document taken together (`list`,
`status`, `create --plan`, `changes list`, `network`). It goes up only when a field
changes meaning or is removed; new fields don't change it. The VS Code
extension refuses to work with an agentctl whose `jsonSchema` it doesn't
know.

The JSON also lists `features`: what this agentctl can do that older ones
couldn't (`network`, `files`, `files-home`, `exec-notify-file`, ...), and
`commit`, the git commit it was built from. The VS Code extension checks
`features` when it starts and names what won't work with an older
agentctl.

## Network

### `agentctl network show <name>` / `network allow <name> [<entry>...]` / `network revoke <name> [<entry>...]`

See and change which hosts a sandbox may reach after it was created.
`allow` takes the same entries as `create --allow` (`host`, `host:443`, an
IP address with ports, an `http(s)://` URL), plus `--allow-file`,
`--allow-preset`, `--allow-lan-host` (a LAN server by name, `host:port`)
and `--lan`. `revoke` removes entries: one with ports
removes exactly that rule, one without removes every rule for that host,
`--allow-preset` removes a preset's hosts and `--lan` blocks the local
network again.

```bash
agentctl network allow demo 10.1.2.3:8000 --allow-preset=apt --allow-preset=pypi
```

The change applies to a running sandbox from its next connection, with
nothing restarted: on Incus a new ACL is built in full and swapped onto
the instance's NIC before the old one is deleted, so the sandbox is never
without one; on Lima the egress proxy reads its new policy file. Only the
allowlist and LAN access change; published ports and DNS stay as created.
A sandbox created with `--no-network-policy`, or by an agentctl from
before this command existed, has no recorded policy to change: recreate
it. Under `--output json` each subcommand prints the sandbox's policy
(`schemaVersion`, `denyLAN`, `allow`, `ports`) and, for `allow` and
`revoke`, `added` or `removed`. `--preview` shows the result without
applying it.

## Secrets

### `agentctl secret`

`agentctl secret set <name> <NAME>` / `secret list <name>` /
`secret delete <name> <NAME>`

Give a sandbox the secrets its profiles declare (`spec.secrets`, see
[Files and secrets](../reference/profile-schema.md#files-and-secrets)),
such as the API key of a model provider. `set` reads the value from
stdin, without echo when stdin is a terminal, and never from the command
line, so it stays out of your shell history and the process list; one
trailing newline is dropped. It writes the value into the running sandbox
as `~/.agentctl/secrets/<NAME>` (directory 0700, file 0600). Nothing is
kept on the host.

```bash
agentctl secret set demo LITELLM_API_KEY          # prompts, no echo
pbpaste | agentctl secret set demo LITELLM_API_KEY
```

The sandbox must be running. A name its profiles don't declare is set all
the same, with a note. `list` shows each declared secret and, when the
sandbox is running, whether it is set; never a value. Under
`--output json`: `schemaVersion`, `sandbox`, `running` and `secrets`
(`name`, `description`, `declared`, `set`; `set` is absent when the
sandbox isn't running). `status --output json` also names the declared
secrets, under `secrets`.

## Models

### `agentctl models sync <name>`

Writes the coding harnesses' model configuration in a running sandbox for
the model endpoints its profiles name (`spec.modelProviders`). The model
list is asked from the endpoint inside the sandbox, with the key from
`agentctl secret set`; pi's `~/.pi/agent/models.json`, opencode's
`~/.config/opencode/opencode.json` and agentctl's own
`~/.agentctl/models.json` are written, keeping whatever else they hold.
It runs by itself at the first start and when a provider's key is set.
Under `--output json`: `schemaVersion`, `sandbox`, `providers` (`id`,
`baseUrl`, `discover`, `discovered`, `note`, `models`) and `files`
(`path`, `harness`, `written`, `note`). See
[On-Premise Models](on-premise-models.md).

## Interactive access

### `agentctl shell <name> [--root] [--workdir <dir>]`

Opens an interactive session, as the instance's provisioned non-root user by
default (see [Profiles & Policies](profiles-and-policies.md#default-non-root-user)).
Pass `--root` for a root shell instead. (`login` also works, as a hidden
alias, for anyone used to that verb from an earlier design — but `shell` is
the documented name, since "login" implies credential auth against a remote
account, which this isn't.) `--workdir` starts the shell in an absolute
guest directory instead of the home directory; on Lima it can't be combined
with `--root`, whose `sudo -i` login shell always starts in `/root`. What
the shell prints is filtered as for `exec`, below. Supports `--preview`/`--dry-run`.

### `agentctl exec <name> -- <command...>` / `agentctl exec --root <name> -- <command...>`

Runs one command and exits with its exit code, as the provisioned non-root
user by default. **`--root` must come before `<name>`**, not after — `exec`
turns off flag/positional interleaving past the first positional argument
so that flags meant for the *inner* command (e.g. `exec demo -- ls --root`)
are never mistaken for agentctl's own. Supports `--preview`/`--dry-run`.

| Flag | Purpose |
|---|---|
| `--workdir <dir>` | Run in this absolute guest directory instead of the home directory. A directory that doesn't exist fails the command rather than running it elsewhere |
| `-t`, `--tty` | Always give the command a terminal, for a full-screen program |
| `-T`, `--no-tty` | Never give it one, so its output arrives byte for byte (a terminal rewrites line endings) |
| `--notify-file <file>` | Append the notifications the command's terminal output asks for (a bell, `OSC 9`, `99` or `777`, or an `OSC 7501` status record that says it is blocked on you) to this host file, one JSON line each: `{"time", "kind", "text"}`. Only output that goes to a terminal is read |

With neither `-t` nor `-T`, the command gets a terminal when agentctl's
input and output are both terminals. `-t` needs agentctl's output to be a
terminal, and is an error otherwise rather than being silently ignored.

**What the sandbox prints is filtered** whenever it goes to a terminal, for
`shell` and for `exec`. Terminals act on some escape sequences in their
output: VS Code's integrated terminal reads and writes the system clipboard
on an `OSC 52` sequence, with no setting to turn it off. agentctl drops
every `OSC` sequence except window titles, colour settings, `http(s)`
hyperlinks and progress reports, and every `DCS`, `APC`, `PM` and `SOS`
sequence (which takes in tmux passthrough, sixel and inline images).
Colours, cursor movement and full-screen programs are unaffected. To do
this for an interactive command agentctl gives the backend a pty of its
own and copies between it and your terminal, so window resizes still reach
the sandbox. Output redirected to a file or a pipe isn't touched. See
[Terminal output](../admin/security-model.md#terminal-output). (On Windows,
where there's no pty to put in between, a command whose output goes to a
terminal gets no terminal of its own.)

### `agentctl view <name> [--read-only]`

Opens a console/display viewer. See [Viewing a Sandbox](view-and-console.md)
for why this never does raw X11 forwarding. Supports `--preview`/`--dry-run`.

### `agentctl files ls|stat|cat|write|grep <name> <path>`

Look at and edit files inside a running sandbox, as the sandbox user: the
files the agent sees, nothing on this machine. Paths are absolute paths in
the sandbox; `ls` and `grep` also take `~` for the sandbox user's home.
The VS Code extension's Sandbox Files view is built on these.

| Command | Does |
|---|---|
| `files ls <name> <folder>` | List a folder: name, type (`file`, `dir`, `link-file`, `link-dir`, `other`), size, modification time. |
| `files stat <name> <path>` | Say what is at a path, or that nothing is. |
| `files cat <name> <file>` | Print a file (at most 32 MiB). On a terminal, control characters are escaped. |
| `files write [--new] <name> <file>` | Write stdin to a file, in place (its mode is kept), or as a new file in an existing folder; `--new` refuses to replace one. `~/` is the sandbox user's home. |
| `files grep [--regex] [-i] <name> <folder> <text>` | Search the files under a folder: `git grep` in a git worktree (tracked and untracked files, not ignored ones), `grep -r` elsewhere. Binary files are skipped; at most 1000 matches. |

With `--output json`, `ls`, `stat` and `grep` print one document each
(`schemaVersion` 1).

## Review mode

See [Review Mode](review-mode.md) for the workflow and what each step
checks.

### `agentctl task new <name> <task> [--from <branch>]` / `task list <name>` / `task delete <name> <task> [--force]`

Manage a review sandbox's tasks: each is a branch `agent/<task>` in its own
worktree. `new` starts from the host repository's `HEAD`, or `--from` a
branch or tag in it. `delete` refuses a task with uncommitted changes or
commits that haven't been fetched, unless `--force`.

### `agentctl changes list|diff|show|fetch|merge|apply|discard`

| Command | Purpose |
|---|---|
| `changes list <name> [<task>]` | Each task's commits, changed files and uncommitted files, with protected paths marked |
| `changes diff <name> <task> [--uncommitted] [<path>...]` | A task's diff from its base, or its uncommitted changes |
| `changes show <name> <task> <path> [--base\|--uncommitted]` | One file as of the task's last commit, as of the commit it started from (`--base`), or in its worktree |
| `changes fetch <name> <task>` | Import the task's commits as `refs/agentctl/<name>/<task>`, checking every object |
| `changes merge <name> <task> [--merge-commit] [--allow-protected]` | Merge the fetched task into the current branch, fast-forward only unless `--merge-commit` |
| `changes apply <name> <task> <path>... [--allow-protected]` | Copy uncommitted files out of the task's worktree |
| `changes discard <name> <task> [<path>...]` | Throw away uncommitted changes in the sandbox |

`list`, `fetch`, `merge` and `apply` flag the built-in protected paths,
those of the profiles the sandbox was created with, and those of the
profiles named with `--profile` (default: the default profile).

## Images

### `agentctl image pull <ref>` / `agentctl image build <output-name> --base <ref> [--package <name>]...`

Pull a pre-baked image, or build one just-in-time from a base image plus a
cloud-init package list. `pull` supports `--preview`/`--dry-run`.

`image build --package` and `create --package` are different mechanisms
with the same spelling, and which one you want depends on how often you'll
use the result. `image build` bakes packages into a reusable image via
cloud-init — pay the install cost once, then every `create` from that image
starts with the tools already there. `create --package` installs into one
sandbox at create time, against whatever base image you named. `image
build` takes literal distro package names; `create --package` takes the
portable names below.

### `agentctl image suggest`

List common images for the active backend, in the spelling it takes:
Incus takes remote images (`images:ubuntu/24.04`), Lima takes templates
(`template://ubuntu-lts`). With Lima, the list is checked against the
templates the installed Lima ships (`limactl create --list-templates`),
and its other Linux templates are listed after the common ones. Any other
reference the backend accepts still works with `create --image`.
`--output json` gives `{schemaVersion, provider, images: [{ref, label,
description, recommended, source}], note}`; the VS Code extension's image
step reads it.

## Profiles

### `agentctl profile list` / `agentctl profile show <name>` / `agentctl profile set <name>`

List available profiles (built-in `default` and `gui` plus any file-based
ones), print one's resolved contents, or set the default profile applied
when `create` is given no `--profile`/`--spec` (unset, it's the built-in
`default`). The retired built-ins `terminal` and `strict` still load, as
`default`, with a note.

### `agentctl profile packages`

Prints the tool names usable in a profile's `packages:` list (and with
`create --package`), alongside the real package each one installs under
apt, dnf and apk. Supports `--json`.

A name not in this table is passed to the guest's package manager verbatim
— useful when you know your guest, but it ties the profile to one
distribution.

### `agentctl profile presets`

List the built-in allow presets (`--allow-preset`, `allowPresets`) with the
exact hosts and ports each one allows.

## Configuration

### `agentctl config set <key>=<value>` / `agentctl config get [key]`

Keys: `provider`, `profileDir`, `defaultProfile`.

## Logs

### `agentctl logs <name> [--network] [--exec] [--follow]`

Shows audit-relevant activity. Structured, correlated observability
(eBPF/ETW-based) is a larger, separate effort not built yet — this command
currently surfaces whatever the active provider natively exposes, which for
this milestone is nothing (`UnderDevelopment` on every provider). See
[Security & Threat Model](../admin/security-model.md).
