package fastflux

import (
	"context"
	"sync"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
)

func TestRequestContext(t *testing.T) {
	for _, mode := range []string{"return", "late", "connection"} {
		t.Run(mode, func(t *testing.T) {
			parent, closeConn := context.WithCancel(t.Context())
			defer closeConn()
			c := &requestContext{Context: parent, id: "trace"}
			if c.Err() != nil || context.Cause(c) != nil || flux.TraceID(c) != "trace" || c.child.Load() != nil {
				t.Fatal("unexpected initial state")
			}
			if mode == "late" {
				c.cancel()
			}
			first := c.Done()
			child, cancel := context.WithCancel(c)
			defer cancel()
			called := make(chan struct{})
			stop := context.AfterFunc(c, func() { close(called) })
			defer stop()
			switch mode {
			case "return":
				c.cancel()
			case "connection":
				closeConn()
			}
			select {
			case <-called:
			case <-time.After(2 * time.Second):
				t.Fatal("AfterFunc did not run")
			}
			if c.Done() != first || c.Err() != context.Canceled || context.Cause(c) != context.Canceled ||
				child.Err() != context.Canceled || flux.TraceID(child) != "trace" {
				t.Fatal("cancellation, channel identity or trace lost")
			}
			if mode != "connection" && parent.Err() != nil {
				t.Fatal("handler canceled its connection")
			}
			c.cancel()
		})
	}
}

func TestRequestContextConcurrentDone(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	for range 128 {
		c := &requestContext{Context: parent, id: "request"}
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			wg.Go(func() {
				<-start
				done := c.Done()
				if e := c.Err(); e != nil && e != context.Canceled {
					t.Error(e)
				}
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("missed cancellation")
				}
				if done != c.Done() || context.Cause(c) != context.Canceled || flux.TraceID(c) != "request" {
					t.Error("inconsistent context")
				}
			})
		}
		close(start)
		c.cancel()
		wg.Wait()
	}
}
