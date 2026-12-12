package omniflux_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
)

var _ context.Context = flux.Context{}

func TestRequestContext(t *testing.T) {
	type traceKey struct{}
	parent, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	verify := func(ctx context.Context) {
		t.Helper()
		c := flux.FromContext(ctx)
		if c.Transport() != flux.Web || c.RequestID() != "request-1" || c.Path("id") != "42" || c.Query("q") != "x" || c.Value(traceKey{}) != "trace-1" {
			t.Fatalf("missing HTTP metadata for %s", c.Pattern())
		}
		if a, _ := c.Deadline(); a.IsZero() {
			t.Fatal("missing parent deadline")
		}
		child, stop := context.WithCancelCause(c)
		cause := errors.New("client disconnected")
		stop(cause)
		derived := flux.FromContext(child)
		if !errors.Is(derived.Err(), context.Canceled) || context.Cause(derived) != cause || derived.Pattern() != c.Pattern() || derived.Operation() != c.Operation() {
			t.Fatal("derived metadata or cancellation lost")
		}
	}
	type data struct {
		Name string `json:"name"`
	}
	op := flux.Define("save", "Save data", func(ctx context.Context, in data) (data, error) {
		verify(ctx)
		if c := flux.FromContext(ctx); c.Operation() != "save" || c.Pattern() != "POST /save/{id}" {
			t.Fatal(c.Operation(), c.Pattern())
		}
		return in, nil
	}).Check(func(ctx context.Context, _ data) error {
		verify(ctx)
		if flux.FromContext(ctx).Operation() != "save" {
			t.Fatal("check did not receive operation metadata")
		}
		return nil
	})
	app := flux.Compile(
		flux.Route("GET /users/{id}", func(c flux.Context) flux.Reply { verify(c); return flux.Empty(200) }),
		flux.HTTP("GET /native/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { verify(r.Context()); w.WriteHeader(200) })),
		flux.AcceptJSON("/save/{id}", op),
	)
	for path, method := range map[string]string{"/users/42": "GET", "/native/42": "GET", "/save/42": "POST"} {
		r := httptest.NewRequestWithContext(context.WithValue(parent, traceKey{}, "trace-1"), method, path+"?q=x", strings.NewReader(`{"name":"Ada"}`))
		r.Header.Set("X-Request-ID", "request-1")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %v", path, w)
		}
	}
}

func TestLocalAndNestedContext(t *testing.T) {
	inner := flux.Define("inner", "Inner", func(ctx context.Context, v string) (string, error) {
		c := flux.FromContext(ctx)
		if c.Transport() != flux.Local || c.Request != nil || c.Operation() != "inner" || c.Path("id") != "" || c.Query("q") != "" || c.Header("X") != "" {
			t.Fatal("invalid local metadata")
		}
		return v, nil
	})
	outer := flux.Define("outer", "Outer", func(ctx context.Context, v string) (string, error) {
		out, err := inner.Call(ctx, v)
		if flux.FromContext(ctx).Operation() != "outer" {
			t.Error("nested operation modified caller")
		}
		return out, err
	})
	if got, err := outer.Call(t.Context(), "test"); err != nil || got != "test" {
		t.Fatal(got, err)
	}
}

func TestJSONContract(t *testing.T) {
	type data struct {
		Name string `json:"name"`
	}
	echo := flux.Define("echo", "Echo", func(_ context.Context, v data) (data, error) { return v, nil })
	app := flux.Compile(flux.AcceptJSON("/", echo).Through(flux.MaxBody(256)))
	for _, raw := range []string{"", "null", `{"name":"x","other":2}`, `{"name":"x"} {}`, `{"name":"x"} trailing`, `{"name":"x",}`, `{"name":3}`, `{"name":`} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(raw)))
		if w.Code != 400 {
			t.Errorf("%q returned %d", raw, w.Code)
		}
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(" "+`{"name":"云<&>"}`+"\n")))
	if w.Code != 200 || w.Body.String() != `{"name":"云\u003c\u0026\u003e"}` {
		t.Fatal(w.Code, w.Body.String())
	}
	if flux.JSON(200, make(chan int)).Status != 500 {
		t.Error("unsupported value returned success")
	}
}

func TestLargeBodyLimit(t *testing.T) {
	type body struct {
		Text string `json:"text"`
	}
	echo := flux.Define("echo", "Echo", func(_ context.Context, v body) (body, error) { return v, nil })
	app := flux.Compile(flux.AcceptJSON("/", echo).Through(flux.MaxBody(1024)))
	for _, size := range []int{600, 1024} {
		raw := `{"text":"` + strings.Repeat("x", size) + `"}`
		for _, length := range []int64{int64(len(raw)), -1, 512} {
			r := httptest.NewRequest("POST", "/", strings.NewReader(raw))
			r.ContentLength = length
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if size == 600 && (w.Code != 200 || w.Body.String() != raw) || size == 1024 && w.Code != 413 {
				t.Errorf("size %d, declared %d: status %d", size, length, w.Code)
			}
		}
	}
}
