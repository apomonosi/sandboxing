package profile

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// AgentPolicy restricts which coding agents a sandbox may be created with
// (`create --agent`). An on-premise profile lists the harnesses that talk
// to its own model endpoint, so nobody installs a cloud agent into a
// sandbox whose code must stay on site by accident.
type AgentPolicy struct {
	// Allowed, when set, is the only agents --agent accepts. nil means
	// any; an empty list means none. Narrow-only on merge: layers
	// intersect, so a personal profile can't add an agent an org profile
	// left out.
	Allowed []string `yaml:"allowed"`
	// PiPackages are pi packages installed for the sandbox user once pi
	// is there, e.g. "npm:pi-subagents" (pi install's own source syntax;
	// npm: and git: sources only). Additive on merge, like packages.
	PiPackages []string `yaml:"piPackages"`
}

// Restricted reports whether Allowed limits the agents at all.
func (a AgentPolicy) Restricted() bool { return a.Allowed != nil }

// Permits reports whether name may be installed.
func (a AgentPolicy) Permits(name string) bool {
	return !a.Restricted() || slices.Contains(a.Allowed, name)
}

// DenyPreset is a built-in group of hosts a profile can refuse wholesale
// (network.denyPresets).
type DenyPreset struct {
	Name        string
	Description string
	Hosts       []string
}

// denyPresets: hosts are matched by agentctl against allow entries, never
// handed to a backend, so wildcards are fine here: "*.example.com" denies
// example.com and every name under it.
var denyPresets = []DenyPreset{
	{
		Name: "cloud-ai",
		Description: "Cloud model APIs and the frontier agents' services (Anthropic, OpenAI, Google, Cursor, " +
			"Mistral, DeepSeek, xAI, OpenRouter and other hosted inference): for sandboxes whose code must " +
			"only reach on-premise models",
		Hosts: []string{
			// Anthropic / Claude Code
			"*.anthropic.com", "*.claude.ai", "*.claude.com",
			// OpenAI / Codex / Azure OpenAI
			"*.openai.com", "*.chatgpt.com", "*.oaiusercontent.com", "*.openai.azure.com",
			// Google Gemini / Vertex AI
			"generativelanguage.googleapis.com", "aiplatform.googleapis.com", "cloudcode-pa.googleapis.com",
			// Cursor
			"*.cursor.sh", "*.cursor.com", "*.cursorapi.com",
			// GitHub Copilot and GitHub Models
			"*.githubcopilot.com", "copilot-proxy.githubusercontent.com", "models.github.ai", "models.inference.ai.azure.com",
			// Other hosted inference
			"*.mistral.ai", "*.deepseek.com", "*.x.ai", "*.openrouter.ai", "*.groq.com",
			"*.together.xyz", "*.together.ai", "*.fireworks.ai", "*.perplexity.ai",
			"*.cohere.com", "*.cohere.ai", "*.moonshot.ai", "*.moonshot.cn", "*.z.ai", "*.bigmodel.cn",
			"dashscope.aliyuncs.com", "dashscope-intl.aliyuncs.com", "*.cerebras.ai", "*.deepinfra.com",
			"*.replicate.com", "*.novita.ai", "*.sambanova.ai", "*.hyperbolic.xyz", "*.minimax.io", "*.minimaxi.com",
			"api-inference.huggingface.co", "router.huggingface.co",
		},
	},
}

// DenyPresets returns the built-in deny groups.
func DenyPresets() []DenyPreset {
	out := make([]DenyPreset, len(denyPresets))
	for i, p := range denyPresets {
		out[i] = DenyPreset{Name: p.Name, Description: p.Description, Hosts: append([]string(nil), p.Hosts...)}
	}
	return out
}

// LookupDenyPreset finds a built-in deny group by name.
func LookupDenyPreset(name string) (DenyPreset, bool) {
	for _, p := range DenyPresets() {
		if p.Name == name {
			return p, true
		}
	}
	return DenyPreset{}, false
}

func denyPresetNames() []string {
	var names []string
	for _, p := range denyPresets {
		names = append(names, p.Name)
	}
	return names
}

// DeniedHosts is every host the policy refuses: Deny, then each deny
// preset's hosts, lower-cased.
func (n NetworkPolicy) DeniedHosts() []string {
	var out []string
	add := func(h string) {
		h = normHost(h)
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, h := range n.Deny {
		add(h)
	}
	for _, name := range n.DenyPresets {
		if p, ok := LookupDenyPreset(name); ok {
			for _, h := range p.Hosts {
				add(h)
			}
		}
	}
	return out
}

func normHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// covers reports whether pattern ("host" or "*.domain") matches host,
// itself a name or a "*.domain" pattern. "*.domain" matches domain and
// every name under it; a wildcard host is matched if any name it stands
// for could be.
func covers(pattern, host string) bool {
	pattern, host = normHost(pattern), normHost(host)
	hostBase, hostWild := strings.CutPrefix(host, "*.")
	if base, ok := strings.CutPrefix(pattern, "*."); ok {
		if hostBase == base || strings.HasSuffix(hostBase, "."+base) {
			return true
		}
		// "*.com" allowed stands for every name under .com, the denied
		// domain's included.
		return hostWild && strings.HasSuffix(base, "."+hostBase)
	}
	if hostWild {
		return pattern == hostBase || strings.HasSuffix(pattern, "."+hostBase)
	}
	return pattern == host
}

// DeniedBy returns the deny entry that refuses domain, if one does.
func DeniedBy(domain string, denied []string) (string, bool) {
	for _, d := range denied {
		if covers(d, domain) {
			return d, true
		}
	}
	return "", false
}

// SplitDenied separates rules into those the deny list lets through and
// those it refuses.
func SplitDenied(rules []AllowRule, denied []string) (kept, dropped []AllowRule) {
	for _, r := range rules {
		if _, ok := DeniedBy(r.Domain, denied); ok {
			dropped = append(dropped, r)
		} else {
			kept = append(kept, r)
		}
	}
	return kept, dropped
}

func validateDeny(n NetworkPolicy, agents AgentPolicy) []error {
	var errs []error
	for i, h := range n.Deny {
		hh := normHost(h)
		base := strings.TrimPrefix(hh, "*.")
		if base == "" || strings.ContainsAny(base, "*/: ") {
			errs = append(errs, fmt.Errorf("network.deny[%d]: %q must be a hostname or *.domain", i, h))
		}
	}
	for _, name := range n.DenyPresets {
		if _, ok := LookupDenyPreset(name); !ok {
			errs = append(errs, fmt.Errorf("network.denyPresets: unknown deny preset %q (valid: %s)", name, strings.Join(denyPresetNames(), ", ")))
		}
	}
	// One profile allowing what it denies is a mistake, not a policy.
	denied := n.DeniedHosts()
	for _, r := range n.Allow {
		if by, ok := DeniedBy(r.Domain, denied); ok {
			errs = append(errs, fmt.Errorf("network.allow: %s is also denied (by %s)", r.Domain, by))
		}
	}
	for i, a := range agents.Allowed {
		if a == "" {
			errs = append(errs, fmt.Errorf("agents.allowed[%d] is empty", i))
		}
	}
	for i, pkg := range agents.PiPackages {
		if !ValidPiPackage(pkg) {
			errs = append(errs, fmt.Errorf("agents.piPackages[%d]: %q isn't an npm:<package> or git:<host>/<path> source", i, pkg))
		}
	}
	if len(agents.PiPackages) > 0 && agents.Restricted() && !slices.Contains(agents.Allowed, "pi") {
		errs = append(errs, errors.New("agents.piPackages: the profile doesn't allow pi"))
	}
	return errs
}

// mergeAgents intersects: once a layer restricts the agents, later layers
// can only narrow the list.
// PiPackages are a union.
func mergeAgents(base, override AgentPolicy) AgentPolicy {
	var pkgs []string
	for _, p := range append(append([]string{}, base.PiPackages...), override.PiPackages...) {
		if !slices.Contains(pkgs, p) {
			pkgs = append(pkgs, p)
		}
	}
	switch {
	case !base.Restricted():
		return AgentPolicy{Allowed: cloneOrNil(override.Allowed), PiPackages: pkgs}
	case !override.Restricted():
		return AgentPolicy{Allowed: cloneOrNil(base.Allowed), PiPackages: pkgs}
	}
	out := []string{}
	for _, a := range base.Allowed {
		if slices.Contains(override.Allowed, a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return AgentPolicy{Allowed: out, PiPackages: pkgs}
}

// piPackageSource is what agents.piPackages takes: an npm package
// (npm:name, npm:@scope/name, optionally @version) or a git repository
// (git:host/path). pi install takes local paths and other URLs too; a
// profile has no business naming a path in the guest, and the rest can be
// written as git:.
var piPackageSource = regexp.MustCompile(`^(npm:(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*(@[A-Za-z0-9._~^<>=*+-]+)?|git:[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]+)?/[A-Za-z0-9._~/-]+(@[A-Za-z0-9._/-]+)?)$`)

// ValidPiPackage reports whether s is a source agents.piPackages takes.
func ValidPiPackage(s string) bool {
	return piPackageSource.MatchString(s) && !strings.Contains(s, "..")
}

func cloneOrNil(s []string) []string {
	if s == nil {
		return nil
	}
	return append([]string{}, s...)
}
