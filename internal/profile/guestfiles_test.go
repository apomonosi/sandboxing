package profile

import (
	"strings"
	"testing"
)

func TestCleanGuestPath(t *testing.T) {
	for in, want := range map[string]string{
		".pi/agent/models.json":  ".pi/agent/models.json",
		"./.config//tool/x.toml": ".config/tool/x.toml",
		"bin/helper":             "bin/helper",
		".agentctlish/config":    ".agentctlish/config",
	} {
		if got, err := CleanGuestPath(in); err != nil || got != want {
			t.Errorf("CleanGuestPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "/etc/passwd", "~/.bashrc", "../x", "a/../../x", "a/..", `a\b`, ".", "./", "a\nb",
		".agentctl", ".agentctl/secrets/KEY", "./.agentctl/x"} {
		if _, err := CleanGuestPath(bad); err == nil {
			t.Errorf("CleanGuestPath(%q) accepted", bad)
		}
	}
}

func TestGuestFileMode(t *testing.T) {
	for in, want := range map[string]uint32{"": 0o644, "0600": 0o600, "755": 0o755} {
		if got, err := (GuestFile{Mode: in}).FileMode(); err != nil || got != want {
			t.Errorf("mode %q = %o, %v", in, got, err)
		}
	}
	for _, bad := range []string{"4755", "rw", "0999"} {
		if _, err := (GuestFile{Mode: bad}).FileMode(); err == nil {
			t.Errorf("mode %q accepted", bad)
		}
	}
}

func TestValidate_FilesAndSecrets(t *testing.T) {
	ok := Policy{
		Files:   []GuestFile{{Path: ".pi/agent/models.json", Content: "{}"}},
		Secrets: []Secret{{Name: "LITELLM_API_KEY"}},
	}
	if errs := append(validateGuestFiles(ok.Files), validateSecrets(ok.Secrets)...); len(errs) > 0 {
		t.Fatalf("valid policy: %v", errs)
	}
	errs := append(validateGuestFiles([]GuestFile{
		{Path: "a"}, {Path: "./a"}, {Path: "big", Content: strings.Repeat("x", maxGuestFileSize+1)}, {Path: "m", Mode: "7777"},
	}), validateSecrets([]Secret{{Name: "lower"}, {Name: "K"}, {Name: "K"}, {Name: "A/B"}})...)
	if len(errs) != 6 {
		t.Errorf("got %d errors, want 6: %v", len(errs), errs)
	}
	var many []GuestFile
	for i := 0; i <= maxGuestFiles; i++ {
		many = append(many, GuestFile{Path: "f" + strings.Repeat("x", i)})
	}
	if len(validateGuestFiles(many)) == 0 {
		t.Error("too many files accepted")
	}
}

func TestMerge_FilesAndSecrets(t *testing.T) {
	files := mergeFiles(
		[]GuestFile{{Path: ".pi/agent/models.json", Content: "org"}, {Path: "a", Content: "a"}},
		[]GuestFile{{Path: "./.pi/agent/models.json", Content: "team"}, {Path: "b", Content: "b"}},
	)
	if len(files) != 3 || files[0].Content != "team" || files[2].Path != "b" {
		t.Errorf("files = %+v", files)
	}
	secrets := mergeSecrets(
		[]Secret{{Name: "K", Description: "old"}, {Name: "L", Description: "l"}},
		[]Secret{{Name: "K", Description: "new"}, {Name: "L"}, {Name: "M"}},
	)
	if len(secrets) != 3 || secrets[0].Description != "new" || secrets[1].Description != "l" || secrets[2].Name != "M" {
		t.Errorf("secrets = %+v", secrets)
	}
}
