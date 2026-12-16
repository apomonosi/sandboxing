package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

// --allow-lan-host marks the rule in the plan, the created policy, and the
// create output; without a port or as a wildcard it is refused.
func TestCreate_AllowLANHost(t *testing.T) {
	p := fake.New()
	out, err := execute(t, p, "--output=json", "create", "demo", "--image=ubuntu", "--mount-none", "--plan",
		"--allow-lan-host=llm.corp.example:443")
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	var pl createPlan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if len(pl.Network.Allow) != 1 || !pl.Network.Allow[0].LAN || pl.Network.Allow[0].Domain != "llm.corp.example" {
		t.Errorf("plan rules = %+v, want llm.corp.example marked LAN", pl.Network.Allow)
	}

	out, err = execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none", "--allow-lan-host=llm.corp.example:443")
	if err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if !strings.Contains(out, "LAN entry llm.corp.example:443") {
		t.Errorf("create output doesn't announce the LAN entry:\n%s", out)
	}
	d := networkShow(t, p, "demo")
	if len(d.Allow) != 1 || !d.Allow[0].LAN || !d.DenyLAN {
		t.Errorf("recorded policy = %+v, want one LAN-marked rule and deny-LAN on", d)
	}

	for entry, want := range map[string]string{
		"llm.corp.example":       "has no port",
		"*.corp.example:443":     "wildcard",
		"https://llm.corp/x/y/z": "invalid --allow-lan-host",
	} {
		_, err := execute(t, fake.New(), "create", "x", "--image=ubuntu", "--mount-none", "--plan", "--allow-lan-host="+entry)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("--allow-lan-host=%s: err = %v, want it to mention %q", entry, err, want)
		}
	}
}

// lan: true in a profile works like --allow-lan-host.
func TestCreate_ProfileLANRule(t *testing.T) {
	dir := t.TempDir()
	prof := `apiVersion: agentctl.dev/v1
kind: Profile
metadata:
  name: corp
spec:
  network:
    denyLAN: true
    allow:
      - domain: llm.corp.example
        ports: [443]
        lan: true
`
	if err := os.WriteFile(filepath.Join(dir, "corp.yaml"), []byte(prof), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, fake.New(), "--profile-dir", dir, "create", "demo", "--image=ubuntu", "--mount-none", "--plan", "--profile=corp")
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	if !strings.Contains(out, "llm.corp.example:443") || !strings.Contains(out, "may reach the LAN") {
		t.Errorf("plan doesn't show the LAN rule:\n%s", out)
	}
}

func TestNetwork_AllowLANHost(t *testing.T) {
	p := fake.New()
	if out, err := execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none", "--allow=llm.corp.example:443"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	out, err := execute(t, p, "network", "allow", "demo", "--allow-lan-host=llm.corp.example:443")
	if err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	if !strings.Contains(out, "allowed llm.corp.example:443 (may reach the LAN)") {
		t.Errorf("allow output = %q", out)
	}
	if _, err := execute(t, p, "network", "allow", "demo", "--allow-lan-host=*.corp.example:443"); err == nil || !strings.Contains(err.Error(), "wildcard") {
		t.Errorf("wildcard LAN host: err = %v", err)
	}
	// Revoking host:443 removes it whether or not it was marked LAN.
	out, err = execute(t, p, "network", "revoke", "demo", "llm.corp.example:443")
	if err != nil {
		t.Fatalf("revoke: %v\n%s", err, out)
	}
	if d := networkShow(t, p, "demo"); len(d.Allow) != 0 {
		t.Errorf("after revoke, allowlist = %v", domains(d))
	}
}
