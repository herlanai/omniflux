package omniflux

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Server adds readiness and bounded graceful shutdown to a standard HTTP server.
// Configure HTTP before calling Serve. Use one Server per listener.
type Server struct {
	HTTP     *http.Server
	draining atomic.Bool
	// DrainDelay gives load balancers time to observe the readiness change.
	DrainDelay time.Duration
	// ShutdownTimeout bounds the wait for active requests after DrainDelay.
	ShutdownTimeout time.Duration
}

// NewServer sets conservative header and idle timeouts. Streaming handlers
// should set their own write deadlines using http.ResponseController.
func NewServer(addr string) *Server {
	return &Server{
		HTTP: &http.Server{
			Addr:              addr,
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       90 * time.Second,
		},
		ShutdownTimeout: 30 * time.Second,
	}
}

// Ready returns 503 during shutdown. Register it on the readiness probe route.
func (s *Server) Ready(Context) Reply {
	if s.draining.Load() {
		return Empty(http.StatusServiceUnavailable)
	}
	return Empty(http.StatusOK)
}

// ListenAndServe binds the configured TCP address and serves until cancellation.
func (s *Server) ListenAndServe(ctx context.Context, handler http.Handler) error {
	ln, err := net.Listen("tcp", s.HTTP.Addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln, handler)
}

// Serve owns ln. Cancellation marks the replica unready, waits for load
// balancers, then drains active requests. On timeout it closes active sockets.
func (s *Server) Serve(ctx context.Context, ln net.Listener, handler http.Handler) error {
	if handler == nil {
		ln.Close()
		return errors.New("omniflux: nil handler")
	}
	// A compiled service already traces every route, including misses.
	if _, ok := handler.(*Service); !ok {
		handler = Around(handler)
	}
	s.HTTP.Handler = handler
	done := make(chan error, 1)
	go func() { done <- s.HTTP.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		s.draining.Store(true)
		time.Sleep(s.DrainDelay)
		stop, cancel := context.WithTimeout(context.Background(), s.ShutdownTimeout)
		defer cancel()
		if err := s.HTTP.Shutdown(stop); err != nil {
			_ = s.HTTP.Close()
			return err
		}
		err := <-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
