package cli

import (
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

// With no profile chosen, a sandbox gets the built-in default: its tools,
// git included, and no hosts of its own.
func TestCreate_NoProfileUsesDefault(t *testing.T) {
	useIsolatedConfig(t)
	out, err := execute(t, fake.New(), "create", "demo", "--image=ubuntu", "--mount-none", "--plan")
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	for _, want := range []string{"Profiles: default", "Packages: git ", "Network: no egress allowed"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan lacks %q:\n%s", want, out)
		}
	}
}

// Where the backend can't install packages (Lima, today), the implicit
// default's tools are skipped with a note rather than blocking every
// create; packages someone asked for, or a profile chosen on purpose,
// still go through the gate.
func TestCreate_ImplicitDefaultSkipsUnsupportedPackages(t *testing.T) {
	useIsolatedConfig(t)
	noPkgs := func() *fake.Provider {
		return fake.New().WithCapability(provider.Capability{
			Feature: provider.FeaturePackages,
			Status:  provider.UnderDevelopment,
			Message: "not wired up yet",
		})
	}
	out, err := execute(t, noPkgs(), "create", "demo", "--image=ubuntu", "--mount-none")
	if err != nil {
		t.Fatalf("create with the implicit default: %v\n%s", err, out)
	}
	if !strings.Contains(out, "can't install packages yet") || strings.Contains(out, "installing 15 package") {
		t.Errorf("want the skip note and no install:\n%s", out)
	}
	if _, err := execute(t, noPkgs(), "create", "demo", "--image=ubuntu", "--mount-none", "--package=git"); err == nil {
		t.Error("--package on a backend without packages wasn't gated")
	}
	if _, err := execute(t, noPkgs(), "create", "demo", "--image=ubuntu", "--mount-none", "--profile=default"); err == nil {
		t.Error("an explicitly chosen profile's packages weren't gated")
	}
}

// The retired built-ins still work, as default, with a note.
func TestCreate_RetiredProfileNames(t *testing.T) {
	useIsolatedConfig(t)
	for _, name := range []string{"terminal", "strict"} {
		out, err := execute(t, fake.New(), "create", "demo", "--image=ubuntu", "--mount-none", "--plan", "--profile="+name)
		if err != nil {
			t.Fatalf("--profile=%s: %v\n%s", name, err, out)
		}
		if !strings.Contains(out, `the "`+name+`" profile`) || !strings.Contains(out, "Packages: git ") {
			t.Errorf("--profile=%s: want the note and default's packages:\n%s", name, out)
		}
	}
}

// --mount at the default profile's /workspace replaces its workspace
// directory rather than clashing with it.
func TestCreate_MountReplacesProfileMountAtSamePath(t *testing.T) {
	useIsolatedConfig(t)
	home := useIsolatedHome(t)
	src := mustMkdir(t, home+"/src/project")
	out, err := execute(t, fake.New(), "create", "demo", "--image=ubuntu", "--plan", "--mount", src+":/workspace")
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	if !strings.Contains(out, src+" -> /workspace") || strings.Contains(out, "workspaces/demo") {
		t.Errorf("want only %s at /workspace:\n%s", src, out)
	}
}
