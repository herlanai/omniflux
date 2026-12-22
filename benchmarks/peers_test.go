package benchmarks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/julienschmidt/httprouter"
)

// Use the routers' native parameter APIs and encode each response anew.
// Register the same 202 routes as makeRouters without extra middleware.
func peerRouter(name string) http.Handler {
	write := func(w http.ResponseWriter, id string) {
		body, err := json.Marshal(payload{id})
		if err != nil {
			panic(err)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(body)
	}
	check := func(w http.ResponseWriter, ok bool) {
		if ok {
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
	}
	switch name {
	case "Chi":
		r := chi.NewRouter()
		for i := range 100 {
			base := fmt.Sprintf("/v1/services/%d", i)
			r.Get(base, func(w http.ResponseWriter, _ *http.Request) { check(w, true) })
			r.Get(base+"/users/{id}", func(w http.ResponseWriter, req *http.Request) {
				check(w, chi.URLParam(req, "id") == "42")
			})
		}
		r.Get("/teams/{team}/members/{id}", func(w http.ResponseWriter, req *http.Request) {
			check(w, chi.URLParam(req, "team") == "red" && chi.URLParam(req, "id") == "42")
		})
		r.Get("/json/{id}", func(w http.ResponseWriter, req *http.Request) { write(w, chi.URLParam(req, "id")) })
		return r
	case "HttpRouter":
		r := httprouter.New()
		for i := range 100 {
			base := fmt.Sprintf("/v1/services/%d", i)
			r.GET(base, func(w http.ResponseWriter, _ *http.Request, _ httprouter.Params) { check(w, true) })
			r.GET(base+"/users/:id", func(w http.ResponseWriter, _ *http.Request, p httprouter.Params) {
				check(w, p.ByName("id") == "42")
			})
		}
		r.GET("/teams/:team/members/:id", func(w http.ResponseWriter, _ *http.Request, p httprouter.Params) {
			check(w, p.ByName("team") == "red" && p.ByName("id") == "42")
		})
		r.GET("/json/:id", func(w http.ResponseWriter, _ *http.Request, p httprouter.Params) { write(w, p.ByName("id")) })
		return r
	}
	panic("unknown peer")
}

// TestPeers rotates server order. OMNIFLUX_BASELINE can point at an older
// benchmarks.test binary that implements the Auto worker.
func TestPeers(t *testing.T) {
	mode := os.Getenv("OMNIFLUX_PEERS")
	if mode != "1" && mode != "pipeline" {
		t.Skip("set OMNIFLUX_PEERS=1 or pipeline")
	}
	names := []string{"Auto", "Flux", "Gin", "HttpRouter", "Chi"}
	if os.Getenv("OMNIFLUX_BASELINE") != "" {
		names = append(names, "PreviousAuto")
	}
	if mode == "pipeline" {
		fmt.Println("round,connections,depth,framework,requests,failed_batches,req_per_sec,batch_p50_ms,batch_p99_ms")
	} else {
		fmt.Println("round,clients,framework,requests,failed,req_per_sec,p50_ms,p99_ms")
	}
	for round := 1; round <= len(names); round++ {
		for _, name := range names {
			withWorker(t, round, name, 0, func(base string) {
				if mode == "pipeline" {
					measureBatches(t, round, 6, name, base, 64, true)
				} else {
					measure(t, round, 384, name, base)
				}
			})
		}
		names = append(names[1:], names[0])
	}
}
