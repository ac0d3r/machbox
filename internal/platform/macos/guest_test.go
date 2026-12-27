package macos

import (
	"context"
	"testing"

	"github.com/ac0d3r/machbox/internal/agent"
)

type infoGuest agent.GuestInfo

func (g infoGuest) Info(context.Context) (agent.GuestInfo, error) { return agent.GuestInfo(g), nil }

func TestWaitSessionRefusesBadUser(t *testing.T) {
	if user, err := (Platform{}).WaitSession(context.Background(), infoGuest{ConsoleUser: "alice"}); err != nil || user != "alice" {
		t.Fatalf("waitSession = %q, %v", user, err)
	}
	if _, err := (Platform{}).WaitSession(context.Background(), infoGuest{ConsoleUser: "x; rm -rf /"}); err == nil {
		t.Fatal("accepted a console user that is not a user name")
	}
}
