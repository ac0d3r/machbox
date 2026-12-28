package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLocalUpstream(t *testing.T) {
	for in, want := range map[string]bool{
		"http://127.0.0.1:11434":    true,
		"http://localhost:4000":     true,
		"http://[::1]:4000":         true,
		"http://192.168.1.10":       true,
		"http://10.0.0.1":           true,
		"http://100.64.0.1":         true,
		"http://169.254.169.254":    true,
		"http://0.0.0.0:80":         true,
		"https://api.anthropic.com": false, // a name: checked when dialed
		"https://93.184.215.14":     false,
	} {
		u, _ := url.Parse(in)
		if got := LocalUpstream(u); got != want {
			t.Errorf("LocalUpstream(%s) = %v, want %v", in, got, want)
		}
	}
}

// Without AllowLocal, nothing on the host or its networks is dialed,
// whether named by address or by a name resolving there.
func TestProxyRefusesLocal(t *testing.T) {
	setEnvProxy(t, nil)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	defer upstream.Close()
	port := upstream.URL[strings.LastIndexByte(upstream.URL, ':'):]

	for _, base := range []string{upstream.URL, "http://localhost" + port} {
		u, _ := url.Parse(base)
		rec := httptest.NewRecorder()
		(&Proxy{Host: ProxyDomain, Upstream: u}).handler().ServeHTTP(rec,
			httptest.NewRequest(http.MethodGet, "http://"+ProxyDomain+"/", nil))
		if rec.Code != http.StatusBadGateway {
			t.Errorf("%s: status %d, want 502", base, rec.Code)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("upstream reached %d times", hits.Load())
	}
}

// The host's own proxy is dialed even on its loopback; the upstream it
// would reach is checked instead.
func TestProxyThroughHostProxy(t *testing.T) {
	var got atomic.Value
	hostProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.URL.String())
	}))
	defer hostProxy.Close()
	pu, _ := url.Parse(hostProxy.URL)
	setEnvProxy(t, pu)

	for base, want := range map[string]int{
		"http://93.184.215.14/v1": http.StatusOK,         // public: through the host's proxy
		"http://10.0.0.1/v1":      http.StatusBadGateway, // private: never asked
	} {
		got.Store("")
		u, _ := url.Parse(base)
		rec := httptest.NewRecorder()
		(&Proxy{Host: ProxyDomain, Upstream: u}).handler().ServeHTTP(rec,
			httptest.NewRequest(http.MethodGet, "http://"+ProxyDomain+"/models", nil))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", base, rec.Code, want)
		}
		reached := got.Load().(string)
		if want == http.StatusOK && reached != base+"/models" {
			t.Errorf("%s: host proxy got %q", base, reached)
		}
		if want != http.StatusOK && reached != "" {
			t.Errorf("%s: host proxy asked for %s", base, reached)
		}
	}
}

// setEnvProxy makes the host's proxy u (none if nil) for the test.
func setEnvProxy(t *testing.T, u *url.URL) {
	t.Helper()
	old := envProxy
	envProxy = func(*http.Request) (*url.URL, error) { return u, nil }
	t.Cleanup(func() { envProxy = old })
}
