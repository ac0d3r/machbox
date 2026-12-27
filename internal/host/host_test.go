package host

import (
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/db"
	"github.com/ac0d3r/machbox/internal/guest/macos"
)

func TestGuest(t *testing.T) {
	for _, system := range []string{"", db.GuestMacOS} {
		if g, err := Guest(&db.VM{GuestOS: system}); err != nil || g != (macos.Guest{}) {
			t.Errorf("guest %q = %T, %v; want macOS", system, g, err)
		}
	}
	if _, err := Guest(&db.VM{Name: "b", GuestOS: "plan9"}); err == nil || !strings.Contains(err.Error(), "plan9") {
		t.Errorf("unknown guest: err = %v", err)
	}
}
