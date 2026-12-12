package omniflux_test

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
)

func TestGracefulShutdown(t *testing.T) {
	s := flux.NewServer("127.0.0.1:0")
	s.DrainDelay = 50 * time.Millisecond
	s.ShutdownTimeout = 2 * time.Second

	started, release := make(chan struct{}), make(chan struct{})
	app := flux.Compile(flux.Route("GET /readyz", s.Ready), flux.Route("GET /work", func(flux.Context) flux.Reply {
		close(started)
		<-release
		return flux.Empty(204)
	}))
	ln, err := net.Listen("tcp", s.HTTP.Addr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln, app) }()
	if request(app, "GET", "/readyz").Code != 200 {
		t.Fatal("not ready")
	}
	finished := make(chan int, 1)
	go func() {
		res, err := http.Get("http://" + ln.Addr().String() + "/work")
		if err != nil {
			finished <- 0
			return
		}
		res.Body.Close()
		finished <- res.StatusCode
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request never started")
	}
	cancel()
	deadline := time.Now().Add(time.Second)
	for request(app, "GET", "/readyz").Code != 503 {
		if time.Now().After(deadline) {
			t.Fatal("readiness did not change")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("server returned during active request")
	case <-time.After(75 * time.Millisecond):
	}
	close(release)
	if code := <-finished; code != 204 {
		t.Fatalf("active request returned %d", code)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
