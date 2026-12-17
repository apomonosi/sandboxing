package cli

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/apomonosi/sandboxing/internal/profile"
	"github.com/apomonosi/sandboxing/internal/provider"
)

const maxSecretSize = 64 << 10

// setSecretScript writes stdin to ~/.agentctl/secrets/$1, mode 0600, in a
// directory only the sandbox user can read.
const setSecretScript = `set -e
umask 077
mkdir -p "$HOME/.agentctl/secrets"
chmod 700 "$HOME/.agentctl" "$HOME/.agentctl/secrets"
tmp="$HOME/.agentctl/secrets/.$1.tmp.$$"
cat > "$tmp"
mv -f "$tmp" "$HOME/.agentctl/secrets/$1"
`

// listSecretsScript prints the name of each secret that is set (not empty).
const listSecretsScript = `cd "$HOME/.agentctl/secrets" 2>/dev/null || exit 0
for f in *; do [ -f "$f" ] && [ -s "$f" ] && echo "$f"; done
exit 0
`

const deleteSecretScript = `rm -f "$HOME/.agentctl/secrets/$1"`

type secretStatus struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Declared: a profile of the sandbox asks for it.
	Declared bool `json:"declared"`
	// Set: the sandbox has a non-empty value. Absent when the sandbox
	// isn't running and it can't be asked.
	Set *bool `json:"set,omitempty"`
}

type secretListing struct {
	SchemaVersion int            `json:"schemaVersion"`
	Sandbox       string         `json:"sandbox"`
	Running       bool           `json:"running"`
	Secrets       []secretStatus `json:"secrets"`
}

func newSecretCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "Give a sandbox the secrets its profile asks for (API keys, tokens)",
		Long: `Give a sandbox the secrets its profiles declare (spec.secrets), such as an
API key a model provider needs. A profile never carries the value: you give
it here, and agentctl writes it into the running sandbox as
~/.agentctl/secrets/<NAME>, readable only by the sandbox user. The agent's
configuration reads it from there, e.g. pi's
"apiKey": "!cat ~/.agentctl/secrets/LITELLM_API_KEY".

The value is read from stdin, never from the command line, so it doesn't
end up in your shell history or in the process list. Nothing keeps it on
this machine. Anything that runs in the sandbox, the agent included, can
read it: give a sandbox a key of its own that you can revoke.`,
	}

	set := &cobra.Command{
		Use:   "set <sandbox> <NAME>",
		Short: "Set a secret in a running sandbox; the value is read from stdin",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, secret := args[0], args[1]
			if !profile.ValidSecretName(secret) {
				return fmt.Errorf("secret name %q must be upper-case letters, digits and _, starting with a letter", secret)
			}
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			value, err := readSecretValue(cmd, secret)
			if err != nil {
				return err
			}
			var errb bytes.Buffer
			code, err := p.Exec(cmd.Context(), name, provider.ExecOptions{
				Command: []string{"sh", "-c", setSecretScript, "agentctl", secret},
				Stdin:   strings.NewReader(value),
				Stdout:  io.Discard,
				Stderr:  &errb,
				TTY:     provider.TTYDisable,
			})
			if err == nil && code != 0 {
				err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errb.String()))
			}
			if err != nil {
				return fmt.Errorf("writing secret %s into %s: %w", secret, name, err)
			}
			rec, _ := loadRecord(name)
			if !slices.ContainsFunc(rec.Secrets, func(s profile.Secret) bool { return s.Name == secret }) {
				fmt.Fprintf(cmd.ErrOrStderr(), "agentctl: note: %s's profiles don't declare %s; it's set all the same\n", name, secret)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agentctl: set %s in %s (~/%s/%s)\n", secret, name, profile.SecretsDir, secret)
			// A provider's key was just given: fetch its models now.
			if slices.ContainsFunc(rec.ModelProviders, func(m profile.ModelProvider) bool { return m.APIKeySecret == secret }) {
				renderSync(cmd.OutOrStdout(), syncModels(cmd.Context(), p, name, rec))
			}
			return nil
		},
	}

	list := &cobra.Command{
		Use:   "list <sandbox>",
		Short: "List the secrets a sandbox's profiles declare, and which are set (never their values)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			p, _, err := resolveProvider(cmd)
			if err != nil {
				return err
			}
			rec, err := loadRecord(name)
			if err != nil {
				return err
			}
			res := secretListing{SchemaVersion: 1, Sandbox: name, Secrets: []secretStatus{}}
			for _, s := range rec.Secrets {
				res.Secrets = append(res.Secrets, secretStatus{Name: s.Name, Description: s.Description, Declared: true})
			}
			if inst, err := p.Status(cmd.Context(), name); err != nil {
				return err
			} else if inst.Status == provider.StatusRunning {
				res.Running = true
				var out bytes.Buffer
				code, err := p.Exec(cmd.Context(), name, provider.ExecOptions{
					Command: []string{"sh", "-c", listSecretsScript},
					Stdin:   strings.NewReader(""),
					Stdout:  &out,
					Stderr:  io.Discard,
					TTY:     provider.TTYDisable,
				})
				if err == nil && code == 0 {
					set := map[string]bool{}
					for _, l := range strings.Split(out.String(), "\n") {
						if profile.ValidSecretName(strings.TrimSpace(l)) {
							set[strings.TrimSpace(l)] = true
						}
					}
					for i := range res.Secrets {
						v := set[res.Secrets[i].Name]
						res.Secrets[i].Set = &v
						delete(set, res.Secrets[i].Name)
					}
					for n := range set {
						t := true
						res.Secrets = append(res.Secrets, secretStatus{Name: n, Set: &t})
					}
					slices.SortStableFunc(res.Secrets[len(rec.Secrets):], func(a, b secretStatus) int { return strings.Compare(a.Name, b.Name) })
				}
			}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			if len(res.Secrets) == 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "%s's profiles declare no secrets\n", name)
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "SECRET\tSET\tDESCRIPTION")
			for _, s := range res.Secrets {
				state := "? (sandbox not running)"
				if s.Set != nil {
					state = map[bool]string{true: "yes", false: "NO"}[*s.Set]
				}
				desc := s.Description
				if !s.Declared {
					desc = "(not declared by a profile)"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Name, state, desc)
			}
			return tw.Flush()
		},
	}

	del := &cobra.Command{
		Use:   "delete <sandbox> <NAME>",
		Short: "Remove a secret from a running sandbox",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, secret := args[0], args[1]
			if !profile.ValidSecretName(secret) {
				return fmt.Errorf("secret name %q must be upper-case letters, digits and _, starting with a letter", secret)
			}
			p, err := runningSandbox(cmd, name)
			if err != nil {
				return err
			}
			code, err := p.Exec(cmd.Context(), name, provider.ExecOptions{
				Command: []string{"sh", "-c", deleteSecretScript, "agentctl", secret},
				Stdin:   strings.NewReader(""),
				Stdout:  io.Discard,
				Stderr:  io.Discard,
				TTY:     provider.TTYDisable,
			})
			if err == nil && code != 0 {
				err = fmt.Errorf("exit %d", code)
			}
			if err != nil {
				return fmt.Errorf("removing secret %s from %s: %w", secret, name, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agentctl: removed %s from %s\n", secret, name)
			return nil
		},
	}

	cmd.AddCommand(set, list, del)
	return cmd
}

// runningSandbox resolves the provider and checks name is running: a
// secret is written into the guest, so there must be one to write into.
func runningSandbox(cmd *cobra.Command, name string) (provider.Provider, error) {
	p, _, err := resolveProvider(cmd)
	if err != nil {
		return nil, err
	}
	inst, err := p.Status(cmd.Context(), name)
	if err != nil {
		return nil, err
	}
	if inst.Status != provider.StatusRunning {
		return nil, fmt.Errorf("%s isn't running; start it first (agentctl start %s)", name, name)
	}
	return p, nil
}

// readSecretValue reads a secret from stdin: without echo from a
// terminal, else everything up to EOF. One trailing newline is dropped,
// as `echo` or a here-string adds one.
func readSecretValue(cmd *cobra.Command, secret string) (string, error) {
	in := cmd.InOrStdin()
	var raw []byte
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprintf(cmd.ErrOrStderr(), "Value for %s (not shown): ", secret)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(cmd.ErrOrStderr())
		if err != nil {
			return "", err
		}
		raw = b
	} else {
		b, err := io.ReadAll(io.LimitReader(bufio.NewReader(in), maxSecretSize+1))
		if err != nil {
			return "", err
		}
		raw = b
	}
	if len(raw) > maxSecretSize {
		return "", fmt.Errorf("the value for %s is over %d bytes", secret, maxSecretSize)
	}
	v := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if v == "" {
		return "", fmt.Errorf("no value for %s on stdin", secret)
	}
	return v, nil
}
