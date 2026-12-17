package profile

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// GuestFile is a file a profile puts into the sandbox: configuration an
// agent reads, such as pi's ~/.pi/agent/models.json. It is written into
// the sandbox user's home at the sandbox's first start, and only if it
// isn't there already, so later edits made in the sandbox are kept.
//
// A file only ever lands in the guest, never on the host, so it can't
// widen what the sandbox reaches. It can change what the agent does
// (which model it calls, which commands its configuration runs), which
// is why the plan lists every one before anything is created.
type GuestFile struct {
	// Path is relative to the sandbox user's home, e.g.
	// ".pi/agent/models.json". No "..", no absolute path.
	Path string `yaml:"path" json:"path"`
	// Content is written as is.
	Content string `yaml:"content" json:"-"`
	// Mode is the file's permissions in octal, e.g. "0600". Default 0644.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
}

// Secret is a value the sandbox needs that the profile must not carry: an
// API key or access token. The profile names it and says what it is; the
// user gives the value with `agentctl secret set`, which writes it into
// the guest as ~/.agentctl/secrets/<NAME> (mode 0600). Configuration
// reads it from there, e.g. pi's "apiKey": "!cat ~/.agentctl/secrets/NAME".
type Secret struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// SecretsDir is where secrets live in the guest, relative to the sandbox
// user's home.
const SecretsDir = ".agentctl/secrets"

const (
	maxGuestFiles    = 64
	maxGuestFileSize = 256 << 10
)

var secretNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// ValidSecretName reports whether name can name a secret: upper-case
// letters, digits and "_", starting with a letter, like an environment
// variable (and safe as a file name).
func ValidSecretName(name string) bool {
	return secretNameRE.MatchString(name)
}

// FileMode returns f's permissions, 0644 by default.
func (f GuestFile) FileMode() (uint32, error) {
	if f.Mode == "" {
		return 0o644, nil
	}
	m, err := strconv.ParseUint(f.Mode, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("mode %q isn't an octal permission such as \"0600\"", f.Mode)
	}
	if m > 0o777 {
		return 0, fmt.Errorf("mode %q: only permission bits (at most 0777), no setuid, setgid or sticky bit", f.Mode)
	}
	return uint32(m), nil
}

// CleanGuestPath checks a guest file path and returns it cleaned.
func CleanGuestPath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.Contains(p, `\`) {
		return "", fmt.Errorf("path %q must be relative to the sandbox user's home (e.g. .pi/agent/models.json), without / or ~ in front", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("path %q must not contain \"..\"", p)
		}
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("path %q contains a control character", p)
		}
	}
	c := path.Clean(p)
	if c == "." {
		return "", fmt.Errorf("path %q names the home directory itself", p)
	}
	if c == ".agentctl" || strings.HasPrefix(c, ".agentctl/") {
		return "", fmt.Errorf("path %q is under ~/.agentctl, which agentctl keeps for itself (secrets go there with `agentctl secret set`)", p)
	}
	return c, nil
}

func validateGuestFiles(files []GuestFile) []error {
	var errs []error
	if len(files) > maxGuestFiles {
		errs = append(errs, fmt.Errorf("files: %d files; at most %d", len(files), maxGuestFiles))
	}
	seen := map[string]bool{}
	for i, f := range files {
		if c, err := CleanGuestPath(f.Path); err != nil {
			errs = append(errs, fmt.Errorf("files[%d]: %w", i, err))
		} else if seen[c] {
			errs = append(errs, fmt.Errorf("files[%d]: %s is listed twice", i, c))
		} else {
			seen[c] = true
		}
		if len(f.Content) > maxGuestFileSize {
			errs = append(errs, fmt.Errorf("files[%d] (%s): %d bytes; at most %d", i, f.Path, len(f.Content), maxGuestFileSize))
		}
		if _, err := f.FileMode(); err != nil {
			errs = append(errs, fmt.Errorf("files[%d] (%s): %w", i, f.Path, err))
		}
	}
	return errs
}

func validateSecrets(secrets []Secret) []error {
	var errs []error
	seen := map[string]bool{}
	for i, s := range secrets {
		if !ValidSecretName(s.Name) {
			errs = append(errs, fmt.Errorf("secrets[%d]: name %q must be upper-case letters, digits and _, starting with a letter (like LITELLM_API_KEY)", i, s.Name))
		} else if seen[s.Name] {
			errs = append(errs, fmt.Errorf("secrets[%d]: %s is listed twice", i, s.Name))
		}
		seen[s.Name] = true
	}
	return errs
}

// mergeFiles layers files by path: a later layer's file replaces an
// earlier one at the same path.
func mergeFiles(base, override []GuestFile) []GuestFile {
	out := append([]GuestFile(nil), base...)
	for _, f := range override {
		replaced := false
		for i := range out {
			if path.Clean(out[i].Path) == path.Clean(f.Path) {
				out[i], replaced = f, true
			}
		}
		if !replaced {
			out = append(out, f)
		}
	}
	return out
}

// mergeSecrets is the union by name; a later description wins.
func mergeSecrets(base, override []Secret) []Secret {
	out := append([]Secret(nil), base...)
	for _, s := range override {
		replaced := false
		for i := range out {
			if out[i].Name == s.Name {
				if s.Description != "" {
					out[i].Description = s.Description
				}
				replaced = true
			}
		}
		if !replaced {
			out = append(out, s)
		}
	}
	return out
}
