package incus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// fakeRunner records every command it's asked to run and returns
// canned, empty-but-successful results, so incus.go's real dispatch
// methods can be exercised without a real `incus` binary.
//
// agentFailCount/agentFailAlways let tests simulate the in-guest
// incus-agent not being ready yet: they make the `exec <name> -- true`
// readiness probe (see waitForAgent) fail with the same error text real
// Incus returns, either for a fixed number of calls or indefinitely.
//
// userConfigValue is what a `config get <name> user.agentctl-shell-user`
// call returns — empty by default, matching real Incus's behavior for an
// unset custom config key, which resolveExecUser treats as "fall back to
// root". Tests exercising the non-root path set it explicitly.
type fakeRunner struct {
	calls               [][]string
	agentFailCount      int
	agentFailAlways     bool
	userConfigValue     string
	agentConfigValue    string
	agentInstalledValue string
	// listJSON overrides the canned `incus list` response, for tests that
	// need the instance to report devices (see ApplyMountPolicy).
	listJSON string
	// nicACLs is what `config device get <i> eth0 security.acls` reports:
	// "" for an instance whose NIC has no ACL yet.
	nicACLs string
	// networkPolicyValue is the recorded policy, networkPolicyConfigKey.
	networkPolicyValue string
	// failOn, if set, makes Run fail every call it returns true for.
	failOn func(args []string) bool
	// pkgMgr is what detect-pkgmgr.sh reports back. "" means apt (the
	// common case); "dnf"/"apk" select the other families; "none" makes
	// the script report an empty value, as it does on an image with no
	// package manager agentctl drives; any other value exercises the
	// unsupported-manager path.
	pkgMgr string
	// installFailCode, when non-zero, makes install-packages.sh exit with
	// that code so the failure path can be tested.
	installFailCode int
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.failOn != nil && f.failOn(args) {
		return nil, []byte("Error: injected"), errors.New("exit status 1")
	}
	if isAgentProbe(args) && (f.agentFailAlways || f.agentFailCount > 0) {
		if f.agentFailCount > 0 {
			f.agentFailCount--
		}
		return nil, []byte("Error: " + agentNotRunningMsg), errors.New("exit status 1")
	}
	if len(args) > 0 && args[0] == "list" {
		if f.listJSON != "" {
			return []byte(f.listJSON), nil, nil
		}
		// Enough to satisfy Status()/List()'s JSON parsing so callers
		// that chain a status query (e.g. Create's trailing lookup)
		// succeed against this fake.
		return []byte(`[{"name":"demo","status":"Running"}]`), nil, nil
	}
	if len(args) >= 3 && args[0] == "config" && args[1] == "device" && args[2] == "get" {
		return []byte(f.nicACLs), nil, nil
	}
	if len(args) >= 2 && args[0] == "config" && args[1] == "get" {
		switch args[len(args)-1] {
		case userConfigKey:
			return []byte(f.userConfigValue), nil, nil
		case agentConfigKey:
			return []byte(f.agentConfigValue), nil, nil
		case agentInstalledConfigKey:
			return []byte(f.agentInstalledValue), nil, nil
		case networkPolicyConfigKey:
			return []byte(f.networkPolicyValue), nil, nil
		}
	}
	return []byte("[]"), nil, nil
}

func isAgentProbe(args []string) bool {
	return len(args) == 4 && args[0] == "exec" && args[2] == "--" && args[3] == "true"
}

// RunStream fakes the three stdin-piped `sh -s` provisioning calls.
//
// Which one is running can't be told from argv alone —
// bootstrapUserCommand and installPackagesCommand are both
// {"sh","-s","--",...} — so the fake reads the piped script and dispatches
// on that, exactly the way the guest would. The script content is also
// what makes this a real check: a test passes only if the provider piped
// the script it claims to be running.
func (f *fakeRunner) RunStream(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	f.calls = append(f.calls, append([]string{name}, args...))

	var script string
	if stdin != nil {
		if data, err := io.ReadAll(stdin); err == nil {
			script = string(data)
		}
	}
	if f.installFailCode != 0 && script == installPackagesScript {
		if w, ok := stderr.(*bytes.Buffer); ok {
			w.WriteString("Error: Unable to find a match: no-such-package\n")
		}
		return f.installFailCode, nil
	}

	reply := func(s string) {
		if w, ok := stdout.(*bytes.Buffer); ok {
			w.WriteString(s)
		}
	}
	switch script {
	case bootstrapUserScript:
		// Mirrors the real script's last line, so provisionDefaultUser has
		// something to parse: the host uid it was given, else 1500.
		uid := "1500"
		if n := len(args); n >= 3 && args[n-3] == "--" {
			uid = args[n-1]
		}
		reply("AGENTCTL_UID=" + uid + "\n")
	case detectPkgMgrScript:
		mgr := f.pkgMgr
		switch mgr {
		case "":
			mgr = "apt"
		case "none":
			// What the real script prints on an image with no package
			// manager it drives: an empty value, exit 0.
			mgr = ""
		}
		reply("AGENTCTL_PKGMGR=" + mgr + "\n")
	}
	return 0, nil
}

// TestRealDispatch_MatchesPreview is the guard against preview output
// drifting from what actually executes: for each lifecycle/interactive
// operation, it runs the real Provider method against a fakeRunner and
// asserts the recorded command equals what the corresponding Preview*
// method reports.
func TestRealDispatch_MatchesPreview(t *testing.T) {
	ctx := context.Background()

	t.Run("Start", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		if err := p.Start(ctx, "demo"); err != nil {
			t.Fatalf("Start: %v", err)
		}
		want := append([]string{binary}, p.PreviewStart("demo")[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("Stop", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		opts := provider.StopOptions{Force: true}
		if err := p.Stop(ctx, "demo", opts); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		want := append([]string{binary}, p.PreviewStop("demo", opts)[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("Delete", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		if err := p.Delete(ctx, "demo", true); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		preview := p.PreviewDelete("demo", true)
		if len(fr.calls) != len(preview) {
			t.Fatalf("Delete ran %v, preview shows %v", fr.calls, preview)
		}
		for i, c := range preview {
			if want := append([]string{binary}, c.Args...); !reflect.DeepEqual(fr.calls[i], want) {
				t.Errorf("call %d = %v, want %v", i, fr.calls[i], want)
			}
		}
	})

	t.Run("Exec", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		opts := provider.ExecOptions{Command: []string{"echo", "hi"}}
		// Compute the expected command via Preview *before* the real
		// dispatch: PreviewExec now also does a (fake) config-get read,
		// and doing it first keeps the real RunStream call as fr.calls'
		// last entry, which assertLastCall relies on.
		wantCmds, err := p.PreviewExec(ctx, "demo", opts)
		if err != nil {
			t.Fatalf("PreviewExec: %v", err)
		}
		if _, err := p.Exec(ctx, "demo", opts); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		want := append([]string{binary}, wantCmds[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("Shell", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		opts := provider.ShellOptions{}
		wantCmds, err := p.PreviewShell(ctx, "demo", opts)
		if err != nil {
			t.Fatalf("PreviewShell: %v", err)
		}
		if err := p.Shell(ctx, "demo", opts); err != nil {
			t.Fatalf("Shell: %v", err)
		}
		want := append([]string{binary}, wantCmds[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("View", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		if err := p.View(ctx, "demo", provider.ViewOptions{}); err != nil {
			t.Fatalf("View: %v", err)
		}
		want := append([]string{binary}, p.PreviewView("demo", provider.ViewOptions{})[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("ImagePull", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		if err := p.ImagePull(ctx, "images:ubuntu/24.04"); err != nil {
			t.Fatalf("ImagePull: %v", err)
		}
		want := append([]string{binary}, p.PreviewImagePull("images:ubuntu/24.04")[0].Args...)
		assertLastCall(t, fr, want)
	})
}

func assertLastCall(t *testing.T, fr *fakeRunner, want []string) {
	t.Helper()
	if len(fr.calls) == 0 {
		t.Fatal("expected at least one recorded call")
	}
	got := fr.calls[len(fr.calls)-1]
	if !reflect.DeepEqual(got, want) {
		t.Errorf("last call = %v, want %v", got, want)
	}
}

// shrinkAgentWait overrides the package-level agent-readiness timing so
// tests exercising waitForAgent don't have to wait out the real 30s
// default, restoring the originals on cleanup.
func shrinkAgentWait(t *testing.T) {
	t.Helper()
	origTimeout, origPoll := agentReadyTimeout, agentPollInterval
	agentReadyTimeout = 100 * time.Millisecond
	agentPollInterval = 5 * time.Millisecond
	t.Cleanup(func() {
		agentReadyTimeout, agentPollInterval = origTimeout, origPoll
	})
}

func TestExec_WaitsForAgentBeforeRunning(t *testing.T) {
	shrinkAgentWait(t)
	fr := &fakeRunner{agentFailCount: 2}
	p := NewWithRunner(fr).(*Provider)
	var stderr bytes.Buffer
	opts := provider.ExecOptions{Command: []string{"echo", "hi"}, Stderr: &stderr}

	code, err := p.Exec(context.Background(), "demo", opts)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if code != 0 {
		t.Errorf("code = %d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "waiting for the VM agent") {
		t.Errorf("stderr = %q, want a heads-up about waiting for the agent", stderr.String())
	}
	// The real exec must have actually run, as the last recorded call.
	want := append([]string{binary}, buildExecArgs("demo", opts.Command, nil)...)
	assertLastCall(t, fr, want)
}

func TestShell_WaitsForAgentBeforeRunning(t *testing.T) {
	shrinkAgentWait(t)
	fr := &fakeRunner{agentFailCount: 1}
	p := NewWithRunner(fr).(*Provider)

	if err := p.Shell(context.Background(), "demo", provider.ShellOptions{}); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	want := append([]string{binary}, buildShellArgs("demo", nil)...)
	assertLastCall(t, fr, want)
}

func TestExec_AgentNeverReady_TimesOutWithoutRunningCommand(t *testing.T) {
	shrinkAgentWait(t)
	fr := &fakeRunner{agentFailAlways: true}
	p := NewWithRunner(fr).(*Provider)

	_, err := p.Exec(context.Background(), "demo", provider.ExecOptions{Command: []string{"echo", "hi"}})
	if err == nil {
		t.Fatal("expected an error once the agent never becomes ready")
	}
	if !strings.Contains(err.Error(), "did not become ready") {
		t.Errorf("error = %q, want it to explain the agent timed out", err.Error())
	}
	// The real command must never have been attempted.
	realArgs := buildExecArgs("demo", []string{"echo", "hi"}, nil)
	for _, c := range fr.calls {
		if reflect.DeepEqual(c[1:], realArgs) {
			t.Errorf("real exec command was run despite the agent never becoming ready: %v", c)
		}
	}
}

func TestExec_UnrelatedAgentProbeErrorFailsFast(t *testing.T) {
	fr := &unrelatedErrorRunner{}
	p := NewWithRunner(fr).(*Provider)

	_, err := p.Exec(context.Background(), "demo", provider.ExecOptions{Command: []string{"echo", "hi"}})
	if err == nil {
		t.Fatal("expected the unrelated error to propagate immediately")
	}
	if strings.Contains(err.Error(), "did not become ready") {
		t.Error("an unrelated error must not be reported as an agent-readiness timeout")
	}
	if fr.calls != 1 {
		t.Errorf("expected exactly one probe attempt (fail fast, no retry), got %d", fr.calls)
	}
}

// unrelatedErrorRunner always fails the agent probe with an error that
// has nothing to do with agent readiness, to verify waitForAgent doesn't
// retry (and thus doesn't mask) errors it shouldn't.
type unrelatedErrorRunner struct{ calls int }

func (r *unrelatedErrorRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	r.calls++
	return nil, []byte("Error: instance not found"), errors.New("exit status 1")
}

func (r *unrelatedErrorRunner) RunStream(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}

func TestExec_NonRootUser_UsesResolvedUIDAndHome(t *testing.T) {
	fr := &fakeRunner{userConfigValue: "claude:1500:/home/claude"}
	p := NewWithRunner(fr).(*Provider)

	if _, err := p.Exec(context.Background(), "demo", provider.ExecOptions{Command: []string{"true"}}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	want := append([]string{binary}, buildExecArgs("demo", []string{"true"}, testUser())...)
	assertLastCall(t, fr, want)
}

func TestExec_RootFlag_SkipsResolvedUser(t *testing.T) {
	fr := &fakeRunner{userConfigValue: "claude:1500:/home/claude"}
	p := NewWithRunner(fr).(*Provider)

	if _, err := p.Exec(context.Background(), "demo", provider.ExecOptions{Command: []string{"true"}, Root: true}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	want := append([]string{binary}, buildExecArgs("demo", []string{"true"}, nil)...)
	assertLastCall(t, fr, want)
	for _, c := range fr.calls {
		if len(c) >= 3 && c[0] == "config" && c[1] == "get" {
			t.Errorf("--root should skip the user-config lookup entirely, got call: %v", c)
		}
	}
}

func TestCreate_ProvisionsDefaultUser(t *testing.T) {
	fr := &fakeRunner{}
	p := NewWithRunner(fr).(*Provider)

	if _, err := p.Create(context.Background(), provider.InstanceSpec{Name: "demo", Image: "images:ubuntu/24.04"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	var sawBootstrap, sawConfigSet bool
	for _, c := range fr.calls {
		if len(c) >= 2 && c[0] == binary && contains(c, "sh") && contains(c, "agent") {
			sawBootstrap = true
		}
		if len(c) >= 3 && c[1] == "config" && c[2] == "set" {
			sawConfigSet = true
		}
	}
	if !sawBootstrap {
		t.Error("expected Create to run the user-bootstrap script with the default username \"agent\"")
	}
	if !sawConfigSet {
		t.Error("expected Create to record the provisioned user via `incus config set`")
	}
}

func TestCreate_DefaultUser_UsesSpecOverride(t *testing.T) {
	fr := &fakeRunner{}
	p := NewWithRunner(fr).(*Provider)

	if _, err := p.Create(context.Background(), provider.InstanceSpec{
		Name: "demo", Image: "images:ubuntu/24.04", DefaultUser: "claude",
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	found := false
	for _, c := range fr.calls {
		if contains(c, "sh") && contains(c, "claude") {
			found = true
		}
	}
	if !found {
		t.Error("expected Create to bootstrap the DefaultUser (\"claude\") from InstanceSpec, not the generic default")
	}
}

func TestSetAgentRequested_DispatchesConfigSet(t *testing.T) {
	fr := &fakeRunner{}
	p := NewWithRunner(fr).(*Provider)

	if err := p.SetAgentRequested(context.Background(), "demo", "claude"); err != nil {
		t.Fatalf("SetAgentRequested: %v", err)
	}
	want := []string{binary, "config", "set", "demo", "user.agentctl-agent=claude"}
	assertLastCall(t, fr, want)
}

func TestMarkAgentInstalled_DispatchesConfigSet(t *testing.T) {
	fr := &fakeRunner{}
	p := NewWithRunner(fr).(*Provider)

	if err := p.MarkAgentInstalled(context.Background(), "demo"); err != nil {
		t.Fatalf("MarkAgentInstalled: %v", err)
	}
	want := []string{binary, "config", "set", "demo", "user.agentctl-agent-installed=true"}
	assertLastCall(t, fr, want)
}

func TestPendingAgentInstall(t *testing.T) {
	ctx := context.Background()

	t.Run("nothing requested", func(t *testing.T) {
		fr := &fakeRunner{}
		p := NewWithRunner(fr).(*Provider)
		got, err := p.PendingAgentInstall(ctx, "demo")
		if err != nil {
			t.Fatalf("PendingAgentInstall: %v", err)
		}
		if got != "" {
			t.Errorf("got %q, want \"\" when no agent was ever requested", got)
		}
	})

	t.Run("requested but not installed", func(t *testing.T) {
		fr := &fakeRunner{agentConfigValue: "claude"}
		p := NewWithRunner(fr).(*Provider)
		got, err := p.PendingAgentInstall(ctx, "demo")
		if err != nil {
			t.Fatalf("PendingAgentInstall: %v", err)
		}
		if got != "claude" {
			t.Errorf("got %q, want \"claude\"", got)
		}
	})

	t.Run("requested and installed", func(t *testing.T) {
		fr := &fakeRunner{agentConfigValue: "claude", agentInstalledValue: "true"}
		p := NewWithRunner(fr).(*Provider)
		got, err := p.PendingAgentInstall(ctx, "demo")
		if err != nil {
			t.Fatalf("PendingAgentInstall: %v", err)
		}
		if got != "" {
			t.Errorf("got %q, want \"\" once installed", got)
		}
	})
}

// TestCreate_StartsAndStopsAroundBootstrap is a regression test for a
// real-world failure: `incus exec` (which the user-bootstrap step uses)
// requires a running instance, but a freshly `init`'d instance is
// stopped, so provisioning failed outright with "Error: Instance is not
// running". Create() must start the instance before bootstrapping and
// stop it again afterward, in that order, so `create` still ends with
// the instance stopped (its documented contract) despite needing to run
// exec-based provisioning in between.
func TestCreate_StartsAndStopsAroundBootstrap(t *testing.T) {
	fr := &fakeRunner{}
	p := NewWithRunner(fr).(*Provider)

	if _, err := p.Create(context.Background(), provider.InstanceSpec{Name: "demo", Image: "images:ubuntu/24.04"}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	var startIdx, bootstrapIdx, stopIdx = -1, -1, -1
	for i, c := range fr.calls {
		switch {
		case len(c) >= 2 && c[1] == "start":
			startIdx = i
		case contains(c, "sh") && contains(c, "-s") && bootstrapIdx == -1:
			bootstrapIdx = i
		case len(c) >= 2 && c[1] == "stop":
			stopIdx = i
		}
	}
	if startIdx == -1 || bootstrapIdx == -1 || stopIdx == -1 {
		t.Fatalf("expected start, bootstrap, and stop calls, got %v", fr.calls)
	}
	if !(startIdx < bootstrapIdx && bootstrapIdx < stopIdx) {
		t.Errorf("expected start (%d) < bootstrap (%d) < stop (%d)", startIdx, bootstrapIdx, stopIdx)
	}
	if !contains(fr.calls[stopIdx], "--force") {
		t.Errorf("expected the post-bootstrap stop to be forceful, got %v", fr.calls[stopIdx])
	}
}
