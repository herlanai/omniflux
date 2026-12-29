package fastflux

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	flux "github.com/herlanai/omniflux"
	"github.com/valyala/fasthttp"
)

// BenchmarkNative includes the adapter and JSON encoding, without network I/O.
func BenchmarkNative(b *testing.B) {
	service := flux.Compile(flux.ServeJSON("/items/{id}", func(c flux.Context) string { return c.Path("id") }))
	mixed := service.WithFallback(http.NotFoundHandler())
	for _, name := range []string{"Strict", "Auto", "Mixed"} {
		b.Run(name, func(b *testing.B) {
			server := New(service)
			if name == "Mixed" {
				server = mixedServer(mixed, mixed)
			}
			var c fasthttp.RequestCtx
			addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8000}
			if name == "Strict" {
				c.Init(&fasthttp.Request{}, addr, nil)
			} else {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.Init2(&managedConn{ctx: ctx, remote: addr.String(), cancel: cancel}, nil, false)
			}
			c.Request.SetRequestURI("/items/42")
			c.Request.Header.SetMethod("GET")
			c.Request.Header.SetHost("localhost")
			b.ReportAllocs()
			for b.Loop() {
				c.Response.Reset()
				server.Handler(&c)
			}
			if string(c.Response.Body()) != "\"42\"" {
				b.Fatal(c.Response.String())
			}
		})
	}
}

// BenchmarkNativePost includes decoding, path lookup and response encoding.
func BenchmarkNativePost(b *testing.B) {
	echo := flux.DefineContext("echo", "Echo text", func(c flux.Context, in string) (string, error) {
		return c.Path("id") + ":" + in, nil
	})
	server := New(flux.Compile(flux.AcceptJSON("/items/{id}", echo)))
	var c fasthttp.RequestCtx
	c.Init(&fasthttp.Request{}, nil, nil)
	c.Request.Header.SetMethod(http.MethodPost)
	c.Request.Header.SetHost("localhost")
	c.Request.Header.SetContentType("application/json")
	c.Request.SetRequestURI("/items/42")
	c.Request.SetBodyString(`"hello"`)
	b.ReportAllocs()
	for b.Loop() {
		c.Response.Reset()
		server.Handler(&c)
	}
	if c.Response.StatusCode() != http.StatusOK || string(c.Response.Body()) != `"42:hello"` {
		b.Fatal(c.Response.String())
	}
}

func BenchmarkNativeReply(b *testing.B) {
	server := New(flux.Compile(flux.GET("/org/{org}/users/{id}", func(c flux.Context) flux.Reply {
		return flux.Text(http.StatusOK, c.Path("org")+"/"+c.Path("id"))
	})))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var c fasthttp.RequestCtx
	c.Init2(&managedConn{ctx: ctx, remote: "127.0.0.1:8000", cancel: cancel}, nil, false)
	c.Request.SetRequestURI("/org/red/users/42")
	c.Request.Header.SetHost("localhost")
	b.ReportAllocs()
	for b.Loop() {
		c.Response.Reset()
		server.Handler(&c)
	}
	if c.Response.StatusCode() != http.StatusOK || string(c.Response.Body()) != "red/42" ||
		string(c.Response.Header.ContentType()) != "text/plain; charset=utf-8" {
		b.Fatal(c.Response.String())
	}
}

// BenchmarkAgentInput isolates a large, already-buffered agent input. The
// endpoint returns a small result so echo encoding cannot hide decode costs.
func BenchmarkAgentInput(b *testing.B) {
	type prompt struct {
		Text string `json:"text"`
	}
	type result struct {
		Size int `json:"size"`
	}
	op := flux.DefineContext("size", "Count input bytes", func(c flux.Context, p prompt) (result, error) {
		return result{len(p.Text)}, nil
	})
	s := New(flux.Compile(flux.AcceptJSON("/size", op)))
	for _, n := range []int{4096, 131072} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var c fasthttp.RequestCtx
			c.Init(&fasthttp.Request{}, nil, nil)
			c.Request.Header.SetMethod("POST")
			c.Request.Header.SetHost("localhost")
			c.Request.SetRequestURI("/size")
			c.Request.SetBodyString(`{"text":"` + strings.Repeat("a", n) + `"}`)
			want := fmt.Sprintf(`{"size":%d}`, n)
			b.ReportAllocs()
			for b.Loop() {
				c.Response.Reset()
				s.Handler(&c)
				if c.Response.StatusCode() != 200 || string(c.Response.Body()) != want {
					b.Fatal(c.Response.String())
				}
			}
		})
	}
}

// BenchmarkNativeResponse includes a managed connection, common request
// headers, a query lookup and a dynamically encoded response.
func BenchmarkNativeResponse(b *testing.B) {
	type result struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	for _, n := range []int{16, 4096, 131072} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			text := strings.Repeat("a", n)
			server := New(flux.Compile(flux.ServeJSON("/items/{id}", func(c flux.Context) result {
				if c.Query("lang") != "zh" || c.Header("Accept") != "application/json" {
					b.Fatal("missing query or header")
				}
				return result{c.Path("id"), text}
			})))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var c fasthttp.RequestCtx
			c.Init2(&managedConn{ctx: ctx, remote: "127.0.0.1:8000", cancel: cancel}, nil, false)
			c.Request.SetRequestURI("/items/42?lang=zh&format=json")
			c.Request.Header.SetMethod(http.MethodGet)
			c.Request.Header.SetHost("localhost")
			c.Request.Header.SetUserAgent("Go-http-client/1.1")
			c.Request.Header.Set("Accept", "application/json")
			c.Request.Header.Set("Accept-Encoding", "gzip")
			b.ReportAllocs()
			for b.Loop() {
				c.Response.Reset()
				server.Handler(&c)
			}
			if c.Response.StatusCode() != 200 || string(c.Response.Body()) != `{"id":"42","text":"`+text+`"}` {
				b.Fatal("invalid JSON response")
			}
		})
	}
}
