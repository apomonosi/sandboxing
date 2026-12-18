package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// suggestedImage is one entry of `image suggest`: an image reference in
// the spelling the active backend takes.
type suggestedImage struct {
	Ref         string `json:"ref"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
	// Source is "agentctl" for the common images below, or the backend's
	// name for an image only the installed backend listed.
	Source string `json:"source"`
}

type imageSuggestions struct {
	SchemaVersion int              `json:"schemaVersion"`
	Provider      string           `json:"provider"`
	Images        []suggestedImage `json:"images"`
	// Note says why the list may be incomplete, e.g. the backend
	// couldn't be asked.
	Note string `json:"note,omitempty"`
}

// commonImages are the images most sandboxes start from, per backend,
// spelled the way that backend takes them. The same distribution is
// written differently: Incus takes a remote image (images:ubuntu/24.04),
// Lima a template (template://ubuntu-24.04). Only references this project
// uses or that the backend ships are listed: the Incus ones are in the
// docs and tests; the Lima ones are templates in Lima's own templates/
// directory, and are dropped when the installed Lima doesn't list them.
// The package manager matters because --package and the default profile's
// tools work with apt, dnf and apk only.
var commonImages = map[string][]suggestedImage{
	"incus": {
		{Ref: "images:ubuntu/26.04", Label: "Ubuntu 26.04 LTS", Description: "apt", Recommended: true},
		{Ref: "images:ubuntu/24.04", Label: "Ubuntu 24.04 LTS", Description: "apt"},
		{Ref: "images:debian/12", Label: "Debian 12", Description: "apt"},
		{Ref: "images:fedora/44", Label: "Fedora 44", Description: "dnf"},
		{Ref: "images:alpine/edge", Label: "Alpine (edge)", Description: "apk; small, musl libc"},
	},
	"lima": {
		{Ref: "template://ubuntu-lts", Label: "Ubuntu LTS", Description: "the latest Ubuntu LTS; Lima's usual choice", Recommended: true},
		{Ref: "template://ubuntu-24.04", Label: "Ubuntu 24.04 LTS", Description: "pinned"},
		{Ref: "template://debian-12", Label: "Debian 12"},
		{Ref: "template://fedora", Label: "Fedora", Description: "the latest release"},
		{Ref: "template://rocky-9", Label: "Rocky Linux 9", Description: "RHEL-compatible"},
		{Ref: "template://almalinux-9", Label: "AlmaLinux 9", Description: "RHEL-compatible"},
		{Ref: "template://alpine", Label: "Alpine", Description: "small, musl libc"},
	},
}

// limaSkip are Lima templates that aren't a Linux distribution to work
// in: other operating systems, container and Kubernetes stacks, and the
// default template. They are left out of "the rest".
var limaSkip = []string{"default", "_default", "docker", "docker-rootful", "podman", "podman-rootful", "k3s", "k0s", "k8s",
	"buildkit", "faasd", "apptainer", "apptainer-rootful", "macos", "windows", "freebsd", "homebrew", "linuxbrew", "experimental", "alpine-iso"}

func skipLimaTemplate(ref string) bool {
	name := strings.TrimPrefix(ref, "template://")
	for _, s := range limaSkip {
		if name == s || strings.HasPrefix(name, s+"-") {
			return true
		}
	}
	return false
}

// suggestImages combines the common images for providerName with what
// the installed backend lists (nil available: it wasn't asked or
// couldn't say). A common image the backend doesn't list is dropped, and
// the backend's other images follow the common ones.
func suggestImages(providerName string, available []string) []suggestedImage {
	out := []suggestedImage{}
	for _, im := range commonImages[providerName] {
		if available != nil && !slices.Contains(available, im.Ref) {
			continue
		}
		im.Source = "agentctl"
		out = append(out, im)
	}
	if available != nil && !slices.ContainsFunc(out, func(im suggestedImage) bool { return im.Recommended }) && len(out) > 0 {
		out[0].Recommended = true
	}
	for _, ref := range available {
		if slices.ContainsFunc(out, func(im suggestedImage) bool { return im.Ref == ref }) {
			continue
		}
		if providerName == "lima" && skipLimaTemplate(ref) {
			continue
		}
		out = append(out, suggestedImage{Ref: ref, Label: strings.TrimPrefix(ref, "template://"), Source: providerName})
	}
	return out
}

func newImageSuggestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "suggest",
		Short: "List common images for the active backend, spelled the way it takes them",
		Long: `List images to create a sandbox from, in the active backend's spelling:
Incus takes remote images (images:ubuntu/24.04), Lima takes templates
(template://ubuntu-lts). For Lima, the list is checked against the
templates the installed Lima ships. Any other reference the backend
accepts works with create --image too.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, providerName, err := resolveProvider(cmd)
			if err != nil {
				return err
			}
			res := imageSuggestions{SchemaVersion: 1, Provider: providerName}
			var available []string
			if l, ok := p.(provider.ImageLister); ok {
				ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
				available, err = l.AvailableImages(ctx)
				cancel()
				if err != nil {
					available = nil
					res.Note = fmt.Sprintf("couldn't ask %s which images it has (%v); these are the common ones", providerName, err)
				}
			}
			res.Images = suggestImages(providerName, available)
			if len(res.Images) == 0 && res.Note == "" {
				res.Note = fmt.Sprintf("agentctl has no suggestions for %s; pass the image reference it takes", providerName)
			}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			if res.Note != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "agentctl: %s\n", res.Note)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "IMAGE\tNAME\tNOTES")
			for _, im := range res.Images {
				notes := im.Description
				if im.Recommended {
					notes = strings.TrimPrefix(notes+"; recommended", "; ")
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\n", im.Ref, im.Label, notes)
			}
			return tw.Flush()
		},
	}
}
