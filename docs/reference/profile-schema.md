# Profile Schema Reference

Source of truth: `internal/profile/schema.go`. This page mirrors it field by
field; if they drift, the Go source wins.

```yaml
apiVersion: agentctl.dev/v1   # required, must be exactly this value
kind: Profile                 # required, must be exactly this value
metadata:
  name: string                # required
  description: string         # optional
spec:
  network:
    denyLAN: bool              # default true in the embedded built-ins; blocks
                                # RFC1918 (10/8, 172.16/12, 192.168/16) and
                                # link-local (169.254/16) egress
    allow:                      # egress allowlist; everything unmatched is denied
      - domain: string          # hostname, "*.example.com" wildcard (on Incus
                                 # only the apex domain gets resolved and
                                 # matched — see the security model doc), or
                                 # IP address; not a URL. An IP address in a
                                 # private range with `ports` set is permitted
                                 # even under `denyLAN` (link-local and
                                 # loopback never are)
        ports: [int]            # optional; TCP ports allowed for this domain
                                 # (omitted: any port)
    allowPresets: [string]       # optional; built-in host groups added to the
                                  # allowlist: apk, apt, github, gitlab, npm,
                                  # pypi, and the agents claude, codex,
                                  # cursor, gemini, opencode, pi
                                  # (`agentctl profile presets` lists them;
                                  # mirrors --allow-preset)
    deny: [string]               # hosts never allowed, whatever adds them:
                                  # "api.example.com" or "*.example.com"
                                  # (the domain and every name under it)
    denyPresets: [string]        # built-in deny groups: cloud-ai (cloud
                                  # model APIs); see On-Premise Models
    allowFile: string            # optional; an allow file whose entries are
                                  # added to `allow` when this file is loaded
                                  # (format below; mirrors --allow-file)
    ports:                       # host:guest port publishes, Docker-style
      - host: int
        guest: int
        protocol: string        # "tcp" (default) or "udp"
    dns:                         # name-resolution egress; see "DNS" below
      servers: [string]         # empty (default) = allow DNS to any destination
      disabled: bool            # default false; true = no DNS egress at all
  resources:
    cpuCores: int               # must be >= 0
    memory: string              # size string, e.g. "4GiB", "512MiB", "20GB"
    diskSize: string            # size string, same format as memory
  mounts:
    - hostPath: string           # supports "~" expansion and a "{{.Name}}"
                                  # template substituted with the instance name
      guestPath: string          # absolute; defaults to hostPath if omitted
      writable: bool             # default false (read-only), matching Lima
  mountPolicy:                    # constrains which host directories may be
                                   # mounted at all; see "Mount policy" below
    allowedRoots: [string]        # every mount must resolve under one of these
    denyPaths: [string]           # never mountable, even under an allowed root
    allowHome: bool               # default false; permits mounting $HOME itself
    allowWritable: bool           # default true; false refuses every writable mount
    protectedPaths: [string]      # extra paths a review never applies in bulk
    createMissing: bool           # default false; mkdir 0700 a missing hostPath
  console:
    viewer: string               # advisory: "spice" | "vnc" | "native" — the
                                  # provider decides the actual mechanism it's
                                  # capable of; see view-and-console.md
  packages: [string]              # tools installed into the guest during
                                   # create; see "Packages" below
  files:                           # files put into the sandbox user's home;
                                   # see "Files and secrets" below
    - path: string               # relative to the home, e.g.
                                  # .pi/agent/models.json; no "..", no
                                  # leading / or ~, not under .agentctl
      mode: string               # octal permissions, default "0644", at
                                  # most "0777"
      content: string            # written as is; at most 256 KiB
  secrets:                         # values the sandbox needs that the
                                   # profile must not carry (API keys)
    - name: string               # upper-case, digits, _; e.g. LITELLM_API_KEY
      description: string        # shown when asking for the value
  agents:
    allowed: [string]            # the only agents --agent accepts (pi,
                                  # opencode, ...); unset: any
    piPackages: [string]         # pi packages installed once pi is there:
                                  # npm:<package>[@version] or git:<host>/<path>
  modelProviders:                  # model endpoints the harnesses are
                                   # configured for (agentctl models sync)
    - id: string                 # provider name in the harnesses: a-z 0-9 - _
      name: string               # display name; default id
      baseUrl: string            # OpenAI-compatible root, e.g. https://x/v1
      apiKeySecret: string       # secret holding the key; declared for you
      discover: string           # litellm | openai | none; default openai,
                                  # or none when models is set
      include: [string]          # globs on discovered ids; default all
      exclude: [string]
      models:                    # added to, or overriding, discovered ones
        - id: string
          name: string
          contextWindow: int
          maxTokens: int
          reasoning: bool
          harness: {<harness>: {...}}   # merged into this model's entry
      harness:                   # per harness (pi, opencode)
        <harness>:
          config: {...}          # merged into the file's top level
          provider: {...}        # merged into the provider's entry
          model: {...}           # merged into every model's entry
```

See [On-Premise Models](../user/on-premise-models.md) for `agents`,
`deny`/`denyPresets` and `modelProviders` together.

## Files and secrets

`files` puts configuration an agent reads into the sandbox, so that a
shared profile can carry, say, pi's model list
(`~/.pi/agent/models.json`). At most 64 files, each at most 256 KiB.

- They are written at the sandbox's **first start** (or during `create
  --agent`, which starts it), as the sandbox's default user, not root, into
  that user's home. A file is only written where there's nothing yet: an
  existing non-empty file, a link or a directory at that path is kept, and
  so is anything the agent or you changed since. agentctl doesn't write
  them again at later starts.
- They land in the guest only, never on the host, so they don't widen what
  the sandbox reaches. They can change what the agent does (which model it
  calls, which commands its configuration runs), so `create --plan` lists
  each one (path, mode, size) before anything is created. Review a
  profile's `files` like code.
- Until they're written, agentctl keeps them in a record beside its config
  file (`sandboxes/<name>.json`, mode 0600), as neither backend keeps a
  sandbox's profiles; `delete` removes it.

`secrets` names values the sandbox needs that must not be in a profile:
an API key, an access token. The profile carries only the name and a
description; the value is given per sandbox with
[`agentctl secret set`](../user/cli-reference.md#agentctl-secret), which
writes it into the running sandbox as `~/.agentctl/secrets/<NAME>`
(directory 0700, file 0600). Configuration reads it from there. For pi,
whose `apiKey` runs a command given as `"!command"`:

```yaml
spec:
  files:
    - path: .pi/agent/models.json
      content: |
        {"providers": {"corp": {
          "baseUrl": "https://llm.corp.example/v1",
          "api": "openai-completions",
          "apiKey": "!cat ~/.agentctl/secrets/LLM_API_KEY",
          "models": [{"id": "some-model"}]}}}
  secrets:
    - name: LLM_API_KEY
      description: Your personal key for llm.corp.example
```

Anything that runs in the sandbox, the agent included, can read a secret:
that is what it's for. Give each sandbox a key of its own with a budget,
that you can revoke. See the
[security model](../admin/security-model.md#secrets-and-profile-files).

## Allow presets

Each `allowPresets` name stands for a fixed list of allow rules, defined in
`internal/profile/presets.go` and added after the profile's own `allow`
entries when the policy is applied. Run `agentctl profile presets` to see
every preset's hosts and ports; [Profiles & Policies](../user/profiles-and-policies.md#allowing-package-sources-and-git-hosts)
covers what each is for. A profile shows (`profile show`) and merges presets
by name, so a newer `agentctl` that updates a preset's hosts applies the
update to existing profiles.

## Allow file format

`allowFile` (and `create --allow-file`) name a plain-text file with one
allowlist entry per line, in the same forms `--allow` accepts
(`example.com:443`, `example.com:80,443`, `*.example.com`,
`[2001:db8::1]:443`, `https://example.com`, ...; see
[Profiles & Policies](../user/profiles-and-policies.md#egress-allowlist)).
Blank lines are ignored and `#` starts a comment.

- A relative `allowFile` path is resolved against the directory of the
  profile or spec file that names it, and `~/` against your home
  directory. (`--allow-file` paths are relative to the current directory.)
- The file is read when the profile or spec is loaded: its entries are
  appended to `allow`, and `allowFile` is cleared — so `agentctl profile
  show` prints the merged rules — and a missing file or invalid line is a
  load error naming the file and line.
- An embedded built-in profile can't use `allowFile`; there's no
  directory for a relative path to be relative to.

## Packages

`packages:` is the one field here that *adds* something to a sandbox rather
than restricting what it may do. It is not a security control and can't be
used as one — a profile author who wants to stop a sandbox installing
software has to do that through the network policy, not by leaving this
list short.

Entries are **neutral tool names**, not distro package names. agentctl asks
the guest which package manager it has and maps each name onto that
distribution's real package (`internal/packages`), so one profile installs
correctly on Ubuntu, Fedora and Alpine alike:

```yaml
spec:
  packages:
    - git
    - openssh-client   # openssh-clients on Fedora, openssh-client elsewhere
    - shellcheck       # ShellCheck on Fedora
```

Run `agentctl profile packages` for the full table of names and what each
one installs per distribution. A name that isn't in the table is passed to
the guest's package manager verbatim, which works but ties the profile to
one distribution.

Supported package managers are **apt, dnf and apk** — the families the
images used throughout these docs belong to. A guest with anything else
fails the create with a message naming the three, rather than guessing at
package names that were never verified.

### Ordering, and what it means for the network policy

Packages are installed during `create`, in the window where the instance is
already briefly running to provision the non-root user, and **before** any
`--agent` install.

When a create requests packages, the network ACL is attached *after* that
install rather than before it. This is deliberate. Distribution mirrors are
CDN-backed and rotate their addresses; agentctl's allow rules are resolved
host-side at create time and pin the addresses they saw, so a mirror that
hands the guest a different edge address than the host got is simply
unreachable. Rather than ask every profile to allowlist an unpinnable
moving target, provisioning runs against the backend's default
connectivity and the policy is attached as soon as it finishes.

The window is real and worth understanding: during it the guest has
whatever egress the host's bridge allows. Nothing runs in it except the
distribution's own package manager and agentctl's two embedded scripts; no
agent code and no user code has run yet, and the instance is not handed
over until the policy is on. `agentctl create` says so on stdout rather
than reordering silently, and `--preview` shows the reordered sequence.

A create with no packages keeps exactly the previous order — ACL first,
then the first boot.

## Size string format

Parsed by `internal/profile.ParseSize`. Accepts binary units (`KiB`, `MiB`,
`GiB`, `TiB`), decimal units (`KB`, `MB`, `GB`, `TB`), or a plain integer
byte count. Must be positive; zero and negative sizes are rejected.

## Validation

`internal/profile.Validate` aggregates every problem found in one pass
(rather than stopping at the first) and checks:

- `apiVersion`/`kind` match the constants above
- `metadata.name` is non-empty
- Every `allow[].domain` is a valid hostname, `*.`-wildcard hostname, or IP
  address — not a URL, address range, or `host:port` (all of which no
  backend could ever match); every `allow[].ports` entry is in `1..65535`
- Every `allowPresets` entry names a built-in preset
- Every `ports[].host`/`ports[].guest` is in `1..65535`; `protocol` is `tcp`
  or `udp`; no two `ports` entries publish the same host port + protocol
- `resources.cpuCores >= 0`; `resources.memory`/`diskSize`, if set, parse via
  `ParseSize`
- Every `mounts[].hostPath` is non-empty; every `mounts[].guestPath`, when set,
  is absolute

Everything else about a mount is checked at create/start time rather than at
load time, because it depends on the instance name and the real filesystem —
see below.

## DNS

`network.dns` controls name-resolution egress, which is infrastructure rather
than part of the allowlist: a guest has to resolve a domain *before* it can
reach the address `allow` permits, so without DNS the allowlist cannot work at
all.

The default — an empty `servers` list — allows DNS to **any** destination on
port 53, over both UDP and TCP. That is deliberately permissive, and the cost
is real: DNS is a well-known exfiltration channel, since data can be encoded
into subdomain labels of an attacker-controlled zone. The alternative, allowing
only the bridge's own resolver, requires discovering that address per network
and per address family — and getting it wrong leaves the sandbox with no
working DNS at all, which is the failure this default exists to avoid.

Narrow it once you know your resolver addresses:

```yaml
spec:
  network:
    dns:
      servers: ["10.115.230.1"]   # only this resolver
```

Or remove DNS egress entirely, which only makes sense when a proxy resolves on
the sandbox's behalf:

```yaml
spec:
  network:
    dns:
      disabled: true
```

Merging is narrow-only, like `mountPolicy`: an override that names servers
replaces a broader base, and `disabled` is OR'd so the most restrictive layer
in the chain wins.

All of this is the Incus backend's. A Lima guest has no DNS egress of its
own — its queries are answered by Lima's host resolver, i.e. the Mac's own
DNS settings — so there is nothing for `servers` or `disabled` to narrow, and
agentctl can't switch that resolver off. A profile or spec that sets either
is refused at `create` on Lima rather than silently not applied; see
[Lima setup](../admin/providers/lima-setup.md#what-this-means-in-practice).

There is deliberately **no profile field for disabling network policy
wholesale**. The `--no-network-policy` escape hatch is a per-invocation CLI
flag only, so a distributed profile can't quietly turn enforcement off for
everyone who applies it.

## Mount policy

`mountPolicy` is the admin-facing half of mount policy. A sandbox sees nothing
of the host filesystem except the directories named in `mounts` or via
`--mount`, and `mountPolicy` bounds what may be named at all. There is
deliberately **no CLI flag that widens it**: `--mount` only ever produces
`mounts` entries, which are then checked against the policy.

`internal/profile.ResolveMounts` is the single place a host path is
interpreted. For each mount, in order:

1. `~` and `{{.Name}}` are expanded (an unknown template field is an error,
   not an empty string).
2. The path is made absolute and cleaned. A writable mount is refused
   outright when `allowWritable` is `false`.
3. A missing directory is created with mode `0700` if `createMissing` is set,
   otherwise it is an error.
4. The path is canonicalized with `EvalSymlinks`, and **every check below runs
   against the canonical path** — otherwise a symlink inside an allowed root
   could point anywhere.
5. `/` and `$HOME` itself are refused unless `allowHome` is set. Directories
   *inside* `$HOME` are unaffected — that is where the default workspace lives.
6. A built-in deny list is applied that profile authors cannot forget:
   `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.config/gcloud`, `~/.kube`, `~/.docker`,
   plus the backends' own state directories (`~/.lima`, `~/.local/share/incus`,
   `~/.config/incus`) and `~/.config/agentctl`. Write access to a backend's
   state would let an agent rewrite the *next* sandbox's configuration, which
   escapes the sandbox without ever attacking the VM boundary.
7. `denyPaths` is applied on top.
8. If `allowedRoots` is non-empty, the path must live under one of them.
   Containment compares path segments, so `/home/u/srcevil` is not inside
   `/home/u/src`.
9. `guestPath` defaults to the host path (Lima's own behavior), must be
   absolute, and may not shadow `/`, `/etc`, `/usr`, `/bin`, `/sbin`, `/lib`,
   `/boot`, `/dev`, `/proc`, `/sys`, `/var` or `/root`.
10. Mounts that overlap — same guest path, nested guest paths, or nested host
    paths — are rejected.

Errors aggregate, so one run reports every bad mount rather than one per fix.

### `allowWritable`

A writable mount lets the sandbox plant files your own tools will run (see
[Writable mounts and host tools](../admin/security-model.md#writable-mounts-and-host-tools)).
An org profile that sets `allowWritable: false` refuses every writable
mount, from a profile's `writable: true`, `--mount …:w` or
`--mount-writable` alike, and no later layer can turn it back on. Note that
the built-in profiles' workspace mount is writable, so a profile that
forbids writable mounts should also declare its own read-only `mounts`.

### `protectedPaths`

Paths in a project whose changes a review sandbox never applies in bulk:
each is flagged and needs its own confirmation. These come on top of a
built-in list of files host tools act on without being asked: `.git/`,
`.gitattributes`, `.gitmodules`, `.githooks/`, `.husky/`,
`.pre-commit-config.yaml`, `.github/`, `.gitlab-ci.yml`, `.vscode/`,
`.devcontainer/`, `.idea/`, `*.code-workspace` and `.envrc`.

The syntax is a small subset of gitignore's, matched case-insensitively:

- a pattern without `/` (`.envrc`, `*.code-workspace`) matches that name at
  any depth;
- a trailing `/` (`.vscode/`) matches a directory of that name at any
  depth, and everything in it;
- any other `/` (`ci/*.sh`) anchors the pattern at the project root.

`*` doesn't cross `/`. A pattern with a leading `/`, a `..` segment or a
backslash is rejected when the profile loads.

## Strict decoding

Profiles are decoded with unknown fields rejected — see
[Profiles & Policies](../user/profiles-and-policies.md#strict-decoding) for
why.

## Merging

`internal/profile.Merge(base, override Policy) Policy` combines a loaded
profile with ad-hoc `create` flags:

- `network.allow`, `network.ports`, `mounts`: **additive union** — override
  entries are appended after base's
- `network.allowPresets`: **union**, each preset once
- `network.allowFile` doesn't take part: by the time profiles are merged,
  each one's allow file has already been read into its `allow`
- `packages`: **additive union, deduped** — no layer can withdraw a tool an
  earlier one asked for, and two layers both asking for `git` install it
  once. Plain accumulation rather than `mountPolicy`'s narrow-only
  asymmetry, because nothing here is load-bearing for security: packages add
  software, they don't relax a restriction
- `network.denyLAN`: override's value is taken as-is (the CLI resolves
  `--deny-lan`/`--allow-lan` against the profile's value before calling Merge)
- `resources.*`, `console.viewer`: override's value wins whenever it's
  non-zero/non-empty, otherwise base's value survives
- `mountPolicy`: **narrow-only** — layering can tighten what is mountable but
  never loosen it. `allowedRoots` intersect (an empty override leaves the
  base's roots intact rather than clearing them), `denyPaths` union, and for
  `allowHome` and `allowWritable` an explicit `false` anywhere in the chain
  wins over a later `true`; `protectedPaths` union. This asymmetry is the point: a personal profile must not be able to
  unlock a directory an org profile ruled out.
- `files`: by path; a later layer's file **replaces** an earlier one at
  the same path, so a personal profile can override an org's model list
- `secrets`: **union** by name; a later layer's non-empty description wins
- `network.deny`, `network.denyPresets`: **union**; no layer can lift a
  denial
- `agents.allowed`: **narrow-only**: once a layer sets it, later lists
  intersect with it
- `agents.piPackages`: **union**
- `modelProviders`: by `id`; a later layer's provider **replaces** an
  earlier one

## The Spec document (`create --spec=<file>`)

A separate, smaller document (`internal/spec.Spec`) describes one specific
`create` invocation rather than a reusable profile:

```yaml
apiVersion: agentctl.dev/v1
kind: Spec
metadata:
  name: string          # informational; the CLI's <name> argument always wins
spec:
  image: string          # required
  profiles: [string]     # named profiles to apply, in order
  overrides: Policy       # same Policy shape as a profile's spec, layered on
                          # top of the named profiles via Merge
```

`overrides` is validated with the same rules as a profile's `spec`, and its
`network.allowFile`, if set, is resolved against the spec file's directory.
