package fastflux_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fastflux"
	"github.com/valyala/fasthttp"
)

func TestRejectUnsupported(t *testing.T) {
	ok := flux.GET("/", func(flux.Context) flux.Reply { return flux.Empty(204) })
	for _, app := range []*flux.Service{
		nil,
		flux.Compile(flux.HTTP("GET /", http.NotFoundHandler())),
		flux.Compile(ok.Through(flux.MaxBody(64))),
		flux.Compile(ok).WithFallback(http.NotFoundHandler()),
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("accepted an incompatible service")
				}
			}()
			fastflux.New(app)
		}()
	}
}

func start(t *testing.T, server *fasthttp.Server) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.ShutdownWithContext(ctx); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return "http://" + ln.Addr().String()
}

func TestLifecycle(t *testing.T) {
	saved := make(chan context.Context, 1)
	mw := func(c flux.Context, next flux.Next) flux.Reply {
		c.Set("value", c.Query("q"))
		r := next(c)
		r.Header = http.Header{"X-Test": {"first", "second"}}
		return r
	}
	echo := flux.DefineContext("echo", "Echo", func(c flux.Context, v string) (string, error) {
		return c.Path("id") + "-" + v, nil
	})
	s := fastflux.New(flux.Compile(
		flux.GET("/x/{id}", func(c flux.Context) flux.Reply {
			saved <- c.Request.Context()
			return flux.Text(200, fmt.Sprint(c.Path("id"), "/", c.Get("value"), "/", c.TraceID(), "/", c.Header("X-User")))
		}).Through(mw),
		flux.HEAD("/head", func(c flux.Context) flux.Reply { return flux.Text(200, "hello") }),
		flux.GET("/err", func(c flux.Context) flux.Reply { panic("private") }),
		flux.AcceptJSON("/echo/{id}", echo),
	))
	s.MaxRequestBodySize = 32
	base := start(t, s)
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{MaxConnsPerHost: 1}}
	defer client.CloseIdleConnections()
	request := func(method, path, body string, h http.Header, code int, want string) http.Header {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = h
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != code || (want != "" && string(b) != want) || (method == "HEAD" && len(b) != 0) {
			t.Fatalf("%s %s: %d %q %v", method, path, res.StatusCode, b, err)
		}
		if res.Header.Get(flux.TraceHeader) == "" {
			t.Fatal("missing trace")
		}
		return res.Header
	}
	h := request("GET", "/x/a%20b?q=ok", "", http.Header{flux.TraceHeader: {"first"}, "X-User": {"alice"}}, 200, "a b/ok/first/alice")
	if strings.Join(h.Values("X-Test"), ",") != "first,second" || h.Get(flux.TraceHeader) != "first" {
		t.Fatal(h)
	}
	ctx := <-saved
	request("GET", "/x/new?q=again", "", http.Header{flux.TraceHeader: {"later"}}, 200, "new/again/later/")
	<-saved
	if ctx.Err() != context.Canceled || flux.TraceID(ctx) != "first" {
		t.Fatal("invalid previous context")
	}
	request("GET", "/x//abc", "", nil, 404, "")
	request("GET", "/x/../head", "", nil, 404, "")
	if h := request("POST", "/x/id", "", nil, 405, ""); h.Get("Allow") != "GET" || h.Get("X-Test") != "" {
		t.Fatal(h)
	}
	request("HEAD", "/head", "", nil, 200, "")
	request("GET", "/err", "", nil, 500, "internal server error")
	request("POST", "/echo/7", `"hello"`, nil, 200, `"7-hello"`)
	request("POST", "/echo/7", `null`, nil, 400, "")
	request("POST", "/echo/7", strings.Repeat("a", 33), nil, 413, "")
}

func TestConcurrentJSON(t *testing.T) {
	app := flux.Compile(flux.ServeJSON("/json/{id}", func(c flux.Context) string {
		return c.Path("id") + "/" + c.TraceID()
	}))
	base := start(t, fastflux.New(app))
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 16}}
	defer client.CloseIdleConnections()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for j := range 64 {
				id := fmt.Sprintf("%d-%d", i, j)
				res, err := client.Get(base + "/json/" + id)
				if err != nil {
					t.Error(err)
					return
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				trace := res.Header.Get(flux.TraceHeader)
				if err != nil || len(trace) != 32 || string(body) != `"`+id+"/"+trace+`"` {
					t.Errorf("request %s: %s %v", id, body, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestNativeTarget(t *testing.T) {
	app := flux.Compile(flux.GET("/{rest...}", func(c flux.Context) flux.Reply {
		u := c.Request.URL
		return flux.Text(200, fmt.Sprintf("%q|%q|%q|%t", u.Path, u.RawPath, u.RawQuery, u.ForceQuery))
	}))
	server := fastflux.New(app)
	var c fasthttp.RequestCtx
	c.Init(&fasthttp.Request{}, nil, nil)
	for _, target := range []string{"/hello-._~123", "/x//.././z", "/x/a%2Fb?q=ok", "/中文", "/a?", "/b", "/#x", "/bad%xx"} {
		c.Response.Reset()
		c.Request.SetRequestURI(target)
		server.Handler(&c)
		u, err := url.ParseRequestURI(target)
		if err != nil || strings.Contains(target, "#") {
			if c.Response.StatusCode() != 400 {
				t.Fatal(target, c.Response.StatusCode())
			}
			continue
		}
		want := fmt.Sprintf("%q|%q|%q|%t", u.Path, u.RawPath, u.RawQuery, u.ForceQuery)
		if string(c.Response.Body()) != want {
			t.Errorf("%s got %s want %s", target, c.Response.Body(), want)
		}
	}
}

func TestNativeBodyReuse(t *testing.T) {
	app := flux.Compile(flux.POST("/echo", func(c flux.Context) flux.Reply {
		r := c.Request
		if r.Host != "localhost" || r.Header.Get("Host") != "" {
			t.Errorf("unexpected Host %q, headers %v", r.Host, r.Header)
		}
		if r.ContentLength == 0 && r.Body != http.NoBody {
			t.Error("expected http.NoBody")
		}
		buf := new(strings.Builder)
		n, err := io.Copy(buf, r.Body)
		if err != nil || n != r.ContentLength {
			t.Errorf("read %d of %d bytes: %v", n, r.ContentLength, err)
		}
		if err := r.Body.Close(); err != nil {
			t.Error(err)
		}
		return flux.Text(200, buf.String())
	}))
	server := fastflux.New(app)
	var c fasthttp.RequestCtx
	c.Init(&fasthttp.Request{}, nil, nil)
	c.Request.SetRequestURI("/echo")
	c.Request.Header.SetHost("localhost")
	c.Request.Header.SetMethod("POST")
	for _, body := range []string{"first", "", "x", strings.Repeat("长", 1024), "end"} {
		c.Response.Reset()
		c.Request.SetBodyString(body)
		server.Handler(&c)
		if c.Response.StatusCode() != 200 || string(c.Response.Body()) != body {
			t.Fatalf("response status %d, got %d bytes for %d", c.Response.StatusCode(), len(c.Response.Body()), len(body))
		}
	}
}
