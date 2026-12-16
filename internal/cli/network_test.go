package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

func networkShow(t *testing.T, p *fake.Provider, name string) networkDoc {
	t.Helper()
	out, err := execute(t, p, "--output=json", "network", "show", "--", name)
	if err != nil {
		t.Fatalf("network show: %v\n%s", err, out)
	}
	var d networkDoc
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	return d
}

func domains(d networkDoc) []string {
	var out []string
	for _, r := range d.Allow {
		out = append(out, ruleString(r))
	}
	return out
}

func TestNetwork_AllowAndRevoke(t *testing.T) {
	p := fake.New()
	if out, err := execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none", "--allow=example.com:443"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if got := domains(networkShow(t, p, "demo")); strings.Join(got, " ") != "example.com:443" {
		t.Fatalf("initial allowlist = %v", got)
	}

	out, err := execute(t, p, "network", "allow", "demo", "10.1.2.3:8000", "inference.corp.example.com:443", "--allow-preset=pypi")
	if err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	if !strings.Contains(out, "allowed 10.1.2.3:8000") || !strings.Contains(out, "allowed pypi.org") {
		t.Errorf("allow output = %q", out)
	}
	d := networkShow(t, p, "demo")
	got := strings.Join(domains(d), " ")
	for _, want := range []string{"example.com:443", "10.1.2.3:8000", "inference.corp.example.com:443", "pypi.org", "files.pythonhosted.org"} {
		if !strings.Contains(got, want) {
			t.Errorf("allowlist %q lacks %s", got, want)
		}
	}
	if !d.DenyLAN {
		t.Error("allowing one LAN address opened the LAN")
	}

	out, err = execute(t, p, "network", "allow", "demo", "10.1.2.3:8000")
	if err != nil || !strings.Contains(out, "no change") {
		t.Errorf("allowing an entry again = %q, %v; want no change", out, err)
	}
	if out, err := execute(t, p, "network", "allow", "demo", "10.9.9.9"); err == nil {
		t.Errorf("a LAN address without ports under deny-LAN: want an error\n%s", out)
	}

	out, err = execute(t, p, "network", "revoke", "demo", "inference.corp.example.com", "--allow-preset=pypi")
	if err != nil {
		t.Fatalf("revoke: %v\n%s", err, out)
	}
	got = strings.Join(domains(networkShow(t, p, "demo")), " ")
	if got != "example.com:443 10.1.2.3:8000" {
		t.Errorf("after revoke = %q", got)
	}
	if out, err := execute(t, p, "network", "revoke", "demo", "nowhere.example"); err == nil {
		t.Errorf("revoking an entry that isn't there: want an error\n%s", out)
	}
}

func TestNetwork_LAN(t *testing.T) {
	p := fake.New()
	execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none")
	out, err := execute(t, p, "network", "allow", "demo", "--lan")
	if err != nil || !strings.Contains(out, "WARNING --lan") {
		t.Fatalf("allow --lan = %q, %v", out, err)
	}
	if networkShow(t, p, "demo").DenyLAN {
		t.Error("--lan didn't open the LAN")
	}
	if out, err := execute(t, p, "network", "revoke", "demo", "--lan"); err != nil {
		t.Fatalf("revoke --lan: %v\n%s", err, out)
	}
	if !networkShow(t, p, "demo").DenyLAN {
		t.Error("revoke --lan didn't block the LAN")
	}
}

func TestNetwork_PreviewChangesNothing(t *testing.T) {
	p := fake.New()
	execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none")
	out, err := execute(t, p, "--output=json", "--preview", "network", "allow", "demo", "pypi.org:443")
	if err != nil {
		t.Fatal(err)
	}
	var d networkDoc
	if err := json.Unmarshal([]byte(out), &d); err != nil || d.Applied || len(d.Added) != 1 {
		t.Errorf("preview doc = %+v, %v", d, err)
	}
	if got := domains(networkShow(t, p, "demo")); len(got) != 0 {
		t.Errorf("--preview changed the allowlist: %v", got)
	}
}

func TestNetwork_Refusals(t *testing.T) {
	p := fake.New()
	execute(t, p, "create", "open", "--image=ubuntu", "--mount-none", "--no-network-policy")
	if out, err := execute(t, p, "network", "allow", "open", "pypi.org"); err == nil || !strings.Contains(err.Error(), "no recorded network policy") {
		t.Errorf("unrestricted sandbox: %v\n%s", err, out)
	}
	if _, err := execute(t, p, "network", "show", "nope"); err == nil {
		t.Error("unknown sandbox: want an error")
	}
	execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none")
	if _, err := execute(t, p, "network", "allow", "demo"); err == nil {
		t.Error("allow with nothing to allow: want an error")
	}
	// After "--", a flag-shaped argument is an entry, and not a valid one.
	if _, err := execute(t, p, "network", "allow", "--", "demo", "--lan"); err == nil {
		t.Error(`"--lan" after "--": want it refused as an entry`)
	}
	if !networkShow(t, p, "demo").DenyLAN {
		t.Error(`"--lan" after "--" opened the LAN`)
	}
}
