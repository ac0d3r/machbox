// Package server is the guest agent's HTTP API, the same for every guest
// system: the guest side of internal/agent. The host never imports it but in
// tests.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
)

const (
	defaultTaskTimeout = 60 * time.Second
	// After a task is killed, Wait gives up on its stdout/stderr pipes after
	// this long; children it spawned (e.g. a sample's) may still hold them.
	taskWaitDelay = 2 * time.Second
)

// Server is the guest-agent HTTP API. The funcs are what depends on the
// guest system.
type Server struct {
	// Info describes the guest; the server adds its IPs.
	Info       func() (agent.GuestInfo, error)
	Check      func() (agent.CheckReport, error)
	MountShare func(sharePath string) error

	// LoginShell returns the login shell of user, a valid user name, for
	// terminal sessions.
	LoginShell func(user string) string
	// UserTempDir returns a user's own temporary directory, asked as that
	// user (cred; nil: the agent's own), for TMPDIR; nil or "" sets none.
	UserTempDir func(cred *syscall.Credential) string
}

// Serve handles requests until ctx is cancelled or the listener fails.
// Cancelling ctx also cancels running tasks.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	hs := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		_ = hs.Close()
	}()

	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler returns the agent's HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+agent.PathInfo, s.handleInfo)
	mux.HandleFunc("GET "+agent.PathCheck, s.handleCheck)
	mux.HandleFunc("POST "+agent.PathWorkDir, s.handleWorkDir)
	mux.HandleFunc("POST "+agent.PathExec, s.handleExec)
	mux.HandleFunc("POST "+agent.PathExecStream, s.handleExecStream)
	mux.HandleFunc("GET "+agent.PathFiles, s.handleFile)
	mux.HandleFunc("POST "+agent.PathTTY, s.handleTTY)
	return mux
}

// handleFile serves the regular file at path inside root. Tasks that touch
// a sample may have rewritten root, so the file is opened through os.Root:
// symlinks and ".." cannot reach outside it.
func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rootPath, name := q.Get("root"), q.Get("path")
	if !filepath.IsAbs(rootPath) || !filepath.IsLocal(name) {
		writeError(w, http.StatusBadRequest,
			fmt.Errorf("root must be absolute and path relative inside it (root=%q path=%q)", rootPath, name))
		return
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		writeFileError(w, err)
		return
	}
	defer root.Close()

	// Opening a FIFO without O_NONBLOCK waits for a writer.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		writeFileError(w, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeFileError(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, fmt.Errorf("%s is not a regular file", name))
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	// The file may change meanwhile; never send more than announced.
	_, _ = io.CopyN(w, f, info.Size())
}

func writeFileError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, fs.ErrNotExist) {
		status = http.StatusNotFound
	}
	writeError(w, status, err)
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	info, err := s.Info()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("collect guest info: %w", err))
		return
	}
	info.IPs = interfaceIPs()
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleCheck(w http.ResponseWriter, _ *http.Request) {
	r, err := s.Check()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("check guest: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, r)
}

func (s *Server) handleWorkDir(w http.ResponseWriter, r *http.Request) {
	var wd agent.WorkDir
	if !readJSON(w, r, &wd) {
		return
	}
	if wd.SharePath != "" {
		if err := s.MountShare(wd.SharePath); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("mount share: %w", err))
			return
		}
	}
	if wd.WorkPath != "" {
		// #nosec G301 -- processes a step drops to another user keep it as cwd.
		if err := os.MkdirAll(wd.WorkPath, 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("mkdir workdir: %w", err))
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	var task agent.Task
	if !readJSON(w, r, &task) {
		return
	}
	ctx, cancel := taskContext(r.Context(), &task)
	defer cancel()
	cmd := taskCommand(ctx, &task)

	run := cmd.Output
	if task.CombinedOutput {
		run = cmd.CombinedOutput
	}
	var ret agent.TaskResult
	if out, err := run(); err != nil {
		ret.Error = execErr(err)
		if task.CombinedOutput {
			ret.Error = fmt.Sprintf("%s (output: %s)", ret.Error, strings.TrimSpace(string(out)))
		}
	} else {
		ret.OK = true
		ret.Output = string(out)
	}
	writeJSON(w, http.StatusOK, ret)
}

// handleExecStream streams the task's stdout as the response body and
// reports how it ended in trailers, since the status line is already sent
// by then. A task that cannot be started is a plain HTTP error.
func (s *Server) handleExecStream(w http.ResponseWriter, r *http.Request) {
	var task agent.Task
	if !readJSON(w, r, &task) {
		return
	}
	ctx, cancel := taskContext(r.Context(), &task)
	defer cancel()

	cmd := taskCommand(ctx, &task)
	var stderr bytes.Buffer
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	cmd.Stderr = &stderr
	if task.CombinedOutput {
		cmd.Stderr = cmd.Stdout // the pipe's write end
	}
	if err := cmd.Start(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	w.Header().Set("Trailer", agent.TrailerTaskError+", "+agent.TrailerTaskTimedOut)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)

	// Killing the task does not end the read if a child it spawned still
	// holds stdout; closing our end on timeout/cancel does.
	go func() {
		<-ctx.Done()
		_ = stdout.Close()
	}()

	var copyErr error
	buf := make([]byte, 32*1024)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				copyErr = werr // host went away; ctx cancellation kills the task
				break
			}
			_ = rc.Flush()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				copyErr = err
			}
			break
		}
	}
	if copyErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()

	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	var msg string
	switch {
	case timedOut:
		msg = context.DeadlineExceeded.Error()
	case copyErr != nil:
		msg = copyErr.Error()
	case waitErr != nil:
		msg = waitErr.Error()
	}
	if msg != "" {
		if s := strings.TrimSpace(stderr.String()); s != "" {
			msg = fmt.Sprintf("%s (stderr: %s)", msg, s)
		}
	}
	w.Header().Set(agent.TrailerTaskError, msg)
	w.Header().Set(agent.TrailerTaskTimedOut, strconv.FormatBool(timedOut))
}

func taskContext(parent context.Context, task *agent.Task) (context.Context, context.CancelFunc) {
	timeout := defaultTaskTimeout
	if task.Timeout > 0 {
		timeout = time.Duration(task.Timeout) * time.Second
	}
	return context.WithTimeout(parent, timeout)
}

func taskCommand(ctx context.Context, task *agent.Task) *exec.Cmd {
	name := task.Command
	pathEnv, hasPath := lookupEnv(task.Env, "PATH")
	var lookErr error
	if hasPath && !strings.Contains(name, "/") {
		name, lookErr = lookPath(name, pathEnv)
	}
	// #nosec G204 -- guest-agent executes commands from the trusted host.
	cmd := exec.CommandContext(ctx, name, task.Args...)
	if lookErr != nil {
		cmd.Err = lookErr
	}
	if len(task.Env) > 0 {
		// Later entries win, so the task's values override the agent's.
		cmd.Env = append(os.Environ(), task.Env...)
	}
	cmd.Dir = task.WorkDir
	cmd.WaitDelay = taskWaitDelay
	return cmd
}

// lookupEnv returns the last value of key in env (KEY=VALUE entries).
func lookupEnv(env []string, key string) (string, bool) {
	val, found := "", false
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			val, found = v, true
		}
	}
	return val, found
}

// lookPath finds an executable name in the directories of pathEnv;
// exec.Command only searches the agent's own PATH.
func lookPath(name, pathEnv string) (string, error) {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return name, fmt.Errorf("%s: executable file not found in task PATH %q", name, pathEnv)
}

func execErr(err error) string {
	if eerr, ok := errors.AsType[*exec.ExitError](err); ok {
		return fmt.Sprintf("%s (stderr: %s)", err.Error(), strings.TrimSpace(string(eerr.Stderr)))
	}
	return err.Error()
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, agent.MaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("decode request: %w", err))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		fmt.Fprintf(os.Stderr, "write response: %v\n", err)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, agent.APIError{Error: err.Error()})
}
