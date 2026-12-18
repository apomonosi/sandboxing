package profile

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestCovers(t *testing.T) {
	for _, c := range []struct {
		pattern, host string
		want          bool
	}{
		{"api.openai.com", "api.openai.com", true},
		{"api.openai.com", "API.OpenAI.com.", true},
		{"api.openai.com", "openai.com", false},
		{"*.openai.com", "openai.com", true},
		{"*.openai.com", "api.openai.com", true},
		{"*.openai.com", "a.b.openai.com", true},
		{"*.openai.com", "notopenai.com", false},
		{"*.openai.com", "*.api.openai.com", true},
		{"api.openai.com", "*.openai.com", true},
		{"api.openai.com", "*.example.com", false},
		{"*.example.com", "*.com", true},
		{"10.1.2.3", "10.1.2.3", true},
	} {
		if got := covers(c.pattern, c.host); got != c.want {
			t.Errorf("covers(%q, %q) = %v, want %v", c.pattern, c.host, got, c.want)
		}
	}
}

func TestCloudAIPreset_DeniesTheFrontierAgentsHosts(t *testing.T) {
	denied := NetworkPolicy{DenyPresets: []string{"cloud-ai"}}.DeniedHosts()
	for _, agent := range []string{"claude", "codex", "cursor"} {
		p, _ := LookupPreset(agent)
		if kept, _ := SplitDenied(p.Allow, denied); len(kept) > 0 {
			t.Errorf("cloud-ai leaves %s's %v reachable", agent, kept)
		}
	}
	gem, _ := LookupPreset("gemini")
	kept, _ := SplitDenied(gem.Allow, denied)
	for _, r := range kept {
		if strings.Contains(r.Domain, "generativelanguage") {
			t.Errorf("cloud-ai leaves the Gemini API reachable")
		}
	}
	// What an on-premise harness needs stays.
	for _, agent := range []string{"pi", "opencode"} {
		p, _ := LookupPreset(agent)
		kept, dropped := SplitDenied(p.Allow, denied)
		for _, r := range dropped {
			if r.Domain != "api.anthropic.com" {
				t.Errorf("cloud-ai drops %s's %s", agent, r.Domain)
			}
		}
		if len(kept) == 0 {
			t.Errorf("cloud-ai drops all of %s", agent)
		}
	}
	for _, keep := range []string{"registry.npmjs.org", "pypi.org", "github.com", "huggingface.co"} {
		if by, ok := DeniedBy(keep, denied); ok {
			t.Errorf("cloud-ai denies %s (by %s)", keep, by)
		}
	}
}

func TestAllowRules_LeavesOutDenied(t *testing.T) {
	n := NetworkPolicy{AllowPresets: []string{"pi"}, Deny: []string{"api.anthropic.com"}}
	for _, r := range n.AllowRules() {
		if r.Domain == "api.anthropic.com" {
			t.Fatal("a denied preset host is allowed")
		}
	}
	if len(n.ToProviderNetworkPolicy().Allow) != 3 {
		t.Errorf("provider policy = %+v", n.ToProviderNetworkPolicy().Allow)
	}
}

func TestMergeAgents_NarrowOnly(t *testing.T) {
	for _, c := range []struct{ base, over, want []string }{
		{nil, nil, nil},
		{nil, []string{"pi"}, []string{"pi"}},
		{[]string{"pi", "opencode"}, nil, []string{"pi", "opencode"}},
		{[]string{"pi", "opencode"}, []string{"opencode", "claude"}, []string{"opencode"}},
		{[]string{"pi"}, []string{"claude"}, []string{}},
	} {
		got := Merge(Policy{Agents: AgentPolicy{Allowed: c.base}}, Policy{Agents: AgentPolicy{Allowed: c.over}}).Agents.Allowed
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("merge(%v, %v) = %#v, want %#v", c.base, c.over, got, c.want)
		}
	}
	if (AgentPolicy{Allowed: []string{}}).Permits("pi") || !(AgentPolicy{}).Permits("claude") {
		t.Error("Permits")
	}
	got := Merge(Policy{Network: NetworkPolicy{Deny: []string{"a.com"}, DenyPresets: []string{"cloud-ai"}}},
		Policy{Network: NetworkPolicy{Deny: []string{"b.com", "a.com"}}}).Network
	if !reflect.DeepEqual(got.Deny, []string{"a.com", "b.com"}) || !reflect.DeepEqual(got.DenyPresets, []string{"cloud-ai"}) {
		t.Errorf("deny merge = %+v", got)
	}
}

func TestValidate_DenyAndProviders(t *testing.T) {
	bad := Policy{
		Network: NetworkPolicy{
			Deny:        []string{"*.openai.com", "https://x.com/", ""},
			DenyPresets: []string{"cloudai"},
			Allow:       []AllowRule{{Domain: "api.openai.com"}},
		},
		ModelProviders: []ModelProvider{
			{ID: "Corp", BaseURL: "ftp://x"},
			{ID: "ok", BaseURL: "https://u:p@x/v1", APIKeySecret: "lower", Discover: "magic", Include: []string{"["},
				Models: []Model{{ID: "a"}, {ID: "a"}}},
			{ID: "ok", BaseURL: "https://x/v1"},
		},
	}
	errs := policyErrors(bad)
	text := ""
	for _, e := range errs {
		text += e.Error() + "\n"
	}
	for _, want := range []string{`"https://x.com/"`, `""`, `"cloudai"`, "api.openai.com is also denied", `id "Corp"`, `baseUrl "ftp://x"`,
		`baseUrl "https://u:p@x/v1"`, `apiKeySecret "lower"`, `discover "magic"`, `bad glob "["`, `id "a"`, "id ok is listed twice"} {
		if !strings.Contains(text, want) {
			t.Errorf("errors lack %s:\n%s", want, text)
		}
	}
	good := Policy{
		Network:        NetworkPolicy{DenyPresets: []string{"cloud-ai"}, Allow: []AllowRule{{Domain: "llm.corp.example", Ports: []int{443}}}},
		Agents:         AgentPolicy{Allowed: []string{"pi"}},
		ModelProviders: []ModelProvider{{ID: "corp", BaseURL: "https://llm.corp.example/v1", APIKeySecret: "KEY", Discover: "litellm"}},
		Secrets:        []Secret{{Name: "KEY", Description: "mine"}},
	}
	if errs := policyErrors(good); len(errs) > 0 {
		t.Errorf("good policy: %v", errs)
	}
	if s := good.EffectiveSecrets(); len(s) != 1 || s[0].Description != "mine" {
		t.Errorf("EffectiveSecrets = %+v", s)
	}
	if m := (ModelProvider{Models: []Model{{ID: "x"}}}); m.DiscoverMode() != "none" || (ModelProvider{}).DiscoverMode() != "openai" {
		t.Error("DiscoverMode defaults")
	}
	if mp := (ModelProvider{Include: []string{"dsv4*"}, Exclude: []string{"*-embed"}}); !mp.Wanted("dsv41-flash") || mp.Wanted("dsv4-embed") || mp.Wanted("other") {
		t.Error("Wanted")
	}
}

func TestPiPackages(t *testing.T) {
	for _, ok := range []string{"npm:pi-subagents", "npm:@scope/pkg", "npm:pi-subagents@0.90.0", "npm:x@^1.2", "git:github.com/nicobailon/pi-subagents", "git:github.com/u/r@v1"} {
		if !ValidPiPackage(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "pi-subagents", "./local", "/abs", "npm:", "npm:-rf", "npm:a b", "git:github.com/../x", "https://github.com/u/r", "ssh://git@x/y", "npm:x;rm", "git:-oProxy/x"} {
		if ValidPiPackage(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	got := Merge(Policy{Agents: AgentPolicy{PiPackages: []string{"npm:a"}}}, Policy{Agents: AgentPolicy{Allowed: []string{"pi"}, PiPackages: []string{"npm:a", "npm:b"}}}).Agents
	if !slices.Equal(got.PiPackages, []string{"npm:a", "npm:b"}) || !slices.Equal(got.Allowed, []string{"pi"}) {
		t.Errorf("merged %+v", got)
	}
	if errs := validateDeny(NetworkPolicy{}, AgentPolicy{Allowed: []string{"opencode"}, PiPackages: []string{"npm:a"}}); len(errs) != 1 {
		t.Errorf("piPackages without pi allowed: %v", errs)
	}
}
