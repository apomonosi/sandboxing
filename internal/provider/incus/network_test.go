package incus

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider"
)

func callsWith(fr *fakeRunner, prefix ...string) [][]string {
	var out [][]string
	for _, c := range fr.calls {
		if len(c) > len(prefix) && reflect.DeepEqual(c[1:1+len(prefix)], prefix) {
			out = append(out, c[1:])
		}
	}
	return out
}

func TestApplyNetworkPolicy_RecordsPolicy(t *testing.T) {
	fr := &fakeRunner{}
	p := NewWithRunner(fr).(*Provider)
	policy := provider.NetworkPolicy{DenyLAN: true, Allow: []provider.AllowRule{{Domain: "10.1.2.3", Ports: []int{8000}}}}
	if err := p.ApplyNetworkPolicy(t.Context(), "demo", policy); err != nil {
		t.Fatal(err)
	}
	sets := callsWith(fr, "config", "set", "demo")
	if len(sets) != 1 || !strings.HasPrefix(sets[0][3], networkPolicyConfigKey+"=") {
		t.Fatalf("config set calls = %v", sets)
	}
	fr.networkPolicyValue = strings.TrimPrefix(sets[0][3], networkPolicyConfigKey+"=")
	got, ok, err := p.AppliedNetworkPolicy(t.Context(), "demo")
	if err != nil || !ok || !reflect.DeepEqual(got, policy) {
		t.Errorf("AppliedNetworkPolicy = %+v, %v, %v; want %+v", got, ok, err, policy)
	}
	// A first apply attaches with override, as before.
	if len(callsWith(fr, "config", "device", "override", "demo", "eth0", "security.acls=agentctl-demo")) != 1 {
		t.Errorf("first apply didn't attach agentctl-demo: %v", fr.calls)
	}
}

func TestAppliedNetworkPolicy_NoneRecorded(t *testing.T) {
	p := NewWithRunner(&fakeRunner{}).(*Provider)
	if _, ok, err := p.AppliedNetworkPolicy(t.Context(), "demo"); ok || err != nil {
		t.Errorf("AppliedNetworkPolicy with nothing recorded = %v, %v", ok, err)
	}
}

// Re-applying builds the new ACL under the other name, switches the NIC
// to it, and only then deletes the old one: in both directions.
func TestApplyNetworkPolicy_SwapsACL(t *testing.T) {
	for _, tc := range []struct{ current, next string }{
		{"agentctl-demo", "agentctl-demo-b"},
		{"agentctl-demo-b", "agentctl-demo"},
	} {
		t.Run(tc.current, func(t *testing.T) {
			fr := &fakeRunner{nicACLs: tc.current + "\n"}
			p := NewWithRunner(fr).(*Provider)
			if err := p.ApplyNetworkPolicy(t.Context(), "demo", provider.NetworkPolicy{DenyLAN: true}); err != nil {
				t.Fatal(err)
			}
			var order []string
			for _, c := range fr.calls {
				line := strings.Join(c[1:], " ")
				switch {
				case line == "network acl create "+tc.next:
					order = append(order, "create next")
				case line == "config device set demo eth0 security.acls="+tc.next:
					order = append(order, "switch")
				case line == "network acl delete "+tc.current:
					order = append(order, "delete current")
				case strings.Contains(line, "device override"):
					t.Errorf("a re-apply must not override the device again: %s", line)
				}
			}
			if want := []string{"create next", "switch", "delete current"}; !reflect.DeepEqual(order, want) {
				t.Errorf("order = %v, want %v\n%v", order, want, fr.calls)
			}
		})
	}
}

// If building the new ACL fails, the old one stays attached and nothing
// is recorded.
func TestApplyNetworkPolicy_FailedSwapKeepsOldACL(t *testing.T) {
	fr := &fakeRunner{nicACLs: "agentctl-demo", failOn: func(args []string) bool {
		return len(args) > 3 && args[0] == "network" && args[2] == "rule" && args[4] == "agentctl-demo-b"
	}}
	p := NewWithRunner(fr).(*Provider)
	err := p.ApplyNetworkPolicy(t.Context(), "demo", provider.NetworkPolicy{DenyLAN: true})
	if err == nil || !strings.Contains(err.Error(), "old one is still in force") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range fr.calls {
		line := strings.Join(c[1:], " ")
		if strings.HasPrefix(line, "config device set") || line == "network acl delete agentctl-demo" || strings.HasPrefix(line, "config set") {
			t.Errorf("after a failed build: %s", line)
		}
	}
}

func TestApplyNetworkPolicy_RefusesForeignACL(t *testing.T) {
	fr := &fakeRunner{nicACLs: "corp-acl"}
	p := NewWithRunner(fr).(*Provider)
	if err := p.ApplyNetworkPolicy(t.Context(), "demo", provider.NetworkPolicy{}); err == nil || !strings.Contains(err.Error(), "didn't set") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range fr.calls {
		if c[1] != "config" || c[2] != "device" || c[3] != "get" {
			t.Errorf("ran %v after finding a foreign ACL", c)
		}
	}
}

// The recorded form is stable JSON: field names are part of what an
// older or newer agentctl reads back.
func TestNetworkPolicyJSON(t *testing.T) {
	b, _ := json.Marshal(provider.NetworkPolicy{DenyLAN: true, Allow: []provider.AllowRule{{Domain: "a", Ports: []int{1}}},
		Ports: []provider.PortPublish{{HostPort: 1, GuestPort: 2, Protocol: "tcp"}}})
	want := `{"denyLAN":true,"allow":[{"domain":"a","ports":[1]}],"ports":[{"hostPort":1,"guestPort":2,"protocol":"tcp"}],"dns":{},"unrestricted":false}`
	if string(b) != want {
		t.Errorf("got %s\nwant %s", b, want)
	}
}
