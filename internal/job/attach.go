package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/terminal"

	"github.com/sirupsen/logrus"
)

const (
	// sessionLog receives machbox's own log while the session owns the
	// terminal.
	sessionLog = "machbox.log"
	// prepareTimeout bounds setting up the guest for the session.
	prepareTimeout = 2 * time.Minute
)

// The terminal a session runs on; tests change them.
var (
	sessionIn            = os.Stdin
	sessionOut io.Writer = os.Stdout
)

// attach runs an attach step: args (empty: the login shell) in a login
// shell on a terminal the guest agent opens, as the console user in the
// workdir, with env. It returns when the session ends, with an error only
// if it could not open or broke; the command's exit status is the person's,
// and the run ending (ctx) ends the session, which is no failure either.
func (j *Job) attach(ctx context.Context, g Guest, wd agent.WorkDir, args, env []string) error {
	tg, ok := g.(terminal.Guest)
	if !ok {
		return errors.New("this guest cannot open a terminal")
	}
	var user string
	if j.Guest != nil {
		user = j.Guest.ConsoleUser
	}
	if !agent.ValidUserName(user) { // from the guest, which a sample may control
		return fmt.Errorf("guest console user %q is not a valid user name", user)
	}
	if err := giveWorkDir(ctx, g, user, wd.WorkPath); err != nil {
		return err
	}
	j.banner(os.Stderr, user, wd.WorkPath, args)
	restore, err := logTo(filepath.Join(j.Dir, sessionLog))
	if err != nil {
		return err
	}
	code, err := terminal.Run(ctx, tg, sessionIn, sessionOut, agent.TTYRequest{
		User:    user,
		Command: "/bin/sh",
		Args:    []string{"-c", sessionCommand(args)},
		WorkDir: wd.WorkPath,
		Env:     env,
	})
	restore()
	switch {
	case errors.Is(err, terminal.ErrDisconnected):
		fmt.Fprintln(os.Stderr)
		logrus.Info("session disconnected")
	case ctx.Err() != nil:
		fmt.Fprintln(os.Stderr)
		logrus.Info("session ended: the run is stopping")
	case err != nil:
		fmt.Fprintln(os.Stderr)
		return fmt.Errorf("session: %w", err)
	default:
		logrus.Infof("session ended (exit %d)", code)
	}
	return nil
}

// giveWorkDir gives the workdir to the console user, who the session runs as.
func giveWorkDir(ctx context.Context, g Guest, user, workDir string) error {
	err := runTask(ctx, g, &agent.Task{
		Command: "/bin/sh",
		Args: []string{"-c", `PATH=/usr/bin:/bin:/usr/sbin:/sbin; chown -R "$1:$(id -gn "$1")" "$2"`,
			"sh", user, workDir},
		Timeout: int(prepareTimeout / time.Second),
	})
	if err != nil {
		return fmt.Errorf("prepare the guest for the session: %w", err)
	}
	return nil
}

// sessionCommand is what /bin/sh runs in the workdir: the command in an
// interactive login shell, so its PATH is the user's; or that shell alone.
func sessionCommand(command []string) string {
	if len(command) == 0 {
		return `exec "$SHELL" -l`
	}
	quoted := make([]string, len(command))
	for i, a := range command {
		quoted[i] = shellQuote(a)
	}
	return `exec "$SHELL" -lic ` + shellQuote("exec "+strings.Join(quoted, " "))
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// banner tells the user the terminal now belongs to the guest.
func (j *Job) banner(w io.Writer, user, workDir string, command []string) {
	parts := []string{j.Baseline.Name, user, workDir}
	if len(command) > 0 {
		parts = append(parts, command[0])
	}
	if slices.ContainsFunc(j.Steps, func(r *StepRecord) bool {
		return r.Status == StatusFailed || r.Status == StatusTimedOut
	}) {
		parts = append(parts, "a step failed")
	}
	end := "exit"
	if len(command) > 0 {
		end = "quit " + filepath.Base(command[0])
	}
	if j.gui {
		end += " (closing the VM window ends the run)"
	}
	title := "── " + strings.Join(parts, " · ") + " "
	rule := strings.Repeat("─", 72)
	fmt.Fprintf(w, "\n%s%s\n   %s: end the session · ~.: disconnect\n   machbox log: %s\n%s\n",
		title, strings.Repeat("─", max(72-len([]rune(title)), 3)),
		end, filepath.Join(j.Dir, sessionLog), rule)
}

// logTo sends machbox's log to path until restore is called, so nothing
// but the session writes to the terminal during the session.
func logTo(path string) (restore func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- in the job directory
	if err != nil {
		return nil, err
	}
	l := logrus.StandardLogger()
	prev := l.Out
	l.SetOutput(f)
	return func() {
		l.SetOutput(prev)
		_ = f.Close()
	}, nil
}
