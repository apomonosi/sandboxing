package cli

import (
	"context"
	"fmt"
	"io"
	"path"
	"slices"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/gitcheck"
	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/review"
)

// mountFlags is the shared --mount flag set. Both `create` and `start`
// carry it: mounts are a per-boot property, so rebinding a sandbox to a
// different project is a `start` operation, not a reason to build a new
// instance (see filesystem-access.plan.md).
//
// The four flags mirror Lima's own vocabulary — `limactl` spells them
// --mount / --mount-only / --mount-none / --mount-writable with the same
// meanings — so anyone who knows Lima already knows this surface.
type mountFlags struct {
	mounts   []string
	only     []string
	none     bool
	writable bool
	// review is --mount-review: the git project mounted read-only at
	// review.MountPoint, which puts the sandbox in review mode.
	review string
}

func (f *mountFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&f.mounts, "mount", nil,
		"expose a host directory: \"hostPath[:guestPath][:w|:ro]\", read-only unless :w (repeatable)")
	cmd.Flags().StringArrayVar(&f.only, "mount-only", nil,
		"like --mount, but replaces the profile's mounts instead of adding to them (repeatable)")
	cmd.Flags().BoolVar(&f.none, "mount-none", false, "expose no host directories at all")
	cmd.Flags().BoolVar(&f.writable, "mount-writable", false, "make every mount writable")
	cmd.Flags().StringVar(&f.review, "mount-review", "",
		"review mode: mount this git project read-only; the sandbox works on its own clone, and you bring its commits out with `agentctl changes`")
}

// changed reports whether the user passed any mount flag. `start` uses
// this to decide whether to touch the instance's mount set at all: mounts
// are sticky, so a bare `start` must reuse whatever was last applied
// rather than resetting it.
//
// StringArray flags are checked via Changed rather than by length so that
// an explicitly empty value is still a signal, matching how Cobra reports
// every other flag on these commands.
func (f *mountFlags) changed(cmd *cobra.Command) bool {
	for _, name := range []string{"mount", "mount-only", "mount-none", "mount-writable", "mount-review"} {
		if cmd.Flags().Changed(name) {
			return true
		}
	}
	return false
}

// apply layers the mount flags onto an already-resolved policy.
//
// Precedence follows Lima's: --mount-none wins outright, --mount-only
// replaces the profile's mounts, and a plain --mount accumulates on top of
// them (the same additive rule --allow and --port already use), except
// that it replaces a profile mount at the same guest path: --mount
// ~/project:/workspace means "this at /workspace", not a clash with the
// default profile's workspace directory. Only --mount-writable is applied
// afterwards, to whatever survived.
func (f *mountFlags) apply(policy profile.Policy) (profile.Policy, error) {
	switch {
	case f.none:
		policy.Mounts = nil
	case len(f.only) > 0:
		parsed, err := parseMountFlags(f.only)
		if err != nil {
			return policy, err
		}
		policy.Mounts = parsed
	default:
		parsed, err := parseMountFlags(f.mounts)
		if err != nil {
			return policy, err
		}
		var kept []profile.Mount
		for _, m := range policy.Mounts {
			if !slices.ContainsFunc(parsed, func(p profile.Mount) bool { return path.Clean(p.GuestPath) == path.Clean(m.GuestPath) }) {
				kept = append(kept, m)
			}
		}
		policy.Mounts = append(kept, parsed...)
	}

	if f.writable {
		for i := range policy.Mounts {
			policy.Mounts[i].Writable = true
		}
	}
	// Added after --mount-writable, which must never reach it: the review
	// mount being read-only is the point of review mode. --mount-none
	// doesn't remove it either: it names the other mounts.
	if f.review != "" {
		policy.Mounts = append(policy.Mounts, profile.Mount{HostPath: f.review, GuestPath: review.MountPoint})
	}
	return policy, nil
}

func parseMountFlags(specs []string) ([]profile.Mount, error) {
	var out []profile.Mount
	for _, s := range specs {
		m, err := parseMountFlag(s)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// gateMounts runs the capability gate for a resolved mount set: one check
// for "can this backend mount host directories at all", and a second for
// read-only enforcement specifically, which is only consulted when a
// read-only mount was actually asked for.
func gateMounts(w io.Writer, providerName string, p provider.Provider, mounts []provider.Mount, forcePartial bool) error {
	if len(mounts) == 0 {
		return nil
	}
	if err := gateOrBlock(w, providerName, p.Capabilities().Get(provider.FeatureMount), forcePartial); err != nil {
		return err
	}
	for _, m := range mounts {
		if !m.Writable {
			return gateOrBlock(w, providerName, p.Capabilities().Get(provider.FeatureMountReadOnly), forcePartial)
		}
	}
	return nil
}

// renderMounts prints the host directories a sandbox can see. Mounts are
// sticky across boots, so this is deliberately printed on every start
// rather than only when they change — the failure mode worth designing
// against is a bare `agentctl start` months later silently re-exposing a
// directory the user has forgotten about.
//
// jsonOutput suppresses it entirely rather than reformatting it: this is
// commentary printed alongside a command's real output, and emitting it
// before an --output=json document would leave the caller with something
// that isn't valid JSON. Nothing is lost — provider.Instance carries the
// mount set in its own JSON.
func renderMounts(w io.Writer, mounts []provider.Mount, jsonOutput bool) {
	if jsonOutput {
		return
	}
	if len(mounts) == 0 {
		fmt.Fprintln(w, "agentctl: no host directories are exposed to this sandbox.")
		return
	}
	fmt.Fprintln(w, "agentctl: host directories exposed to this sandbox:")
	for _, m := range mounts {
		access := "read-only"
		if m.Writable {
			access = "writable"
		}
		if m.GuestPath == review.MountPoint {
			access += ", review"
		}
		fmt.Fprintf(w, "  %s -> %s (%s)\n", m.HostPath, m.GuestPath, access)
	}
}

// renderGitWarnings warns about git configuration in a writable mount
// that would make host git run a command (see internal/gitcheck): the
// sandbox can write it, and the host runs it the next time git does,
// often without the user typing anything (editors run `git status` on
// their own). Read-only mounts aren't checked, since the sandbox can't
// have written them.
//
// It's a warning, never a refusal: a repository can legitimately use
// some of these (an fsmonitor daemon, a filter driver), and it's
// reported every time so the user sees a new entry the moment it
// appears. Under --output json it goes to errW, so stdout stays a valid
// JSON document but the warning isn't lost.
func renderGitWarnings(w, errW io.Writer, mounts []provider.Mount, jsonOutput bool) {
	var findings []gitcheck.Finding
	for _, m := range mounts {
		if m.Writable {
			findings = append(findings, gitcheck.Scan(m.HostPath)...)
		}
	}
	if len(findings) == 0 {
		return
	}
	out := w
	if jsonOutput {
		out = errW
	}
	fmt.Fprintln(out, "agentctl: WARNING a writable mount has git configuration that makes host git run commands.")
	fmt.Fprintln(out, "  The sandbox can write these; host git (and editors that run it for you) will run them:")
	for _, f := range findings {
		fmt.Fprintf(out, "  %s\n", f)
	}
	fmt.Fprintln(out, "  Remove any you didn't add yourself. See docs/admin/security-model.md#writable-mounts-and-host-tools.")
}

// renderConfinement prints what the backend's start-time network
// confinement check found, if it ran one. Under --output json it prints
// nothing, like renderMounts: the value is on the instance itself.
func renderConfinement(w io.Writer, confinement string, jsonOutput bool) {
	if jsonOutput {
		return
	}
	switch confinement {
	case provider.ConfinementVerified:
		fmt.Fprintln(w, "agentctl: network confinement verified: the guest could not reach the internet except through its egress proxy.")
	case provider.ConfinementUnverified:
		fmt.Fprintln(w, "agentctl: network confinement not verified: the guest has no curl, no bash with timeout, and no python3 to probe with; the sandbox-exec profile is in place but unproven in this guest.")
	}
}

// renderPreflight prints any host-configuration warnings the active
// provider reports. Backends that don't implement provider.Preflighter
// are skipped entirely, the same way tryPreview handles CommandPreviewer.
//
// Warnings go to the command's own output rather than stderr so they
// appear in the same stream as the rest of create's commentary, and are
// prefixed like every other agentctl diagnostic.
func renderPreflight(w io.Writer, p provider.Provider, ctx context.Context) {
	pf, ok := p.(provider.Preflighter)
	if !ok {
		return
	}
	for _, warning := range pf.Preflight(ctx) {
		fmt.Fprintf(w, "agentctl: WARNING %s\n", warning)
	}
}
