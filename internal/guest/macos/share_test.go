package macos

import (
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/agent"
)

// The share always holds the plugin, so access is checked with or without
// file inputs.
func TestCheckShareAccess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features []string
		refused  bool
	}{
		{"SIP on, no access", []string{agent.FeatureAgent}, true},
		{"SIP off", []string{agent.FeatureSIPDisabled}, false},
		{"full disk access", []string{agent.FeatureFullDiskAccess}, false},
	} {
		err := (Guest{}).CheckBaseline(tc.features)
		if (err != nil) != tc.refused {
			t.Errorf("%s: err = %v, refused %v", tc.name, err, tc.refused)
		}
		if err != nil && !strings.Contains(err.Error(), "Full Disk Access") {
			t.Errorf("%s: unhelpful error %q", tc.name, err)
		}
	}
}
