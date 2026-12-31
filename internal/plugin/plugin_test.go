package plugin

import (
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ac0d3r/machbox/internal/gateway"
	"github.com/ac0d3r/machbox/internal/platform"
)

const malwareManifest = `
manifest_version: 2
name: malware
version: 0.1.0
requires:
  os: macos
  version: ">=14.0"
  sip: disabled
workflows:
  analyze:
    inputs:
      sample:  { type: file, required: true }
      timeout: { default: 5m }
    steps:
      - id: static
        run: [tools/statictool, -o, "${{ output }}", "${{ inputs.sample }}"]
        output: static.json
      - id: dynamic
        run: [tools/dynamictool, run, -ds, "${{ plugin_dir }}/DTrace/network.d", "--duration=${{ inputs.timeout }}", -o, "${{ output }}", "${{ inputs.sample }}"]
        output: dynamic.jsonl
        timeout: 10m
        continue_on_error: true
      - id: report
        when: always
        run: [tools/report, -o, "${{ output }}", "${{ steps.static.output }}", "${{ steps.dynamic.output }}"]
        output: out/report.json
`

func TestParseManifest(t *testing.T) {
	p, err := Parse([]byte(malwareManifest))
	if err != nil {
		t.Fatal(err)
	}
	wf, err := p.Workflow("analyze")
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{wf.Inputs[0].Name, wf.Inputs[1].Name}; !reflect.DeepEqual(got, []string{"sample", "timeout"}) {
		t.Errorf("input order = %v", got)
	}
	if wf.Inputs[1].Type != InputString {
		t.Errorf("default input type = %q", wf.Inputs[1].Type)
	}
	if wf.Steps[0].When != WhenSuccess || wf.Steps[2].When != WhenAlways {
		t.Errorf("when = %q, %q", wf.Steps[0].When, wf.Steps[2].When)
	}
	if wf.Steps[1].TimeoutOrDefault() != 10*time.Minute || wf.Steps[0].TimeoutOrDefault() != DefaultStepTimeout {
		t.Error("timeouts not decoded")
	}

	args, err := wf.Steps[1].Args(Vars{
		Inputs:    map[string]string{"sample": "/tmp/s/inputs/sample/x.app", "timeout": "5m"},
		PluginDir: "/tmp/s/plugin",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tools/dynamictool", "run", "-ds", "/tmp/s/plugin/DTrace/network.d", "--duration=5m",
		"-o", "dynamic.jsonl", "/tmp/s/inputs/sample/x.app"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %q", args)
	}

	// A value is substituted as is, even one that looks like a template.
	args, err = wf.Steps[1].Args(Vars{Inputs: map[string]string{"sample": "${{ x }}", "timeout": "${{"}})
	if err != nil {
		t.Fatal(err)
	}
	if args[4] != "--duration=${{" || args[7] != "${{ x }}" {
		t.Errorf("args = %q", args)
	}
}

func TestParseManifestErrors(t *testing.T) {
	base := "manifest_version: 2\nname: p\nrequires: {os: macos}\nworkflows:\n  w:\n"
	tests := map[string]string{
		"version":             "manifest_version: 3\nname: p\nworkflows: {w: {steps: [{id: a, run: [x]}]}}",
		"unknown field":       base + "    steps: [{id: a, run: [x], bogus: 1}]",
		"no steps":            base + "    steps: []",
		"nothing to run":      base + "    attach: false",
		"dup id":              base + "    steps: [{id: a, run: [x]}, {id: a, run: [y]}]",
		"empty run":           base + "    steps: [{id: a, run: []}]",
		"bad output":          base + "    steps: [{id: a, run: [x], output: ../x}]",
		"dup output":          base + "    steps: [{id: a, run: [x], output: o}, {id: b, run: [x], output: o}]",
		"bad when":            base + "    steps: [{id: a, run: [x], when: sometimes}]",
		"unknown input":       base + "    steps: [{id: a, run: [x, '${{ inputs.nope }}']}]",
		"later step":          base + "    steps: [{id: a, run: [x, '${{ steps.b.output }}']}, {id: b, run: [x], output: o}]",
		"later status":        base + "    steps: [{id: a, run: [x, '${{ steps.b.status }}']}, {id: b, run: [x]}]",
		"no output":           base + "    steps: [{id: a, run: [x]}, {id: b, run: [x, '${{ steps.a.output }}']}]",
		"own output":          base + "    steps: [{id: a, run: [x, '${{ output }}']}]",
		"unknown var":         base + "    steps: [{id: a, run: [x, '${{ env.HOME }}']}]",
		"malformed":           base + "    steps: [{id: a, run: [x, '${{ inputs.a']}]",
		"file default":        base + "    inputs: {f: {type: file, default: x}}\n    steps: [{id: a, run: [x]}]",
		"unknown input field": base + "    inputs: {f: {description: a, b}}\n    steps: [{id: a, run: [x]}]",
		"bad input type":      base + "    inputs: {f: {type: int}}\n    steps: [{id: a, run: [x]}]",
		"bool default":        base + "    inputs: {f: {type: boolean, default: yes}}\n    steps: [{id: a, run: [x]}]",
		"bool required":       base + "    inputs: {f: {type: boolean, required: true}}\n    steps: [{id: a, run: [x]}]",
		"file values":         base + "    inputs: {f: {type: file, values: [a]}}\n    steps: [{id: a, run: [x]}]",
		"value default":       base + "    inputs: {f: {values: [a, b], default: c}}\n    steps: [{id: a, run: [x]}]",
		"bad constraint":      "manifest_version: 2\nname: p\nrequires: {os: macos, version: '14'}\nworkflows: {w: {steps: [{id: a, run: [x]}]}}",
		"bad env name":        base + "    env: {1BAD: x}\n    steps: [{id: a, run: [x]}]",
		"bad env tmpl":        base + "    steps: [{id: a, run: [x], env: {A: '${{ inputs.nope }}'}}]",
		"dot output":          base + "    steps: [{id: a, run: [x], output: ./.}]",
		"bad sip":             "manifest_version: 2\nname: p\nrequires: {os: macos, sip: off}\nworkflows: {w: {steps: [{id: a, run: [x]}]}}",
		"bad feature":         "manifest_version: 2\nname: p\nrequires: {os: macos, features: [xcode]}\nworkflows: {w: {steps: [{id: a, run: [x]}]}}",
	}
	for name, manifest := range tests {
		if _, err := Parse([]byte(manifest)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestParseArgs(t *testing.T) {
	p, err := Parse([]byte(malwareManifest))
	if err != nil {
		t.Fatal(err)
	}
	wf, _ := p.Workflow("analyze")

	tests := []struct {
		args []string
		want map[string]string
	}{
		{[]string{"x.bin"}, map[string]string{"sample": "x.bin", "timeout": "5m"}},
		{[]string{"x.bin", "--timeout", "1m"}, map[string]string{"sample": "x.bin", "timeout": "1m"}},
		{[]string{"--timeout=1m", "x.bin"}, map[string]string{"sample": "x.bin", "timeout": "1m"}},
		{[]string{"--sample", "x.bin", "2m"}, map[string]string{"sample": "x.bin", "timeout": "2m"}},
		{[]string{"--", "--odd-name"}, map[string]string{"sample": "--odd-name", "timeout": "5m"}},
	}
	for _, tt := range tests {
		got, err := wf.ParseArgs(tt.args)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseArgs(%q) = %v, %v; want %v", tt.args, got, err, tt.want)
		}
	}

	for _, args := range [][]string{{}, {"--nope", "x"}, {"x", "1m", "extra"}, {"x", "--timeout"}, {"--sample", "a", "--sample", "b"}} {
		if _, err := wf.ParseArgs(args); err == nil {
			t.Errorf("ParseArgs(%q) succeeded", args)
		}
	}
	if _, err := wf.ParseArgs([]string{"--help"}); !errors.Is(err, ErrHelp) {
		t.Errorf("--help: %v", err)
	}

	var usage strings.Builder
	wf.Usage(&usage, "machbox run malware analyze")
	if !strings.Contains(usage.String(), "[--sample] <sample> [--timeout <timeout>]") {
		t.Errorf("usage = %s", usage.String())
	}
}

func TestRequires(t *testing.T) {
	r := Requires{OS: platform.GuestMacOS, Version: ">=14.0, <16", SIP: SIPDisabled}
	for v, ok := range map[string]bool{"14.0": true, "14": true, "15.6.1": true, "13.7": false, "16.0": false, "26.1": false} {
		if err := checkVersion("macOS", v, r.Version); (err == nil) != ok {
			t.Errorf("checkVersion(%s) = %v, want ok=%v", v, err, ok)
		}
	}
	sipOff := []string{"sip-disabled"}
	if err := r.Check(platform.GuestMacOS, "15.0", "24A335", sipOff); err != nil {
		t.Error(err)
	}
	if r.Check(platform.GuestMacOS, "15.0", "24A335", nil) == nil {
		t.Error("SIP enabled accepted")
	}
	if (Requires{OS: platform.GuestMacOS, SIP: SIPEnabled}).Check(platform.GuestMacOS, "15.0", "24A335", sipOff) == nil {
		t.Error("SIP disabled accepted for sip: enabled")
	}
	if checkVersion("macOS", "15.0.0", "==15") != nil {
		t.Error("==15 should match 15.0.0")
	}
	if checkVersion("macOS", "", ">=14") == nil {
		t.Error("empty guest version accepted")
	}
	if (Requires{OS: platform.GuestMacOS}).Check(platform.GuestMacOS, "", "", nil) != nil {
		t.Error("empty requirements should accept anything")
	}
	tools := Requires{OS: platform.GuestMacOS, Features: []string{"rosetta", "clt"}}
	if err := tools.Check(platform.GuestMacOS, "15.0", "24A335", []string{"agent", "rosetta", "clt"}); err != nil {
		t.Error(err)
	}
	if err := tools.Check(platform.GuestMacOS, "15.0", "24A335", []string{"rosetta"}); err == nil || !strings.Contains(err.Error(), "lacks clt") {
		t.Errorf("missing clt: err = %v", err)
	}
	if (Requires{OS: platform.GuestMacOS, Features: []string{"sshd"}}).validate() == nil {
		t.Error("unknown feature accepted")
	}
}

func TestWorkflowRequires(t *testing.T) {
	p, err := Parse([]byte(`
manifest_version: 2
name: p
requires: {os: macos, version: ">=14", features: [clt]}
workflows:
  a:
    steps: [{id: s, run: [x]}]
  b:
    requires: {version: "<16", sip: disabled, features: [rosetta, clt]}
    steps: [{id: s, run: [x]}]
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Requires{
		"a": {OS: platform.GuestMacOS, Version: ">=14", Features: []string{"clt"}},
		"b": {OS: platform.GuestMacOS, Version: ">=14, <16", SIP: SIPDisabled, Features: []string{"clt", "rosetta"}},
	}
	for name, w := range want {
		if got := p.Workflows[name].Requires; !reflect.DeepEqual(got, w) {
			t.Errorf("workflow %s requires = %+v, want %+v", name, got, w)
		}
	}
	if !reflect.DeepEqual(p.Requires.Features, []string{"clt"}) {
		t.Errorf("plugin features changed: %v", p.Requires.Features)
	}
}

func TestStepEnviron(t *testing.T) {
	p, err := Parse([]byte(`
manifest_version: 2
name: p
requires: {os: macos}
workflows:
  w:
    inputs: {mode: {default: fast}}
    env: {PATH: /opt/homebrew/bin:/usr/bin:/bin, MODE: "${{ inputs.mode }}"}
    steps:
      - id: a
        run: [python3, tool.py]
        env: {PYTHONPATH: "${{ plugin_dir }}/lib", MODE: slow}
      - id: b
        run: [x]
`))
	if err != nil {
		t.Fatal(err)
	}
	wf, _ := p.Workflow("w")
	vars := Vars{Inputs: map[string]string{"mode": "fast"}, PluginDir: "/s/plugin"}
	env, err := wf.Steps[0].Environ(wf.Env, vars)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"MODE=slow", "PATH=/opt/homebrew/bin:/usr/bin:/bin", "PYTHONPATH=/s/plugin/lib"}
	if !reflect.DeepEqual(env, want) {
		t.Errorf("step a env = %q", env)
	}
	if env, _ := wf.Steps[1].Environ(wf.Env, vars); !reflect.DeepEqual(env, []string{"MODE=fast", "PATH=/opt/homebrew/bin:/usr/bin:/bin"}) {
		t.Errorf("step b env = %q", env)
	}
}

func TestInputTypes(t *testing.T) {
	p, err := Parse([]byte(`
manifest_version: 2
name: p
requires: {os: macos}
workflows:
  w:
    inputs:
      sample:   { type: file, required: true }
      disguise: { type: boolean }
      verbose:  { type: boolean, default: true }
      mode:     { values: [fast, slow], default: fast }
    steps: [{id: a, run: [x]}]
`))
	if err != nil {
		t.Fatal(err)
	}
	wf, _ := p.Workflow("w")

	tests := []struct {
		args []string
		want map[string]string
	}{
		{[]string{"x"}, map[string]string{"sample": "x", "disguise": "false", "verbose": "true", "mode": "fast"}},
		{[]string{"--disguise", "x", "--verbose=false", "--mode", "slow"},
			map[string]string{"sample": "x", "disguise": "true", "verbose": "false", "mode": "slow"}},
		{[]string{"--disguise", "true", "--verbose", "false", "x"},
			map[string]string{"sample": "x", "disguise": "true", "verbose": "false", "mode": "fast"}},
	}
	for _, tt := range tests {
		got, err := wf.ParseArgs(tt.args)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseArgs(%q) = %v, %v; want %v", tt.args, got, err, tt.want)
		}
	}
	for _, args := range [][]string{{"x", "--disguise=on"}, {"x", "--mode", "medium"}, {"x", "true"}} {
		if _, err := wf.ParseArgs(args); err == nil {
			t.Errorf("ParseArgs(%q) succeeded", args)
		}
	}

	var usage strings.Builder
	wf.Usage(&usage, "run")
	for _, s := range []string{"[--disguise]", "string (fast|slow)"} {
		if !strings.Contains(usage.String(), s) {
			t.Errorf("usage lacks %q:\n%s", s, usage.String())
		}
	}
}

func TestWorkflowNetwork(t *testing.T) {
	manifest := func(network string) string {
		return "manifest_version: 2\nname: p\nrequires: {os: macos}\nworkflows:\n  w:\n" + network + "    steps: [{id: a, run: [x]}]\n"
	}
	for in, want := range map[string]struct {
		network string
		egress  gateway.Egress
	}{
		"":                               {"", ""},
		"    network: none\n":            {"", ""},
		"    network: NAT\n":             {"nat", ""},
		"    network: gateway\n":         {"gateway", gateway.EgressNone},
		"    network: {mode: none}\n":    {"", ""},
		"    network: {mode: Gateway}\n": {"gateway", gateway.EgressNone},
		"    network: {mode: gateway, egress: Public}\n": {"gateway", gateway.EgressPublic},
		"    network: {mode: gateway, egress: all}\n":    {"gateway", gateway.EgressAll},
	} {
		p, err := Parse([]byte(manifest(in)))
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if wf := p.Workflows["w"]; wf.Network.Mode != want.network || wf.Network.Egress != want.egress {
			t.Errorf("%q: network %q egress %q, want %q %q", in, wf.Network.Mode, wf.Network.Egress, want.network, want.egress)
		}
	}
	for _, in := range []string{
		"    network: internet\n",
		"    network: gateway-public\n",
		"    network: [gateway]\n",
		"    network: {}\n",
		"    network: {egress: none}\n",
		"    network: {mode: gateway, egress: lan}\n",
		"    network: {mode: nat, egress: public}\n",
		"    network: {mode: gateway, egres: public}\n",
		"    network: gateway\n    egress: public\n", // as in version 1
	} {
		if _, err := Parse([]byte(manifest(in))); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

// Anchors work across the network of several workflows.
func TestNetworkAnchor(t *testing.T) {
	p, err := Parse([]byte(`
manifest_version: 2
name: p
requires: {os: macos}
workflows:
  a:
    network: {mode: gateway, proxies: &px [{host: machbox.internal, upstream: "https://api.example.com"}]}
    steps: [{id: a, run: [x]}]
  b:
    network: {mode: gateway, proxies: *px}
    steps: [{id: a, run: [x]}]
`))
	if err != nil {
		t.Fatal(err)
	}
	if pxs := p.Workflows["b"].Network.Proxies; len(pxs) != 1 || pxs[0].Host != "machbox.internal" {
		t.Errorf("proxies = %+v", pxs)
	}
}

// A manifest for version 1 is told what moved, not of an unknown field.
func TestOldManifest(t *testing.T) {
	_, err := Parse([]byte("manifest_version: 1\nname: p\nrequires: {os: macos}\nworkflows:\n  w:\n" +
		"    network: gateway\n    egress: public\n    steps: [{id: a, run: [x]}]\n"))
	if err == nil || !strings.Contains(err.Error(), "under its network") {
		t.Errorf("err = %v", err)
	}
}

func TestWorkflowProxies(t *testing.T) {
	manifest := func(network string, proxies ...string) string {
		return "manifest_version: 2\nname: p\nrequires: {os: macos}\nworkflows:\n  w:\n    network:\n      mode: " + network +
			"\n      proxies: [" + strings.Join(proxies, ", ") + "]\n    steps: [{id: a, run: [x]}]\n"
	}
	p, err := Parse([]byte(manifest("gateway",
		"{host: machbox.internal, upstream: 'https://api.anthropic.com', auth: {type: anthropic, env: ANTHROPIC_API_KEY}}",
		"{host: gh.machbox.internal, upstream: 'https://api.github.com', auth: {header: Authorization, prefix: 'token ', env: GH_TOKEN}}",
	)))
	if err != nil {
		t.Fatal(err)
	}
	pxs := p.Workflows["w"].Network.Proxies
	if len(pxs) != 2 || pxs[0].Host != "machbox.internal" || *pxs[0].Auth != (Auth{Type: gateway.AuthAnthropic, Env: "ANTHROPIC_API_KEY"}) ||
		pxs[1].Host != "gh.machbox.internal" || *pxs[1].Auth != (Auth{Header: "Authorization", Prefix: "token ", Env: "GH_TOKEN"}) {
		t.Errorf("proxies = %+v %+v", pxs[0], pxs[1])
	}

	px := func(host, rest string) string { return "{host: " + host + ", " + rest + "}" }
	for _, ok := range []string{
		px("machbox.internal", "upstream: 'https://openrouter.ai/api'"),
		px("a-1.machbox.internal", "upstream: 'http://llm.example.com/v1'"), // no key: plain http allowed
		px("machbox.internal", "upstream: 'http://127.0.0.1:4000', auth: {type: openai, env: K}"),
		px("machbox.internal", "upstream: 'http://localhost:4000', auth: {type: gemini, env: K}"),
		px("machbox.internal", "upstream: 'http://[::1]:4000', auth: {header: x-apikey, env: K}"),
		px("machbox.internal", "upstream: 'https://api.example.com', auth: {query: api_key, env: K}"),
	} {
		if _, err := Parse([]byte(manifest("gateway", ok))); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	https := "upstream: 'https://api.example.com'"
	for name, m := range map[string]string{
		"no network":     manifest("none", px("machbox.internal", https)),
		"nat":            manifest("nat", px("machbox.internal", https)),
		"empty":          manifest("gateway", "null"),
		"no host":        manifest("gateway", "{"+https+"}"),
		"other domain":   manifest("gateway", px("api.example.com", https)),
		"suffix":         manifest("gateway", px("evilmachbox.internal", https)),
		"two labels":     manifest("gateway", px("a.b.machbox.internal", https)),
		"upper case":     manifest("gateway", px("VT.machbox.internal", https)),
		"trailing dot":   manifest("gateway", px("machbox.internal.", https)),
		"duplicate host": manifest("gateway", px("vt.machbox.internal", https), px("vt.machbox.internal", https)),
		"no upstream":    manifest("gateway", px("machbox.internal", "auth: {type: openai, env: K}")),
		"relative":       manifest("gateway", px("machbox.internal", "upstream: 'api.openai.com'")),
		"ftp":            manifest("gateway", px("machbox.internal", "upstream: 'ftp://api.openai.com'")),
		"userinfo":       manifest("gateway", px("machbox.internal", "upstream: 'https://u:p@api.openai.com'")),
		"query":          manifest("gateway", px("machbox.internal", "upstream: 'https://api.openai.com/?key=x'")),
		"http with key":  manifest("gateway", px("machbox.internal", "upstream: 'http://api.openai.com', auth: {type: openai, env: K}")),
		"lan with key":   manifest("gateway", px("machbox.internal", "upstream: 'http://192.168.1.10:4000', auth: {type: openai, env: K}")),
		"key not env":    manifest("gateway", px("machbox.internal", https+", auth: {type: openai, env: sk-proj-abc}")),
		"no env":         manifest("gateway", px("machbox.internal", https+", auth: {type: openai}")),
		"no placement":   manifest("gateway", px("machbox.internal", https+", auth: {env: K}")),
		"two placements": manifest("gateway", px("machbox.internal", https+", auth: {type: openai, header: X-Key, env: K}")),
		"unknown type":   manifest("gateway", px("machbox.internal", https+", auth: {type: azure, env: K}")),
		"prefix alone":   manifest("gateway", px("machbox.internal", https+", auth: {type: openai, prefix: 'x ', env: K}")),
		"bad header":     manifest("gateway", px("machbox.internal", https+", auth: {header: 'X Key', env: K}")),
		"host header":    manifest("gateway", px("machbox.internal", https+", auth: {header: host, env: K}")),
		"prefix crlf":    manifest("gateway", px("machbox.internal", https+", auth: {header: X-Key, prefix: \"a\\r\\nB: \", env: K}")),
		"bad query":      manifest("gateway", px("machbox.internal", https+", auth: {query: 'a&b', env: K}")),
		"unknown field":  manifest("gateway", px("machbox.internal", https+", key: K")),
		"ai_proxy": "manifest_version: 2\nname: p\nrequires: {os: macos}\nworkflows:\n  w:\n    network: gateway\n" +
			"    ai_proxy: {upstream: 'https://api.openai.com'}\n    steps: [{id: a, run: [x]}]\n",
	} {
		_, err := Parse([]byte(m))
		if err == nil {
			t.Errorf("%s: parsed without error", name)
		} else if strings.Contains(err.Error(), "sk-proj") {
			t.Errorf("%s: error repeats the key: %v", name, err)
		}
	}
}

func TestWorkflowDNS(t *testing.T) {
	manifest := func(network, dns string) string {
		return "manifest_version: 2\nname: p\nrequires: {os: linux}\nworkflows:\n  w:\n    network:\n      mode: " + network +
			"\n      dns: [" + dns + "]\n    steps: [{id: a, run: [x]}]\n"
	}
	const answers = ", answers: [203.0.113.10, 127.0.0.1]"
	p, err := Parse([]byte(manifest("gateway",
		"{host: a.rebind.test"+answers+"}, {host: '*.rebind.test'"+answers+", rebind: round-robin, ttl: 5}, {host: '*.test', answers: [127.0.0.1, 127.0.0.1], rebind: all}, {host: www.evil.com, answers: [gateway]}")))
	if err != nil {
		t.Fatal(err)
	}
	a, b := netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("127.0.0.1")
	for i, want := range []gateway.Record{
		{Host: "a.rebind.test", Answers: []netip.Addr{a, b}, Rebind: gateway.RebindSequence},
		{Host: "*.rebind.test", Answers: []netip.Addr{a, b}, Rebind: gateway.RebindRoundRobin, TTL: 5},
		{Host: "*.test", Answers: []netip.Addr{b, b}, Rebind: gateway.RebindAll},
		{Host: "www.evil.com", Answers: []netip.Addr{netip.MustParseAddr(gateway.Addr)}, Rebind: gateway.RebindSequence},
	} {
		if got := p.Workflows["w"].Network.DNS[i].Gateway(); !reflect.DeepEqual(*got, want) {
			t.Errorf("dns %d = %+v, want %+v", i, *got, want)
		}
	}

	for name, m := range map[string]string{
		"no network":     manifest("none", "{host: a.test"+answers+"}"),
		"nat":            manifest("nat", "{host: a.test"+answers+"}"),
		"empty":          manifest("gateway", "null"),
		"no host":        manifest("gateway", "{answers: [127.0.0.1]}"),
		"one label":      manifest("gateway", "{host: localhost"+answers+"}"),
		"ip address":     manifest("gateway", "{host: 192.0.2.1"+answers+"}"),
		"every name":     manifest("gateway", "{host: '*'"+answers+"}"),
		"proxies' name":  manifest("gateway", "{host: machbox.internal"+answers+"}"),
		"proxies' zone":  manifest("gateway", "{host: '*.internal'"+answers+"}"),
		"mode":           manifest("gateway", "{host: a.test"+answers+", mode: all}"),
		"upper case":     manifest("gateway", "{host: A.test"+answers+"}"),
		"long name":      manifest("gateway", "{host: "+strings.Repeat("a.", 125)+"test"+answers+"}"),
		"inner wildcard": manifest("gateway", "{host: 'a.*.test'"+answers+"}"),
		"part wildcard":  manifest("gateway", "{host: 'a*.test'"+answers+"}"),
		"twice":          manifest("gateway", "{host: a.test"+answers+"}, {host: a.test"+answers+"}"),
		"no answers":     manifest("gateway", "{host: a.test}"),
		"empty answers":  manifest("gateway", "{host: a.test, answers: []}"),
		"null answer":    manifest("gateway", "{host: a.test, answers: [null]}"),
		"many answers":   manifest("gateway", "{host: a.test, answers: ["+strings.Repeat("127.0.0.1, ", 16)+"]}"),
		"ipv6":           manifest("gateway", "{host: a.test, answers: ['::1']}"),
		"name":           manifest("gateway", "{host: a.test, answers: [localhost]}"),
		"unknown rebind": manifest("gateway", "{host: a.test"+answers+", rebind: fast}"),
		"negative ttl":   manifest("gateway", "{host: a.test"+answers+", ttl: -1}"),
		"large ttl":      manifest("gateway", "{host: a.test"+answers+", ttl: 2147483648}"),
		"unknown field":  manifest("gateway", "{host: a.test"+answers+", hold: 1}"),
	} {
		if _, err := Parse([]byte(m)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestWorkflowHTTP(t *testing.T) {
	manifest := func(network, http string) string {
		return "manifest_version: 2\nname: p\nrequires: {os: linux}\nworkflows:\n  w:\n    network:\n      mode: " + network +
			"\n      dns: [{host: a.x.test, answers: [gateway, 127.0.0.1]}]" +
			"\n      http: [" + http + "]\n    steps: [{id: a, run: [x]}]\n"
	}
	p, err := Parse([]byte(manifest("gateway",
		"{host: a.x.test, script: s/a.js}, {host: a.x.test, port: 8080, script: s/a.js}, {host: '*.x.test', script: b.js}")))
	if err != nil {
		t.Fatal(err)
	}
	n := p.Workflows["w"].Network
	want := []*HTTP{{"a.x.test", 80, "s/a.js"}, {"a.x.test", 8080, "s/a.js"}, {"*.x.test", 80, "b.js"}}
	if !reflect.DeepEqual(n.HTTP, want) {
		t.Errorf("http = %+v", n.HTTP)
	}
	if got := n.DNS[0].Gateway().Answers[0].String(); got != gateway.Addr {
		t.Errorf("answer gateway = %s, want %s", got, gateway.Addr)
	}

	for name, m := range map[string]string{
		"empty":         manifest("gateway", "null"),
		"no host":       manifest("gateway", "{script: a.js}"),
		"proxies' name": manifest("gateway", "{host: machbox.internal, script: a.js}"),
		"no script":     manifest("gateway", "{host: a.test}"),
		"outside":       manifest("gateway", "{host: a.test, script: ../a.js}"),
		"absolute":      manifest("gateway", "{host: a.test, script: /a.js}"),
		"the directory": manifest("gateway", "{host: a.test, script: .}"),
		"dns port":      manifest("gateway", "{host: a.test, port: 53, script: a.js}"),
		"large port":    manifest("gateway", "{host: a.test, port: 65536, script: a.js}"),
		"twice":         manifest("gateway", "{host: a.test, script: a.js}, {host: a.test, port: 80, script: b.js}"),
		"unknown field": manifest("gateway", "{host: a.test, script: a.js, protocol: tcp}"),
		"nat": strings.Replace(manifest("nat", "{host: a.test, script: a.js}"),
			"      dns: [{host: a.x.test, answers: [gateway, 127.0.0.1]}]\n", "", 1),
	} {
		if _, err := Parse([]byte(m)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestProxyGateway(t *testing.T) {
	t.Setenv("MACHBOX_TEST_KEY", "real")
	t.Setenv("MACHBOX_TEST_CTL", "a\nb")
	u := "https://api.example.com/v1"
	for _, tt := range []struct {
		auth *Auth
		want gateway.Auth
	}{
		{nil, gateway.Auth{}},
		{&Auth{Header: "X-Key", Prefix: "k ", Env: "MACHBOX_TEST_KEY"}, gateway.Auth{Key: "real", Header: "X-Key", Prefix: "k "}},
		{&Auth{Query: "apikey", Env: "MACHBOX_TEST_KEY"}, gateway.Auth{Key: "real", Query: "apikey"}},
	} {
		px, err := (&Proxy{Host: "vt.machbox.internal", Upstream: u, Auth: tt.auth}).Gateway()
		if err != nil {
			t.Fatal(err)
		}
		if px.Host != "vt.machbox.internal" || px.Upstream.String() != u || px.Auth != tt.want {
			t.Errorf("%+v: %+v", tt.auth, px)
		}
	}
	preset, _ := gateway.PresetAuth(gateway.AuthAnthropic, "real")
	if px, err := (&Proxy{Host: "machbox.internal", Upstream: u, Auth: &Auth{Type: gateway.AuthAnthropic, Env: "MACHBOX_TEST_KEY"}}).Gateway(); err != nil || px.Auth != preset {
		t.Errorf("anthropic: %+v, %v", px, err)
	}
	for _, env := range []string{"MACHBOX_TEST_UNSET", "MACHBOX_TEST_CTL"} {
		_, err := (&Proxy{Host: "machbox.internal", Upstream: u, Auth: &Auth{Type: gateway.AuthOpenAI, Env: env}}).Gateway()
		if err == nil {
			t.Errorf("%s: no error", env)
		} else if strings.Contains(err.Error(), "a\nb") {
			t.Errorf("%s: error shows the key: %v", env, err)
		}
	}
}

func TestStepAttach(t *testing.T) {
	manifest := func(step string) string {
		return "manifest_version: 2\nname: p\nrequires: {os: macos}\nworkflows:\n  w:\n    steps:\n      - " + step + "\n"
	}
	for in, want := range map[string]Attach{
		"{id: a, run: [x]}":                                           {},
		"{id: a, run: [x], attach: false}":                            {},
		"{id: a, attach: true}":                                       {Enabled: true},
		"{id: a, attach: [claude]}":                                   {Enabled: true, Command: []string{"claude"}},
		"{id: a, attach: [claude, --verbose]}":                        {Enabled: true, Command: []string{"claude", "--verbose"}},
		`{id: a, attach: ["/bin/zsh", "-l"]}`:                         {Enabled: true, Command: []string{"/bin/zsh", "-l"}},
		`{id: a, attach: ["${{ inputs.x }}"]}`:                        {Enabled: true, Command: []string{"${{ inputs.x }}"}},
		"{id: a, attach: true, output: notes.md}":                     {Enabled: true},
		"{id: a, attach: true, when: always}":                         {Enabled: true},
		"{id: a, attach: true, continue_on_error: true, env: {A: b}}": {Enabled: true},
	} {
		m := manifest(in)
		if strings.Contains(in, "inputs.x") {
			m = strings.Replace(m, "  w:\n", "  w:\n    inputs: {x: {}}\n", 1)
		}
		p, err := Parse([]byte(m))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := p.Workflows["w"].Steps[0].Attach; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: attach = %+v, want %+v", in, got, want)
		}
	}

	// A session has no timeout: one given is ignored.
	p, err := Parse([]byte(manifest("{id: a, attach: true, timeout: 1m}")))
	if err != nil {
		t.Fatal(err)
	}
	if st := p.Workflows["w"].Steps[0]; st.Timeout != 0 {
		t.Errorf("attach step timeout = %s, want ignored", st.Timeout)
	}
	if !p.Workflows["w"].Attaches() {
		t.Error("Attaches() = false for an attach step")
	}

	for _, in := range []string{
		"{id: a, attach: claude}", "{id: a, attach: yes}", `{id: a, attach: "true"}`, "{id: a, attach: []}",
		`{id: a, attach: [""]}`, "{id: a, attach: {cmd: x}}", "{id: a, attach: [[x]]}",
		"{id: a, run: [x], attach: true}", "{id: a}", "{id: a, attach: false}",
		`{id: a, attach: ["${{ inputs.nope }}"]}`,
	} {
		if _, err := Parse([]byte(manifest(in))); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
}

// A workflow needs steps.
func TestWorkflowNeedsSteps(t *testing.T) {
	if _, err := Parse([]byte("manifest_version: 2\nname: p\nrequires: {os: macos}\nworkflows:\n  w:\n    steps: []\n")); err == nil {
		t.Error("a workflow without steps accepted")
	}
}

func TestOutputsClash(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"r", "r", true},
		{"r", "./r", true},
		{"r", "r/x", true},
		{"d/x", "d", true},
		{"d/x", "d/y", false},
		{"r", "r.json", false},
		{"", "", false},
	} {
		if got := outputsClash(tt.a, tt.b); got != tt.want {
			t.Errorf("outputsClash(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestRequiredInputEmpty(t *testing.T) {
	wf := &Workflow{Inputs: Inputs{{Name: "sample", Type: InputFile, Required: true}}}
	if _, err := wf.ParseArgs([]string{""}); err == nil {
		t.Error("an empty required input was accepted")
	}
}

func TestRequiresOS(t *testing.T) {
	linux := Requires{OS: platform.GuestLinux}
	if err := linux.Check(platform.GuestLinux, "26.04", "7.0.0-14-generic", nil); err != nil {
		t.Error(err)
	}
	if linux.Check(platform.GuestMacOS, "26.0", "", nil) == nil {
		t.Error("macOS accepted for os: linux")
	}
	if (Requires{OS: platform.GuestMacOS, Version: ">=13"}).Check(platform.GuestLinux, "26.04", "7.0.0-14-generic", nil) == nil {
		t.Error("Linux accepted for a macOS version")
	}
	if _, err := Parse([]byte("manifest_version: 2\nname: p\nworkflows: {a: {steps: [{id: s, run: [x]}]}}\n")); err == nil || !strings.Contains(err.Error(), "os is required") {
		t.Errorf("without os: err = %v", err)
	}
	for _, r := range []string{"{os: plan9}", "{os: linux, sip: disabled}", "{os: linux, version: '>=14'}", "{os: linux, kernel: '6'}"} {
		for _, m := range []string{
			"requires: " + r + "\nworkflows: {a: {steps: [{id: s, run: [x]}]}}\n",
			"requires: {os: linux}\nworkflows: {a: {requires: " + strings.Replace(r, "os: linux, ", "", 1) + ", steps: [{id: s, run: [x]}]}}\n",
		} {
			if _, err := Parse([]byte("manifest_version: 2\nname: p\n" + m)); err == nil {
				t.Errorf("accepted:\n%s", m)
			}
		}
	}
}

func TestRequiresKernel(t *testing.T) {
	p, err := Parse([]byte(`
manifest_version: 2
name: p
requires: {os: linux, kernel: ">=6.8"}
workflows:
  a:
    requires: {kernel: "<7"}
    steps: [{id: s, run: [x]}]
`))
	if err != nil {
		t.Fatal(err)
	}
	r := p.Workflows["a"].Requires
	for release, ok := range map[string]bool{
		"6.8.0-31-generic": true, "6.17": true, "6.12.0+deb13-arm64": true,
		"6.1.0-9-arm64": false, "7.0.0-14-generic": false, "": false, "generic": false,
	} {
		if err := r.Check(platform.GuestLinux, "26.04", release, nil); (err == nil) != ok {
			t.Errorf("Check(kernel %q) = %v, want ok=%v", release, err, ok)
		}
	}
	// The system may also be named by the workflow alone.
	if _, err := Parse([]byte("manifest_version: 2\nname: p\nrequires: {kernel: '>=6'}\nworkflows: {a: {requires: {os: linux}, steps: [{id: s, run: [x]}]}}\n")); err != nil {
		t.Error(err)
	}
	if (Requires{OS: platform.GuestMacOS, Kernel: ">=6"}).validate() == nil {
		t.Error("kernel accepted for macOS")
	}
}
