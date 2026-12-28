package plugin

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/platform"
)

// SIPState is the System Integrity Protection state a plugin needs.
type SIPState string

const (
	SIPAny      SIPState = ""
	SIPDisabled SIPState = "disabled"
	SIPEnabled  SIPState = "enabled"
)

// Requires constrains the guest a plugin runs in. Version and Kernel are
// comma-separated lists of version constraints, e.g. ">=14.0" or ">=14, <16".
type Requires struct {
	// OS is the guest system: platform.GuestMacOS or platform.GuestLinux.
	OS string `yaml:"os"`
	// Version constrains the macOS version.
	Version string `yaml:"version"`
	// Kernel constrains the Linux kernel's version.
	Kernel string   `yaml:"kernel"`
	SIP    SIPState `yaml:"sip"`
	// Features the baseline must have (agent.Features), e.g. [rosetta, clt].
	Features []string `yaml:"features"`
}

func (r Requires) validate() error {
	switch r.OS {
	case "":
		return fmt.Errorf("os is required (%s, %s)", platform.GuestMacOS, platform.GuestLinux)
	case platform.GuestMacOS:
		if r.Kernel != "" {
			return errors.New("kernel is only for os: linux")
		}
	case platform.GuestLinux:
		if r.Version != "" || r.SIP != SIPAny {
			return errors.New("version and sip are only for os: macos")
		}
	default:
		return fmt.Errorf("os: unknown guest system %q (%s, %s)", r.OS, platform.GuestMacOS, platform.GuestLinux)
	}
	if _, err := parseConstraints(r.Version); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	if _, err := parseConstraints(r.Kernel); err != nil {
		return fmt.Errorf("kernel: %w", err)
	}
	switch r.SIP {
	case SIPAny, SIPDisabled, SIPEnabled:
	default:
		return fmt.Errorf("sip: unknown state %q (disabled, enabled)", r.SIP)
	}
	for _, f := range r.Features {
		if !agent.KnownFeature(f) {
			return fmt.Errorf("features: unknown feature %q (%s)", f, strings.Join(agent.Features, ", "))
		}
	}
	return nil
}

func joinConstraints(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + ", " + b
}

// merge returns r narrowed by o: the version constraints of both apply, o's
// system and SIP state win and the features add up.
func (r Requires) merge(o Requires) Requires {
	m := r
	m.OS = cmp.Or(o.OS, r.OS)
	m.Version = joinConstraints(r.Version, o.Version)
	m.Kernel = joinConstraints(r.Kernel, o.Kernel)
	if o.SIP != SIPAny {
		m.SIP = o.SIP
	}
	m.Features = slices.Clone(r.Features)
	for _, f := range o.Features {
		if !slices.Contains(m.Features, f) {
			m.Features = append(m.Features, f)
		}
	}
	return m
}

// checkVersion reports whether version, of the guest's what, satisfies the
// constraints.
func checkVersion(what, version, constraints string) error {
	cs, err := parseConstraints(constraints)
	if err != nil {
		return err
	}
	for _, c := range cs {
		ok, err := c.match(version)
		if err != nil {
			return fmt.Errorf("guest %s version: %w", what, err)
		}
		if !ok {
			return fmt.Errorf("guest %s %s does not satisfy %s", what, version, constraints)
		}
	}
	return nil
}

// kernelVersion is the dotted version a kernel release starts with: 6.17.0
// for 6.17.0-5-generic.
func kernelVersion(release string) string {
	if i := strings.IndexFunc(release, func(c rune) bool { return c != '.' && (c < '0' || c > '9') }); i >= 0 {
		release = release[:i]
	}
	return strings.TrimRight(release, ".")
}

// Check verifies a guest against all requirements; osBuild is the kernel
// release in a Linux guest. Baseline records carry all of them, so this works
// before boot; after boot it confirms them.
func (r Requires) Check(system, osVersion, osBuild string, features []string) error {
	if system != r.OS {
		return fmt.Errorf("guest system is %s; the workflow requires %s", system, r.OS)
	}
	if err := checkVersion("macOS", osVersion, r.Version); err != nil {
		return err
	}
	if err := checkVersion("kernel", kernelVersion(osBuild), r.Kernel); err != nil {
		return err
	}
	sipDisabled := slices.Contains(features, agent.FeatureSIPDisabled)
	switch {
	case r.SIP == SIPDisabled && !sipDisabled:
		return errors.New("guest SIP is enabled; the workflow requires it disabled")
	case r.SIP == SIPEnabled && sipDisabled:
		return errors.New("guest SIP is disabled; the workflow requires it enabled")
	}
	var missing []string
	for _, f := range r.Features {
		if !slices.Contains(features, f) {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("guest lacks %s; add it with: machbox vm setup", strings.Join(missing, ", "))
	}
	return nil
}

// String describes the requirements, e.g. "macOS >=14.0, SIP disabled".
func (r Requires) String() string {
	var parts []string
	if r.OS != "" {
		parts = append(parts, "os "+r.OS)
	}
	if r.Version != "" {
		parts = append(parts, "macOS "+r.Version)
	}
	if r.Kernel != "" {
		parts = append(parts, "kernel "+r.Kernel)
	}
	if r.SIP != SIPAny {
		parts = append(parts, "SIP "+string(r.SIP))
	}
	if len(r.Features) > 0 {
		parts = append(parts, "features "+strings.Join(r.Features, ", "))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

type constraint struct {
	op      string
	version []int
}

var constraintOps = []string{">=", "<=", "==", ">", "<"} // two-char operators first

func parseConstraints(s string) ([]constraint, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var cs []constraint
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		var c constraint
		for _, op := range constraintOps {
			if strings.HasPrefix(part, op) {
				c.op = op
				break
			}
		}
		if c.op == "" {
			return nil, fmt.Errorf("constraint %q needs an operator (%s)", part, strings.Join(constraintOps, " "))
		}
		v, err := parseVersion(strings.TrimSpace(part[len(c.op):]))
		if err != nil {
			return nil, err
		}
		c.version = v
		cs = append(cs, c)
	}
	return cs, nil
}

func (c constraint) match(version string) (bool, error) {
	v, err := parseVersion(version)
	if err != nil {
		return false, err
	}
	n := compareVersions(v, c.version)
	switch c.op {
	case ">=":
		return n >= 0, nil
	case "<=":
		return n <= 0, nil
	case ">":
		return n > 0, nil
	case "<":
		return n < 0, nil
	default:
		return n == 0, nil
	}
}

func parseVersion(s string) ([]int, error) {
	if s == "" {
		return nil, errors.New("empty version")
	}
	parts := strings.Split(s, ".")
	v := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid version %q", s)
		}
		v[i] = n
	}
	return v, nil
}

// compareVersions compares dotted versions; missing components count as 0.
func compareVersions(a, b []int) int {
	for i := range max(len(a), len(b)) {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if c := cmp.Compare(x, y); c != 0 {
			return c
		}
	}
	return 0
}
