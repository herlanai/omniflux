// Run with go run ./example from the fastflux module.
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fastflux"
)

type item struct {
	ID string `json:"id"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	flag.Parse()
	app := flux.Compile(flux.ServeJSON("/json/{id}", func(c flux.Context) item {
		return item{ID: c.Path("id")}
	}))
	srv := fastflux.New(app)
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("Listening on http://%s", ln.Addr())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err = srv.ShutdownWithContext(shutdown); err == nil {
			err = <-done
		}
	}
	if err != nil {
		log.Fatal(err)
	}
}
