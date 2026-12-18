// Package gitcheck looks for git configuration in a host directory that
// would make host git run a command.
//
// A writable mount is a two-way channel: anything the sandbox writes lands
// on the host. If the mounted directory is a git repository, the sandbox
// can write its .git/config and hooks, and several config keys name a
// command that git runs on the host as a side effect of ordinary use:
// core.fsmonitor on every `git status` (which editors such as VS Code run
// on their own), core.hooksPath and the hooks themselves on commit and
// checkout, filter drivers on checkout, and so on. The agent never has to
// break out of the VM: it only has to wait for the host to run git.
//
// This package reads that configuration and reports what it finds, so
// `agentctl start` and `status` can warn about it. It never runs git or
// anything else, and it is deliberately a heuristic: it catches the
// obvious keys, not every way a writable directory can lead host tools to
// run code (build scripts, editor settings, direnv files and more). See
// docs/admin/security-model.md.
package gitcheck

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Finding is one piece of git configuration that makes host git run
// something.
type Finding struct {
	// Repo is the repository's working directory on the host.
	Repo string `json:"repo"`
	// File is the config file or hook the finding comes from.
	File string `json:"file"`
	// What names the setting ("core.fsmonitor", "hook pre-commit").
	What string `json:"what"`
	// Value is the command it would run, when there is one, shortened.
	Value string `json:"value,omitempty"`
}

func (f Finding) String() string {
	if f.Value == "" {
		return fmt.Sprintf("%s: %s (%s)", f.Repo, f.What, f.File)
	}
	return fmt.Sprintf("%s: %s = %s (%s)", f.Repo, f.What, f.Value, f.File)
}

// maxValue bounds how much of a value is echoed back: the value was
// written by the sandbox, so it is printed shortened and with control
// characters escaped, never as-is.
const maxValue = 80

// Scan checks root, and each directory directly inside it, for a git
// repository, and returns every finding in their configuration and
// hooks. Checking one level down covers the common layout of a
// workspace directory holding several checkouts. Unreadable files are
// skipped silently: this is a warning, and the mount itself is what
// matters for access.
func Scan(root string) []Finding {
	var out []Finding
	out = append(out, scanRepo(root, root)...)
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == ".git" {
			continue
		}
		out = append(out, scanRepo(root, filepath.Join(root, e.Name()))...)
	}
	return out
}

// scanRepo checks one working directory. root bounds where a .git file's
// gitdir pointer may lead: a pointer out of the mounted directory is
// reported rather than followed, since its target isn't something the
// sandbox can write through this mount.
func scanRepo(root, work string) []Finding {
	gitPath := filepath.Join(work, ".git")
	info, err := os.Lstat(gitPath)
	if err != nil {
		return nil
	}
	gitDir := gitPath
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return []Finding{{Repo: work, File: gitPath, What: ".git is a symlink, not checked"}}
	case info.Mode().IsRegular():
		target, ok := readGitFile(gitPath, work)
		if !ok {
			return nil
		}
		if !within(root, target) {
			return []Finding{{Repo: work, File: gitPath, What: ".git points outside the mounted directory, not checked", Value: clean(target)}}
		}
		gitDir = target
	case !info.IsDir():
		return nil
	}

	var out []Finding
	dirs := []string{gitDir}
	// A linked worktree's own gitdir holds config.worktree; the shared
	// config and hooks live in its common directory.
	if common, ok := readCommonDir(gitDir); ok && within(root, common) {
		dirs = append(dirs, common)
	}
	for _, d := range dirs {
		for _, name := range []string{"config", "config.worktree"} {
			out = append(out, scanConfig(work, filepath.Join(d, name))...)
		}
		out = append(out, scanHooks(work, filepath.Join(d, "hooks"))...)
	}
	return out
}

func readGitFile(path, work string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
	target, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", false
	}
	target = strings.TrimSpace(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(work, target)
	}
	return filepath.Clean(target), true
}

func readCommonDir(gitDir string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return "", false
	}
	c := strings.TrimSpace(string(b))
	if c == "" {
		return "", false
	}
	if !filepath.IsAbs(c) {
		c = filepath.Join(gitDir, c)
	}
	return filepath.Clean(c), true
}

// within reports whether path is root or below it, lexically. The paths
// compared are the ones the scan reads, so a symlinked component would
// only make the scan read something the user's own account can read
// anyway; it never widens what the sandbox can reach.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// scanHooks reports every executable file in a hooks directory, except
// git's own *.sample files.
func scanHooks(work, dir string) []Finding {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Finding
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".sample") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Mode()&0o111 == 0 {
			continue
		}
		out = append(out, Finding{Repo: work, File: filepath.Join(dir, e.Name()), What: "hook " + clean(e.Name())})
	}
	return out
}

func scanConfig(work, path string) []Finding {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Finding
	for _, e := range parseConfig(f) {
		if what, ok := risky(e); ok {
			out = append(out, Finding{Repo: work, File: path, What: what, Value: clean(e.value)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].What < out[j].What })
	return out
}

// entry is one key in a git config file. section and key are lowercased,
// as git compares them; subsection keeps its case.
type entry struct {
	section, subsection, key, value string
}

func (e entry) name() string {
	if e.subsection == "" {
		return e.section + "." + e.key
	}
	return e.section + "." + e.subsection + "." + e.key
}

// risky decides whether a config entry names something git would run.
// It returns the name to report.
func risky(e entry) (string, bool) {
	v := strings.TrimSpace(e.value)
	switch e.section {
	case "core":
		switch e.key {
		case "fsmonitor":
			// true/false select git's built-in daemon or nothing; any
			// other value is a command to run.
			if isBool(v) {
				return "", false
			}
			return e.name(), true
		case "hookspath", "sshcommand", "pager", "editor", "askpass", "gitproxy":
			return e.name(), v != ""
		}
	case "sequence":
		return e.name(), e.key == "editor" && v != ""
	case "diff":
		if e.subsection == "" {
			return e.name(), e.key == "external" && v != ""
		}
		return e.name(), (e.key == "textconv" || e.key == "command") && v != ""
	case "merge":
		return e.name(), e.subsection != "" && e.key == "driver" && v != ""
	case "filter":
		return e.name(), e.subsection != "" && (e.key == "clean" || e.key == "smudge" || e.key == "process") && v != ""
	case "alias":
		return e.name(), strings.HasPrefix(v, "!")
	case "credential":
		return e.name(), e.key == "helper" && v != ""
	case "gpg":
		return e.name(), e.key == "program" && v != ""
	case "include", "includeif":
		// An included file can hold any of the above, and isn't
		// followed here.
		return e.name() + " (included file not checked)", e.key == "path" && v != ""
	}
	return "", false
}

func isBool(v string) bool {
	switch strings.ToLower(v) {
	case "", "true", "false", "yes", "no", "on", "off", "1", "0":
		return true
	}
	return false
}

// parseConfig is a tolerant reader for git's config format: enough to
// find section, subsection and key names and a key's value. It doesn't
// need to be exact. A line it can't make sense of is skipped, and git
// itself would refuse a file malformed badly enough to confuse it.
func parseConfig(r io.Reader) []entry {
	var out []entry
	var section, subsection string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var pending string
	for sc.Scan() {
		line := sc.Text()
		// A trailing backslash continues the value on the next line.
		if strings.HasSuffix(line, "\\") && !strings.HasSuffix(line, "\\\\") {
			pending += strings.TrimSuffix(line, "\\")
			continue
		}
		line = strings.TrimSpace(pending + line)
		pending = ""
		for line != "" {
			if line[0] == '#' || line[0] == ';' {
				break
			}
			if line[0] == '[' {
				end := strings.IndexByte(line, ']')
				if end < 0 {
					break
				}
				section, subsection = parseHeader(line[1:end])
				line = strings.TrimSpace(line[end+1:])
				continue
			}
			key, value, _ := strings.Cut(line, "=")
			key = strings.ToLower(strings.TrimSpace(key))
			if key != "" && section != "" {
				out = append(out, entry{section: section, subsection: subsection, key: key, value: unquote(value)})
			}
			break
		}
	}
	return out
}

func parseHeader(h string) (section, subsection string) {
	h = strings.TrimSpace(h)
	if name, rest, ok := strings.Cut(h, " "); ok {
		return strings.ToLower(name), strings.Trim(strings.TrimSpace(rest), `"`)
	}
	// Deprecated [section.subsection] form.
	if name, sub, ok := strings.Cut(h, "."); ok {
		return strings.ToLower(name), strings.ToLower(sub)
	}
	return strings.ToLower(h), ""
}

// unquote strips a trailing comment and surrounding quotes from a value.
// Quoted sections are kept whole, so a '#' inside quotes stays.
func unquote(v string) string {
	var b strings.Builder
	inQuote := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '"':
			inQuote = !inQuote
		case c == '\\' && i+1 < len(v):
			i++
			switch v[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(v[i])
			}
		case (c == '#' || c == ';') && !inQuote:
			return strings.TrimSpace(b.String())
		default:
			b.WriteByte(c)
		}
	}
	return strings.TrimSpace(b.String())
}

// clean makes a sandbox-written string safe to print: control characters
// escaped, and long values shortened.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			fmt.Fprintf(&b, "\\x%02x", r)
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	if len([]rune(out)) > maxValue {
		out = string([]rune(out)[:maxValue]) + "…"
	}
	return out
}
