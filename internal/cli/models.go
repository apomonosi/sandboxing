package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
)

// A harness is a coding agent whose model configuration agentctl knows
// how to write. Adding one is a render function: it gets the file's
// current content (so settings it doesn't manage are kept) and the
// providers, and returns the new content.
type harness struct {
	Name string
	// Path is the configuration file, relative to the sandbox user's home.
	Path   string
	Render func(doc map[string]any, providers []resolvedProvider) map[string]any
}

var harnesses = []harness{
	{Name: "pi", Path: ".pi/agent/models.json", Render: renderPi},
	{Name: "opencode", Path: ".config/opencode/opencode.json", Render: renderOpencode},
}

// neutralModelsPath is agentctl's own, harness-neutral list of the
// configured models, for any other tool or script to read.
const neutralModelsPath = ".agentctl/models.json"

func harnessNames() []string {
	var n []string
	for _, h := range harnesses {
		n = append(n, h.Name)
	}
	return n
}

// resolvedProvider is a provider with its models found.
type resolvedProvider struct {
	profile.ModelProvider
	Models []resolvedModel
	// Discovered: the endpoint was asked for its models, and answered.
	Discovered bool
	Note       string
}

type resolvedModel struct {
	ID            string
	Name          string
	ContextWindow int
	MaxTokens     int
	Reasoning     *bool
	// Harness: per-harness settings for this model, from LiteLLM's
	// model_info.agentctl and the profile's models[].harness.
	Harness map[string]map[string]any
}

// fetchScript fetches $2 in the guest, with the secret named $1 (if any)
// as a bearer token: the key is read there and never leaves the sandbox.
// Exit 3: the secret isn't set; 4: no curl or wget.
const fetchScript = `set -e
key=""
if [ -n "$1" ]; then
  f="$HOME/.agentctl/secrets/$1"
  [ -s "$f" ] || { echo "secret $1 isn't set" >&2; exit 3; }
  key=$(cat "$f")
fi
if command -v curl >/dev/null 2>&1; then
  if [ -n "$key" ]; then printf 'Authorization: Bearer %s\n' "$key" | curl -fsS --max-time 30 -H @- "$2"
  else curl -fsS --max-time 30 "$2"; fi
elif command -v wget >/dev/null 2>&1; then
  if [ -n "$key" ]; then wget -q -T 30 -O- --header="Authorization: Bearer $key" "$2"
  else wget -q -T 30 -O- "$2"; fi
else
  echo "neither curl nor wget is installed in the sandbox" >&2; exit 4
fi
`

const readFileScript = `f="$HOME/$1"; [ -f "$f" ] || exit 3; cat "$f"`

const overwriteFileScript = `set -e
f="$HOME/$1"
mkdir -p "$(dirname "$f")"
tmp="$f.agentctl-tmp.$$"
cat > "$tmp"
chmod "$2" "$tmp"
mv -f "$tmp" "$f"
`

const maxDiscoveryBytes = 8 << 20

func guestRun(ctx context.Context, p provider.Provider, name string, stdin string, args ...string) (string, int, string, error) {
	var out, errb bytes.Buffer
	code, err := p.Exec(ctx, name, provider.ExecOptions{
		Command: args,
		Stdin:   strings.NewReader(stdin),
		Stdout:  &limitedBuffer{buf: &out, max: maxDiscoveryBytes},
		Stderr:  &limitedBuffer{buf: &errb, max: 64 << 10},
		TTY:     provider.TTYDisable,
	})
	return out.String(), code, strings.TrimSpace(errb.String()), err
}

type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(b []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(b[:min(len(b), room)])
	}
	return len(b), nil
}

// discover asks the provider's endpoint for its models, from inside the
// sandbox, and merges in the profile's own.
func discover(ctx context.Context, p provider.Provider, name string, mp profile.ModelProvider) resolvedProvider {
	rp := resolvedProvider{ModelProvider: mp}
	var found []resolvedModel
	mode := mp.DiscoverMode()
	if mode != "none" {
		url := strings.TrimSuffix(mp.BaseURL, "/") + map[string]string{"litellm": "/model/info", "openai": "/models"}[mode]
		out, code, stderr, err := guestRun(ctx, p, name, "", "sh", "-c", fetchScript, "agentctl", mp.APIKeySecret, url)
		switch {
		case err != nil:
			rp.Note = fmt.Sprintf("couldn't ask %s: %v", url, err)
		case code == 3:
			rp.Note = fmt.Sprintf("%s isn't set yet, so the models weren't fetched: set it with agentctl secret set %s %s", mp.APIKeySecret, name, mp.APIKeySecret)
		case code != 0:
			rp.Note = fmt.Sprintf("asking %s failed: %s", url, firstLine(stderr, fmt.Sprintf("exit %d", code)))
		default:
			found, err = parseModelList(mode, []byte(out))
			if err != nil {
				rp.Note = fmt.Sprintf("%s answered something unexpected: %v", url, err)
			} else {
				rp.Discovered = true
			}
		}
	}
	for _, m := range found {
		if mp.Wanted(m.ID) {
			rp.Models = append(rp.Models, m)
		}
	}
	for _, sm := range mp.Models {
		i := slices.IndexFunc(rp.Models, func(m resolvedModel) bool { return m.ID == sm.ID })
		if i < 0 {
			rp.Models = append(rp.Models, resolvedModel{ID: sm.ID})
			i = len(rp.Models) - 1
		}
		m := &rp.Models[i]
		if sm.Name != "" {
			m.Name = sm.Name
		}
		if sm.ContextWindow > 0 {
			m.ContextWindow = sm.ContextWindow
		}
		if sm.MaxTokens > 0 {
			m.MaxTokens = sm.MaxTokens
		}
		if sm.Reasoning != nil {
			m.Reasoning = sm.Reasoning
		}
		for h, extra := range sm.Harness {
			if m.Harness == nil {
				m.Harness = map[string]map[string]any{}
			}
			m.Harness[h] = deepMerge(m.Harness[h], extra)
		}
	}
	return rp
}

func firstLine(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// parseModelList reads LiteLLM's /model/info or an OpenAI-style /models.
func parseModelList(mode string, data []byte) ([]resolvedModel, error) {
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("not JSON with a data list")
	}
	var out []resolvedModel
	seen := map[string]bool{}
	for _, d := range doc.Data {
		var m resolvedModel
		switch mode {
		case "litellm":
			m.ID, _ = d["model_name"].(string)
			info, _ := d["model_info"].(map[string]any)
			m.ContextWindow = intOf(info["max_input_tokens"])
			if m.ContextWindow == 0 {
				m.ContextWindow = intOf(info["max_tokens"])
			}
			m.MaxTokens = intOf(info["max_output_tokens"])
			if b, ok := info["supports_reasoning"].(bool); ok && b {
				m.Reasoning = &b
			}
			// Settings an admin keeps with the model in LiteLLM's config:
			// model_info: {agentctl: {name: ..., pi: {...}, opencode: {...}}}
			if ac, ok := info["agentctl"].(map[string]any); ok {
				m.Name, _ = ac["name"].(string)
				for k, v := range ac {
					if vm, ok := v.(map[string]any); ok {
						if m.Harness == nil {
							m.Harness = map[string]map[string]any{}
						}
						m.Harness[k] = vm
					}
				}
			}
		default:
			m.ID, _ = d["id"].(string)
		}
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out, nil
}

func intOf(v any) int {
	if f, ok := v.(float64); ok && f > 0 && f < 1<<31 {
		return int(f)
	}
	return 0
}

// deepMerge merges src into a copy of dst; src wins, maps merge.
func deepMerge(dst, src map[string]any) map[string]any {
	out := make(map[string]any, len(dst)+len(src))
	for k, v := range dst {
		out[k] = v
	}
	for k, v := range src {
		if sv, ok := v.(map[string]any); ok {
			if dv, ok := out[k].(map[string]any); ok {
				out[k] = deepMerge(dv, sv)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func childMap(doc map[string]any, key string) map[string]any {
	m, ok := doc[key].(map[string]any)
	if !ok {
		m = map[string]any{}
		doc[key] = m
	}
	return m
}

func secretPath(name string) string {
	return "~/" + profile.SecretsDir + "/" + name
}

func modelName(m resolvedModel) string {
	if m.Name != "" {
		return m.Name
	}
	return m.ID
}

// renderPi writes pi's ~/.pi/agent/models.json: one entry per provider
// under "providers", its key read with pi's "!command" form.
func renderPi(doc map[string]any, providers []resolvedProvider) map[string]any {
	for _, p := range providers {
		extra := p.Harness["pi"]
		doc = deepMerge(doc, extra.Config)
		ps := childMap(doc, "providers")
		entry := map[string]any{"baseUrl": p.BaseURL, "api": "openai-completions"}
		if p.APIKeySecret != "" {
			entry["apiKey"] = "!cat " + secretPath(p.APIKeySecret)
		}
		var models []any
		for _, m := range p.Models {
			me := map[string]any{"id": m.ID, "name": modelName(m)}
			if m.Reasoning != nil {
				me["reasoning"] = *m.Reasoning
			}
			if m.ContextWindow > 0 {
				me["contextWindow"] = m.ContextWindow
			}
			if m.MaxTokens > 0 {
				me["maxTokens"] = m.MaxTokens
			}
			me = deepMerge(deepMerge(me, extra.Model), m.Harness["pi"])
			models = append(models, me)
		}
		entry["models"] = models
		ps[p.ID] = deepMerge(entry, extra.Provider)
	}
	return doc
}

// renderOpencode writes opencode's ~/.config/opencode/opencode.json: a
// custom provider through its bundled @ai-sdk/openai-compatible, its key
// read with opencode's {file:...} substitution.
func renderOpencode(doc map[string]any, providers []resolvedProvider) map[string]any {
	if _, ok := doc["$schema"]; !ok {
		doc["$schema"] = "https://opencode.ai/config.json"
	}
	for _, p := range providers {
		extra := p.Harness["opencode"]
		doc = deepMerge(doc, extra.Config)
		ps := childMap(doc, "provider")
		options := map[string]any{"baseURL": p.BaseURL}
		if p.APIKeySecret != "" {
			options["apiKey"] = "{file:" + secretPath(p.APIKeySecret) + "}"
		}
		models := map[string]any{}
		for _, m := range p.Models {
			me := map[string]any{"name": modelName(m)}
			if m.ContextWindow > 0 && m.MaxTokens > 0 {
				me["limit"] = map[string]any{"context": m.ContextWindow, "output": m.MaxTokens}
			}
			if m.Reasoning != nil {
				me["reasoning"] = *m.Reasoning
			}
			models[m.ID] = deepMerge(deepMerge(me, extra.Model), m.Harness["opencode"])
		}
		entry := map[string]any{
			"npm":     "@ai-sdk/openai-compatible",
			"name":    p.DisplayName(),
			"options": options,
			"models":  models,
		}
		ps[p.ID] = deepMerge(entry, extra.Provider)
	}
	return doc
}

// renderNeutral is agentctl's own list, rewritten whole.
func renderNeutral(providers []resolvedProvider) map[string]any {
	var ps []any
	for _, p := range providers {
		var ms []any
		for _, m := range p.Models {
			me := map[string]any{"id": m.ID, "name": modelName(m)}
			if m.ContextWindow > 0 {
				me["contextWindow"] = m.ContextWindow
			}
			if m.MaxTokens > 0 {
				me["maxTokens"] = m.MaxTokens
			}
			if m.Reasoning != nil {
				me["reasoning"] = *m.Reasoning
			}
			ms = append(ms, me)
		}
		pe := map[string]any{"id": p.ID, "name": p.DisplayName(), "baseUrl": p.BaseURL, "api": "openai-completions", "models": ms}
		if p.APIKeySecret != "" {
			pe["apiKeyFile"] = secretPath(p.APIKeySecret)
		}
		ps = append(ps, pe)
	}
	return map[string]any{"schemaVersion": 1, "providers": ps}
}

type syncProvider struct {
	ID         string   `json:"id"`
	BaseURL    string   `json:"baseUrl"`
	Discover   string   `json:"discover"`
	Discovered bool     `json:"discovered"`
	Note       string   `json:"note,omitempty"`
	Models     []string `json:"models"`
}

type syncFile struct {
	Path    string `json:"path"`
	Harness string `json:"harness,omitempty"`
	Written bool   `json:"written"`
	Note    string `json:"note,omitempty"`
}

type syncResult struct {
	SchemaVersion int            `json:"schemaVersion"`
	Sandbox       string         `json:"sandbox"`
	Providers     []syncProvider `json:"providers"`
	Files         []syncFile     `json:"files"`
}

// syncModels discovers each provider's models and writes the harnesses'
// configuration in the running sandbox.
func syncModels(ctx context.Context, p provider.Provider, name string, rec sandboxRecord) syncResult {
	res := syncResult{SchemaVersion: 1, Sandbox: name, Providers: []syncProvider{}, Files: []syncFile{}}
	var providers []resolvedProvider
	for _, mp := range rec.ModelProviders {
		rp := discover(ctx, p, name, mp)
		sp := syncProvider{ID: mp.ID, BaseURL: mp.BaseURL, Discover: mp.DiscoverMode(), Discovered: rp.Discovered, Note: rp.Note, Models: []string{}}
		for _, m := range rp.Models {
			sp.Models = append(sp.Models, m.ID)
		}
		res.Providers = append(res.Providers, sp)
		// A provider with no models would leave a harness with an empty
		// list to choose from; it's written once some are known.
		if len(rp.Models) > 0 {
			providers = append(providers, rp)
		}
	}
	if len(providers) == 0 {
		return res
	}
	for _, h := range harnesses {
		if rec.Agents != nil && !slices.Contains(*rec.Agents, h.Name) {
			continue
		}
		f := syncFile{Path: h.Path, Harness: h.Name}
		doc := map[string]any{}
		out, code, _, err := guestRun(ctx, p, name, "", "sh", "-c", readFileScript, "agentctl", h.Path)
		switch {
		case err != nil:
			f.Note = err.Error()
		case code == 0 && strings.TrimSpace(out) != "":
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				// Never clobber a file we can't read back, e.g. one with
				// comments (JSONC).
				f.Note = "left alone: it isn't plain JSON (comments?); add the provider by hand, or move the file away and sync again"
			}
		}
		if f.Note == "" {
			f.Note, f.Written = writeGuestJSON(ctx, p, name, h.Path, h.Render(doc, providers))
		}
		res.Files = append(res.Files, f)
	}
	f := syncFile{Path: neutralModelsPath}
	f.Note, f.Written = writeGuestJSON(ctx, p, name, neutralModelsPath, renderNeutral(providers))
	res.Files = append(res.Files, f)
	return res
}

func writeGuestJSON(ctx context.Context, p provider.Provider, name, path string, doc map[string]any) (string, bool) {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err.Error(), false
	}
	_, code, stderr, err := guestRun(ctx, p, name, string(data)+"\n", "sh", "-c", overwriteFileScript, "agentctl", path, "644")
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d: %s", code, stderr)
	}
	if err != nil {
		return err.Error(), false
	}
	return "", true
}

func renderSync(w io.Writer, res syncResult) {
	for _, p := range res.Providers {
		if len(p.Models) > 0 {
			how := "from the profile"
			if p.Discovered {
				how = "from " + p.BaseURL
			}
			fmt.Fprintf(w, "agentctl: models: %s: %d model(s) %s: %s\n", p.ID, len(p.Models), how, strings.Join(p.Models, ", "))
		} else {
			fmt.Fprintf(w, "agentctl: models: %s: no models yet\n", p.ID)
		}
		if p.Note != "" {
			fmt.Fprintf(w, "agentctl: models: %s: %s\n", p.ID, p.Note)
		}
	}
	for _, f := range res.Files {
		who := ""
		if f.Harness != "" {
			who = " (" + f.Harness + ")"
		}
		if f.Written {
			fmt.Fprintf(w, "agentctl: models: wrote ~/%s%s\n", f.Path, who)
		} else {
			fmt.Fprintf(w, "agentctl: models: ~/%s%s: %s\n", f.Path, who, f.Note)
		}
	}
}

// autoSyncModels runs a sync when the sandbox has model providers, for
// start and `secret set`; it only reports.
func autoSyncModels(ctx context.Context, w io.Writer, p provider.Provider, name string) {
	rec, err := loadRecord(name)
	if err != nil || len(rec.ModelProviders) == 0 {
		return
	}
	renderSync(w, syncModels(ctx, p, name, rec))
}

func newModelsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "models",
		Short: "Configure the sandbox's coding harnesses for its profiles' model endpoints",
		Long: `Write the model configuration of the coding harnesses in a sandbox for
the model endpoints its profiles name (spec.modelProviders), e.g. an
on-premise LiteLLM. The model list is asked from the endpoint itself,
from inside the sandbox with the key set by agentctl secret set, so it
follows what the server offers.

Written, keeping whatever else each file holds:
  pi        ~/.pi/agent/models.json
  opencode  ~/.config/opencode/opencode.json
  (any)     ~/.agentctl/models.json, agentctl's own list for other tools

A harness the profiles don't allow (agents.allowed) is left alone. Runs
by itself at the first start and after agentctl secret set sets a
provider's key; run it again when the endpoint's models change.`,
	}
	sync := &cobra.Command{
		Use:   "sync <sandbox>",
		Short: "Fetch the endpoints' models and write the harnesses' configuration",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			rec, err := loadRecord(name)
			if err != nil {
				return err
			}
			if len(rec.ModelProviders) == 0 {
				return fmt.Errorf("%s's profiles name no model endpoints (spec.modelProviders)", name)
			}
			res := syncModels(cmd.Context(), p, name, rec)
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			renderSync(cmd.OutOrStdout(), res)
			return nil
		},
	}
	cmd.AddCommand(sync)
	return cmd
}
