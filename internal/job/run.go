package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/db"
	"github.com/ac0d3r/machbox/internal/plugin"
	"github.com/ac0d3r/machbox/internal/vm"
	"github.com/ac0d3r/machbox/pkg/vm/config"
	"github.com/ac0d3r/machbox/pkg/vm/gateway"

	"github.com/sirupsen/logrus"
)

// sessionTimeout bounds the wait for the baseline's automatic login.
const sessionTimeout = 5 * time.Minute

var sessionPoll = 2 * time.Second

// Options configures Run.
type Options struct {
	// Baseline is a UUID or unique name. Empty picks the only baseline that
	// meets the workflow's requirements.
	Baseline string
	Boot     vm.BootOptions
	// Echo, if not nil, also receives every step's output, with control
	// characters replaced; logs keep the raw bytes.
	Echo io.Writer
	// Capture writes guest traffic to network.pcap in the job directory;
	// only the gateway supports it.
	Capture bool
	// SkipAttach skips the workflow's attach steps (terminal sessions): the
	// caller sets it when stdin or stdout is not a terminal.
	SkipAttach bool
	// AllowLocalProxy lets the workflow's proxies reach the host and its
	// networks (gateway.Proxy.AllowLocal).
	AllowLocalProxy bool
}

// Run executes workflow wf with inputs in a fresh run of a baseline. The
// job is returned once its directory exists, also when it then fails.
func Run(ctx context.Context, p *plugin.Plugin, wf *plugin.Workflow, inputs map[string]string, opts Options) (*Job, error) {
	if opts.Capture && !opts.Boot.Network.Gateway() {
		return nil, fmt.Errorf("--pcap needs --network %s", config.NetworkGateway)
	}
	if len(wf.Proxies) > 0 {
		pxs, err := proxies(wf, opts.Boot.Network, opts.AllowLocalProxy)
		if err != nil {
			return nil, err
		}
		opts.Boot.Proxies = pxs
	}
	baseline, err := pickBaseline(opts.Baseline, wf.Requires)
	if err != nil {
		return nil, err
	}
	if err := checkShareAccess(baseline); err != nil {
		return nil, err
	}
	j, err := New(p, wf, inputs, baseline)
	if err != nil {
		return nil, err
	}
	j.skipAttach = opts.SkipAttach
	j.gui = opts.Boot.GUI
	logrus.Infof("job %s: %s/%s on baseline %s (%s)", j.ID, p.Name, wf.Name, baseline.Name, baseline.UUID)

	err = j.run(ctx, baseline, opts)
	j.finish(err)
	return j, err
}

func (j *Job) run(ctx context.Context, baseline *db.VM, opts Options) error {
	r, err := vm.NewRun(baseline)
	if err != nil {
		return err
	}
	defer func() {
		if err := r.Close(); err != nil {
			logrus.Warnf("%v", err)
		}
	}()
	if err := j.share(r.ShareCopy); err != nil {
		return err
	}
	if opts.Capture {
		opts.Boot.Capture = filepath.Join(j.Dir, captureName)
	}

	return r.Boot(ctx, opts.Boot, func(ctx context.Context, c *agent.Client, info agent.GuestInfo) error {
		j.Guest = &info
		j.trySave()
		// Only SIP can be read live; the rest is the baseline's record.
		live := agent.WithSIP(baseline.Features, info.SIPDisabled)
		if err := j.workflow.Requires.Check(info.OSVersion, live); err != nil {
			return fmt.Errorf("guest does not meet the workflow's requirements: %w", err)
		}
		user, err := waitSession(ctx, c)
		if err != nil {
			return err
		}
		j.Guest.ConsoleUser = user
		j.trySave()
		wd, err := c.SetWorkdir(ctx)
		if err != nil {
			return err
		}
		logrus.Debugf("guest workdir %s, share %s", wd.WorkPath, wd.SharePath)
		return j.execute(ctx, c, wd, opts.Echo)
	})
}

// proxies builds the workflow's proxies, reading their keys from the host
// environment. Without allowLocal, an upstream on the host or its networks
// fails the run here when given by address, or its requests when its name
// resolves there.
func proxies(wf *plugin.Workflow, network config.Network, allowLocal bool) ([]*gateway.Proxy, error) {
	if !network.Gateway() {
		return nil, fmt.Errorf("workflow %s has proxies, which need --network %s", wf.Name, config.NetworkGateway)
	}
	var out []*gateway.Proxy
	for _, p := range wf.Proxies {
		px, err := p.Gateway()
		if err != nil {
			return nil, fmt.Errorf("workflow %s's proxy %s: %w", wf.Name, p.Host, err)
		}
		local := gateway.LocalUpstream(px.Upstream)
		if local && !allowLocal {
			return nil, fmt.Errorf("workflow %s's proxy %s forwards to %s, on the host or its network: "+
				"run with --allow-local-proxy to let the guest reach it", wf.Name, p.Host, px.Upstream)
		}
		px.AllowLocal = allowLocal
		with := ""
		if p.Auth != nil {
			with = " with the key in $" + p.Auth.Env
		}
		if local {
			with += " (local, allowed by --allow-local-proxy)"
		}
		logrus.Infof("proxy: http://%s forwards to %s%s", px.Host, px.Upstream, with)
		out = append(out, px)
	}
	return out, nil
}

// waitSession waits until a user is logged in at the guest console with
// their desktop up. The agent starts before that; baselines log in
// automatically, so samples get a real GUI session.
func waitSession(ctx context.Context, g interface {
	Info(context.Context) (agent.GuestInfo, error)
}) (string, error) {
	waitCtx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()
	logrus.Info("waiting for the guest user session")
	for {
		info, err := g.Info(waitCtx)
		if err == nil && info.ConsoleUser != "" {
			// Steps run as this user, and the guest may lie: refuse anything
			// but a user name.
			if !agent.ValidUserName(info.ConsoleUser) {
				return "", fmt.Errorf("guest console user %q is not a valid user name", info.ConsoleUser)
			}
			logrus.Infof("guest user %s logged in", info.ConsoleUser)
			return info.ConsoleUser, nil
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", fmt.Errorf("no user logged in at the guest console after %s; "+
				"enable automatic login on the baseline (see docs/environment-setup.md)", sessionTimeout)
		case <-time.After(sessionPoll):
		}
	}
}

// checkShareAccess fails before boot when the guest could not read the
// share, which every job uses for the plugin's files: with SIP on, TCC keeps
// it from an agent without Full Disk Access.
func checkShareAccess(b *db.VM) error {
	if slices.Contains(b.Features, agent.FeatureSIPDisabled) || slices.Contains(b.Features, agent.FeatureFullDiskAccess) {
		return nil
	}
	return fmt.Errorf("baseline %s has SIP on and its agent lacks Full Disk Access, so the guest cannot read the plugin or inputs; "+
		"grant it in Machbox Setup (machbox vm setup %s, see docs/environment-setup.md)", b.Name, b.Name)
}

func pickBaseline(identifier string, req plugin.Requires) (*db.VM, error) {
	if identifier != "" {
		b, err := vm.Resolve(identifier)
		if err != nil {
			return nil, err
		}
		if err := req.Check(b.OSVersion, b.Features); err != nil {
			return nil, fmt.Errorf("baseline %s: %w", b.Name, err)
		}
		return b, nil
	}

	all, err := vm.List()
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, errors.New("no imported baselines; run: machbox vm import <path.vbvm> <name>")
	}
	var ok []*db.VM
	for i := range all {
		if req.Check(all[i].OSVersion, all[i].Features) == nil {
			ok = append(ok, &all[i])
		}
	}
	switch len(ok) {
	case 0:
		return nil, fmt.Errorf("no baseline meets the workflow's requirements (%s); see: machbox vm list", req)
	case 1:
		return ok[0], nil
	default:
		return nil, errors.New("several baselines meet the workflow's requirements; choose one with --vm (see: machbox vm list)")
	}
}
