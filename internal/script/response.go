package script

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const maxBody = 4 << 20 // of a response

// response is what handle returns.
type response struct {
	// Status is 200 if 0.
	Status  int               `json:"status"`
	Headers map[string]values `json:"headers"`
	Body    string            `json:"body"`
}

// values is one header's: a string, or a list to send it more than once.
type values []string

func (v *values) UnmarshalJSON(data []byte) error {
	// Pointers tell null, which is refused, from "".
	var one *string
	if json.Unmarshal(data, &one) == nil && one != nil {
		*v = values{*one}
		return nil
	}
	var many []*string
	if json.Unmarshal(data, &many) != nil || many == nil || slices.Contains(many, nil) {
		return errors.New("a header must be a string or a list of strings")
	}
	for _, s := range many {
		*v = append(*v, *s)
	}
	return nil
}

var (
	// headerRe: an HTTP token, as header names are.
	headerRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")
	// reservedHeaders frame the response, which the server does.
	reservedHeaders = []string{"Connection", "Content-Length", "Keep-Alive", "Trailer", "Transfer-Encoding", "Upgrade"}
)

func (r *response) check() error {
	if r.Status != 0 && (r.Status < 200 || r.Status > 599) {
		return fmt.Errorf("status %d is not from 200 to 599", r.Status)
	}
	for name, vals := range r.Headers {
		if !headerRe.MatchString(name) {
			return fmt.Errorf("%q is not a header name", name)
		}
		if slices.Contains(reservedHeaders, http.CanonicalHeaderKey(name)) {
			return fmt.Errorf("header %s is set by the server", name)
		}
		for _, v := range vals {
			if strings.ContainsFunc(v, func(c rune) bool { return c < 0x20 && c != '\t' || c == 0x7f }) {
				return fmt.Errorf("header %s holds control characters", name)
			}
		}
	}
	if len(r.Body) > maxBody {
		return fmt.Errorf("the body is larger than %d MiB", maxBody>>20)
	}
	return nil
}

func (r *response) write(w http.ResponseWriter) {
	h := w.Header()
	for name, vals := range r.Headers {
		for _, v := range vals {
			h.Add(name, v)
		}
	}
	if r.Status != 0 {
		w.WriteHeader(r.Status)
	}
	// The guest may be gone.
	_, _ = w.Write([]byte(r.Body)) // #nosec G705 -- the plugin decides what the guest gets
}
