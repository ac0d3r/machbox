package baseline

import (
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/platform"
)

func TestCheck(t *testing.T) {
	if err := (&Baseline{Name: "ok", Features: []string{agent.FeatureSIPDisabled}}).Check(); err != nil {
		t.Errorf("usable baseline refused: %v", err)
	}
	if err := (&Baseline{Name: "ok", GuestOS: platform.GuestMacOS, Features: []string{agent.FeatureSIPDisabled}}).Check(); err != nil {
		t.Errorf("usable macOS baseline refused: %v", err)
	}
	// Errors name the baseline: the packages below do not know it.
	for _, tc := range []struct {
		b    Baseline
		want string
	}{
		{Baseline{Name: "sip-on"}, "Full Disk Access"},
		{Baseline{Name: "other", GuestOS: "plan9"}, "plan9"},
	} {
		err := tc.b.Check()
		if err == nil || !strings.Contains(err.Error(), "baseline "+tc.b.Name) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v; want the baseline's name and %q", tc.b.Name, err, tc.want)
		}
	}
}
