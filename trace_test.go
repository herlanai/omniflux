package omniflux_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	app := flux.Compile(flux.HTTP("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(flux.TraceID(r.Context())))
	})))
	var ids sync.Map
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			r := httptest.NewRequest("GET", "/", nil)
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
