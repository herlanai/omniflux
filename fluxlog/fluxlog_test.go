package fluxlog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fluxlog"
	"github.com/rs/zerolog"
)

func TestAccess(t *testing.T) {
	var out bytes.Buffer
	log := fluxlog.New(&out).With().Str("service", "test").Logger()
	app := flux.Around(flux.Compile(
		flux.Route("GET /users/{id}", func(flux.Context) flux.Reply { return flux.Text(201, "ok") }),
		flux.Route("GET /failure", func(flux.Context) flux.Reply { panic("hidden") }),
	), fluxlog.Access(log, "/health"), flux.Recover)
	for _, path := range []string{"/health?x=1", "/users/private?secret=yes", "/missing", "/failure"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "private")
		app.ServeHTTP(httptest.NewRecorder(), r)
	}
	fluxlog.Slog(log).Info("ready", "port", 9000)
	if strings.Contains(out.String(), "private") || strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "hidden") || strings.Contains(out.String(), "/missing") {
		t.Fatal(out.String())
	}
	d := json.NewDecoder(&out)
	for i, want := range []struct {
		level, route string
		code, size   int
	}{
		{"info", "GET /users/{id}", 201, 2}, {"warn", "", 404, 19}, {"error", "GET /failure", 500, 0}, {"info", "", 0, 0},
	} {
		var e struct {
			Service, Level, Route, Time, Method, Message string
			Status, Bytes, Port                          int
			Duration                                     *int64 `json:"duration_ns"`
		}
		if err := d.Decode(&e); err != nil {
			t.Fatal(err)
		}
		if e.Service != "test" || e.Time == "" || e.Level != want.level || e.Route != want.route || e.Status != want.code || e.Bytes != want.size {
			t.Fatalf("%d: %+v", i, e)
		}
		if i < 3 && (e.Method != "GET" || e.Duration == nil || *e.Duration < 0) {
			t.Fatal(e)
		}
		if i == 3 && (e.Message != "ready" || e.Port != 9000) {
			t.Fatal(e)
		}
	}
	if err := d.Decode(new(any)); err != io.EOF {
		t.Fatal(err)
	}
}

func TestConcurrentAccess(t *testing.T) {
	var out bytes.Buffer
	log := fluxlog.New(&out)
	h := fluxlog.Access(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(204)
	}))
	var wg sync.WaitGroup
	for range 128 {
		wg.Go(func() { h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)) })
	}
	wg.Wait()
	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte{'\n'})
	if len(lines) != 128 {
		t.Fatal(len(lines))
	}
	for _, line := range lines {
		if !json.Valid(line) {
			t.Fatal(string(line))
		}
	}
	out.Reset()
	fluxlog.Access(log.Level(zerolog.ErrorLevel))(hNoContent()).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if out.Len() != 0 {
		t.Fatal(out.String())
	}
}

func hNoContent() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
}

func TestAbortedStream(t *testing.T) {
	var access flux.Access
	type key struct{}
	h := flux.Observe(func(ctx context.Context, event flux.Access) {
		if ctx.Value(key{}) != "trace" {
			t.Error("missing context")
		}
		access = event
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "part")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		panic(http.ErrAbortHandler)
	}))
	r := httptest.NewRequestWithContext(context.WithValue(t.Context(), key{}, "trace"), "GET", "/", nil)
	defer func() {
		if recover() != http.ErrAbortHandler || !access.Aborted || access.Status != 200 || access.Bytes != 4 {
			t.Fatal(access)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), r)
}

func TestBuffer(t *testing.T) {
	var out bytes.Buffer
	buf := fluxlog.NewBuffer(&out, 4096)
	log := fluxlog.New(buf)
	log.Info().Msg("pending")
	if out.Len() != 0 {
		t.Fatal("unexpected early write")
	}
	if err := buf.Flush(); err != nil || !json.Valid(out.Bytes()) {
		t.Fatal(err, out.String())
	}
	var group sync.WaitGroup
	for range 64 {
		group.Go(func() { log.Info().Msg("concurrent") })
		group.Go(func() {
			if err := buf.Flush(); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if err := buf.Flush(); err != nil || bytes.Count(out.Bytes(), []byte{'\n'}) != 65 {
		t.Fatal(err, out.String())
	}
	broken := fluxlog.NewBuffer(io.MultiWriter(shortWriter{}), 256)
	if _, err := broken.Write([]byte("line")); err != nil {
		t.Fatal(err)
	}
	if broken.Flush() != io.ErrShortWrite {
		t.Fatal("lost write error")
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return 0, io.ErrShortWrite }
