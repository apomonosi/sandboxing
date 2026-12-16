package lima

import (
	"fmt"
	"io"
	"os"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// NOTE: the exact `limactl` CLI flag/subcommand names used below follow
// Lima's documented conventions but have not been exercised against a
// live `limactl` install in this development environment (none is
// installed here) — same caveat internal/provider/incus/translate.go
// carries for `incus` flags. Before relying on this in production, verify
// each command against `limactl <subcommand> --help` on a real install;
// the gated integration test (integration_test.go, //go:build integration)
// is where a mismatch should be caught.
//
// buildCreateArgs's `--set <yq-expression>` mechanism was the biggest
// unverified assumption here; it's since been checked against Lima v2.2's
// source, though still not a live install. `create` (like `edit` and
// `start`) registers --set as a repeatable flag, and every --set on one
// invocation applies: Lima joins them with " | " into one expression for
// its embedded yqlib (v4.53). Evaluating this file's expressions that same
// way — same yqlib version, with Lima's env/file-operator restrictions on —
// shows `.mounts += [...]` works even when the template has no `mounts:`
// key, and that `.env.<name> = ...` paths are unaffected by the disabled
// `env` operator. If --set somehow isn't accepted by `create`,
// buildEditArgs below is the ready fallback: `limactl create` bare, then
// one `limactl edit --set <expr> <name>` call per expression before the
// first `start` — same one-VM-per-sandbox architecture, only the
// invocation count changes.

// defaultUsername mirrors Incus's own default ("agent"), applied whenever
// InstanceSpec.DefaultUser is empty. Lima's own default templates already
// provision a non-root user (named after the host macOS username) with
// passwordless sudo, so forcing this isn't strictly required the way
// Incus's bootstrap script is — but leaving it to the template's own
// default would make the username vary per developer machine, breaking
// cross-provider consistency with docs like agent-provisioning.md
// ("--agent=claude creates and runs as a claude user" — true regardless
// of provider). Create() always sets .user.name explicitly.
const defaultUsername = "agent"

// buildCreateArgs returns the args for `limactl create`, translating spec
// into one --set expression per structured field via buildSetExpressions.
// spec.Image is a Lima template reference (its own doc comment in
// provider.go already anticipates this: "OCI/simplestreams ref, Lima
// template, or Hyper-V VHDX ref") and must be the final positional arg.
func buildCreateArgs(spec provider.InstanceSpec) []string {
	args := []string{"create", "--name=" + spec.Name, "--tty=false"}
	for _, expr := range buildSetExpressions(spec) {
		args = append(args, "--set", expr)
	}
	return append(args, spec.Image)
}

// buildEditArgs returns the args for one `limactl edit --set <expr> <name>`
// call. This is how ApplyMountPolicy rebinds an existing instance's mount
// set: `limactl edit` refuses a *running* instance ("cannot edit a running
// instance"), which is exactly the state agentctl applies mounts in —
// immediately before Start, with the instance stopped.
//
// It doubles as the documented fallback if --set turns out not to be
// accepted directly on `create` (see the package NOTE above).
//
// --start=false is passed explicitly because `limactl edit` otherwise
// prompts "Do you want to start the instance now?" on a TTY, and agentctl
// decides when to start, not the editor.
func buildEditArgs(name, expr string) []string {
	return []string{"edit", "--set", expr, "--start=false", name}
}

// buildSetExpressions returns one yq expression per structured
// InstanceSpec field, in a fixed order for deterministic output/testing:
// resources, forced user identity, forced-off SSH forwarding, cleared
// copyToHost, mounts, port forwards.
//
// spec.Profiles is deliberately not translated to anything: by the time
// Provider.Create receives spec, internal/cli/create.go has already fully
// resolved profile effects into spec.Resources/spec.Mounts/spec.Overrides
// via spec.ResolvePolicy. Lima has no reusable named-profile object to
// attach post-hoc the way Incus's `-p` does, so there's nothing left to
// map spec.Profiles onto.
//
// spec.Overrides.DenyLAN/.Allow are likewise not translated here: Lima
// has no lima.yaml setting that could enforce them. On macOS, Create
// records them as the instance's egress policy and every start enforces
// it host-side, re-asserting the lima.yaml settings that depends on (see
// network.go's buildNetworkEditArgs) rather than baking them in once here.
func buildSetExpressions(spec provider.InstanceSpec) []string {
	var exprs []string

	if spec.Resources.CPUCores > 0 {
		exprs = append(exprs, fmt.Sprintf(".cpus = %d", spec.Resources.CPUCores))
	}
	if spec.Resources.Memory != "" {
		exprs = append(exprs, fmt.Sprintf(".memory = %q", spec.Resources.Memory))
	}
	if spec.Resources.DiskSize != "" {
		exprs = append(exprs, fmt.Sprintf(".disk = %q", spec.Resources.DiskSize))
	}

	username := spec.DefaultUser
	if username == "" {
		username = defaultUsername
	}
	exprs = append(exprs, fmt.Sprintf(".user.name = %q", username))
	// Passwordless sudo, so --root never hangs on an unexpected sudo
	// password prompt. Lima defaults user.passwordlessSudo to true, but a
	// template or $LIMA_HOME/_config/default.yaml can turn it off, so it's
	// pinned here — except on macOS guests, where Lima rejects it (and
	// defaults it off). `limactl create` embeds a template's bases before
	// applying --set, so .os is the guest's even when a base sets it.
	// Lima added the field in v2.2; earlier versions always grant
	// passwordless sudo, and only warn about a field they don't know.
	exprs = append(exprs, `with(select(.os != "Darwin"); .user.passwordlessSudo = true)`)

	// Forced off unconditionally too, so the host's SSH agent and X11
	// display stay out of the sandbox whatever the template says — and
	// whatever $LIMA_HOME/_config/default.yaml says, which many people use
	// to turn agent forwarding on for all their Lima VMs, but which Lima
	// only applies to fields the instance leaves unset. override.yaml
	// still beats this; Start refuses that instead (see checkForwarding).
	exprs = append(exprs, ".ssh.forwardAgent = false", ".ssh.forwardX11 = false")

	// Cleared, the way buildMountExpressions clears the template's mounts:
	// copyToHost has Lima copy guest files, whose contents the guest
	// controls, to host paths, and Lima's own Kubernetes templates use it
	// to copy out a kubeconfig for the host's kubectl. Entries Lima merges
	// in from default.yaml and override.yaml survive this; Start refuses
	// those (see checkHostChannels).
	exprs = append(exprs, ".copyToHost = []")

	exprs = append(exprs, buildMountExpressions(spec.Mounts)...)

	for _, pp := range spec.Overrides.Ports {
		proto := pp.Protocol
		if proto == "" {
			proto = "tcp"
		}
		exprs = append(exprs, fmt.Sprintf(
			`.portForwards += [{"guestPort": %d, "hostPort": %d, "proto": %q}]`,
			pp.GuestPort, pp.HostPort, proto))
	}

	return exprs
}

// buildMountExpressions returns the yq expressions that make the guest's
// mount set exactly mounts — nothing more.
//
// The leading reset is the important part, and it is emitted
// unconditionally, including for an empty mount set. `spec.Image` is a
// Lima *template* name, and templates commonly declare their own mounts
// (the stock ones have historically mounted the whole host home directory
// read-only, plus /tmp/lima writable). Appending to that list with `+=`
// would silently inherit them, so agentctl would be handing an agent the
// user's entire home directory while its own docs promised a sandbox.
// Resetting first makes this equivalent to `limactl --mount-only`, which
// is the right default here: the mount set is agentctl's policy, not the
// template author's. (It can't reach the mounts Lima merges in from
// $LIMA_HOME/_config/default.yaml and override.yaml each time it loads
// the instance; Start refuses those instead — see checkMounts.)
//
// `.mounts = []` rather than Lima's own `--mount-none` spelling of
// `.mounts = null`, because a subsequent `+=` against null is not
// something the bundled yq dialect is confirmed to handle, and an empty
// list is unambiguous either way.
func buildMountExpressions(mounts []provider.Mount) []string {
	exprs := []string{".mounts = []"}
	for _, m := range mounts {
		exprs = append(exprs, fmt.Sprintf(
			`.mounts += [{"location": %q, "mountPoint": %q, "writable": %t}]`,
			m.HostPath, m.GuestPath, m.Writable))
	}
	return exprs
}

func buildStartArgs(name string) []string { return []string{"start", name} }

// buildStopArgs returns the args for `limactl stop`.
//
// NOTE: opts.Timeout is not translated to anything — `limactl stop` is
// not confirmed to accept a configurable graceful-shutdown timeout the
// way `incus stop --timeout` does. Verify against `limactl stop --help`;
// if a real flag exists, wire it in, otherwise the gap should be
// documented explicitly in lima-setup.md rather than silently ignored
// forever.
func buildStopArgs(name string, opts provider.StopOptions) []string {
	args := []string{"stop", name}
	if opts.Force {
		args = append(args, "--force")
	}
	return args
}

// buildDeleteArgs returns the args for `limactl delete`.
//
// NOTE: unverified whether --force is required to delete a *running*
// instance (auto-stop-then-delete) or only relaxes some other check —
// confirm against `limactl delete --help`.
func buildDeleteArgs(name string, force bool) []string {
	args := []string{"delete", name}
	if force {
		args = append(args, "--force")
	}
	return args
}

func buildListArgs() []string { return []string{"list", "--json"} }

// buildListOneArgs returns the args for a single-instance status query.
//
// NOTE: unverified that `limactl list <name> --json` accepts a positional
// instance-name filter the way `incus list <name>` does. If it doesn't,
// Status() must fetch the full --json output and filter client-side
// instead — a change local to lima.go; this builder's signature doesn't
// need to change either way.
func buildListOneArgs(name string) []string { return []string{"list", name, "--json"} }

// buildExecArgs returns the args for a one-shot `limactl shell` exec.
// root=true prefixes the command with `sudo -n` (fail rather than hang on
// an unexpected password prompt) rather than passing any uid/gid flags —
// unlike Incus, Lima's shell already resolves to the provisioned guest
// user on its own, so there is no execUser/uid/home readback step here.
func buildExecArgs(name string, command []string, root bool) []string {
	args := []string{"shell", name, "--"}
	if root {
		args = append(args, "sudo", "-n")
	}
	return append(args, command...)
}

// buildShellArgs returns the args for an interactive `limactl shell`.
//
// NOTE: assumes `limactl shell <name>` with no trailing command spawns an
// interactive login shell as the configured guest user, and that `--` is
// the correct/required separator before a trailing command the same way
// ssh/incus exec use it. Verify against `limactl shell --help`.
func buildShellArgs(name string, root bool) []string {
	if root {
		return []string{"shell", name, "--", "sudo", "-i"}
	}
	return []string{"shell", name}
}

// withWorkdir puts `--workdir <dir>` on arguments from buildExecArgs or
// buildShellArgs, before the instance name where limactl reads its own
// flags. limactl runs `cd <dir> || exit 1` before the command, so a
// missing directory fails the command instead of running it elsewhere.
func withWorkdir(args []string, workdir string) []string {
	if workdir == "" || len(args) == 0 {
		return args
	}
	out := []string{args[0], "--workdir", workdir}
	return append(out, args[1:]...)
}

// checkTTY reports a TTY mode limactl can't honour. `limactl shell` has
// no flag for it: it asks ssh for a terminal exactly when its own stdout
// is one, so the only way to get the mode asked for is for stdout to
// match it.
func checkTTY(mode provider.TTYMode, stdout io.Writer) error {
	term := isTerminal(stdout)
	switch {
	case mode == provider.TTYForce && !term:
		return fmt.Errorf("lima: --tty needs agentctl's output to be a terminal: limactl allocates one exactly when it is")
	case mode == provider.TTYDisable && term:
		return fmt.Errorf("lima: --no-tty needs agentctl's output to be redirected: limactl allocates a terminal whenever it is a terminal")
	}
	return nil
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
