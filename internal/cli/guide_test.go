package cli

import (
	"os"
	"os/exec"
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
	for _, unwanted := range []string{"on-premise", "## Secrets", "## Agents", "pi-subagents"} {
		if strings.Contains(g, unwanted) {
			t.Errorf("guide has %q for a sandbox without it:\n%s", unwanted, g)
		}
	}
}

func TestRenderGuide_Subagents(t *testing.T) {
	g := renderGuide(guideInput{
		name:   "demo",
		mounts: []provider.Mount{{HostPath: "/home/u/proj", GuestPath: review.MountPoint}},
		rec:    sandboxRecord{PiPackages: []string{"npm:pi-subagents@0.90.0"}},
	})
	for _, want := range []string{"## Subagents (pi-subagents)", "`worktree: true`", "only `agent/<task>` branches reach the user", subagentsConfigPath} {
		if !strings.Contains(g, want) {
			t.Errorf("guide lacks %q:\n%s", want, g)
		}
	}
	g = renderGuide(guideInput{name: "demo", rec: sandboxRecord{PiPackages: []string{"npm:other"}}})
	if strings.Contains(g, "pi-subagents") {
		t.Errorf("guide mentions pi-subagents without it:\n%s", g)
	}
}

// TestGuide_SubtaskRecipeWorks runs the guide's subtask recipe as the agent
// would, copied from the guide it was given: the task appears in `changes
// list`, and fetches.
func TestGuide_SubtaskRecipeWorks(t *testing.T) {
	project, guestRoot := reviewFixture(t)
	p := localGuest{fake.New()}
	for _, args := range [][]string{
		{"create", "demo", "--image=ubuntu", "--mount-none", "--mount-review", project},
		{"start", "demo"},
	} {
		if out, err := executeProvider(t, p, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	guide, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".agentctl", "SANDBOX.md"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := shBlocks(string(guide))
	if len(blocks) != 5 {
		t.Fatalf("the guide has %d sh blocks, want 5 (start from the host, start from a commit, merge, cherry-pick, remove):\n%s", len(blocks), guide)
	}
	start, startFrom, merge, pick, remove := blocks[0], blocks[1], blocks[2], blocks[3], blocks[4]
	agent := func(script string) {
		t.Helper()
		if out, err := exec.Command("sh", "-ec", script).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s\n%s", err, script, out)
		}
	}
	repo := filepath.Join(guestRoot, project)
	commit := func(task, file string) string {
		t.Helper()
		wt := repo + ".agentctl/" + task
		if err := os.WriteFile(filepath.Join(wt, file), []byte(file+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", "-A")
		runGit(t, wt, "commit", "-q", "-m", "add "+file)
		return runGit(t, wt, "rev-parse", "HEAD")
	}

	// From the host's HEAD.
	agent(strings.Replace(start, "t=<task>", "t=fix-docs", 1))
	commit("fix-docs", "docs.md")
	out, err := executeProvider(t, p, "--output", "json", "changes", "list", "demo")
	if err != nil || !strings.Contains(out, `"name": "fix-docs"`) {
		t.Fatalf("changes list = %v\n%s", err, out)
	}
	if out, err := executeProvider(t, p, "changes", "fetch", "demo", "fix-docs"); err != nil {
		t.Fatalf("fetch fix-docs: %v\n%s", err, out)
	}

	// From a commit on the agent's own task: fetchable once that task is.
	parent := commit("default", "base-work.go")
	agent(strings.NewReplacer("t=<task>", "t=follow-up", "<commit>", parent).Replace(startFrom))
	commit("follow-up", "more.go")
	if _, err := executeProvider(t, p, "changes", "fetch", "demo", "follow-up"); err == nil {
		t.Error("follow-up fetched before the task its base is on")
	}
	for _, task := range []string{"default", "follow-up"} {
		if out, err := executeProvider(t, p, "changes", "fetch", "demo", task); err != nil {
			t.Fatalf("fetch %s: %v\n%s", task, err, out)
		}
	}

	// Bringing subtasks back into the main task, in its worktree. The host
	// moves on first, so a plain merge of fix-docs would drag that commit
	// in; the cherry-pick takes only fix-docs' own.
	if err := os.WriteFile(filepath.Join(project, "host.txt"), []byte("host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, project, "add", ".")
	runGit(t, project, "commit", "-q", "-m", "host moves on")
	fresh := strings.Replace(start, "t=<task>", "t=fix-more", 1)
	agent(fresh)
	commit("fix-more", "more-docs.md")
	main := repo + ".agentctl/default"
	inMain := func(script string) {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = main
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s\n%s", err, script, out)
		}
	}
	inMain(strings.ReplaceAll(pick, "<sub>", "fix-more"))
	inMain(strings.ReplaceAll(merge, "<sub>", "follow-up"))
	for _, sub := range []string{"fix-more", "follow-up", "fix-docs"} {
		agent(strings.Replace(remove, "t=<sub>", "t="+sub, 1))
	}

	out, err = executeProvider(t, p, "--output", "json", "changes", "list", "demo")
	if err != nil {
		t.Fatalf("changes list: %v\n%s", err, out)
	}
	for _, gone := range []string{"fix-more", "follow-up", "fix-docs"} {
		if strings.Contains(out, `"name": "`+gone+`"`) {
			t.Errorf("%s still listed after removing it:\n%s", gone, out)
		}
	}
	if strings.Contains(out, "host moves on") {
		t.Errorf("the host's own commit shows up as the task's:\n%s", out)
	}
	for _, want := range []string{"add more-docs.md", "add more.go", "add base-work.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("default lacks %q after bringing the subtasks in:\n%s", want, out)
		}
	}
	if out, err := executeProvider(t, p, "changes", "fetch", "demo", "default"); err != nil {
		t.Fatalf("fetch default after the merges: %v\n%s", err, out)
	}
}

// shBlocks returns the ```sh blocks of a Markdown document.
func shBlocks(md string) []string {
	var out []string
	for _, part := range strings.Split(md, "```sh\n")[1:] {
		body, _, _ := strings.Cut(part, "```")
		out = append(out, body)
	}
	return out
}
