package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/plugin"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// Layout of the read-only share. Tools read file inputs in place; one that
// needs to change an input copies it into the workdir itself.
const (
	sharePlugin = "plugin"
	shareInputs = "inputs"
)

// A sample controls the guest once it runs, including the agent: nothing
// the guest sends is trusted to be small or to arrive in time.
const (
	// MaxOutputSize caps a step output copied back from the guest.
	MaxOutputSize = 512 << 20

	mkdirTimeout = time.Minute
	pullTimeout  = 10 * time.Minute
	maxErrorLen  = 4 << 10
)

var (
	// maxLogSize caps a step log; output beyond it is dropped.
	maxLogSize int64 = 64 << 20
	// hostGrace is how long past a task's timeout the host waits for the
	// guest agent to end it before giving up itself.
	hostGrace = 30 * time.Second
)

// Guest is the part of the guest agent a job uses; *agent.Client
// implements it.
type Guest interface {
	RunTask(ctx context.Context, task *agent.Task) (string, error)
	CopyTask(ctx context.Context, task *agent.Task, stdout io.Writer) error
	OpenFile(ctx context.Context, root, name string) (io.ReadCloser, error)
}

// share lays out the plugin directory and file inputs for the guest;
// shareCopy puts a host path into the share at a relative name.
func (j *Job) share(shareCopy func(hostPath, name string) error) error {
	if err := shareCopy(j.plugin.Dir, sharePlugin); err != nil {
		return err
	}
	for _, in := range j.workflow.Inputs {
		if hostPath := j.Inputs[in.Name]; in.Type == plugin.InputFile && hostPath != "" {
			if err := shareCopy(hostPath, inputPath(in.Name, hostPath)); err != nil {
				return fmt.Errorf("input %s: %w", in.Name, err)
			}
		}
	}
	return nil
}

// inputPath keeps the original file name (tools may care about it) under a
// per-input directory, so two inputs with the same name do not collide.
func inputPath(name, hostPath string) string {
	return path.Join(shareInputs, name, filepath.Base(hostPath))
}

// execute runs the workflow's steps in the guest workdir. echo, if not
// nil, also receives every step's stdout.
func (j *Job) execute(ctx context.Context, g Guest, wd agent.WorkDir, echo io.Writer) error {
	vars := plugin.Vars{
		Inputs:    map[string]string{},
		Outputs:   map[string]string{},
		Statuses:  map[string]string{},
		PluginDir: path.Join(wd.SharePath, sharePlugin),
	}
	for _, in := range j.workflow.Inputs {
		val := j.Inputs[in.Name]
		if in.Type == plugin.InputFile && val != "" {
			val = path.Join(wd.SharePath, inputPath(in.Name, val))
		}
		vars.Inputs[in.Name] = val
	}
	// Validation only lets steps reference earlier ones. The path is passed
	// even if that step was skipped or failed; tools check it exists.
	for _, st := range j.workflow.Steps {
		if st.Output != "" {
			vars.Outputs[st.ID] = st.Output
		}
	}
	if err := j.prepare(ctx, g, wd); err != nil {
		return err
	}

	var firstErr error
	for i, st := range j.workflow.Steps {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rec := j.Steps[i]
		if !st.When.Runs(firstErr != nil) || (st.Attach.Enabled && j.skipAttach) {
			rec.Status = StatusSkipped
			vars.Statuses[st.ID] = string(rec.Status)
			j.trySave()
			if st.Attach.Enabled && j.skipAttach {
				logrus.Warnf("step %s: skipped: a session needs a terminal on stdin and stdout", st.ID)
			} else {
				logrus.Infof("step %s: skipped", st.ID)
			}
			continue
		}
		err := j.runStep(ctx, g, wd, st, rec, vars, echo)
		vars.Statuses[st.ID] = string(rec.Status)
		if err != nil && !st.ContinueOnError && firstErr == nil {
			firstErr = fmt.Errorf("step %s: %w", st.ID, err)
		}
		if st.Attach.Enabled && ctx.Err() != nil {
			// Closing the window, SIGHUP or SIGTERM ended the session, and
			// with it the run: the job keeps the result so far.
			return firstErr
		}
	}
	return firstErr
}

// prepare creates the directories outputs are written to.
func (j *Job) prepare(ctx context.Context, g Guest, wd agent.WorkDir) error {
	var dirs []string
	for _, st := range j.workflow.Steps {
		if d := path.Dir(st.Output); st.Output != "" && d != "." {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) > 0 {
		if err := runTask(ctx, g, &agent.Task{
			Command: "/bin/mkdir",
			Args:    append([]string{"-p", "--"}, dirs...),
			WorkDir: wd.WorkPath,
			Timeout: int(mkdirTimeout / time.Second),
		}); err != nil {
			return fmt.Errorf("create output directories: %w", err)
		}
	}
	return nil
}

func (j *Job) runStep(ctx context.Context, g Guest, wd agent.WorkDir, st *plugin.Step,
	rec *StepRecord, vars plugin.Vars, echo io.Writer) (err error) {
	start := time.Now()
	rec.StartedAt = &start
	rec.Status = StatusRunning
	j.trySave() // a session can last hours: show it running
	defer func() {
		end := time.Now()
		rec.FinishedAt = &end
		switch {
		case err == nil:
			rec.Status = StatusSucceeded
			logrus.Infof("step %s: succeeded (%s)", st.ID, end.Sub(start).Round(time.Second))
		case errors.Is(err, agent.ErrTaskTimedOut):
			rec.Status = StatusTimedOut
		default:
			rec.Status = StatusFailed
		}
		if err != nil {
			// Error text can carry guest output (stderr).
			rec.Error = sanitize(err.Error())
			err = &stepError{msg: rec.Error, err: err}
			logrus.Errorf("step %s: %s: %s", st.ID, rec.Status, rec.Error)
		}
		j.trySave()
	}()

	args, err := st.Args(vars)
	if err != nil {
		return err
	}
	env, err := st.Environ(j.workflow.Env, vars)
	if err != nil {
		return err
	}
	switch {
	case !st.Attach.Enabled:
		logrus.Infof("step %s: %s", st.ID, strings.Join(args, " "))
	case len(args) == 0:
		logrus.Infof("step %s: attach: the login shell", st.ID)
	default:
		logrus.Infof("step %s: attach: %s", st.ID, strings.Join(args, " "))
	}
	if len(args) > 0 && !path.IsAbs(args[0]) && strings.Contains(args[0], "/") {
		args[0] = path.Join(vars.PluginDir, args[0])
	}
	if st.Attach.Enabled {
		err = j.attach(ctx, g, wd, args, env)
	} else {
		err = j.task(ctx, g, wd, st, rec, args, env, echo)
	}

	// A failed step may still have written (part of) its output; it is
	// collected so later steps and the user can look at it.
	if st.Output != "" && ctx.Err() == nil {
		out, pullErr := j.pullOutput(ctx, g, wd, st.Output)
		switch {
		case pullErr == nil:
			rec.Output = out
		case err == nil:
			err = pullErr
		case !errors.Is(pullErr, agent.ErrNotFound):
			logrus.Warnf("step %s: %v", st.ID, pullErr)
		}
	}
	return err
}

// task runs a run step: args as a task in the workdir, its output in the
// step's log.
func (j *Job) task(ctx context.Context, g Guest, wd agent.WorkDir, st *plugin.Step,
	rec *StepRecord, args, env []string, echo io.Writer) error {
	rec.Log = path.Join(logsDir, st.ID+".log")
	// #nosec G304 -- inside the job directory; step ids are validated identifiers.
	logf, err := os.Create(filepath.Join(j.Dir, filepath.FromSlash(rec.Log)))
	if err != nil {
		return fmt.Errorf("create step log: %w", err)
	}
	defer logf.Close()
	var stdout io.Writer = logf
	if echo != nil {
		stdout = io.MultiWriter(logf, &termWriter{w: echo})
	}
	capped := &capWriter{w: stdout, n: maxLogSize}
	j.trySave()

	timeout := (st.TimeoutOrDefault() + time.Second - 1) / time.Second * time.Second
	taskCtx, cancel := context.WithTimeout(ctx, timeout+hostGrace)
	err = g.CopyTask(taskCtx, &agent.Task{
		Command:        args[0],
		Args:           args[1:],
		WorkDir:        wd.WorkPath,
		Timeout:        int(timeout / time.Second),
		Env:            env,
		CombinedOutput: true,
	}, capped)
	if err != nil && ctx.Err() == nil && errors.Is(taskCtx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("%w: the guest did not end the task within %s", agent.ErrTaskTimedOut, timeout+hostGrace)
	}
	cancel()
	if capped.dropped > 0 {
		fmt.Fprintf(logf, "\n[machbox: log truncated at %d bytes, %d bytes dropped]\n", maxLogSize, capped.dropped)
		logrus.Warnf("step %s: log truncated at %d bytes", st.ID, maxLogSize)
	}
	return err
}

// pullOutput copies the guest file name (relative to the workdir) to the
// job's outputs directory and returns its path relative to the job dir.
func (j *Job) pullOutput(ctx context.Context, g Guest, wd agent.WorkDir, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	rc, err := g.OpenFile(ctx, wd.WorkPath, name)
	if err != nil {
		return "", fmt.Errorf("collect output: %w", err)
	}
	defer rc.Close()

	rel := path.Join(outputsDir, name)
	dst := filepath.Join(j.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".pull-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // no-op after rename

	n, err := io.Copy(tmp, io.LimitReader(rc, MaxOutputSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return "", fmt.Errorf("collect output %s: %w", name, err)
	case n > MaxOutputSize:
		return "", fmt.Errorf("output %s is larger than %d bytes", name, int64(MaxOutputSize))
	}
	// Mark it like a download, so macOS checks it before it is opened or run.
	quarantine := fmt.Sprintf("0081;%08x;machbox;", time.Now().Unix())
	if err := unix.Setxattr(tmp.Name(), "com.apple.quarantine", []byte(quarantine), 0); err != nil {
		return "", fmt.Errorf("quarantine output %s: %w", name, err)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", err
	}
	return rel, nil
}

// runTask runs a short preparation task, also enforcing its timeout on
// the host.
func runTask(ctx context.Context, g Guest, task *agent.Task) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(task.Timeout)*time.Second+hostGrace)
	defer cancel()
	_, err := g.RunTask(ctx, task)
	return err
}

// capWriter passes the first n bytes to w and drops the rest, so a task
// flooding its output keeps running but cannot fill the host disk.
type capWriter struct {
	w       io.Writer
	n       int64
	dropped int64
}

func (c *capWriter) Write(p []byte) (int, error) {
	keep := p
	if int64(len(keep)) > c.n {
		keep = keep[:max(c.n, 0)]
	}
	k, err := c.w.Write(keep)
	c.n -= int64(k)
	if err != nil {
		return k, err
	}
	c.dropped += int64(len(p) - len(keep))
	return len(p), nil
}

// termWriter passes guest output to a terminal with control characters
// (C0 except \t and \n, DEL, and UTF-8 encoded C1) replaced, so the output
// cannot drive the terminal with escape sequences.
type termWriter struct {
	w       io.Writer
	pending bool // the previous Write ended with 0xC2, a possible C1 lead byte
}

func (t *termWriter) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p)+1)
	if t.pending {
		out = append(out, 0xC2)
		t.pending = false
	}
	for i := 0; i < len(p); i++ {
		b := p[i]
		switch {
		case b == 0xC2 && i == len(p)-1:
			t.pending = true
			continue
		case b == 0xC2 && p[i+1] >= 0x80 && p[i+1] <= 0x9F:
			b = '?'
			i++
		case len(out) > 0 && out[len(out)-1] == 0xC2 && b >= 0x80 && b <= 0x9F:
			out[len(out)-1] = '?'
			continue
		case b < 0x20 && b != '\t' && b != '\n', b == 0x7F:
			b = '?'
		}
		out = append(out, b)
	}
	if _, err := t.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// sanitize makes guest-controlled text safe to store and print: control
// characters (terminal escapes) are replaced and the length is capped.
func sanitize(s string) string {
	if len(s) > maxErrorLen {
		s = s[:maxErrorLen] + "… (truncated)"
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

func (j *Job) trySave() {
	if err := j.save(); err != nil {
		logrus.Warnf("%v", err)
	}
}

// stepError is a step's error with its text sanitized (it can carry guest
// output); it still wraps the cause, such as context.Canceled.
type stepError struct {
	msg string
	err error
}

func (e *stepError) Error() string { return e.msg }
func (e *stepError) Unwrap() error { return e.err }
