package macos

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/db"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/sirupsen/logrus"
)

// sessionTimeout bounds the wait for the baseline's automatic login.
const sessionTimeout = 5 * time.Minute

var sessionPoll = 2 * time.Second

// WaitSession waits until a user is logged in at the guest console with
// their desktop up. The agent starts before that; baselines log in
// automatically, so samples get a real GUI session.
func (Platform) WaitSession(ctx context.Context, g platform.Guest) (string, error) {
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

// CheckBaseline fails before boot when the guest could not read the
// share, which every job uses for the plugin's files: with SIP on, TCC keeps
// it from an agent without Full Disk Access.
func (Platform) CheckBaseline(b *db.VM) error {
	if slices.Contains(b.Features, agent.FeatureSIPDisabled) || slices.Contains(b.Features, agent.FeatureFullDiskAccess) {
		return nil
	}
	return fmt.Errorf("baseline %s has SIP on and its agent lacks Full Disk Access, so the guest cannot read the plugin or inputs; "+
		"grant it in Machbox Setup (machbox vm setup %s, see docs/environment-setup.md)", b.Name, b.Name)
}
