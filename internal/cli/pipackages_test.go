package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

// pi is found the way it is in a real sandbox: through ~/.profile.
func TestEnsurePiPackages(t *testing.T) {
	p, _ := filesGuest(t)
	home := os.Getenv("HOME")
	bin := filepath.Join(home, ".pi", "agent", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "pi.log")
	fakePi := "#!/bin/sh\necho \"$PWD $*\" >> " + log + "\necho chatter\ncase $2 in npm:bad) exit 1 ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(fakePi), 0o755); err != nil {
		t.Fatal(err)
	}

	rec := sandboxRecord{PiPackages: []string{"npm:pi-subagents", "npm:bad"}}
	if err := saveRecord("demo", rec); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer

	// No pi on PATH yet: nothing installed, all still pending.
	ensurePiPackages(context.Background(), &out, p, "demo")
	if !strings.Contains(out.String(), "pi isn't installed") {
		t.Errorf("without pi: %s", out.String())
	}

	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=\"$HOME/.pi/agent/bin:$PATH\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	ensurePiPackages(context.Background(), &out, p, "demo")
	data, _ := os.ReadFile(log)
	want := home + " install npm:pi-subagents --no-approve\n" + home + " install npm:bad --no-approve\n"
	if string(data) != want {
		t.Errorf("pi ran as\n%s\nwant\n%s", data, want)
	}
	if !strings.Contains(out.String(), "pi couldn't install npm:bad") {
		t.Errorf("no failure reported: %s", out.String())
	}
	cfg, err := os.ReadFile(filepath.Join(home, subagentsConfigPath))
	if err != nil || string(cfg) != subagentsConfig {
		t.Errorf("subagents config = %q, %v", cfg, err)
	}
	rec, _ = loadRecord("demo")
	if !slices.Equal(rec.PiPackagesInstalled, []string{"npm:pi-subagents"}) {
		t.Errorf("installed = %v", rec.PiPackagesInstalled)
	}

	// The next start retries only the failed one, and leaves a config the
	// user changed alone.
	if err := os.WriteFile(filepath.Join(home, subagentsConfigPath), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(log)
	out.Reset()
	ensurePiPackages(context.Background(), &out, p, "demo")
	if data, _ := os.ReadFile(log); string(data) != home+" install npm:bad --no-approve\n" {
		t.Errorf("retry ran pi as %q", data)
	}
	if cfg, _ := os.ReadFile(filepath.Join(home, subagentsConfigPath)); string(cfg) != "{}\n" {
		t.Errorf("config replaced: %q", cfg)
	}
}

func TestCreatePlan_PiPackages(t *testing.T) {
	useIsolatedConfig(t)
	dir := t.TempDir()
	prof := filepath.Join(dir, "withpi.yaml")
	if err := os.WriteFile(prof, []byte("apiVersion: agentctl.dev/v1\nkind: Profile\nmetadata:\n  name: withpi\nspec:\n  agents:\n    piPackages: [\"npm:pi-subagents\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeProvider(t, localGuest{fake.New()}, "--profile-dir", dir, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=withpi", "--plan")
	if err != nil || !strings.Contains(out, "pi packages: npm:pi-subagents") {
		t.Errorf("plan = %v\n%s", err, out)
	}
}
