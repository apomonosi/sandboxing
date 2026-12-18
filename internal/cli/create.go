package cli

import (
	"fmt"
	"net"
	"strings"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/agent"
	"github.com/apomonosi/sandboxing/internal/packages"
	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/spec"
)

func newCreateCmd() *cobra.Command {
	var (
		image         string
		specFile      string
		profiles      []string
		allow         []string
		allowFiles    []string
		allowLANHosts []string
		allowPresets  []string
		denyLAN       bool
		allowLAN      bool
		noNetPol      bool
		ports         []string
		cpuCores      int
		memory        string
		diskSize      string
		agentName     string
		pkgs          []string
		mounts        mountFlags
	)

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a sandbox instance (does not start it)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			p, providerName, err := resolveProvider(cmd)
			if err != nil {
				return err
			}

			if err := gateOrBlock(cmd.OutOrStdout(), providerName, p.Capabilities().Get(provider.FeatureCreate), forcePartial(cmd)); err != nil {
				return err
			}
			// Host-configuration problems that would otherwise surface as
			// a confusing failure inside the guest, long after create
			// reported success. Warnings only — never blocks, and stays
			// silent when a check can't run (see provider.Preflighter).
			renderPreflight(cmd.OutOrStdout(), p, cmd.Context())

			var baseOverrides profile.Policy
			profileNames := profiles
			resolvedImage := image
			if specFile != "" {
				if image != "" || len(profiles) > 0 {
					return fmt.Errorf("--spec cannot be combined with --image or --profile")
				}
				s, err := spec.LoadFile(specFile)
				if err != nil {
					return err
				}
				resolvedImage = s.Body.Image
				profileNames = s.Body.Profiles
				baseOverrides = s.Body.Overrides
			}
			if resolvedImage == "" {
				return fmt.Errorf("either --image or --spec is required")
			}
			if err := validateImageRef(providerName, resolvedImage); err != nil {
				return err
			}
			// Nobody chose a profile: the built-in default is used, and its
			// tools are a convenience, skipped where the backend can't
			// install them (see the packages gate below).
			implicitDefault := len(profileNames) == 0 && configFromContext(cmd.Context()).DefaultProfile == ""
			profileNames = profilesOrDefault(cmd, profileNames)
			noteProfileAliases(cmd, profileNames)

			var agentSpec agent.Spec
			if agentName != "" {
				var ok bool
				agentSpec, ok = agent.Lookup(agentName)
				if !ok {
					return fmt.Errorf("unknown agent %q (valid: %s)", agentName, strings.Join(agent.Names(), ", "))
				}
			}

			var flagOverrides profile.Policy
			flagOverrides.Network.DenyLAN = denyLAN && !allowLAN
			// Not a profile field on purpose (see internal/profile's
			// NetworkPolicy): this is a per-invocation debugging choice,
			// so it is carried on the provider-facing policy only.
			unrestricted := noNetPol
			flagOverrides.Network.Allow, flagOverrides.Network.AllowPresets, err = allowFlagRules(allow, allowFiles, allowPresets)
			if err != nil {
				return err
			}
			lanHosts, err := lanHostRules(allowLANHosts)
			if err != nil {
				return err
			}
			flagOverrides.Network.Allow = append(flagOverrides.Network.Allow, lanHosts...)
			flagOverrides.Network.Allow = append(flagOverrides.Network.Allow, agentSpec.AllowDomains...)
			for _, portSpec := range ports {
				pp, err := parsePortFlag(portSpec)
				if err != nil {
					return err
				}
				flagOverrides.Network.Ports = append(flagOverrides.Network.Ports, pp)
			}
			if cpuCores > 0 {
				flagOverrides.Resources.CPUCores = cpuCores
			}
			if memory != "" {
				flagOverrides.Resources.Memory = memory
			}
			if diskSize != "" {
				flagOverrides.Resources.DiskSize = diskSize
			}
			for _, name := range pkgs {
				name = strings.TrimSpace(name)
				if err := packages.ValidateName(name); err != nil {
					return fmt.Errorf("--package: %w", err)
				}
				flagOverrides.Packages = append(flagOverrides.Packages, name)
			}

			overrides := profile.Merge(baseOverrides, flagOverrides)
			policy, err := spec.ResolvePolicy(profileNames, profileDirFlag(cmd), overrides)
			if err != nil {
				return err
			}
			policy, err = mounts.apply(policy)
			if err != nil {
				return err
			}

			fp := forcePartial(cmd)
			w := cmd.OutOrStdout()
			dropped, err := enforceRestrictions(&policy, agentName, agentSpec, unrestricted)
			if err != nil {
				return err
			}
			if unrestricted {
				// Loud on purpose. This is the one flag that turns the
				// sandbox's network protection off wholesale, and a
				// sandbox that silently has no policy is worse than one
				// that visibly has none.
				warnW := w
				if jsonOutput(cmd) {
					warnW = cmd.ErrOrStderr()
				}
				fmt.Fprintln(warnW, "agentctl: WARNING --no-network-policy: no network ACL will be applied; this sandbox gets unrestricted egress.")
			}
			if policy.Network.DenyLAN && !unrestricted {
				if err := gateOrBlock(w, providerName, p.Capabilities().Get(provider.FeatureDenyLAN), fp); err != nil {
					return err
				}
			}
			if len(policy.Network.AllowRules()) > 0 && !unrestricted {
				if err := gateOrBlock(w, providerName, p.Capabilities().Get(provider.FeatureNetworkACL), fp); err != nil {
					return err
				}
			}
			if len(policy.Network.Ports) > 0 {
				if err := gateOrBlock(w, providerName, p.Capabilities().Get(provider.FeaturePortPublish), fp); err != nil {
					return err
				}
			}
			if implicitDefault && len(policy.Packages) > 0 && p.Capabilities().Get(provider.FeaturePackages).Status != provider.Supported {
				// Only the packages someone asked for (--package, a spec)
				// still go to the gate.
				policy.Packages = append(append([]string(nil), baseOverrides.Packages...), flagOverrides.Packages...)
				fmt.Fprintf(cmd.ErrOrStderr(), "agentctl: %s can't install packages yet, so the default profile's tools (git, make, python3, ...) aren't installed; the image's own are used\n", providerName)
			}
			if len(policy.Packages) > 0 {
				if err := gateOrBlock(w, providerName, p.Capabilities().Get(provider.FeaturePackages), fp); err != nil {
					return err
				}
			}

			// Checked here rather than left to the backends, which would
			// refuse these entries at run time with nothing said at create.
			var lanEntries []string
			if !unrestricted {
				lanEntries, err = profile.CheckLANLiterals(policy.Network.AllowRules(), policy.Network.DenyLAN)
				if err != nil {
					return lanEntryOrigin(err, profileNames, profileDirFlag(cmd))
				}
			}

			// --plan creates nothing either: not even a missing mount
			// directory the profile would create.
			planOnly, _ := cmd.Flags().GetBool("plan")
			instSpec, err := spec.ToInstanceSpec(name, resolvedImage, profileNames, policy, previewRequested(cmd) || planOnly)
			if err != nil {
				return err
			}
			instSpec.Overrides.Unrestricted = unrestricted
			if err := gateMounts(w, providerName, p, instSpec.Mounts, fp); err != nil {
				return err
			}
			if err := checkReviewMount(cmd.Context(), name, instSpec.Mounts); err != nil {
				return err
			}
			if agentName != "" {
				instSpec.DefaultUser = agentName
			}

			var lanNames []lanName
			if !unrestricted && !previewRequested(cmd) {
				lanNames = findLANNames(cmd.Context(), policy.Network.ToProviderNetworkPolicy().Allow, policy.Network.DenyLAN)
			}
			if plan, _ := cmd.Flags().GetBool("plan"); plan {
				pl := buildCreatePlan(name, providerName, resolvedImage, profileNames, agentSpec, policy, instSpec.Mounts, instSpec.Packages, unrestricted)
				pl.Network.LANNames = lanNames
				pl.Network.Dropped = dropped
				return renderCreatePlan(w, pl, jsonOutput(cmd))
			}
			warnLANNames(cmd.ErrOrStderr(), lanNames, "run agentctl network allow "+name)
			renderDropped(reviewOut(cmd), dropped)

			if handled, err := tryPreview(cmd, providerName, p, func(pv provider.CommandPreviewer) []provider.Command {
				return pv.PreviewCreate(instSpec)
			}); handled {
				return err
			}

			if !jsonOutput(cmd) {
				for _, e := range lanEntries {
					which := "that port"
					if strings.Contains(e, ",") {
						which = "those ports"
					}
					host := e
					if h, _, err := net.SplitHostPort(e); err == nil {
						host = h
					}
					if net.ParseIP(host) == nil {
						fmt.Fprintf(w, "agentctl: LAN entry %s: the LAN address %s resolves to is reachable on %s only, and deny-LAN stays on for the rest of the network.\n", e, host, which)
						continue
					}
					fmt.Fprintf(w, "agentctl: allow entry %s is a LAN address; it is reachable on %s only, and deny-LAN stays on for the rest of the network.\n", e, which)
				}
			}

			if len(instSpec.Packages) > 0 {
				// Said out loud for two reasons. Create() streams nothing
				// while a package manager works, so without this the
				// terminal just stops for a minute or two; and the
				// deferred ACL below is a real, if narrow, relaxation that
				// the user should hear about from agentctl rather than
				// discover in the source.
				fmt.Fprintf(w, "agentctl: installing %d package(s) into the guest: %s\n",
					len(instSpec.Packages), strings.Join(instSpec.Packages, " "))
				if !unrestricted {
					fmt.Fprintln(w, "agentctl: the network policy is attached after provisioning, so package mirrors"+
						"\n           (CDN-backed, and not pinnable to fixed addresses) stay reachable while installing.")
				}
			}

			inst, err := p.Create(cmd.Context(), instSpec)
			if err != nil {
				return err
			}
			// Kept on the host: the backends record no profiles, and the
			// files go into the guest only once it runs.
			if rec, err := recordFromPolicy(policy); err != nil {
				return err
			} else if !rec.empty() {
				if err := saveRecord(name, rec); err != nil {
					return fmt.Errorf("recording %s's profile files, secrets and restrictions: %w", name, err)
				}
			} else if err := removeRecord(name); err != nil {
				return err
			}
			renderMounts(w, instSpec.Mounts, jsonOutput(cmd))

			if agentName != "" {
				if err := gateOrBlock(w, providerName, p.Capabilities().Get(provider.FeatureStart), fp); err != nil {
					return err
				}
				if err := p.SetAgentRequested(cmd.Context(), name, agentName); err != nil {
					return fmt.Errorf("recording requested agent %q: %w", agentName, err)
				}
				if err := p.Start(cmd.Context(), name); err != nil {
					return fmt.Errorf("starting instance to install agent %q: %w", agentName, err)
				}
				if updated, err := p.Status(cmd.Context(), name); err == nil {
					inst = updated
					renderConfinement(w, inst.Confinement, jsonOutput(cmd))
				}
				if err := installAgent(cmd.Context(), w, p, name, agentSpec); err != nil {
					return err
				}
				if err := ensureGuestFiles(cmd.Context(), reviewOut(cmd), p, name); err != nil {
					return err
				}
				ensurePiPackages(cmd.Context(), reviewOut(cmd), p, name)
				if err := ensureReview(cmd.Context(), reviewOut(cmd), p, name, instSpec.Mounts); err != nil {
					return err
				}
				ensureGuide(cmd.Context(), cmd.ErrOrStderr(), p, name, instSpec.Mounts)
			} else if _, ok := reviewMount(instSpec.Mounts); ok && !jsonOutput(cmd) {
				fmt.Fprintln(w, "agentctl: review: the project is cloned into the sandbox when it first starts.")
			}
			return RenderInstance(w, inst, jsonOutput(cmd))
		},
	}

	cmd.Flags().Bool("plan", false, "print the resolved policy (network, mounts, mode, packages) and create nothing")
	cmd.Flags().StringVar(&image, "image", "", "image reference to create the instance from")
	cmd.Flags().StringVar(&specFile, "spec", "", "path to a Spec YAML file (see docs/reference); mutually exclusive with --image/--profile")
	cmd.Flags().StringSliceVar(&profiles, "profile", nil, "named security profile(s) to apply, in order (repeatable)")
	// StringArray, not StringSlice, for --allow and --allow-file: a slice
	// flag splits its value at commas, which would cut "host:80,443" in two.
	cmd.Flags().StringArrayVar(&allow, "allow", nil, "egress allowlist entry: \"host[:port,port]\", \"*.domain[:ports]\", or an http(s):// URL (repeatable); an IP address in a private range with ports set is permitted even under --deny-lan")
	cmd.Flags().StringArrayVar(&allowLANHosts, "allow-lan-host", nil, "let a server on your local network be reached by name: \"host:port[,port]\" (repeatable); the address the name resolves to is reachable on those ports even under --deny-lan, so use only names whose DNS you trust")
	cmd.Flags().StringArrayVar(&allowFiles, "allow-file", nil, "file of egress allowlist entries, one --allow value per line, # for comments (repeatable)")
	cmd.Flags().StringSliceVar(&allowPresets, "allow-preset", nil, "allow a built-in group of hosts (package sources, git hosts, coding agents): "+strings.Join(profile.PresetNames(), ", ")+" (repeatable; \"agentctl profile presets\" lists their hosts)")
	cmd.Flags().BoolVar(&denyLAN, "deny-lan", true, "block egress to RFC1918/link-local ranges")
	cmd.Flags().BoolVar(&allowLAN, "allow-lan", false, "opt out of --deny-lan for this instance")
	cmd.Flags().BoolVar(&noNetPol, "no-network-policy", false,
		"apply no network ACL at all (unrestricted egress) — for debugging a sandbox that has locked itself out")
	cmd.Flags().StringSliceVar(&ports, "port", nil, "publish a port \"host:guest[/proto]\" (repeatable)")
	cmd.Flags().IntVar(&cpuCores, "cpu-cores", 0, "override CPU core limit")
	cmd.Flags().StringVar(&agentName, "agent", "", "just-in-time install a coding agent after create (valid: "+strings.Join(agent.Names(), ", ")+")")
	cmd.Flags().StringSliceVar(&pkgs, "package", nil,
		"install a tool into the guest during create (repeatable; see `agentctl profile packages` for portable names)")
	cmd.Flags().StringVar(&memory, "memory", "", "override memory limit, e.g. 4GiB")
	cmd.Flags().StringVar(&diskSize, "disk-size", "", "override root disk size, e.g. 20GiB")
	mounts.register(cmd)

	return cmd
}
