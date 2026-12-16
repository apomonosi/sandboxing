package profile

import "embed"

//go:embed embedded/*.yaml
var embeddedFS embed.FS

// builtinProfiles maps a profile name to its raw embedded YAML. Populated
// once at init from embedded/*.yaml so `agentctl profile list` always has
// a usable set available with no external files.
//
// There are two. default is what a sandbox gets when no profile is chosen
// (see DefaultName); gui differs from it only in what it installs, an X
// stack on top. Nothing here inherits from anything else: each file is a
// complete policy an admin can read top to bottom, which matters more for
// an artifact whose job is to be audited than the duplication costs.
var builtinProfiles = mustLoadBuiltins()

// DefaultName is the profile a sandbox gets when neither --profile, a
// spec nor the defaultProfile setting names one.
const DefaultName = "default"

// builtinAliases are the names of built-ins that were folded into others,
// still accepted so configs and scripts that name them keep working (see
// AliasOf).
var builtinAliases = map[string]struct{ target, note string }{
	"terminal": {"default", `the "terminal" profile is now the default profile; drop --profile=terminal`},
	"strict":   {"default", `the "strict" profile was removed and "default" is used instead: it allows no hosts either, but installs the default tools and doesn't confine --mount to ~/agentctl/workspaces; for that, see the strict example in docs/admin/distributing-profiles.md`},
}

func mustLoadBuiltins() map[string][]byte {
	names := map[string]string{
		"default": "embedded/default.yaml",
		"gui":     "embedded/gui.yaml",
	}
	out := make(map[string][]byte, len(names))
	for name, path := range names {
		data, err := embeddedFS.ReadFile(path)
		if err != nil {
			// Embedded assets are compiled into the binary; a missing file
			// here means the build itself is broken, not a runtime
			// condition callers can recover from.
			panic("profile: missing embedded builtin " + path + ": " + err.Error())
		}
		out[name] = data
	}
	return out
}

// AliasOf reports whether name resolves to a retired built-in's
// replacement, with the note to show the user: when no file-based profile
// of that name exists in profileDir's search paths.
func AliasOf(name, profileDir string) (note string, ok bool) {
	a, ok := builtinAliases[name]
	if !ok {
		return "", false
	}
	if _, found := findProfileFile(name, profileDir); found {
		return "", false
	}
	return a.note, true
}

// BuiltinNames lists the names of embedded built-in profiles, e.g. for
// `agentctl profile list` to show alongside any file-based profiles.
func BuiltinNames() []string {
	names := make([]string, 0, len(builtinProfiles))
	for n := range builtinProfiles {
		names = append(names, n)
	}
	return names
}
