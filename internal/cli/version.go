package cli

import (
	"fmt"
	"runtime/debug"

	"github.com/spf13/cobra"
)

// Version is agentctl's version, set at build time with
// -ldflags "-X github.com/apomonosi/sandboxing/internal/cli.Version=...".
var Version = "dev"

// JSONSchemaVersion is the version of agentctl's --output json documents
// as a whole: list, status, create --plan, changes list. It goes up when
// a field changes meaning or goes away; adding a field doesn't change it.
// The VS Code extension checks it before reading anything else.
const JSONSchemaVersion = 1

// Features names what this agentctl can do that it couldn't always: the
// VS Code extension checks for those it uses and says which are missing,
// so an agentctl older than the extension is caught at start rather than
// by a command failing later. Add a name when the CLI gains something the
// extension starts to use; never rename or remove one.
var Features = []string{
	"network",          // network show, allow, revoke
	"allow-lan-host",   // create and network allow --allow-lan-host
	"image-suggest",    // image suggest
	"secrets",          // secret list, set
	"models-sync",      // models sync
	"files",            // files ls, stat, cat, write, grep
	"files-home",       // files ls, write, grep take ~ and ~/...
	"exec-notify-file", // exec --notify-file
}

type versionInfo struct {
	Version    string `json:"version"`
	JSONSchema int    `json:"jsonSchema"`
	// Commit is the git commit the binary was built from, as go build
	// records it, with "+dirty" for uncommitted changes. It tells two
	// "dev" builds apart.
	Commit string `json:"commit,omitempty"`
	// Features is Features: what the extension may rely on.
	Features []string `json:"features"`
}

// buildCommit is the commit go build recorded, or "".
func buildCommit() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev, dirty string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "+dirty"
			}
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if rev == "" {
		return ""
	}
	return rev + dirty
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print agentctl's version (and, with --output json, its JSON schema version)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			info := versionInfo{Version: Version, JSONSchema: JSONSchemaVersion, Commit: buildCommit(), Features: Features}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), info)
			}
			commit := ""
			if info.Commit != "" {
				commit = ", commit " + info.Commit
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agentctl %s (JSON schema %d%s)\n", info.Version, info.JSONSchema, commit)
			return nil
		},
	}
}
