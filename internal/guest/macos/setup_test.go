package macos

import (
	"slices"
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/platform"
)

func TestCheckFeatures(t *testing.T) {
	got := checkFeatures(&agent.CheckReport{
		SIPDisabled: true,
		Features:    []string{"autologin", "fda", "brew", "agent", "rosetta"},
	})
	want := []string{"agent", "autologin", "rosetta", "sip-disabled"}
	if !slices.Equal(got, want) {
		t.Errorf("features = %v, want %v", got, want)
	}

	// SIP follows the report, not a stale feature.
	got = checkFeatures(&agent.CheckReport{Features: []string{"sip-disabled"}})
	if !slices.Equal(got, []string{"agent"}) {
		t.Errorf("features = %v, want [agent]", got)
	}
}

func TestSetupAgentOnlyRefused(t *testing.T) {
	if _, err := (Guest{}).Setup(t.Context(), t.TempDir(), platform.SetupAgent); err == nil || !strings.Contains(err.Error(), "VM window") {
		t.Errorf("Setup = %v, want it refused", err)
	}
}
