package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

// A profile with a LAN address and no ports: the error must name the
// profile and its file, since no --allow can fix it.
func TestCreate_LANEntryFromProfileIsNamed(t *testing.T) {
	dir := t.TempDir()
	prof := `apiVersion: agentctl.dev/v1
kind: Profile
metadata:
  name: corp
spec:
  network:
    denyLAN: true
    allow:
      - domain: 10.20.30.40
`
	path := filepath.Join(dir, "corp.yaml")
	if err := os.WriteFile(path, []byte(prof), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := execute(t, fake.New(), "--profile-dir", dir, "create", "demo", "--image=ubuntu", "--mount-none", "--plan",
		"--profile=corp", "--allow=10.20.30.40:443")
	if err == nil {
		t.Fatal("want the profile's port-less LAN entry refused")
	}
	for _, want := range []string{`comes from profile "corp"`, path, "is a LAN address"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't name %s", err, want)
		}
	}
}
