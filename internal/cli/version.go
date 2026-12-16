package cli

import (
	"fmt"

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

type versionInfo struct {
	Version    string `json:"version"`
	JSONSchema int    `json:"jsonSchema"`
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print agentctl's version (and, with --output json, its JSON schema version)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			info := versionInfo{Version: Version, JSONSchema: JSONSchemaVersion}
			if jsonOutput(cmd) {
				return writeJSON(cmd.OutOrStdout(), info)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agentctl %s (JSON schema %d)\n", info.Version, info.JSONSchema)
			return nil
		},
	}
}
