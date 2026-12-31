package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/ac0d3r/machbox/internal/baseline"
	"github.com/ac0d3r/machbox/internal/gateway"
	"github.com/ac0d3r/machbox/internal/platform"
	"github.com/ac0d3r/machbox/internal/plugin"
	"github.com/ac0d3r/machbox/internal/run"
	"github.com/ac0d3r/machbox/internal/script"

	"github.com/sirupsen/logrus"
)

// Options configures Run.
type Options struct {
	// Baseline is a UUID or unique name. Empty picks the only baseline that
	// meets the workflow's requirements.
	Baseline string
	Boot     run.BootOptions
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
		return nil, fmt.Errorf("--pcap needs --network %s", platform.NetworkGateway)
	}
	if len(wf.Network.Proxies) > 0 {
		pxs, err := proxies(wf, opts.Boot.Network, opts.AllowLocalProxy)
		if err != nil {
			return nil, err
		}
		opts.Boot.Proxies = pxs
	}
	if len(wf.Network.DNS) > 0 {
		if !opts.Boot.Network.Gateway() {
			return nil, fmt.Errorf("workflow %s has dns records, which need --network %s", wf.Name, platform.NetworkGateway)
		}
		for _, d := range wf.Network.DNS {
			opts.Boot.Records = append(opts.Boot.Records, d.Gateway())
		}
	}
	if len(wf.Network.HTTP) > 0 {
		services, err := httpServices(ctx, p.Dir, wf, opts.Boot.Network)
		if err != nil {
			return nil, err
		}
		opts.Boot.HTTP = services
	}
	base, err := pickBaseline(opts.Baseline, wf.Requires)
	if err != nil {
		return nil, err
	}
	if err := base.Check(); err != nil {
		return nil, err
	}
	j, err := New(p, wf, inputs, base)
	if err != nil {
		return nil, err
	}
	j.skipAttach = opts.SkipAttach
	j.gui = opts.Boot.GUI
	logrus.Infof("job %s: %s/%s on baseline %s (%s)", j.ID, p.Name, wf.Name, base.Name, base.UUID)

	err = j.run(ctx, base, opts)
	j.finish(err)
	return j, err
}

func (j *Job) run(ctx context.Context, base *baseline.Baseline, opts Options) error {
	r, err := run.New(base)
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

	return r.Boot(ctx, opts.Boot, func(ctx context.Context, s *run.Session) error {
		info := s.Info
		j.Guest = &info
		j.trySave()
		if err := j.workflow.Requires.Check(base.System(), info.OSVersion, info.BuildVersion, s.Features); err != nil {
			return fmt.Errorf("guest does not meet the workflow's requirements: %w", err)
		}
		user, err := s.WaitLogin(ctx)
		if err != nil {
			return err
		}
		j.Guest.ConsoleUser = user
		j.trySave()
		wd, err := s.Client.SetWorkdir(ctx)
		if err != nil {
			return err
		}
		logrus.Debugf("guest workdir %s, share %s", wd.WorkPath, wd.SharePath)
		return j.execute(ctx, s.Client, wd, opts.Echo)
	})
}

// proxies builds the workflow's proxies, reading their keys from the host
// environment. Without allowLocal, an upstream on the host or its networks
// fails the run here when given by address, or its requests when its name
// resolves there.
func proxies(wf *plugin.Workflow, network platform.Network, allowLocal bool) ([]*gateway.Proxy, error) {
	if !network.Gateway() {
		return nil, fmt.Errorf("workflow %s has proxies, which need --network %s", wf.Name, platform.NetworkGateway)
	}
	var out []*gateway.Proxy
	for _, p := range wf.Network.Proxies {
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

// httpServices builds the workflow's HTTP services, once each script loads:
// a mistake in one shows before the VM starts.
func httpServices(ctx context.Context, dir string, wf *plugin.Workflow, network platform.Network) ([]*gateway.HTTPService, error) {
	if !network.Gateway() {
		return nil, fmt.Errorf("workflow %s has http services, which need --network %s", wf.Name, platform.NetworkGateway)
	}
	var out []*gateway.HTTPService
	for _, h := range wf.Network.HTTP {
		s := script.Script{Dir: dir, Path: h.Script}
		if err := s.Check(ctx); err != nil {
			return nil, fmt.Errorf("workflow %s's http service %s: %w", wf.Name, h.Host, err)
		}
		logrus.Infof("http: %s answers http://%s:%d", h.Script, h.Host, h.Port)
		out = append(out, &gateway.HTTPService{Host: h.Host, Port: h.Port, Handler: s.Handler()})
	}
	return out, nil
}

func pickBaseline(identifier string, req plugin.Requires) (*baseline.Baseline, error) {
	if identifier != "" {
		b, err := baseline.Resolve(identifier)
		if err != nil {
			return nil, err
		}
		if err := req.Check(b.System(), b.OSVersion, b.OSBuild, b.Features); err != nil {
			return nil, fmt.Errorf("baseline %s: %w", b.Name, err)
		}
		return b, nil
	}

	all, err := baseline.List()
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, errors.New("no imported baselines; run: machbox vm import <path> <name>")
	}
	var ok []*baseline.Baseline
	for i := range all {
		if req.Check(all[i].System(), all[i].OSVersion, all[i].OSBuild, all[i].Features) == nil {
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
