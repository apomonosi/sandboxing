package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// piInstallScript installs the pi packages given as arguments, for the
// sandbox user, from a login shell (pi's directory is on PATH only from
// ~/.profile). It runs in the home folder with --no-approve, so no
// project's .pi files are trusted for it. pi's own output goes to stderr;
// stdout carries one "agentctl-pi: ..." line per package, or no-pi.
const piInstallScript = `cd "$HOME" || exit 1
if ! command -v pi >/dev/null 2>&1; then echo "agentctl-pi: no-pi"; exit 0; fi
for pkg do
	if pi install "$pkg" --no-approve </dev/null >&2; then
		echo "agentctl-pi: installed $pkg"
	else
		echo "agentctl-pi: failed $pkg"
	fi
done
`

// subagentsConfigPath is pi-subagents' own config file, under the home.
const subagentsConfigPath = ".pi/agent/extensions/subagent/config.json"

// subagentsConfig turns off the pi-subagents features that reach outside
// the sandbox: session sharing uploads a transcript to a GitHub Gist,
// external machines run children on other hosts, panes open host terminal
// panes (Herdr). The network policy should stop all three anyway; this
// keeps the agent from trying.
const subagentsConfig = `{
  "disabledFeatures": ["session-sharing", "external-machines", "panes"]
}
`

// isSubagents reports whether a pi package source is pi-subagents.
func isSubagents(pkg string) bool {
	return pkg == "npm:pi-subagents" || strings.HasPrefix(pkg, "npm:pi-subagents@")
}

// ensurePiPackages installs the profile's pi packages that aren't
// installed yet, once pi is in the sandbox. Before pi-subagents, it writes
// that package's config with the features that reach outside the sandbox
// turned off, unless a config is there already (a profile file's, or the
// user's own). Failures are reported and left for the next start.
func ensurePiPackages(ctx context.Context, w io.Writer, p provider.Provider, name string) {
	rec, err := loadRecord(name)
	if err != nil {
		fmt.Fprintf(w, "agentctl: warning: %v\n", err)
		return
	}
	var pending []string
	for _, pkg := range rec.PiPackages {
		if !slices.Contains(rec.PiPackagesInstalled, pkg) {
			pending = append(pending, pkg)
		}
	}
	if len(pending) == 0 {
		return
	}
	if slices.ContainsFunc(pending, isSubagents) {
		var out, errb bytes.Buffer
		code, err := p.Exec(ctx, name, provider.ExecOptions{
			Command: []string{"sh", "-c", writeFileScript, "agentctl", subagentsConfigPath, "644"},
			Stdin:   strings.NewReader(subagentsConfig),
			Stdout:  &out,
			Stderr:  &errb,
			TTY:     provider.TTYDisable,
		})
		if err == nil && code != 0 {
			err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errb.String()))
		}
		if err != nil {
			fmt.Fprintf(w, "agentctl: warning: writing ~/%s (agentctl tries again at the next start): %v\n", subagentsConfigPath, err)
			return
		}
		if strings.TrimSpace(out.String()) == "written" {
			fmt.Fprintf(w, "agentctl: wrote ~/%s: pi-subagents' session sharing, external machines and panes are off\n", subagentsConfigPath)
		}
	}

	fmt.Fprintf(w, "agentctl: installing pi package(s) %s...\n", strings.Join(pending, " "))
	var out bytes.Buffer
	_, err = p.Exec(ctx, name, provider.ExecOptions{
		Command: append([]string{"sh", "-lc", piInstallScript, "agentctl"}, pending...),
		Stdin:   strings.NewReader(""),
		Stdout:  &out,
		Stderr:  w,
		TTY:     provider.TTYDisable,
	})
	if err != nil {
		fmt.Fprintf(w, "agentctl: warning: installing pi packages (agentctl tries again at the next start): %v\n", err)
		return
	}
	var failed []string
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "agentctl-pi: ")
		if !ok {
			continue // a login shell's chatter
		}
		switch {
		case line == "no-pi":
			fmt.Fprintf(w, "agentctl: pi isn't installed in the sandbox; agentctl installs %s once it is (create with --agent=pi)\n", strings.Join(pending, " "))
			return
		case strings.HasPrefix(line, "installed "):
			pkg := strings.TrimPrefix(line, "installed ")
			if slices.Contains(pending, pkg) && !slices.Contains(rec.PiPackagesInstalled, pkg) {
				rec.PiPackagesInstalled = append(rec.PiPackagesInstalled, pkg)
			}
		case strings.HasPrefix(line, "failed "):
			failed = append(failed, strings.TrimPrefix(line, "failed "))
		}
	}
	if err := saveRecord(name, rec); err != nil {
		fmt.Fprintf(w, "agentctl: warning: %v\n", err)
	}
	if len(failed) > 0 {
		fmt.Fprintf(w, "agentctl: warning: pi couldn't install %s (agentctl tries again at the next start; the network policy must allow registry.npmjs.org, or the git host)\n", strings.Join(failed, " "))
	}
}
