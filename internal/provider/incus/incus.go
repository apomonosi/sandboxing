// Package incus implements agentctl's Linux backend by shelling out to
// the `incus` CLI (not the Incus Go client SDK — see internal/provider.Runner
// for why). This is the milestone's one real, working Provider; Lima and
// Hyper-V ship as capability-table-driven stubs until their own CLIs get
// wired up the same way.
package incus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apomonosi/sandboxing/internal/packages"
	"github.com/apomonosi/sandboxing/internal/provider"
)

const binary = "incus"

// agentNotRunningMsg is the substring Incus includes in its error when
// the in-guest incus-agent hasn't connected yet — most commonly right
// after `start`, before the guest has finished booting and the agent has
// had a chance to come up (reported in practice on Incus 6.23 / Fedora
// 44 immediately following `agentctl start` then `agentctl shell`).
const agentNotRunningMsg = "VM agent isn't currently running"

// defaultUsername is used when InstanceSpec.DefaultUser is empty — i.e.
// no --agent was given, just a plain create.
const defaultUsername = "agent"

// agentReadyTimeout and agentPollInterval bound how long Exec/Shell wait
// for the agent before giving up. Package-level vars (not consts) so
// tests can shrink them instead of waiting out a real 30s timeout.
var (
	agentReadyTimeout = 30 * time.Second
	agentPollInterval = time.Second
)

type Provider struct {
	runner       provider.Runner
	capabilities provider.Table
}

// New builds the Incus provider using the real ExecRunner. It does not
// fail if the `incus` binary is missing — that surfaces naturally as a
// command-not-found error the first time a method actually runs one,
// which keeps New cheap enough to call during provider registration.
func New() (provider.Provider, error) {
	return NewWithRunner(provider.ExecRunner{}), nil
}

// NewWithRunner builds the Incus provider with an injected Runner, for
// tests that want to fake `incus` invocations without a real daemon.
func NewWithRunner(r provider.Runner) provider.Provider {
	return &Provider{runner: r, capabilities: buildCapabilities()}
}

func (p *Provider) Name() string { return "incus" }

func (p *Provider) Capabilities() provider.Table { return p.capabilities }

func (p *Provider) run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	stdout, stderr, err := p.runner.Run(ctx, binary, args...)
	if err != nil {
		return stdout, stderr, fmt.Errorf("incus %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(stderr)))
	}
	return stdout, stderr, nil
}

func (p *Provider) Create(ctx context.Context, spec provider.InstanceSpec) (*provider.Instance, error) {
	if _, _, err := p.run(ctx, append([]string{"init"}, buildInitArgs(spec)...)...); err != nil {
		return nil, err
	}

	if args := buildRootDiskResizeArgs(spec.Name, spec.Resources.DiskSize); args != nil {
		if _, _, err := p.run(ctx, args...); err != nil {
			return nil, fmt.Errorf("resizing root disk: %w", err)
		}
	}

	for _, m := range spec.Mounts {
		if _, _, err := p.run(ctx, buildMountDeviceArgs(spec.Name, m)...); err != nil {
			return nil, fmt.Errorf("adding mount %s: %w", m.GuestPath, err)
		}
	}

	for i, pp := range spec.Overrides.Ports {
		devName := fmt.Sprintf("port%d", i)
		if _, _, err := p.run(ctx, buildPortProxyDeviceArgs(spec.Name, devName, pp)...); err != nil {
			return nil, fmt.Errorf("publishing port %d: %w", pp.HostPort, err)
		}
	}

	// Unrestricted leaves the NIC with the backend's own default
	// connectivity: no ACL is created and none is attached. The escape
	// hatch exists because a sandbox whose policy is wrong is otherwise
	// undebuggable from the inside — no DNS, no egress, nothing to read a
	// log from.
	//
	// deferACL moves that attachment to *after* provisioning, and only
	// when packages were actually requested. Installing them means
	// reaching the distribution's mirrors, which are CDN-backed and
	// rotate their addresses; agentctl's allow rules are resolved host-
	// side at create time and pin the addresses they saw, so a mirror
	// that hands the guest a different edge address than the host got is
	// simply unreachable. Rather than ask every profile to allowlist an
	// unpinnable moving target, provisioning runs against the backend's
	// default connectivity and the policy is attached once it finishes —
	// before the instance is ever handed to its user, and before any
	// agent install runs.
	//
	// The window is real and worth naming: during it the guest has
	// whatever egress the host's bridge allows. Nothing runs in it except
	// the distribution's own package manager and agentctl's two embedded
	// scripts, and the CLI says so on stdout (see create.go) rather than
	// widening the policy silently.
	deferACL := len(spec.Packages) > 0
	applyPolicy := func() error {
		if spec.Overrides.Unrestricted {
			return nil
		}
		if err := p.ApplyNetworkPolicy(ctx, spec.Name, spec.Overrides); err != nil {
			return fmt.Errorf("applying network policy: %w", err)
		}
		return nil
	}
	if !deferACL {
		if err := applyPolicy(); err != nil {
			return nil, err
		}
	}

	// provisionDefaultUser needs `incus exec`, which requires a running
	// instance — a freshly `init`'d instance is stopped. Start it just
	// long enough to provision the user, then stop it again so `create`
	// still keeps its documented contract of not leaving the instance
	// running. A forceful stop is fine here: nothing but the bootstrap
	// script has touched the guest at this point, so there's no graceful-
	// shutdown state worth waiting on, and create() shouldn't be able to
	// hang on an image with unreliable ACPI shutdown support.
	if _, _, err := p.run(ctx, buildStartArgs(spec.Name)...); err != nil {
		return nil, fmt.Errorf("starting instance to provision default user: %w", err)
	}
	if err := p.waitForAgent(ctx, spec.Name, nil); err != nil {
		return nil, fmt.Errorf("waiting for the VM agent to provision default user: %w", err)
	}

	username := spec.DefaultUser
	if username == "" {
		username = defaultUsername
	}
	if err := p.provisionDefaultUser(ctx, spec.Name, username); err != nil {
		return nil, fmt.Errorf("provisioning default user: %w", err)
	}

	if len(spec.Packages) > 0 {
		if err := p.installPackages(ctx, spec.Name, spec.Packages); err != nil {
			return nil, fmt.Errorf("installing packages: %w", err)
		}
	}

	if _, _, err := p.run(ctx, buildStopArgs(spec.Name, provider.StopOptions{Force: true})...); err != nil {
		return nil, fmt.Errorf("stopping instance after provisioning default user: %w", err)
	}

	if deferACL {
		if err := applyPolicy(); err != nil {
			return nil, err
		}
	}

	return p.Status(ctx, spec.Name)
}

// installPackages resolves agentctl's neutral tool names against whatever
// package manager the guest actually has, then installs them as root.
//
// Resolution happens here rather than inside the guest script so the
// mapping table stays in Go where it is testable and reviewable — the
// cost is one extra `incus exec` round trip to ask the guest what it
// runs, which is cheap next to the install itself.
//
// Output is discarded rather than streamed: Provider.Create has no writer
// to stream to, and threading one through the interface for this alone
// would be a large change for a progress bar. stderr is captured so a
// failure names the actual package-manager error instead of just an exit
// code. The CLI prints what it is about to install before calling Create,
// so the silence is at least explained.
func (p *Provider) installPackages(ctx context.Context, name string, tools []string) error {
	mgr, err := p.detectPackageManager(ctx, name)
	if err != nil {
		return err
	}
	resolved, err := packages.Resolve(mgr, tools)
	if err != nil {
		return err
	}
	if len(resolved) == 0 {
		return nil
	}

	var stderr bytes.Buffer
	exitCode, err := p.runner.RunStream(ctx, binary,
		buildExecArgs(name, installPackagesCommand(string(mgr), resolved), nil),
		strings.NewReader(installPackagesScript), io.Discard, &stderr)
	if err != nil {
		return fmt.Errorf("running package install script: %w", err)
	}
	if exitCode != 0 {
		return fmt.Errorf("%s install of [%s] exited %d: %s",
			mgr, strings.Join(resolved, " "), exitCode, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// detectPackageManager asks the guest which package manager it has. An
// image with none that agentctl drives is reported through
// packages.ErrUnsupportedManager, whose message names the distributions
// that do work — more useful than "exit status 1" from a failed install.
func (p *Provider) detectPackageManager(ctx context.Context, name string) (packages.Manager, error) {
	var stdout, stderr bytes.Buffer
	exitCode, err := p.runner.RunStream(ctx, binary,
		buildExecArgs(name, detectPkgMgrCommand(), nil),
		strings.NewReader(detectPkgMgrScript), &stdout, &stderr)
	if err != nil {
		return "", fmt.Errorf("detecting the guest package manager: %w", err)
	}
	if exitCode != 0 {
		return "", fmt.Errorf("detecting the guest package manager: script exited %d: %s", exitCode, strings.TrimSpace(stderr.String()))
	}
	mgr := packages.Manager(parseTaggedLine(stdout.String(), "AGENTCTL_PKGMGR="))
	if mgr == "" {
		return "", packages.ErrUnsupportedManager{}
	}
	return mgr, nil
}

// parseTaggedLine pulls the value out of the single "<prefix><value>" line
// agentctl's embedded scripts use to report back, ignoring anything else
// on stdout (a login banner, a package manager's own chatter).
func parseTaggedLine(stdout, prefix string) string {
	for _, line := range strings.Split(stdout, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			return v
		}
	}
	return ""
}

// provisionDefaultUser runs bootstrapUserScript inside the instance (as
// root — creating a user requires it) to create username as a non-root
// account with passwordless sudo, then records the resulting uid/home in
// Incus's own per-instance config (userConfigKey) so Exec/Shell can look
// it up later without agentctl keeping any state of its own. Safe to call
// on an already-provisioned instance — the script is idempotent.
//
// The user gets the host user's uid when it can (see hostUID): Incus
// shares host folders into the VM with their host owners unchanged, so
// that is what lets the sandbox user into a folder agentctl created for
// it, and lets git accept the review project as its own.
func (p *Provider) provisionDefaultUser(ctx context.Context, name, username string) error {
	var stdout, stderr bytes.Buffer
	want := hostUID()
	exitCode, err := p.runner.RunStream(ctx, binary, buildExecArgs(name, bootstrapUserCommand(username, want), nil),
		strings.NewReader(bootstrapUserScript), &stdout, &stderr)
	if err != nil {
		return fmt.Errorf("running user bootstrap script: %w", err)
	}
	if exitCode != 0 {
		return fmt.Errorf("user bootstrap script exited %d: %s", exitCode, strings.TrimSpace(stderr.String()))
	}
	uid, err := parseBootstrapUID(stdout.String())
	if err != nil {
		return err
	}
	if note := parseTaggedLine(stdout.String(), "AGENTCTL_NOTE="); note != "" {
		fmt.Fprintf(os.Stderr, "agentctl: incus: %s\n", note)
	}
	if want != "" && uid != want {
		fmt.Fprintf(os.Stderr, "agentctl: incus: warning: the sandbox user %s has uid %s, not your uid %s (the image's account with that uid couldn't be moved): "+
			"a host folder that only you may open, such as a workspace agentctl created, is closed to it\n", username, uid, want)
	}
	home := "/home/" + username
	if _, _, err := p.run(ctx, buildSetUserConfigArgs(name, username, uid, home)...); err != nil {
		return fmt.Errorf("recording provisioned user: %w", err)
	}
	return nil
}

// hostUID is the uid of the user running agentctl, for the sandbox user
// to share, when it is a regular user's: not root or a system account,
// not nobody, and not on Windows (where os.Getuid is -1). The bootstrap
// script checks the same range.
func hostUID() string {
	uid := os.Getuid()
	if uid < 1000 || uid >= 60000 {
		return ""
	}
	return strconv.Itoa(uid)
}

func parseBootstrapUID(stdout string) (string, error) {
	if uid := parseTaggedLine(stdout, "AGENTCTL_UID="); uid != "" {
		return uid, nil
	}
	return "", fmt.Errorf("user bootstrap script did not report AGENTCTL_UID (output: %q)", stdout)
}

// resolveExecUser looks up the non-root identity provisionDefaultUser
// recorded for name, or returns nil (root) if root is requested
// explicitly (--root) or if no provisioned user is recorded — e.g. an
// instance created by an older agentctl build. Never errors just because
// nothing was recorded; only a malformed recorded value is an error.
func (p *Provider) resolveExecUser(ctx context.Context, name string, root bool) (*execUser, error) {
	if root {
		return nil, nil
	}
	stdout, _, err := p.run(ctx, buildGetUserConfigArgs(name)...)
	if err != nil {
		return nil, err
	}
	val := strings.TrimSpace(string(stdout))
	if val == "" {
		return nil, nil
	}
	parts := strings.SplitN(val, ":", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed %s config value %q on instance %q", userConfigKey, val, name)
	}
	return &execUser{name: parts[0], uid: parts[1], home: parts[2]}, nil
}

func (p *Provider) Start(ctx context.Context, name string) error {
	_, _, err := p.run(ctx, buildStartArgs(name)...)
	return err
}

func (p *Provider) Stop(ctx context.Context, name string, opts provider.StopOptions) error {
	_, _, err := p.run(ctx, buildStopArgs(name, opts)...)
	return err
}

func (p *Provider) Delete(ctx context.Context, name string, force bool) error {
	if _, _, err := p.run(ctx, buildDeleteArgs(name, force)...); err != nil {
		return err
	}
	// The instance's ACLs outlive it otherwise. Best effort: either may
	// not exist.
	_, _, _ = p.run(ctx, buildACLDeleteArgs(name)...)
	_, _, _ = p.run(ctx, buildACLDeleteNamedArgs(altACLName(name))...)
	return nil
}

func (p *Provider) List(ctx context.Context) ([]provider.Instance, error) {
	stdout, _, err := p.run(ctx, "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var raw []instanceJSON
	if err := json.Unmarshal(stdout, &raw); err != nil {
		return nil, fmt.Errorf("parsing incus list output: %w", err)
	}
	out := make([]provider.Instance, len(raw))
	for i, j := range raw {
		out[i] = toInstance(j)
	}
	return out, nil
}

func (p *Provider) Status(ctx context.Context, name string) (*provider.Instance, error) {
	raw, err := p.inspect(ctx, name)
	if err != nil {
		return nil, err
	}
	inst := toInstance(*raw)
	return &inst, nil
}

// inspect fetches one instance's full JSON, including its device map.
func (p *Provider) inspect(ctx context.Context, name string) (*instanceJSON, error) {
	stdout, _, err := p.run(ctx, buildListOneArgs(name)...)
	if err != nil {
		return nil, err
	}
	var raw []instanceJSON
	if err := json.Unmarshal(stdout, &raw); err != nil {
		return nil, fmt.Errorf("parsing incus list output: %w", err)
	}
	if len(raw) == 0 {
		return nil, provider.ErrNotFound
	}
	return &raw[0], nil
}

// ApplyMountPolicy replaces the instance's agentctl-managed disk devices
// with mounts. Incus binds a disk device's share at boot, so this is
// called against a stopped instance immediately before Start.
//
// Remove-then-add rather than a diff: the set is small, the commands are
// idempotent in effect, and a diff would have to reason about every disk
// option Incus supports to decide whether an existing device still
// matches. Only devices carrying mountDevicePrefix are removed, so a disk
// device the user attached by hand survives untouched.
func (p *Provider) ApplyMountPolicy(ctx context.Context, name string, mounts []provider.Mount) error {
	raw, err := p.inspect(ctx, name)
	if err != nil {
		return err
	}
	existing := make([]string, 0, len(raw.Devices))
	for devName := range raw.Devices {
		if strings.HasPrefix(devName, mountDevicePrefix) {
			existing = append(existing, devName)
		}
	}
	sort.Strings(existing) // deterministic command order for tests and preview
	for _, devName := range existing {
		if _, _, err := p.run(ctx, buildMountDeviceRemoveArgs(name, devName)...); err != nil {
			return fmt.Errorf("removing previous mount device %s: %w", devName, err)
		}
	}
	for _, m := range mounts {
		if _, _, err := p.run(ctx, buildMountDeviceArgs(name, m)...); err != nil {
			return fmt.Errorf("adding mount %s: %w", m.GuestPath, err)
		}
	}
	return nil
}

func (p *Provider) Exec(ctx context.Context, name string, opts provider.ExecOptions) (int, error) {
	if err := p.waitForAgent(ctx, name, opts.Stderr); err != nil {
		return -1, err
	}
	u, err := p.resolveExecUser(ctx, name, opts.Root)
	if err != nil {
		return -1, fmt.Errorf("resolving default user: %w", err)
	}
	return p.runner.RunStream(ctx, binary, withExecOptions(buildExecArgs(name, opts.Command, u), opts.Workdir, opts.TTY), opts.Stdin, opts.Stdout, opts.Stderr)
}

func (p *Provider) Shell(ctx context.Context, name string, opts provider.ShellOptions) error {
	if err := p.waitForAgent(ctx, name, opts.Stderr); err != nil {
		return err
	}
	u, err := p.resolveExecUser(ctx, name, opts.Root)
	if err != nil {
		return fmt.Errorf("resolving default user: %w", err)
	}
	_, err = p.runner.RunStream(ctx, binary, withExecOptions(buildShellArgs(name, u), opts.Workdir, provider.TTYAuto), opts.Stdin, opts.Stdout, opts.Stderr)
	return err
}

// waitForAgent blocks until the guest's incus-agent responds to a
// harmless probe command (`incus exec <name> -- true`), or
// agentReadyTimeout elapses. Only View's SPICE console and the
// daemon-side commands (start/stop/list/...) work without the agent;
// Exec and Shell both need it, since `incus exec` is itself the
// agent-mediated channel.
//
// Any probe error other than "agent not running" is returned
// immediately rather than retried, so a genuinely broken request (wrong
// instance name, instance not running at all, ...) fails fast instead of
// spinning for the full timeout. notify, if non-nil, gets a one-line
// heads-up the first time the agent isn't ready yet, so a multi-second
// wait doesn't look like agentctl hanging.
func (p *Provider) waitForAgent(ctx context.Context, name string, notify io.Writer) error {
	deadline := time.Now().Add(agentReadyTimeout)
	notified := false
	var lastErr error
	for {
		_, _, err := p.run(ctx, "exec", name, "--", "true")
		if err == nil {
			return nil
		}
		if !strings.Contains(err.Error(), agentNotRunningMsg) {
			return err
		}
		lastErr = err
		if !notified && notify != nil {
			fmt.Fprintf(notify, "agentctl: waiting for the VM agent inside %q to start...\n", name)
			notified = true
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("VM agent inside %q did not become ready within %s (the image may not include incus-agent support): %w",
				name, agentReadyTimeout, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(agentPollInterval):
		}
	}
}

// View spawns Incus's native SPICE console against the instance's own
// display, never the guest's X server — see docs/user/view-and-console.md
// for why raw X11 forwarding is deliberately excluded from agentctl.
func (p *Provider) View(ctx context.Context, name string, opts provider.ViewOptions) error {
	var stdout, stderr bytes.Buffer
	_, err := p.runner.RunStream(ctx, binary, buildViewArgs(name), nil, &stdout, &stderr)
	return err
}

func (p *Provider) SnapshotCreate(ctx context.Context, name, snapshotName string) error {
	_, _, err := p.run(ctx, "snapshot", "create", name, snapshotName)
	return err
}

func (p *Provider) SnapshotList(ctx context.Context, name string) ([]provider.Snapshot, error) {
	stdout, _, err := p.run(ctx, "query", fmt.Sprintf("/1.0/instances/%s/snapshots?recursion=1", name))
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Name      string `json:"name"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(stdout, &raw); err != nil {
		return nil, fmt.Errorf("parsing snapshot list: %w", err)
	}
	out := make([]provider.Snapshot, len(raw))
	for i, s := range raw {
		out[i] = provider.Snapshot{Name: s.Name}
	}
	return out, nil
}

func (p *Provider) SnapshotRestore(ctx context.Context, name, snapshotName string) error {
	_, _, err := p.run(ctx, "snapshot", "restore", name, snapshotName)
	return err
}

func (p *Provider) SnapshotDelete(ctx context.Context, name, snapshotName string) error {
	_, _, err := p.run(ctx, "snapshot", "delete", name, snapshotName)
	return err
}

// ApplyNetworkPolicy resolves domain-based allow rules to IP addresses
// (a best-effort snapshot, not dynamic DNS-aware filtering — see the
// doc comment on networkACLCommands) and applies the resulting Incus
// network ACL, replacing any previous one for this instance, then
// records the policy on the instance (networkPolicyConfigKey).
//
// The first apply creates the ACL and attaches it. A later one, to an
// instance whose NIC already carries agentctl's ACL, builds the new ACL
// under the other of the instance's two ACL names, points the NIC at it,
// and only then deletes the old one: at no point does the instance run
// with no ACL or a partly built one.
func (p *Provider) ApplyNetworkPolicy(ctx context.Context, name string, policy provider.NetworkPolicy) error {
	resolved := resolveAllowRules(policy.Allow)
	for _, line := range denyLANDrops(policy, resolved) {
		fmt.Fprintln(os.Stderr, "agentctl: incus: "+line)
	}
	current, err := p.attachedACL(ctx, name)
	if err != nil {
		return err
	}
	if current == "" {
		// Best-effort cleanup of a stale ACL from an earlier instance of
		// the same name; ignore errors since it may not exist.
		_, _, _ = p.run(ctx, buildACLDeleteArgs(name)...)
		for _, args := range networkACLCommands(name, policy, resolved) {
			if _, _, err := p.run(ctx, args...); err != nil {
				return err
			}
		}
	} else {
		next := aclName(name)
		if current == next {
			next = altACLName(name)
		}
		_, _, _ = p.run(ctx, buildACLDeleteNamedArgs(next)...)
		for _, args := range aclRuleCommands(next, policy, resolved) {
			if _, _, err := p.run(ctx, args...); err != nil {
				_, _, _ = p.run(ctx, buildACLDeleteNamedArgs(next)...)
				return fmt.Errorf("building the new ACL (the old one is still in force): %w", err)
			}
		}
		if _, _, err := p.run(ctx, buildSetNICACLArgs(name, next)...); err != nil {
			_, _, _ = p.run(ctx, buildACLDeleteNamedArgs(next)...)
			return fmt.Errorf("switching the instance to the new ACL (the old one is still in force): %w", err)
		}
		if _, _, err := p.run(ctx, buildACLDeleteNamedArgs(current)...); err != nil {
			fmt.Fprintf(os.Stderr, "agentctl: incus: the new ACL is in force, but the old one (%s) couldn't be deleted: %v\n", current, err)
		}
	}
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	if _, _, err := p.run(ctx, buildSetConfigArgs(name, networkPolicyConfigKey, string(data))...); err != nil {
		return fmt.Errorf("recording the applied network policy: %w", err)
	}
	return nil
}

// attachedACL returns the agentctl ACL on the instance's NIC, or "" if
// the NIC has none (a first apply: until then eth0 is the profile's
// device, which has no security.acls). ACLs agentctl didn't put there
// are an error rather than something to replace.
func (p *Provider) attachedACL(ctx context.Context, name string) (string, error) {
	stdout, _, err := p.run(ctx, buildGetNICACLArgs(name)...)
	if err != nil {
		return "", nil
	}
	v := strings.TrimSpace(string(stdout))
	switch v {
	case "":
		return "", nil
	case aclName(name), altACLName(name):
		return v, nil
	}
	return "", fmt.Errorf("instance %s's eth0 has ACLs agentctl didn't set (security.acls=%s); not replacing them", name, v)
}

// AppliedNetworkPolicy reads back the policy ApplyNetworkPolicy recorded.
func (p *Provider) AppliedNetworkPolicy(ctx context.Context, name string) (provider.NetworkPolicy, bool, error) {
	stdout, _, err := p.run(ctx, buildGetConfigArgs(name, networkPolicyConfigKey)...)
	if err != nil {
		return provider.NetworkPolicy{}, false, err
	}
	v := strings.TrimSpace(string(stdout))
	if v == "" {
		return provider.NetworkPolicy{}, false, nil
	}
	var policy provider.NetworkPolicy
	if err := json.Unmarshal([]byte(v), &policy); err != nil {
		return provider.NetworkPolicy{}, false, fmt.Errorf("reading the recorded network policy: %w", err)
	}
	return policy, true, nil
}

// resolveAllowRules resolves each AllowRule's domain to its current IPs
// via normal DNS lookup. A leading "*." wildcard is stripped and only the
// apex domain is resolved — matching the exact set of hosts behind a
// wildcard is not something IP-based ACLs can express, and is called out
// as a known limitation in docs/admin/security-model.md.
//
// That limitation bites harder than "known limitation" suggests, so it is
// worth stating plainly: a "*.example.com" rule allows the address of
// example.com and nothing else. If the hosts you care about are
// subdomains — api.example.com, cdn.example.com — the rule permits an
// address none of them use, and they stay blocked while the policy looks
// like it covers them. This cost a live debugging session on Fedora 44:
// --agent=claude carried "*.anthropic.com", which allowed the marketing
// site while api.anthropic.com, the endpoint every request goes to,
// remained unreachable. Name concrete hosts.
func resolveAllowRules(rules []provider.AllowRule) map[string][]string {
	out := make(map[string][]string, len(rules))
	for _, rule := range rules {
		host := strings.TrimPrefix(rule.Domain, "*.")
		ips, err := net.LookupHost(host)
		if err != nil {
			continue // best-effort: an unresolvable domain simply gets no allow rule
		}
		out[rule.Domain] = ips
	}
	return out
}

func (p *Provider) SetAgentRequested(ctx context.Context, name, agentName string) error {
	_, _, err := p.run(ctx, buildSetConfigArgs(name, agentConfigKey, agentName)...)
	return err
}

func (p *Provider) MarkAgentInstalled(ctx context.Context, name string) error {
	_, _, err := p.run(ctx, buildSetConfigArgs(name, agentInstalledConfigKey, "true")...)
	return err
}

func (p *Provider) PendingAgentInstall(ctx context.Context, name string) (string, error) {
	stdout, _, err := p.run(ctx, buildGetConfigArgs(name, agentConfigKey)...)
	if err != nil {
		return "", err
	}
	requested := strings.TrimSpace(string(stdout))
	if requested == "" {
		return "", nil
	}
	stdout, _, err = p.run(ctx, buildGetConfigArgs(name, agentInstalledConfigKey)...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(stdout)) != "" {
		return "", nil
	}
	return requested, nil
}

func (p *Provider) ImagePull(ctx context.Context, ref string) error {
	_, _, err := p.run(ctx, buildImagePullArgs(ref)...)
	return err
}

func (p *Provider) ImageBuild(ctx context.Context, spec provider.ImageBuildSpec) (string, error) {
	return "", provider.StatusError(p.capabilities.Get(provider.FeatureImageBuild))
}

func (p *Provider) Logs(ctx context.Context, name string, opts provider.LogOptions) (io.ReadCloser, error) {
	return nil, provider.StatusError(p.capabilities.Get(provider.FeatureLogsNetwork))
}
