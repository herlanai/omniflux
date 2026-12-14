package fastflux_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fastflux"
	"golang.org/x/net/websocket"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func runServer(t *testing.T, s *fastflux.Server, ln net.Listener, h http.Handler) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln, h) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("shutdown hung")
		}
	})
	return "http://" + ln.Addr().String()
}

func startMode(t *testing.T, mode fastflux.Mode, h http.Handler) string {
	s := fastflux.NewServer("")
	s.Mode = mode
	return runServer(t, s, listen(t), h)
}

func TestMixedKeepAlive(t *testing.T) {
	events := make(chan flux.Access, 4)
	layer := flux.Observe(func(_ context.Context, a flux.Access) { events <- a })
	app := flux.Compile(
		flux.GET("/x/{id}", func(c flux.Context) flux.Reply {
			return flux.Text(200, c.Request.RemoteAddr+" "+c.Path("id")+" "+c.Pattern())
		}),
		flux.HTTP("GET /x/static", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, r.RemoteAddr)
		})),
		flux.HTTP("POST /echo/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, r.PathValue("id")+":")
			io.Copy(w, r.Body)
		})).Through(layer, flux.Capacity(1), flux.MaxBody(4)),
		flux.Files("/files", fstest.MapFS{"one.txt": {Data: []byte("one")}}),
	).WithFallback(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, r.URL.Path, 418)
	}))
	base := startMode(t, fastflux.FastHTTP, app)
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{MaxConnsPerHost: 1}}
	defer client.CloseIdleConnections()
	call := func(method, path, body string, status int) string {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set(flux.TraceHeader, "test")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || res.Header.Get(flux.TraceHeader) != "test" {
			t.Fatalf("%s %d %s %q %v", path, res.StatusCode, res.Header, b, err)
		}
		return string(b)
	}
	addr := call("GET", "/x/static", "", 200)
	if got := call("GET", "/x/a%20b", "", 200); got != addr+" a b GET /x/{id}" {
		t.Fatal(got)
	}
	if got := call("POST", "/echo/a%20b", "abc", 200); got != "a b:abc" {
		t.Fatal(got)
	}
	call("POST", "/echo/1", "12345", 413)
	for _, code := range []int{200, 413} {
		select {
		case a := <-events:
			if a.Route != "POST /echo/{id}" || a.Status != code || a.TraceID != "test" {
				t.Fatal(a)
			}
		default:
			t.Fatal("missing access event")
		}
	}
	if got := call("GET", "/files/one.txt", "", 200); got != "one" {
		t.Fatal(got)
	}
	if got := call("GET", "/x//missing", "", 418); got != "/x//missing\n" {
		t.Fatal(got)
	}
	call("POST", "/x/id", "", 405)
	if got := call("GET", "/x/end", "", 200); got != addr+" end GET /x/{id}" {
		t.Fatal(got)
	}
}

func TestFlushAndTrailers(t *testing.T) {
	for _, mode := range []fastflux.Mode{fastflux.Auto, fastflux.FastHTTP} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			release := make(chan struct{})
			app := flux.Compile(flux.HTTP("GET /stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Trailer", "X-End")
				io.WriteString(w, "data: first\n\n")
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
					return
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				case <-time.After(4 * time.Second):
					return
				}
				io.WriteString(w, "data: last\n\n")
				w.Header().Set("X-End", "done")
			})))
			base := startMode(t, mode, app)
			client := &http.Client{Timeout: 3 * time.Second}
			res, err := client.Get(base + "/stream")
			if err != nil {
				close(release)
				t.Fatal(err)
			}
			defer res.Body.Close()
			r := bufio.NewReader(res.Body)
			first, err := r.ReadString('\n')
			close(release)
			if first != "data: first\n" || err != nil {
				t.Fatal(first, err)
			}
			rest, err := io.ReadAll(r)
			if string(rest) != "\ndata: last\n\n" || err != nil || res.Trailer.Get("X-End") != "done" {
				t.Fatalf("last=%q trailers=%v err=%v", rest, res.Trailer, err)
			}
		})
	}
}

func TestWebSocket(t *testing.T) {
	app := flux.Compile(flux.HTTP("GET /ws", websocket.Handler(func(c *websocket.Conn) {
		var msg string
		if err := websocket.Message.Receive(c, &msg); err == nil {
			_ = websocket.Message.Send(c, "echo:"+msg)
		}
	})))
	base := startMode(t, fastflux.FastHTTP, app)
	cfg, err := websocket.NewConfig("ws"+strings.TrimPrefix(base, "http")+"/ws", base)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c, err := cfg.DialContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if err := websocket.Message.Send(c, "hello"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := websocket.Message.Receive(c, &got); err != nil || got != "echo:hello" {
		t.Fatal(got, err)
	}
}

func TestLargeDownload(t *testing.T) {
	release := make(chan struct{})
	chunk := strings.Repeat("x", 64<<10)
	app := flux.Compile(flux.HTTP("GET /download", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, chunk)
		select {
		case <-release:
			io.WriteString(w, "end")
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
		}
	})))
	base := startMode(t, fastflux.FastHTTP, app)
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(base + "/download")
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	defer res.Body.Close()
	first := make([]byte, 1024)
	_, err = io.ReadFull(res.Body, first)
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(res.Body)
	if err != nil || string(first)+string(rest) != chunk+"end" {
		t.Fatal(len(rest), err)
	}
}

func TestRequestTrailer(t *testing.T) {
	app := flux.Compile(flux.HTTP("POST /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, r.Trailer.Get("X-Sum"))
	})))
	base := startMode(t, fastflux.FastHTTP, app)
	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequest("POST", base+"/", strings.NewReader("data"))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = -1
	req.Trailer = http.Header{"X-Sum": {"ok"}}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || string(b) != "ok" {
		t.Fatalf("%s %q %v", res.Status, b, err)
	}
}

func TestAdaptedPanic(t *testing.T) {
	base := startMode(t, fastflux.FastHTTP, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("private") }))
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(base)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 500 || res.Header.Get(flux.TraceHeader) == "" || strings.Contains(string(b), "private") {
		t.Fatal(res.Status, res.Header, string(b), err)
	}
}
