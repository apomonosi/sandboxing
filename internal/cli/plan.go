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
	// Files the profiles put into the sandbox user's home at the first
	// start (never their content here), and the secrets they ask for.
	Files   []planFile       `json:"files"`
	Secrets []profile.Secret `json:"secrets"`
	// Agents, when present, are the only agents the profiles allow.
	Agents *[]string `json:"agents,omitempty"`
	// PiPackages are installed once pi is in the sandbox.
	PiPackages []string `json:"piPackages,omitempty"`
	// ModelProviders are the model endpoints `models sync` configures.
	ModelProviders []planModelProvider `json:"modelProviders"`
}

type planModelProvider struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	BaseURL      string `json:"baseUrl"`
	Discover     string `json:"discover"`
	APIKeySecret string `json:"apiKeySecret,omitempty"`
}

type planFile struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Size int    `json:"size"`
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
	// Deny is every host the profiles deny; Dropped, the rules an agent
	// or preset would have added that they deny.
	Deny    []string      `json:"deny"`
	Dropped []droppedRule `json:"dropped,omitempty"`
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
			for _, r := range policy.Network.PresetRules(name) {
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
	pl.Files = []planFile{}
	for _, f := range policy.Files {
		mode, _ := f.FileMode()
		path, _ := profile.CleanGuestPath(f.Path)
		pl.Files = append(pl.Files, planFile{Path: path, Mode: fmt.Sprintf("%04o", mode), Size: len(f.Content)})
	}
	pl.Secrets = append([]profile.Secret{}, policy.EffectiveSecrets()...)
	pl.Network.Deny = append([]string{}, policy.Network.DeniedHosts()...)
	if policy.Agents.Restricted() {
		a := append([]string{}, policy.Agents.Allowed...)
		pl.Agents = &a
	}
	pl.PiPackages = append([]string(nil), policy.Agents.PiPackages...)
	pl.ModelProviders = []planModelProvider{}
	for _, m := range policy.ModelProviders {
		pl.ModelProviders = append(pl.ModelProviders, planModelProvider{ID: m.ID, Name: m.DisplayName(), BaseURL: m.BaseURL, Discover: m.DiscoverMode(), APIKeySecret: m.APIKeySecret})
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
		if len(pl.Network.Deny) > 0 {
			fmt.Fprintf(w, "Denied, whatever adds them: %d host(s), e.g. %s\n", len(pl.Network.Deny), strings.Join(pl.Network.Deny[:min(4, len(pl.Network.Deny))], ", "))
		}
		for _, d := range pl.Network.Dropped {
			fmt.Fprintf(w, "  left out %s (from %s; denied by %s)\n", d.Domain, d.Source, d.DeniedBy)
		}
	}
	if pl.Agents != nil {
		if len(*pl.Agents) == 0 {
			fmt.Fprintln(w, "Agents: none may be installed (agents.allowed)")
		} else {
			fmt.Fprintf(w, "Agents: only %s (agents.allowed)\n", strings.Join(*pl.Agents, ", "))
		}
	}
	if len(pl.PiPackages) > 0 {
		fmt.Fprintf(w, "pi packages: %s (agents.piPackages; installed once pi is there)\n", strings.Join(pl.PiPackages, " "))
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
	for _, m := range pl.ModelProviders {
		fmt.Fprintf(w, "Models: %s at %s (discover: %s), written into the harnesses' configuration by agentctl models sync\n", m.Name, m.BaseURL, m.Discover)
	}
	for _, f := range pl.Files {
		fmt.Fprintf(w, "File: ~/%s (mode %s, %d bytes; written at the first start unless already there)\n", f.Path, f.Mode, f.Size)
	}
	for _, s := range pl.Secrets {
		desc := ""
		if s.Description != "" {
			desc = ": " + s.Description
		}
		fmt.Fprintf(w, "Secret: %s%s (set with agentctl secret set %s %s)\n", s.Name, desc, pl.Name, s.Name)
	}
	return nil
}
