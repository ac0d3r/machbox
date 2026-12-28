package cmd

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ac0d3r/machbox/internal/baseline"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/spf13/cobra"
)

func newVMCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "vm",
		Short: "Manage VM baselines",
	}
	cmd.AddCommand(
		newVMImportCommand(),
		newVMListCommand(),
		newVMRenameCommand(),
		newVMDuplicateCommand(),
		newVMSetupCommand(),
		newVMRemoveCommand(),
	)
	return cmd
}

func newVMImportCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "import <path> <name>",
		Short: "Import a VirtualBuddy VM or a Linux cloud image as a ready baseline",
		Long: "Makes a baseline from a copy of <path>:\n\n" +
			"  <vm>.vbvm         a VirtualBuddy VM (macOS): opens its window, to run Machbox Setup in\n" +
			"  <image>.img, ...  a Linux cloud image for arm64, raw or qcow2: set up without a window",
		Args:         cobra.ExactArgs(2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := interruptible(cmd)
			defer stop()
			rec, err := baseline.Import(ctx, baseline.ImportOptions{
				Path: args[0],
				Name: args[1],
			})
			if err != nil {
				return err
			}
			return printBaselines(cmd.OutOrStdout(), *rec)
		},
	}
}

func newVMListCommand() *cobra.Command {
	return &cobra.Command{
		Use:          "list",
		Short:        "List imported baselines",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			baselines, err := baseline.List()
			if err != nil {
				return err
			}
			return printBaselines(cmd.OutOrStdout(), baselines...)
		},
	}
}

func newVMRenameCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:          "rename <uuid-or-name>",
		Short:        "Rename a baseline",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			rec, err := baseline.Rename(args[0], name)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", rec.UUID, rec.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "new baseline name")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newVMDuplicateCommand() *cobra.Command {
	return &cobra.Command{
		Use:          "duplicate <uuid-or-name> <new-name>",
		Short:        "Copy a baseline, to configure the copy independently",
		Args:         cobra.ExactArgs(2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			rec, err := baseline.Duplicate(args[0], args[1])
			if err != nil {
				return err
			}
			return printBaselines(cmd.OutOrStdout(), *rec)
		},
	}
}

func newVMSetupCommand() *cobra.Command {
	var agentOnly bool
	cmd := &cobra.Command{
		Use:   "setup <uuid-or-name>",
		Short: "Update the guest agent or change the tools of an imported baseline",
		Long: "Boots the baseline with the current guest agent attached. " +
			"macOS: in the VM window, open MachboxGuest and run Machbox Setup, " +
			"then close the window when checks pass. " +
			"Linux: updates the agent, then opens a terminal in the guest, with network access, " +
			"to install tools; exit it to finish.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := interruptible(cmd)
			defer stop()
			mode := platform.SetupTools
			if agentOnly {
				mode = platform.SetupAgent
			}
			rec, err := baseline.Reconfigure(ctx, args[0], mode)
			if err != nil {
				return err
			}
			return printBaselines(cmd.OutOrStdout(), *rec)
		},
	}
	cmd.Flags().BoolVar(&agentOnly, "agent-only", false, "Linux: update the agent without opening a terminal")
	return cmd
}

func newVMRemoveCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:          "remove <uuid-or-name>",
		Short:        "Remove an imported baseline",
		Aliases:      []string{"rm"},
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			rec, err := baseline.Resolve(args[0])
			if err != nil {
				return err
			}
			question := fmt.Sprintf("Remove baseline %s (%s) and its disk?", rec.Name, rec.UUID)
			if !yes {
				ok, err := confirm(cmd, question)
				if err != nil {
					return err
				}
				if !ok {
					return ErrAborted
				}
			}
			_, err = baseline.Remove(rec.UUID)
			return err
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "remove without asking")
	return cmd
}

// printBaselines prints baselines as a table, the format of vm list.
func printBaselines(out io.Writer, baselines ...baseline.Baseline) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "UUID\tNAME\tOS\tAGENT\tFEATURES\tCREATED")
	for i := range baselines {
		b := &baselines[i]
		features := "-"
		if len(b.Features) > 0 {
			features = strings.Join(b.Features, ",")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			b.UUID, b.Name, formatOS(b.OSName, b.OSVersion, b.OSBuild),
			b.AgentVersion, features, b.CreatedAt.Format(time.RFC3339))
	}
	return w.Flush()
}

func formatOS(name, version, build string) string {
	switch {
	case name != "" && version != "" && build != "":
		return fmt.Sprintf("%s %s (%s)", name, version, build)
	case name != "" && version != "":
		return name + " " + version
	default:
		return name
	}
}
