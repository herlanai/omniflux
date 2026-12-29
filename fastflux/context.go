package fastflux

import (
	"context"
	"sync/atomic"

	"github.com/herlanai/omniflux/internal/transport"
)

// The parent is Background or the managed connection's cancel context.
// Only callers observing Done need a child registered on that connection.
// Keep this object separate from the pooled exchange: derived contexts can
// retain the trace and observe cancellation after the handler returns.
type requestContext struct {
	context.Context
	id    transport.TraceID
	child atomic.Pointer[cancelScope]
}

type cancelScope struct {
	context.Context
	cancel context.CancelFunc
}

var finished = func() *cancelScope {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return &cancelScope{ctx, cancel}
}()

func (c *requestContext) Done() <-chan struct{} {
	s := c.child.Load()
	if s == nil {
		ctx, cancel := context.WithCancel(c.Context)
		s = &cancelScope{ctx, cancel}
		// A concurrent Done or handler return may have won the race.
		// Unregister the unused child and return the same channel to all.
		if !c.child.CompareAndSwap(nil, s) {
			cancel()
			s = c.child.Load()
		}
	}
	return s.Done()
}

func (c *requestContext) Err() error {
	if s := c.child.Load(); s != nil {
		return s.Err()
	}
	return c.Context.Err()
}

func (c *requestContext) Value(key any) any {
	if _, ok := key.(transport.TraceKey); ok {
		return &c.id
	}
	// Let context.WithCancel and context.AfterFunc register directly on
	// the child whose Done channel they just obtained.
	if s := c.child.Load(); s != nil && s != finished {
		return s.Value(key)
	}
	return c.Context.Value(key)
}

func (c *requestContext) cancel() {
	if !c.child.CompareAndSwap(nil, finished) {
		c.child.Load().cancel()
	}
}
