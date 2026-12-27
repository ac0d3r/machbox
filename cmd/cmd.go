// Package cmd is the machbox command line.
package cmd

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/ac0d3r/machbox/internal/assets"
	"github.com/ac0d3r/machbox/internal/logger"

	"github.com/spf13/cobra"
)

func NewRootCommand(version string) *cobra.Command {
	var log logger.Config
	cmd := &cobra.Command{
		Use:           "machbox",
		Short:         "Run plugin workflows in macOS sandboxes for automated analysis and research",
		Version:       version,
		SilenceErrors: true,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},

		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if err := logger.Init(log); err != nil {
				return err
			}
			return assets.Init()
		},
	}
	cmd.SetVersionTemplate("{{.Name}} version {{.Version}}\n")
	cmd.PersistentFlags().StringVar(&log.Level, "log-level", "info", "log level: debug, info, warn, error")
	cmd.PersistentFlags().BoolVar(&log.JSON, "log-json", false, "log as JSON (logs go to stderr)")

	cmd.AddCommand(
		newVMCommand(),
		newPluginCommand(),
		newRunCommand(),
		newJobCommand(),
	)

	return cmd
}

// interruptible returns cmd's context, cancelled by Ctrl-C, SIGTERM or the
// terminal closing, for a command that then has something to clean up.
func interruptible(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// Execute creates the root command and runs it.
func Execute(version string) error {
	return NewRootCommand(version).Execute()
}
