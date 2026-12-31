package script

import (
	"net/http"
	"strings"
)

// request is handle's argument.
type request struct {
	Method string `json:"method"`
	Host   string `json:"host"`
	// URL is the path and query as sent.
	URL  string `json:"url"`
	Path string `json:"path"`
	// Query has the first value of each parameter.
	Query map[string]string `json:"query"`
	// Headers are by name in lower case.
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

func newRequest(r *http.Request, body string) *request {
	req := &request{
		Method:  r.Method,
		Host:    r.Host,
		URL:     r.URL.RequestURI(),
		Path:    r.URL.Path,
		Query:   map[string]string{},
		Headers: map[string]string{},
		Body:    body,
	}
	for name, vals := range r.URL.Query() {
		req.Query[name] = vals[0]
	}
	for name, vals := range r.Header {
		sep := ", "
		if name == "Cookie" {
			sep = "; "
		}
		req.Headers[strings.ToLower(name)] = strings.Join(vals, sep)
	}
	return req
}
