package job

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/agent"
)

// The session command must pass every argument through two shells intact:
// /bin/sh -c, then the user's $SHELL -lic.
func TestSessionCommand(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir()) // $PWD is the real path
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(tmp, `it's a "dir" $x`)
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "SHELL=/bin/bash", "HOME="+t.TempDir())
	shell := func(command []string) *exec.Cmd {
		cmd := exec.Command("/bin/sh", "-c", sessionCommand(command))
		cmd.Dir, cmd.Env = work, env
		return cmd
	}

	args := []string{"/bin/sh", "-c", `printf '%s|' "$PWD" "$@"`, "sh", "a b", "it's", "$HOME", "*", `\`}
	out, err := shell(args).Output()
	if want := work + "|a b|it's|$HOME|*|\\|"; err != nil || string(out) != want {
		t.Errorf("command output = %q, %v\nwant %q", out, err, want)
	}

	// The login shell: with no command, an interactive shell reads stdin.
	cmd := shell(nil)
	cmd.Stdin = strings.NewReader("pwd\n")
	out, err = cmd.Output()
	if err != nil || !strings.Contains(string(out), work) {
		t.Errorf("login shell pwd = %q, %v; want %s", out, err, work)
	}
}

func TestBanner(t *testing.T) {
	j := &Job{Dir: "/jobs/j"}
	var b strings.Builder
	j.banner(&b, &session{baseline: "base", user: "u", workDir: "/tmp/w"})
	if s := b.String(); !strings.Contains(s, "base · u · /tmp/w") || !strings.Contains(s, "exit: end the session") ||
		!strings.Contains(s, "/jobs/j/"+sessionLog) || strings.Contains(s, "job failed") {
		t.Errorf("banner:\n%s", s)
	}

	j.Status = StatusFailed
	b.Reset()
	j.banner(&b, &session{baseline: "base", user: "u", workDir: "/tmp/w", command: []string{"/usr/local/bin/claude"}, gui: true})
	if s := b.String(); !strings.Contains(s, "· /usr/local/bin/claude · job failed") ||
		!strings.Contains(s, "quit claude or close the VM window: end the session") {
		t.Errorf("banner:\n%s", s)
	}
}

// noGuest fails the test if attach reaches the guest.
type noGuest struct {
	Guest
	t *testing.T
}

func (g noGuest) RunTask(context.Context, *agent.Task) (string, error) {
	g.t.Error("attach ran a task for an invalid user")
	return "", nil
}

func (g noGuest) ExecTTY(context.Context, *agent.TTYRequest) (io.ReadWriteCloser, error) {
	g.t.Error("attach opened a terminal for an invalid user")
	return nil, io.EOF
}

// The console user comes from the guest, which a sample may control: attach
// refuses a name that is not a user name before using it.
func TestAttachChecksTheUser(t *testing.T) {
	j := &Job{Dir: t.TempDir()}
	for _, user := range []string{"", "-oops", "a b", "root\nx", "../x", "$(id)"} {
		err := j.attach(context.Background(), &session{guest: noGuest{t: t}, user: user, workDir: "/w"})
		if err == nil || !strings.Contains(err.Error(), "not a valid user name") {
			t.Errorf("attach(user %q) = %v", user, err)
		}
	}
}
