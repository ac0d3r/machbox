package script

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/ac0d3r/machbox/internal/sanitize"

	"github.com/sirupsen/logrus"
)

const (
	maxRequestBody = 1 << 20
	// readTimeout and writeTimeout bound a request's body and its response:
	// a slow guest would hold its place in the queue.
	readTimeout  = 10 * time.Second
	writeTimeout = 30 * time.Second
	queueTimeout = 10 * time.Second

	// maxLogged bounds a service's lines in the log.
	maxLogged = 1000
)

// Every service shares these: the guest sends as many requests as it likes.
var (
	// queue holds the requests being served, waiting ones included.
	queue = make(chan struct{}, 64)
	// running holds those whose script runs.
	running = make(chan struct{}, 4)
)

// Handler answers each request with the script's handle function.
func (s Script) Handler() http.Handler { return &handler{script: s} }

type handler struct {
	script Script
	logged atomic.Int64
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A client that asks again must look the name up again (DNS rebinding).
	w.Header().Set("Connection", "close")
	select {
	case queue <- struct{}{}:
		defer func() { <-queue }()
	default:
		refuse(w, http.StatusServiceUnavailable)
		return
	}

	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(readTimeout))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
	if err != nil {
		status := http.StatusBadRequest
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		refuse(w, status)
		return
	}
	_ = rc.SetReadDeadline(time.Time{}) // else the request is cancelled then

	resp, logs, err := h.run(r.Context(), newRequest(r, string(body)))
	_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	for _, line := range logs {
		h.log(logrus.InfoLevel, r, line)
	}
	switch {
	case err == nil:
		resp.write(w)
	case errors.Is(err, errBusy):
		refuse(w, http.StatusServiceUnavailable)
	case errors.Is(err, context.Canceled): // the guest is gone
	default:
		h.log(logrus.WarnLevel, r, sanitize.Line(err.Error(), maxLogLine))
		refuse(w, http.StatusBadGateway)
	}
}

var errBusy = errors.New("too many requests")

// run runs the script once fewer than cap(running) others do.
func (h *handler) run(ctx context.Context, req *request) (*response, []string, error) {
	select {
	case running <- struct{}{}:
		defer func() { <-running }()
		return h.script.run(ctx, req)
	case <-time.After(queueTimeout):
		return nil, nil, errBusy
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func refuse(w http.ResponseWriter, status int) {
	http.Error(w, http.StatusText(status), status)
}

// log logs line, already clean, unless the service has logged too much.
func (h *handler) log(level logrus.Level, r *http.Request, line string) {
	switch n := h.logged.Add(1); {
	case n < maxLogged:
		logrus.StandardLogger().Logf(level, "http %s: %s", sanitize.Line(r.Host, 256), line)
	case n == maxLogged:
		logrus.Warnf("http: %s has logged %d lines; not logging further ones", h.script.Path, maxLogged)
	}
}
