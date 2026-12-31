package gateway

import (
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// proxyPort is where the proxies are served.
const proxyPort = 80

// Addr is the gateway's address, where the guest reaches its services.
const Addr = gatewayIP

// HTTPService is served to the guest at http://Host:Port.
type HTTPService struct {
	// Host is as in Record.
	Host    string
	Port    uint16
	Handler http.Handler
}

// matchHost returns what hosts has for name: its own entry, or that of the
// longest wildcard above it.
func matchHost[T any](hosts map[string]T, name string) (v T, ok bool) {
	if v, ok = hosts[name]; ok {
		return v, true
	}
	for {
		_, parent, more := strings.Cut(name, ".")
		if !more || parent == "" {
			return v, false
		}
		if v, ok = hosts["*."+parent]; ok {
			return v, true
		}
		name = parent
	}
}

// router routes each request to the handler for its Host.
type router map[string]http.Handler

func (rt router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	h, ok := matchHost(rt, strings.TrimSuffix(strings.ToLower(host), "."))
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

// routers are what opts serves over HTTP, by port of the gateway.
func routers(opts Options) map[uint16]router {
	ports := map[uint16]router{}
	add := func(port uint16, host string, h http.Handler) {
		if ports[port] == nil {
			ports[port] = router{}
		}
		ports[port][host] = h
	}
	for _, px := range opts.Proxies {
		add(proxyPort, px.Host, px.handler())
	}
	for _, s := range opts.HTTP {
		add(s.Port, s.Host, s.Handler)
	}
	return ports
}

func serveHTTP(l net.Listener, h http.Handler) *http.Server {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 30 * time.Second,
		// Not stderr: a session may own the terminal.
		ErrorLog: log.New(debugLog{}, "", 0),
	}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logrus.Warnf("http: %v", err)
		}
	}()
	return srv
}
