package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

func TestCreatePlan_JSON(t *testing.T) {
	p := fake.New()
	dir := t.TempDir()
	out, err := execute(t, p, "--output", "json", "create", "demo", "--image=ubuntu", "--plan",
		"--agent=claude", "--allow-preset=apt", "--allow=example.com:443", "--mount-only", dir)
	if err != nil {
		t.Fatalf("create --plan: %v\n%s", err, out)
	}
	var pl createPlan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if pl.SchemaVersion != JSONSchemaVersion || pl.Name != "demo" || pl.Agent != "claude" || pl.Mode != ModeIsolated {
		t.Errorf("plan = %+v", pl)
	}
	sources := map[string]string{}
	for _, r := range pl.Network.Allow {
		sources[r.Domain] = r.Source
	}
	if sources["example.com"] != "allow" || sources["archive.ubuntu.com"] != "preset:apt" {
		t.Errorf("sources = %v", sources)
	}
	var agentRules int
	for _, s := range sources {
		if s == "agent:claude" {
			agentRules++
		}
	}
	if agentRules == 0 {
		t.Errorf("no rule attributed to the agent: %v", sources)
	}
	if len(pl.Mounts) != 1 || pl.Mounts[0].HostPath != dir || pl.Mounts[0].Writable {
		t.Errorf("mounts = %+v", pl.Mounts)
	}
	if insts, _ := p.List(t.Context()); len(insts) != 0 {
		t.Errorf("--plan created %d instance(s)", len(insts))
	}
}

func TestCreatePlan_TextAndLive(t *testing.T) {
	dir := t.TempDir()
	out, err := execute(t, fake.New(), "create", "demo", "--image=ubuntu", "--plan", "--mount-only", dir, "--mount-writable")
	if err != nil {
		t.Fatalf("create --plan: %v\n%s", err, out)
	}
	for _, want := range []string{"mode live", "(WRITABLE)", "Network: no egress allowed", "LAN: blocked"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan output lacks %q:\n%s", want, out)
		}
	}
}

func TestVersionJSON(t *testing.T) {
	out, err := execute(t, fake.New(), "--output", "json", "version")
	if err != nil {
		t.Fatal(err)
	}
	var v versionInfo
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.JSONSchema != JSONSchemaVersion || v.Version == "" {
		t.Errorf("version = %+v (%v)\n%s", v, err, out)
	}
}

// A plan creates nothing: not even the workspace directory the default
// profile's mount would create.
func TestCreatePlan_CreatesNoMountDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	out, err := execute(t, fake.New(), "--output", "json", "create", "demo", "--image=ubuntu", "--plan")
	if err != nil {
		t.Fatalf("create --plan: %v\n%s", err, out)
	}
	ws := filepath.Join(home, "agentctl", "workspaces", "demo")
	if !strings.Contains(out, ws) {
		t.Errorf("plan doesn't list the workspace mount %s:\n%s", ws, out)
	}
	if _, err := os.Stat(ws); err == nil {
		t.Errorf("create --plan created %s", ws)
	}
}
