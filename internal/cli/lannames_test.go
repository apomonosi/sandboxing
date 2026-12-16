package cli

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

func stubLookup(t *testing.T, names map[string][]string) {
	t.Helper()
	old := lookupHost
	lookupHost = func(_ context.Context, host string) ([]net.IP, error) {
		ips, ok := names[host]
		if !ok {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		out := make([]net.IP, len(ips))
		for i, s := range ips {
			out[i] = net.ParseIP(s)
		}
		return out, nil
	}
	t.Cleanup(func() { lookupHost = old })
}

func TestFindLANNames(t *testing.T) {
	stubLookup(t, map[string][]string{
		"llm.corp.example":    {"10.40.84.117"},
		"mixed.example":       {"10.0.0.1", "93.184.216.34"},
		"pypi.org":            {"151.101.0.223"},
		"marked.corp.example": {"10.0.0.2"},
	})
	rules := []provider.AllowRule{
		{Domain: "llm.corp.example", Ports: []int{443}},
		{Domain: "mixed.example", Ports: []int{443}},
		{Domain: "pypi.org", Ports: []int{443}},
		{Domain: "marked.corp.example", Ports: []int{443}, LAN: true},
		{Domain: "10.1.2.3", Ports: []int{8000}},
		{Domain: "gone.example"},
	}
	got := findLANNames(context.Background(), rules, true)
	if len(got) != 1 || got[0].Domain != "llm.corp.example" || got[0].Address != "10.40.84.117" {
		t.Fatalf("findLANNames = %+v, want only llm.corp.example", got)
	}
	if lanNameEntry(got[0]) != "llm.corp.example:443" {
		t.Errorf("entry = %q", lanNameEntry(got[0]))
	}
	if got := findLANNames(context.Background(), rules, false); got != nil {
		t.Errorf("without deny-LAN: %+v, want none", got)
	}
}

// The case that cost a debugging session: a LAN server allowed as a plain
// host. The plan and network show say so, with the fix.
func TestLANNames_WarnedInPlanAndNetworkShow(t *testing.T) {
	useIsolatedConfig(t)
	stubLookup(t, map[string][]string{"llm.corp.example": {"10.40.84.117"}})
	p := fake.New()
	out, err := execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none", "--plan", "--allow=llm.corp.example:443")
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	if !strings.Contains(out, "llm.corp.example resolves to 10.40.84.117") || !strings.Contains(out, "--allow-lan-host=llm.corp.example:443") {
		t.Errorf("plan doesn't warn:\n%s", out)
	}
	out, err = execute(t, p, "--output=json", "create", "demo", "--image=ubuntu", "--mount-none", "--plan", "--allow=llm.corp.example:443")
	if err != nil || !strings.Contains(out, `"lanNames"`) {
		t.Errorf("JSON plan lacks lanNames (%v):\n%s", err, out)
	}
	if out, err := execute(t, p, "create", "demo", "--image=ubuntu", "--mount-none", "--allow=llm.corp.example:443"); err != nil || !strings.Contains(out, "agentctl network allow demo --allow-lan-host=llm.corp.example:443") {
		t.Errorf("create doesn't warn (%v):\n%s", err, out)
	}
	out, err = execute(t, p, "network", "show", "demo")
	if err != nil || !strings.Contains(out, "resolves to 10.40.84.117") {
		t.Errorf("network show doesn't warn (%v):\n%s", err, out)
	}
	if _, err := execute(t, p, "network", "allow", "demo", "--allow-lan-host=llm.corp.example:443"); err != nil {
		t.Fatal(err)
	}
	if out, _ := execute(t, p, "network", "show", "demo"); strings.Contains(out, "WARNING") {
		t.Errorf("still warned once the LAN-marked rule is there:\n%s", out)
	}
}
