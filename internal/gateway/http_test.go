package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func reply(s string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) })
}

func TestRouters(t *testing.T) {
	ports := routers(Options{HTTP: []*HTTPService{
		{Host: "a.test", Port: 80, Handler: reply("a")},
		{Host: "*.w.test", Port: 8080, Handler: reply("wild")},
		{Host: "x.w.test", Port: 8080, Handler: reply("exact")},
	}})
	if len(ports) != 2 {
		t.Fatalf("%d ports, want 2", len(ports))
	}
	for _, tt := range []struct {
		port uint16
		host string
		want string // "" for 404
	}{
		{80, "a.test", "a"},
		{80, "A.test.", "a"},
		{80, "x.w.test", ""},
		{80, "192.168.127.1", ""},
		{8080, "x.w.test:8080", "exact"},
		{8080, "y.w.test:8080", "wild"},
		{8080, "z.x.w.test:8080", "wild"},
		{8080, "w.test:8080", ""},
		{8080, "a.test:8080", ""},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = tt.host
		rec := httptest.NewRecorder()
		ports[tt.port].ServeHTTP(rec, r)
		if tt.want == "" {
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s on %d: status %d, want 404", tt.host, tt.port, rec.Code)
			}
		} else if rec.Body.String() != tt.want {
			t.Errorf("%s on %d: %q, want %q", tt.host, tt.port, rec.Body, tt.want)
		}
	}
}

// A service's port opens, and no other.
func TestGatewayHTTPPorts(t *testing.T) {
	g, err := Start(Options{HTTP: []*HTTPService{
		{Host: "a.test", Port: 80, Handler: reply("a")},
		{Host: "b.test", Port: 80, Handler: reply("b")},
		{Host: "a.test", Port: 8080, Handler: reply("a")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.servers) != 2 {
		t.Errorf("%d servers, want 2", len(g.servers))
	}
	if err := g.Close(); err != nil {
		t.Error(err)
	}
	if g, err := Start(Options{HTTP: []*HTTPService{{Host: "a.test", Port: 53, Handler: reply("a")}}}); err == nil {
		_ = g.Close()
		t.Error("served on the DNS port")
	}
}
