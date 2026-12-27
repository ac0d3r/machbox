package macos

import (
	"os/exec"
	"strings"
	"syscall"
)

// userTempDir is the user's own temporary directory, as a login sets
// TMPDIR (/var/folders/.../T/), asked as the user (cred; nil: the agent's
// own); empty if it cannot be found.
func userTempDir(cred *syscall.Credential) string {
	cmd := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	out, err := cmd.Output()
	if dir := strings.TrimSpace(string(out)); err == nil && strings.HasPrefix(dir, "/") {
		return dir
	}
	return ""
}

// loginShell is the user's shell from Directory Services, else zsh.
func loginShell(name string) string {
	// #nosec G204 -- name is a ValidUserName.
	out, err := exec.Command("/usr/bin/dscl", ".", "-read", "/Users/"+name, "UserShell").Output()
	if err == nil {
		if s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "UserShell:")); strings.HasPrefix(s, "/") {
			return s
		}
	}
	return "/bin/zsh"
}
