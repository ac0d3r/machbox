package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
)

type testAgent struct {
	client  *agent.Client
	dial    agent.DialFunc
	mounted chan string
}

// startAgent serves the agent API on loopback TCP, which, like the guest's
// vsock connections, supports deadlines (needed for request cancellation).
func startAgent(t *testing.T) *testAgent {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ta := &testAgent{mounted: make(chan string, 1)}
	srv := &Server{
		LoginShell:  func(string) string { return "/test/shell" },
		UserTempDir: func(*syscall.Credential) string { return "/test/tmp" },
		Info: func() (agent.GuestInfo, error) {
			return agent.GuestInfo{OSName: "macOS", AgentVersion: agent.AgentVersion, Username: "root"}, nil
		},
		Check: func() (agent.CheckReport, error) {
			return agent.CheckReport{AgentVersion: agent.AgentVersion, Features: []string{agent.FeatureFullDiskAccess}}, nil
		},
		MountShare: func(p string) error { ta.mounted <- p; return nil },
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})

	ta.dial = func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ln.Addr().String())
	}
	ta.client = agent.NewClient(ta.dial)
	return ta
}

func TestInfoAndWaitReady(t *testing.T) {
	ta := startAgent(t)
	ctx := context.Background()

	info, err := ta.client.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.AgentVersion != agent.AgentVersion || info.OSName != "macOS" {
		t.Errorf("info = %+v", info)
	}
	if _, _, err := agent.WaitReady(ctx, ta.dial, 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
}

// post sends body as the host would and returns the response's status and
// text.
func (ta *testAgent) post(t *testing.T, path, body string) (int, string) {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return ta.dial(ctx) },
		DisableKeepAlives: true,
	}}
	resp, err := hc.Post("http://guest"+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func TestWorkdir(t *testing.T) {
	dir := t.TempDir()
	wd := agent.WorkDir{WorkPath: filepath.Join(dir, "work"), SharePath: filepath.Join(dir, "share")}
	body, err := json.Marshal(wd)
	if err != nil {
		t.Fatal(err)
	}
	ta := startAgent(t)
	if status, msg := ta.post(t, agent.PathWorkDir, string(body)); status != http.StatusNoContent {
		t.Fatalf("status %d: %s", status, msg)
	}

	if got := <-ta.mounted; got != wd.SharePath {
		t.Errorf("mounted %q, want %q", got, wd.SharePath)
	}
	if info, err := os.Stat(wd.WorkPath); err != nil || !info.IsDir() {
		t.Errorf("workdir not created: %v", err)
	} else if info.Mode().Perm()&0o005 != 0o005 {
		t.Errorf("workdir mode %v: other users cannot enter it", info.Mode().Perm())
	}
}

func TestRunTask(t *testing.T) {
	ta := startAgent(t)
	ctx := context.Background()

	out, err := ta.client.RunTask(ctx, &agent.Task{Command: "sh", Args: []string{"-c", "echo hi"}})
	if err != nil || out != "hi" {
		t.Fatalf("RunTask = %q, %v", out, err)
	}

	_, err = ta.client.RunTask(ctx, &agent.Task{Command: "sh", Args: []string{"-c", "echo boom >&2; exit 3"}})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("failing task err = %v", err)
	}
}

func TestBadRequestIsAnError(t *testing.T) {
	status, msg := startAgent(t).post(t, agent.PathExec, `{"bogus": 1}`)
	if status != http.StatusBadRequest || !strings.Contains(msg, "decode request") {
		t.Fatalf("status %d: %s", status, msg)
	}
}

func TestRunTaskCancelKillsProcess(t *testing.T) {
	ta := startAgent(t)
	pidFile := filepath.Join(t.TempDir(), "pid")

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := ta.client.RunTask(ctx, &agent.Task{
			Command: "sh",
			Args:    []string{"-c", `echo $$ > "$1"; exec sleep 30`, "_", pidFile},
			Timeout: 60,
		})
		errCh <- err
	}()

	pid := waitPID(t, pidFile)
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	waitExited(t, pid)
}

func waitPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("task did not start")
	return 0
}

func waitExited(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("task process %d still running after cancel", pid)
}

func TestCopyTask(t *testing.T) {
	ta := startAgent(t)
	ctx := context.Background()

	var out strings.Builder
	if err := ta.client.CopyTask(ctx, &agent.Task{Command: "sh", Args: []string{"-c", "echo hi"}}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "hi\n" {
		t.Errorf("output = %q", out.String())
	}

	// A failure keeps the output so far and reports stderr.
	out.Reset()
	err := ta.client.CopyTask(ctx, &agent.Task{Command: "sh", Args: []string{"-c", "echo partial; echo bad >&2; exit 3"}}, &out)
	if err == nil || errors.Is(err, agent.ErrTaskTimedOut) || !strings.Contains(err.Error(), "bad") || out.String() != "partial\n" {
		t.Errorf("failing task: err=%v output=%q", err, out.String())
	}

	if err := ta.client.CopyTask(ctx, &agent.Task{Command: "/nonexistent/machbox-tool"}, io.Discard); err == nil {
		t.Error("missing command: no error")
	}

	// The timeout ends the task on time even when a child still holds
	// stdout open.
	out.Reset()
	start := time.Now()
	err = ta.client.CopyTask(ctx, &agent.Task{Command: "sh", Args: []string{"-c", "echo started; (sleep 30) & wait"}, Timeout: 1}, &out)
	if !errors.Is(err, agent.ErrTaskTimedOut) || out.String() != "started\n" {
		t.Errorf("timed-out task: err=%v output=%q", err, out.String())
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("timed-out task ended after %s, want ~1s", d)
	}
}

func TestOpenFile(t *testing.T) {
	ta := startAgent(t)
	ctx := context.Background()
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "out", "r.json"), []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	rc, err := ta.client.OpenFile(ctx, root, "out/r.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(got) != `{"ok":true}` {
		t.Errorf("content = %q, %v", got, err)
	}

	if _, err := ta.client.OpenFile(ctx, root, "missing.json"); !errors.Is(err, agent.ErrNotFound) {
		t.Errorf("missing file: err = %v, want agent.ErrNotFound", err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, name := range []string{"escape", "../secret", "out", "/etc/hosts", "fifo"} {
		if rc, err := ta.client.OpenFile(ctx, root, name); err == nil {
			_ = rc.Close()
			t.Errorf("OpenFile(%q) succeeded", name)
		} else if ctx.Err() != nil {
			t.Fatalf("OpenFile(%q) blocked", name)
		}
	}
	if _, err := ta.client.OpenFile(ctx, "relative", "x"); err == nil {
		t.Error("relative root accepted")
	}
}

func TestTaskEnvAndPath(t *testing.T) {
	ta := startAgent(t)
	ctx := context.Background()

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "hello-tool"), []byte("#!/bin/sh\necho \"tool $GREETING\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + bin + ":/usr/bin:/bin", "GREETING=hi"}

	out, err := ta.client.RunTask(ctx, &agent.Task{Command: "hello-tool", Env: env})
	if err != nil || out != "tool hi" {
		t.Errorf("task PATH lookup: %q, %v", out, err)
	}
	// Commands still see the task PATH.
	out, err = ta.client.RunTask(ctx, &agent.Task{Command: "sh", Args: []string{"-c", "hello-tool"}, Env: env})
	if err != nil || out != "tool hi" {
		t.Errorf("child PATH: %q, %v", out, err)
	}
	if _, err := ta.client.RunTask(ctx, &agent.Task{Command: "sh", Env: []string{"PATH=" + bin}}); err == nil ||
		!strings.Contains(err.Error(), "not found in task PATH") {
		t.Errorf("command outside task PATH: %v", err)
	}
}

func TestCombinedOutput(t *testing.T) {
	ta := startAgent(t)
	ctx := context.Background()
	script := []string{"-c", "echo out; echo err >&2"}

	var out strings.Builder
	if err := ta.client.CopyTask(ctx, &agent.Task{Command: "sh", Args: script, CombinedOutput: true}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "out\nerr\n" {
		t.Errorf("combined stream = %q", out.String())
	}

	out.Reset()
	if err := ta.client.CopyTask(ctx, &agent.Task{Command: "sh", Args: script}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "out\n" {
		t.Errorf("stdout-only stream = %q", out.String())
	}

	got, err := ta.client.RunTask(ctx, &agent.Task{Command: "sh", Args: script, CombinedOutput: true})
	if err != nil || got != "out\nerr" {
		t.Errorf("combined RunTask = %q, %v", got, err)
	}
}

func TestCheck(t *testing.T) {
	ta := startAgent(t)
	r, err := ta.client.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.AgentVersion != agent.AgentVersion || len(r.Features) != 1 || r.Features[0] != agent.FeatureFullDiskAccess {
		t.Errorf("report = %+v", r)
	}
}
