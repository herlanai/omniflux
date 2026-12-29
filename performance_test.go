package omniflux_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	flux "github.com/herlanai/omniflux"
)

func TestIndexedRoutes(t *testing.T) {
	endpoint := func(c flux.Context) flux.Reply { return flux.Text(200, c.Pattern()) }
	long := strings.Repeat("a", 65)
	app := flux.Compile(
		flux.Route("GET /a", endpoint),
		flux.Route("GET /"+long, endpoint),
		flux.Route("GET /a/{id}", endpoint),
		flux.Route("GET /"+long+"/{id}", endpoint),
		flux.Route("GET /org/{id}/item/{key}", endpoint),
		flux.Route("GET /org/{id}/{rest...}", endpoint),
		flux.Route("GET /org/{rest...}", endpoint),
		flux.Route("POST /org/{id}/item/{key}", endpoint),
		flux.Route("PATCH /org/{id}/item/{key}", endpoint),
	)
	for path, want := range map[string]string{
		"/a": "/a", "/" + long: "/" + long, "/a/x": "/a/{id}", "/" + long + "/x": "/" + long + "/{id}",
		"/org/red/item/2":    "/org/{id}/item/{key}",
		"/org/red/itemize/2": "/org/{id}/{rest...}",
		"/org/red/item/":     "/org/{id}/{rest...}",
		"/org/red":           "/org/{rest...}",
	} {
		if w := request(app, "GET", path); w.Code != 200 || w.Body.String() != "GET "+want {
			t.Errorf("%q: %d %q", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/b", "/b/1", "/orgx/red/item/2"} {
		if w := request(app, "GET", path); w.Code != 404 {
			t.Errorf("%q: %v", path, w)
		}
	}
	for _, method := range []string{"PATCH", "POST"} {
		if w := request(app, method, "/org/red/item/2"); w.Body.String() != method+" /org/{id}/item/{key}" {
			t.Error(w)
		}
	}
}

func TestManyAllowedMethods(t *testing.T) {
	var bindings []flux.Binding
	for _, method := range []string{"PUT", "HEAD", "POST", "PATCH", "OPTIONS", "GET", "REPORT", "COPY", "DELETE", "MOVE"} {
		bindings = append(bindings, flux.Route(method+" /items/{id}", func(flux.Context) flux.Reply {
			return flux.Empty(http.StatusOK)
		}))
	}
	app := flux.Compile(bindings...)
	w := request(app, "SEARCH", "/items/42")
	const allow = "COPY, DELETE, GET, HEAD, MOVE, OPTIONS, PATCH, POST, PUT, REPORT"
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != allow || w.Header().Get(flux.TraceHeader) == "" {
		t.Fatal(w.Code, w.Header())
	}
}

func TestRoutingErrorResponse(t *testing.T) {
	app := flux.Compile(flux.GET("/items/{id}", func(flux.Context) flux.Reply { return flux.Empty(204) }))
	for _, method := range []string{"GET", "POST"} {
		got, want := httptest.NewRecorder(), httptest.NewRecorder()
		for _, w := range []*httptest.ResponseRecorder{got, want} {
			w.Header().Set("Content-Length", "17")
			w.Header().Set("Content-Type", "application/custom")
			w.Header().Set("Content-Encoding", "gzip")
		}
		path := "/missing"
		want.Header().Set(flux.TraceHeader, "edge")
		if method == "POST" {
			path = "/items/42"
			want.Header().Set("Allow", "GET")
			http.Error(want, "Method Not Allowed", 405)
		} else {
			http.NotFound(want, nil)
		}
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set(flux.TraceHeader, "edge")
		app.ServeHTTP(got, req)
		if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Result().Header, want.Result().Header) {
			t.Fatalf("unexpected %s error response %d %q %v", method, got.Code, got.Body.String(), got.Header())
		}
		got.Header().Add("Content-Type", "second")
		if got.Header().Get("X-Content-Type-Options") != "nosniff" || got.Header().Get(flux.TraceHeader) != "edge" {
			t.Fatal("appending to one header changed another")
		}
	}
}

func TestJSONBufferIsolation(t *testing.T) {
	type message struct {
		Text string `json:"text"`
	}
	var mu sync.Mutex
	retained := map[string]string{}
	echo := flux.Define("echo", "Echo", func(ctx context.Context, v message) (message, error) {
		id := flux.FromContext(ctx).Path("id")
		mu.Lock()
		retained[id] = v.Text
		mu.Unlock()
		return v, nil
	})
	app := flux.Compile(flux.AcceptJSON("/echo/{id}", echo).Through(flux.MaxBody(256 << 10)))
	var wg sync.WaitGroup
	expected := map[string]string{}
	for i := range 96 {
		id := fmt.Sprint(i)
		size := []int{16, 128, 4096, 16385, 70000, 132000}[i%6]
		content := id + strings.Repeat("x", size)
		if i%2 == 0 {
			content += "<>&\u2028\u2029云"
		}
		expected[id] = content
		wg.Go(func() {
			raw, _ := json.Marshal(message{content})
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/echo/"+id, strings.NewReader(string(raw)))
			if size == 128 {
				r.ContentLength = -1
			}
			app.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Body.String() != string(raw) {
				t.Errorf("response %s: status=%d bytes=%d", id, w.Code, w.Body.Len())
			}
		})
	}
	wg.Wait()
	for id, want := range expected {
		if retained[id] != want {
			t.Errorf("input %s changed after return", id)
		}
	}
}

func TestLargeJSONBoundaries(t *testing.T) {
	const limit = 300 << 10
	echo := flux.DefineContext("echo", "Echo a string", func(_ flux.Context, s string) (string, error) {
		return s, nil
	})
	app := flux.Compile(flux.AcceptJSON("/", echo).Through(flux.MaxBody(limit)))
	for _, n := range []int{64 << 10, 65537, 128 << 10, 256 << 10, 262145, limit, limit + 1} {
		input := `"` + strings.Repeat("a", n-2) + `"`
		for _, length := range []int64{int64(n), -1} {
			r := httptest.NewRequest("POST", "/", strings.NewReader(input))
			r.ContentLength = length
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if n > limit {
				if w.Code != http.StatusRequestEntityTooLarge {
					t.Errorf("size %d, content length %d: status %d", n, length, w.Code)
				}
			} else if w.Code != http.StatusOK || w.Body.String() != input {
				t.Errorf("size %d, content length %d: status %d, received %d bytes", n, length, w.Code, w.Body.Len())
			}
		}
	}
}

func TestResultEncodingFailure(t *testing.T) {
	type input struct {
		Fail bool `json:"fail"`
	}
	op := flux.Define("test", "Test", func(_ context.Context, v input) (map[string]any, error) {
		if v.Fail {
			return map[string]any{"a": "private", "z": make(chan int)}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	app := flux.Compile(flux.AcceptJSON("/", op))
	for i := range 6 {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(fmt.Sprintf(`{"fail":%t}`, i%2 == 0))))
		if i%2 == 0 && (w.Code != 500 || w.Body.Len() != 0) || i%2 != 0 && (w.Code != 200 || w.Body.String() != `{"ok":true}`) {
			t.Fatal(w)
		}
	}
}

func TestRejectedInputOwnership(t *testing.T) {
	const message = "missing \"name\" <&>\n"
	op := flux.DefineContext("validate", "Validate name", func(_ flux.Context, name string) (string, error) {
		return "", flux.InvalidInput(message)
	})
	var saved []byte
	app := flux.Compile(flux.AcceptJSON("/", op).Through(func(c flux.Context, next flux.Next) flux.Reply {
		reply := next(c)
		// An earlier response must never alias this one.
		clear(saved)
		saved = reply.Body
		return reply
	}))
	validated, _ := json.Marshal(map[string]string{"error": message})
	for _, body := range []string{"null", "null", `""`, `""`, "{", "{"} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		want := `{"error":"invalid JSON input"}`
		if body == `""` {
			want = string(validated)
		}
		if w.Code != 400 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" || w.Body.String() != want {
			t.Fatalf("input %q returned %d %q", body, w.Code, w.Body.String())
		}
	}
}

func TestJSONContracts(t *testing.T) {
	type entry struct {
		Name     string          `json:"name"`
		ID       json.Number     `json:"id"`
		Data     json.RawMessage `json:"data"`
		Optional string          `json:"optional,omitempty"`
	}
	var retained entry
	op := flux.Define("entry", "Return the record", func(_ context.Context, v entry) (entry, error) {
		retained = v
		return v, nil
	})
	app := flux.Compile(flux.AcceptJSON("/entry", op))
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("POST", "/entry", strings.NewReader(body)))
		return w
	}
	raw := `{"name":"云","id":9007199254740993,"data":{"x":3}}`
	w := post(raw + "\r\n")
	if w.Code != 200 || w.Body.String() != raw {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	old := retained
	for _, bad := range []string{"{\"name\":\"\xff\"}", raw + "true", raw + "\x00", `{"data":{]}`, `{"unknown":42}`} {
		if got := post(bad); got.Code != 400 {
			t.Errorf("status %d for %q", got.Code, bad)
		}
	}
	if string(old.Data) != `{"x":3}` || old.ID.String() != "9007199254740993" || old.Name != "云" {
		t.Fatal(old)
	}
	m := map[string]string{"z": "\u2028\u2029", "a": "<>&"}
	expect, _ := json.Marshal(m)
	if got := flux.JSON(200, m); string(got.Body) != string(expect) {
		t.Fatal(string(got.Body))
	}
}

func TestOmitZero(t *testing.T) {
	type node struct {
		Next *node `json:"next,omitempty"`
		ID   int   `json:"id,omitzero"`
	}
	type tree struct {
		Nodes []*node `json:"nodes"`
	}
	v := tree{Nodes: []*node{{}, {ID: 1}}}
	want, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if got := flux.JSON(200, v); string(got.Body) != string(want) {
		t.Fatal(string(got.Body))
	}
	op := flux.Define("tree", "Tree", func(context.Context, struct{}) (tree, error) { return v, nil })
	w := httptest.NewRecorder()
	flux.Compile(flux.AcceptJSON("/", op)).ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader("{}")))
	if w.Body.String() != string(want) {
		t.Fatal(w.Body.String())
	}
}

// TestChatJSON exercises the slice-of-struct codec, including strings that
// must remain usable after the request scratch buffer is returned.
func TestChatJSON(t *testing.T) {
	type message struct {
		Content string `json:"content"`
		Index   int    `json:"index,omitzero"`
	}
	type chat struct {
		Messages []message `json:"messages"`
	}
	var first chat
	calls := 0
	echo := flux.Define("echo", "Echo", func(_ context.Context, v chat) (chat, error) {
		if calls == 0 {
			first = v
		}
		calls++
		return v, nil
	})
	app := flux.Compile(flux.AcceptJSON("/chat", echo).Through(flux.MaxBody(1 << 20)))
	send := func(body string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("POST", "/chat", strings.NewReader(body)))
		if w.Code != status {
			t.Fatalf("input %q returned %d, want %d", body, w.Code, status)
		}
		return w.Body.String()
	}
	raw := `{"messages":[{"\u0063ontent":"你好🌍","index":0},{"content":"<tool>\n\u2028","index":1}]}`
	expected := chat{Messages: []message{{"你好🌍", 0}, {"<tool>\n\u2028", 1}}}
	want, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	if got := send(raw, 200); got != string(want) {
		t.Fatalf("got %s, want %s", got, want)
	}
	for _, bad := range []string{
		`{"messages":[{"unexpected":1}]}`, `{"messages":[{"index":1.1}]}`,
		`{"messages":[{"content":"` + "\xff" + `"}]}`, raw + "[]",
	} {
		send(bad, 400)
	}
	send(`{"messages":[{"content":"replacement"}]}`, 200)
	if got, err := json.Marshal(first); err != nil || string(got) != string(want) || calls != 2 {
		t.Fatalf("retained %s, calls %d, err %v", got, calls, err)
	}
}

func TestServeJSON(t *testing.T) {
	type item struct {
		ID   string `json:"id"`
		Note string `json:"note"`
	}
	app := flux.Compile(flux.Scope("/v1",
		flux.ServeJSON("GET /items/{id}", func(c flux.Context) item {
			if c.Pattern() != "GET /v1/items/{id}" || c.Transport() != flux.Web {
				t.Errorf("wrong context: %s", c.Pattern())
			}
			return item{c.Path("id"), c.Query("note")}
		}),
		flux.ServeJSON("GET /invalid", func(flux.Context) any {
			return map[string]any{"prefix": "private", "value": make(chan int)}
		}),
	))
	var wg sync.WaitGroup
	for i := range 96 {
		wg.Go(func() {
			id := fmt.Sprint(i)
			note := strings.Repeat("x", []int{1, 250, 8192, 65537}[i%4])
			w := request(app, "GET", "/v1/items/"+id+"?note="+note)
			want, _ := json.Marshal(item{id, note})
			if w.Code != 200 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" || w.Body.String() != string(want) {
				t.Errorf("request %s: status=%d bytes=%d", id, w.Code, w.Body.Len())
			}
		})
	}
	wg.Wait()
	if w := request(app, "GET", "/v1/invalid"); w.Code != 500 || w.Body.Len() != 0 {
		t.Fatalf("encoding error: %v", w)
	}
}

func TestTypedNullAndContext(t *testing.T) {
	type item struct {
		ID string `json:"id"`
	}
	op := flux.Define("lookup", "Lookup", func(ctx context.Context, in *item) (*item, error) {
		c := flux.FromContext(ctx)
		if c.Operation() != "lookup" || c.Path("key") != "abc" || in == nil || in.ID != "null" {
			t.Fatalf("bad operation input: %+v", in)
		}
		return in, nil
	})
	app := flux.Compile(flux.AcceptJSON("/items/{key}", op), flux.Route("POST /decode", func(c flux.Context) flux.Reply {
		var v *item
		if err := c.Decode(&v); err != nil || v != nil {
			t.Fatalf("Decode(null) returned %v, %v", v, err)
		}
		return flux.Empty(204)
	}))
	for _, tc := range []struct {
		path, body string
		code       int
	}{
		{"/items/abc", " \t\rnull\n", 400},
		{"/items/abc", `{"id":"null"}`, 200},
		{"/decode", "null", 204},
	} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body)))
		if w.Code != tc.code {
			t.Fatalf("input %q returned %d", tc.body, w.Code)
		}
	}
}

// BenchmarkCompile measures startup separately from request dispatch.
func BenchmarkCompile(b *testing.B) {
	handler := func(flux.Context) flux.Reply { return flux.Empty(http.StatusNoContent) }
	var routes []flux.Binding
	for i := range 100 {
		path := fmt.Sprintf("/v1/services/%d", i)
		routes = append(routes, flux.GET(path, handler), flux.GET(path+"/users/{id}", handler))
	}
	b.ReportAllocs()
	for b.Loop() {
		flux.Compile(routes...)
	}
}
