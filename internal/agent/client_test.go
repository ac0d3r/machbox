package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCompatibleAgent(t *testing.T) {
	if err := CompatibleAgent(AgentVersion); err != nil {
		t.Fatalf("matching agent version: %v", err)
	}
	if CompatibleAgent("") == nil {
		t.Fatal("empty agent version should fail")
	}
	if CompatibleAgent(AgentVersion+".x") == nil {
		t.Fatal("mismatched agent version should fail")
	}
}

func TestWaitReadyTimesOut(t *testing.T) {
	dial := func(context.Context) (net.Conn, error) { return nil, errors.New("down") }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := WaitReady(ctx, dial, 10*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

// An agent from before /v1/check: setup waits until it is updated.
func TestCheckWithoutAgentSupport(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	c := NewClient(func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	})
	if _, err := c.Check(context.Background()); err == nil {
		t.Error("check succeeded against an agent without it")
	}
}

func TestGuestInfoSanitized(t *testing.T) {
	in := GuestInfo{
		Hostname:    "mac\x1b]0;pwned\x07",
		ConsoleUser: "user\u009b",
		OSVersion:   strings.Repeat("1", maxGuestField+10),
		IPs:         []string{"192.168.127.2\n"},
	}
	got := in.sanitized()
	if got.Hostname != "mac?]0;pwned?" || got.ConsoleUser != "user?" || got.IPs[0] != "192.168.127.2?" {
		t.Errorf("sanitized = %+v", got)
	}
	if got.OSVersion != strings.Repeat("1", maxGuestField)+"…" {
		t.Errorf("OSVersion not capped: %d bytes", len(got.OSVersion))
	}
	if in.IPs[0] != "192.168.127.2\n" {
		t.Error("sanitized changed the original's IPs")
	}
}

// Whatever way the guest reports an error, its text cannot drive the user's
// terminal.
func TestGuestErrorsSanitized(t *testing.T) {
	const evil = "bad\x1b]0;pwned\x07\u009b2J"
	mux := http.NewServeMux()
	mux.HandleFunc(PathWorkDir, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(APIError{Error: evil + strings.Repeat("x", 2*maxGuestError)})
	})
	mux.HandleFunc(PathExec, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(TaskResult{Error: evil})
	})
	// By hand: net/http's server would not send control characters.
	mux.HandleFunc(PathExecStream, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: "+TrailerTaskError+
			"\r\n\r\n0\r\n"+TrailerTaskError+": "+evil+"\r\n\r\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewClient(func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	})

	_, workdirErr := c.SetWorkdir(t.Context())
	_, taskErr := c.RunTask(t.Context(), &Task{Command: "x"})
	for name, err := range map[string]error{
		"workdir": workdirErr,
		"task":    taskErr,
		"stream":  c.CopyTask(t.Context(), &Task{Command: "x"}, io.Discard),
	} {
		if err == nil || !strings.Contains(err.Error(), "bad") {
			t.Errorf("%s: err = %v, want the guest's message", name, err)
			continue
		}
		if strings.ContainsAny(err.Error(), "\x1b\x07\u009b") || len(err.Error()) > maxGuestError+200 {
			t.Errorf("%s: unsafe error of %d bytes: %.80q", name, len(err.Error()), err)
		}
	}
}

// An agent that takes the request but never answers does not hold the host.
func TestSetWorkdirTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewClient(func(context.Context) (net.Conn, error) {
			host, guest := net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, guest) }()
			return host, nil
		})
		if _, err := c.SetWorkdir(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}
