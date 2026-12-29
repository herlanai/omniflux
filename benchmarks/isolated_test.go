package benchmarks

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fastflux"
)

// TestHTTPWorker runs only in a subprocess. Profile flags supplied to this
// binary capture the server alone, excluding the concurrent load generator.
func TestHTTPWorker(t *testing.T) {
	name := os.Getenv("OMNIFLUX_WORKER")
	if name == "" {
		t.Skip("started by TestIsolated")
	}
	var h http.Handler
	managed := name == "Flux" || name == "Auto" || name == "Auto16K" || name == "Mixed"
	for _, r := range tracedRouters() {
		if name == r.name || (name == "FastFlux" || managed) && r.name == "OmniFlux" {
			h = r.h
		}
	}
	if name == "Chi" || name == "HttpRouter" {
		h = peerRouter(name)
	}
	if name == "Reply" {
		h = makeRouters(false)[0].h
	}
	if name == "Plain" {
		// An intentionally minimal control to estimate shared transport costs.
		data := []byte(`{"id":"42"}`)
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(data)
		})
	}
	if h == nil {
		t.Fatalf("unknown worker %q", name)
	}
	if name == "FastFlux" || managed {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		var shutdown func(context.Context) error
		if name == "FastFlux" {
			s := fastflux.New(h.(*flux.Service))
			go func() { done <- s.Serve(ln) }()
			shutdown = s.ShutdownWithContext
		} else {
			s := fastflux.NewServer("")
			if name == "Auto16K" {
				s.WriteBufferSize = 16 << 10
			}
			if name == "Mixed" {
				h = h.(*flux.Service).WithFallback(http.NotFoundHandler())
				s.Mode = fastflux.FastHTTP
			}
			run, stop := context.WithCancel(t.Context())
			serve := s.Serve
			if name == "Flux" {
				serve = flux.NewServer("").Serve
			}
			go func() { done <- serve(run, ln, h) }()
			shutdown = func(context.Context) error { stop(); return nil }
		}
		fmt.Println("http://" + ln.Addr().String())
		_, _ = io.Copy(io.Discard, os.Stdin)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		return
	}
	s := serveLoopback(t, h)
	defer s.Close()
	fmt.Println(s.URL)
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// TestIsolated uses the same workload as TestLoad, but separate processes
// for server and client. An older test binary can serve as a paired control.
func TestIsolated(t *testing.T) {
	if os.Getenv("OMNIFLUX_ISOLATED") != "1" {
		t.Skip("set OMNIFLUX_ISOLATED=1")
	}
	fmt.Println("round,clients,framework,requests,failed,req_per_sec,p50_ms,p99_ms")
	names := []string{"Reply", "OmniFlux", "Gin", "Plain"}
	if os.Getenv("OMNIFLUX_BASELINE") != "" {
		names = []string{"Baseline", "OmniFlux", "Gin"}
	}
	if os.Getenv("OMNIFLUX_FAST") == "1" {
		names = append(names, "FastFlux")
	}
	if os.Getenv("OMNIFLUX_TRACE_COMPARE") == "1" {
		names = append(names, "GinTrace")
		if !slices.Contains(names, "Plain") {
			names = append(names, "Plain")
		}
	}
	if os.Getenv("OMNIFLUX_PROFILE") != "" {
		runWorker(t, 1, "OmniFlux", 0)
		return
	}
	for round := 1; round <= 3; round++ {
		for _, name := range names {
			runWorker(t, round, name, 0)
		}
		names = append(names[1:], names[0])
	}
}

// TestScheduler holds the client configuration fixed and varies only
// server parallelism to measure the cost of scheduler contention.
func TestScheduler(t *testing.T) {
	if os.Getenv("OMNIFLUX_SCHEDULER") != "1" {
		t.Skip("set OMNIFLUX_SCHEDULER=1")
	}
	fmt.Println("round,clients,framework,requests,failed,req_per_sec,p50_ms,p99_ms")
	for round := 1; round <= 3; round++ {
		for i := range 3 {
			procs := 4 * (1 + (i+round-1)%3)
			names := []string{"OmniFlux", "Gin"}
			if (round+i)%2 == 0 {
				slices.Reverse(names)
			}
			for _, name := range names {
				runWorker(t, round, name, procs)
			}
		}
	}
}

// TestTransport holds the client count fixed and rotates both server CPU
// budgets and implementation order. The handlers and paths are identical.
func TestTransport(t *testing.T) {
	if os.Getenv("OMNIFLUX_TRANSPORT") != "1" {
		t.Skip("set OMNIFLUX_TRANSPORT=1")
	}
	fmt.Println("round,clients,framework,requests,failed,req_per_sec,p50_ms,p99_ms")
	names := []string{"OmniFlux", "FastFlux", "Gin"}
	for round := 1; round <= len(names); round++ {
		for i := range 3 {
			procs := [...]int{1, 4, 12}[(i+round-1)%3]
			for _, name := range names {
				runWorker(t, round, name, procs)
			}
		}
		names = append(names[1:], names[0])
	}
}

// TestEngines uses the public server constructors. Rotate both framework
// and workload order. The depth-one wire client controls for client overhead.
// A previous test binary lets both engines serve as paired controls.
func TestEngines(t *testing.T) {
	if os.Getenv("OMNIFLUX_ENGINES") != "1" {
		t.Skip("set OMNIFLUX_ENGINES=1")
	}
	if os.Getenv("OMNIFLUX_WIRE") == "1" {
		t.Fatal("unset OMNIFLUX_WIRE for the http.Client comparison")
	}
	names := []string{"Auto", "Flux", "Gin", "GinTrace"}
	if os.Getenv("OMNIFLUX_BUFFER") == "1" {
		names = append(names, "Auto16K")
	}
	if os.Getenv("OMNIFLUX_BASELINE") != "" {
		names = append(names, "PreviousAuto", "PreviousFlux")
	}
	fmt.Println("http.Client: round,clients,framework,requests,failed,req_per_sec,p50_ms,p99_ms")
	fmt.Println("wire: round,connections,depth,framework,requests,failed_batches,req_per_sec,batch_p50_ms,batch_p99_ms")
	for round := 1; round <= len(names); round++ {
		for _, name := range names {
			withWorker(t, round, name, 0, func(base string) {
				for i := range 4 {
					switch (i + round - 1) % 4 {
					case 0:
						measure(t, round, 96, name, base)
					case 1:
						measure(t, round, 384, name, base)
					case 2:
						measureBatches(t, round, 384, name, base, 1, true)
					case 3:
						measureBatches(t, round, 6, name, base, 64, true)
					}
				}
			})
		}
		names = append(names[1:], names[0])
	}
}

// TestManaged compares the same native route on each transport. Optionally
// supply an older test binary to run its FastFlux worker as the baseline.
func TestManaged(t *testing.T) {
	if os.Getenv("OMNIFLUX_MANAGED") != "1" {
		t.Skip("set OMNIFLUX_MANAGED=1")
	}
	fmt.Println("round,connections,depth,framework,requests,failed_batches,req_per_sec,batch_p50_ms,batch_p99_ms")
	names := []string{"FastFlux", "Auto", "Mixed"}
	for round := 1; round <= len(names); round++ {
		for _, name := range names {
			withWorker(t, round, name, 0, func(base string) {
				for _, depth := range []int{1, 64} {
					measureBatches(t, round, 384/depth, name, base, depth, true)
				}
			})
		}
		names = append(names[1:], names[0])
	}
}

// TestPipeline keeps up to 384 requests outstanding. Each response must
// match the corresponding path in order. Latencies cover a complete batch.
func TestPipeline(t *testing.T) {
	if os.Getenv("OMNIFLUX_PIPELINE") != "1" {
		t.Skip("set OMNIFLUX_PIPELINE=1")
	}
	fmt.Println("round,connections,depth,framework,requests,failed_batches,req_per_sec,batch_p50_ms,batch_p99_ms")
	names := []string{"OmniFlux", "FastFlux", "Gin"}
	for round := 1; round <= len(names); round++ {
		for _, name := range names {
			withWorker(t, round, name, 0, func(base string) {
				for i := range 3 {
					depth := [...]int{1, 16, 64}[(i+round-1)%3]
					measureBatches(t, round, 384/depth, name, base, depth, true)
				}
			})
		}
		names = append(names[1:], names[0])
	}
}

func runWorker(t *testing.T, round int, name string, procs int) {
	t.Helper()
	withWorker(t, round, name, procs, func(base string) {
		if procs > 0 {
			measure(t, round, 384, fmt.Sprintf("%s-P%d", name, procs), base)
			return
		}
		clients := []int{96, 384, 768}
		if round%2 == 0 {
			slices.Reverse(clients)
		}
		for _, n := range clients {
			measure(t, round, n, name, base)
		}
	})
}

func withWorker(t *testing.T, round int, name string, procs int, run func(string)) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := name
	if name == "FastFlux" && os.Getenv("OMNIFLUX_FAST_BASELINE") != "" {
		bin = os.Getenv("OMNIFLUX_FAST_BASELINE")
	}
	if name == "PreviousAuto" || name == "PreviousFlux" {
		bin = os.Getenv("OMNIFLUX_BASELINE")
		worker = strings.TrimPrefix(name, "Previous")
	}
	if name == "Baseline" {
		bin = os.Getenv("OMNIFLUX_BASELINE")
		worker = "OmniFlux"
	}
	cmd := exec.CommandContext(t.Context(), bin, "-test.run=^TestHTTPWorker$")
	if dir := os.Getenv("OMNIFLUX_PROFILE"); dir != "" && procs == 0 && round == 1 && name == "OmniFlux" {
		cmd.Args = append(cmd.Args, "-test.cpuprofile="+dir+"/server.cpu", "-test.memprofile="+dir+"/server.mem", "-test.mutexprofile="+dir+"/server.mutex")
	}
	cmd.Env = append(os.Environ(), "OMNIFLUX_WORKER="+worker)
	if procs > 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GOMAXPROCS=%d", procs))
	}
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		_, _ = io.Copy(io.Discard, out)
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	reader := bufio.NewReader(out)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "http://127.0.0.1:") {
		t.Fatalf("worker startup: %q %v", line, err)
	}
	run(strings.TrimSpace(line))
}

// BenchmarkConcurrentJSON isolates routing and JSON work across cores.
func BenchmarkConcurrentJSON(b *testing.B) {
	subjects := tracedRouters()
	subjects = append(subjects, subject{"Reply", makeRouters(false)[0].h})
	for _, r := range subjects {
		b.Run(r.name, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				req := httptest.NewRequest("GET", "/json/42", nil)
				w := &sink{header: make(http.Header)}
				for pb.Next() {
					clear(w.header)
					r.h.ServeHTTP(w, req)
				}
			})
		})
	}
}
