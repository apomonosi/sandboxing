# Security & Threat Model

## What agentctl defends against

Two distinct threats, both taken seriously:

1. **Host escape.** The agent (or something it's tricked into running)
   breaking out of its sandbox onto the machine running it. This is the
   threat most "run an agent safely" tooling focuses on, and it's why
   `agentctl` uses real hardware-virtualized isolation (Incus VMs — not
   containers, not gVisor-style syscall interception) rather than a weaker
   boundary.
2. **Lateral movement against the local network.** The agent attacking other
   devices on the same network as the machine it's running on — printers,
   NAS boxes, internal admin panels, coworkers' laptops. Multiple sources in
   this space converge on the same point: **isolation alone doesn't stop
   this.** Two sandboxes sharing no kernel is great against kernel exploits,
   but if the sandbox has network reach, a compromised agent can still scan
   or attack other hosts on the LAN unless egress is locked down
   independently of the isolation layer itself.

That second threat is why `agentctl` treats network policy as a first-class,
independently capability-gated concern (`ApplyNetworkPolicy` is its own
`Provider` method, not folded into `Create`), and why the defaults are:

## Default-deny egress, LAN blocked by default

- **`--deny-lan` defaults to on.** Every sandbox blocks egress to
  RFC1918 (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`) and link-local
  (`169.254.0.0/16`) ranges unless explicitly opted out (`--allow-lan`).
  Opting out opens the whole LAN — every private address, on any port, on
  both backends — not just allowlisted hosts on it, so it should be a
  deliberate, reviewed decision — see
  [Distributing Profiles Org-Wide](distributing-profiles.md).
- **Two narrow LAN exceptions, both with ports.** Under deny-LAN, a rule
  that is a private IP address with its ports opens that address on those
  ports. A rule marked `lan: true` (`--allow-lan-host`) that is an exact
  hostname with its ports opens whatever private address the name
  resolves to, on those ports. The second trusts the name's DNS: whoever
  controls the record chooses which LAN host is reached, on those ports.
  It is therefore opt-in per rule. A plain hostname rule never reaches the
  LAN, so a poisoned or rebound public name (a preset's `pypi.org`, say)
  still can't. Neither exception covers wildcards, rules without ports,
  link-local addresses (cloud metadata) or loopback. A profile can carry
  `lan: true` rules, so review profiles for them as you would for
  `denyLAN: false`.
- **Internet egress is default-deny with an explicit allowlist.** A sandbox
  can only reach domains listed in `--allow`/a profile's `allow` entries
  (or added by an allow preset, an allow file, or `--agent`);
  everything else is rejected.
- **How domain-based allow rules are matched depends on the backend.**
  - *Incus*: its ACLs (like any IP-based mechanism) can only match resolved
    IP addresses, not domain names. `agentctl` resolves each allowed domain
    at policy-apply time; if the target rotates IPs (common behind a CDN),
    the rule goes stale until the policy is re-applied (`agentctl network
    allow` with any change re-resolves them all), and anything else
    served from an allowlisted IP is reachable too.
  - *Lima*: egress goes through a per-instance filtering proxy (see
    [Lima's network enforcement](#lima-network-enforcement-host-side-without-an-acl-object)),
    which matches the hostname the client asked for and resolves it at
    connection time — no staleness, and `*.example.com` really covers every
    subdomain. The flip side: only clients that use the proxy get out at
    all.
- **The allowlist can change after create, from the host only.**
  `agentctl network allow|revoke` (see the
  [CLI reference](../user/cli-reference.md#network)) widens or narrows a
  sandbox's allowlist while it runs. It's a host command: nothing in the
  guest can call it, and it can add nothing `create --allow` couldn't. On
  Incus that also re-resolves every allowed domain, which is the way to
  refresh a rule gone stale. Note that, as for `create`, no profile setting
  limits what a user may allow: a profile sets the starting allowlist, not
  a ceiling.
- **DNS is the one egress outside the allowlist, and it differs by
  backend.** On Incus, DNS to any server on port 53 is allowed by default
  (narrowable or removable with a profile's `network.dns`). On Lima, the
  guest has no DNS egress of its own: names are resolved by the Mac's own
  resolver through Lima's, and `network.dns` is refused because agentctl
  can't narrow that path. Either way, a resolver that recurses for the
  sandbox can carry data out in query names — see the DNS section of the
  [Profile Schema](../reference/profile-schema.md#dns).
- **Neither backend inspects TLS.** Filtering is by destination (address or
  requested hostname), so domain fronting through a CDN shared with an
  allowlisted domain isn't prevented on either.

## Lima network enforcement: host-side without an ACL object

Lima has no per-instance ACL to put this policy in, and a host `pf` rule on
the VM's network interface would be bypassable: Lima always gives the guest
a user-mode NIC whose traffic the hostagent process re-creates as ordinary
connections *from the host*, invisible to `pf` as guest traffic — a guest
with root could just route around such a filter. So agentctl puts the
enforcement on that process instead: `limactl start` (and with it the
hostagent) runs under a macOS sandbox profile that refuses every outbound
connection except to the instance's own egress proxy and SSH forward on the
host's loopback, and the proxy applies the allowlist and deny-LAN rules.
None of it runs inside the guest, so root in the guest doesn't help; and
agentctl checks after every start that a direct connection out from the
guest fails, stopping the instance if it doesn't. Details and trade-offs:
[Lima setup](providers/lima-setup.md#network-policy-enforcement).

The one way around it is not starting the instance through agentctl: a
plain `limactl start`, or launchd via `limactl autostart`, runs the
instance with unrestricted egress. agentctl refuses to start an instance
registered with launchd and refuses to adopt a running instance it didn't
start, but treat starting agentctl's Lima instances by other means as
switching their network policy off.

## Host filesystem access is opt-in and named

A sandbox sees nothing of the host filesystem except directories explicitly
named at `create` or `start` time. The defaults that make that hold:

- **Read-only unless asked otherwise.** A mount's `writable` field defaults to
  `false`, matching Lima's own default. Be precise about what a writable mount
  is: a two-way channel out of the sandbox. Anything the agent writes lands on
  the host, and the VM boundary does not apply to it.
- **`$HOME` is never mounted** unless a profile explicitly sets
  `mountPolicy.allowHome`. Directories *inside* `$HOME` are fine — that is
  where the per-instance workspace lives.
- **Credentials and backend state are refused unconditionally.** `~/.ssh`,
  `~/.aws`, `~/.kube` and friends, plus `~/.lima` and Incus's own state
  directories. That last group matters more than it looks: an agent that can
  write a backend's state can rewrite the *next* sandbox's configuration,
  escaping without ever attacking the VM boundary.
- **Symlinks are resolved before any check.** Containment is enforced against
  the canonical path, so a symlink inside an allowed root cannot point
  elsewhere.
- **Admins can bound it further.** `mountPolicy.allowedRoots` in an
  org-distributed profile constrains what anyone may name, and no CLI flag
  widens it; layering profiles can only tighten it.
- **Lima's own configuration can't add to it.** Lima merges the mounts in
  `~/.lima/_config/default.yaml` and `override.yaml` into every instance,
  bypassing every check above, since agentctl never sees them. `agentctl
  start` compares what Lima will actually mount with the instance's own
  configuration, and refuses to boot a sandbox that would see anything more —
  see [Lima setup](providers/lima-setup.md#mounts).
- **Nor can it open other channels to the host.** A Lima reverse socket
  forward would hand the sandbox a socket on the host (the Docker daemon's,
  say), and `copyToHost` would let it decide what Lima writes to a host file.
  agentctl uses neither: `create` clears the template's `copyToHost`, and
  `start` refuses a sandbox whose effective configuration has either — see
  [Lima setup](providers/lima-setup.md#host-sockets-and-copied-files).

Two honest limits. First, read-only enforcement is per-provider — see the
[capability matrix](capability-matrix.md); on Incus it is asserted from the
disk device's documented `readonly` option and pinned by an integration test
rather than assumed. Second, mounts are **sticky** across boots, so a bare
`agentctl start` re-exposes whatever was last applied; that is why `start` and
`status` always print the active mount set.

### Writable mounts and host tools

A writable mount doesn't only let the sandbox *change* your files: it lets
it plant files that your own tools on the host will run, with your
privileges and outside the VM. The agent doesn't need to attack the VM
boundary; it waits for you, or a tool acting for you, to use the
directory. In a project directory that means, among others:

- **git configuration and hooks.** `.git/config` can name commands git
  runs as a side effect of ordinary use: `core.fsmonitor` on every
  `git status`, `core.hooksPath` and `.git/hooks/*` on commit and checkout,
  `filter.*` drivers on checkout, `diff.*.textconv`, `core.pager`,
  `core.sshCommand`, `!`-aliases and `credential.helper`. Editors run
  `git status` on their own when a folder is open; VS Code does so in any
  folder you've marked trusted (CVE-2021-43891 is why it waits for that).
- **editor and workspace settings.** `.vscode/settings.json` (`git.path`,
  terminal and interpreter paths), `.vscode/tasks.json` with
  `runOn: folderOpen`, `*.code-workspace`, `.devcontainer/`.
- **files people run without reading.** `.envrc` under direnv, `Makefile`,
  `package.json` scripts, pre-commit configuration, test fixtures.

`agentctl start` and `status` check each writable mount, and each
directory directly inside it, for git configuration and hooks that run
commands, and warn about what they find. It's a warning, not a refusal
(an fsmonitor daemon or a filter driver can be legitimate), and it covers
git only: nothing can enumerate every file some tool might execute. So
treat a writable mount as access to your host account, open what comes
back out of it in an untrusted (restricted mode) editor window, and
prefer read-only mounts when the agent only needs to read.

## Non-root by default inside the guest

`shell`/`exec` run as a provisioned non-root user by default, not root — see
[Profiles & Policies](../user/profiles-and-policies.md#default-non-root-user)
for the mechanism. This is defense-in-depth, not a replacement for the VM
boundary: if the agent process itself is compromised, it shouldn't
automatically inherit root inside the guest. Be precise about what this does
and doesn't buy: the provisioned user has passwordless `sudo`, so it's
hygiene and an audit signal (a `sudo` invocation is a distinct, loggable
event a future observability pipeline could act on), **not** a hard security
boundary — a genuinely malicious agent can still escalate via `sudo`. Root
remains available as an explicit, visible opt-out (`--root`), never removed.

## `--agent` widens the egress allowlist, visibly

`agentctl create --agent=<name>` (see
[Agent Provisioning](../user/agent-provisioning.md)) merges that agent's
required install/runtime domains into the instance's egress allowlist
before applying network policy — the same default-deny-with-explicit-allow
mechanism `--allow` already uses, not a separate or looser path. This is a
deliberate, visible widening tied to the specific agent you asked for
(e.g. `--agent=claude` allows `claude.ai`, `downloads.claude.ai`,
`platform.claude.com` and `api.anthropic.com`), not a
silent one: `agentctl status`/`profile show`-style introspection of the
resulting policy shows exactly what was added, same as any other `--allow`
entry. The full per-agent lists are in
[Agent Provisioning](../user/agent-provisioning.md#built-in-registry). Note
that some are broad: `--agent=opencode` allows `github.com`, because that's
where opencode's releases are downloaded from, and with it everything else
on GitHub; `--agent=gemini` and `--agent=pi` allow `registry.npmjs.org`,
since both install from npm — a package registry is a broader grant than a
single vendor domain, and worth weighing if your threat model cares about
what an agent can pull in at install time. Two multi-provider agents
(`opencode`, `pi`) are documented as only guaranteeing their install (plus,
for `pi`, its default provider) — extending the allowlist further for a
different model provider is on you, the same as it would be without
`--agent`. `cursor` is partial for a different reason: its vendor spreads
runtime traffic across more hosts than the entry lists, so the same
"extend it yourself" caveat applies.

## Presets and allow files are allowlist entries too

`--allow-preset`/`allowPresets` (named groups of package-source and git
hosts, e.g. `apt`, `pypi`, `github`) and `--allow-file`/`allowFile` expand
to ordinary allow rules — they're conveniences for writing an allowlist,
not a different enforcement path. Two things to keep in mind when
approving one:

- **A preset opens whole hosts, both directions.** Filtering is by host
  and port, never by URL path or by what's sent, so the `github` preset
  lets the sandbox *push* to any GitHub repository it has credentials for,
  not just clone public ones; `pypi`/`npm` allow uploads to those
  registries if the sandbox holds a publishing token. Treat any
  allowlisted host that accepts writes as a possible exfiltration channel.
- **`agentctl profile presets` prints exactly what each preset expands
  to**, and `profile show` prints a profile's allow file already merged
  in — review those, not just the preset names, when vetting a profile.

## Terminal output

What the sandbox prints reaches your terminal, and terminals don't only
display text: escape sequences in their output make them do things. The
one that matters most is `OSC 52`: VS Code's integrated terminal (and
several others) writes the system clipboard when it sees one and, asked
for it, types the clipboard's contents back as input, where the sandbox
reads them. VS Code has no setting that turns this off. Other sequences
reach terminal integrations (`OSC 633`/`133` shell integration, `OSC 7`
working directory, `OSC 1337` file transfer), and tmux passes anything
wrapped in a `DCS` sequence straight to the terminal outside it.

`agentctl shell` and `exec` therefore pass the sandbox's output through a
filter whenever it goes to a terminal. It keeps colours, cursor movement
and the other `CSI` sequences full-screen programs need, window titles,
colour settings and queries, `OSC 8` hyperlinks to `http` and `https`
URIs, and `OSC 9;4` progress reports. It drops every other `OSC`, and
every `DCS`, `APC`, `PM` and `SOS` string, in their 7-bit and 8-bit forms.
For an interactive command agentctl puts a pty of its own between the
backend and your terminal so that it sees the output before your terminal
does. Output redirected to a file or pipe is left alone: if you `cat` it
to a terminal later, that's on you.

Notifications (`OSC 9`, `OSC 99`, `OSC 777`, and `OSC 7501` status
records) are dropped like the rest, so the sandbox can't post one through
your terminal. `exec --notify-file`
passes them on in a form agentctl controls instead: one JSON line each in
a host file the caller named, with the text cut to 200 characters and
stripped of control and formatting characters, at most one line a second,
and nothing more once the file passes 256 KiB. The VS Code extension uses
it to say an agent is waiting for you. The sandbox chooses the words, not
what happens: the extension only shows them.

Two things remain. A hyperlink the sandbox prints is a link someone else
wrote: open it as you'd open one in an email. And a program you run
*outside* agentctl that prints sandbox output (a CI log viewer, `git log`
of commits the agent wrote, without `agentctl changes`) isn't covered by
this filter.

## Why raw X11 forwarding is excluded

`agentctl view` never forwards X11. An X server has no isolation between
clients — any client on a display can generally read the keystrokes and
screen contents of every other client on that display. Forwarding a
potentially-compromised agent's X session onto a shared display would hand
it exactly the cross-boundary access this tool exists to prevent. See
[Viewing a Sandbox](../user/view-and-console.md) for what `agentctl view`
does instead per provider.

The same goes for Lima's own `ssh.forwardX11`, and for `ssh.forwardAgent`,
which would let the sandbox use every key your SSH agent holds without ever
reading `~/.ssh`. agentctl creates Lima sandboxes with both off, and refuses to
start one whose effective configuration turns either back on — see
[Lima setup](providers/lima-setup.md#ssh-agent-and-x11-forwarding).

## Secrets and profile files

A profile can carry configuration into the sandbox (`spec.files`) and name
secrets the sandbox needs (`spec.secrets`); see
[Files and secrets](../reference/profile-schema.md#files-and-secrets).
What was decided, and why:

- **A secret's value is never in a profile**, nor in the repository,
  agentctl's records, a command line or a log. `agentctl secret set` reads
  it from stdin and writes it straight into the guest, as
  `~/.agentctl/secrets/<NAME>`, mode 0600 in a 0700 directory. The VS Code
  extension pipes it the same way; it stores it on your machine only if you
  tick "Remember", and then only in the OS keychain (VS Code's
  SecretStorage).
- **The agent can read it.** The secret is there so the agent's own
  configuration can use it, and the agent runs as the same user. File
  permissions keep other guest users out, not the agent. So give a sandbox
  a key that is personal, revocable and budgeted, never a shared or
  long-lived admin credential, and revoke it when the sandbox is deleted.
  The egress allowlist still decides where the agent can send it.
- **Profile files land in the guest only.** They're written into the
  sandbox user's home, as that user, under paths relative to it with no
  `..`, never under `~/.agentctl` and never on the host. They can't widen
  what the sandbox reaches; they can change what the agent does, as its
  configuration, which is why `create --plan` lists each (path, mode,
  size) and why a shared profile's `files` deserve the review a script
  would get.
- Files are written once, at the first start, and an existing file is
  kept, so agentctl never overwrites what the agent or you changed.

## On-premise sandboxes

A profile can keep a sandbox to on-premise models: `network.denyPresets:
[cloud-ai]` (and `network.deny`) names hosts no allow entry may reach,
for the sandbox's lifetime, and `agents.allowed` limits `--agent` to the
harnesses that use the organisation's own endpoint. Both only narrow on
merge, so a personal profile can't undo an org profile's. The denial is
the enforcement: it holds against an agent installed by hand, too. Its
limits (names, not addresses; what the endpoint itself routes to; tools
on the host) are listed in [On-Premise Models](../user/on-premise-models.md#what-it-does-not-cover).

## What's honest about current limitations

`agentctl` is explicit, via its [capability model](../reference/capability-model.md),
about what it can and can't yet enforce per backend — see the
[capability matrix](capability-matrix.md). Hyper-V is still a stub this
milestone; treat any claim of protection on that platform as not yet real
until its capability entries say `Supported`. On Lima, `network.acl` and
`network.deny-lan` are `Supported` on macOS hosts (see
[above](#lima-network-enforcement-host-side-without-an-acl-object) for the
mechanism and its one bypass: starting an instance outside agentctl), and
`Not available` on Linux hosts, where agentctl can't confine Lima's
processes — use Incus there.

## Observability is explicitly postponed

Structured, correlated audit tooling — connecting an agent's high-level
intent (from LLM prompts/tool calls) to its low-level system effects
(network connections, file access, processes spawned) via boundary tracing —
is a substantial, separate effort (the kind of thing eBPF-based tools like
AgentSight do on Linux, with ETW/Sysmon as the natural analog on Windows and
Apple's Endpoint Security Framework on macOS). It is **not built in this
milestone.** `agentctl logs` exists as a command surface today, but every
provider currently reports it `UnderDevelopment`. This is deliberate scoping,
not an oversight — see the project's stated out-of-scope list.

## Auth/RBAC

`agentctl` does not implement its own authentication or access control for
who may operate a shared backend. On Incus, this means whatever OS/Incus
group membership (`incus-admin`) already governs who can run `incus`
commands governs who can run `agentctl` against it.
