package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/apomonosi/sandboxing/internal/profile"
)

// lanEntryOrigin adds to a refused LAN entry where it came from, when
// that was one of the profiles: then no --allow on the command line can
// fix it, and the message has to say which file to edit.
func lanEntryOrigin(err error, profiles []string, profileDir string) error {
	for _, name := range profiles {
		p, loadErr := profile.LoadNamed(name, profileDir)
		if loadErr != nil {
			continue
		}
		if _, e := profile.CheckLANLiterals(p.Spec.Network.AllowRules(), true); e != nil {
			return fmt.Errorf("%w\n(this entry comes from profile %q, %s: fix it there, or create without that profile)", err, name, profileLocation(name, profileDir))
		}
	}
	return err
}

// profileLocation is where LoadNamed found a profile: its file, or
// "built in".
func profileLocation(name, profileDir string) string {
	for _, dir := range profile.SearchPaths(profileDir) {
		candidate := filepath.Join(dir, name+".yaml")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "built in"
}
