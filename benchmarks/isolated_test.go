package benchmarks

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestHTTPWorker runs only in a subprocess. Profile flags supplied to this
// binary capture the server alone, excluding the concurrent load generator.
func TestHTTPWorker(t *testing.T) {
	name := os.Getenv("OMNIFLUX_WORKER")
	if name == "" {
		t.Skip("started by TestIsolated")
	}
	var h http.Handler
	for _, r := range routers() {
		if name == r.name {
			h = r.h
		}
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

func runWorker(t *testing.T, round int, name string, procs int) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := name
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
	if procs > 0 {
		measure(t, round, 384, fmt.Sprintf("%s-P%d", name, procs), strings.TrimSpace(line))
		return
	}
	clients := []int{96, 384, 768}
	if round%2 == 0 {
		slices.Reverse(clients)
	}
	for _, n := range clients {
		measure(t, round, n, name, strings.TrimSpace(line))
	}
}

// BenchmarkConcurrentJSON isolates routing and JSON work across cores.
func BenchmarkConcurrentJSON(b *testing.B) {
	subjects := routers()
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
