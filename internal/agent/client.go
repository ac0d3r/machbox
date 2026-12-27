package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/sanitize"

	"github.com/sirupsen/logrus"
)

// AgentVersion is the host↔guest agent revision shared by both sides.
// Kept in this package (not guest-agent) so host and guest can import the
// same constant without a circular dependency. Bump when the API changes
// incompatibly; unchanged values do not require `machbox vm setup` or
// re-importing the baseline.
const AgentVersion = "10"

// baseURL is the authority used for requests; the transport ignores it and
// always dials the guest over vsock.
const baseURL = "http://machbox-guest"

var (
	// ErrNotFound is returned when the guest has no such file.
	ErrNotFound = errors.New("not found")
	// ErrTaskTimedOut is returned by CopyTask when the task hit its timeout.
	ErrTaskTimedOut = errors.New("task timed out")
)

// DialFunc opens one vsock connection to the guest agent.
type DialFunc func(ctx context.Context) (net.Conn, error)

// CompatibleAgent reports whether a guest agent is usable with this host.
// Callers add how to fix it, which depends on what they were doing.
func CompatibleAgent(version string) error {
	if version == "" {
		return errors.New("guest agent did not report agent_version")
	}
	if version != AgentVersion {
		return fmt.Errorf("guest agent version %q incompatible with host agent %q", version, AgentVersion)
	}
	return nil
}

// Client talks to the guest agent's HTTP API over vsock. It is safe for
// concurrent use. Every request opens its own connection: dialing vsock is
// cheap, and nothing outlives a request (an agent restart, a cancelled
// context).
type Client struct {
	hc *http.Client
}

// NewClient returns a client that dials the guest with dial.
func NewClient(dial DialFunc) *Client {
	return &Client{hc: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx)
		},
		DisableCompression: true,
		DisableKeepAlives:  true,
	}}}
}

// WaitReady polls the guest until its agent answers or ctx is cancelled.
func WaitReady(ctx context.Context, dial DialFunc, interval time.Duration) (*Client, GuestInfo, error) {
	c := NewClient(dial)
	var last error
	for {
		info, err := c.Info(ctx)
		if err == nil {
			return c, info, nil
		}
		last = err
		logrus.Debugf("guest agent not ready: %v", err)
		select {
		case <-ctx.Done():
			return nil, GuestInfo{}, fmt.Errorf("%w (last: %w)", ctx.Err(), last)
		case <-time.After(interval):
		}
	}
}

// Info returns the guest's description, its text made safe to print and
// store.
func (c *Client) Info(ctx context.Context) (GuestInfo, error) {
	var info GuestInfo
	if err := c.doJSON(ctx, http.MethodGet, PathInfo, nil, &info); err != nil {
		return GuestInfo{}, fmt.Errorf("guest info: %w", err)
	}
	return info.sanitized(), nil
}

// sanitized returns info with every string the guest reported cleaned.
func (info GuestInfo) sanitized() GuestInfo {
	for _, f := range []*string{&info.Hostname, &info.Username, &info.OSName, &info.OSVersion,
		&info.BuildVersion, &info.AgentVersion, &info.ConsoleUser} {
		*f = sanitize.Line(*f, maxGuestField)
	}
	info.IPs = slices.Clone(info.IPs)
	for i, ip := range info.IPs {
		info.IPs[i] = sanitize.Line(ip, maxGuestField)
	}
	return info
}

// Guest paths of the workdir and the share. Every run boots a fresh
// snapshot and runs one job, so they are fixed. Both sit directly in /tmp:
// a parent only root can enter would lock out the user a step drops to.
var (
	workPath  = "/tmp/machbox-work"
	sharePath = "/tmp/machbox-share"
)

// workdirTimeout bounds SetWorkdir.
const workdirTimeout = time.Minute

// SetWorkdir tells the guest where to store files and mount the share.
func (c *Client) SetWorkdir(ctx context.Context) (WorkDir, error) {
	ctx, cancel := context.WithTimeout(ctx, workdirTimeout)
	defer cancel()
	wd := WorkDir{WorkPath: workPath, SharePath: sharePath}
	if err := c.doJSON(ctx, http.MethodPost, PathWorkDir, wd, nil); err != nil {
		return WorkDir{}, fmt.Errorf("set workdir: %w", err)
	}
	return wd, nil
}

// RunTask runs a task to completion and returns its trimmed stdout.
// Cancelling ctx kills the task in the guest.
func (c *Client) RunTask(ctx context.Context, task *Task) (string, error) {
	var res TaskResult
	if err := c.doJSON(ctx, http.MethodPost, PathExec, task, &res); err != nil {
		return "", fmt.Errorf("run task: %w", err)
	}
	if !res.OK {
		return "", fmt.Errorf("run task failed: %s", guestError(res.Error))
	}
	return strings.TrimSpace(res.Output), nil
}

// CopyTask runs a task to completion, copying its stdout to w as it is
// produced. Reaching the timeout is ErrTaskTimedOut; output written
// before it is kept. Cancelling ctx kills
// the task in the guest.
func (c *Client) CopyTask(ctx context.Context, task *Task, w io.Writer) error {
	resp, err := c.do(ctx, http.MethodPost, PathExecStream, task)
	if err != nil {
		return fmt.Errorf("start task: %w", err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("task output: %w", err)
	}
	t := resp.Trailer
	if t.Get(TrailerTaskTimedOut) == "true" {
		return ErrTaskTimedOut
	}
	if msg := t.Get(TrailerTaskError); msg != "" {
		return fmt.Errorf("task failed: %s", guestError(msg))
	}
	return nil
}

// OpenFile returns the contents of the regular file name (relative) inside
// the guest directory root. A missing file is reported as ErrNotFound.
func (c *Client) OpenFile(ctx context.Context, root, name string) (io.ReadCloser, error) {
	q := url.Values{"root": {root}, "path": {name}}
	resp, err := c.do(ctx, http.MethodGet, PathFiles+"?"+q.Encode(), nil) //nolint:bodyclose // returned to the caller
	if err != nil {
		return nil, fmt.Errorf("open guest file %s: %w", name, err)
	}
	return resp.Body, nil
}

// Check has the agent check the guest, in its own process: what it can
// read is what runs can.
func (c *Client) Check(ctx context.Context) (CheckReport, error) {
	var r CheckReport
	if err := c.doJSON(ctx, http.MethodGet, PathCheck, nil, &r); err != nil {
		return r, fmt.Errorf("guest check: %w", err)
	}
	return r, nil
}

// ExecTTY starts req on a new terminal in the guest and returns the
// connection carrying its frames. The caller closes it, which hangs up the
// session; ctx only bounds starting it.
func (c *Client) ExecTTY(ctx context.Context, req *TTYRequest) (io.ReadWriteCloser, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+PathTTY, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Connection", "Upgrade")
	hreq.Header.Set("Upgrade", UpgradeTTY)
	resp, err := c.hc.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("open terminal: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		return nil, fmt.Errorf("open terminal: %w", responseError(resp))
	}
	stream, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		_ = resp.Body.Close()
		return nil, errors.New("open terminal: the response body is not writable")
	}
	return stream, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	resp, err := c.do(ctx, method, path, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	// The guest may send anything: never decode more than a request may hold.
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxBody)).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// do sends a request and returns a 2xx response; other statuses become errors.
func (c *Client) do(ctx context.Context, method, path string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	return nil, responseError(resp)
}

// guestError makes an error the guest reported safe to print and store: it
// can end up on the user's terminal.
func guestError(msg string) string { return sanitize.Text(msg, maxGuestError) }

// responseError turns a failed response into an error, with the agent's
// message when the body has one.
func responseError(resp *http.Response) error {
	msg := resp.Status
	var ae APIError
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxBody)).Decode(&ae); err == nil && ae.Error != "" {
		msg = ae.Error
	}
	msg = guestError(msg)
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("guest agent: %s: %w", msg, ErrNotFound)
	}
	return fmt.Errorf("guest agent: %s", msg)
}

// LogGuest logs a guest that is ready, with its features in the words of vm
// list and plugin requirements. info comes from Info, already sanitized.
func LogGuest(info GuestInfo, features []string) {
	f := strings.Join(features, ",")
	if f == "" {
		f = "-"
	}
	ip := ""
	if len(info.IPs) > 0 {
		ip = ", ip " + strings.Join(info.IPs, ",")
	}
	logrus.Infof("guest ready: %s %s (%s), host %q, agent %s as %s%s, features: %s",
		info.OSName, info.OSVersion, info.BuildVersion, info.Hostname, info.AgentVersion, info.Username, ip, f)
	if info.Username != "root" {
		logrus.Warnf("guest agent running as non-root user: %s", info.Username)
	}
}

const (
	// maxGuestField caps a string the guest reports.
	maxGuestField = 256
	// maxGuestError caps an error it reports, which can carry a task's stderr.
	maxGuestError = 4 << 10
)
