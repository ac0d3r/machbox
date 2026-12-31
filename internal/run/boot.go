package run

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/gateway"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/sirupsen/logrus"
)

const bootTimeout = 15 * time.Minute

// BootOptions configures a run's VM.
type BootOptions struct {
	Network platform.Network
	// Capture, if not empty, is where the gateway writes its pcap.
	Capture string
	// Egress is the gateway's policy; "" is gateway.EgressNone.
	Egress gateway.Egress
	// Proxies are served by a gateway network.
	Proxies []*gateway.Proxy
	// Records are names a gateway network's DNS answers.
	Records []*gateway.Record
	// HTTP are services on a gateway network.
	HTTP []*gateway.HTTPService
	// GUI shows the VM window. Boot must then be called on the main thread.
	GUI bool
}

// Session is a booted guest whose agent is compatible with this host.
type Session struct {
	Client *agent.Client
	// Info is what the guest reported once its agent answered; nobody need
	// be logged in yet.
	Info agent.GuestInfo
	// Features are the baseline's, corrected by what Info tells.
	Features []string

	guest platform.GuestOS
}

// WaitLogin waits until the guest is ready for a job's steps, and returns
// the user its terminal sessions run as. It can take minutes: check first
// whatever Info and Features tell.
func (s *Session) WaitLogin(ctx context.Context) (string, error) {
	return s.guest.WaitSession(ctx, s.Client.Info)
}

// GuestFunc works with a booted guest. ctx is cancelled when the VM stops.
type GuestFunc func(ctx context.Context, s *Session) error

// Boot starts the run's snapshot, waits for a compatible guest agent and
// calls fn. The VM is stopped once fn returns or ctx is cancelled.
func (r *Run) Boot(ctx context.Context, opts BootOptions, fn GuestFunc) error {
	// Main thread is pinned in main(); do not UnlockOSThread.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	network, stopNetwork, err := startNetwork(opts)
	if err != nil {
		return err
	}
	// Boot only returns after the VM has stopped (or the stop timed out).
	defer stopNetwork()

	m, err := r.guest.NewMachine(filepath.Join(r.dir, runSnapshotDir), r.vmOptions(network))
	if err != nil {
		return fmt.Errorf("create vm: %w", err)
	}
	if err := m.Start(); err != nil {
		return fmt.Errorf("start vm: %w", err)
	}
	logrus.Info("VM started")

	// Cancel fn if the VM stops first.
	var stoppedEarly atomic.Bool
	go func() {
		select {
		case <-ctx.Done():
		case <-m.AlreadyShutdown():
			stoppedEarly.Store(true)
			cancel()
		}
	}()

	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer platform.Stop(m)
		runErr = r.withGuest(ctx, m, fn)
	}()

	var graphicErr error
	if opts.GUI {
		// Returns when the window is closed or the VM stops.
		graphicErr = m.ShowGraphic()
		cancel()
	}
	<-done
	logrus.Info("VM stopped")

	if graphicErr != nil && (runErr == nil || errors.Is(runErr, context.Canceled)) {
		return fmt.Errorf("show graphic: %w", graphicErr)
	}
	if stoppedEarly.Load() && errors.Is(runErr, context.Canceled) {
		return fmt.Errorf("VM stopped unexpectedly: %w", runErr)
	}
	return runErr
}

// startNetwork starts the host gateway when opts need one and returns the
// network for the VM configuration. stop closes the gateway, flushing the
// capture; call it once the VM has stopped.
func startNetwork(opts BootOptions) (_ platform.Network, stop func(), err error) {
	n := opts.Network
	if !n.Gateway() {
		return n, func() {}, nil
	}
	gw, err := gateway.Start(gateway.Options{
		Capture: opts.Capture,
		Egress:  opts.Egress,
		Proxies: opts.Proxies,
		Records: opts.Records,
		HTTP:    opts.HTTP,
	})
	if err != nil {
		return n, nil, fmt.Errorf("start network gateway: %w", err)
	}
	n.File = gw.VMFile()
	return n, func() {
		if err := gw.Close(); err != nil {
			logrus.Warnf("close network gateway: %v", err)
		}
	}, nil
}

func (r *Run) withGuest(ctx context.Context, m platform.Machine, fn GuestFunc) error {
	waitCtx, waitCancel := context.WithTimeout(ctx, bootTimeout)
	defer waitCancel()

	client, info, err := agent.WaitReady(waitCtx, m.DialAgent, time.Second)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("timed out after %s waiting for the guest agent", bootTimeout)
		}
		return fmt.Errorf("wait for guest agent: %w", err)
	}

	if err := agent.CompatibleAgent(info.AgentVersion); err != nil {
		return fmt.Errorf("%w; update it: machbox vm setup %s", err, r.Baseline.Name)
	}
	s := &Session{
		Client:   client,
		Info:     info,
		Features: r.guest.LiveFeatures(r.Baseline.Features, info),
		guest:    r.guest,
	}
	agent.LogGuest(s.Info, s.Features)
	return fn(ctx, s)
}
