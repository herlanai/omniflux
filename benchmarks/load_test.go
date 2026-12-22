package benchmarks

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestLoad runs a closed-loop concurrency sweep against loopback only. All
// clients finish a warmup request before the common measurement window.
// Run explicitly with OMNIFLUX_LOAD=1. Normal unit tests skip this workload.
func TestLoad(t *testing.T) {
	if os.Getenv("OMNIFLUX_LOAD") != "1" {
		t.Skip("set OMNIFLUX_LOAD=1 to run the concurrency sweep")
	}
	fmt.Println("round,clients,framework,requests,failed,req_per_sec,p50_ms,p99_ms")
	for round := 1; round <= 3; round++ {
		for _, clients := range []int{12, 96, 384, 768} {
			pair := routers()
			if round%2 == 0 {
				slices.Reverse(pair)
			}
			for _, app := range pair {
				sweep(t, round, clients, app.name, app.h)
			}
		}
	}
}

func sweep(t *testing.T, round, clients int, name string, h http.Handler) {
	server := serveLoopback(t, h)
	defer server.Close()
	measure(t, round, clients, name, server.URL)
}

func measure(t *testing.T, round, clients int, name, base string) {
	measureBatches(t, round, clients, name, base, 1, false)
}

func measureBatches(t *testing.T, round, clients int, name, base string, depth int, pipeline bool) {
	// Establish dedicated connections in batches to keep the listener's
	// initial connection backlog out of the steady-state HTTP measurement.
	dialing := make(chan struct{}, 16)
	url := base + "/json/42"
	request := func(client *http.Client) error {
		res, err := client.Get(url)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		if res.StatusCode != 200 || string(data) != `{"id":"42"}` {
			return fmt.Errorf("invalid result %d %q", res.StatusCode, data)
		}
		return nil
	}
	var ready, done sync.WaitGroup
	ready.Add(clients)
	start := make(chan struct{})
	var until time.Time
	wire := pipeline || os.Getenv("OMNIFLUX_WIRE") == "1"
	traced := name != "Plain" && name != "Gin" && name != "HttpRouter" && name != "Chi" && !strings.HasPrefix(name, "Gin-P")
	closeClients := make([]func(), clients)
	times := make([][]time.Duration, clients)
	failures := make([]int, clients)
	for i := range clients {
		done.Go(func() {
			dialing <- struct{}{}
			var call func() error
			var err error
			if wire {
				call, closeClients[i], err = wireProbe(base, traced, depth)
			} else {
				transport := &http.Transport{MaxConnsPerHost: 1}
				client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
				closeClients[i] = transport.CloseIdleConnections
				call = func() error { return request(client) }
			}
			if err == nil {
				err = call()
			}
			<-dialing
			if err != nil {
				t.Errorf("%s warmup failed: %v", name, err)
				ready.Done()
				return
			}
			ready.Done()
			<-start
			var samples []time.Duration
			var failed int
			for now := time.Now(); now.Before(until); now = time.Now() {
				if err := call(); err == nil {
					samples = append(samples, time.Since(now))
				} else {
					failed++
					if wire {
						t.Errorf("%s: %v", name, err)
						break
					}
				}
			}
			times[i], failures[i] = samples, failed
		})
	}
	ready.Wait()
	began := time.Now()
	until = began.Add(2 * time.Second)
	close(start)
	done.Wait()
	elapsed := time.Since(began)
	for _, closeClient := range closeClients {
		if closeClient != nil {
			closeClient()
		}
	}
	var samples []time.Duration
	failed := 0
	for i, batch := range times {
		samples = append(samples, batch...)
		failed += failures[i]
	}
	if len(samples) == 0 {
		t.Fatal("no successful responses")
	}
	slices.Sort(samples)
	ms := func(p int) float64 { return float64(samples[(p*len(samples)-1)/100]) / float64(time.Millisecond) }
	qps := float64(len(samples)*depth) / elapsed.Seconds()
	if pipeline {
		fmt.Printf("%d,%d,%d,%s,%d,%d,%.0f,%.3f,%.3f\n", round, clients, depth, name, len(samples)*depth, failed, qps, ms(50), ms(99))
	} else {
		fmt.Printf("%d,%d,%s,%d,%d,%.0f,%.3f,%.3f\n", round, clients, name, len(samples)+failed, failed, qps, ms(50), ms(99))
	}
	if failed != 0 {
		t.Errorf("%s: %d failed responses", name, failed)
	}
}

// TestConnectBurst records first-request outcomes on fresh sockets. A
// rejected connection is a measurement, not a successful HTTP request.
func TestConnectBurst(t *testing.T) {
	if os.Getenv("OMNIFLUX_LOAD") != "1" {
		t.Skip("set OMNIFLUX_LOAD=1 for connection bursts")
	}
	fmt.Println("round,clients,framework,success,refused,timeout,other")
	for round := 1; round <= 3; round++ {
		for _, n := range []int{384, 768} {
			pair := routers()
			if round%2 == 0 {
				slices.Reverse(pair)
			}
			for _, app := range pair {
				burst(t, round, n, app.name, app.h)
			}
		}
	}
}

func burst(t *testing.T, round, n int, name string, h http.Handler) {
	server := serveLoopback(t, h)
	defer server.Close()
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	var ready, done sync.WaitGroup
	ready.Add(n)
	start := make(chan struct{})
	outcomes := make([]error, n)
	for i := range n {
		done.Go(func() {
			ready.Done()
			<-start
			res, err := client.Get(server.URL + "/json/42")
			if err != nil {
				outcomes[i] = err
				return
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil {
				outcomes[i] = err
				return
			}
			if res.StatusCode != 200 || string(data) != `{"id":"42"}` {
				t.Errorf("invalid response %d %q", res.StatusCode, data)
				outcomes[i] = errors.New("invalid response")
			}
		})
	}
	ready.Wait()
	close(start)
	done.Wait()
	var success, refused, timeout, other int
	for _, err := range outcomes {
		switch {
		case err == nil:
			success++
		case errors.Is(err, syscall.ECONNREFUSED):
			refused++
		case os.IsTimeout(err):
			timeout++
		default:
			if other == 0 {
				t.Logf("example connection error: %v", err)
			}
			other++
		}
	}
	fmt.Printf("%d,%d,%s,%d,%d,%d,%d\n", round, n, name, success, refused, timeout, other)
}
