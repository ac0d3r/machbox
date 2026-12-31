package script

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
)

func newScript(t *testing.T, source string) Script {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"s/a.js": source, "page.html": "<p>hi", "bin": "\xff\xfe"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	return Script{Dir: dir, Path: "s/a.js"}
}

type reply struct {
	status int
	header http.Header
	closed bool
	body   string
}

func serve(t *testing.T, h http.Handler, method, url, body string) reply {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, err := http.NewRequest(method, srv.URL+url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "a.test"
	req.Header.Set("X-One", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header, resp.Close, string(data)}
}

func TestHandler(t *testing.T) {
	s := newScript(t, `
const PAGE = file("page.html");
let count = 0;
function handle(req) {
  count++;
  if (req.path === "/page") return response(PAGE, { headers: { "Content-Type": "text/html", "Set-Cookie": ["a=1", "b=2"] } });
  if (req.path === "/empty") return response(undefined, { status: 204 });
  log("got", req.body, { n: count });
  return response(JSON.stringify([req.method, req.host, req.url, req.path, req.query.q, req.headers["x-one"], req.body, count]), { status: 201 });
}`)
	if err := s.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	logs := test.NewGlobal()
	h := s.Handler()
	for range 2 { // count starts over: no state is kept
		resp := serve(t, h, http.MethodPost, "/a%20b?q=1&q=2", "é\x1b[2J")
		want := `["POST","a.test","/a%20b?q=1&q=2","/a b","1","1","é\u001b[2J",1]`
		if resp.status != 201 || resp.body != want {
			t.Errorf("%d %s, want 201 %s", resp.status, resp.body, want)
		}
		if !resp.closed {
			t.Error("the connection stays open")
		}
	}
	if e := logs.LastEntry(); e == nil || e.Message != `http a.test: got é?[2J {"n":1}` {
		t.Errorf("logged %+v", e)
	}
	resp := serve(t, h, http.MethodGet, "/page", "")
	if resp.body != "<p>hi" || resp.header.Get("Content-Type") != "text/html" || len(resp.header["Set-Cookie"]) != 2 {
		t.Errorf("page: %+v", resp)
	}
	if resp := serve(t, h, http.MethodGet, "/empty", ""); resp.status != 204 || resp.body != "" {
		t.Errorf("empty: %+v", resp)
	}
	if resp := serve(t, h, http.MethodPost, "/", strings.Repeat("a", maxRequestBody+1)); resp.status != http.StatusRequestEntityTooLarge {
		t.Errorf("large body: %+v", resp)
	}
}

// What fails a script before the VM starts.
func TestCheck(t *testing.T) {
	const ok = "\nfunction handle(req) { return response('') }"
	for _, tt := range []struct{ name, source, want string }{
		{"const", "const handle = (req) => response('')", ""},
		{"no io", "if ([typeof fetch, typeof require, typeof process, typeof setTimeout].some((t) => t !== 'undefined')) throw 1" + ok, ""},
		{"syntax", "function handle(req) {\n  return (;\n}", "s/a.js:2:"},
		{"no handle", "function handler() {}", "no function handle"},
		{"throws", "\nnull.x" + ok, "s/a.js:2:"},
		{"outside", "file('../x')" + ok, "escapes"},
		{"link", "file('link')" + ok, "escapes"},
		{"directory", "file('s')" + ok, "not a file"},
		{"missing", "file('none.html')" + ok, "none.html"},
		{"binary", "file('bin')" + ok, "not UTF-8"},
		{"eval", "eval('1')" + ok, "EvalError"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := newScript(t, tt.source).Check(context.Background())
			switch {
			case tt.want == "" && err != nil:
				t.Error(err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("error %v, want %q", err, tt.want)
			}
		})
	}
	if err := (Script{Dir: t.TempDir(), Path: "none.js"}).Check(context.Background()); err == nil {
		t.Error("a missing script passed")
	}
}

// The place of an error is the script's, not machbox's own code, whatever the
// script is called.
func TestErrorPlace(t *testing.T) {
	s := newScript(t, "")
	s.Path = "e.js"
	if err := os.WriteFile(filepath.Join(s.Dir, s.Path), []byte("function f() {\n  response(1);\n}\nf()"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "(at f (e.js:2:") {
		t.Errorf("error %v", err)
	}
}

// A failure costs its own request, whose client is not told why.
func TestHandleErrors(t *testing.T) {
	for _, tt := range []struct{ name, body, want string }{
		{"throws", "return req.x.y", "s/a.js:1:"},
		{"nothing", "", "must return response"},
		{"object body", "return response({a: 1})", "must be a string"},
		{"plain object body", "return {body: 1}", "response"},
		{"option", "return response('', {header: {}})", "unknown option header"},
		{"status", "return response('', {status: 101})", "status 101"},
		{"header value", "return response('', {headers: {a: 1}})", "string or a list"},
		{"header null", "return response('', {headers: {a: null}})", "string or a list"},
		{"header null in a list", "return response('', {headers: {a: ['b', null]}})", "string or a list"},
		{"header split", "return response('', {headers: {a: 'b\\r\\nc: d'}})", "control characters"},
		{"header name", "return response('', {headers: {'a b': 'c'}})", "not a header name"},
		{"length", "return response('', {headers: {'content-length': '5'}})", "set by the server"},
		{"large", "return response('a'.repeat(5e6))", "larger than 4 MiB"},
		{"file", "return response(file('page.html'))", "top of the script"},
		{"async", "return Promise.resolve(response(''))", "async"},
		{"loop", "for (;;);", "took longer"},
		{"memory", "const a = []; for (;;) a.push('x'.repeat(1e4) + a.length)", "memory"},
		{"recursion", "return handle(req)", "RangeError"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScript(t, "function handle(req) { "+tt.body+" }")
			resp, _, err := s.run(context.Background(), &request{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("response %+v, error %v, want %q", resp, err, tt.want)
			}
		})
	}

	logs := test.NewGlobal()
	resp := serve(t, newScript(t, "function handle() { throw new Error('secret') }").Handler(), http.MethodGet, "/", "")
	if resp.status != http.StatusBadGateway || strings.Contains(resp.body, "secret") {
		t.Errorf("%+v", resp)
	}
	if e := logs.LastEntry(); e == nil || e.Level != logrus.WarnLevel || !strings.Contains(e.Message, "secret") {
		t.Errorf("logged %+v", e)
	}
}

func TestDemo(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/plugins/demo-linux")
	if err != nil {
		t.Fatal(err)
	}
	logs := test.NewGlobal()
	h := Script{Dir: dir, Path: "services/attack.js"}.Handler()
	if resp := serve(t, h, http.MethodGet, "/", ""); resp.status != 200 || !strings.Contains(resp.body, "<title>attacker</title>") {
		t.Errorf("page: %+v", resp)
	}
	if resp := serve(t, h, http.MethodPost, "/stolen", "victim"); resp.status != 204 {
		t.Errorf("stolen: %+v", resp)
	}
	if e := logs.LastEntry(); e == nil || e.Message != "http a.test: stolen: victim" {
		t.Errorf("logged %+v", e)
	}
}

func TestCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	if _, _, err := newScript(t, "function handle() { for (;;); }").run(ctx, &request{}); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("stopped after %s", d)
	}
}

// More requests than run at once all get their answer.
func TestConcurrent(t *testing.T) {
	srv := httptest.NewServer(newScript(t, "function handle(req) { return response(req.path) }").Handler())
	defer srv.Close()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			resp, err := http.Get(srv.URL + "/x")
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if body, _ := io.ReadAll(resp.Body); string(body) != "/x" {
				t.Errorf("%d %q", resp.StatusCode, body)
			}
		})
	}
	wg.Wait()
	if len(running) != 0 || len(queue) != 0 {
		t.Errorf("%d running and %d queued left", len(running), len(queue))
	}
}

// Requests past the queue are refused, not kept.
func TestQueueFull(t *testing.T) {
	for range cap(queue) {
		queue <- struct{}{}
	}
	defer func() {
		for range cap(queue) {
			<-queue
		}
	}()
	if resp := serve(t, newScript(t, "function handle() { return response('') }").Handler(), http.MethodGet, "/", ""); resp.status != http.StatusServiceUnavailable {
		t.Errorf("%+v", resp)
	}
}

func TestLogLimit(t *testing.T) {
	logs := test.NewGlobal()
	s := newScript(t, "function handle() { for (let i = 0; i < 100; i++) log('x'.repeat(5000)); return response('') }")
	serve(t, s.Handler(), http.MethodGet, "/", "")
	if n := len(logs.Entries); n != maxLogs {
		t.Errorf("%d lines, want %d", n, maxLogs)
	}
	if n := len(logs.LastEntry().Message); n > maxLogLine+50 {
		t.Errorf("a line of %d bytes", n)
	}
	h := &handler{script: s}
	h.logged.Store(maxLogged - 1)
	serve(t, h, http.MethodGet, "/", "")
	if n := len(logs.Entries); n != maxLogs+1 {
		t.Errorf("%d lines past the limit, want 1", n-maxLogs)
	}
}
