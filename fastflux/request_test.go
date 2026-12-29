package fastflux

import (
	"context"
	"net/url"
	"strings"
	"testing"

	flux "github.com/herlanai/omniflux"
	"github.com/valyala/fasthttp"
)

func TestManagedRequestHeaders(t *testing.T) {
	type headers struct{ host, agent, accept, encoding, auth, cookie string }
	first := headers{"one.test", "agent-1", "text/plain", "gzip", "Bearer a", "sid=a"}
	next := headers{"two.test", "agent-2", "text/html", "deflate", "Bearer b", "sid=b"}
	large := strings.Repeat("x", 257)
	want := []headers{first, first, next, {large, large, large, large, "", ""}, {"one.test", "", "", "", "", ""}, first}
	var got []headers
	server := New(flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		// Retain the strings to check that later parser reuse cannot change them.
		got = append(got, headers{c.Request.Host, c.Header("User-Agent"), c.Header("Accept"),
			c.Header("Accept-Encoding"), c.Header("Authorization"), c.Header("Cookie")})
		return flux.Empty(204)
	})))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	conn := &managedConn{ctx: ctx, cancel: cancel}
	var c fasthttp.RequestCtx
	c.Init2(conn, nil, false)
	for _, h := range want {
		c.Request.Reset()
		c.Response.Reset()
		c.Request.SetRequestURI("/")
		c.Request.Header.SetHost(h.host)
		for k, v := range map[string]string{
			"User-Agent": h.agent, "Accept": h.accept, "Accept-Encoding": h.encoding,
			"Authorization": h.auth, "Cookie": h.cookie,
		} {
			if v != "" {
				c.Request.Header.Set(k, v)
			}
		}
		server.Handler(&c)
		if c.Response.StatusCode() != 204 || len(conn.host) > 256 || len(conn.agent) > 256 ||
			len(conn.accept) > 256 || len(conn.encoding) > 256 {
			t.Fatal("unexpected response or unbounded header retention")
		}
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("request %d got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func FuzzTarget(f *testing.F) {
	for _, raw := range []string{"/", "/a?", "//host/path?a?b", "/x//../.", "/x%2fy", "/a#x", "/a?b=%", "/a?b=\x00", "/中文", "*"} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		want, err := url.ParseRequestURI(raw)
		target, ok := parseTarget(raw)
		if ok != (err == nil && strings.HasPrefix(raw, "/") && !strings.Contains(raw, "#")) {
			t.Fatalf("target %q accepted=%t, parse error %v", raw, ok, err)
		}
		if !ok {
			return
		}
		var c fasthttp.RequestCtx
		c.Init(&fasthttp.Request{}, nil, nil)
		var r request
		r.init(&c, target, nil)
		if r.RequestURI != raw || target.path != want.Path || *r.URL != *want {
			t.Fatalf("target %q decoded as %#v, want %#v", raw, r.URL, want)
		}
	})
}
