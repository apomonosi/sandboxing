package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

const filesProfile = `apiVersion: agentctl.dev/v1
kind: Profile
metadata:
  name: llm
spec:
  network:
    denyLAN: true
    allow: []
  files:
    - path: .pi/agent/models.json
      mode: "0644"
      content: |
        {"apiKey": "!cat ~/.agentctl/secrets/LLM_KEY"}
  secrets:
    - name: LLM_KEY
      description: the model provider's API key
`

// guestHome sets up an isolated config, a profile directory holding
// filesProfile, and a $HOME the localGuest's scripts write into.
func guestHome(t *testing.T) (profiles, home string) {
	t.Helper()
	useIsolatedConfig(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	profiles = t.TempDir()
	if err := os.WriteFile(filepath.Join(profiles, "llm.yaml"), []byte(filesProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	return profiles, home
}

func executeStdin(t *testing.T, p provider.Provider, stdin string, args ...string) (string, error) {
	t.Helper()
	reg := provider.NewRegistry()
	reg.Register("test", func() (provider.Provider, error) { return p, nil })
	root := NewRootCmd(reg)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"--provider", "test"}, args...))
	err := root.Execute()
	return out.String(), err
}

func TestCreatePlan_ListsFilesAndSecrets(t *testing.T) {
	profiles, _ := guestHome(t)
	out, err := execute(t, fake.New(), "--profile-dir", profiles, "--output", "json", "create", "demo", "--image=ubuntu", "--mount-none", "--plan", "--profile=llm")
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	var pl createPlan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatal(err)
	}
	if len(pl.Files) != 1 || pl.Files[0].Path != ".pi/agent/models.json" || pl.Files[0].Mode != "0644" || pl.Files[0].Size == 0 {
		t.Errorf("plan files = %+v", pl.Files)
	}
	if strings.Contains(out, "!cat") {
		t.Errorf("the plan carries a file's content:\n%s", out)
	}
	if len(pl.Secrets) != 1 || pl.Secrets[0].Name != "LLM_KEY" {
		t.Errorf("plan secrets = %+v", pl.Secrets)
	}
	text, _ := execute(t, fake.New(), "--profile-dir", profiles, "create", "demo", "--image=ubuntu", "--mount-none", "--plan", "--profile=llm")
	for _, want := range []string{"File: ~/.pi/agent/models.json (mode 0644", "Secret: LLM_KEY: the model provider's API key"} {
		if !strings.Contains(text, want) {
			t.Errorf("plan text lacks %q:\n%s", want, text)
		}
	}
}

func TestGuestFiles_WrittenAtFirstStartOnly(t *testing.T) {
	profiles, home := guestHome(t)
	p := localGuest{fake.New()}
	if out, err := executeProvider(t, p, "--profile-dir", profiles, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=llm"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	target := filepath.Join(home, ".pi", "agent", "models.json")
	if _, err := os.Stat(target); err == nil {
		t.Fatal("the file was written before the sandbox started")
	}
	out, err := executeProvider(t, p, "start", "demo")
	if err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	if !strings.Contains(out, "wrote ~/.pi/agent/models.json") || !strings.Contains(out, "agentctl secret set demo <NAME>") {
		t.Errorf("start output = %q", out)
	}
	data, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(data), "LLM_KEY") {
		t.Fatalf("models.json = %q, %v", data, err)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode = %o, want 0644", fi.Mode().Perm())
	}

	// The agent's edit survives the next start.
	os.WriteFile(target, []byte("edited"), 0o644)
	executeProvider(t, p, "stop", "demo")
	if out, err := executeProvider(t, p, "start", "demo"); err != nil || strings.Contains(out, "models.json") {
		t.Fatalf("second start: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(target); string(data) != "edited" {
		t.Errorf("models.json = %q, want the sandbox's edit kept", data)
	}

	// status lists the declared secret; delete drops the record.
	st, _ := executeProvider(t, p, "--output", "json", "status", "demo")
	if !strings.Contains(st, `"secrets": [`) || !strings.Contains(st, "LLM_KEY") {
		t.Errorf("status = %s, want the declared secret", st)
	}
	executeProvider(t, p, "stop", "demo")
	if out, err := executeProvider(t, p, "delete", "demo"); err != nil {
		t.Fatalf("delete: %v\n%s", err, out)
	}
	if rp, _ := recordPath("demo"); fileExists(rp) {
		t.Error("delete left the sandbox's record behind")
	}
}

func TestGuestFiles_KeepsAFileAlreadyThere(t *testing.T) {
	profiles, home := guestHome(t)
	target := filepath.Join(home, ".pi", "agent", "models.json")
	os.MkdirAll(filepath.Dir(target), 0o755)
	os.WriteFile(target, []byte("mine"), 0o600)
	p := localGuest{fake.New()}
	executeProvider(t, p, "--profile-dir", profiles, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=llm")
	out, err := executeProvider(t, p, "start", "demo")
	if err != nil || !strings.Contains(out, "kept it rather than the profile's") {
		t.Fatalf("start: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(target); string(data) != "mine" {
		t.Errorf("models.json = %q, want it kept", data)
	}
}

func TestSecret_SetListDelete(t *testing.T) {
	profiles, home := guestHome(t)
	p := localGuest{fake.New()}
	executeProvider(t, p, "--profile-dir", profiles, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=llm")

	if _, err := executeStdin(t, p, "sk-123\n", "secret", "set", "--", "demo", "LLM_KEY"); err == nil || !strings.Contains(err.Error(), "isn't running") {
		t.Fatalf("set on a stopped sandbox: err = %v", err)
	}
	if out, _ := executeProvider(t, p, "secret", "list", "demo"); !strings.Contains(out, "not running") {
		t.Errorf("list (stopped) = %q", out)
	}
	executeProvider(t, p, "start", "demo")

	out, err := executeStdin(t, p, "sk-123\n", "secret", "set", "--", "demo", "LLM_KEY")
	if err != nil {
		t.Fatalf("set: %v\n%s", err, out)
	}
	if strings.Contains(out, "sk-123") {
		t.Errorf("set echoed the value: %q", out)
	}
	file := filepath.Join(home, ".agentctl", "secrets", "LLM_KEY")
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "sk-123" {
		t.Fatalf("secret file = %q, %v; want the value without the newline", data, err)
	}
	for path, want := range map[string]os.FileMode{file: 0o600, filepath.Dir(file): 0o700} {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", path, fi.Mode().Perm(), want)
		}
	}

	out, err = executeStdin(t, p, "x", "secret", "set", "--", "demo", "OTHER_TOKEN")
	if err != nil || !strings.Contains(out, "don't declare OTHER_TOKEN") {
		t.Errorf("set undeclared: %v\n%s", err, out)
	}
	if _, err := executeStdin(t, p, "\n", "secret", "set", "--", "demo", "LLM_KEY"); err == nil {
		t.Error("an empty value was accepted")
	}
	if _, err := executeStdin(t, p, "x", "secret", "set", "--", "demo", "../etc"); err == nil {
		t.Error("a bad name was accepted")
	}

	out, err = executeProvider(t, p, "--output", "json", "secret", "list", "--", "demo")
	if err != nil {
		t.Fatalf("list: %v\n%s", err, out)
	}
	var res secretListing
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if !res.Running || len(res.Secrets) != 2 ||
		res.Secrets[0].Name != "LLM_KEY" || !res.Secrets[0].Declared || res.Secrets[0].Set == nil || !*res.Secrets[0].Set ||
		res.Secrets[1].Name != "OTHER_TOKEN" || res.Secrets[1].Declared {
		t.Errorf("list = %s", out)
	}
	if strings.Contains(out, "sk-123") {
		t.Error("list shows a value")
	}

	if out, err := executeProvider(t, p, "secret", "delete", "--", "demo", "LLM_KEY"); err != nil {
		t.Fatalf("delete: %v\n%s", err, out)
	}
	if fileExists(file) {
		t.Error("the secret is still there")
	}
	out, _ = executeProvider(t, p, "secret", "list", "demo")
	if !strings.Contains(out, "LLM_KEY") || !strings.Contains(out, "NO") {
		t.Errorf("list after delete = %q", out)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
