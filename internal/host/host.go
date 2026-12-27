// Package host selects the platform this machbox runs on and the guest
// systems it runs there; nothing else outside their own packages names one.
package host

import (
	"fmt"

	"github.com/ac0d3r/machbox/internal/db"
	"github.com/ac0d3r/machbox/internal/guest/macos"
	"github.com/ac0d3r/machbox/internal/platform"
	"github.com/ac0d3r/machbox/internal/platform/vz"
)

// Platform is the host's platform.
var Platform platform.Platform = vz.Platform{}

// Guest returns the system baseline b runs.
func Guest(b *db.VM) (platform.GuestOS, error) {
	switch b.GuestOS {
	case db.GuestMacOS, "": // older records name none
		return macos.Guest{}, nil
	default:
		return nil, fmt.Errorf("baseline %s runs guest system %q, which this machbox does not support", b.Name, b.GuestOS)
	}
}
