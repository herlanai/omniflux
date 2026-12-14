// Run with go run ./example from the fastflux module.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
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
	mixed := flag.Bool("mixed", false, "add an SSE route on the same fasthttp listener")
	flag.Parse()
	srv := fastflux.NewServer(*addr)
	routes := []flux.Binding{
		flux.GET("/readyz", srv.Ready),
		flux.ServeJSON("/json/{id}", func(c flux.Context) item {
			return item{ID: c.Path("id")}
		}),
	}
	if *mixed {
		srv.Mode = fastflux.FastHTTP
		routes = append(routes, flux.HTTP("GET /events", http.HandlerFunc(events)))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("Listening on http://%s", *addr)
	if err := srv.ListenAndServe(ctx, flux.Compile(routes...)); err != nil {
		log.Fatal(err)
	}
}

func events(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)
	for i := range 3 {
		if i > 0 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Second):
			}
		}
		if _, err := fmt.Fprintf(w, "data: %d\n\n", i); err != nil || rc.Flush() != nil {
			return
		}
	}
}
