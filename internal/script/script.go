// Package script answers HTTP requests with a plugin's JavaScript. It runs in
// machbox itself, in an interpreter without I/O, which starts over for each
// request and has limits on its time, memory and output.
package script

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/ac0d3r/machbox/internal/sanitize"
)

const (
	scriptTimeout = 4 * time.Second

	// maxLogs and maxLogLine bound what one request logs.
	maxLogs    = 32
	maxLogLine = 1 << 10
)

// Script is a JavaScript file of a plugin.
type Script struct {
	// Dir is the plugin directory, the only one the script reads files in.
	Dir string
	// Path is the script's, relative to Dir.
	Path string
}

// Check loads the script, without a request: it must compile, run and
// define handle.
func (s Script) Check(ctx context.Context) error {
	_, _, err := s.run(ctx, nil)
	return err
}

// run loads the script and, if req is not nil, answers it. The logs, safe to
// print, are also returned with an error, which may quote the guest.
func (s Script) run(ctx context.Context, req *request) (resp *response, logs []string, err error) {
	defer func() {
		// The engine recovers its own panics, but not the compiler's.
		if p := recover(); p != nil {
			resp, err = nil, fmt.Errorf("%s: panic: %v", s.Path, p)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, scriptTimeout)
	defer cancel()

	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	dir := &files{root: root, left: maxFiles}
	source, err := dir.read(s.Path)
	if err != nil {
		return nil, nil, err
	}
	log := func(line string) {
		if len(logs) < maxLogs {
			logs = append(logs, sanitize.Line(line, maxLogLine))
		}
	}
	e, err := load(ctx, s.Path, source, log, dir.read)
	if err != nil {
		return nil, logs, err
	}
	dir.closed = true
	if req == nil {
		return nil, logs, nil
	}
	resp, err = s.answer(e, req)
	return resp, logs, err
}

func (s Script) answer(e *engine, req *request) (*response, error) {
	in, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := e.handle(string(in))
	if err != nil {
		return nil, err
	}
	var resp response
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, fmt.Errorf("%s: handle's response: %w", s.Path, err)
	}
	if err := resp.check(); err != nil {
		return nil, fmt.Errorf("%s: handle's response: %w", s.Path, err)
	}
	return &resp, nil
}
