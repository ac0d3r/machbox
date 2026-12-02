package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"

	"github.com/sirupsen/logrus"
)

const (
	// sessionLog receives machbox's own log while the session owns the
	// terminal.
	sessionLog = "machbox.log"
	// prepareTimeout bounds setting up the guest for the session.
	prepareTimeout = 2 * time.Minute
)

// session is what attach needs to know about the job.
type session struct {
	guest    ttyGuest
	user     string // the guest's console user
	workDir  string
	command  []string // empty: the login shell
	baseline string
	gui      bool
}

// attach runs the terminal session of machbox run --attach on a terminal
// the guest agent opens, as the console user in the workdir. It returns
// when the session ends or ctx is cancelled (the VM stopped).
func (j *Job) attach(ctx context.Context, s *session) error {
	if !agent.ValidUserName(s.user) { // from the guest, which a sample may control
		return fmt.Errorf("guest console user %q is not a valid user name", s.user)
	}
	if err := giveWorkDir(ctx, s.guest, s.user, s.workDir); err != nil {
		return err
	}
	j.banner(os.Stderr, s)
	restore, err := logTo(filepath.Join(j.Dir, sessionLog))
	if err != nil {
		return err
	}
	argv := []string{"/bin/sh", "-c", sessionCommand(s.command)}
	code, err := runTTY(ctx, s.guest, os.Stdin, os.Stdout, s.user, s.workDir, argv, nil)
	restore()
	switch {
	case errors.Is(err, errDisconnected):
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
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	_, err := g.RunTask(ctx, &agent.Task{
		Command: "/bin/sh",
		Args: []string{"-c", `u=$1 wd=$2; /usr/sbin/chown -R "$u:$(/usr/bin/id -gn "$u")" "$wd"`,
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
func (j *Job) banner(w io.Writer, s *session) {
	parts := []string{s.baseline, s.user, s.workDir}
	if len(s.command) > 0 {
		parts = append(parts, s.command[0])
	}
	if j.Status == StatusFailed {
		parts = append(parts, "job failed")
	}
	end := "exit"
	if len(s.command) > 0 {
		end = "quit " + filepath.Base(s.command[0])
	}
	if s.gui {
		end += " or close the VM window"
	}
	title := "── " + strings.Join(parts, " · ") + " "
	rule := strings.Repeat("─", 72)
	fmt.Fprintf(w, "\n%s%s\n   %s: end the session and discard the VM · ~.: disconnect\n   machbox log: %s\n%s\n",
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
