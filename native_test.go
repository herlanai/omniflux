package omniflux_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
)

func TestNativeMiddleware(t *testing.T) {
	var trace string
	outer := func(c flux.Context, next flux.Next) flux.Reply {
		trace += "a"
		if c.Pattern() != "GET /api/{id}" || c.Path("id") != "7" || c.Query("q") != "abc" || c.Transport() != flux.Web {
			t.Fatalf("missing route metadata: %s", c.Pattern())
		}
		if _, ok := c.Lookup("result"); ok {
			t.Fatal("value leaked across requests")
		}
		res := next(c)
		trace += "A"
		if res.Status == 200 {
			if c.Get("result") != "done" {
				t.Fatal("downstream update lost")
			}
			res.Status = 201
		}
		res.Header = http.Header{"X-Trace": {trace}}
		return res
	}
	type guard func(flux.Context, flux.Next) flux.Reply
	var auth guard = func(c flux.Context, next flux.Next) flux.Reply {
		trace += "b"
		if c.Header("Authorization") != "test" {
			return flux.Text(401, "denied")
		}
		c.Set("user", c.Path("id"))
		c.Set("optional", nil)
		res := next(c)
		trace += "B"
		return res
	}
	app := flux.Compile(flux.Scope("/api", flux.GET("/{id}", func(c flux.Context) flux.Reply {
		trace += "c"
		if v, ok := c.Lookup("optional"); !ok || v != nil || c.RequestID() != "request" {
			t.Fatal("missing request metadata")
		}
		c.Set("result", "done")
		return flux.Text(200, c.Get("user").(string))
	}).Through(auth)).Through(outer))
	r := httptest.NewRequest("GET", "/api/7?q=abc", nil)
	r.Header.Set("Authorization", "test")
	r.Header.Set("X-Request-ID", "request")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != 201 || w.Body.String() != "7" || w.Header().Get("X-Trace") != "abcBA" {
		t.Fatal(w)
	}
	trace = ""
	if w := request(app, "GET", "/api/7?q=abc"); w.Code != 401 || w.Body.String() != "denied" || w.Header().Get("X-Trace") != "abA" {
		t.Fatal(w)
	}
}

func TestNativeMixedLayers(t *testing.T) {
	type key struct{}
	deadline := time.Now().Add(time.Minute)
	outer := func(c flux.Context, next flux.Next) flux.Reply {
		c.Set("user", "Ada")
		ctx, cancel := context.WithDeadline(c, deadline)
		defer cancel()
		c.Context = ctx
		res := next(c)
		if res.Status != 202 || c.Get("updated") != true {
			t.Fatalf("unexpected downstream status or value: %d %v", res.Status, c.Get("updated"))
		}
		return flux.Text(500, "must not be written")
	}
	httpLayer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if flux.FromContext(r.Context()).Get("user") != "Ada" {
				t.Fatal("HTTP layer lost user")
			}
			ctx := context.WithValue(r.Context(), key{}, "ok")
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	inner := func(c flux.Context, next flux.Next) flux.Reply {
		if d, ok := c.Deadline(); !ok || !d.Equal(deadline) || c.Value(key{}) != "ok" {
			t.Fatal("derived context lost")
		}
		c.Set("updated", true)
		return next(c)
	}
	app := flux.Compile(flux.GET("/mixed", func(c flux.Context) flux.Reply {
		return flux.Text(202, c.Get("user").(string))
	}).Through(outer, []flux.Layer{httpLayer, flux.MaxBody(64)}, []flux.Middleware{inner}))
	if w := request(app, "GET", "/mixed"); w.Code != 202 || w.Body.String() != "Ada" {
		t.Fatal(w)
	}
}

func TestNativeHTTPBoundary(t *testing.T) {
	inspect := func(c flux.Context, next flux.Next) flux.Reply {
		res := next(c)
		if res.Status == 401 {
			return flux.Text(403, string(res.Body)+"!")
		}
		if res.Status != 200 {
			t.Fatalf("wrong stream status %d", res.Status)
		}
		return res
	}
	guard := func(c flux.Context, next flux.Next) flux.Reply {
		if c.Path("id") == "deny" {
			return flux.Text(401, "stop")
		}
		c.Set("id", c.Path("id"))
		return next(c)
	}
	app := flux.Compile(flux.HTTP("GET /events/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := flux.FromContext(r.Context())
		if c.Get("id") != "7" || r.PathValue("id") != "7" {
			t.Fatal("missing stream context")
		}
		if err := flux.Event(w, "ok", c.Get("id")); err != nil {
			t.Fatal(err)
		}
	})).Through(inspect, guard))
	if w := request(app, "GET", "/events/deny"); w.Code != 403 || w.Body.String() != "stop!" {
		t.Fatal(w)
	}
	if w := request(app, "GET", "/events/7"); w.Code != 200 || !w.Flushed || w.Body.String() != "event: ok\ndata: \"7\"\n\n" {
		t.Fatal(w)
	}
}

func TestNativeJSON(t *testing.T) {
	op := flux.DefineContext("echo", "Echo", func(c flux.Context, in string) (string, error) {
		if c.Operation() != "echo" || c.Get("checked") != true {
			t.Fatal("missing check")
		}
		return c.Get("user").(string) + in, nil
	}).CheckContext(func(c flux.Context, in string) error {
		c.Set("checked", true)
		if in == "" {
			return flux.InvalidInput("required")
		}
		return nil
	})
	wrap := func(c flux.Context, next flux.Next) flux.Reply {
		c.Set("user", "Ada")
		res := next(c)
		if res.Status == 200 {
			if string(res.Body) != `"Ada!"` {
				t.Fatalf("unexpected body %s", res.Body)
			}
			res.Status = 201
		}
		return res
	}
	app := flux.Compile(flux.Scope("",
		flux.AcceptJSON("/echo", op),
		flux.ServeJSON("/echo", func(c flux.Context) string { return c.Get("user").(string) + "!" }),
	).Through(flux.MaxBody(16), wrap))
	for _, tc := range []struct {
		method, body string
		status       int
	}{
		{"GET", "", 201}, {"POST", `"!"`, 201}, {"POST", `""`, 400}, {"POST", "null", 400}, {"POST", strings.Repeat(" ", 17), 413},
	} {
		r := httptest.NewRequest(tc.method, "/echo", strings.NewReader(tc.body))
		r.ContentLength = -1
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != tc.status || tc.status == 201 && w.Body.String() != `"Ada!"` {
			t.Error(w)
		}
	}
	local := flux.Define("local", "Local", func(ctx context.Context, in string) (string, error) {
		return flux.FromContext(ctx).Get("value").(string), nil
	}).CheckContext(func(c flux.Context, in string) error { c.Set("value", in); return nil })
	if out, err := local.Call(context.Background(), "test"); err != nil || out != "test" {
		t.Fatal(out, err)
	}
}

func TestNativeRequestIsolation(t *testing.T) {
	app := flux.Compile(flux.GET("/{id}", func(c flux.Context) flux.Reply {
		var group sync.WaitGroup
		for i := range 4 {
			group.Go(func() {
				c.Set(strconv.Itoa(i), c.Get("id"))
			})
		}
		group.Wait()
		return flux.Text(200, c.Get("3").(string))
	}).Through(func(c flux.Context, next flux.Next) flux.Reply {
		c.Set("id", c.Path("id"))
		return next(c)
	}))
	var requests sync.WaitGroup
	for i := range 64 {
		requests.Go(func() {
			id := strconv.Itoa(i)
			if w := request(app, "GET", "/"+id); w.Body.String() != id {
				t.Errorf("%s: %v", id, w)
			}
		})
	}
	requests.Wait()
}

func TestInvalidNativeMiddleware(t *testing.T) {
	for _, fn := range []any{nil, flux.Middleware(nil), flux.Layer(nil), func() {}, 42} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("accepted %T", fn)
				}
			}()
			flux.Scope("").Through(fn)
		}()
	}
}
