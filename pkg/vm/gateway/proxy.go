package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// ProxyDomain is the zone of the names proxies are served at; they resolve
// to the gateway, which serves them on port 80.
const ProxyDomain = "machbox.internal"

// AuthType names a preset of where a proxy puts the key.
type AuthType string

// The presets: each provider's own scheme.
const (
	AuthOpenAI    AuthType = "openai"
	AuthAnthropic AuthType = "anthropic"
	AuthGemini    AuthType = "gemini"
)

// aiCredentials are what the presets' clients may send instead.
var aiCredentials = []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"}

// Auth says where a proxy puts the key; the zero value puts none, passing
// the guest's own credentials.
type Auth struct {
	Key string
	// Header receives Prefix+Key, or Query receives Key, in place of the
	// guest's own value.
	Header string
	Prefix string
	Query  string
	// dropAI drops every AI provider's credential the guest sent.
	dropAI bool
}

// PresetAuth returns the preset t with key, or false if there is none.
func PresetAuth(t AuthType, key string) (Auth, bool) {
	switch t {
	case AuthOpenAI:
		return Auth{Key: key, Header: "Authorization", Prefix: "Bearer ", dropAI: true}, true
	case AuthAnthropic:
		return Auth{Key: key, Header: "X-Api-Key", dropAI: true}, true
	case AuthGemini:
		return Auth{Key: key, Header: "X-Goog-Api-Key", dropAI: true}, true
	}
	return Auth{}, false
}

// Proxy forwards the guest's requests for http://Host to Upstream (request
// paths appended), with Auth applied.
type Proxy struct {
	// Host is the name the guest uses, in lower case: ProxyDomain or a
	// name in it.
	Host     string
	Upstream *url.URL
	Auth     Auth
	// AllowLocal lets the proxy reach the host and its networks: its own
	// addresses, loopback, and private, link-local and shared networks.
	AllowLocal bool
}

// dnsName is Host relative to the zone the gateway's DNS answers.
func (px *Proxy) dnsName() string {
	return strings.TrimSuffix(px.Host, "."+zone)
}

// zone is the DNS zone holding ProxyDomain.
var zone = ProxyDomain[strings.LastIndexByte(ProxyDomain, '.')+1:]

// handler only ever connects to Upstream; redirects go back to the guest.
func (px *Proxy) handler() http.Handler {
	transport := http.DefaultTransport
	if !px.AllowLocal {
		transport = newLocalGuard().transport()
	}
	if px.Auth.Key != "" {
		transport = &scrubTransport{base: transport, key: keyPattern(px.Auth.Key)}
	}
	return &httputil.ReverseProxy{
		Rewrite:       px.rewrite,
		Transport:     transport,
		FlushInterval: -1, // SSE
		ModifyResponse: func(resp *http.Response) error {
			logrus.Debugf("proxy %s: %s %s: %s", px.Host, resp.Request.Method, clean(resp.Request.URL.Path), resp.Status)
			return nil
		},
		// Not stderr: a session may own the terminal.
		ErrorLog: log.New(debugLog{}, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// Path only: the query may hold the key.
			if !errors.Is(err, context.Canceled) {
				logrus.Warnf("proxy %s: %s %s: %v", px.Host, clean(r.Method), clean(r.URL.Path), err)
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// rewrite targets Upstream and puts the key in place of the guest's own.
func (px *Proxy) rewrite(r *httputil.ProxyRequest) {
	r.SetURL(px.Upstream)
	a := px.Auth
	if a.Key == "" {
		return
	}
	h := r.Out.Header
	var drop []string
	if a.dropAI {
		for _, name := range aiCredentials {
			h.Del(name)
		}
		drop = append(drop, "key")
	}
	switch {
	case a.Header != "":
		h.Set(a.Header, a.Prefix+a.Key)
	case a.Query != "":
		drop = append(drop, a.Query)
	}
	r.Out.URL.RawQuery = setQuery(r.Out.URL.RawQuery, drop, a.Query, a.Key)
}

// setQuery removes the parameters named drop from the raw query and, if
// name is set, appends name=value. The rest stays as the guest sent it:
// order, escaping and pairs url.ParseQuery would refuse.
func setQuery(raw string, drop []string, name, value string) string {
	var out []string
	if raw != "" {
		for _, pair := range strings.Split(raw, "&") {
			k, _, _ := strings.Cut(pair, "=")
			if uk, err := url.QueryUnescape(k); err == nil {
				k = uk
			}
			if !slices.Contains(drop, k) {
				out = append(out, pair)
			}
		}
	}
	if name != "" {
		out = append(out, url.QueryEscape(name)+"="+url.QueryEscape(value))
	}
	return strings.Join(out, "&")
}

// keyPlaceholder stands for the key in what the guest receives.
const keyPlaceholder = "machbox"

// keyPattern matches key as is or percent-encoded, wholly or in part, in
// either case of hex, a space also as +: however an upstream echoes it.
func keyPattern(key string) *regexp.Regexp {
	var b strings.Builder
	for _, r := range key {
		b.WriteString("(?:" + regexp.QuoteMeta(string(r)) + "|")
		for _, c := range []byte(string(r)) {
			fmt.Fprintf(&b, "(?i:%%%02X)", c)
		}
		if r == ' ' {
			b.WriteString(`|\+`)
		}
		b.WriteString(")")
	}
	return regexp.MustCompile(b.String())
}

// scrubTransport replaces the key wherever the upstream echoes it in a
// response header, 1xx and trailers included, as a redirect's Location
// does with a query key: the guest must never read it. A request with the
// placeholder gets the key again. Bodies pass as they are.
type scrubTransport struct {
	base http.RoundTripper
	key  *regexp.Regexp
}

func (t *scrubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Runs before the ReverseProxy's own hook, which copies the header.
	ctx := httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(_ int, h textproto.MIMEHeader) error {
			t.scrub(http.Header(h))
			return nil
		},
	})
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	t.scrub(resp.Header)
	// An upgraded connection's body must stay a ReadWriteCloser.
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body = &scrubBody{ReadCloser: resp.Body, resp: resp, t: t}
	}
	return resp, nil
}

func (t *scrubTransport) scrub(h http.Header) {
	for name, vals := range h {
		if name == "Content-Length" {
			continue
		}
		for i, v := range vals {
			vals[i] = t.key.ReplaceAllLiteralString(v, keyPlaceholder)
		}
	}
}

// scrubBody scrubs the trailers, which the ReverseProxy reads once it has
// closed the body.
type scrubBody struct {
	io.ReadCloser
	resp *http.Response
	t    *scrubTransport
}

func (b *scrubBody) Close() error {
	err := b.ReadCloser.Close()
	b.t.scrub(b.resp.Trailer)
	return err
}

// clean makes guest text safe to log: control characters (terminal
// escapes) are replaced and the length is capped.
func clean(s string) string {
	const maxLen = 256
	if len(s) > maxLen {
		s = s[:maxLen] + "…"
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

// proxies routes each request to the proxy for its Host.
type proxies map[string]http.Handler

func (ps proxies) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	h, ok := ps[strings.TrimSuffix(strings.ToLower(host), ".")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

func serveProxies(l net.Listener, pxs []*Proxy) *http.Server {
	ps := proxies{}
	for _, px := range pxs {
		ps[px.Host] = px.handler()
	}
	srv := &http.Server{
		Handler:           ps,
		ReadHeaderTimeout: 30 * time.Second,
		// Not stderr: a session may own the terminal.
		ErrorLog: log.New(debugLog{}, "", 0),
	}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logrus.Warnf("proxy: %v", err)
		}
	}()
	return srv
}

type debugLog struct{}

func (debugLog) Write(p []byte) (int, error) {
	// The server's messages may quote the guest's request.
	logrus.Debugf("proxy: %s", clean(string(bytes.TrimSpace(p))))
	return len(p), nil
}
