package job

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/platform"
	"github.com/ac0d3r/machbox/internal/plugin"
)

func TestHTTPServices(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.js"), []byte("function handle() { return response('') }"), 0o600); err != nil {
		t.Fatal(err)
	}
	gw, err := platform.ParseNetwork(platform.NetworkGateway)
	if err != nil {
		t.Fatal(err)
	}
	wf := &plugin.Workflow{Name: "w", Network: plugin.Network{HTTP: []*plugin.HTTP{{Host: "a.test", Port: 80, Script: "a.js"}}}}
	services, err := httpServices(context.Background(), dir, wf, gw)
	if err != nil || len(services) != 1 || services[0].Host != "a.test" || services[0].Port != 80 || services[0].Handler == nil {
		t.Errorf("services %+v, error %v", services, err)
	}
	if _, err := httpServices(context.Background(), dir, wf, platform.Network{}); err == nil {
		t.Error("served without a gateway")
	}
	wf.Network.HTTP[0].Script = "none.js"
	if _, err := httpServices(context.Background(), dir, wf, gw); err == nil || !strings.Contains(err.Error(), "none.js") {
		t.Errorf("missing script: %v", err)
	}
}
