package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/profile"
)

// parsePortFlag parses a Docker-style "--port host:guest[/proto]" value.
func parsePortFlag(s string) (profile.PortPublish, error) {
	proto := "tcp"
	spec := s
	if i := strings.LastIndex(s, "/"); i != -1 {
		proto = s[i+1:]
		spec = s[:i]
	}
	parts := strings.SplitN(spec, ":", 2)
	if len(parts) != 2 {
		return profile.PortPublish{}, fmt.Errorf("invalid --port %q: want host:guest[/proto]", s)
	}
	host, err := strconv.Atoi(parts[0])
	if err != nil {
		return profile.PortPublish{}, fmt.Errorf("invalid --port %q: host port %q is not a number", s, parts[0])
	}
	guest, err := strconv.Atoi(parts[1])
	if err != nil {
		return profile.PortPublish{}, fmt.Errorf("invalid --port %q: guest port %q is not a number", s, parts[1])
	}
	return profile.PortPublish{Host: host, Guest: guest, Protocol: proto}, nil
}

// parseMountFlag parses a "--mount hostPath[:guestPath][:w|:ro]" value.
//
// Parsed right to left, because a Windows host path carries its own colon
// ("C:\Users\me\src") and splitting left to right would mistake the drive
// letter for a path component. Two markers make that unambiguous:
//
//   - the writability suffix is only ever the literal "w" or "ro", so any
//     other trailing token is part of a path;
//   - a guest path is always an absolute *Linux* path — agentctl guests
//     are Linux on every backend — so it always starts with "/", which a
//     Windows drive letter never does.
//
// Omitting the guest path leaves it empty here; ResolveMounts defaults it
// to the host path, matching Lima's "mountPoint builtin default: value of
// location". Omitting the suffix means read-only, matching Lima's
// writable default of false.
func parseMountFlag(s string) (profile.Mount, error) {
	spec := strings.TrimSpace(s)
	if spec == "" {
		return profile.Mount{}, fmt.Errorf("invalid --mount %q: host path must not be empty", s)
	}

	var writable bool
	if i := strings.LastIndex(spec, ":"); i != -1 {
		switch spec[i+1:] {
		case "w":
			writable, spec = true, spec[:i]
		case "ro":
			writable, spec = false, spec[:i]
		}
	}

	var guestPath string
	if i := strings.LastIndex(spec, ":"); i != -1 && strings.HasPrefix(spec[i+1:], "/") {
		guestPath, spec = spec[i+1:], spec[:i]
	}

	if spec == "" {
		return profile.Mount{}, fmt.Errorf("invalid --mount %q: host path must not be empty", s)
	}
	return profile.Mount{HostPath: spec, GuestPath: guestPath, Writable: writable}, nil
}

// allowFlagRules turns create's egress flags into allow rules and preset
// names: each --allow entry (see profile.ParseAllowEntry) and the entries
// of each --allow-file, in that order, plus the --allow-preset names,
// checked against the built-in presets. Everything is checked before
// create does anything, so a typo can't leave a half-made instance.
func allowFlagRules(allow, allowFiles, presets []string) ([]profile.AllowRule, []string, error) {
	var rules []profile.AllowRule
	for _, a := range allow {
		rule, err := profile.ParseAllowEntry(a)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid --allow %q: %w", a, err)
		}
		rules = append(rules, rule)
	}
	for _, f := range allowFiles {
		path, err := profile.ResolvePath(f, "")
		if err != nil {
			return nil, nil, fmt.Errorf("--allow-file: %w", err)
		}
		fileRules, err := profile.ReadAllowFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("--allow-file: %w", err)
		}
		rules = append(rules, fileRules...)
	}
	for _, name := range presets {
		if _, ok := profile.LookupPreset(name); !ok {
			return nil, nil, fmt.Errorf("unknown --allow-preset %q (valid: %s; see `agentctl profile presets`)", name, strings.Join(profile.PresetNames(), ", "))
		}
	}
	return rules, presets, nil
}

// lanHostRules reads --allow-lan-host values: allow entries marked LAN
// (see profile.AllowRule.LAN). profile.CheckLANLiterals refuses one
// without ports or with a wildcard.
func lanHostRules(entries []string) ([]profile.AllowRule, error) {
	var rules []profile.AllowRule
	for _, e := range entries {
		rule, err := profile.ParseAllowEntry(e)
		if err != nil {
			return nil, fmt.Errorf("invalid --allow-lan-host %q: %w", e, err)
		}
		if len(rule.Ports) == 0 {
			return nil, fmt.Errorf("--allow-lan-host %q has no port: give host:port (e.g. %s:443); a LAN host is reachable only on listed ports", e, e)
		}
		rule.LAN = true
		rules = append(rules, rule)
	}
	return rules, nil
}

// profilesOrDefault returns names, or when it is empty the configured
// defaultProfile, or else the built-in default: every sandbox gets a
// profile, so the tools review mode and agents need are there without
// anyone choosing one.
func profilesOrDefault(cmd *cobra.Command, names []string) []string {
	if len(names) > 0 {
		return names
	}
	if def := configFromContext(cmd.Context()).DefaultProfile; def != "" {
		return []string{def}
	}
	return []string{profile.DefaultName}
}

// noteProfileAliases says, on stderr, when a name given is a retired
// built-in now resolved to its replacement.
func noteProfileAliases(cmd *cobra.Command, names []string) {
	for _, n := range names {
		if note, ok := profile.AliasOf(n, profileDirFlag(cmd)); ok {
			fmt.Fprintf(cmd.ErrOrStderr(), "agentctl: %s\n", note)
		}
	}
}
