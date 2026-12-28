//go:build linux

package linux

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseOSRelease(t *testing.T) {
	got := parseOSRelease("# comment\nNAME=\"Ubuntu\"\nVERSION_ID='24.04'\nID=ubuntu\n\nbroken\n")
	if got["NAME"] != "Ubuntu" || got["VERSION_ID"] != "24.04" || got["ID"] != "ubuntu" || len(got) != 3 {
		t.Errorf("parseOSRelease = %v", got)
	}
}

func TestParsePasswd(t *testing.T) {
	users := parsePasswd(`root:x:0:0:root:/root:/bin/bash
nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin
broken:x:abc:1::/:/bin/sh
short:x:1000
service:x:1000:1000::/var/lib/service:/usr/sbin/nologin
ubuntu:x:1002:1002:Ubuntu:/home/ubuntu:/bin/bash
other:x:1001:1001::/home/other:/bin/sh
`)
	if len(users) != 5 {
		t.Fatalf("parsePasswd = %+v", users)
	}
	i := slices.IndexFunc(users, isOrdinary)
	if i < 0 || users[i] != (passwdEntry{name: "ubuntu", uid: 1002, shell: "/bin/bash"}) {
		t.Errorf("first ordinary user of %+v is number %d", users, i)
	}
}

func TestLoginShell(t *testing.T) {
	if s := loginShell("root"); !filepath.IsAbs(s) {
		t.Errorf("root's shell = %q", s)
	}
	if s := loginShell("no-such-user"); s != "/bin/sh" {
		t.Errorf("unknown user's shell = %q, want /bin/sh", s)
	}
}

func TestRosettaEnabled(t *testing.T) {
	dir := t.TempDir()
	if rosettaEnabled(dir) {
		t.Error("enabled without a handler")
	}
	for content, want := range map[string]bool{"enabled\ninterpreter /r/rosetta\n": true, "disabled\ninterpreter /r/rosetta\n": false} {
		if err := os.WriteFile(filepath.Join(dir, "rosetta"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := rosettaEnabled(dir); got != want {
			t.Errorf("%q: enabled = %v", content, got)
		}
	}
}
