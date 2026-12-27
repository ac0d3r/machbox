// Package logger sets up machbox's log.
package logger

import (
	"os"

	nested "github.com/antonfisher/nested-logrus-formatter"
	"github.com/sirupsen/logrus"
	"golang.org/x/term"
)

const TimeFormat = "2006-01-02T15:04:05.000Z0700"

type Config struct {
	Level string
	JSON  bool
}

// Init sets up logging to stderr, which keeps stdout for command output.
// An empty Level is info.
func Init(cfg Config) error {
	level := logrus.InfoLevel
	if cfg.Level != "" {
		var err error
		if level, err = logrus.ParseLevel(cfg.Level); err != nil {
			return err
		}
	}
	if cfg.JSON {
		logrus.SetFormatter(&logrus.JSONFormatter{TimestampFormat: TimeFormat})
	} else {
		logrus.SetFormatter(&nested.Formatter{
			TimestampFormat: TimeFormat,
			// Escape codes are for a terminal: a pipe or a file gets plain text.
			NoColors: !term.IsTerminal(int(os.Stderr.Fd())), // #nosec G115 -- a file descriptor
		})
	}
	logrus.SetLevel(level)
	logrus.SetOutput(os.Stderr)
	return nil
}
