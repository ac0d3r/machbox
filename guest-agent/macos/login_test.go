package macos

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"
)

func TestLogin(t *testing.T) {
	if dir := userTempDir(nil); !filepath.IsAbs(dir) {
		t.Errorf("userTempDir = %q", dir)
	} else if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("userTempDir = %q: %v", dir, err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if shell := loginShell(u.Username); !filepath.IsAbs(shell) {
		t.Errorf("loginShell = %q", shell)
	}
	if shell := loginShell("no-such-user"); shell != "/bin/zsh" {
		t.Errorf("loginShell of an unknown user = %q, want /bin/zsh", shell)
	}
}
