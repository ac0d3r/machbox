package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/ac0d3r/machbox/internal/job"
	"github.com/ac0d3r/machbox/internal/plugin"
	"github.com/ac0d3r/machbox/pkg/vm/config"
	"github.com/ac0d3r/machbox/pkg/vm/gateway"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

func newRunCommand() *cobra.Command {
	var (
		opts    job.Options
		network string
		egress  string
		echo    bool
		attach  bool
	)
	cmd := &cobra.Command{
		Use:   "run [flags] <plugin> [<workflow> [inputs...]]",
		Short: "Run a plugin workflow in a disposable VM",
		Long: "Runs a workflow of <plugin>, a directory with plugin.yml or the name of an " +
			"installed plugin, in a fresh snapshot of a baseline. Flags go before <plugin>; everything " +
			"after <workflow> sets the workflow's inputs (--<input> <value> or positional). " +
			"Without <workflow>, lists the plugin's workflows; with --help after it, its inputs.\n\n" +
			"Step logs, outputs and job.json are kept in ~/.machbox/jobs/<id>/, printed when the job ends.\n\n" +
			"With --attach (or the workflow's attach), this terminal is then logged in to the guest as its " +
			"console user, in the workdir, on a terminal the guest agent opens (no guest network needed); " +
			"the VM is discarded when the session ends.",
		Example: "  machbox run --vm sonoma example analyze ./sample.zip\n" +
			"  machbox run --gui --attach testdata/plugins/demo info ./sample\n" +
			"  machbox run testdata/plugins/demo info ./sample",
		Args:         cobra.MinimumNArgs(1),
		SilenceUsage: true,
		RunE: withBaselines(func(cmd *cobra.Command, args []string) error {
			p, err := loadPlugin(args[0])
			if err != nil {
				return err
			}
			if len(args) == 1 {
				printWorkflows(cmd, p)
				return nil
			}
			wf, err := p.Workflow(args[1])
			if err != nil {
				return err
			}

			prefix := fmt.Sprintf("machbox run [flags] %s %s", args[0], args[1])
			inputs, err := wf.ParseArgs(args[2:])
			if errors.Is(err, plugin.ErrHelp) {
				wf.Usage(cmd.OutOrStdout(), prefix)
				return nil
			}
			if err != nil {
				var usage strings.Builder
				wf.Usage(&usage, prefix)
				return fmt.Errorf("%w\n\n%s", err, usage.String())
			}

			// The workflow's egress goes with its network: --network alone
			// takes the default egress.
			fromWorkflow := !cmd.Flags().Changed("network")
			if fromWorkflow {
				network = wf.Network
				if !cmd.Flags().Changed("egress") {
					egress = string(wf.Egress)
				}
			}
			if opts.Boot.Network, err = config.ParseNetwork(network); err != nil {
				return err
			}
			if opts.Boot.Egress, err = plugin.ParseEgress(opts.Boot.Network, egress); err != nil {
				return fmt.Errorf("--egress: %w", err)
			}
			if fromWorkflow && opts.Boot.Network.Enable {
				desc := network
				if opts.Boot.Egress != "" {
					desc += ", egress " + string(opts.Boot.Egress)
				}
				logrus.Infof("workflow %s sets the guest network to %s; --network none turns it off", wf.Name, desc)
			}
			opts.Attach = wf.Attach
			if cmd.Flags().Changed("attach") {
				opts.Attach = plugin.Attach{Enabled: attach, Command: wf.Attach.Command}
			}
			stepless := len(wf.Steps) == 0
			if stepless && !opts.Attach.Enabled {
				return fmt.Errorf("workflow %s has no steps, only its terminal session: run it without --attach=false", wf.Name)
			}
			if opts.Attach.Enabled && (!isTerminal(os.Stdin) || !isTerminal(os.Stdout)) {
				if cmd.Flags().Changed("attach") {
					return errors.New("--attach needs a terminal: stdin and stdout are not one")
				}
				if stepless {
					return fmt.Errorf("workflow %s is a terminal session, but stdin and stdout are not a terminal", wf.Name)
				}
				return fmt.Errorf("workflow %s attaches a terminal session, but stdin and stdout are not a terminal; "+
					"pass --attach=false to run it without one", wf.Name)
			}
			if echo {
				opts.Echo = cmd.ErrOrStderr()
			}

			// SIGHUP too: closing the terminal ends the run cleanly.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			j, err := job.Run(ctx, p, wf, inputs, opts)
			if j != nil {
				fmt.Fprintln(cmd.OutOrStdout(), j.Dir)
			}
			return err
		}),
	}
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().StringVarP(&opts.Baseline, "vm", "m", "",
		"baseline UUID or unique name (default: the only one meeting the workflow's requirements)")
	cmd.Flags().StringVar(&network, "network", "",
		fmt.Sprintf("guest network: none, %s (default: the workflow's network, else none)", strings.Join(config.NetworkModes, ", ")))
	cmd.Flags().StringVar(&egress, "egress", "",
		fmt.Sprintf("with --network %s, what the guest reaches: %s (default: the workflow's egress, else none)",
			config.NetworkGateway, gateway.EgressNames))
	cmd.Flags().BoolVar(&opts.Capture, "pcap", false,
		fmt.Sprintf("save guest traffic to network.pcap in the job directory (needs --network %s)", config.NetworkGateway))
	cmd.Flags().BoolVar(&opts.Boot.GUI, "gui", false, "show the VM window")
	cmd.Flags().BoolVar(&attach, "attach", false,
		"after the steps, log this terminal in to the guest until the session ends (default: the workflow's attach)")
	cmd.Flags().BoolVar(&echo, "show-output", false, "also print step output (always kept in the job's logs)")
	return cmd
}

func printWorkflows(cmd *cobra.Command, p *plugin.Plugin) {
	names := make([]string, 0, len(p.Workflows))
	for name := range p.Workflows {
		names = append(names, name)
	}
	slices.Sort(names)
	fmt.Fprintf(cmd.OutOrStdout(), "Workflows of %s %s:\n", p.Name, p.Version)
	for _, name := range names {
		fmt.Fprintf(cmd.OutOrStdout(), "  %s\n", name)
	}
}

// isTerminal reports whether f is a terminal.
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}
