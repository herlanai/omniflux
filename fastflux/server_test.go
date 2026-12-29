package fastflux_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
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
	for _, target := range []string{
		"/hello-._~123", "/x//.././z", "/x/a%2Fb?q=ok", "/中文", "/a?", "/b", "/#x", "/bad%xx",
		"/x?q=hello%20there&y=%", "/x?y?z?", "//x?q=ok", "/x?q=#frag", "/x?bad\x7f", "/x?bad\x01", "/end",
	} {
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

func TestNativeResponseOwnership(t *testing.T) {
	type result struct {
		Text string `json:"text"`
		N    int    `json:"n"`
	}
	long := strings.Repeat("<&云>", 32768)
	var held context.Context
	app := flux.Compile(flux.ServeJSON("/{id}", func(c flux.Context) any {
		switch c.Path("id") {
		case "big":
			held = c.Request.Context()
			return result{long, 42}
		case "fail":
			return map[string]any{"a": "private", "z": make(chan int)}
		default:
			return result{c.Path("id"), 7}
		}
	}))
	server := fastflux.New(app)
	var a, b fasthttp.RequestCtx
	a.Init(&fasthttp.Request{}, nil, nil)
	b.Init(&fasthttp.Request{}, nil, nil)
	a.Request.SetRequestURI("/big")
	a.Request.Header.Set(flux.TraceHeader, "first")
	server.Handler(&a)
	want, _ := json.Marshal(result{long, 42})
	for range 8 {
		for _, path := range []string{"/ok", "/fail", "/next"} {
			b.Response.Reset()
			b.Request.SetRequestURI(path)
			server.Handler(&b)
			if path == "/fail" {
				if b.Response.StatusCode() != 500 || len(b.Response.Body()) != 0 {
					t.Fatal("exposed failed encoding")
				}
			} else if b.Response.StatusCode() != 200 || string(b.Response.Body()) != `{"text":"`+path[1:]+`","n":7}` {
				t.Fatal("unexpected response", b.Response.String())
			}
			if len(b.Response.Header.Peek(flux.TraceHeader)) != 32 {
				t.Fatal("missing or stale trace")
			}
		}
	}
	if !bytes.Equal(a.Response.Body(), want) || string(a.Response.Header.Peek(flux.TraceHeader)) != "first" ||
		held.Err() != context.Canceled || flux.TraceID(held) != "first" {
		t.Fatal("an earlier response or its trace was changed by exchange reuse")
	}
	for _, path := range []string{"/ok", "/fail"} {
		b.Response.Reset()
		b.Response.SetBodyString("prefix:")
		b.Request.SetRequestURI(path)
		server.Handler(&b)
		want := "prefix:"
		if path == "/ok" {
			want += `{"text":"ok","n":7}`
		}
		if string(b.Response.Body()) != want {
			t.Fatalf("wrapper prefix lost for %v, got %q", path, b.Response.Body())
		}
	}
}

func TestNativeWithoutHTTPTrace(t *testing.T) {
	var saved context.Context
	app := flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		saved = c.Request.Context()
		return flux.Text(200, c.TraceID())
	}))
	var c fasthttp.RequestCtx
	c.Init(&fasthttp.Request{}, nil, nil)
	c.Request.Header.Set(flux.TraceHeader, "edge")
	c.Request.SetRequestURI("/")
	for _, s := range []*flux.Service{app, app.WithoutHTTPTrace(), app} {
		c.Response.Reset()
		fastflux.New(s).Handler(&c)
		want := ""
		if s == app {
			want = "edge"
		}
		if c.Response.StatusCode() != 200 || string(c.Response.Body()) != want ||
			string(c.Response.Header.Peek(flux.TraceHeader)) != want || saved.Err() != context.Canceled {
			t.Fatal(c.Response.String())
		}
	}
}

func TestNativeReplyHeaders(t *testing.T) {
	app := flux.Compile(flux.GET("/{id}", func(c flux.Context) flux.Reply {
		r := flux.Text(201, c.Path("id"))
		if c.Path("id") == "custom" {
			r.Header = http.Header{
				"Content-Type":   {"application/custom"},
				flux.TraceHeader: {"outgoing"},
				"X-Other":        {"one", "two"},
			}
		}
		return r
	}))
	server := fastflux.New(app)
	var c fasthttp.RequestCtx
	c.Init(&fasthttp.Request{}, nil, nil)
	c.Request.Header.Set(flux.TraceHeader, "incoming")
	for _, id := range []string{"plain", "custom", "next"} {
		c.Response.Reset()
		c.Request.SetRequestURI("/" + id)
		server.Handler(&c)
		mediaType, trace, other := "text/plain; charset=utf-8", "incoming", ""
		if id == "custom" {
			mediaType, trace, other = "application/custom", "outgoing", "one,two"
		}
		h := &c.Response.Header
		if c.Response.StatusCode() != 201 || string(c.Response.Body()) != id ||
			string(h.ContentType()) != mediaType || string(bytes.Join(h.PeekAll(flux.TraceHeader), []byte(","))) != trace ||
			string(bytes.Join(h.PeekAll("X-Other"), []byte(","))) != other {
			t.Fatal(c.Response.String())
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

func TestNativeBufferedJSON(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	var names []string
	op := flux.DefineContext("echo", "Echo name", func(c flux.Context, in input) (input, error) {
		names = append(names, in.Name)
		if err := c.Decode(&input{}); err != io.EOF {
			t.Errorf("second read returned %v", err)
		}
		return in, nil
	})
	app := flux.Compile(
		flux.AcceptJSON("/echo", op),
		flux.AcceptJSON("/prefix", op).Through(func(c flux.Context, next flux.Next) flux.Reply {
			if _, err := io.CopyN(io.Discard, c.Request.Body, 1); err != nil {
				t.Error(err)
			}
			return next(c)
		}),
		flux.AcceptJSON("/limited", op).Through(func(c flux.Context, next flux.Next) flux.Reply {
			c.Request.Body = http.MaxBytesReader(nil, c.Request.Body, 4)
			return next(c)
		}),
	)
	server := fastflux.New(app)
	var req fasthttp.RequestCtx
	req.Init(&fasthttp.Request{}, nil, nil)
	req.Request.Header.SetMethod("POST")
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/echo", `{"name":"first"}`, 200},
		{"/echo", `{"name":"other","extra":1}`, 400},
		{"/echo", " null\n", 400},
		{"/echo", "{}{}", 400},
		{"/echo", "", 400},
		{"/limited", `{"name":"large"}`, 413},
		{"/prefix", `!{"name":"later"}`, 200},
	} {
		req.Response.Reset()
		req.Request.SetRequestURI(tc.path)
		req.Request.SetBodyString(tc.body)
		server.Handler(&req)
		if req.Response.StatusCode() != tc.status || len(req.Response.Header.Peek(flux.TraceHeader)) == 0 {
			t.Fatalf("%s %q got %s", tc.path, tc.body, req.Response.String())
		}
		if tc.status == 200 && string(req.Response.Header.ContentType()) != "application/json; charset=utf-8" {
			t.Errorf("unexpected content type %q", req.Response.Header.ContentType())
		}
	}
	req.Request.SetBodyString(strings.Repeat("x", 24))
	if strings.Join(names, ",") != "first,later" {
		t.Fatal(names)
	}
}

func TestNativeHeaderOwnership(t *testing.T) {
	replacement := http.Header{"X-External": {"keep"}}
	srv := fastflux.New(flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		h := c.Request.Header
		if strings.Join(h.Values("X-A"), ",") != "first,second" || h.Get("X-External") != "" {
			t.Errorf("unexpected repeated or stale headers %v", h)
		}
		h.Add("X-B", "extra")
		if h.Get("X-C") != "c" || h.Get("X-D") != "d" || h.Get("X-E") != "e" {
			t.Errorf("headers damaged by append %v", h)
		}
		c.Request.Header = replacement
		return flux.Empty(204)
	})))
	var req fasthttp.RequestCtx
	req.Init(&fasthttp.Request{}, nil, nil)
	req.Request.SetRequestURI("/")
	req.Request.Header.Add("X-A", "first")
	req.Request.Header.Add("X-A", "second")
	for _, letter := range []string{"b", "c", "d", "e"} {
		req.Request.Header.Add("X-"+letter, letter)
	}
	for range 2 {
		req.Response.Reset()
		srv.Handler(&req)
		if req.Response.StatusCode() != 204 || replacement.Get("X-External") != "keep" {
			t.Fatal(req.Response.StatusCode(), replacement)
		}
	}
}

func TestNativeUploadCleanup(t *testing.T) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("upload", "sample.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "payload"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	var upload *multipart.FileHeader
	srv := fastflux.New(flux.Compile(flux.POST("/", func(c flux.Context) flux.Reply {
		if err := c.Request.ParseMultipartForm(0); err != nil {
			t.Fatal(err)
		}
		f := c.Request.MultipartForm
		t.Cleanup(func() { _ = f.RemoveAll() })
		upload = f.File["upload"][0]
		return flux.Empty(204)
	})))
	var req fasthttp.RequestCtx
	req.Init(&fasthttp.Request{}, nil, nil)
	req.Request.Header.SetMethod("POST")
	req.Request.SetRequestURI("/")
	req.Request.Header.SetContentType(form.FormDataContentType())
	req.Request.SetBody(body.Bytes())
	srv.Handler(&req)
	if upload == nil || req.Response.StatusCode() != 204 {
		t.Fatal(req.Response.StatusCode())
	}
	if f, err := upload.Open(); err == nil {
		f.Close()
		t.Fatal("temporary upload survived request cleanup")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
