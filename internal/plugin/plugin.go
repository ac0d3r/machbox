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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/pkg/vm/config"
	"github.com/ac0d3r/machbox/pkg/vm/gateway"

	"gopkg.in/yaml.v3"
)

const (
	// ManifestName is the manifest file at the root of a plugin directory.
	ManifestName = "plugin.yml"
	// ManifestVersion is the plugin contract (manifest schema, template
	// variables, guest layout) this machbox implements.
	ManifestVersion = 1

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
	// Network is the guest network when machbox run has no --network:
	// none (default) or a config.NetworkModes value, canonicalized by Parse.
	Network string `yaml:"network"`
	// Egress is the gateway's policy, gateway.EgressNone if omitted; other
	// networks refuse one.
	Egress gateway.Egress `yaml:"egress"`
	// AIProxy, if set, is served at http://machbox.internal; it needs the
	// gateway network, with any egress.
	AIProxy *AIProxy `yaml:"ai_proxy"`
	// Env is set for every step; a step's own env overrides it.
	Env   map[string]string `yaml:"env"`
	Steps []*Step           `yaml:"steps"`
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

// AIProxy forwards the guest's requests to an AI API, adding the key on
// the host.
type AIProxy struct {
	// Upstream is the base URL; request paths are appended.
	Upstream string `yaml:"upstream"`
	// KeyEnv names the host variable holding the key; empty passes the
	// guest's own credentials.
	KeyEnv string `yaml:"key_env"`
}

// URL parses and checks the upstream.
func (ap *AIProxy) URL() (*url.URL, error) {
	u, err := url.Parse(ap.Upstream)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Opaque != "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("must be an http or https URL without credentials, query or fragment")
	}
	return u, nil
}

func (ap *AIProxy) validate() error {
	u, err := ap.URL()
	if err != nil {
		return fmt.Errorf("upstream %q: %w", ap.Upstream, err)
	}
	if ap.KeyEnv == "" {
		return nil
	}
	// Not echoed: it may be the key.
	if !envKeyRe.MatchString(ap.KeyEnv) {
		return fmt.Errorf("key_env must name the host environment variable holding the key (matching %s), not the key", envKeyRe)
	}
	if u.Scheme != "https" && !isLoopback(u.Hostname()) {
		return errors.New("upstream must be https when key_env is set, unless it is on the host's loopback")
	}
	return nil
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

// Workflow returns the workflow called name.
func (p *Plugin) Workflow(name string) (*Workflow, error) {
	wf, ok := p.Workflows[name]
	if !ok {
		return nil, fmt.Errorf("plugin %s has no workflow %q", p.Name, name)
	}
	return wf, nil
}

func (p *Plugin) validate() error {
	if p.ManifestVersion != ManifestVersion {
		return fmt.Errorf("manifest_version %d is not supported (machbox implements manifest_version %d)",
			p.ManifestVersion, ManifestVersion)
	}
	if !identRe.MatchString(p.Name) {
		return fmt.Errorf("name %q must match %s", p.Name, identRe)
	}
	if err := p.Requires.validate(); err != nil {
		return fmt.Errorf("requires: %w", err)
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
		if err := wf.Requires.validate(); err != nil {
			return fmt.Errorf("workflow %s: requires: %w", name, err)
		}
		wf.Requires = p.Requires.merge(wf.Requires)
		if err := wf.validate(); err != nil {
			return fmt.Errorf("workflow %s: %w", name, err)
		}
	}
	return nil
}

func (wf *Workflow) validate() error {
	net, err := config.ParseNetwork(wf.Network)
	if err != nil {
		return err
	}
	wf.Network = net.Mode
	if wf.Egress, err = ParseEgress(net, string(wf.Egress)); err != nil {
		return err
	}
	if wf.AIProxy != nil {
		if err := wf.AIProxy.validate(); err != nil {
			return fmt.Errorf("ai_proxy: %w", err)
		}
		if !net.Gateway() {
			return fmt.Errorf("ai_proxy needs network %s", config.NetworkGateway)
		}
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
	outputs := map[string]string{}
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
		if st.Output != "" {
			if other, ok := outputs[st.Output]; ok {
				return fmt.Errorf("steps %s and %s write the same output %s", other, st.ID, st.Output)
			}
			outputs[st.Output] = st.ID
		}
		ids[st.ID] = st
	}
	return nil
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
func ParseEgress(net config.Network, s string) (gateway.Egress, error) {
	if !net.Gateway() {
		if s != "" {
			return "", fmt.Errorf("egress applies to network %s only", config.NetworkGateway)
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
