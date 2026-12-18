package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/apomonosi/sandboxing/internal/provider"
)

func newTabWriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
}

// RenderInstances writes a list of instances as a table or, if
// jsonOutput, as an indented JSON array.
func RenderInstances(w io.Writer, instances []provider.Instance, jsonOutput bool) error {
	if jsonOutput {
		out := make([]instanceJSON, len(instances))
		for i := range instances {
			out[i] = newInstanceJSON(&instances[i])
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	tw := newTabWriter(w)
	fmt.Fprintln(tw, "NAME\tSTATUS\tMODE\tIMAGE\tIPS")
	for _, inst := range instances {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", inst.Name, inst.Status, sandboxMode(inst.Mounts), inst.Image, strings.Join(inst.IPs, ","))
	}
	return tw.Flush()
}

// RenderInstance writes a single instance's detail as a table or JSON.
func RenderInstance(w io.Writer, inst *provider.Instance, jsonOutput bool) error {
	if jsonOutput {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(newInstanceJSON(inst))
	}
	tw := newTabWriter(w)
	fmt.Fprintf(tw, "Name:\t%s\n", inst.Name)
	fmt.Fprintf(tw, "Provider:\t%s\n", inst.Provider)
	fmt.Fprintf(tw, "Status:\t%s\n", inst.Status)
	fmt.Fprintf(tw, "Image:\t%s\n", inst.Image)
	fmt.Fprintf(tw, "Profiles:\t%s\n", strings.Join(inst.Profiles, ","))
	fmt.Fprintf(tw, "IPs:\t%s\n", strings.Join(inst.IPs, ","))
	if !inst.CreatedAt.IsZero() {
		fmt.Fprintf(tw, "Created:\t%s\n", inst.CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
	}
	if inst.Confinement != "" {
		fmt.Fprintf(tw, "Confinement:\t%s\n", inst.Confinement)
	}
	fmt.Fprintf(tw, "Mode:\t%s\n", sandboxMode(inst.Mounts))
	return tw.Flush()
}

// capabilityJSON is the --output=json shape for a capability-gate outcome.
type capabilityJSON struct {
	Status      string `json:"status"`
	Feature     string `json:"feature"`
	Provider    string `json:"provider"`
	Message     string `json:"message"`
	Plan        string `json:"plan,omitempty"`
	TrackingURL string `json:"tracking_url,omitempty"`
}

// RenderCapabilityJSON emits a capability-gate outcome as JSON, for
// scripts/CI to consume instead of parsing the human-readable message.
func RenderCapabilityJSON(w io.Writer, providerName string, cap provider.Capability) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(capabilityJSON{
		Status:      cap.Status.String(),
		Feature:     string(cap.Feature),
		Provider:    providerName,
		Message:     cap.Message,
		Plan:        cap.Plan,
		TrackingURL: cap.TrackingURL,
	})
}

// Sandbox modes, as list, status and create --plan report them.
const (
	// ModeReview: a project is mounted read-only for review (see
	// --mount-review). Other folders may be mounted beside it, writable
	// ones included (scratch space); the mounts list says which.
	ModeReview = "review"
	// ModeLive: no review mount, and at least one host directory is
	// writable from the guest.
	ModeLive = "live"
	// ModeIsolated: no review mount and nothing writable.
	ModeIsolated = "isolated"
)

// sandboxMode says how a sandbox works with the host, which is what
// decides how its work comes out: through review (commits fetched and
// merged) whenever a project is under review, else by writing in place.
// A writable scratch folder beside a review mount doesn't make the
// project live: the project stays read-only, and the folder is listed
// with its access wherever mounts are shown.
func sandboxMode(mounts []provider.Mount) string {
	if _, ok := reviewMount(mounts); ok {
		return ModeReview
	}
	for _, m := range mounts {
		if m.Writable {
			return ModeLive
		}
	}
	return ModeIsolated
}

// instanceJSON is an instance as list and status print it under
// --output json: the provider's fields plus what agentctl derives.
type instanceJSON struct {
	provider.Instance
	Mode string `json:"mode"`
	// ReviewProject is the host project of a review sandbox.
	ReviewProject string `json:"reviewProject,omitempty"`
	// Secrets names the secrets its profiles declare (from the host-side
	// record; whether each is set needs `agentctl secret list`).
	Secrets []string `json:"secrets,omitempty"`
	// Agents, when present, are the only agents its profiles allow.
	Agents *[]string `json:"agents,omitempty"`
	// ModelProviders are the ids of the model endpoints configured for it.
	ModelProviders []string `json:"modelProviders,omitempty"`
}

func newInstanceJSON(inst *provider.Instance) instanceJSON {
	j := instanceJSON{Instance: *inst, Mode: sandboxMode(inst.Mounts)}
	if m, ok := reviewMount(inst.Mounts); ok {
		j.ReviewProject = m.HostPath
	}
	if rec, err := loadRecord(inst.Name); err == nil {
		for _, s := range rec.Secrets {
			j.Secrets = append(j.Secrets, s.Name)
		}
		j.Agents = rec.Agents
		for _, m := range rec.ModelProviders {
			j.ModelProviders = append(j.ModelProviders, m.ID)
		}
	}
	return j
}
