package fluxlog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fluxlog"
	"github.com/herlanai/omnilog"
)

func TestAccess(t *testing.T) {
	var out bytes.Buffer
	log := fluxlog.New(&out).With(slog.String("service", "test"))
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
	log.SetLevel(omnilog.ErrorLevel)
	fluxlog.Access(log)(hNoContent()).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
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

func TestTraceLogs(t *testing.T) {
	var out bytes.Buffer
	log := fluxlog.New(&out)
	logger := fluxlog.Slog(log)
	previous := slog.Default()
	slog.SetDefault(logger)
	defer slog.SetDefault(previous)
	app := flux.Around(flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		log.Info().Ctx(c).Msg("omnilog")
		derived, cancel := context.WithCancel(c.Context)
		defer cancel()
		log.Info().Ctx(derived).Msg("derived")
		slog.InfoContext(derived, "derived slog")
		log.Bind(derived).Info().Ctx(c).Msg("bound native")
		slog.InfoContext(c, "slog")
		c.Logger().Info("bound")
		c.Logger().InfoContext(c, "bound with context")
		logger.With("service", "api").InfoContext(c, "service")
		slog.New(fluxlog.TraceHandler(slog.NewJSONHandler(&out, nil))).InfoContext(c, "custom")
		return flux.Empty(204)
	})), fluxlog.Access(log), flux.AccessLog(logger))
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	want := w.Result().Header.Get(flux.TraceHeader)
	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte{'\n'})
	if len(lines) != 11 || want == "" {
		t.Fatal(w, out.String())
	}
	for _, line := range lines {
		var entry map[string]any
		if json.Unmarshal(line, &entry) != nil || entry["trace_id"] != want || bytes.Count(line, []byte(`"trace_id"`)) != 1 {
			t.Errorf("trace %q: %s", want, line)
		}
	}
	out.Reset()
	logger.Info("outside a request")
	if strings.Contains(out.String(), "trace_id") {
		t.Fatal(out.String())
	}
}

func TestOmniLogOptions(t *testing.T) {
	var out bytes.Buffer
	log := fluxlog.New(&out, omnilog.BufferSize(4096), omnilog.MinLevel(omnilog.WarnLevel))
	app := fluxlog.Access(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	send := func() { app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)) }
	send()
	log.SetLevel(omnilog.InfoLevel)
	send()
	if out.Len() != 0 {
		t.Fatal("buffered log written before flush")
	}
	if err := log.Flush(); err != nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), `"status":200`) {
		t.Fatal(err, out.String())
	}

	var failure error
	broken := fluxlog.New(shortWriter{}, omnilog.OnError(func(err error) { failure = err }))
	fluxlog.Access(broken)(hNoContent()).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if failure != io.ErrShortWrite {
		t.Fatalf("missing access log error: %v", failure)
	}
}
