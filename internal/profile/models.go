package profile

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
)

// ModelProvider is a model endpoint, typically an on-premise
// OpenAI-compatible server such as LiteLLM or vLLM, that agentctl
// configures the coding harnesses in a sandbox to use (`agentctl models
// sync`). The profile names the endpoint and the secret holding its key;
// the model list is discovered from the endpoint itself, from inside the
// sandbox, so it follows what the server offers without a profile change.
// What gets written for each harness (pi, opencode, ...) is agentctl's
// own knowledge of that harness's configuration format, plus the extras
// given here.
type ModelProvider struct {
	// ID names the provider in the harnesses' configuration, e.g. "dgx".
	ID string `yaml:"id" json:"id"`
	// Name is shown in the harnesses' model pickers. Default: ID.
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
	// BaseURL is the OpenAI-compatible API root, usually ending in /v1.
	BaseURL string `yaml:"baseUrl" json:"baseUrl"`
	// APIKeySecret names the secret holding the key (see Secret); it is
	// declared automatically. Empty for an endpoint without a key.
	APIKeySecret string `yaml:"apiKeySecret,omitempty" json:"apiKeySecret,omitempty"`
	// Discover is how the model list is found: "litellm" (BaseURL +
	// /model/info: names, context sizes, LiteLLM's model_info), "openai"
	// (BaseURL + /models: ids only), or "none" (only Models). Default
	// "openai", or "none" when Models is set.
	Discover string `yaml:"discover,omitempty" json:"discover,omitempty"`
	// Include and Exclude filter discovered model ids by glob ("dsv4*").
	// Include empty means all.
	Include []string `yaml:"include,omitempty" json:"include,omitempty"`
	Exclude []string `yaml:"exclude,omitempty" json:"exclude,omitempty"`
	// Models are added to the discovered ones, or override the discovered
	// model with the same id field by field.
	Models []Model `yaml:"models,omitempty" json:"models,omitempty"`
	// Harness holds settings agentctl doesn't derive, per harness ("pi",
	// "opencode"), merged into what it writes.
	Harness map[string]HarnessExtras `yaml:"harness,omitempty" json:"harness,omitempty"`
}

// Model is one model of a provider.
type Model struct {
	ID            string `yaml:"id" json:"id"`
	Name          string `yaml:"name,omitempty" json:"name,omitempty"`
	ContextWindow int    `yaml:"contextWindow,omitempty" json:"contextWindow,omitempty"`
	MaxTokens     int    `yaml:"maxTokens,omitempty" json:"maxTokens,omitempty"`
	Reasoning     *bool  `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	// Harness holds per-harness settings for this model only, merged
	// into its entry after the provider-wide Harness[...].Model.
	Harness map[string]map[string]any `yaml:"harness,omitempty" json:"harness,omitempty"`
}

// HarnessExtras are settings merged into one harness's configuration.
type HarnessExtras struct {
	// Config is merged into the configuration file's top level, e.g.
	// opencode's {"share": "disabled", "enabled_providers": ["dgx"]}.
	Config map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
	// Provider is merged into this provider's entry.
	Provider map[string]any `yaml:"provider,omitempty" json:"provider,omitempty"`
	// Model is merged into every model's entry.
	Model map[string]any `yaml:"model,omitempty" json:"model,omitempty"`
}

// DiscoverMode returns Discover with its default applied.
func (m ModelProvider) DiscoverMode() string {
	switch {
	case m.Discover != "":
		return m.Discover
	case len(m.Models) > 0:
		return "none"
	default:
		return "openai"
	}
}

// DisplayName returns Name, or ID.
func (m ModelProvider) DisplayName() string {
	if m.Name != "" {
		return m.Name
	}
	return m.ID
}

// Wanted reports whether a discovered model id passes Include/Exclude.
func (m ModelProvider) Wanted(id string) bool {
	match := func(globs []string) bool {
		for _, g := range globs {
			if ok, _ := path.Match(g, id); ok {
				return true
			}
		}
		return false
	}
	return (len(m.Include) == 0 || match(m.Include)) && !match(m.Exclude)
}

var providerIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func validateModelProviders(ps []ModelProvider) []error {
	var errs []error
	seen := map[string]bool{}
	for i, p := range ps {
		where := fmt.Sprintf("modelProviders[%d]", i)
		if !providerIDRE.MatchString(p.ID) {
			errs = append(errs, fmt.Errorf("%s: id %q must be lower-case letters, digits, - and _", where, p.ID))
		} else if seen[p.ID] {
			errs = append(errs, fmt.Errorf("%s: id %s is listed twice", where, p.ID))
		}
		seen[p.ID] = true
		if u, err := url.Parse(p.BaseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			errs = append(errs, fmt.Errorf("%s: baseUrl %q must be an http(s) URL without credentials", where, p.BaseURL))
		}
		if p.APIKeySecret != "" && !ValidSecretName(p.APIKeySecret) {
			errs = append(errs, fmt.Errorf("%s: apiKeySecret %q must be upper-case letters, digits and _", where, p.APIKeySecret))
		}
		switch p.Discover {
		case "", "litellm", "openai", "none":
		default:
			errs = append(errs, fmt.Errorf("%s: discover %q must be litellm, openai or none", where, p.Discover))
		}
		for _, g := range append(append([]string(nil), p.Include...), p.Exclude...) {
			if _, err := path.Match(g, ""); err != nil {
				errs = append(errs, fmt.Errorf("%s: bad glob %q", where, g))
			}
		}
		ids := map[string]bool{}
		for j, m := range p.Models {
			if m.ID == "" || ids[m.ID] {
				errs = append(errs, fmt.Errorf("%s.models[%d]: id %q is empty or listed twice", where, j, m.ID))
			}
			ids[m.ID] = true
			if m.ContextWindow < 0 || m.MaxTokens < 0 {
				errs = append(errs, fmt.Errorf("%s.models[%d]: sizes can't be negative", where, j))
			}
		}
	}
	return errs
}

// mergeModelProviders: by id, a later layer's provider replaces an
// earlier one.
func mergeModelProviders(base, override []ModelProvider) []ModelProvider {
	out := append([]ModelProvider(nil), base...)
	for _, p := range override {
		i := -1
		for j := range out {
			if out[j].ID == p.ID {
				i = j
			}
		}
		if i >= 0 {
			out[i] = p
		} else {
			out = append(out, p)
		}
	}
	return out
}

// EffectiveSecrets is Secrets plus each model provider's key secret, so a
// profile needn't declare its provider's key twice.
func (p Policy) EffectiveSecrets() []Secret {
	var extra []Secret
	for _, m := range p.ModelProviders {
		if m.APIKeySecret != "" {
			extra = append(extra, Secret{Name: m.APIKeySecret, Description: "API key for " + m.DisplayName() + " (" + m.BaseURL + ")"})
		}
	}
	// Declared descriptions win over the generated ones.
	return mergeSecrets(extra, p.Secrets)
}
