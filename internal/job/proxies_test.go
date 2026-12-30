package job

import (
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/platform"
	"github.com/ac0d3r/machbox/internal/plugin"
)

func TestProxiesLocal(t *testing.T) {
	gw, err := platform.ParseNetwork(platform.NetworkGateway)
	if err != nil {
		t.Fatal(err)
	}
	wf := &plugin.Workflow{Name: "w", Network: plugin.Network{Proxies: []*plugin.Proxy{
		{Host: "vt.machbox.internal", Upstream: "https://www.virustotal.com/api/v3"},
		{Host: "machbox.internal", Upstream: "http://127.0.0.1:11434"},
	}}}
	if _, err := proxies(wf, gw, false); err == nil || !strings.Contains(err.Error(), "--allow-local-proxy") {
		t.Errorf("local upstream without the flag: %v", err)
	}
	pxs, err := proxies(wf, gw, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, px := range pxs {
		if !px.AllowLocal {
			t.Errorf("%s: AllowLocal not set", px.Host)
		}
	}

	wf.Network.Proxies = wf.Network.Proxies[:1]
	pxs, err = proxies(wf, gw, false)
	if err != nil || len(pxs) != 1 || pxs[0].AllowLocal {
		t.Errorf("public upstream: %+v, %v", pxs, err)
	}
}
