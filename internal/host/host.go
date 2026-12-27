// Package host selects the platform this machbox runs on; nothing else
// outside the platform's own package names one.
package host

import (
	"github.com/ac0d3r/machbox/internal/platform"
	"github.com/ac0d3r/machbox/internal/platform/macos"
)

// Platform is the host's platform.
var Platform platform.Platform = macos.Platform{}
