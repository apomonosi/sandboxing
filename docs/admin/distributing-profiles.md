# Distributing Profiles Org-Wide

There's no dedicated profile registry or signing service in this milestone —
the convention is deliberately simple: a shared directory (or a git repo
checked out to a known path) of profile YAML files, referenced via
`agentctl`'s `profileDir` config.

## Setup

1. Create a directory (or repo) of profile YAML files, one per use case:

   ```text
   org-profiles/
     default.yaml       # baseline for most users
     strict.yaml         # no pre-approved allowlist at all
     data-science.yaml   # broader package-registry access
     browser-agent.yaml  # console viewer defaults tuned for GUI agents
   ```

   Each file follows the schema in [Profile Schema](../reference/profile-schema.md).

2. Distribute the path to users (a shared network mount, or a documented
   `git clone` location) and have them run:

   ```console
   $ agentctl config set profileDir=/path/to/org-profiles
   $ agentctl config set defaultProfile=default
   ```

3. `agentctl profile list` / `agentctl profile show <name>` then resolve
   against this directory (after project-local and personal profile
   directories — see [Authoring Profiles & Policies](../user/profiles-and-policies.md#where-profiles-live)
   — and before the embedded built-ins).

## From a GitLab (or GitHub) repository

A git repository on your own GitLab is the simplest way to keep profiles
reviewed, versioned and reachable on your network. agentctl itself can
live anywhere; only the profiles need to be where your users are.

**Clone it (recommended).** One clone serves every profile in it, allow
files included (`allowFile:` paths resolve against the profile's own
directory), and an update is a `git pull` whose diff you can read first:

```bash
git clone https://gitlab.example.com/team/agentctl-profiles.git ~/.config/agentctl/org-profiles
agentctl config set profileDir=$HOME/.config/agentctl/org-profiles
agentctl profile list
```

```bash
cd ~/.config/agentctl/org-profiles && git fetch && git diff HEAD..origin/main && git merge --ff-only
```

Pin a tag (`git checkout v3`) if you'd rather move every user at once.

**Or fetch one file raw.** Fine for a single profile without an allow
file. Fetch a tag or a commit, not a branch, so what you reviewed is
what you get, and put it in your personal profile directory:

```bash
mkdir -p ~/.config/agentctl/profiles
curl -fsSL -o ~/.config/agentctl/profiles/litellm.yaml \
  "https://gitlab.example.com/team/agentctl-profiles/-/raw/v3/litellm.yaml"
agentctl profile show litellm    # loads and checks it
```

For a private project the browser-style `/-/raw/` URL needs a login;
use the API with a read-only token instead (`--header
"PRIVATE-TOKEN: …"` on
`/api/v4/projects/<id>/repository/files/litellm.yaml/raw?ref=v3`), or a
deploy token with `git clone`. GitLab's generic package registry also
works for versioned bundles of profiles, but a repository gives you
merge requests and history for free.

**Never put a secret in the repository.** A profile names the secrets it
needs (`spec.secrets`) and each user sets their own value per sandbox with
`agentctl secret set` or the VS Code wizard; see
[Files and secrets](../reference/profile-schema.md#files-and-secrets).

Profiles now decide what goes into the sandbox's home (`spec.files`) as
well as what it can reach, so review changes to the repository the way
you'd review a script: protect its main branch and require approval.

## Recommended practice

- Version the profile directory in git so changes are reviewable and
  revertible, same as any other security policy.
- Treat `denyLAN: false` (or `--allow-lan`) profiles as requiring extra
  review — they're the one setting that opts out of the LAN
  lateral-movement protection this whole tool exists to provide.
- Start from the built-in `default`, which allows no hosts, and let users
  add `--allow` entries per-invocation rather than widening a shared
  profile for one use case.
- To confine `--mount` to the per-sandbox workspace directories (what the
  retired built-in `strict` did), ship a profile like this and make it the
  default with `agentctl config set defaultProfile strict`:

  ```yaml
  apiVersion: agentctl.dev/v1
  kind: Profile
  metadata:
    name: strict
    description: No hosts allowed, smaller sandbox, mounts confined to the workspace.
  spec:
    network:
      denyLAN: true
      allow: []
    resources:
      cpuCores: 1
      memory: "2GiB"
      diskSize: "10GiB"
    mounts:
      - hostPath: "~/agentctl/workspaces/{{.Name}}"
        guestPath: "/workspace"
        writable: true
    mountPolicy:
      allowedRoots:
        - "~/agentctl/workspaces"
      createMissing: true
    packages: [git]
  ```
- Prefer `allowPresets` (e.g. `[apt, pypi, github]`) to hand-copied host
  lists for public package sources; for hosts of your own (internal
  mirrors, a self-hosted GitLab), keep one
  [allow file](../user/profiles-and-policies.md#allow-files) in the profile
  directory and point several profiles at it with `allowFile:` — a
  relative path resolves against the profile's own directory, so it works
  wherever the directory is checked out.

## Not built yet

An `agentctl profile install <url>` command, a signed/verified profile
distribution mechanism, automatic profile-directory sync, and any kind of central audit of who's using which profile are all out
of scope for this milestone. The directory-of-YAML-files convention above is
the whole mechanism for now.
