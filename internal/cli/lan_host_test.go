package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

// specRecorder is the fake provider, keeping the spec create gave it.
type specRecorder struct {
	*fake.Provider
	spec provider.InstanceSpec
}

func (r *specRecorder) Create(ctx context.Context, spec provider.InstanceSpec) (*provider.Instance, error) {
	r.spec = spec
	return r.Provider.Create(ctx, spec)
}

// --allow-lan-host marks the rule in the created policy and the create
// output; without a port or as a wildcard it is refused.
func TestCreate_AllowLANHost(t *testing.T) {
	p := &specRecorder{Provider: fake.New()}
	out, err := executeProvider(t, p, "create", "demo", "--image=ubuntu", "--mount-none", "--allow-lan-host=llm.corp.example:443")
	if err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if !strings.Contains(out, "LAN entry llm.corp.example:443") {
		t.Errorf("create output doesn't announce the LAN entry:\n%s", out)
	}
	allow := p.spec.Overrides.Allow
	if len(allow) != 1 || !allow[0].LAN || allow[0].Domain != "llm.corp.example" || !p.spec.Overrides.DenyLAN {
		t.Errorf("created policy = %+v, want llm.corp.example marked LAN and deny-LAN on", p.spec.Overrides)
	}

	for entry, want := range map[string]string{
		"llm.corp.example":       "has no port",
		"*.corp.example:443":     "wildcard",
		"https://llm.corp/x/y/z": "invalid --allow-lan-host",
	} {
		_, err := execute(t, fake.New(), "create", "x", "--image=ubuntu", "--mount-none", "--allow-lan-host="+entry)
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
	p := &specRecorder{Provider: fake.New()}
	out, err := executeProvider(t, p, "--profile-dir", dir, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=corp")
	if err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if allow := p.spec.Overrides.Allow; len(allow) != 1 || !allow[0].LAN || allow[0].Ports[0] != 443 {
		t.Errorf("created policy = %+v, want the profile's LAN rule", allow)
	}
}
