package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sirupsen/logrus/hooks/test"
)

func TestProxyAuth(t *testing.T) {
	var got *http.Request
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	base, _ := url.Parse(upstream.URL + "/api")
	preset := func(t AuthType) Auth {
		a, _ := PresetAuth(t, "real")
		return a
	}

	tests := []struct {
		name   string
		auth   Auth
		target string
		header map[string]string
		want   map[string]string
		query  string
	}{
		{"anthropic", preset(AuthAnthropic), "/v1/messages", map[string]string{"Authorization": "Bearer dummy"},
			map[string]string{"X-Api-Key": "real", "Authorization": ""}, ""},
		{"openai", preset(AuthOpenAI), "/v1/chat/completions", map[string]string{"X-Api-Key": "dummy"},
			map[string]string{"Authorization": "Bearer real", "X-Api-Key": ""}, ""},
		{"gemini", preset(AuthGemini), "/v1beta/models?key=dummy&alt=sse", nil,
			map[string]string{"X-Goog-Api-Key": "real", "Authorization": ""}, "alt=sse"},
		{"none sent", preset(AuthOpenAI), "/v1/models?b=2&a=1", nil,
			map[string]string{"Authorization": "Bearer real"}, "b=2&a=1"},
		{"header", Auth{Key: "real", Header: "X-Apikey"}, "/files?key=k",
			map[string]string{"X-Apikey": "dummy", "Authorization": "Bearer guest"},
			map[string]string{"X-Apikey": "real", "Authorization": "Bearer guest"}, "key=k"},
		{"prefix", Auth{Key: "real", Header: "Authorization", Prefix: "token "}, "/repos", nil,
			map[string]string{"Authorization": "token real"}, ""},
		{"query", Auth{Key: "real", Query: "apikey"}, "/v1?apikey=dummy&x=1", nil,
			map[string]string{"Authorization": ""}, "x=1&apikey=real"},
		{"query as sent", Auth{Key: "r e&al", Query: "api key"}, "/v1?z=1&api%20key=dummy&a=%20,", nil,
			nil, "z=1&a=%20,&api+key=r+e%26al"},
		{"no key", Auth{}, "/v1/models", map[string]string{"X-Api-Key": "guest"},
			map[string]string{"X-Api-Key": "guest", "Authorization": ""}, ""},
	}
	for _, tt := range tests {
		px := &Proxy{Host: ProxyDomain, Upstream: base, Auth: tt.auth, AllowLocal: true}
		h := px.handler()
		req := httptest.NewRequest(http.MethodPost, "http://"+ProxyDomain+tt.target, strings.NewReader("{}"))
		for k, v := range tt.header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || got == nil {
			t.Fatalf("%s: status %d", tt.name, rec.Code)
		}
		path, _, _ := strings.Cut(tt.target, "?")
		if want := "/api" + path; got.URL.Path != want {
			t.Errorf("%s: path %s, want %s", tt.name, got.URL.Path, want)
		}
		if got.Host != base.Host {
			t.Errorf("%s: host %s, want %s", tt.name, got.Host, base.Host)
		}
		for k, v := range tt.want {
			if got.Header.Get(k) != v {
				t.Errorf("%s: %s = %q, want %q", tt.name, k, got.Header.Get(k), v)
			}
		}
		if got.URL.RawQuery != tt.query {
			t.Errorf("%s: query %q, want %q", tt.name, got.URL.RawQuery, tt.query)
		}
		got = nil
	}
}

// Each request goes to the proxy for its Host, and only to that.
func TestProxyRouting(t *testing.T) {
	upstream := func(name string) *url.URL {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, name+" "+r.Header.Get("X-Key"))
		}))
		t.Cleanup(srv.Close)
		u, _ := url.Parse(srv.URL)
		return u
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := serveHTTP(l, routers(Options{Proxies: []*Proxy{
		{Host: "vt." + ProxyDomain, Upstream: upstream("vt"), Auth: Auth{Key: "vt-key", Header: "X-Key"}, AllowLocal: true},
		{Host: ProxyDomain, Upstream: upstream("ai"), Auth: Auth{Key: "ai-key", Header: "X-Key"}, AllowLocal: true},
	}})[proxyPort])
	defer srv.Close()

	for host, want := range map[string]string{
		"vt." + ProxyDomain:          "200 vt vt-key",
		"VT." + ProxyDomain + ".:80": "200 vt vt-key",
		ProxyDomain:                  "200 ai ai-key",
		"gh." + ProxyDomain:          "404",
		"api.example.com":            "404",
		"":                           "404",
	} {
		req, _ := http.NewRequest(http.MethodGet, "http://"+l.Addr().String()+"/x", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		got := strconv.Itoa(resp.StatusCode)
		if resp.StatusCode == http.StatusOK {
			got += " " + string(body)
		}
		if got != want {
			t.Errorf("host %q: %s, want %s", host, got, want)
		}
	}

}

// A key the upstream echoes in a header, in any encoding, 1xx and
// trailers included, does not reach the guest.
func TestProxyScrubsKey(t *testing.T) {
	const key = "s3cr/et+ ab=="
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.URL.Query().Get("apikey")
		w.Header().Set("Link", "</x?k="+url.QueryEscape(got)+">")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("Location", r.URL.String())
		w.Header().Set("X-Lower", "a/"+strings.ToLower(url.PathEscape(got)))
		w.Header().Set("X-Partial", "s3cr%2fet+%20ab==")
		w.Header().Set("Trailer", "X-Echo")
		w.WriteHeader(http.StatusMovedPermanently)
		_, _ = io.WriteString(w, "moved")
		w.Header().Set("X-Echo", got)
	}))
	defer upstream.Close()
	base, _ := url.Parse(upstream.URL + "/v3")
	px := &Proxy{Host: ProxyDomain, Upstream: base, Auth: Auth{Key: key, Query: "apikey"}, AllowLocal: true}
	srv := httptest.NewServer(px.handler())
	defer srv.Close()

	var early []string
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		Got1xxResponse: func(_ int, h textproto.MIMEHeader) error {
			early = append(early, h.Get("Link"))
			return nil
		},
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/files?apikey=x", nil)
	req.Host = ProxyDomain
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusMovedPermanently || len(early) != 1 || resp.Trailer.Get("X-Echo") == "" {
		t.Fatalf("status %d, 1xx %q, trailer %v", resp.StatusCode, early, resp.Trailer)
	}
	seen := strings.Join(early, " ")
	for _, h := range []http.Header{resp.Header, resp.Trailer} {
		for name, vals := range h {
			seen += " " + name + ": " + strings.Join(vals, ",")
		}
	}
	for _, part := range []string{"s3cr", "S3CR"} {
		if strings.Contains(seen, part) {
			t.Errorf("the key reaches the guest: %s", seen)
		}
	}
	if loc := resp.Header.Get("Location"); loc != "/v3/files?apikey="+keyPlaceholder {
		t.Errorf("Location %s", loc)
	}
}

// Guest paths are logged without control characters.
func TestProxyLogsCleanPath(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	base, _ := url.Parse(upstream.URL)
	upstream.Close() // refused

	logs := test.NewGlobal()
	(&Proxy{Host: ProxyDomain, Upstream: base, AllowLocal: true}).handler().ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "http://"+ProxyDomain+"/%1b%5b2J%0aWARN%20fake", nil))
	if len(logs.Entries) == 0 {
		t.Fatal("nothing logged")
	}
	for _, e := range logs.Entries {
		if strings.ContainsAny(e.Message, "\x1b\n") {
			t.Errorf("log has control characters: %q", e.Message)
		}
	}
}

// A failed Start returns an error, not a panic.
func TestGatewayStartError(t *testing.T) {
	if _, err := Start(Options{Capture: filepath.Join(t.TempDir(), "missing", "network.pcap")}); err == nil {
		t.Error("started")
	}
}

// The stack cannot dial itself: only start and close are checked.
func TestGatewayWithProxy(t *testing.T) {
	base, _ := url.Parse("https://api.example.com")
	g, err := Start(Options{Proxies: []*Proxy{
		{Host: ProxyDomain, Upstream: base},
		{Host: "vt." + ProxyDomain, Upstream: base, Auth: Auth{Key: "k", Header: "X-Apikey"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.servers) != 1 {
		t.Error("no proxy server")
	}
	if err := g.Close(); err != nil {
		t.Error(err)
	}
}

// A failed request's log does not show the key.
func TestProxyErrorHidesKey(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	base, _ := url.Parse(upstream.URL)
	upstream.Close() // refused

	logs := test.NewGlobal()
	rec := httptest.NewRecorder()
	(&Proxy{Host: ProxyDomain, Upstream: base, Auth: Auth{Key: "secret", Query: "key"}, AllowLocal: true}).handler().ServeHTTP(rec,
		httptest.NewRequest(http.MethodGet, "http://"+ProxyDomain+"/v1beta/models?key=dummy", nil))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502", rec.Code)
	}
	if len(logs.Entries) == 0 {
		t.Fatal("nothing logged")
	}
	for _, e := range logs.Entries {
		if strings.Contains(e.Message, "secret") {
			t.Errorf("log shows the key: %s", e.Message)
		}
	}
}
