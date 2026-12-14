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
