package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/apomonosi/sandboxing/internal/agent"
	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
)

// createPlan is what `create --plan` reports: the policy a sandbox would
// get, resolved from its profiles, spec and flags, before anything is
// created. The VS Code extension shows it for confirmation.
type createPlan struct {
	SchemaVersion int           `json:"schemaVersion"`
	Name          string        `json:"name"`
	Provider      string        `json:"provider"`
	Image         string        `json:"image"`
	Profiles      []string      `json:"profiles"`
	Agent         string        `json:"agent,omitempty"`
	Mode          string        `json:"mode"`
	Network       planNetwork   `json:"network"`
	Mounts        []planMount   `json:"mounts"`
	Packages      []string      `json:"packages"`
	Resources     planResources `json:"resources"`
}

type planNetwork struct {
	// Unrestricted: --no-network-policy, no egress control at all.
	Unrestricted bool              `json:"unrestricted"`
	DenyLAN      bool              `json:"denyLAN"`
	Allow        []planRule        `json:"allow"`
	Ports        []planPortPublish `json:"ports"`
	// LANNames are allowed names deny-LAN will refuse: they resolve only
	// into the LAN, and their rule isn't marked to reach it.
	LANNames []lanName `json:"lanNames,omitempty"`
}

// planRule is one allowlist entry and where it came from: "agent:<name>"
// (what --agent adds), "preset:<name>", or "allow" (a profile, spec or
// --allow/--allow-file entry).
type planRule struct {
	Domain string `json:"domain"`
	Ports  []int  `json:"ports,omitempty"`
	// LAN: this name may reach the LAN address it resolves to, on Ports.
	LAN    bool   `json:"lan,omitempty"`
	Source string `json:"source"`
}

type planPortPublish struct {
	Host     int    `json:"host"`
	Guest    int    `json:"guest"`
	Protocol string `json:"protocol"`
}

type planMount struct {
	HostPath  string `json:"hostPath"`
	GuestPath string `json:"guestPath"`
	Writable  bool   `json:"writable"`
	Review    bool   `json:"review"`
}

type planResources struct {
	CPUCores int    `json:"cpuCores,omitempty"`
	Memory   string `json:"memory,omitempty"`
	DiskSize string `json:"diskSize,omitempty"`
}

func buildCreatePlan(name, providerName, image string, profiles []string, agentSpec agent.Spec, policy profile.Policy, mounts []provider.Mount, packages []string, unrestricted bool) createPlan {
	pl := createPlan{
		SchemaVersion: JSONSchemaVersion,
		Name:          name,
		Provider:      providerName,
		Image:         image,
		Profiles:      append([]string{}, profiles...),
		Agent:         agentSpec.Name,
		Mode:          sandboxMode(mounts),
		Network: planNetwork{
			Unrestricted: unrestricted,
			DenyLAN:      policy.Network.DenyLAN && !unrestricted,
			Allow:        []planRule{},
			Ports:        []planPortPublish{},
		},
		Mounts:   []planMount{},
		Packages: append([]string{}, packages...),
		Resources: planResources{
			CPUCores: policy.Resources.CPUCores,
			Memory:   policy.Resources.Memory,
			DiskSize: policy.Resources.DiskSize,
		},
	}
	if !unrestricted {
		for _, r := range policy.Network.Allow {
			src := "allow"
			if slices.ContainsFunc(agentSpec.AllowDomains, func(a profile.AllowRule) bool { return a.Domain == r.Domain }) {
				src = "agent:" + agentSpec.Name
			}
			pl.Network.Allow = append(pl.Network.Allow, planRule{Domain: r.Domain, Ports: r.Ports, LAN: r.LAN, Source: src})
		}
		for _, name := range policy.Network.AllowPresets {
			pr, ok := profile.LookupPreset(name)
			if !ok {
				continue
			}
			for _, r := range pr.Allow {
				pl.Network.Allow = append(pl.Network.Allow, planRule{Domain: r.Domain, Ports: r.Ports, Source: "preset:" + name})
			}
		}
	}
	for _, p := range policy.Network.Ports {
		proto := p.Protocol
		if proto == "" {
			proto = "tcp"
		}
		pl.Network.Ports = append(pl.Network.Ports, planPortPublish{Host: p.Host, Guest: p.Guest, Protocol: proto})
	}
	rm, hasReview := reviewMount(mounts)
	for _, m := range mounts {
		pl.Mounts = append(pl.Mounts, planMount{HostPath: m.HostPath, GuestPath: m.GuestPath, Writable: m.Writable, Review: hasReview && m == rm})
	}
	return pl
}

func renderCreatePlan(w io.Writer, pl createPlan, json bool) error {
	if json {
		return writeJSON(w, pl)
	}
	fmt.Fprintf(w, "Sandbox %s (%s), image %s, mode %s\n", pl.Name, pl.Provider, pl.Image, pl.Mode)
	if len(pl.Profiles) > 0 {
		fmt.Fprintf(w, "Profiles: %s\n", strings.Join(pl.Profiles, ", "))
	}
	switch {
	case pl.Network.Unrestricted:
		fmt.Fprintln(w, "Network: UNRESTRICTED (--no-network-policy): no egress control")
	case len(pl.Network.Allow) == 0:
		fmt.Fprintln(w, "Network: no egress allowed")
	default:
		fmt.Fprintln(w, "Network: egress allowed only to")
		for _, r := range pl.Network.Allow {
			ports := ""
			if len(r.Ports) > 0 {
				ps := make([]string, len(r.Ports))
				for i, p := range r.Ports {
					ps[i] = fmt.Sprint(p)
				}
				ports = ":" + strings.Join(ps, ",")
			}
			lan := ""
			if r.LAN {
				lan = ", may reach the LAN"
			}
			fmt.Fprintf(w, "  %s%s  (%s%s)\n", r.Domain, ports, r.Source, lan)
		}
	}
	if !pl.Network.Unrestricted {
		warnLANNames(w, pl.Network.LANNames, "create with")
		if pl.Network.DenyLAN {
			fmt.Fprintln(w, "LAN: blocked")
		} else {
			fmt.Fprintln(w, "LAN: reachable (--allow-lan)")
		}
	}
	for _, p := range pl.Network.Ports {
		fmt.Fprintf(w, "Published port: host %d -> guest %d/%s\n", p.Host, p.Guest, p.Protocol)
	}
	if len(pl.Mounts) == 0 {
		fmt.Fprintln(w, "Mounts: none")
	}
	for _, m := range pl.Mounts {
		access := "read-only"
		switch {
		case m.Writable:
			access = "WRITABLE"
		case m.Review:
			access = "read-only, review"
		}
		fmt.Fprintf(w, "Mount: %s -> %s (%s)\n", m.HostPath, m.GuestPath, access)
	}
	if len(pl.Packages) > 0 {
		fmt.Fprintf(w, "Packages: %s\n", strings.Join(pl.Packages, " "))
	}
	return nil
}
