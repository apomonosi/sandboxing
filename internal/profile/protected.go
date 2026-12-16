package profile

import (
	"fmt"
	"path"
	"strings"
)

// DefaultProtectedPaths are project paths that host tools act on without
// being asked to: an editor reads its settings and runs tasks on opening a
// folder, git reads its attributes and modules on checkout, direnv loads
// .envrc on cd, CI runs workflows on push. A change to one of these, coming
// out of a review sandbox, is never applied in bulk. It's flagged, and
// needs its own confirmation.
//
// Deliberately not on the list: build files people run on purpose
// (Makefile, package.json). Flagging every dependency bump would teach
// users to click through the warning; a profile can add them with
// mountPolicy.protectedPaths.
var DefaultProtectedPaths = []string{
	".git/",
	".gitattributes",
	".gitmodules",
	".githooks/",
	".husky/",
	".pre-commit-config.yaml",
	".github/",
	".gitlab-ci.yml",
	".vscode/",
	".devcontainer/",
	".idea/",
	"*.code-workspace",
	".envrc",
}

// ProtectedPathPatterns returns the built-in patterns followed by the
// policy's own.
func ProtectedPathPatterns(p MountPolicy) []string {
	return dedupe(append(append([]string(nil), DefaultProtectedPaths...), p.ProtectedPaths...))
}

// MatchProtected reports the first pattern that file (a slash-separated
// path relative to the project root) matches, or "" if none does.
//
// The syntax is a small subset of gitignore's:
//
//   - a pattern without a slash ("*.code-workspace", ".envrc") matches
//     a file or directory of that name at any depth;
//   - a trailing slash (".vscode/") matches a directory of that name at
//     any depth, and everything under it;
//   - a slash elsewhere ("config/secrets.yaml", "ci/*.sh") anchors the
//     pattern at the project root.
//
// Each segment is a path.Match glob. Matching is case-insensitive, since
// macOS and Windows hosts usually have case-insensitive filesystems where
// ".VSCode/settings.json" is the same file.
func MatchProtected(file string, patterns []string) string {
	file = strings.ToLower(strings.TrimPrefix(path.Clean("/"+file), "/"))
	parts := strings.Split(file, "/")
	for _, pat := range patterns {
		if matchOne(parts, strings.ToLower(pat)) {
			return pat
		}
	}
	return ""
}

func matchOne(parts []string, pat string) bool {
	dirOnly := strings.HasSuffix(pat, "/")
	pat = strings.TrimSuffix(pat, "/")
	if strings.Contains(pat, "/") {
		segs := strings.Split(pat, "/")
		if len(segs) > len(parts) || (dirOnly && len(segs) == len(parts)) {
			return false
		}
		for i, seg := range segs {
			if ok, _ := path.Match(seg, parts[i]); !ok {
				return false
			}
		}
		return true
	}
	// Unanchored: any component. A directory pattern can't match the
	// last component, which is the file itself.
	last := len(parts)
	if dirOnly {
		last--
	}
	for _, part := range parts[:last] {
		if ok, _ := path.Match(pat, part); ok {
			return true
		}
	}
	return false
}

// validateProtectedPattern rejects patterns that couldn't match anything
// in a project, so a typo in an org profile fails loudly instead of
// protecting nothing.
func validateProtectedPattern(pat string) error {
	p := strings.TrimSuffix(pat, "/")
	switch {
	case strings.TrimSpace(p) == "":
		return fmt.Errorf("must not be empty")
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("%q must be relative to the project root, without a leading /", pat)
	case strings.Contains(p, "\\"):
		return fmt.Errorf("%q must use / as the separator", pat)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%q has an empty, . or .. segment", pat)
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("%q: %w", pat, err)
		}
	}
	return nil
}
