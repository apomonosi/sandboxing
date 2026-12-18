package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/provider/fake"
	"github.com/apomonosi/sandboxing/internal/review"
)

// TestJSONContract produces every --output json document the VS Code
// extension reads, from a real run of each command, and writes them to
// $AGENTCTL_JSON_CONTRACT_DIR when that is set. The extension's tests
// parse whatever they find there (editors/vscode/src/test), so CI catches
// the CLI and the extension drifting apart.
func TestJSONContract(t *testing.T) {
	dir := os.Getenv("AGENTCTL_JSON_CONTRACT_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	project, guestRoot := reviewFixture(t)
	p := localGuest{fake.New()}

	docs := map[string][]string{
		"version.json":  {"--output", "json", "version"},
		"presets.json":  {"--output", "json", "profile", "presets"},
		"profiles.json": {"--output", "json", "profile", "list"},
		"plan-review.json": {"--output", "json", "create", "demo", "--image=ubuntu", "--plan", "--agent=claude",
			"--allow-preset=apt", "--allow=example.com:443", "--port=8080:80", "--mount-none", "--mount-review", project},
		"plan-live.json": {"--output", "json", "create", "live", "--image=ubuntu", "--plan", "--mount-only", t.TempDir() + ":w"},
	}
	for file, args := range docs {
		writeDoc(t, p, dir, file, args...)
	}
	writeImagesDoc(t, dir)

	if out, err := executeProvider(t, p, "create", "demo", "--image=ubuntu", "--mount-none", "--mount-review", project); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if out, err := executeProvider(t, p, "start", "demo"); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	if out, err := executeProvider(t, p, "create", "other", "--image=ubuntu", "--mount-only", t.TempDir()+":w"); err != nil {
		t.Fatalf("create other: %v\n%s", err, out)
	}
	writeDoc(t, p, dir, "changes-empty.json", "--output", "json", "changes", "list", "demo")

	wt := filepath.Join(guestRoot, project+".agentctl", review.DefaultTask)
	os.MkdirAll(filepath.Join(wt, ".vscode"), 0o755)
	os.WriteFile(filepath.Join(wt, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(wt, ".vscode", "settings.json"), []byte("{}\n"), 0o644)
	runGit(t, wt, "add", "-A")
	runGit(t, wt, "commit", "-q", "-m", "add main")
	os.WriteFile(filepath.Join(wt, "notes.txt"), []byte("wip\n"), 0o644)
	if out, err := executeProvider(t, p, "task", "new", "demo", "second"); err != nil {
		t.Fatalf("task new: %v\n%s", err, out)
	}

	if out, err := executeProvider(t, p, "network", "allow", "--allow-preset=pypi", "--allow-lan-host=llm.corp.example:443", "--", "demo", "10.1.2.3:8000"); err != nil {
		t.Fatalf("network allow: %v\n%s", err, out)
	}
	writeDoc(t, p, dir, "network.json", "--output", "json", "network", "show", "--", "demo")
	writeDoc(t, p, dir, "network-change.json", "--output", "json", "network", "revoke", "--", "demo", "pypi.org")
	writeDoc(t, p, dir, "list.json", "--output", "json", "list")
	writeDoc(t, p, dir, "status.json", "--output", "json", "status", "demo")
	writeDoc(t, p, dir, "changes.json", "--output", "json", "changes", "list", "demo")

	// A profile with files and secrets, on a provider of its own so the
	// documents above stay as they are.
	profiles := t.TempDir()
	if err := os.WriteFile(filepath.Join(profiles, "llm.yaml"), []byte(filesProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	pk := localGuest{fake.New()}
	writeDoc(t, pk, dir, "plan-files.json", "--profile-dir", profiles, "--output", "json", "create", "keyed", "--image=ubuntu", "--plan", "--mount-none", "--profile=llm")
	for _, args := range [][]string{
		{"--profile-dir", profiles, "create", "keyed", "--image=ubuntu", "--mount-none", "--profile=llm"},
		{"start", "keyed"},
	} {
		if out, err := executeProvider(t, pk, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if out, err := executeStdin(t, pk, "x", "secret", "set", "--", "keyed", "EXTRA_TOKEN"); err != nil {
		t.Fatalf("secret set: %v\n%s", err, out)
	}
	writeDoc(t, pk, dir, "secrets.json", "--output", "json", "secret", "list", "--", "keyed")
	writeDoc(t, pk, dir, "status-secrets.json", "--output", "json", "status", "--", "keyed")

	// An on-premise profile: agents, denied hosts, a model endpoint.
	onpremDir := t.TempDir()
	prof := strings.Replace(onpremProfile, "BASEURL", "https://llm.corp.example/v1", 1)
	if err := os.WriteFile(filepath.Join(onpremDir, "onprem.yaml"), []byte(prof), 0o644); err != nil {
		t.Fatal(err)
	}
	writeDoc(t, localGuest{fake.New()}, dir, "plan-onprem.json", "--profile-dir", onpremDir, "--output", "json", "create", "op",
		"--image=ubuntu", "--plan", "--mount-none", "--profile=onprem", "--agent=pi")
}

// TestJSONContract_ModelsSync writes models-sync.json: a sync against a
// fake LiteLLM.
func TestJSONContract_ModelsSync(t *testing.T) {
	dir := os.Getenv("AGENTCTL_JSON_CONTRACT_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	profiles, _ := onprem(t)
	p := localGuest{fake.New()}
	for _, args := range [][]string{
		{"--profile-dir", profiles, "create", "op", "--image=ubuntu", "--mount-none", "--profile=onprem"},
		{"start", "op"},
	} {
		if out, err := executeProvider(t, p, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if out, err := executeStdin(t, p, "sk-test", "secret", "set", "--", "op", "LLM_KEY"); err != nil {
		t.Fatalf("secret set: %v\n%s", err, out)
	}
	writeDoc(t, p, dir, "models-sync.json", "--output", "json", "models", "sync", "--", "op")
	writeDoc(t, p, dir, "status-onprem.json", "--output", "json", "status", "--", "op")
}

func writeDoc(t *testing.T, p localGuest, dir, file string, args ...string) {
	t.Helper()
	out, err := executeProvider(t, p, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("%v: not one JSON document:\n%s", args, out)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}

// limaTemplates is a provider that lists Lima templates, registered as
// "lima" so `image suggest` uses Lima's spelling.
type limaTemplates struct{ *fake.Provider }

func (limaTemplates) AvailableImages(context.Context) ([]string, error) {
	return []string{"template://ubuntu-lts", "template://debian-12", "template://fedora", "template://docker", "template://opensuse-leap"}, nil
}

// writeImagesDoc writes images.json: `image suggest` as the Lima backend
// answers it.
func writeImagesDoc(t *testing.T, dir string) {
	t.Helper()
	reg := provider.NewRegistry()
	reg.Register("lima", func() (provider.Provider, error) { return limaTemplates{fake.New()}, nil })
	root := NewRootCmd(reg)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--provider", "lima", "--output", "json", "image", "suggest"})
	if err := root.Execute(); err != nil {
		t.Fatalf("image suggest: %v\n%s", err, out.String())
	}
	if !json.Valid(out.Bytes()) {
		t.Fatalf("image suggest: not one JSON document:\n%s", out.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "images.json"), out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The extension puts "--" before every positional argument, so that a
// file the agent named like a flag stays a file name. Each command it
// runs must accept that shape.
func TestExtensionArgvShapes(t *testing.T) {
	project, guestRoot := reviewFixture(t)
	p := localGuest{fake.New()}
	run := func(args ...string) (string, error) {
		t.Helper()
		return executeProvider(t, p, args...)
	}
	if out, err := run("create", "--image=ubuntu", "--mount-none", "--mount-review="+project, "--", "demo"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	// The create wizard's network step: a LAN host by IP and port, a
	// public host, presets.
	out, err := run("--output=json", "create", "--plan", "--image=ubuntu", "--mount-none", "--mount-review="+project,
		"--allow=10.1.2.3:8000", "--allow=inference.example.com:443", "--allow-preset=apt", "--allow-preset=pypi",
		"--allow-lan-host=llm.corp.example:443", "--agent=claude", "--", "wizard")
	if err != nil {
		t.Fatalf("wizard plan: %v\n%s", err, out)
	}
	var pl createPlan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range pl.Network.Allow {
		got[r.Domain] = r.Source
	}
	if got["10.1.2.3"] != "allow" || got["inference.example.com"] != "allow" || got["archive.ubuntu.com"] != "preset:apt" || got["pypi.org"] != "preset:pypi" || !pl.Network.DenyLAN {
		t.Errorf("wizard plan network = %+v", pl.Network)
	}
	// The wizard's data folders: a writable scratch folder at its own
	// path and read-only test cases, beside the review mount.
	scratch, cases := t.TempDir(), t.TempDir()
	out, err = run("--output=json", "create", "--plan", "--image=ubuntu", "--mount-only="+scratch+":w",
		"--mount-only="+cases+":/cases:ro", "--mount-review="+project, "--", "data")
	if err != nil {
		t.Fatalf("data folders plan: %v\n%s", err, out)
	}
	pl = createPlan{}
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatal(err)
	}
	mounts := map[string]string{}
	for _, m := range pl.Mounts {
		mounts[m.GuestPath] = fmt.Sprintf("%s w=%v review=%v", m.HostPath, m.Writable, m.Review)
	}
	if pl.Mode != ModeReview {
		t.Errorf("review sandbox with a scratch folder: plan mode = %s, want review", pl.Mode)
	}
	if len(mounts) != 3 || mounts[scratch] != scratch+" w=true review=false" || mounts["/cases"] != cases+" w=false review=false" ||
		!strings.HasSuffix(mounts[review.MountPoint], "review=true") {
		t.Errorf("data folders plan mounts = %v", mounts)
	}
	if out, err := run("create", "--plan", "--image=ubuntu", "--mount-none", "--allow=10.1.2.3", "--", "x"); err == nil {
		t.Errorf("a LAN address without ports: want an error\n%s", out)
	}

	for _, args := range [][]string{
		{"start", "--", "demo"},
		{"--output=json", "status", "--", "demo"},
		{"task", "new", "--", "demo", "second"},
		{"--output=json", "changes", "list", "--", "demo"},
		{"changes", "show", "--base", "--", "demo", "default", "README.md"},
		{"--output=json", "network", "show", "--", "demo"},
		{"--output=json", "network", "allow", "--allow-preset=apt", "--", "demo", "10.1.2.3:8000", "pypi.org:443"},
		{"--output=json", "network", "revoke", "--allow-preset=apt", "--", "demo", "pypi.org"},
		{"--output=json", "network", "allow", "--lan", "--", "demo"},
		{"--output=json", "network", "allow", "--allow-lan-host=llm.corp.example:443", "--", "demo"},
		{"--output=json", "network", "revoke", "--lan", "--", "demo"},
	} {
		if out, err := run(args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}

	// A protected, uncommitted file in the sandbox, and a flag-shaped
	// argument after "--": it must be taken as a path, not as
	// --allow-protected.
	wt := filepath.Join(guestRoot, project+".agentctl", review.DefaultTask)
	os.MkdirAll(filepath.Join(wt, ".vscode"), 0o755)
	os.WriteFile(filepath.Join(wt, ".vscode", "tasks.json"), []byte("{}\n"), 0o644)
	out, err = run("changes", "apply", "--", "demo", "default", ".vscode/tasks.json", "--allow-protected")
	if err == nil {
		t.Fatalf("apply of a protected path with a flag-shaped path after --: want a refusal\n%s", out)
	}
	if !strings.Contains(err.Error(), "protected") {
		t.Errorf("apply refused for another reason: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(project, ".vscode", "tasks.json")); statErr == nil {
		t.Fatal("the protected file reached the project")
	}
	// The agent terminal: exec's own flags before the sandbox name, the
	// guest command after "--".
	if out, err := run("exec", "--tty", "--workdir="+wt, "demo", "--", "sh", "-c", "pwd"); err != nil || strings.TrimSpace(out) != wt {
		t.Errorf("agent terminal argv: %q, %v; want it run in %s", out, err, wt)
	}
	if out, err := run("stop", "--", "demo"); err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if out, err := run("delete", "--force", "--", "demo"); err != nil {
		t.Fatalf("delete: %v\n%s", err, out)
	}
}

// TestJSONContract_Files writes files-ls.json, files-stat.json and
// files-grep.json: what the extension's Sandbox Files view reads.
func TestJSONContract_Files(t *testing.T) {
	dir := os.Getenv("AGENTCTL_JSON_CONTRACT_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	p, files := filesGuest(t)
	writeDoc(t, p, dir, "files-ls.json", "--output", "json", "files", "ls", "--", "demo", files)
	writeDoc(t, p, dir, "files-stat.json", "--output", "json", "files", "stat", "--", "demo", filepath.Join(files, "main.go"))
	writeDoc(t, p, dir, "files-grep.json", "--output", "json", "files", "grep", "-i", "--", "demo", files, "needle")
}
