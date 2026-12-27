package macos

import (
	"context"
	"testing"

	"github.com/ac0d3r/machbox/internal/agent"
)

func consoleUser(name string) func(context.Context) (agent.GuestInfo, error) {
	return func(context.Context) (agent.GuestInfo, error) { return agent.GuestInfo{ConsoleUser: name}, nil }
}

func TestWaitSessionRefusesBadUser(t *testing.T) {
	if user, err := (Guest{}).WaitSession(context.Background(), consoleUser("alice")); err != nil || user != "alice" {
		t.Fatalf("waitSession = %q, %v", user, err)
	}
	if _, err := (Guest{}).WaitSession(context.Background(), consoleUser("x; rm -rf /")); err == nil {
		t.Fatal("accepted a console user that is not a user name")
	}
}
