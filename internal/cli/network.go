package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
)

// networkDoc is `agentctl network show|allow|revoke --output json`: a
// sandbox's egress policy as it is now, and for allow/revoke what the
// command changed.
type networkDoc struct {
	SchemaVersion int               `json:"schemaVersion"`
	Name          string            `json:"name"`
	DenyLAN       bool              `json:"denyLAN"`
	Allow         []networkRule     `json:"allow"`
	Ports         []planPortPublish `json:"ports"`
	// LANNames are allowed names deny-LAN refuses: they resolve only into
	// the LAN, and their rule isn't marked to reach it.
	LANNames []lanName     `json:"lanNames,omitempty"`
	Added    []networkRule `json:"added,omitempty"`
	Removed  []networkRule `json:"removed,omitempty"`
	// Applied is false under --preview: the policy shown is what would be
	// applied.
	Applied bool `json:"applied"`
}

type networkRule struct {
	Domain string `json:"domain"`
	Ports  []int  `json:"ports,omitempty"`
	// LAN: this name may reach the LAN address it resolves to, on Ports.
	LAN bool `json:"lan,omitempty"`
}

func toNetworkRules(rules []provider.AllowRule) []networkRule {
	out := make([]networkRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, networkRule{Domain: r.Domain, Ports: r.Ports, LAN: r.OpensLAN()})
	}
	return out
}

func newNetworkDoc(name string, pol provider.NetworkPolicy, applied bool) networkDoc {
	d := networkDoc{SchemaVersion: JSONSchemaVersion, Name: name, DenyLAN: pol.DenyLAN, Allow: toNetworkRules(pol.Allow), Ports: []planPortPublish{}, Applied: applied}
	for _, p := range pol.Ports {
		proto := p.Protocol
		if proto == "" {
			proto = "tcp"
		}
		d.Ports = append(d.Ports, planPortPublish{Host: p.HostPort, Guest: p.GuestPort, Protocol: proto})
	}
	return d
}

func ruleString(r networkRule) string {
	if len(r.Ports) == 0 {
		return r.Domain
	}
	ps := make([]string, len(r.Ports))
	for i, p := range r.Ports {
		ps[i] = fmt.Sprint(p)
	}
	s := r.Domain + ":" + strings.Join(ps, ",")
	if r.LAN {
		s += " (may reach the LAN)"
	}
	return s
}

func renderNetworkDoc(w io.Writer, d networkDoc, json bool) error {
	if json {
		return writeJSON(w, d)
	}
	for _, r := range d.Added {
		fmt.Fprintf(w, "agentctl: allowed %s\n", ruleString(r))
	}
	for _, r := range d.Removed {
		fmt.Fprintf(w, "agentctl: revoked %s\n", ruleString(r))
	}
	if len(d.Allow) == 0 {
		fmt.Fprintf(w, "%s: no egress allowed\n", d.Name)
	} else {
		fmt.Fprintf(w, "%s: egress allowed only to\n", d.Name)
		for _, r := range d.Allow {
			fmt.Fprintf(w, "  %s\n", ruleString(r))
		}
	}
	warnLANNames(w, d.LANNames, "run agentctl network allow "+d.Name)
	if d.DenyLAN {
		fmt.Fprintln(w, "LAN: blocked")
	} else {
		fmt.Fprintln(w, "LAN: REACHABLE (every private address, every port)")
	}
	for _, p := range d.Ports {
		fmt.Fprintf(w, "Published port: host %d -> guest %d/%s\n", p.Host, p.Guest, p.Protocol)
	}
	if !d.Applied {
		fmt.Fprintln(w, "agentctl: --preview: nothing was changed")
	}
	return nil
}

// networkTarget resolves a sandbox whose network policy agentctl can read
// and change: the provider records what it applied, and this sandbox has
// a recorded policy.
func networkTarget(cmd *cobra.Command, name string) (provider.Provider, provider.NetworkPolicyRecorder, provider.NetworkPolicy, error) {
	p, providerName, err := resolveProvider(cmd)
	if err != nil {
		return nil, nil, provider.NetworkPolicy{}, err
	}
	if err := gateOrBlock(cmd.OutOrStdout(), providerName, p.Capabilities().Get(provider.FeatureNetworkACL), forcePartial(cmd)); err != nil {
		return nil, nil, provider.NetworkPolicy{}, err
	}
	rec, ok := p.(provider.NetworkPolicyRecorder)
	if !ok {
		return nil, nil, provider.NetworkPolicy{}, fmt.Errorf("provider %s can't change a sandbox's network policy", providerName)
	}
	if _, err := p.Status(cmd.Context(), name); err != nil {
		return nil, nil, provider.NetworkPolicy{}, err
	}
	pol, ok, err := rec.AppliedNetworkPolicy(cmd.Context(), name)
	if err != nil {
		return nil, nil, provider.NetworkPolicy{}, err
	}
	if !ok {
		return nil, nil, provider.NetworkPolicy{}, fmt.Errorf("%s has no recorded network policy to change: it was created with --no-network-policy, or by an agentctl that didn't record policies; recreate it with the allowlist you need", name)
	}
	return p, rec, pol, nil
}

func sameRule(a, b provider.AllowRule) bool {
	return strings.EqualFold(a.Domain, b.Domain) && slices.Equal(a.Ports, b.Ports) && a.LAN == b.LAN
}

// changeRules reads entries, --allow-file and --allow-preset into allow
// rules, as create does.
func changeRules(cmd *cobra.Command, entries []string, denied []string) ([]provider.AllowRule, error) {
	files, _ := cmd.Flags().GetStringArray("allow-file")
	presets, _ := cmd.Flags().GetStringSlice("allow-preset")
	rules, presets, err := allowFlagRules(entries, files, presets)
	if err != nil {
		return nil, err
	}
	lanEntries, _ := cmd.Flags().GetStringArray("allow-lan-host")
	lanHosts, err := lanHostRules(lanEntries)
	if err != nil {
		return nil, err
	}
	rules = append(rules, lanHosts...)
	np := profile.NetworkPolicy{Allow: rules, AllowPresets: presets, Deny: denied}
	// An entry you typed that the sandbox's profiles deny is refused; a
	// preset's denied hosts are left out, and said so.
	for _, r := range rules {
		if by, ok := profile.DeniedBy(r.Domain, denied); ok {
			return nil, fmt.Errorf("%s: the sandbox's profiles deny %s (network.deny / denyPresets), so it can't be allowed", r.Domain, by)
		}
	}
	for _, name := range presets {
		if pr, ok := profile.LookupPreset(name); ok {
			if _, dropped := profile.SplitDenied(pr.Allow, denied); len(dropped) > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "agentctl: preset %s: left out %s, denied by the sandbox's profiles\n", name, ruleDomains(dropped))
			}
		}
	}
	var out []provider.AllowRule
	for _, r := range np.AllowRules() {
		out = append(out, provider.AllowRule{Domain: r.Domain, Ports: append([]int(nil), r.Ports...), LAN: r.LAN})
	}
	return out, nil
}

func applyNetworkChange(cmd *cobra.Command, name string, rec provider.Provider, before, after provider.NetworkPolicy, added, removed []provider.AllowRule) error {
	w := cmd.OutOrStdout()
	preview := previewRequested(cmd)
	changed := len(added) > 0 || len(removed) > 0 || before.DenyLAN != after.DenyLAN
	if changed && !preview {
		if err := rec.ApplyNetworkPolicy(cmd.Context(), name, after); err != nil {
			return fmt.Errorf("applying the new network policy: %w", err)
		}
	}
	if !changed && !jsonOutput(cmd) {
		fmt.Fprintln(w, "agentctl: no change")
	}
	if before.DenyLAN && !after.DenyLAN && !jsonOutput(cmd) {
		fmt.Fprintln(w, "agentctl: WARNING --lan: the sandbox can now reach every address on your local network, on every port.")
	}
	d := newNetworkDoc(name, after, !preview)
	d.LANNames = findLANNames(cmd.Context(), after.Allow, after.DenyLAN)
	d.Added, d.Removed = toNetworkRules(added), toNetworkRules(removed)
	return renderNetworkDoc(w, d, jsonOutput(cmd))
}

func newNetworkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "network",
		Short: "See and change a sandbox's egress allowlist",
		Long: `See and change which hosts a sandbox may reach, after it was created.

allow takes the same entries as create --allow (host, host:443, an IP
address with ports, an http(s) URL), --allow-file and --allow-preset. A
machine on your local network is allowed by IP address with its ports,
or by name with --allow-lan-host host:port when it must be called by name
(a TLS server whose certificate names it): that one host gets through
deny-LAN on those ports, and the rest of the LAN stays blocked. --lan
opens the whole local network.

Changes apply to a running sandbox from its next connection; nothing is
restarted. Only the allowlist and LAN access change: published ports and
DNS stay as they were created.`,
	}

	show := &cobra.Command{
		Use:   "show <name>",
		Short: "Print a sandbox's egress allowlist",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _, pol, err := networkTarget(cmd, args[0])
			if err != nil {
				return err
			}
			d := newNetworkDoc(args[0], pol, true)
			d.LANNames = findLANNames(cmd.Context(), pol.Allow, pol.DenyLAN)
			return renderNetworkDoc(cmd.OutOrStdout(), d, jsonOutput(cmd))
		},
	}

	allow := &cobra.Command{
		Use:   "allow <name> [<entry>...]",
		Short: "Let a sandbox reach more hosts",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			p, _, before, err := networkTarget(cmd, name)
			if err != nil {
				return err
			}
			rec, err := loadRecord(name)
			if err != nil {
				return err
			}
			rules, err := changeRules(cmd, args[1:], rec.Deny)
			if err != nil {
				return err
			}
			lan, _ := cmd.Flags().GetBool("lan")
			if len(rules) == 0 && !lan {
				return fmt.Errorf("nothing to allow: give entries, --allow-file, --allow-preset, --allow-lan-host or --lan")
			}
			after := before
			after.Allow = append([]provider.AllowRule(nil), before.Allow...)
			if lan {
				after.DenyLAN = false
			}
			var added []provider.AllowRule
			for _, r := range rules {
				if slices.ContainsFunc(after.Allow, func(e provider.AllowRule) bool { return sameRule(e, r) }) {
					continue
				}
				after.Allow = append(after.Allow, r)
				added = append(added, r)
			}
			var check []profile.AllowRule
			for _, r := range added {
				check = append(check, profile.AllowRule{Domain: r.Domain, Ports: r.Ports, LAN: r.LAN})
			}
			if _, err := profile.CheckLANLiterals(check, after.DenyLAN); err != nil {
				return err
			}
			return applyNetworkChange(cmd, name, p, before, after, added, nil)
		},
	}
	allow.Flags().StringArray("allow-file", nil, "allow the entries of an allow file, one per line (repeatable)")
	allow.Flags().StringSlice("allow-preset", nil, "allow a built-in group of hosts, e.g. apt, pypi (repeatable)")
	allow.Flags().StringArray("allow-lan-host", nil, "let a server on your local network be reached by name, host:port (repeatable): the address it resolves to is reachable on those ports while the rest of the LAN stays blocked")
	allow.Flags().Bool("lan", false, "allow the whole local network, every address and port")

	revoke := &cobra.Command{
		Use:   "revoke <name> [<entry>...]",
		Short: "Stop a sandbox reaching hosts it was allowed",
		Long: `Remove allowlist entries. An entry with ports removes exactly that rule;
an entry without removes every rule for that host. --allow-preset removes
a preset's rules, and --lan blocks the local network again.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			p, _, before, err := networkTarget(cmd, name)
			if err != nil {
				return err
			}
			rules, err := changeRules(cmd, args[1:], nil)
			if err != nil {
				return err
			}
			lan, _ := cmd.Flags().GetBool("lan")
			if len(rules) == 0 && !lan {
				return fmt.Errorf("nothing to revoke: give entries, --allow-preset, --allow-lan-host or --lan")
			}
			after := before
			after.Allow = nil
			if lan {
				after.DenyLAN = true
			}
			var removed []provider.AllowRule
			for _, e := range before.Allow {
				match := slices.ContainsFunc(rules, func(r provider.AllowRule) bool {
					if len(r.Ports) == 0 {
						return strings.EqualFold(r.Domain, e.Domain)
					}
					// LAN-marked or not: revoking host:443 removes
					// host:443 either way.
					return strings.EqualFold(r.Domain, e.Domain) && slices.Equal(r.Ports, e.Ports)
				})
				if match {
					removed = append(removed, e)
				} else {
					after.Allow = append(after.Allow, e)
				}
			}
			if len(removed) == 0 && !lan {
				return fmt.Errorf("none of those entries is in %s's allowlist (see agentctl network show %s)", name, name)
			}
			return applyNetworkChange(cmd, name, p, before, after, nil, removed)
		},
	}
	revoke.Flags().StringArray("allow-file", nil, "revoke the entries of an allow file")
	revoke.Flags().StringSlice("allow-preset", nil, "revoke a built-in preset's hosts")
	revoke.Flags().StringArray("allow-lan-host", nil, "revoke a LAN host entry, host:port")
	revoke.Flags().Bool("lan", false, "block the local network again")

	cmd.AddCommand(show, allow, revoke)
	return cmd
}

func ruleDomains(rules []profile.AllowRule) string {
	var ds []string
	for _, r := range rules {
		if !slices.Contains(ds, r.Domain) {
			ds = append(ds, r.Domain)
		}
	}
	return strings.Join(ds, ", ")
}
