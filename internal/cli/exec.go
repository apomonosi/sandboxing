package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/termfilter"
)

func newExecCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exec <name> -- <command...>",
		Short: "Run a one-shot command inside a sandbox instance",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			command := args[1:]
			if command[0] == "--" {
				command = command[1:]
			}
			if len(command) == 0 {
				return fmt.Errorf("exec requires a command after --")
			}

			p, providerName, err := resolveProvider(cmd)
			if err != nil {
				return err
			}
			if err := gateOrBlock(cmd.OutOrStdout(), providerName, p.Capabilities().Get(provider.FeatureExec), forcePartial(cmd)); err != nil {
				return err
			}

			root, _ := cmd.Flags().GetBool("root")
			workdir, err := workdirFlag(cmd)
			if err != nil {
				return err
			}
			tty, err := ttyFlags(cmd)
			if err != nil {
				return err
			}
			execOpts := provider.ExecOptions{
				Command: command,
				Stdin:   cmd.InOrStdin(),
				Stdout:  cmd.OutOrStdout(),
				Stderr:  cmd.ErrOrStderr(),
				Root:    root,
				Workdir: workdir,
				TTY:     tty,
			}
			if handled, err := tryPreviewCtx(cmd, providerName, p, func(ctx context.Context, pv provider.CommandPreviewer) ([]provider.Command, error) {
				return pv.PreviewExec(ctx, name, execOpts)
			}); handled {
				return err
			}

			var notify func(termfilter.Notice)
			if path, _ := cmd.Flags().GetString("notify-file"); path != "" {
				notify = (&fileNotifier{path: path, now: time.Now}).notify
			}
			streams, err := guardTerminal(cmd, tty, notify)
			if err != nil {
				return err
			}
			execOpts.Stdin, execOpts.Stdout, execOpts.Stderr = streams.stdin, streams.stdout, streams.stderr
			exitCode, err := p.Exec(cmd.Context(), name, execOpts)
			streams.close()
			if err != nil {
				return err
			}
			if exitCode != 0 {
				return &ExitError{Code: exitCode, Err: fmt.Errorf("command exited with status %d", exitCode)}
			}
			return nil
		},
	}
	cmd.Flags().SetInterspersed(false)
	addRootFlag(cmd)
	addWorkdirFlag(cmd)
	cmd.Flags().BoolP("tty", "t", false, "always give the command a terminal (default: only when agentctl's own input and output are terminals)")
	cmd.Flags().BoolP("no-tty", "T", false, "never give the command a terminal, so its output arrives byte for byte")
	cmd.Flags().String("notify-file", "", "append the notifications the command's terminal output asks for (bell, OSC 9/99/777, blocked OSC 7501 status) to this host file, one JSON line each; only output that goes to a terminal is read")
	return cmd
}

// ttyFlags turns --tty/--no-tty into a provider.TTYMode.
func ttyFlags(cmd *cobra.Command) (provider.TTYMode, error) {
	force, _ := cmd.Flags().GetBool("tty")
	disable, _ := cmd.Flags().GetBool("no-tty")
	switch {
	case force && disable:
		return provider.TTYAuto, fmt.Errorf("--tty and --no-tty can't be used together")
	case force:
		return provider.TTYForce, nil
	case disable:
		return provider.TTYDisable, nil
	}
	return provider.TTYAuto, nil
}
