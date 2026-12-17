package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

const onpremProfile = `apiVersion: agentctl.dev/v1
kind: Profile
metadata:
  name: onprem
spec:
  agents:
    allowed: [pi, opencode]
  network:
    denyLAN: true
    denyPresets: [cloud-ai]
    allow:
      - domain: llm.corp.example
        ports: [443]
  modelProviders:
    - id: corp
      name: Corp LLM
      baseUrl: BASEURL
      apiKeySecret: LLM_KEY
      discover: litellm
      exclude: ["*-embed"]
      models:
        - id: big
          name: Big model
      harness:
        pi:
          provider:
            compat: {maxTokensField: max_tokens}
          model:
            compat: {thinkingFormat: chat-template}
        opencode:
          config:
            share: disabled
            enabled_providers: [corp]
`

// onprem sets up the profile against a fake LiteLLM that wants key
// "sk-test", and returns the profile dir and the sandbox home.
func onprem(t *testing.T) (profiles, home string) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v1/model/info" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"data": [
		  {"model_name": "small", "model_info": {"max_input_tokens": 131072, "max_output_tokens": 65536, "supports_reasoning": true,
		     "agentctl": {"name": "Small (DGX)", "pi": {"thinkingLevelMap": {"off": null, "high": "xhigh"}}}}},
		  {"model_name": "small", "model_info": {}},
		  {"model_name": "big", "model_info": {"max_input_tokens": 262144}},
		  {"model_name": "text-embed", "model_info": {}}
		]}`))
	}))
	t.Cleanup(srv.Close)
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "127.0.0.1,localhost")
	}
	useIsolatedConfig(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	profiles = t.TempDir()
	prof := strings.Replace(onpremProfile, "BASEURL", srv.URL+"/v1", 1)
	if err := os.WriteFile(filepath.Join(profiles, "onprem.yaml"), []byte(prof), 0o644); err != nil {
		t.Fatal(err)
	}
	return profiles, home
}

func TestOnPrem_PlanAndRefusals(t *testing.T) {
	profiles, _ := onprem(t)
	p := fake.New()
	run := func(args ...string) (string, error) {
		return execute(t, p, append([]string{"--profile-dir", profiles}, args...)...)
	}
	base := []string{"create", "demo", "--image=ubuntu", "--mount-none", "--profile=onprem"}

	out, err := run(append(append([]string{"--output", "json"}, base...), "--plan", "--agent=pi")...)
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	var pl createPlan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatal(err)
	}
	if pl.Agents == nil || strings.Join(*pl.Agents, ",") != "pi,opencode" {
		t.Errorf("agents = %v", pl.Agents)
	}
	for _, r := range pl.Network.Allow {
		if r.Domain == "api.anthropic.com" {
			t.Errorf("pi's api.anthropic.com is still allowed: %+v", pl.Network.Allow)
		}
	}
	if len(pl.Network.Dropped) != 1 || pl.Network.Dropped[0].Domain != "api.anthropic.com" || pl.Network.Dropped[0].Source != "agent:pi" {
		t.Errorf("dropped = %+v", pl.Network.Dropped)
	}
	if len(pl.ModelProviders) != 1 || pl.ModelProviders[0].Discover != "litellm" {
		t.Errorf("modelProviders = %+v", pl.ModelProviders)
	}
	if len(pl.Secrets) != 1 || pl.Secrets[0].Name != "LLM_KEY" {
		t.Errorf("the provider's key isn't declared: %+v", pl.Secrets)
	}

	for _, c := range []struct {
		extra []string
		want  string
	}{
		{[]string{"--agent=claude"}, "allow only pi, opencode"},
		{[]string{"--allow=api.openai.com"}, "deny *.openai.com"},
		{[]string{"--allow=https://downloads.claude.ai"}, "deny *.claude.ai"},
		{[]string{"--no-network-policy"}, "couldn't enforce"},
	} {
		if _, err := run(append(append([]string{}, base...), c.extra...)...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err = %v, want %q", c.extra, err, c.want)
		}
	}
	text, err := run(append(append([]string{}, base...), "--plan", "--allow-preset=claude", "--allow-preset=pypi")...)
	if err != nil || !strings.Contains(text, "left out api.anthropic.com (from preset:claude") || !strings.Contains(text, "Agents: only pi, opencode") {
		t.Errorf("plan with the claude preset: %v\n%s", err, text)
	}

	// The restriction outlives create: network allow refuses too.
	if out, err := run(base...); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if _, err := run("network", "allow", "--", "demo", "api.openai.com"); err == nil || !strings.Contains(err.Error(), "deny") {
		t.Errorf("network allow of a denied host: err = %v", err)
	}
	if out, err := run("network", "allow", "--allow-preset=pi", "--", "demo"); err != nil || !strings.Contains(out, "left out api.anthropic.com") || strings.Contains(out, "api.anthropic.com:443") {
		t.Errorf("network allow --allow-preset=pi: %v\n%s", err, out)
	}
	st, _ := run("--output", "json", "status", "demo")
	if !strings.Contains(st, `"agents": [`) || !strings.Contains(st, `"modelProviders": [`) {
		t.Errorf("status lacks agents or providers: %s", st)
	}
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, data)
	}
	return m
}

func TestModelsSync_DiscoversAndWritesEachHarness(t *testing.T) {
	profiles, home := onprem(t)
	p := localGuest{fake.New()}
	if out, err := executeProvider(t, p, "--profile-dir", profiles, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=onprem"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	// Someone's own provider in pi's file, and an opencode file with
	// comments: the first is kept, the second left alone.
	piFile := filepath.Join(home, ".pi", "agent", "models.json")
	os.MkdirAll(filepath.Dir(piFile), 0o755)
	os.WriteFile(piFile, []byte(`{"providers": {"mine": {"baseUrl": "http://x"}}}`), 0o644)
	ocFile := filepath.Join(home, ".config", "opencode", "opencode.json")
	os.MkdirAll(filepath.Dir(ocFile), 0o755)
	os.WriteFile(ocFile, []byte("{\n  // mine\n  \"theme\": \"dark\"\n}\n"), 0o644)

	// First start, no key yet: the profile's own model is written.
	out, err := executeProvider(t, p, "start", "demo")
	if err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	if !strings.Contains(out, "LLM_KEY isn't set yet") || !strings.Contains(out, "corp: 1 model(s) from the profile: big") {
		t.Errorf("first start = %s", out)
	}
	if !strings.Contains(out, "opencode.json (opencode): left alone") {
		t.Errorf("the JSONC file wasn't reported as left alone:\n%s", out)
	}

	// Setting the key fetches the models.
	out, err = executeStdin(t, p, "sk-test\n", "secret", "set", "--", "demo", "LLM_KEY")
	if err != nil {
		t.Fatalf("secret set: %v\n%s", err, out)
	}
	if !strings.Contains(out, "corp: 2 model(s) from "+"http") || !strings.Contains(out, "small, big") {
		t.Errorf("secret set didn't sync: %s", out)
	}
	if strings.Contains(out, "sk-test") {
		t.Error("the key was printed")
	}

	pi := readJSON(t, piFile)
	ps := pi["providers"].(map[string]any)
	if _, ok := ps["mine"]; !ok {
		t.Error("pi: the user's own provider was dropped")
	}
	corp := ps["corp"].(map[string]any)
	if corp["apiKey"] != "!cat ~/.agentctl/secrets/LLM_KEY" || corp["api"] != "openai-completions" ||
		corp["compat"].(map[string]any)["maxTokensField"] != "max_tokens" {
		t.Errorf("pi provider = %v", corp)
	}
	models := corp["models"].([]any)
	small := models[0].(map[string]any)
	if small["id"] != "small" || small["name"] != "Small (DGX)" || small["contextWindow"] != float64(131072) || small["maxTokens"] != float64(65536) ||
		small["reasoning"] != true || small["compat"].(map[string]any)["thinkingFormat"] != "chat-template" ||
		small["thinkingLevelMap"].(map[string]any)["high"] != "xhigh" {
		t.Errorf("pi small = %v", small)
	}
	if big := models[1].(map[string]any); big["name"] != "Big model" || big["contextWindow"] != float64(262144) || len(models) != 2 {
		t.Errorf("pi models = %v", models)
	}
	if data, _ := os.ReadFile(ocFile); !strings.Contains(string(data), "// mine") {
		t.Error("the JSONC opencode file was overwritten")
	}

	// With the comments gone, opencode is configured too.
	os.WriteFile(ocFile, []byte(`{"theme": "dark"}`), 0o644)
	out, err = executeProvider(t, p, "--output", "json", "models", "sync", "--", "demo")
	if err != nil {
		t.Fatalf("models sync: %v\n%s", err, out)
	}
	var res syncResult
	if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Files) != 3 || !res.Providers[0].Discovered {
		t.Fatalf("sync = %s (%v)", out, err)
	}
	oc := readJSON(t, ocFile)
	if oc["theme"] != "dark" || oc["share"] != "disabled" || oc["$schema"] == nil {
		t.Errorf("opencode root = %v", oc)
	}
	ocp := oc["provider"].(map[string]any)["corp"].(map[string]any)
	if ocp["npm"] != "@ai-sdk/openai-compatible" || ocp["options"].(map[string]any)["apiKey"] != "{file:~/.agentctl/secrets/LLM_KEY}" {
		t.Errorf("opencode provider = %v", ocp)
	}
	osmall := ocp["models"].(map[string]any)["small"].(map[string]any)
	if lim := osmall["limit"].(map[string]any); lim["context"] != float64(131072) || lim["output"] != float64(65536) {
		t.Errorf("opencode small = %v", osmall)
	}
	if _, ok := ocp["models"].(map[string]any)["text-embed"]; ok {
		t.Error("an excluded model was written")
	}
	neutral := readJSON(t, filepath.Join(home, ".agentctl", "models.json"))
	if np := neutral["providers"].([]any)[0].(map[string]any); np["apiKeyFile"] != "~/.agentctl/secrets/LLM_KEY" || len(np["models"].([]any)) != 2 {
		t.Errorf("neutral = %v", neutral)
	}
}

func TestModelsSync_OnlyAllowedHarnesses(t *testing.T) {
	profiles, home := onprem(t)
	os.WriteFile(filepath.Join(profiles, "pionly.yaml"), []byte(`apiVersion: agentctl.dev/v1
kind: Profile
metadata: {name: pionly}
spec:
  agents: {allowed: [pi, claude]}
`), 0o644)
	p := localGuest{fake.New()}
	if out, err := executeProvider(t, p, "--profile-dir", profiles, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=onprem", "--profile=pionly"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	st, _ := executeProvider(t, p, "--output", "json", "status", "demo")
	if !strings.Contains(st, `"agents": [`+"\n"+`    "pi"`+"\n  ]") {
		t.Errorf("the agent lists don't intersect to pi: %s", st)
	}
	executeProvider(t, p, "start", "demo")
	if _, err := os.Stat(filepath.Join(home, ".config", "opencode", "opencode.json")); err == nil {
		t.Error("opencode was configured though only pi is allowed")
	}
	if _, err := os.Stat(filepath.Join(home, ".pi", "agent", "models.json")); err != nil {
		t.Error("pi wasn't configured")
	}
}
