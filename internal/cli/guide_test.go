package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/provider/fake"
	"github.com/apomonosi/sandboxing/internal/review"
)

const guideProfile = `apiVersion: agentctl.dev/v1
kind: Profile
metadata:
  name: onprem
spec:
  agents:
    allowed: [pi, opencode]
  network:
    denyLAN: true
    denyPresets: [cloud-ai]
    allow: []
  secrets:
    - name: LLM_KEY
      description: the model provider's API key
`

func TestGuide_WrittenAtStartIntoAllowedHarnesses(t *testing.T) {
	useIsolatedConfig(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	profiles := t.TempDir()
	if err := os.WriteFile(filepath.Join(profiles, "onprem.yaml"), []byte(guideProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	// The user's own global instructions for pi, kept around the block.
	piFile := filepath.Join(home, ".pi", "agent", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(piFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(piFile, []byte("# Mine\n\nUse tabs.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := localGuest{fake.New()}
	if out, err := executeProvider(t, p, "--profile-dir", profiles, "create", "demo", "--image=ubuntu", "--mount-none", "--profile=onprem"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	for i := 0; i < 2; i++ { // a second start replaces the block, not adds one
		if out, err := executeProvider(t, p, "start", "demo"); err != nil {
			t.Fatalf("start: %v\n%s", err, out)
		}
	}

	guide, err := os.ReadFile(filepath.Join(home, ".agentctl", "SANDBOX.md"))
	if err != nil {
		t.Fatalf("SANDBOX.md: %v", err)
	}
	for _, want := range []string{"agentctl sandbox", "Isolated mode", "on-premise models only", "`LLM_KEY`", "opencode, pi", "agentctl network allow demo"} {
		if !strings.Contains(string(guide), want) {
			t.Errorf("guide lacks %q:\n%s", want, guide)
		}
	}
	if strings.Contains(string(guide), guideBegin) {
		t.Error("SANDBOX.md carries the block markers")
	}

	pi, err := os.ReadFile(piFile)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(pi), guideBegin); n != 1 {
		t.Errorf("pi's AGENTS.md has %d guide blocks, want 1:\n%s", n, pi)
	}
	if !strings.HasPrefix(string(pi), guideBegin) || !strings.HasSuffix(string(pi), guideEnd+"\n\n# Mine\n\nUse tabs.\n") {
		t.Errorf("pi's AGENTS.md = %q, want the block first and the user's text kept after it", pi)
	}
	if fi, _ := os.Stat(piFile); fi.Mode().Perm() != 0o600 {
		t.Errorf("pi's AGENTS.md mode = %o, want its 0600 kept", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "opencode", "AGENTS.md")); err != nil {
		t.Errorf("opencode's AGENTS.md: %v", err)
	}
	for _, rel := range []string{".claude/CLAUDE.md", ".codex/AGENTS.md", ".gemini/GEMINI.md"} {
		if _, err := os.Stat(filepath.Join(home, rel)); err == nil {
			t.Errorf("~/%s written for an agent the profile doesn't allow", rel)
		}
	}
}

func TestGuide_LeavesLinksAlone(t *testing.T) {
	useIsolatedConfig(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	target := filepath.Join(t.TempDir(), "elsewhere.md")
	if err := os.WriteFile(target, []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	p := localGuest{fake.New()}
	if out, err := executeProvider(t, p, "create", "demo", "--image=ubuntu", "--mount-none"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	out, err := executeProvider(t, p, "start", "demo")
	if err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(target); string(data) != "theirs\n" {
		t.Errorf("the link's target was changed: %q", data)
	}
	if !strings.Contains(out, "left ~/.claude/CLAUDE.md alone") {
		t.Errorf("start output = %q, want a note about the link", out)
	}
}

func TestRenderGuide_Review(t *testing.T) {
	g := renderGuide(guideInput{
		name: "demo",
		mounts: []provider.Mount{
			{HostPath: "/home/u/proj", GuestPath: review.MountPoint},
			{HostPath: "/home/u/scratch", GuestPath: "/workspace", Writable: true},
		},
		rec: sandboxRecord{ModelProviders: []profile.ModelProvider{{ID: "dgx", Name: "DGX", BaseURL: "https://llm.example.com/v1"}}},
	})
	for _, want := range []string{
		"Review mode",
		"`/home/u/proj.agentctl/default`",
		"branch `agent/<task>`",
		"agentctl changes fetch demo <task>",
		"**Commit your work**",
		"`/mnt/agentctl/review`: read-only (the project under review)",
		"`/workspace`: writable",
		"DGX (`dgx`) at https://llm.example.com/v1",
	} {
		if !strings.Contains(g, want) {
			t.Errorf("guide lacks %q:\n%s", want, g)
		}
	}
	for _, unwanted := range []string{"on-premise", "## Secrets", "## Agents"} {
		if strings.Contains(g, unwanted) {
			t.Errorf("guide has %q for a sandbox without it:\n%s", unwanted, g)
		}
	}
}
