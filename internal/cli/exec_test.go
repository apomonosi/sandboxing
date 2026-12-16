package cli

import (
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

func TestCLI_ExecWorkdirAndTTYReachTheProvider(t *testing.T) {
	useIsolatedConfig(t)
	p := previewingFake{fake.New()}
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"exec", "--workdir", "/src/app/", "demo", "--", "ls"}, "fakectl exec demo --in /src/app -- ls"},
		{[]string{"exec", "-t", "demo", "--", "vim"}, "fakectl exec demo --pty -- vim"},
		{[]string{"exec", "-T", "demo", "--", "cat"}, "fakectl exec demo --no-pty -- cat"},
		{[]string{"shell", "demo", "--workdir", "/src"}, "fakectl shell demo --in /src"},
	}
	for _, tt := range tests {
		out, err := executeWith(t, p, append([]string{"--preview"}, tt.args...)...)
		if err != nil {
			t.Fatalf("%v: %v (%s)", tt.args, err, out)
		}
		if strings.TrimSpace(out) != tt.want {
			t.Errorf("%v: output = %q, want %q", tt.args, strings.TrimSpace(out), tt.want)
		}
	}
}

func TestCLI_ExecRejectsBadWorkdirAndTTYCombination(t *testing.T) {
	useIsolatedConfig(t)
	p := previewingFake{fake.New()}
	for _, args := range [][]string{
		{"exec", "--workdir", "src", "demo", "--", "ls"},
		{"exec", "-t", "-T", "demo", "--", "ls"},
		{"shell", "--workdir", "relative", "demo"},
	} {
		if out, err := executeWith(t, p, append([]string{"--preview"}, args...)...); err == nil {
			t.Errorf("%v: succeeded (%s), want an error", args, out)
		}
	}
}

// The inner command's own flags still pass through untouched: exec stops
// parsing flags at the instance name.
func TestCLI_ExecInnerTFlagIsNotAgentctls(t *testing.T) {
	useIsolatedConfig(t)
	p := previewingFake{fake.New()}
	out, err := executeWith(t, p, "--preview", "exec", "demo", "--", "ls", "-t")
	if err != nil {
		t.Fatalf("%v (%s)", err, out)
	}
	if strings.TrimSpace(out) != "fakectl exec demo -- ls -t" {
		t.Errorf("output = %q, want the inner -t left alone", out)
	}
}
