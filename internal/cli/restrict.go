package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/apomonosi/sandboxing/internal/agent"
	"github.com/apomonosi/sandboxing/internal/profile"
)

// droppedRule is an allow rule an agent or a preset would have added
// that the profiles deny.
type droppedRule struct {
	Domain   string `json:"domain"`
	Source   string `json:"source"`
	DeniedBy string `json:"deniedBy"`
}

// enforceRestrictions applies the profiles' agents.allowed and
// network.deny/denyPresets to a create: an agent they don't allow, or an
// entry you gave that they deny, is an error; an agent's or a preset's
// denied hosts are dropped from the policy and returned, to be shown.
func enforceRestrictions(policy *profile.Policy, agentName string, agentSpec agent.Spec, unrestricted bool) ([]droppedRule, error) {
	if policy.Agents.Restricted() {
		for _, a := range policy.Agents.Allowed {
			if _, ok := agent.Lookup(a); !ok {
				return nil, fmt.Errorf("agents.allowed: unknown agent %q (valid: %s)", a, strings.Join(agent.Names(), ", "))
			}
		}
		if agentName != "" && !policy.Agents.Permits(agentName) {
			if len(policy.Agents.Allowed) == 0 {
				return nil, fmt.Errorf("--agent=%s: the chosen profiles allow no agent to be installed (agents.allowed)", agentName)
			}
			return nil, fmt.Errorf("--agent=%s: the chosen profiles allow only %s (agents.allowed); use one of those, or another profile",
				agentName, strings.Join(policy.Agents.Allowed, ", "))
		}
	}
	denied := policy.Network.DeniedHosts()
	if len(denied) == 0 {
		return nil, nil
	}
	if unrestricted {
		return nil, fmt.Errorf("--no-network-policy: the chosen profiles deny hosts (network.deny / denyPresets), which an unrestricted sandbox couldn't enforce")
	}
	var dropped []droppedRule
	var keep []profile.AllowRule
	for _, r := range policy.Network.Allow {
		by, isDenied := profile.DeniedBy(r.Domain, denied)
		switch {
		case !isDenied:
			keep = append(keep, r)
		case slices.ContainsFunc(agentSpec.AllowDomains, func(a profile.AllowRule) bool { return strings.EqualFold(a.Domain, r.Domain) }):
			dropped = append(dropped, droppedRule{Domain: r.Domain, Source: "agent:" + agentSpec.Name, DeniedBy: by})
		default:
			return nil, fmt.Errorf("%s is allowed, but the chosen profiles deny %s (network.deny / denyPresets); drop the entry, or use another profile", r.Domain, by)
		}
	}
	policy.Network.Allow = keep
	for _, name := range policy.Network.AllowPresets {
		if pr, ok := profile.LookupPreset(name); ok {
			for _, r := range pr.Allow {
				if by, ok := profile.DeniedBy(r.Domain, denied); ok {
					dropped = append(dropped, droppedRule{Domain: r.Domain, Source: "preset:" + name, DeniedBy: by})
				}
			}
		}
	}
	return dropped, nil
}

func renderDropped(w io.Writer, dropped []droppedRule) {
	for _, d := range dropped {
		fmt.Fprintf(w, "agentctl: not allowing %s (from %s): the profiles deny %s\n", d.Domain, d.Source, d.DeniedBy)
	}
}
