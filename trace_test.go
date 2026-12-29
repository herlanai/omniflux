package omniflux_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	flux "github.com/herlanai/omniflux"
)

func validGenerated(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil && id == strings.ToLower(id) && id != strings.Repeat("0", 32)
}

func TestTraceHeaders(t *testing.T) {
	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	const parent = "00-" + id + "-00f067aa0ba902b7-01"
	app := flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		c.Set("trace_id", "ignored")
		if c.TraceID() == "" || c.Get("trace_id") != c.TraceID() || c.RequestID() != "independent" || flux.TraceID(c.Request.Context()) != c.TraceID() {
			t.Fatal("missing or mutable trace ID")
		}
		return flux.Text(200, c.TraceID())
	}))
	for _, tc := range []struct {
		name         string
		parents, ids []string
		want         string
	}{
		{"generated", nil, nil, ""},
		{"existing", nil, []string{"edge-42.x_Y"}, "edge-42.x_Y"},
		{"parent", []string{parent}, []string{"fallback"}, id},
		{"zero parent", []string{"00-" + id + "-0000000000000000-01"}, []string{"fallback"}, "fallback"},
		{"zero trace", []string{"00-" + strings.Repeat("0", 32) + "-00f067aa0ba902b7-01"}, nil, ""},
		{"bad flags", []string{parent[:53] + "gg"}, nil, ""},
		{"duplicate parent", []string{parent, parent}, nil, ""},
		{"duplicate id", nil, []string{"a", "b"}, ""},
		{"long", nil, []string{strings.Repeat("a", 65)}, ""},
		{"unsafe", nil, []string{"abc\r\nx: y"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("X-Request-ID", "independent")
			for _, v := range tc.parents {
				r.Header.Add("traceparent", v)
			}
			for _, v := range tc.ids {
				r.Header.Add("X-Trace-ID", v)
			}
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			got := w.Result().Header.Get("X-Trace-ID")
			if got != w.Body.String() || tc.want != "" && got != tc.want || tc.want == "" && !validGenerated(got) {
				t.Fatalf("returned %q with body %q", got, w.Body)
			}
		})
	}
}

func TestTraceAcrossLayers(t *testing.T) {
	var seen []string
	record := func(ctx context.Context) { seen = append(seen, flux.TraceID(ctx)) }
	observe := flux.Observe(func(ctx context.Context, e flux.Access) {
		record(ctx)
		if e.TraceID != flux.TraceID(ctx) || e.Route != "POST /echo" {
			t.Fatal(e)
		}
	})
	standard := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			record(r.Context())
			r.Header.Set("X-Trace-ID", "changed")
			next.ServeHTTP(w, r)
		})
	}
	native := func(c flux.Context, next flux.Next) flux.Reply {
		record(c)
		res := next(c)
		record(c)
		return res
	}
	inner := flux.Define("nested", "Nested", func(ctx context.Context, in string) (string, error) {
		record(ctx)
		return flux.FromContext(ctx).TraceID(), nil
	})
	op := flux.DefineContext("echo", "Echo", func(c flux.Context, in string) (string, error) {
		record(c)
		child, cancel := context.WithCancel(c)
		defer cancel()
		return inner.Call(child, in)
	}).CheckContext(func(c flux.Context, _ string) error { record(c); return nil })
	h := flux.Around(flux.Compile(flux.AcceptJSON("/echo", op).Through(native, flux.MaxBody(100), native)), standard, observe)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/echo", strings.NewReader(`"x"`)))
	id := w.Result().Header.Get(flux.TraceHeader)
	if !validGenerated(id) || w.Body.String() != `"`+id+`"` || len(seen) != 9 {
		t.Fatal(w, seen)
	}
	for _, got := range seen {
		if got != id {
			t.Fatalf("%q != %q", got, id)
		}
	}
	seen = nil
	local, err := op.Call(t.Context(), "x")
	if err != nil || !validGenerated(local) || local == id || len(seen) != 3 || seen[0] != local || seen[1] != local || seen[2] != local {
		t.Fatal(local, seen, err)
	}
}

func TestTraceErrorLogs(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	fail := flux.DefineContext("fail", "Fail", func(c flux.Context, in string) (string, error) {
		c.Logger().Info("business")
		return "", errors.New("failure")
	})
	app := flux.Around(flux.Compile(
		flux.AcceptJSON("/fail", fail),
		flux.GET("/panic", func(flux.Context) flux.Reply { panic("failure") }),
		flux.GET("/early", func(flux.Context) flux.Reply { t.Fatal("expected rejection"); return flux.Reply{} }).Through(func(c flux.Context, _ flux.Next) flux.Reply { return flux.Text(401, c.TraceID()) }),
	), flux.AccessLog(nil), flux.Recover)
	for _, tc := range []struct {
		method, path  string
		status, lines int
	}{
		{"POST", "/fail", 500, 3}, {"GET", "/panic", 500, 2}, {"GET", "/early", 401, 1}, {"GET", "/missing", 404, 1}, {"POST", "/panic", 405, 1},
	} {
		logs.Reset()
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`"test"`)))
		id := w.Result().Header.Get(flux.TraceHeader)
		if !validGenerated(id) || w.Code != tc.status || bytes.Count(logs.Bytes(), []byte{'\n'}) != tc.lines {
			t.Fatal(w, logs.String())
		}
		for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte{'\n'}) {
			var entry map[string]any
			if json.Unmarshal(line, &entry) != nil || entry["trace_id"] != id {
				t.Fatalf("%s: %s", tc.path, line)
			}
		}
	}
}

func TestTraceIsolation(t *testing.T) {
	app := flux.Compile(
		flux.HTTP("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(flux.TraceID(r.Context())))
		})),
		flux.GET("/native", func(c flux.Context) flux.Reply {
			return flux.Text(200, flux.TraceID(c.Request.Context()))
		}),
	)
	var ids sync.Map
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			path := []string{"/", "/native"}[i%2]
			r := httptest.NewRequest("GET", path, nil)
			for range 64 {
				w := httptest.NewRecorder()
				app.ServeHTTP(w, r)
				id := w.Body.String()
				if _, dup := ids.LoadOrStore(id, true); dup || !validGenerated(id) || w.Result().Header.Get(flux.TraceHeader) != id {
					t.Errorf("bad trace %q", id)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestTraceBatches(t *testing.T) {
	app := flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		return flux.Text(200, c.TraceID())
	}))
	req := httptest.NewRequest("GET", "/", nil)
	seen := make(map[string]bool)
	check := func(id string) {
		t.Helper()
		if !validGenerated(id) || seen[id] {
			t.Fatalf("invalid or repeated ID %q", id)
		}
		seen[id] = true
	}
	// Interleave independent entry points across more than one stream's
	// seed interval. An inbound ID must never enter the generated batches.
	for i := range 5000 {
		check(flux.NewContext(context.Background(), flux.Local, nil).TraceID())
		if i%11 == 0 {
			req.Header.Set(flux.TraceHeader, "from-edge")
		} else {
			req.Header.Del(flux.TraceHeader)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		id := w.Header().Get(flux.TraceHeader)
		if id != w.Body.String() || (i%11 == 0 && id != "from-edge") {
			t.Fatalf("iteration %d returned ID %q and body %q", i, id, w.Body.String())
		}
		if i%11 != 0 {
			check(id)
		}
	}
}

// Native middleware and the endpoint may share a temporary request, but
// derived Go contexts, independent request clones and response headers must
// remain valid across subsequent calls.
func TestNativeTraceLifetime(t *testing.T) {
	type key struct{}
	var saved context.Context
	var clone *http.Request
	var calls int
	mw := func(c flux.Context, next flux.Next) flux.Reply {
		if c.TraceID() != flux.TraceID(c.Request.Context()) || c.Value(key{}) != "parent" {
			t.Fatal("trace or parent value missing")
		}
		reply := next(c)
		if c.Request.Pattern != "GET /{id}" || c.Request.URL.Path != "/42" {
			t.Fatal("request released before middleware returned")
		}
		return reply
	}
	app := flux.Compile(flux.GET("/{id}", func(c flux.Context) flux.Reply {
		if calls == 0 {
			saved = c.Request.Context()
			clone = c.Request.Clone(saved)
		}
		calls++
		return flux.Text(200, c.TraceID())
	}).Through(mw))
	parent, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "parent"))
	defer cancel()
	req := httptest.NewRequestWithContext(parent, "GET", "/42", nil)
	first := httptest.NewRecorder()
	app.ServeHTTP(first, req)
	id := first.Body.String()
	for range 32 {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		if w.Body.String() == id || w.Body.String() != w.Header().Get(flux.TraceHeader) {
			t.Fatal("reused trace")
		}
	}
	cancel()
	if req.Context() != parent || flux.TraceID(parent) != "" || saved.Err() != context.Canceled ||
		flux.TraceID(saved) != id || clone.URL.Path != "/42" || flux.TraceID(clone.Context()) != id ||
		first.Header().Get(flux.TraceHeader) != id || !validGenerated(id) {
		t.Fatal("request, trace or cancellation leaked across calls")
	}
}

func TestTraceHTTPBoundary(t *testing.T) {
	// A standard layer can hand the request to another goroutine that
	// continues after the outer call returns, as http.TimeoutHandler does.
	var captured *http.Request
	layer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captured = r
			next.ServeHTTP(w, r)
		})
	}
	app := flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		return flux.Text(200, c.TraceID())
	}).Through(layer))
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if captured == nil || captured.Pattern != "GET /" || flux.TraceID(captured.Context()) != w.Body.String() {
		t.Fatal("released the request passed to an HTTP layer")
	}
}

func TestTraceHeaderMutation(t *testing.T) {
	var saved context.Context
	app := flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		saved = c.Request.Context()
		return flux.Text(200, c.TraceID())
	}))
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	w.Header()[flux.TraceHeader][0] = "overwritten"
	if id := flux.TraceID(saved); id != w.Body.String() || !validGenerated(id) {
		t.Fatal("response header mutation changed the request trace")
	}
}

func TestWithoutHTTPTrace(t *testing.T) {
	handler := func(c flux.Context) flux.Reply {
		if c.Pattern() != "GET /items/{id}" || c.Path("id") != "42" {
			t.Fatalf("missing route metadata: %q", c.Pattern())
		}
		return flux.Text(200, c.TraceID())
	}
	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, flux.TraceID(r.Context()))
	})
	app := flux.Compile(flux.GET("/items/{id}", handler))
	plain := app.WithoutHTTPTrace()
	if !plain.NativeOnly() || !app.NativeOnly() {
		t.Fatal("trace configuration changed transport selection")
	}
	for _, tc := range []struct {
		h            http.Handler
		method, path string
		status       int
		traced       bool
	}{
		{plain, "GET", "/items/42", 200, false},
		{plain.NativeHandler("GET", "/items/42"), "GET", "/items/42", 200, false},
		{plain, "GET", "/missing", 404, false},
		{plain, "POST", "/items/42", 405, false},
		{plain.WithFallback(fallback), "GET", "/missing", 200, false},
		{app.WithFallback(fallback).WithoutHTTPTrace(), "GET", "/missing", 200, false},
		{flux.Around(plain), "GET", "/items/42", 200, true},
		{app.WithFallback(fallback), "GET", "/missing", 200, true},
		{app, "GET", "/items/42", 200, true},
		{app, "POST", "/items/42", 405, true},
		{app, "GET", "/missing", 404, true},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set(flux.TraceHeader, "edge-42")
		w := httptest.NewRecorder()
		tc.h.ServeHTTP(w, r)
		want := ""
		if tc.traced {
			want = "edge-42"
		}
		if w.Code != tc.status || w.Header().Get(flux.TraceHeader) != want || tc.status == 200 && w.Body.String() != want {
			t.Errorf("%s %s, traced=%t: %d %v %q", tc.method, tc.path, tc.traced, w.Code, w.Header(), w.Body.String())
		}
	}
}

func TestNativeMultipartCleanup(t *testing.T) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("upload", "test.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write([]byte("test")); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	var file *multipart.FileHeader
	app := flux.Compile(flux.POST("/", func(c flux.Context) flux.Reply {
		if err := c.Request.ParseMultipartForm(0); err != nil {
			t.Fatal(err)
		}
		f := c.Request.MultipartForm
		t.Cleanup(func() { _ = f.RemoveAll() })
		file = f.File["upload"][0]
		return flux.Empty(204)
	}))
	r := httptest.NewRequest("POST", "/", &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	app.ServeHTTP(httptest.NewRecorder(), r)
	if f, err := file.Open(); err == nil {
		f.Close()
		t.Fatal("temporary upload survived native request cleanup")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
