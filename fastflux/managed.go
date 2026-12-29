package fastflux

import (
	"context"
	"errors"
	"net"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/valyala/fasthttp"
)

// Mode selects a transport once per listener, before reading any requests.
type Mode uint8

const (
	// Auto uses fasthttp for native services on plain TCP with default HTTP
	// settings. Mixed services, wrapped listeners and custom HTTP settings
	// use the standard server.
	Auto Mode = iota
	// Standard preserves net/http semantics, including disconnect cancellation.
	Standard
	// FastHTTP opts into buffered HTTP/1.1 uploads and adapted HTTP handlers.
	// Responses may stream. Use Standard for disconnect cancellation.
	FastHTTP
)

// Server has the same lifecycle as flux.Server. Configure it before serving.
// Use one instance per listener.
type Server struct {
	*flux.Server
	Mode Mode
	// MaxRequestBodySize applies only to fasthttp. Zero keeps its 1 MiB
	// FastFlux default. Use flux.MaxBody for a route limit on both engines.
	MaxRequestBodySize int
	// WriteBufferSize sets the fasthttp write buffer in bytes. Zero uses
	// its default (4 KiB). Larger buffers can reduce writes for HTTP/1.1
	// pipelines at the cost of more memory per active writer.
	WriteBufferSize int
	draining        atomic.Bool
}

// NewServer returns a server in Auto mode with the defaults of flux.NewServer.
func NewServer(addr string) *Server {
	return &Server{Server: flux.NewServer(addr)}
}

// Ready returns 503 from the start of the drain delay on either transport.
func (s *Server) Ready(c flux.Context) flux.Reply {
	if s.draining.Load() {
		return flux.Empty(http.StatusServiceUnavailable)
	}
	return s.Server.Ready(c)
}

func (s *Server) ListenAndServe(ctx context.Context, handler http.Handler) error {
	ln, err := net.Listen("tcp", s.HTTP.Addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln, handler)
}

// Serve owns ln. A connection stays on one transport for its entire lifetime.
func (s *Server) Serve(ctx context.Context, ln net.Listener, handler http.Handler) error {
	service, compiled := handler.(*flux.Service)
	if handler == nil || (compiled && service == nil) {
		ln.Close()
		return errors.New("fastflux: nil handler")
	}
	if s.Mode == Standard || (s.Mode == Auto && (!compiled || !service.NativeOnly())) {
		return s.Server.Serve(ctx, ln, handler)
	}
	// Compare only at startup. This also detects hooks and protocol options
	// added by newer versions of Go. Never silently discard HTTP configuration.
	_, tcp := ln.(*net.TCPListener)
	if !tcp || !reflect.DeepEqual(s.HTTP, flux.NewServer(s.HTTP.Addr).HTTP) {
		if s.Mode == Auto {
			return s.Server.Serve(ctx, ln, handler)
		}
		ln.Close()
		return errors.New("fastflux: FastHTTP requires plain TCP and default HTTP settings")
	}
	if (s.Mode != Auto && s.Mode != FastHTTP) || s.MaxRequestBodySize < 0 {
		ln.Close()
		return errors.New("fastflux: invalid mode or body limit")
	}
	if s.WriteBufferSize < 0 {
		ln.Close()
		return errors.New("fastflux: negative write buffer size")
	}
	var server *fasthttp.Server
	if s.Mode == Auto {
		server = New(service)
	} else {
		server = mixedServer(handler, service)
	}
	if s.MaxRequestBodySize > 0 {
		server.MaxRequestBodySize = s.MaxRequestBodySize
	}
	server.WriteBufferSize = s.WriteBufferSize
	return s.serveFast(ctx, ln, server)
}

// fasthttp.ShutdownWithContext leaves active sockets open on timeout.
// Track connections so the managed server can force-close them just like
// flux.Server. Hijacked connections belong to the application.
type managedListener struct {
	net.Listener
	started chan struct{}
	once    sync.Once
	active  sync.Map
}

type managedConn struct {
	net.Conn
	remote string
	ctx    context.Context
	cancel context.CancelFunc
	// Only the connection's serial HTTP/1.1 reader accesses these strings.
	// Keep no credentials, cookies, request IDs or request targets here.
	host, agent, accept, encoding string
}

func (c *managedConn) Close() error {
	c.cancel()
	return c.Conn.Close()
}

func (ln *managedListener) Accept() (net.Conn, error) {
	// Shutdown before fasthttp registers the listener would be a no-op.
	ln.once.Do(func() { close(ln.started) })
	c, err := ln.Listener.Accept()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	conn := &managedConn{Conn: c, remote: c.RemoteAddr().String(), ctx: ctx, cancel: cancel}
	ln.active.Store(conn, struct{}{})
	return conn, nil
}

func (s *Server) serveFast(ctx context.Context, listener net.Listener, server *fasthttp.Server) error {
	ln := &managedListener{Listener: listener, started: make(chan struct{})}
	server.ConnState = func(c net.Conn, state fasthttp.ConnState) {
		if state == fasthttp.StateClosed || state == fasthttp.StateHijacked {
			ln.active.Delete(c)
		}
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	<-ln.started
	select {
	case err := <-done:
		ln.Close()
		return err
	case <-ctx.Done():
		s.draining.Store(true)
		time.Sleep(s.DrainDelay)
		stop, cancel := context.WithTimeout(context.Background(), s.ShutdownTimeout)
		defer cancel()
		err := server.ShutdownWithContext(stop)
		serveErr := <-done
		if err != nil {
			ln.active.Range(func(key, _ any) bool {
				_ = key.(net.Conn).Close()
				return true
			})
			return err
		}
		return serveErr
	}
}
