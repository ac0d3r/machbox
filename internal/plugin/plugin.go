// Package plugin loads machbox plugins: a directory with a plugin.yml
// manifest describing workflows, and the command-line tools those workflows
// run inside the guest.
package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/gateway"
	"github.com/ac0d3r/machbox/internal/platform"

	"gopkg.in/yaml.v3"
)

const (
	// ManifestName is the manifest file at the root of a plugin directory.
	ManifestName = "plugin.yml"
	// ManifestVersion is the plugin contract (manifest schema, template
	// variables, guest layout) this machbox implements.
	ManifestVersion = 2

	// DefaultStepTimeout applies to steps without a timeout.
	DefaultStepTimeout = 10 * time.Minute
)

var (
	identRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Plugin is a loaded and validated plugin.
type Plugin struct {
	// Dir is the plugin directory on the host.
	Dir string `yaml:"-"`

	ManifestVersion int                  `yaml:"manifest_version"`
	Name            string               `yaml:"name"`
	Version         string               `yaml:"version"`
	Requires        Requires             `yaml:"requires"`
	Workflows       map[string]*Workflow `yaml:"workflows"`
}

// Workflow is a named sequence of steps run in one guest.
type Workflow struct {
	Name   string `yaml:"-"`
	Inputs Inputs `yaml:"inputs"`
	// Requires adds to the plugin's; after Parse it holds both.
	Requires Requires `yaml:"requires"`
	// Network is the guest network when machbox run has no --network.
	Network Network `yaml:"network"`
	// Env is set for every step; a step's own env overrides it.
	Env   map[string]string `yaml:"env"`
	Steps []*Step           `yaml:"steps"`
}

// Network is a workflow's guest network. All but Mode need the gateway.
type Network struct {
	// Mode is none (default) or a platform.NetworkModes value,
	// canonicalized by Parse, none to "".
	Mode string `yaml:"mode"`
	// Egress is the gateway's policy, gateway.EgressNone if omitted.
	Egress gateway.Egress `yaml:"egress"`
	// Proxies are served to the guest, each at http://Host.
	Proxies []*Proxy `yaml:"proxies"`
	// DNS are names the gateway answers itself.
	DNS []*DNS `yaml:"dns"`
	// HTTP are services the plugin's scripts answer.
	HTTP []*HTTP `yaml:"http"`
}

// UnmarshalYAML decodes a mode alone, or a mapping. Unlike a yaml.Node's
// Decode, decode still rejects unknown fields and knows every anchor.
func (n *Network) UnmarshalYAML(decode func(any) error) error {
	if decode(&n.Mode) == nil {
		return nil
	}
	type mapping Network
	if err := decode((*mapping)(n)); err != nil {
		return err
	}
	if n.Mode == "" {
		return errors.New("network needs a mode")
	}
	return nil
}

// InputType is the kind of value an input takes.
type InputType string

const (
	// InputString is passed to tools as is.
	InputString InputType = "string"
	// InputFile is a host path; the file or directory is shared read-only
	// with the guest and tools receive its absolute guest path.
	InputFile InputType = "file"
	// InputBoolean is "true" or "false" (default); a bare --name sets it.
	InputBoolean InputType = "boolean"
)

// Input is a workflow parameter.
type Input struct {
	Name     string    `yaml:"-"`
	Type     InputType `yaml:"type"`
	Required bool      `yaml:"required"`
	Default  string    `yaml:"default"`
	// Values, if set, are the only ones a string input accepts.
	Values      []string `yaml:"values"`
	Description string   `yaml:"description"`
}

// check validates a value given for the input.
func (in *Input) check(val string) error {
	switch {
	case in.Type == InputBoolean && val != "true" && val != "false":
		return fmt.Errorf("input %s: %q is not true or false", in.Name, val)
	case len(in.Values) > 0 && val != "" && !slices.Contains(in.Values, val):
		return fmt.Errorf("input %s: %q is not one of %s", in.Name, val, strings.Join(in.Values, ", "))
	}
	return nil
}

// Inputs keeps the declaration order of the inputs mapping; positional
// arguments are assigned in that order.
type Inputs []*Input

// UnmarshalYAML decodes a mapping of input name to Input.
func (in *Inputs) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: inputs must be a mapping", node.Line)
	}
	for i := 0; i < len(node.Content); i += 2 {
		input := &Input{}
		if err := decodeStrict(node.Content[i+1], input); err != nil {
			return fmt.Errorf("line %d: input %s: %w", node.Content[i].Line, node.Content[i].Value, err)
		}
		input.Name = node.Content[i].Value
		*in = append(*in, input)
	}
	return nil
}

// decodeStrict is node.Decode with unknown fields rejected, which a
// custom unmarshaler does not inherit from the outer decoder.
func decodeStrict(node *yaml.Node, v any) error {
	data, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	return dec.Decode(v)
}

// Attach is a step's attach: true (the console user's login shell), a
// command, or false (the default: a run step).
type Attach struct {
	Enabled bool
	// Command runs in the session in a login shell, templates expanded as
	// in run; empty means the login shell itself.
	Command []string
}

// UnmarshalYAML decodes true, false or a command (a list of strings).
func (a *Attach) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		var on bool
		if node.Tag != "!!bool" || node.Decode(&on) != nil {
			return fmt.Errorf("line %d: attach must be true, false or a command such as [%s]", node.Line, node.Value)
		}
		*a = Attach{Enabled: on}
	case yaml.SequenceNode:
		var cmd []string
		if err := node.Decode(&cmd); err != nil {
			return fmt.Errorf("line %d: attach: %w", node.Line, err)
		}
		if len(cmd) == 0 || cmd[0] == "" {
			return fmt.Errorf("line %d: attach: the command is empty", node.Line)
		}
		*a = Attach{Enabled: true, Command: cmd}
	default:
		return fmt.Errorf("line %d: attach must be true, false or a command", node.Line)
	}
	return nil
}

// Proxy forwards the guest's requests for http://Host to an HTTP API,
// adding the key on the host.
type Proxy struct {
	// Host is the name the guest uses: gateway.ProxyDomain or a name in it.
	Host string `yaml:"host"`
	// Upstream is the base URL; request paths are appended.
	Upstream string `yaml:"upstream"`
	// Auth puts the key in; nil passes the guest's own credentials.
	Auth *Auth `yaml:"auth"`
}

// Auth is where a proxy puts the key: a preset Type, a Header (after
// Prefix) or a Query parameter.
type Auth struct {
	Type   gateway.AuthType `yaml:"type"`
	Header string           `yaml:"header"`
	Prefix string           `yaml:"prefix"`
	Query  string           `yaml:"query"`
	// Env names the host variable holding the key.
	Env string `yaml:"env"`
}

var (
	proxyHostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)?` + regexp.QuoteMeta(gateway.ProxyDomain) + `$`)
	// headerRe: an HTTP token, as header names are.
	headerRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")
	queryRe  = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	// reservedHeaders frame or route the request: not for a key.
	reservedHeaders = []string{"Host", "Content-Length", "Content-Type", "Transfer-Encoding", "Connection",
		"Keep-Alive", "Proxy-Connection", "Proxy-Authorization", "Te", "Trailer", "Upgrade"}
)

// upstreamURL parses and checks the upstream.
func (px *Proxy) upstreamURL() (*url.URL, error) {
	u, err := url.Parse(px.Upstream)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Opaque != "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("must be an http or https URL without credentials, query or fragment")
	}
	return u, nil
}

// Gateway returns the proxy the gateway serves, with the key read from
// the host environment.
func (px *Proxy) Gateway() (*gateway.Proxy, error) {
	u, err := px.upstreamURL()
	if err != nil {
		return nil, fmt.Errorf("upstream: %w", err)
	}
	out := &gateway.Proxy{Host: px.Host, Upstream: u}
	a := px.Auth
	if a == nil {
		return out, nil
	}
	key := os.Getenv(a.Env)
	if key == "" {
		return nil, fmt.Errorf("its key is read from $%s, which is not set", a.Env)
	}
	// Not echoed: the key. net/http would refuse it in a header anyway.
	if hasControl(key) {
		return nil, fmt.Errorf("$%s holds control characters", a.Env)
	}
	if a.Type != "" {
		var ok bool
		if out.Auth, ok = gateway.PresetAuth(a.Type, key); !ok {
			return nil, fmt.Errorf("unknown auth type %q", a.Type)
		}
	} else {
		out.Auth = gateway.Auth{Key: key, Header: a.Header, Prefix: a.Prefix, Query: a.Query}
	}
	return out, nil
}

func (px *Proxy) validate() error {
	if !proxyHostRe.MatchString(px.Host) {
		return fmt.Errorf("host %q must be %s or a name in it, in lower case", px.Host, gateway.ProxyDomain)
	}
	u, err := px.upstreamURL()
	if err != nil {
		return fmt.Errorf("upstream %q: %w", px.Upstream, err)
	}
	if px.Auth == nil {
		return nil
	}
	if err := px.Auth.validate(); err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	if u.Scheme != "https" && !isLoopback(u.Hostname()) {
		return errors.New("upstream must be https with auth, unless it is on the host's loopback")
	}
	return nil
}

func (a *Auth) validate() error {
	// Not echoed: it may be the key.
	if !envKeyRe.MatchString(a.Env) {
		return fmt.Errorf("env must name the host environment variable holding the key (matching %s), not the key", envKeyRe)
	}
	set := 0
	for _, s := range []string{string(a.Type), a.Header, a.Query} {
		if s != "" {
			set++
		}
	}
	if set != 1 {
		return errors.New("needs one of type, header or query")
	}
	if a.Prefix != "" && a.Header == "" {
		return errors.New("prefix goes with header")
	}
	switch {
	case a.Type != "":
		if _, ok := gateway.PresetAuth(a.Type, ""); !ok {
			return fmt.Errorf("unknown type %q (%s, %s, %s)", a.Type, gateway.AuthOpenAI, gateway.AuthAnthropic, gateway.AuthGemini)
		}
	case a.Header != "":
		if !headerRe.MatchString(a.Header) {
			return fmt.Errorf("header %q is not a header name", a.Header)
		}
		for _, h := range reservedHeaders {
			if strings.EqualFold(a.Header, h) {
				return fmt.Errorf("header %s cannot hold a key", h)
			}
		}
		if hasControl(a.Prefix) {
			return errors.New("prefix holds control characters")
		}
	case !queryRe.MatchString(a.Query):
		return fmt.Errorf("query %q must match %s", a.Query, queryRe)
	}
	return nil
}

// DNS is what a name resolves to. Its fields are gateway.Record's.
type DNS struct {
	// Host is a name, or *.<name> for every name below that one.
	Host string `yaml:"host"`
	// Answers are IPv4 addresses; one may come more than once.
	Answers Answers `yaml:"answers"`
	// Rebind is how the name goes through several answers,
	// gateway.RebindSequence if omitted.
	Rebind gateway.RebindMode `yaml:"rebind"`
	// TTL is in seconds, as in DNS.
	TTL uint32 `yaml:"ttl"`
}

// Answers are addresses, in YAML also "gateway" for the gateway's own.
type Answers []netip.Addr

// UnmarshalYAML decodes a list of addresses.
func (a *Answers) UnmarshalYAML(decode func(any) error) error {
	var list []string
	if err := decode(&list); err != nil {
		return err
	}
	ips := make(Answers, len(list))
	for i, s := range list {
		if s == "gateway" {
			s = gateway.Addr
		}
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return fmt.Errorf("answer %d: %q is not an address or gateway", i+1, s)
		}
		ips[i] = ip
	}
	*a = ips
	return nil
}

const (
	maxDNSName = 253
	maxTTL     = 1<<31 - 1 // RFC 2181
)

// hostRe matches no IP address: the last label starts with a letter.
var hostRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// checkHost checks the host of a DNS record or an HTTP service.
func checkHost(host string) error {
	if !hostRe.MatchString(host) || !strings.Contains(host, ".") || len(host) > maxDNSName {
		return fmt.Errorf("host %q must be a domain name or *.<name>, in lower case", host)
	}
	if strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("host %q is in .internal, which is for the proxies", host)
	}
	return nil
}

// Gateway returns the record the gateway serves.
func (d *DNS) Gateway() *gateway.Record {
	return &gateway.Record{Host: d.Host, Answers: d.Answers, Rebind: d.Rebind, TTL: d.TTL}
}

func (d *DNS) validate() error {
	if err := checkHost(d.Host); err != nil {
		return err
	}
	if n := len(d.Answers); n == 0 || n > gateway.MaxAnswers {
		return fmt.Errorf("needs 1 to %d answers, not %d", gateway.MaxAnswers, n)
	}
	for i, ip := range d.Answers {
		if !ip.Is4() {
			return fmt.Errorf("answer %d must be an IPv4 address", i+1)
		}
	}
	switch d.Rebind {
	case "":
		d.Rebind = gateway.RebindSequence
	case gateway.RebindSequence, gateway.RebindRoundRobin, gateway.RebindRandom, gateway.RebindAll:
	default:
		return fmt.Errorf("unknown rebind %q (%s, %s, %s, %s)", d.Rebind,
			gateway.RebindSequence, gateway.RebindRoundRobin, gateway.RebindRandom, gateway.RebindAll)
	}
	if d.TTL > maxTTL {
		return fmt.Errorf("ttl must be at most %d", maxTTL)
	}
	return nil
}

// HTTP is a service on the gateway, at http://Host:Port, answered by a
// script of the plugin, which runs on the host (package script).
type HTTP struct {
	// Host is as in DNS.
	Host string `yaml:"host"`
	// Port is 80 if omitted.
	Port uint16 `yaml:"port"`
	// Script is the JavaScript file, relative to the plugin directory.
	Script string `yaml:"script"`
}

func (h *HTTP) validate() error {
	if err := checkHost(h.Host); err != nil {
		return err
	}
	switch h.Port {
	case 0:
		h.Port = 80
	case 53:
		return errors.New("port 53 is the gateway's DNS")
	}
	if !filepath.IsLocal(h.Script) || filepath.Clean(h.Script) == "." {
		return fmt.Errorf("script %q must be a file in the plugin directory", h.Script)
	}
	return nil
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// isLoopback: plain http there stays on the host.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// Lookup returns the input called name, or nil.
func (in Inputs) Lookup(name string) *Input {
	for _, input := range in {
		if input.Name == name {
			return input
		}
	}
	return nil
}

// When selects which job state a step runs in.
type When string

const (
	// WhenSuccess runs the step only if no earlier step failed (default).
	WhenSuccess When = "success"
	// WhenFailure runs the step only after an earlier step failed.
	WhenFailure When = "failure"
	// WhenAlways runs the step regardless.
	WhenAlways When = "always"
)

// Runs reports whether a step with this condition runs given whether an
// earlier step has failed.
func (w When) Runs(failed bool) bool {
	switch w {
	case WhenAlways:
		return true
	case WhenFailure:
		return failed
	default:
		return !failed
	}
}

// Step runs one command in the guest workdir: a task (run) or a terminal
// session (attach).
type Step struct {
	ID string `yaml:"id"`
	// Run is the argv; templates are expanded in every element. A relative
	// command containing a slash (tools/x) is resolved in the plugin
	// directory, a bare name is looked up in the guest PATH.
	Run []string `yaml:"run"`
	// Attach logs this terminal in to the guest as its console user, in the
	// workdir, running the command (as run's) in a login shell; the step
	// ends with the session, which no timeout bounds. It fails only when
	// the session cannot open or breaks, not on the command's exit status.
	// machbox run skips it without a terminal on stdin and stdout.
	Attach Attach `yaml:"attach"`
	// Output is a file the step writes, relative to the workdir. It is
	// copied back to the job directory after the step.
	Output string `yaml:"output"`
	// Env values are templates like run arguments.
	Env             map[string]string `yaml:"env"`
	Timeout         time.Duration     `yaml:"timeout"`
	ContinueOnError bool              `yaml:"continue_on_error"`
	When            When              `yaml:"when"`
}

// Load reads and validates the plugin in dir.
func Load(dir string) (*Plugin, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// #nosec G304 -- the user chooses which plugin to load.
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return nil, fmt.Errorf("read plugin manifest: %w", err)
	}
	p, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ManifestName), err)
	}
	p.Dir = dir
	return p, nil
}

// Parse decodes and validates a manifest.
func Parse(data []byte) (*Plugin, error) {
	// First, as another version may have other fields.
	if err := checkManifestVersion(data); err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var p Plugin
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

func checkManifestVersion(data []byte) error {
	var m struct {
		Version int `yaml:"manifest_version"`
	}
	if err := yaml.Unmarshal(data, &m); err != nil {
		return err
	}
	if m.Version == ManifestVersion {
		return nil
	}
	hint := ""
	if m.Version == 1 {
		hint = "; since version 2, a workflow's egress and proxies go under its network, next to mode"
	}
	return fmt.Errorf("manifest_version %d is not supported (machbox implements manifest_version %d)%s",
		m.Version, ManifestVersion, hint)
}

// Workflow returns the workflow called name.
func (p *Plugin) Workflow(name string) (*Workflow, error) {
	wf, ok := p.Workflows[name]
	if !ok {
		return nil, fmt.Errorf("plugin %s has no workflow %q", p.Name, name)
	}
	return wf, nil
}

func (p *Plugin) validate() error {
	if !identRe.MatchString(p.Name) {
		return fmt.Errorf("name %q must match %s", p.Name, identRe)
	}
	if len(p.Workflows) == 0 {
		return errors.New("no workflows")
	}
	for name, wf := range p.Workflows {
		if !identRe.MatchString(name) {
			return fmt.Errorf("workflow name %q must match %s", name, identRe)
		}
		if wf == nil {
			return fmt.Errorf("workflow %s is empty", name)
		}
		wf.Name = name
		wf.Requires = p.Requires.merge(wf.Requires)
		if err := wf.Requires.validate(); err != nil {
			return fmt.Errorf("workflow %s: requires: %w", name, err)
		}
		if err := wf.validate(); err != nil {
			return fmt.Errorf("workflow %s: %w", name, err)
		}
	}
	return nil
}

func (n *Network) validate() error {
	net, err := platform.ParseNetwork(n.Mode)
	if err != nil {
		return err
	}
	n.Mode = net.Mode
	if n.Egress, err = ParseEgress(net, string(n.Egress)); err != nil {
		return err
	}
	if len(n.Proxies) > 0 && !net.Gateway() {
		return fmt.Errorf("proxies need network %s", platform.NetworkGateway)
	}
	hosts := map[string]bool{}
	for i, px := range n.Proxies {
		if px == nil {
			return fmt.Errorf("proxy %d is empty", i+1)
		}
		if err := px.validate(); err != nil {
			return fmt.Errorf("proxy %d: %w", i+1, err)
		}
		if hosts[px.Host] {
			return fmt.Errorf("two proxies for %s", px.Host)
		}
		hosts[px.Host] = true
	}
	if len(n.DNS) > 0 && !net.Gateway() {
		return fmt.Errorf("dns needs network %s", platform.NetworkGateway)
	}
	for i, d := range n.DNS {
		if d == nil {
			return fmt.Errorf("dns %d is empty", i+1)
		}
		if err := d.validate(); err != nil {
			return fmt.Errorf("dns %d: %w", i+1, err)
		}
		if hosts[d.Host] {
			return fmt.Errorf("two dns records for %s", d.Host)
		}
		hosts[d.Host] = true
	}
	if len(n.HTTP) > 0 && !net.Gateway() {
		return fmt.Errorf("http needs network %s", platform.NetworkGateway)
	}
	services := map[string]bool{}
	for i, h := range n.HTTP {
		if h == nil {
			return fmt.Errorf("http %d is empty", i+1)
		}
		if err := h.validate(); err != nil {
			return fmt.Errorf("http %d: %w", i+1, err)
		}
		at := fmt.Sprintf("%s:%d", h.Host, h.Port)
		if services[at] {
			return fmt.Errorf("two http services at %s", at)
		}
		services[at] = true
	}
	return nil
}

func (wf *Workflow) validate() error {
	if err := wf.Network.validate(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, in := range wf.Inputs {
		if !identRe.MatchString(in.Name) {
			return fmt.Errorf("input name %q must match %s", in.Name, identRe)
		}
		if seen[in.Name] {
			return fmt.Errorf("duplicate input %s", in.Name)
		}
		seen[in.Name] = true
		switch in.Type {
		case "":
			in.Type = InputString
		case InputString, InputFile:
		case InputBoolean:
			if in.Required {
				return fmt.Errorf("input %s: boolean inputs cannot be required", in.Name)
			}
			if in.Default == "" {
				in.Default = "false"
			}
		default:
			return fmt.Errorf("input %s: unknown type %q", in.Name, in.Type)
		}
		if in.Type == InputFile && in.Default != "" {
			return fmt.Errorf("input %s: file inputs cannot have a default", in.Name)
		}
		if len(in.Values) > 0 && in.Type != InputString {
			return fmt.Errorf("input %s: only string inputs take values", in.Name)
		}
		if err := in.check(in.Default); err != nil {
			return fmt.Errorf("default: %w", err)
		}
	}

	if err := validateEnv(wf.Env); err != nil {
		return err
	}
	if len(wf.Steps) == 0 {
		return errors.New("no steps: nothing to run")
	}
	ids := map[string]*Step{}
	for i, st := range wf.Steps {
		if st == nil {
			return fmt.Errorf("step %d is empty", i+1)
		}
		if !identRe.MatchString(st.ID) {
			return fmt.Errorf("step %d: id %q must match %s", i+1, st.ID, identRe)
		}
		if ids[st.ID] != nil {
			return fmt.Errorf("duplicate step id %s", st.ID)
		}
		if err := st.validate(wf, ids); err != nil {
			return fmt.Errorf("step %s: %w", st.ID, err)
		}
		for _, other := range wf.Steps[:i] {
			if outputsClash(other.Output, st.Output) {
				return fmt.Errorf("outputs %s of step %s and %s of step %s are the same or inside one another",
					other.Output, other.ID, st.Output, st.ID)
			}
		}
		ids[st.ID] = st
	}
	return nil
}

// outputsClash reports whether outputs a and b ("" for none) are one file, or
// one needs the other to be a directory.
func outputsClash(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = path.Clean(a), path.Clean(b)
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (st *Step) validate(wf *Workflow, earlier map[string]*Step) error {
	switch {
	case st.Attach.Enabled && st.Run != nil:
		return errors.New("run and attach exclude each other")
	case st.Attach.Enabled:
		st.Timeout = 0 // a session ends when the person ends it
	case len(st.Run) == 0 || st.Run[0] == "":
		return errors.New("needs run or attach")
	}
	if st.Output != "" && (!filepath.IsLocal(st.Output) || filepath.Clean(st.Output) == ".") {
		return fmt.Errorf("output %q must be a relative path inside the workdir", st.Output)
	}
	if st.Timeout < 0 {
		return errors.New("timeout must not be negative")
	}
	switch st.When {
	case "":
		st.When = WhenSuccess
	case WhenSuccess, WhenFailure, WhenAlways:
	default:
		return fmt.Errorf("unknown when %q (success, failure, always)", st.When)
	}

	// Expanding against placeholder values checks every reference.
	vars := Vars{Inputs: map[string]string{}, Outputs: map[string]string{}, Statuses: map[string]string{}}
	for _, in := range wf.Inputs {
		vars.Inputs[in.Name] = ""
	}
	for id, prev := range earlier {
		vars.Statuses[id] = ""
		if prev.Output != "" {
			vars.Outputs[id] = prev.Output
		}
	}
	if err := validateEnv(st.Env); err != nil {
		return err
	}
	if _, err := st.Args(vars); err != nil {
		return err
	}
	_, err := st.Environ(wf.Env, vars)
	return err
}

func validateEnv(env map[string]string) error {
	for k := range env {
		if !envKeyRe.MatchString(k) {
			return fmt.Errorf("env name %q must match %s", k, envKeyRe)
		}
	}
	return nil
}

// ParseEgress returns the gateway's policy named s (EgressNone if empty),
// or "" for other networks, which refuse one.
func ParseEgress(net platform.Network, s string) (gateway.Egress, error) {
	if !net.Gateway() {
		if s != "" {
			return "", fmt.Errorf("egress applies to network %s only", platform.NetworkGateway)
		}
		return "", nil
	}
	return gateway.ParseEgress(s)
}

// TimeoutOrDefault returns the step timeout, or DefaultStepTimeout.
func (st *Step) TimeoutOrDefault() time.Duration {
	if st.Timeout > 0 {
		return st.Timeout
	}
	return DefaultStepTimeout
}

// Attaches reports whether a step of wf is a terminal session.
func (wf *Workflow) Attaches() bool {
	return slices.ContainsFunc(wf.Steps, func(st *Step) bool { return st.Attach.Enabled })
}
