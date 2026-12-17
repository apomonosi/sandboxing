package cli

import (
	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/provider"
)

func newDeleteCmd() *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a sandbox instance and wipe its disk",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, providerName, err := resolveProvider(cmd)
			if err != nil {
				return err
			}
			if err := gateOrBlock(cmd.OutOrStdout(), providerName, p.Capabilities().Get(provider.FeatureDelete), forcePartial(cmd)); err != nil {
				return err
			}
			if handled, err := tryPreview(cmd, providerName, p, func(pv provider.CommandPreviewer) []provider.Command {
				return pv.PreviewDelete(args[0], force)
			}); handled {
				return err
			}
			if err := p.Delete(cmd.Context(), args[0], force); err != nil {
				return err
			}
			return removeRecord(args[0])
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "delete even if the instance is running")
	return cmd
}
