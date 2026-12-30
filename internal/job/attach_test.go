package job

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"

	"github.com/creack/pty"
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
	j.Baseline.Name = "base"
	j.Steps = []*StepRecord{{ID: "a", Status: StatusSucceeded}}
	var b strings.Builder
	j.banner(&b, "u", "/tmp/w", nil)
	if s := b.String(); !strings.Contains(s, "base · u · /tmp/w") || !strings.Contains(s, "exit: end the session") ||
		!strings.Contains(s, "/jobs/j/"+sessionLog) || strings.Contains(s, "failed") {
		t.Errorf("banner:\n%s", s)
	}

	j.Steps = append(j.Steps, &StepRecord{ID: "b", Status: StatusFailed})
	j.gui = true
	b.Reset()
	j.banner(&b, "u", "/tmp/w", []string{"/usr/local/bin/claude"})
	if s := b.String(); !strings.Contains(s, "· /usr/local/bin/claude · a step failed") ||
		!strings.Contains(s, "quit claude (closing the VM window ends the run): end the session") {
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
		j.Guest = &agent.GuestInfo{ConsoleUser: user}
		err := j.attach(context.Background(), noGuest{t: t}, agent.WorkDir{WorkPath: "/w"}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "not a valid user name") {
			t.Errorf("attach(user %q) = %v", user, err)
		}
	}
}

// An attach step's session needs the console user and a terminal; with no
// terminal it cannot open, which fails the step like any other.
func attachJob(t *testing.T, manifest string) (*Job, agent.WorkDir, *agent.Client) {
	t.Helper()
	j, wd := newManifestJob(t, manifest)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	j.Guest = &agent.GuestInfo{ConsoleUser: u.Username}
	notATerminal, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	old := sessionIn
	sessionIn = notATerminal
	t.Cleanup(func() { sessionIn = old; _ = notATerminal.Close() })
	return j, wd, startAgent(t)
}

func statuses(j *Job) string {
	var s []string
	for _, r := range j.Steps {
		s = append(s, r.ID+"="+string(r.Status))
	}
	return strings.Join(s, " ")
}

// --attach=false skips attach steps; the run steps around them run.
func TestAttachStepSkipped(t *testing.T) {
	j, wd, c := attachJob(t, `
manifest_version: 2
name: p
requires: {os: macos}
workflows:
  w:
    steps:
      - {id: before, run: [/usr/bin/true]}
      - {id: session, attach: true}
      - {id: after, run: [/usr/bin/true]}
`)
	j.skipAttach = true
	if err := j.execute(context.Background(), c, wd, nil); err != nil {
		t.Fatal(err)
	}
	if got := statuses(j); got != "before=succeeded session=skipped after=succeeded" {
		t.Errorf("steps: %s", got)
	}
}

// A session that cannot open fails its step: when and continue_on_error
// apply as to a run step, and its output is still collected.
func TestAttachStepFails(t *testing.T) {
	j, wd, c := attachJob(t, `
manifest_version: 2
name: p
requires: {os: macos}
workflows:
  w:
    steps:
      - {id: prep, run: [sh, -c, "echo notes > notes.md"]}
      - {id: session, attach: [tools/x], output: notes.md, timeout: 1m}
      - {id: next, run: [/usr/bin/true]}
      - {id: debug, attach: true, when: failure, continue_on_error: true}
      - {id: report, run: [/usr/bin/true], when: always}
`)
	err := j.execute(context.Background(), c, wd, nil)
	if err == nil || !strings.Contains(err.Error(), "step session") {
		t.Errorf("execute = %v, want the session step's failure", err)
	}
	if got := statuses(j); got != "prep=succeeded session=failed next=skipped debug=failed report=succeeded" {
		t.Errorf("steps: %s", got)
	}
	if r := j.Steps[1]; r.Output == "" || r.Log != "" {
		t.Errorf("session step: output %q, log %q; want its output and no log", r.Output, r.Log)
	}
}

// ttyStub opens sessions on a stream that stays open: a person in the
// session.
type ttyStub struct {
	*agent.Client
	stream io.ReadWriteCloser
	opened func() // called once the session is open
}

func (g ttyStub) ExecTTY(context.Context, *agent.TTYRequest) (io.ReadWriteCloser, error) {
	g.opened()
	return g.stream, nil
}

// The run ending during a session (the window closed, SIGHUP, SIGTERM) ends
// the session, which does not fail its step; the later steps do not run, and
// the job keeps the result so far.
func TestRunEndsDuringSession(t *testing.T) {
	j, wd, c := attachJob(t, `
manifest_version: 2
name: p
requires: {os: macos}
workflows:
  w:
    steps:
      - {id: before, run: [/usr/bin/true]}
      - {id: session, attach: true}
      - {id: after, run: [/usr/bin/true], when: always}
`)
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = ptmx.Close(); _ = tty.Close() })
	stream, guest := net.Pipe() // a guest that sends nothing
	t.Cleanup(func() { _ = guest.Close() })
	sessionIn = tty
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := ttyStub{
		Client: c,
		stream: stream,
		opened: func() { time.AfterFunc(100*time.Millisecond, cancel) },
	}
	if err := j.execute(ctx, g, wd, nil); err != nil {
		t.Errorf("execute = %v, want the steps' result (nil)", err)
	}
	if got := statuses(j); got != "before=succeeded session=succeeded after=pending" {
		t.Errorf("steps: %s", got)
	}
}

// A step's error keeps its cause: a run cancelled while a task runs is
// still context.Canceled, which Boot checks.
func TestStepErrorKeepsCause(t *testing.T) {
	j, wd := newManifestJob(t, `
manifest_version: 2
name: p
requires: {os: macos}
workflows:
  w:
    steps:
      - {id: slow, run: [sleep, "5"]}
`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	err := j.execute(ctx, startAgent(t), wd, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("execute = %v, want it to wrap context.Canceled", err)
	}
}
