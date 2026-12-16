package omniflux_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	flux "github.com/herlanai/omniflux"
)

func request(h http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func TestRouting(t *testing.T) {
	show := func(in flux.Context) flux.Reply {
		return flux.Text(200, fmt.Sprintf("%s|%s|%s|%s", in.Request.Pattern, in.Path("id"), in.Path("item"), in.Path("rest")))
	}
	routes := []flux.Binding{flux.POST("/u/{user}", show)}
	for _, path := range []string{
		"/u/{rest...}",
		"/u/{id}",
		"/u/me",
		"/u/{id}/items/{item}",
		"/u/me/{item}/detail",
		"/u/{id}/{item}/edit",
		"/u/me/{item}",
		"/{id}/profile",
		"/{item}/settings",
		"/",
		"/files/{id}/{rest...}",
	} {
		routes = append(routes, flux.GET(path, show))
	}
	app := flux.Compile(routes...)
	for path, want := range map[string]string{
		"/": "/|||", "/u/me": "/u/me|||", "/u/me/42": "/u/me/{item}||42|",
		"/u/42": "/u/{id}|42||", "/u/me/x/edit": "/u/{id}/{item}/edit|me|x|",
		"/u/21/items/3": "/u/{id}/items/{item}|21|3|", "/u/": "/u/{rest...}|||",
		"/u/1/a/b": "/u/{rest...}|||1/a/b", "/x/settings": "/{item}/settings||x|", "/x/profile": "/{id}/profile|x||",
		"/files/abc/dir/a": "/files/{id}/{rest...}|abc||dir/a",
	} {
		w := request(app, "GET", path)
		if w.Code != 200 || w.Body.String() != "GET "+want {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
	}
	w := request(app, "PUT", "/u/42")
	if w.Code != 405 || w.Header().Get("Allow") != "GET, POST" {
		t.Fatal(w)
	}
	if w := request(app, "GET", "/missing"); w.Code != 404 {
		t.Fatal(w)
	}
}

func TestMethodBindings(t *testing.T) {
	const path = "/items/{id}"
	show := func(c flux.Context) flux.Reply {
		return flux.Reply{Status: 204, Header: http.Header{"X-Match": {c.Pattern() + "=" + c.Path("id")}}}
	}
	app := flux.Compile(flux.Scope("/v1",
		flux.GET(path, show), flux.POST(path, show),
		flux.PUT(path, show), flux.PATCH(path, show),
		flux.DELETE(path, show), flux.HEAD(path, show), flux.OPTIONS(path, show),
		flux.Route("PURGE "+path, show),
	))
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "PURGE"} {
		w := request(app, method, "/v1/items/42")
		if got := w.Header().Get("X-Match"); w.Code != 204 || got != method+" /v1"+path+"=42" {
			t.Errorf("%s: %d %q", method, w.Code, got)
		}
	}
}

func TestMethodBindingErrors(t *testing.T) {
	h := func(flux.Context) flux.Reply { return flux.Empty(204) }
	for name, register := range map[string]func(){
		"method in path": func() { flux.GET("GET /items", h) },
		"missing slash":  func() { flux.POST("items", h) },
		"nil endpoint":   func() { flux.PUT("/items", nil) },
		"duplicate":      func() { flux.Compile(flux.GET("/items/{id}", h), flux.Route("GET /items/{key}", h)) },
		"invalid method": func() { flux.HTTPMethod("GET POST", "/", http.NotFoundHandler()) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected invalid binding to panic")
				}
			}()
			register()
		})
	}
}

func TestServeJSONDefaultMethod(t *testing.T) {
	show := func(c flux.Context) string { return c.Pattern() }
	app := flux.Compile(flux.ServeJSON("/items", show), flux.ServeJSON("POST /items", show))
	for _, method := range []string{"GET", "POST"} {
		w := request(app, method, "/items")
		if w.Code != 200 || w.Body.String() != fmt.Sprintf("%q", method+" /items") {
			t.Fatalf("%s: %d %q", method, w.Code, w.Body)
		}
	}
}

func TestInvalidRoutes(t *testing.T) {
	for _, p := range []string{
		"/a/{other}",
		"/a/{id}/{id}",
		"/a/{more...}/b",
		"/a/{}",
		"/a/{x*}",
		"no-slash",
		"/b",
		"/c/{two...}",
		"/a/:id",
		"/a/*id",
		"/a/{id",
		"/{a}/{b}/x",
	} {
		t.Run(p, func(t *testing.T) {
			h := func(flux.Context) flux.Reply { return flux.Empty(200) }
			defer func() {
				if recover() == nil {
					t.Fatal("expected compilation to fail")
				}
			}()
			flux.Compile(
				flux.Route("GET /a/{id}", h),
				flux.Route("GET /b", h),
				flux.Route("GET /c/{one...}", h),
				flux.Route("GET /{x}/{y}/x", h),
				flux.Route("GET "+p, h),
			)
		})
	}
}

func TestReusableBindings(t *testing.T) {
	type tenantKey struct{}
	var events []string
	around := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			events = append(events, "before")
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tenantKey{}, "team")))
			events = append(events, "after")
		})
	}
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Value(tenantKey{}) != "team" {
				t.Error("layer order")
			}
			events = append(events, "deny")
			w.WriteHeader(403)
		})
	}
	endpoint := flux.GET("/{id}", func(in flux.Context) flux.Reply {
		if in.Request.Context().Value(tenantKey{}) != nil {
			t.Error("unexpected tenant")
		}
		return flux.Text(200, in.Path("id")+in.Query("q"))
	})
	app := flux.Compile(flux.Scope("/api", flux.Scope("/v1", endpoint.Through(deny))).Through(around), flux.Scope("/public", endpoint))
	if request(app, "GET", "/api/v1/x").Code != 403 || strings.Join(events, ",") != "before,deny,after" {
		t.Fatal(events)
	}
	if w := request(app, "GET", "/public/x?q=y"); w.Body.String() != "xy" {
		t.Fatal(w)
	}
	fallback := app.WithFallback(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(410) }))
	if request(fallback, "GET", "/missing").Code != 410 || request(app, "GET", "/missing").Code != 404 {
		t.Fatal("fallback leaked")
	}
	if request(fallback, "POST", "/public/x").Code != 405 {
		t.Fatal("fallback handled method mismatch")
	}
}

func TestNativePathValues(t *testing.T) {
	endpoint := flux.HTTP("GET /{folder}/{file...}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.PathValue("folder"), ":", r.PathValue("file"))
	}))
	app := flux.Compile(flux.Scope("/a", endpoint), flux.Scope("/longer", endpoint))
	for _, path := range []string{"/a/img/x/y", "/longer/img/x/y"} {
		if w := request(app, "GET", path); w.Body.String() != "img:x/y" {
			t.Fatal(w)
		}
	}
}

func TestConcurrentDispatch(t *testing.T) {
	app := flux.Compile(flux.Route("GET /x/{id}/y/{item}", func(in flux.Context) flux.Reply {
		return flux.Text(200, in.Path("id")+"-"+in.Path("item"))
	}))
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			for j := range 40 {
				w := request(app, "GET", fmt.Sprintf("/x/%d/y/%d", i, j))
				if w.Body.String() != fmt.Sprintf("%d-%d", i, j) {
					t.Error("capture leak")
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestCapacityAndRecover(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	app := flux.Recover(flux.Compile(flux.Scope("",
		flux.Route("GET /block", func(flux.Context) flux.Reply {
			close(started)
			<-release
			return flux.Empty(204)
		}),
		flux.Route("GET /panic", func(flux.Context) flux.Reply { panic("private") }),
		flux.Route("GET /ok", func(flux.Context) flux.Reply { return flux.Empty(204) }),
	).Through(flux.Capacity(1))))
	done := make(chan int, 1)
	go func() { done <- request(app, "GET", "/block").Code }()
	<-started
	w := request(app, "GET", "/ok")
	close(release)
	if <-done != 204 || w.Code != 503 || w.Header().Get("Retry-After") != "1" {
		t.Fatal(w)
	}
	if w = request(app, "GET", "/panic"); w.Code != 500 || w.Body.Len() != 0 {
		t.Fatal(w)
	}
	if request(app, "GET", "/ok").Code != 204 {
		t.Fatal("permit leaked")
	}
}

func TestStreamAndCommittedPanic(t *testing.T) {
	var logs bytes.Buffer
	app := flux.Around(flux.Compile(
		flux.HTTP("GET /stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if flux.Event(w, "bad\n", "x") == nil {
				t.Error("accepted line break")
			}
			if err := flux.Event(w, "token", "hello"); err != nil {
				t.Fatal(err)
			}
		})),
		flux.HTTP("GET /partial", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "partial")
			panic("panic")
		})),
	), flux.AccessLog(slog.New(slog.NewTextHandler(&logs, nil))), flux.Recover)
	w := request(app, "GET", "/stream?secret=x")
	if !w.Flushed || w.Body.String() != "event: token\ndata: \"hello\"\n\n" || strings.Contains(logs.String(), "secret") {
		t.Fatal(w, logs.String())
	}
	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Fatal("expected transport abort")
		}
	}()
	request(app, "GET", "/partial")
}

func TestMaxBody(t *testing.T) {
	type data struct {
		X int `json:"x"`
	}
	echo := flux.Define("echo", "Echo a value", func(_ context.Context, v data) (data, error) { return v, nil })
	app := flux.Compile(flux.AcceptJSON("/", echo).Through(flux.MaxBody(8)))
	for input, code := range map[string]int{`{"x":1}`: 200, `{"y":1}`: 400, `{} {}`: 400, `{"x":1234}`: 413} {
		for _, chunked := range []bool{true, false} {
			r := httptest.NewRequest("POST", "/", strings.NewReader(input))
			if chunked {
				r.ContentLength = -1
			}
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != code {
				t.Errorf("%s: %d", input, w.Code)
			}
		}
	}
}

func ExampleCompile() {
	app := flux.Compile(flux.Route("GET /hello/{name}", func(in flux.Context) flux.Reply {
		return flux.JSON(200, map[string]string{"hello": in.Path("name")})
	}))
	w := request(app, "GET", "/hello/Ada")
	data, _ := io.ReadAll(w.Result().Body)
	fmt.Println(string(data))
	// Output: {"hello":"Ada"}
}

func TestNativeHandlerMatchesService(t *testing.T) {
	show := func(c flux.Context) flux.Reply {
		return flux.Text(200, c.Pattern()+"="+c.Path("id"))
	}
	app := flux.Compile(
		flux.GET("/items/{id}", show),
		flux.HTTP("GET /items/me", http.NotFoundHandler()),
		flux.POST("/items/{id}", show).Through(flux.MaxBody(16)),
		flux.Route("PURGE /items/{id}/", show),
	).WithFallback(http.NotFoundHandler())

	for _, tc := range []struct {
		method, path, want string
	}{
		{"GET", "/items/42", "GET /items/{id}=42"},
		{"PURGE", "/items/42/", "PURGE /items/{id}/=42"},
		{"GET", "/items/me", ""}, // Literal HTTP handler wins over the native capture.
		{"POST", "/items/42", ""},
		{"DELETE", "/items/42", ""},
		{"GET", "/unknown", ""},
		{"PURGE", "/items/42", ""},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			h := app.NativeHandler(tc.method, tc.path)
			if tc.want == "" {
				if h != nil {
					t.Fatal("expected HTTP dispatch")
				}
				return
			}
			if h == nil {
				t.Fatal("missing native handler")
			}
			for _, handler := range []http.Handler{h, app} {
				w := request(handler, tc.method, tc.path)
				if w.Body.String() != tc.want || w.Header().Get(flux.TraceHeader) == "" {
					t.Fatalf("body %q, headers %v", w.Body, w.Header())
				}
			}
		})
	}
}
