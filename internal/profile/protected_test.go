package profile

import (
	"strings"
	"testing"
)

func TestMatchProtected(t *testing.T) {
	pats := ProtectedPathPatterns(MountPolicy{ProtectedPaths: []string{"ci/*.sh", "config/secrets.yaml"}})
	tests := []struct {
		file string
		want string // matching pattern, "" for none
	}{
		{".vscode/settings.json", ".vscode/"},
		{"sub/project/.vscode/tasks.json", ".vscode/"},
		{".VSCode/Settings.json", ".vscode/"},
		{".envrc", ".envrc"},
		{"pkg/.envrc", ".envrc"},
		{"app.code-workspace", "*.code-workspace"},
		{".github/workflows/ci.yml", ".github/"},
		{".gitattributes", ".gitattributes"},
		{"ci/deploy.sh", "ci/*.sh"},
		{"config/secrets.yaml", "config/secrets.yaml"},
		{"./.husky/pre-commit", ".husky/"},

		// Not protected.
		{"src/main.go", ""},
		{"docs/vscode.md", ""},
		{"nested/ci/deploy.sh", ""},      // anchored pattern
		{"ci/deploy/run.sh", ""},         // * doesn't cross /
		{".vscode", ""},                  // a file named like the dir pattern
		{"Makefile", ""},                 // deliberately not built in
		{"README.envrc.md", ""},
	}
	for _, tt := range tests {
		if got := MatchProtected(tt.file, pats); got != tt.want {
			t.Errorf("MatchProtected(%q) = %q, want %q", tt.file, got, tt.want)
		}
	}
}

// A path that tries to climb out with .. is cleaned first, so it can't
// slip past an anchored pattern.
func TestMatchProtected_CleansPath(t *testing.T) {
	if got := MatchProtected("src/../.envrc", DefaultProtectedPaths); got != ".envrc" {
		t.Errorf("MatchProtected(src/../.envrc) = %q, want .envrc", got)
	}
}

func TestValidateProtectedPattern(t *testing.T) {
	for _, ok := range []string{".envrc", "ci/*.sh", "build/", "*.code-workspace"} {
		if err := validateProtectedPattern(ok); err != nil {
			t.Errorf("validateProtectedPattern(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "/abs", "a//b", "../up", "a/./b", `win\path`, "[unclosed"} {
		if err := validateProtectedPattern(bad); err == nil {
			t.Errorf("validateProtectedPattern(%q) = nil, want an error", bad)
		}
	}
}

func TestValidate_ProtectedPathsReportedWithIndex(t *testing.T) {
	errs := validateMountPolicy(MountPolicy{ProtectedPaths: []string{".envrc", "/abs"}})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "protectedPaths[1]") {
		t.Errorf("validateMountPolicy() = %v, want one error naming protectedPaths[1]", errs)
	}
}

func TestMergeMountPolicy_AllowWritableAndProtectedPaths(t *testing.T) {
	org := MountPolicy{AllowWritable: allow(false), ProtectedPaths: []string{"Makefile"}}
	personal := MountPolicy{AllowWritable: allow(true), ProtectedPaths: []string{"package.json"}}
	for _, got := range []MountPolicy{mergeMountPolicy(org, personal), mergeMountPolicy(personal, org)} {
		if got.WritableAllowed() {
			t.Error("WritableAllowed() = true, want an explicit false to win from either side")
		}
		if strings.Join(got.ProtectedPaths, ",") != "Makefile,package.json" && strings.Join(got.ProtectedPaths, ",") != "package.json,Makefile" {
			t.Errorf("ProtectedPaths = %v, want the union", got.ProtectedPaths)
		}
	}
	if !(MountPolicy{}).WritableAllowed() {
		t.Error("an unset allowWritable must keep writable mounts allowed")
	}
	if got := mergeMountPolicy(org, MountPolicy{}); got.WritableAllowed() {
		t.Error("a zero-valued override layer reset an explicit allowWritable: false")
	}
}

func TestResolveMounts_AllowWritableFalseRefusesWritable(t *testing.T) {
	dir := t.TempDir()
	policy := MountPolicy{AllowWritable: allow(false), AllowedRoots: []string{dir}}
	if _, err := ResolveMounts([]Mount{{HostPath: dir, GuestPath: "/w", Writable: true}}, "demo", policy); err == nil || !strings.Contains(err.Error(), "allowWritable") {
		t.Errorf("ResolveMounts(writable) err = %v, want a refusal naming allowWritable", err)
	}
	if _, err := ResolveMounts([]Mount{{HostPath: dir, GuestPath: "/w"}}, "demo", policy); err != nil {
		t.Errorf("ResolveMounts(read-only) = %v, want it allowed", err)
	}
}
