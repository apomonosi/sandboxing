package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider/fake"
)

func TestSuggestImages_Spelling(t *testing.T) {
	for _, im := range suggestImages("incus", nil) {
		if !strings.HasPrefix(im.Ref, "images:") {
			t.Errorf("incus suggestion %q isn't an Incus remote image", im.Ref)
		}
	}
	for _, im := range suggestImages("lima", nil) {
		if err := validateImageRef("lima", im.Ref); err != nil {
			t.Errorf("lima suggestion %q is refused by create: %v", im.Ref, err)
		}
	}
	if got := suggestImages("hyperv", nil); len(got) != 0 {
		t.Errorf("hyperv suggestions = %v, want none", got)
	}
}

func TestSuggestImages_CheckedAgainstInstalledLima(t *testing.T) {
	avail := []string{"template://debian-12", "template://docker", "template://fedora", "template://opensuse-leap", "template://macos-15"}
	got := suggestImages("lima", avail)
	var refs []string
	for _, im := range got {
		refs = append(refs, im.Ref+"/"+im.Source)
	}
	want := "template://debian-12/agentctl template://fedora/agentctl template://opensuse-leap/lima"
	if strings.Join(refs, " ") != want {
		t.Errorf("suggestions = %v, want %s", refs, want)
	}
	if !got[0].Recommended {
		t.Error("with ubuntu-lts missing, the first common image should be recommended")
	}
}

func TestCLI_ImageSuggest_JSON(t *testing.T) {
	p := fake.New()
	out, err := executeProvider(t, p, "--output", "json", "image", "suggest")
	if err != nil {
		t.Fatalf("image suggest: %v\n%s", err, out)
	}
	var res imageSuggestions
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.SchemaVersion != 1 || res.Provider == "" {
		t.Fatalf("image suggest JSON = %+v (%v)\n%s", res, err, out)
	}
}
