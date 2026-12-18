package lima

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// fakeRunner records every command it's asked to run and returns canned,
// empty-but-successful results, so lima.go's real dispatch methods can be
// exercised without a real `limactl` binary. Mirrors
// internal/provider/incus/incus_test.go's fakeRunner.
type fakeRunner struct {
	calls           [][]string
	readyFailCount  int
	readyFailAlways bool
	templates       string // canned `create --list-templates` output
	listJSON        string // canned `list`/`list <name>` response; defaults to one running "demo" instance with no mounts
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if isReadyProbe(args) && (f.readyFailAlways || f.readyFailCount > 0) {
		if f.readyFailCount > 0 {
			f.readyFailCount--
		}
		return nil, []byte("guest not reachable"), errors.New("exit status 1")
	}
	if len(args) == 2 && args[0] == "create" && args[1] == "--list-templates" {
		return []byte(f.templates), nil, nil
	}
	if len(args) > 0 && args[0] == "list" {
		if f.listJSON != "" {
			return []byte(f.listJSON), nil, nil
		}
		return []byte(`[{"name":"demo","status":"Running","config":{"mounts":[]}}]`), nil, nil
	}
	return []byte("[]"), nil, nil
}

func isReadyProbe(args []string) bool {
	return len(args) == 4 && args[0] == "shell" && args[2] == "--" && args[3] == "true"
}

func (f *fakeRunner) RunStream(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	return 0, nil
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

// TestRealDispatch_MatchesPreview is the guard against preview output
// drifting from what actually executes — same role as Incus's own test
// of the same name.
func TestRealDispatch_MatchesPreview(t *testing.T) {
	ctx := context.Background()

	t.Run("Create", func(t *testing.T) {
		fr := &fakeRunner{}
		p, _ := newTestProvider(t, fr, false)
		spec := provider.InstanceSpec{Name: "demo", Image: "template://ubuntu-lts"}
		if _, err := p.Create(ctx, spec); err != nil {
			t.Fatalf("Create: %v", err)
		}
		want := append([]string{binary}, p.PreviewCreate(spec)[0].Args...)
		if len(fr.calls) == 0 || !reflect.DeepEqual(fr.calls[0], want) {
			t.Errorf("first call = %v, want %v", fr.calls[0], want)
		}
	})

	t.Run("Start", func(t *testing.T) {
		fr := &fakeRunner{}
		p, _ := newTestProvider(t, fr, false)
		if err := p.Start(ctx, "demo"); err != nil {
			t.Fatalf("Start: %v", err)
		}
		want := append([]string{binary}, p.PreviewStart("demo")[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("Stop", func(t *testing.T) {
		fr := &fakeRunner{}
		p, _ := newTestProvider(t, fr, false)
		opts := provider.StopOptions{Force: true}
		if err := p.Stop(ctx, "demo", opts); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		want := append([]string{binary}, p.PreviewStop("demo", opts)[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("Delete", func(t *testing.T) {
		t.Setenv("AGENTCTL_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
		fr := &fakeRunner{}
		p, _ := newTestProvider(t, fr, false)
		if err := p.Delete(ctx, "demo", true); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		want := append([]string{binary}, p.PreviewDelete("demo", true)[0].Args...)
		assertLastCall(t, fr, want)
	})

	t.Run("Exec", func(t *testing.T) {
		fr := &fakeRunner{}
		p, _ := newTestProvider(t, fr, false)
		opts := provider.ExecOptions{Command: []string{"echo", "hi"}}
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
		p, _ := newTestProvider(t, fr, false)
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
}

// TestCreate_DoesNotStartOrStopInstance is a regression test for the
// simplification described in lima.go's Create doc comment: unlike
// Incus, Lima's Create() must never start or stop the instance, since the
// non-root user comes from cloud-init at first boot, not a bootstrap step
// Create() runs itself.
func TestCreate_DoesNotStartOrStopInstance(t *testing.T) {
	fr := &fakeRunner{}
	p, _ := newTestProvider(t, fr, false)

	if _, err := p.Create(context.Background(), provider.InstanceSpec{Name: "demo", Image: "template://ubuntu-lts"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(fr.calls) != 2 {
		t.Fatalf("expected exactly 2 calls (create + status lookup), got %d: %v", len(fr.calls), fr.calls)
	}
	for _, c := range fr.calls {
		if contains(c, "start") || contains(c, "stop") {
			t.Errorf("Create must not start or stop the instance, got call: %v", c)
		}
	}
}

func contains(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// limaInstanceWithMounts writes a lima.yaml declaring ownMounts (YAML list
// items) into a fresh instance directory, and returns a fakeRunner whose
// `limactl list` reports that directory with effectiveMounts (JSON array
// items) as Lima's merged configuration.
func limaInstanceWithMounts(t *testing.T, ownMounts, effectiveMounts string) *fakeRunner {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lima.yaml"), []byte("cpus: 2\nmounts:\n"+ownMounts), 0o644); err != nil {
		t.Fatal(err)
	}
	return &fakeRunner{listJSON: `[{"name":"demo","status":"Stopped","dir":` + strconv.Quote(dir) +
		`,"config":{"mounts":[` + effectiveMounts + `]}}]`}
}

func assertNotStarted(t *testing.T, fr *fakeRunner) {
	t.Helper()
	for _, c := range fr.calls {
		if reflect.DeepEqual(c[1:], buildStartArgs("demo")) {
			t.Errorf("limactl start was run anyway: %v", c)
		}
	}
}

func TestStart_AllowsTheInstancesOwnMounts(t *testing.T) {
	fr := limaInstanceWithMounts(t,
		"- location: /src/alpha\n  mountPoint: /workspace\n  writable: true\n",
		`{"location":"/src/alpha","mountPoint":"/workspace","writable":true}`)
	p, _ := newTestProvider(t, fr, false)

	if err := p.Start(context.Background(), "demo"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	assertLastCall(t, fr, append([]string{binary}, buildStartArgs("demo")...))
}

// TestStart_RefusesMountsLimaMergesIn is the regression test for a
// sandbox seeing host directories nobody named to agentctl: here, the
// home directory a ~/.lima/_config/default.yaml adds to every instance.
func TestStart_RefusesMountsLimaMergesIn(t *testing.T) {
	fr := limaInstanceWithMounts(t,
		"- location: /src/alpha\n  mountPoint: /workspace\n  writable: true\n",
		`{"location":"/src/alpha","mountPoint":"/workspace","writable":true},`+
			`{"location":"/Users/you","mountPoint":"/Users/you","writable":false}`)
	p, _ := newTestProvider(t, fr, false)

	err := p.Start(context.Background(), "demo")
	if err == nil || !strings.Contains(err.Error(), "would mount /Users/you at /Users/you (read-only)") {
		t.Fatalf("Start() = %v, want it refused for mounting the home directory", err)
	}
	assertNotStarted(t, fr)
}

// TestStart_RefusesForwarding is the regression test for a sandbox getting
// the host's SSH agent or X11 display through Lima: create turns both off
// in the instance's own configuration, but an override.yaml can turn either
// back on for every instance. Each "ssh" object is what Lima v2.2.1
// reports.
func TestStart_RefusesForwarding(t *testing.T) {
	cases := []struct {
		name    string
		ssh     string
		wantErr string // substring; "" means Start goes ahead
	}{
		{
			name: "both off",
			ssh:  `{"localPort":0,"loadDotSSHPubKeys":false,"forwardAgent":false,"forwardX11":false,"forwardX11Trusted":false}`,
		},
		{
			name:    "override.yaml turns agent forwarding on",
			ssh:     `{"localPort":0,"loadDotSSHPubKeys":false,"forwardAgent":true,"forwardX11":false,"forwardX11Trusted":false}`,
			wantErr: "would forward the host's SSH agent",
		},
		{
			name:    "override.yaml turns X11 forwarding on",
			ssh:     `{"localPort":0,"loadDotSSHPubKeys":false,"forwardAgent":false,"forwardX11":true,"forwardX11Trusted":false}`,
			wantErr: "would forward the host's X11 display",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fr := &fakeRunner{listJSON: `[{"name":"demo","status":"Stopped","dir":"/lima/demo","config":{"ssh":` + tc.ssh + `}}]`}
			p := NewWithRunner(fr).(*Provider)

			err := p.Start(context.Background(), "demo")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				assertLastCall(t, fr, append([]string{binary}, buildStartArgs("demo")...))
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Start() = %v, want it refused with %q", err, tc.wantErr)
			}
			assertNotStarted(t, fr)
		})
	}
}

// TestStart_RefusesHostChannels is the regression test for a sandbox
// reaching back to the host through Lima's own configuration: a reverse
// socket forward or a copyToHost entry, which default.yaml and
// override.yaml merge into every instance. The entries are what Lima
// v2.2.1 reports.
func TestStart_RefusesHostChannels(t *testing.T) {
	const published = `{"guestIPMustBeZero":false,"guestIP":"127.0.0.1","guestPort":80,"guestPortRange":[80,80],"hostIP":"127.0.0.1","hostPort":8080,"hostPortRange":[8080,8080],"proto":"tcp"}`
	cases := []struct {
		name    string
		config  string
		wantErr string // substring; "" means Start goes ahead
	}{
		{
			name:   "a published port",
			config: `{"portForwards":[` + published + `],"copyToHost":[]}`,
		},
		{
			name: "default.yaml forwards a host socket in",
			config: `{"portForwards":[` + published + `,{"guestIPMustBeZero":false,"guestIP":"127.0.0.1","guestPortRange":[1,65535],` +
				`"guestSocket":"/run/user/1000/gpg-agent.sock","hostIP":"127.0.0.1","hostPortRange":[0,0],"hostSocket":"/home/u/.gnupg/S.gpg-agent.extra","proto":"any","reverse":true}]}`,
			wantErr: "would forward the host socket /home/u/.gnupg/S.gpg-agent.extra",
		},
		{
			name:    "default.yaml copies a guest file out",
			config:  `{"copyToHost":[{"guest":"/etc/hostname","host":"/home/u/.kube/config"}]}`,
			wantErr: "would copy /etc/hostname",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fr := &fakeRunner{listJSON: `[{"name":"demo","status":"Stopped","dir":"/lima/demo","config":` + tc.config + `}]`}
			p := NewWithRunner(fr).(*Provider)

			err := p.Start(context.Background(), "demo")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				assertLastCall(t, fr, append([]string{binary}, buildStartArgs("demo")...))
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Start() = %v, want it refused with %q", err, tc.wantErr)
			}
			assertNotStarted(t, fr)
		})
	}
}

func TestStart_NotFound(t *testing.T) {
	fr := &fakeRunner{listJSON: `[{"name":"other","status":"Stopped","config":{"mounts":[]}}]`}
	p, _ := newTestProvider(t, fr, false)

	if err := p.Start(context.Background(), "demo"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("Start() = %v, want ErrNotFound", err)
	}
	assertNotStarted(t, fr)
}

// shrinkReadyWait overrides the package-level readiness timing so tests
// exercising waitForReady don't have to wait out the real 30s default.
func shrinkReadyWait(t *testing.T) {
	t.Helper()
	origTimeout, origPoll := readyTimeout, readyPollInterval
	readyTimeout = 100 * time.Millisecond
	readyPollInterval = 5 * time.Millisecond
	t.Cleanup(func() {
		readyTimeout, readyPollInterval = origTimeout, origPoll
	})
}

func TestExec_WaitsForReadyBeforeRunning(t *testing.T) {
	shrinkReadyWait(t)
	fr := &fakeRunner{readyFailCount: 2}
	p, _ := newTestProvider(t, fr, false)
	var stderr bytes.Buffer
	opts := provider.ExecOptions{Command: []string{"echo", "hi"}, Stderr: &stderr}

	code, err := p.Exec(context.Background(), "demo", opts)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if code != 0 {
		t.Errorf("code = %d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "waiting for the Lima guest") {
		t.Errorf("stderr = %q, want a heads-up about waiting for the guest", stderr.String())
	}
	want := append([]string{binary}, buildExecArgs("demo", opts.Command, false)...)
	assertLastCall(t, fr, want)
}

func TestExec_ReadyNeverBeforeTimeout(t *testing.T) {
	shrinkReadyWait(t)
	fr := &fakeRunner{readyFailAlways: true}
	p, _ := newTestProvider(t, fr, false)

	_, err := p.Exec(context.Background(), "demo", provider.ExecOptions{Command: []string{"echo", "hi"}})
	if err == nil {
		t.Fatal("expected an error once the guest never becomes reachable")
	}
	if !strings.Contains(err.Error(), "did not become reachable") {
		t.Errorf("error = %q, want it to explain the guest timed out", err.Error())
	}
	realArgs := buildExecArgs("demo", []string{"echo", "hi"}, false)
	for _, c := range fr.calls {
		if reflect.DeepEqual(c[1:], realArgs) {
			t.Errorf("real exec command was run despite the guest never becoming reachable: %v", c)
		}
	}
}

// waitForReady deliberately does NOT fail fast on an unrelated probe
// error the way incus.go's waitForAgent does (see lima.go's doc comment
// on waitForReady) — there's no known substring to match against yet, so
// there's nothing to test a fail-fast path against. This comment
// documents that omission explicitly rather than silently leaving it out.

func TestExec_RootFlag_UsesSudoNonInteractive(t *testing.T) {
	fr := &fakeRunner{}
	p, _ := newTestProvider(t, fr, false)

	if _, err := p.Exec(context.Background(), "demo", provider.ExecOptions{Command: []string{"whoami"}, Root: true}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	want := append([]string{binary}, buildExecArgs("demo", []string{"whoami"}, true)...)
	assertLastCall(t, fr, want)
}

func TestShell_RootFlag_UsesSudoDashI(t *testing.T) {
	fr := &fakeRunner{}
	p, _ := newTestProvider(t, fr, false)

	if err := p.Shell(context.Background(), "demo", provider.ShellOptions{Root: true}); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	want := append([]string{binary}, buildShellArgs("demo", true)...)
	assertLastCall(t, fr, want)
}

func TestList_ParsesInstances(t *testing.T) {
	fr := &fakeRunner{listJSON: `[{"name":"a","status":"Running"},{"name":"b","status":"Stopped"}]`}
	p, _ := newTestProvider(t, fr, false)

	got, err := p.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Errorf("List() = %+v, want two instances a/b", got)
	}
}

func TestStatus_NotFound(t *testing.T) {
	fr := &fakeRunner{listJSON: `[]`}
	p, _ := newTestProvider(t, fr, false)

	_, err := p.Status(context.Background(), "missing")
	if !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("Status() error = %v, want ErrNotFound", err)
	}
}

func TestName(t *testing.T) {
	p, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p.Name() != "lima" {
		t.Errorf("Name() = %q, want lima", p.Name())
	}
}

// TestStubbedMethods_ReturnCapabilityError guards that the still-stubbed
// methods (view/snapshot/image-pull/image-build/logs, plus network policy
// off macOS) return the sentinel error matching their capability entry,
// rather than silently no-opping or panicking if called directly
// (bypassing internal/cli's capability gate). The macOS side of network
// policy is covered in network_test.go.
func TestStubbedMethods_ReturnCapabilityError(t *testing.T) {
	fr := &fakeRunner{}
	p, _ := newTestProvider(t, fr, false)
	ctx := context.Background()

	if err := p.View(ctx, "demo", provider.ViewOptions{}); !errors.Is(err, provider.ErrUnderDevelopment) {
		t.Errorf("View() error = %v, want ErrUnderDevelopment", err)
	}
	if err := p.SnapshotCreate(ctx, "demo", "snap"); !errors.Is(err, provider.ErrNotAvailable) {
		t.Errorf("SnapshotCreate() error = %v, want ErrNotAvailable", err)
	}
	if err := p.ApplyNetworkPolicy(ctx, "demo", provider.NetworkPolicy{}); !errors.Is(err, provider.ErrNotAvailable) {
		t.Errorf("ApplyNetworkPolicy() error = %v, want ErrNotAvailable", err)
	}
	if err := p.ImagePull(ctx, "template://ubuntu-lts"); !errors.Is(err, provider.ErrNotAvailable) {
		t.Errorf("ImagePull() error = %v, want ErrNotAvailable", err)
	}
	if _, err := p.ImageBuild(ctx, provider.ImageBuildSpec{}); !errors.Is(err, provider.ErrUnderDevelopment) {
		t.Errorf("ImageBuild() error = %v, want ErrUnderDevelopment", err)
	}
	if _, err := p.Logs(ctx, "demo", provider.LogOptions{}); !errors.Is(err, provider.ErrNotAvailable) {
		t.Errorf("Logs() error = %v, want ErrNotAvailable", err)
	}
}

func TestAvailableImages_ListsTemplates(t *testing.T) {
	fr := &fakeRunner{templates: "ubuntu-lts\ndebian-12\n\nWARN something odd\nfedora\n"}
	p, _ := newTestProvider(t, fr, false)
	got, err := p.AvailableImages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"template://ubuntu-lts", "template://debian-12", "template://fedora"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AvailableImages = %v, want %v", got, want)
	}
	assertLastCall(t, fr, []string{binary, "create", "--list-templates"})
}
