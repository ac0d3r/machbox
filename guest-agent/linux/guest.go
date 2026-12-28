//go:build linux

// Package linux is the guest agent's part that is specific to Linux guests.
package linux

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ac0d3r/machbox/guest-agent/server"
	"github.com/ac0d3r/machbox/guest-agent/vsock"
	"github.com/ac0d3r/machbox/internal/agent"

	"golang.org/x/sys/unix"
)

// NewServer returns the agent's server for this guest.
func NewServer() *server.Server {
	info := collectGuestInfo()
	return &server.Server{
		Info: func() (agent.GuestInfo, error) {
			live := info
			live.ConsoleUser = sessionUser()
			return live, nil
		},
		Check:      check,
		MountShare: mountShare,
		LoginShell: loginShell,
		// No UserTempDir: /tmp is everyone's.
	}
}

// Listen accepts the host's connections. Unlike a macOS guest's, this vsock
// needs no flow control.
func Listen() (net.Listener, error) {
	return vsock.Listen(agent.DefaultVsockPort)
}

func collectGuestInfo() agent.GuestInfo {
	info := agent.GuestInfo{
		OSName:       "Linux",
		AgentVersion: agent.AgentVersion,
		Username:     strconv.Itoa(os.Geteuid()),
	}
	if u, ok := findUser(func(u passwdEntry) bool { return u.uid == os.Geteuid() }); ok {
		info.Username = u.name
	}
	if h, err := os.Hostname(); err == nil {
		info.Hostname = h
	}
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		rel := parseOSRelease(string(data))
		if rel["NAME"] != "" {
			info.OSName = rel["NAME"]
		}
		info.OSVersion = rel["VERSION_ID"]
	}
	// What a Linux build is known by.
	var uts unix.Utsname
	if err := unix.Uname(&uts); err == nil {
		info.BuildVersion = unix.ByteSliceToString(uts.Release[:])
	}
	return info
}

// parseOSRelease reads os-release(5): shell-like assignments, one a line.
func parseOSRelease(data string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(data) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(k, "#") {
			continue
		}
		out[k] = strings.Trim(v, `"'`)
	}
	return out
}

// check reports what is in place in this guest.
func check() (agent.CheckReport, error) {
	r := agent.CheckReport{
		AgentVersion: agent.AgentVersion,
		ConsoleUser:  sessionUser(),
		Features:     []string{},
	}
	if rosettaEnabled("/proc/sys/fs/binfmt_misc") {
		r.Features = append(r.Features, agent.FeatureRosetta)
	}
	return r, nil
}

// rosettaEnabled reports whether an enabled handler in the binfmt_misc
// directory dir runs x86-64 programs with Rosetta.
func rosettaEnabled(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "rosetta")) // #nosec G304 -- a fixed directory
	return err == nil && strings.HasPrefix(string(data), "enabled\n")
}

// mountShare mounts the host's share. The host exports it read-only; asking
// for that here too gives clearer errors.
func mountShare(mountpoint string) error {
	mountpoint = filepath.Clean(mountpoint)
	if err := os.MkdirAll(mountpoint, 0o750); err != nil {
		return fmt.Errorf("mkdir %s: %w", mountpoint, err)
	}
	if err := unix.Mount(agent.ShareTag, mountpoint, "virtiofs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return fmt.Errorf("mount virtiofs %s: %w", agent.ShareTag, err)
	}
	return nil
}
