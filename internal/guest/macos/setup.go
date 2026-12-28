package macos

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/assets"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/sirupsen/logrus"
)

// setupTimeout covers the user working through Machbox Setup and whatever
// else they set up: Command Line Tools alone can take most of an hour on a
// slow link.
const setupTimeout = 2 * time.Hour

// checkInterval is how often setup has the agent check the guest.
const checkInterval = 3 * time.Second

const setupHint = "run Machbox Setup from the MachboxGuest volume in the VM window"

// Setup boots the baseline with the guest DMG attached and a GUI, and checks the
// guest until the window is closed. The baseline is ready once a matching
// agent runs with automatic login; it records the features of the last check
// that was ready, so what the user sets up after that counts too. SIP may be
// in either state; plugins that need it disabled say so in their requirements.
// Cancelling ctx stops the VM and fails the setup. The caller holds the
// baseline's exclusive lock until it has saved the result.
func (Guest) Setup(ctx context.Context, dir string, mode platform.SetupMode) (*platform.SetupResult, error) {
	if mode == platform.SetupAgent {
		return nil, errors.New("a macOS baseline's agent is updated in the VM window; run without --agent-only")
	}
	// Main thread is pinned in main(); do not UnlockOSThread.
	interrupted := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	bundle, err := LoadBundle(dir)
	if err != nil {
		return nil, fmt.Errorf("load baseline bundle: %w", err)
	}

	guestDMG, err := assets.GuestDMG()
	if err != nil {
		return nil, err
	}

	m, err := newMachine(bundle, platform.VMOptions{
		Disks:   []platform.StorageDisk{{Path: guestDMG, ReadOnly: true}},
		Network: platform.Network{Enable: true, Mode: platform.NetworkNAT},
	})
	if err != nil {
		return nil, fmt.Errorf("create vm: %w", err)
	}
	if err := m.Start(); err != nil {
		return nil, fmt.Errorf("start vm: %w", err)
	}
	logrus.Info("VM started successfully")
	// ShowGraphic below returns once the VM stops.
	defer context.AfterFunc(interrupted, func() { platform.Stop(m) })()

	type outcome struct {
		res *platform.SetupResult
		err error
	}
	done := make(chan outcome, 1)

	waitCtx, waitCancel := context.WithTimeout(ctx, setupTimeout)
	defer waitCancel()

	go func() {
		// Let StartGraphicApplication settle before the first Connect.
		select {
		case <-waitCtx.Done():
			done <- outcome{err: waitCtx.Err()}
			return
		case <-time.After(2 * time.Second):
		}

		res, err := watchGuest(waitCtx, m, func() {
			logrus.Info("setup checks passed — close the VM window to finish")
		})
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf(
					"timed out after %s waiting for guest setup with agent %q; %s",
					setupTimeout, agent.AgentVersion, setupHint)
			}
			if !errors.Is(err, context.Canceled) { // the window is still open
				logrus.Errorf("setup checks failed: %v — close the VM window to abort", err)
			}
			done <- outcome{err: err}
			return
		}
		done <- outcome{res: res}
	}()

	logrus.Infof("showing GUI (%dx%d); %s", displayWidth, displayHeight, setupHint)
	logrus.Infof("waiting for guest setup with agent version %q…", agent.AgentVersion)
	graphicErr := m.ShowGraphic()
	cancel()
	// Before Import's cleanup removes the baseline's files on failure.
	platform.Stop(m)

	r := <-done
	if err := interrupted.Err(); err != nil {
		return nil, err
	}
	if graphicErr != nil && r.err == nil {
		return nil, fmt.Errorf("show graphic: %w", graphicErr)
	}
	return r.res, r.err
}

// watchGuest checks the guest until ctx ends and returns the last result
// that was ready; an error if none was. ready is called the first time one is.
func watchGuest(ctx context.Context, m platform.Machine, ready func()) (*platform.SetupResult, error) {
	c := agent.NewClient(m.DialAgent)
	var latest *platform.SetupResult
	lastWaiting, lastFeatures := "", ""
	for {
		res, waiting, err := pollGuest(ctx, c)
		switch {
		case err != nil:
			// The agent restarts while Machbox Setup updates it.
			logrus.Debugf("guest not ready: %v", err)
		case waiting != "":
			latest = nil
			if waiting != lastWaiting {
				logrus.Infof("guest not ready: %s", waiting)
			}
		default:
			// Again whenever an optional item is set up meanwhile.
			if f := strings.Join(res.Features, ","); lastWaiting != "ready" || f != lastFeatures {
				agent.LogGuest(res.Info, res.Features)
				lastFeatures = f
			}
			if lastWaiting != "ready" {
				ready()
			}
			latest = &res
			waiting = "ready"
		}
		if err == nil {
			lastWaiting = waiting
		}
		select {
		case <-ctx.Done():
			if latest != nil {
				return latest, nil
			}
			return nil, ctx.Err()
		case <-time.After(checkInterval):
		}
	}
}

// pollGuest returns the guest's setup result, and what it is still waiting
// for: "" once it has a matching agent and automatic login.
func pollGuest(ctx context.Context, c *agent.Client) (platform.SetupResult, string, error) {
	var res platform.SetupResult
	info, err := c.Info(ctx)
	if err != nil {
		return res, "", err
	}
	if info.OSName == "" {
		info.OSName = "macOS"
	}
	res.Info = info
	if err := agent.CompatibleAgent(info.AgentVersion); err != nil {
		return res, fmt.Sprintf("%v; %s", err, setupHint), nil
	}
	report, err := c.Check(ctx)
	if err != nil {
		return res, "", err
	}
	res.Features = checkFeatures(&report)
	if report.AutoLoginUser == "" {
		return res, "automatic login is off; " + setupHint, nil
	}
	return res, "", nil
}

// checkFeatures returns the baseline features a check found, the agent
// included: it ran the check.
func checkFeatures(r *agent.CheckReport) []string {
	features := []string{agent.FeatureAgent}
	for _, f := range r.Features {
		if agent.KnownFeature(f) && !slices.Contains(features, f) {
			features = append(features, f)
		}
	}
	return agent.WithSIP(features, r.SIPDisabled)
}
