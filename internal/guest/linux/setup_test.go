package linux

import (
	"os"
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/platform"
)

func TestSetupToolsNeedsTerminal(t *testing.T) {
	notATerminal, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = notATerminal
	t.Cleanup(func() { os.Stdin = old; _ = notATerminal.Close() })
	_, err = Guest{}.Setup(t.Context(), t.TempDir(), platform.SetupTools)
	if err == nil || !strings.Contains(err.Error(), "--agent-only") {
		t.Errorf("Setup = %v, want a hint at --agent-only", err)
	}
}
