package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/apomonosi/sandboxing/internal/config"
	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
)

// sandboxRecord is what agentctl keeps on the host about a sandbox that
// the backend has nowhere to put: the files its profiles put into the
// guest (until they are written, at the first start) and the secrets they
// declare. Neither backend records a sandbox's profiles, so this is what
// lets `start` write the files and `secret list` name the secrets. It
// never holds a secret's value.
type sandboxRecord struct {
	Files        []recordFile     `json:"files,omitempty"`
	FilesWritten bool             `json:"filesWritten,omitempty"`
	Secrets      []profile.Secret `json:"secrets,omitempty"`
	// Deny is every host the profiles deny, expanded: `network allow`
	// refuses them for the sandbox's lifetime.
	Deny []string `json:"deny,omitempty"`
	// Agents, when set, are the only agents the profiles allow.
	Agents *[]string `json:"agents,omitempty"`
	// ModelProviders are what `models sync` configures the harnesses for.
	ModelProviders []profile.ModelProvider `json:"modelProviders,omitempty"`
	// PiPackages are the pi packages the profiles ask for, and
	// PiPackagesInstalled those agentctl has installed so far.
	PiPackages          []string `json:"piPackages,omitempty"`
	PiPackagesInstalled []string `json:"piPackagesInstalled,omitempty"`
	// ProtectedPaths are the profiles' own mountPolicy.protectedPaths:
	// review mode's changes commands flag them on top of the built-in
	// ones, whichever --profile they are run with.
	ProtectedPaths []string `json:"protectedPaths,omitempty"`
}

// empty reports whether the record holds nothing worth keeping.
func (r sandboxRecord) empty() bool {
	return len(r.Files) == 0 && len(r.Secrets) == 0 && len(r.Deny) == 0 && r.Agents == nil && len(r.ModelProviders) == 0 && len(r.PiPackages) == 0 && len(r.ProtectedPaths) == 0
}

type recordFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Mode    uint32 `json:"mode"`
}

func recordPath(name string) (string, error) {
	cfg, err := config.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(cfg), "sandboxes", name+".json"), nil
}

// loadRecord returns name's record; a sandbox without one has a zero
// record.
func loadRecord(name string) (sandboxRecord, error) {
	var rec sandboxRecord
	p, err := recordPath(name)
	if err != nil {
		return rec, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return rec, nil
	}
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, fmt.Errorf("reading %s: %w", p, err)
	}
	return rec, nil
}

func saveRecord(name string, rec sandboxRecord) error {
	p, err := recordPath(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func removeRecord(name string) error {
	p, err := recordPath(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// recordFromPolicy is what create saves for a new sandbox.
func recordFromPolicy(policy profile.Policy) (sandboxRecord, error) {
	rec := sandboxRecord{
		Secrets:        policy.EffectiveSecrets(),
		Deny:           policy.Network.DeniedHosts(),
		ModelProviders: policy.ModelProviders,
		PiPackages:     append([]string(nil), policy.Agents.PiPackages...),
		ProtectedPaths: append([]string(nil), policy.MountPolicy.ProtectedPaths...),
	}
	if policy.Agents.Restricted() {
		a := append([]string{}, policy.Agents.Allowed...)
		rec.Agents = &a
	}
	for _, f := range policy.Files {
		p, err := profile.CleanGuestPath(f.Path)
		if err != nil {
			return rec, err
		}
		mode, err := f.FileMode()
		if err != nil {
			return rec, err
		}
		rec.Files = append(rec.Files, recordFile{Path: p, Content: f.Content, Mode: mode})
	}
	return rec, nil
}

// writeFileScript writes stdin to ~/$1 with mode $2, unless something is
// there already: a file the sandbox changed since is kept. Runs as the
// sandbox user, never root, so it can't write outside what that user can.
const writeFileScript = `set -e
f="$HOME/$1"
if [ -s "$f" ] || [ -L "$f" ] || [ -d "$f" ]; then echo kept; exit 0; fi
mkdir -p "$(dirname "$f")"
umask 077
tmp="$f.agentctl-tmp.$$"
cat > "$tmp"
chmod "$2" "$tmp"
mv "$tmp" "$f"
echo written
`

// ensureGuestFiles writes a sandbox's profile files into the running
// guest, once: at the first start (or at create, when it starts the
// sandbox to install an agent). A failure leaves them pending for the
// next start.
func ensureGuestFiles(ctx context.Context, w io.Writer, p provider.Provider, name string) error {
	rec, err := loadRecord(name)
	if err != nil || rec.FilesWritten || (len(rec.Files) == 0 && len(rec.Secrets) == 0 && len(rec.ModelProviders) == 0) {
		return err
	}
	for _, f := range rec.Files {
		var out, errb bytes.Buffer
		code, err := p.Exec(ctx, name, provider.ExecOptions{
			Command: []string{"sh", "-c", writeFileScript, "agentctl", f.Path, fmt.Sprintf("%o", f.Mode)},
			Stdin:   strings.NewReader(f.Content),
			Stdout:  &out,
			Stderr:  &errb,
			TTY:     provider.TTYDisable,
		})
		if err == nil && code != 0 {
			err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errb.String()))
		}
		if err != nil {
			return fmt.Errorf("writing ~/%s from the profile into the sandbox (agentctl tries again at the next start): %w", f.Path, err)
		}
		if strings.TrimSpace(out.String()) == "kept" {
			fmt.Fprintf(w, "agentctl: ~/%s is already in the sandbox; kept it rather than the profile's\n", f.Path)
		} else {
			fmt.Fprintf(w, "agentctl: wrote ~/%s into the sandbox (from the profile)\n", f.Path)
		}
	}
	rec.FilesWritten = true
	if err := saveRecord(name, rec); err != nil {
		return err
	}
	if len(rec.ModelProviders) > 0 {
		renderSync(w, syncModels(ctx, p, name, rec))
	}
	if len(rec.Secrets) > 0 {
		var names []string
		for _, s := range rec.Secrets {
			names = append(names, s.Name)
		}
		fmt.Fprintf(w, "agentctl: the profile needs secret(s) %s: set each with `agentctl secret set %s <NAME>` (the value is read from stdin)\n",
			strings.Join(names, ", "), name)
	}
	return nil
}
