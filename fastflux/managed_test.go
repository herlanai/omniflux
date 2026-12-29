package fastflux_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fastflux"
)

func TestSelection(t *testing.T) {
	app := flux.Compile(flux.POST("/", func(c flux.Context) flux.Reply { return flux.Empty(204) }))
	for _, tc := range []struct {
		name      string
		mode      fastflux.Mode
		configure bool
		h         http.Handler
		want      int
	}{
		{"native", fastflux.Auto, false, app, 413},
		{"explicit standard", fastflux.Standard, false, app, 204},
		{"custom HTTP", fastflux.Auto, true, app, 204},
		{"mixed", fastflux.Auto, false, app.WithFallback(http.NotFoundHandler()), 204},
		{"adapted", fastflux.FastHTTP, false, app.WithFallback(http.NotFoundHandler()), 413},
		{"outer HTTP layer", fastflux.FastHTTP, false, flux.Around(app), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fastflux.NewServer("")
			s.Mode, s.MaxRequestBodySize = tc.mode, 3
			s.WriteBufferSize = 16 << 10
			if tc.configure {
				s.HTTP.WriteTimeout = 5 * time.Second
			}
			base := runServer(t, s, listen(t), tc.h)
			client := &http.Client{Timeout: 3 * time.Second}
			res, err := client.Post(base+"/", "text/plain", strings.NewReader("four"))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != tc.want || res.Header.Get(flux.TraceHeader) == "" {
				t.Fatal(res.Status, res.Header)
			}
		})
	}
}

func TestHTTP2(t *testing.T) {
	// Borrow the test server's certificate and trusted client.
	peer := httptest.NewUnstartedServer(http.NotFoundHandler())
	peer.EnableHTTP2 = true
	peer.StartTLS()
	defer peer.Close()
	ln := tls.NewListener(listen(t), peer.TLS.Clone())
	base := runServer(t, fastflux.NewServer(""), ln, flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		return flux.Text(200, c.Request.Proto)
	})))
	client := peer.Client()
	client.Timeout = 3 * time.Second
	res, err := client.Get("https" + strings.TrimPrefix(base, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.ProtoMajor != 2 || string(body) != "HTTP/2.0" {
		t.Fatal(res.Proto, string(body), err)
	}
}

func TestStreamingUpload(t *testing.T) {
	first := make(chan struct{})
	h := flux.HTTP("POST /upload", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b [1]byte
		if _, err := io.ReadFull(r.Body, b[:]); err != nil {
			return
		}
		close(first)
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil || n != 1<<20 {
			t.Errorf("read %d: %v", n, err)
		}
		w.WriteHeader(204)
	}))
	base := startMode(t, fastflux.Auto, flux.Compile(h))
	pr, pw := io.Pipe()
	defer pw.Close()
	done := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		res, err := client.Post(base+"/upload", "application/octet-stream", pr)
		if err == nil {
			res.Body.Close()
			if res.StatusCode != 204 {
				err = errors.New(res.Status)
			}
		}
		done <- err
	}()
	if _, err := pw.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("server buffered the upload")
	}
	if _, err := pw.Write(make([]byte, 1<<20)); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDisconnect(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	app := flux.Compile(flux.GET("/", func(c flux.Context) flux.Reply {
		close(started)
		select {
		case <-c.Done():
			close(stopped)
		case <-time.After(4 * time.Second):
		}
		return flux.Empty(204)
	}))
	base := startMode(t, fastflux.Standard, app)
	c, err := net.DialTimeout("tcp", strings.TrimPrefix(base, "http://"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: test\r\n\r\n")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	c.Close()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("missing disconnect cancellation")
	}
}

func TestManagedDrain(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			s := fastflux.NewServer("")
			s.DrainDelay = 30 * time.Millisecond
			if timeout {
				s.ShutdownTimeout = 30 * time.Millisecond
			}
			started, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			app := flux.Compile(flux.GET("/ready", s.Ready), flux.GET("/", func(c flux.Context) flux.Reply {
				close(started)
				select {
				case <-release:
				case <-c.Done():
					close(stopped)
				case <-time.After(4 * time.Second):
				}
				return flux.Empty(204)
			}))
			ln := listen(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.Serve(ctx, ln, app) }()
			finished := make(chan int, 1)
			go func() {
				client := &http.Client{Timeout: 5 * time.Second}
				res, err := client.Get("http://" + ln.Addr().String() + "/")
				if err != nil {
					finished <- 0
					return
				}
				res.Body.Close()
				finished <- res.StatusCode
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("not started")
			}
			cancel()
			deadline := time.Now().Add(time.Second)
			for s.Ready(flux.Context{}).Status != 503 {
				if time.Now().After(deadline) {
					t.Fatal("still ready")
				}
				time.Sleep(time.Millisecond)
			}
			if !timeout {
				close(release)
			}
			select {
			case err := <-done:
				if timeout {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
					select {
					case <-stopped:
					case <-time.After(time.Second):
						t.Fatal("request not canceled")
					}
				} else if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("shutdown hung")
			}
			if status := <-finished; (!timeout && status != 204) || (timeout && status != 0) {
				t.Fatal(status)
			}
		})
	}
}

func TestManagedStartup(t *testing.T) {
	app := flux.Compile()
	for _, tc := range []struct {
		mode      fastflux.Mode
		handler   http.Handler
		custom    bool
		wantError bool
	}{
		{fastflux.Auto, app, false, false},
		{fastflux.FastHTTP, app, true, true},
		{fastflux.Auto, nil, false, true},
		{fastflux.Auto, (*flux.Service)(nil), false, true},
		{fastflux.Mode(255), app, false, true},
	} {
		s := fastflux.NewServer("")
		s.Mode = tc.mode
		if tc.custom {
			s.HTTP.ReadTimeout = time.Second
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ln := listen(t)
		done := make(chan error, 1)
		go func() { done <- s.Serve(ctx, ln, tc.handler) }()
		select {
		case err := <-done:
			if (err != nil) != tc.wantError {
				t.Fatalf("mode %d: %v", tc.mode, err)
			}
		case <-time.After(2 * time.Second):
			ln.Close()
			t.Fatal("startup blocked on canceled context")
		}
		if err := ln.Close(); !errors.Is(err, net.ErrClosed) {
			t.Fatal("listener was not closed", err)
		}
	}
}

func TestNegativeWriteBufferSize(t *testing.T) {
	for _, mode := range []fastflux.Mode{fastflux.Auto, fastflux.FastHTTP} {
		s := fastflux.NewServer("")
		s.Mode, s.WriteBufferSize = mode, -1
		ln := listen(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.Serve(ctx, ln, flux.Compile()); err == nil {
			t.Fatalf("mode %d accepted a negative buffer size", mode)
		}
		if err := ln.Close(); !errors.Is(err, net.ErrClosed) {
			t.Fatal("listener was not closed", err)
		}
	}
}
