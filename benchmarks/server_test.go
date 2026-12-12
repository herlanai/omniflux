package benchmarks

import (
	"errors"
	"net"
	"net/http"
	"testing"
)

// Use a real listener without httptest.Server's per-request ConnState lock.
// Keep the server configuration identical across the test subjects.
type loopServer struct {
	URL    string
	server *http.Server
	done   chan error
	tb     testing.TB
}

func serveLoopback(tb testing.TB, h http.Handler) *loopServer {
	tb.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	s := &loopServer{URL: "http://" + ln.Addr().String(), server: &http.Server{Handler: h}, done: make(chan error, 1), tb: tb}
	go func() { s.done <- s.server.Serve(ln) }()
	return s
}

func (s *loopServer) Close() {
	if err := s.server.Close(); err != nil {
		s.tb.Error(err)
	}
	if err := <-s.done; !errors.Is(err, http.ErrServerClosed) {
		s.tb.Error(err)
	}
}
