package server

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
)

// openTTY starts argv through /v1/tty on a 30x100 terminal, as the
// current user; the stream closes with the test.
func openTTY(t *testing.T, c *agent.Client, argv ...string) io.ReadWriteCloser {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := c.ExecTTY(ctx, &agent.TTYRequest{
		User: u.Username, Command: argv[0], Args: argv[1:], WorkDir: t.TempDir(),
		Env: []string{"TERM=dumb", "MACHBOX_TEST=1"}, Rows: 30, Cols: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream
}

// readUntil reads a session's output until it contains want, and returns
// all of it.
func readUntil(t *testing.T, stream io.Reader, want string) string {
	t.Helper()
	var out strings.Builder
	buf := make([]byte, agent.MaxFrame)
	for !strings.Contains(out.String(), want) {
		typ, p, err := agent.ReadFrame(stream, buf)
		if err != nil {
			t.Fatalf("read: %v (output so far %q)", err, out.String())
		}
		if typ == agent.FrameData {
			out.Write(p)
		}
	}
	return out.String()
}

// sessionPid reads the "pid N" line a session's command prints first.
func sessionPid(t *testing.T, stream io.Reader) int {
	t.Helper()
	out := readUntil(t, stream, "\n")
	f := strings.Fields(out)
	if len(f) < 2 || f[0] != "pid" {
		t.Fatalf("no pid line in %q", out)
	}
	pid, err := strconv.Atoi(f[1])
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// waitGone fails the test unless process pid ends within ttyHangupDelay
// and a margin, killing its group if not.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(ttyHangupDelay + 2*time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			t.Fatal("the session outlived the host")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ttySession runs argv through /v1/tty as the current user and returns
// everything it printed and its exit status.
func ttySession(t *testing.T, c *agent.Client, input string, argv ...string) (string, int) {
	t.Helper()
	stream := openTTY(t, c, argv...)
	if input != "" {
		if err := agent.WriteFrame(stream, agent.FrameData, []byte(input)); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	buf := make([]byte, agent.MaxFrame)
	for {
		typ, p, err := agent.ReadFrame(stream, buf)
		if err != nil {
			t.Fatalf("read: %v (output so far %q)", err, out.String())
		}
		switch typ {
		case agent.FrameData:
			out.Write(p)
		case agent.FrameExit:
			code, err := agent.ExitStatus(p)
			if err != nil {
				t.Fatal(err)
			}
			return out.String(), code
		}
	}
}

func TestTTY(t *testing.T) {
	c := startAgent(t).client

	// A terminal, the environment, the size and the exit status.
	out, code := ttySession(t, c, "",
		"/bin/sh", "-c", `[ -t 0 ] && [ -t 1 ] && echo tty; echo "$MACHBOX_TEST $USER"; stty size; echo "tmp=$TMPDIR shell=$SHELL"; exit 3`)
	if code != 3 {
		t.Errorf("exit status = %d, want 3 (output %q)", code, out)
	}
	u, _ := user.Current()
	for _, want := range []string{"tty", "1 " + u.Username, "30 100", "tmp=/test/tmp shell=/test/shell"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}

	// Input reaches the command.
	out, code = ttySession(t, c, "hello\r", "/bin/sh", "-c", `read l; echo "got $l"`)
	if code != 0 || !strings.Contains(out, "got hello") {
		t.Errorf("echo session = %d %q", code, out)
	}

	// A signal shows as 128+n, like a shell.
	if _, code = ttySession(t, c, "", "/bin/sh", "-c", `kill -TERM $$`); code != 128+15 {
		t.Errorf("killed session exit status = %d, want 143", code)
	}
}

func TestTTYRefuses(t *testing.T) {
	for _, req := range []*agent.TTYRequest{
		{User: "-oops", Command: "/bin/true"},
		{User: "root", Command: ""},
	} {
		if _, _, err := (&Server{}).ttyCommand(req); err == nil {
			t.Errorf("ttyCommand(%+v) = nil error", req)
		}
	}
}

func TestLoginGroups(t *testing.T) {
	const limit = 16
	var ids []string
	for g := 100; g < 120; g++ {
		ids = append(ids, strconv.Itoa(g))
	}
	ids = append([]string{"105", "x"}, ids...)
	got := loginGroups(20, ids, limit)
	if len(got) != limit || got[0] != 20 || got[1] != 105 || got[2] != 100 {
		t.Errorf("loginGroups = %v; want 20, 105, 100... (%d groups)", got, limit)
	}
	seen := map[uint32]bool{}
	for _, g := range got {
		if seen[g] {
			t.Errorf("loginGroups = %v repeats %d", got, g)
		}
		seen[g] = true
	}
	if got := loginGroups(20, []string{"20", "12"}, limit); !slices.Equal(got, []uint32{20, 12}) {
		t.Errorf("loginGroups = %v, want [20 12]", got)
	}
}

// The host going away hangs the session up even while its program reads no
// input and the terminal is full.
func TestTTYHangupWithFullInput(t *testing.T) {
	stream := openTTY(t, startAgent(t).client, "/bin/sh", "-c", `echo "pid $$"; exec sleep 60`)
	pid := sessionPid(t, stream)
	chunk := bytes.Repeat([]byte("x"), agent.MaxFrame)
	for range 32 { // far more than a terminal holds
		if err := agent.WriteFrame(stream, agent.FrameData, chunk); err != nil {
			t.Fatal(err)
		}
	}
	_ = stream.Close()
	waitGone(t, pid)
}

// A paste much larger than the terminal holds reaches a program that reads
// it, byte for byte.
func TestTTYPaste(t *testing.T) {
	const size = 1 << 20
	stream := openTTY(t, startAgent(t).client,
		"/bin/sh", "-c", "stty raw -echo; echo ready; head -c "+strconv.Itoa(size)+" | wc -c")
	var out strings.Builder
	out.WriteString(readUntil(t, stream, "ready"))
	buf := make([]byte, agent.MaxFrame)
	chunk := bytes.Repeat([]byte("y"), 4096) // as the host sends keyboard reads
	for range size / len(chunk) {
		if err := agent.WriteFrame(stream, agent.FrameData, chunk); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			typ, p, err := agent.ReadFrame(stream, buf)
			if err != nil || typ == agent.FrameExit {
				return
			}
			out.Write(p)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = stream.Close()
		<-done
		t.Fatalf("the program did not get the whole paste (output %q)", out.String())
	}
	if !strings.Contains(out.String(), strconv.Itoa(size)) {
		t.Errorf("output %q lacks %d bytes read", out.String(), size)
	}
}

// procExited tells a child exited without reaping it, also when it exited
// before being watched.
func TestProcExited(t *testing.T) {
	for _, delay := range []time.Duration{0, 200 * time.Millisecond} {
		cmd := exec.Command("/bin/sleep", "0.1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(delay) // 200ms: watched once it is a zombie
		exited, err := procExited(cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Fatalf("delay %s: exit not seen", delay)
		}
		// Not reaped: the id is still taken, by a zombie.
		if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
			t.Errorf("delay %s: the child was reaped: %v", delay, err)
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("delay %s: wait: %v", delay, err)
		}
	}
}

// A session that ignores SIGHUP is killed once the host goes away.
func TestTTYHangupKills(t *testing.T) {
	stream := openTTY(t, startAgent(t).client,
		"/bin/sh", "-c", `trap '' HUP; echo "pid $$"; while :; do /bin/sleep 1; done`)
	pid := sessionPid(t, stream)
	_ = stream.Close()
	waitGone(t, pid)
}
