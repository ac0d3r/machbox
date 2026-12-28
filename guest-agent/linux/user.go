//go:build linux

package linux

import (
	"os"
	"path"
	"strconv"
	"strings"
)

// Ordinary users' ids, as most distributions assign them.
const (
	minUserID = 1000
	maxUserID = 59999
)

type passwdEntry struct {
	name  string
	uid   int
	shell string
}

// parsePasswd reads passwd(5), skipping lines it cannot read.
func parsePasswd(data string) []passwdEntry {
	var out []passwdEntry
	for line := range strings.Lines(data) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), ":")
		if len(f) != 7 {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		out = append(out, passwdEntry{name: f[0], uid: uid, shell: f[6]})
	}
	return out
}

func findUser(match func(passwdEntry) bool) (passwdEntry, bool) {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return passwdEntry{}, false
	}
	for _, u := range parsePasswd(string(data)) {
		if match(u) {
			return u, true
		}
	}
	return passwdEntry{}, false
}

// sessionUser is who terminal sessions run as: the first ordinary user who
// can log in. A server guest has nobody logged in at its console.
func sessionUser() string {
	u, _ := findUser(isOrdinary)
	return u.name
}

func isOrdinary(u passwdEntry) bool {
	shell := path.Base(u.shell)
	return u.uid >= minUserID && u.uid <= maxUserID && shell != "nologin" && shell != "false"
}

func loginShell(name string) string {
	u, ok := findUser(func(u passwdEntry) bool { return u.name == name })
	if !ok || !strings.HasPrefix(u.shell, "/") {
		return "/bin/sh"
	}
	return u.shell
}
