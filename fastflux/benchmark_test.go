package fastflux

import (
	"context"
	"net"
	"net/http"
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
