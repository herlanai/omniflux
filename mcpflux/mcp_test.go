package mcpflux_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/mcpflux"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type args struct {
	Name string `json:"name"`
}
type result struct {
	Replica string `json:"replica"`
	Name    string `json:"name"`
}

func app(replica string, stateful, jsonResponse bool) http.Handler {
	s := mcpflux.New("test", "1.0.0")
	echo := flux.Define("echo", "Echo a name", func(ctx context.Context, a args) (result, error) {
		c := flux.FromContext(ctx)
		if c.Operation() != "echo" {
			return result{}, errors.New("missing operation name")
		}
		switch c.Transport() {
		case flux.Web:
			if c.Pattern() != "POST /api/echo" {
				return result{}, errors.New("missing HTTP pattern")
			}
		case flux.MCP:
			if c.RequestID() != "agent-request" || c.Request != nil {
				return result{}, errors.New("missing MCP metadata")
			}
		default:
			return result{}, errors.New("unexpected transport")
		}
		switch a.Name {
		case "fail":
			return result{}, errors.New("private")
		case "panic":
			panic("private")
		}
		return result{replica, a.Name}, nil
	}).Check(func(_ context.Context, a args) error {
		if a.Name == "" {
			return flux.InvalidInput("empty name")
		}
		return nil
	})
	webOnly := flux.Define("web_only", "Only reachable over HTTP", func(_ context.Context, a args) (args, error) { return a, nil })
	mcpflux.Publish(s, echo)
	stream := mcpflux.Streamable("/mcp", s, mcpflux.Options{
		Stateful:       stateful,
		JSONResponse:   jsonResponse,
		AllowedOrigins: []string{"https://trusted.example"},
		MaxBodyBytes:   4096,
	})
	return flux.Recover(flux.Compile(
		flux.Scope("/api", flux.AcceptJSON("/echo", echo), flux.AcceptJSON("/only", webOnly)).Through(flux.MaxBody(128)),
		stream,
	))
}

func TestHTTPBinding(t *testing.T) {
	h := app("one", false, false)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/only", strings.NewReader(`{"name":"A"}`)))
	if w.Code != 200 || w.Body.String() != `{"name":"A"}` {
		t.Fatal(w)
	}
	for input, status := range map[string]int{
		`{"name":"ok"}`: 200, `{"name":""}`: 400, `{"name":"fail"}`: 500,
		`{"name":"panic"}`: 500, `null`: 400, `{"name":"ok","unknown":true}`: 400,
		`{"name":"` + strings.Repeat("x", 128) + `"}`: 413,
	} {
		r := httptest.NewRequest("POST", "/api/echo", strings.NewReader(input))
		r.ContentLength = -1
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String(), "private") {
			t.Errorf("%s: %d %s", input, w.Code, w.Body.String())
		}
		if status == 200 && w.Body.String() != `{"replica":"one","name":"ok"}` {
			t.Fatal(w.Body.String())
		}
	}
}

func TestOrigin(t *testing.T) {
	h := app("one", false, false)
	for _, method := range []string{"POST", "GET", "DELETE"} {
		for _, origins := range [][]string{{"null"}, {"https://trusted.example.evil"}, {"https://trusted.example", "https://other.example"}, {""}, {"https://trusted.example"}} {
			r := httptest.NewRequest(method, "/mcp", nil)
			r.Header["Origin"] = origins
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if (w.Code == 403) != (len(origins) != 1 || origins[0] != "https://trusted.example") {
				t.Errorf("%s %q: %d", method, origins, w.Code)
			}
		}
	}
}

func TestAgent(t *testing.T) {
	for _, mode := range []string{"stateless", "stateful", "stateless-json", "stateful-json"} {
		t.Run(mode, func(t *testing.T) {
			stateful := strings.HasPrefix(mode, "stateful")
			jsonResponse := strings.HasSuffix(mode, "-json")
			first, second := app("one", stateful, jsonResponse), app("two", stateful, jsonResponse)
			var moved atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("X-Request-ID", "agent-request")
				if moved.Load() {
					second.ServeHTTP(w, r)
				} else {
					first.ServeHTTP(w, r)
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			client := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1.0.0"}, nil)
			session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			list, err := session.ListTools(ctx, nil)
			if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != "echo" || list.Tools[0].InputSchema == nil {
				t.Fatalf("tools: %v %v", list, err)
			}
			moved.Store(!stateful)
			call := func(name string) (*mcp.CallToolResult, error) {
				return session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: args{name}})
			}
			for _, bad := range []string{"", "fail", "panic"} {
				res, err := call(bad)
				data, _ := json.Marshal(res)
				unexpectedSuccess := err == nil && (res == nil || !res.IsError)
				leaked := strings.Contains(string(data), "private") || (err != nil && strings.Contains(err.Error(), "private"))
				if unexpectedSuccess || leaked {
					t.Fatalf("unhandled error: %s %v", data, err)
				}
			}
			res, err := call("Ada")
			if err != nil || res.IsError {
				t.Fatalf("call: %v %v", res, err)
			}
			var got result
			data, _ := json.Marshal(res.StructuredContent)
			want := "one"
			if !stateful {
				want = "two"
			}
			if json.Unmarshal(data, &got) != nil || got != (result{want, "Ada"}) {
				t.Fatalf("unexpected output %s", data)
			}
			var fallback result
			if len(res.Content) != 1 || json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &fallback) != nil || fallback != got {
				t.Fatalf("missing JSON text fallback %v", res.Content)
			}
		})
	}
}

func TestTracePerMCPRequest(t *testing.T) {
	s := mcpflux.New("trace", "1")
	op := flux.DefineContext("trace", "Return the trace ID", func(c flux.Context, _ args) (args, error) {
		return args{Name: c.TraceID()}, nil
	})
	mcpflux.Publish(s, op)
	h := flux.Compile(mcpflux.Streamable("/mcp", s, mcpflux.Options{Stateful: true}))
	var requested atomic.Value
	requested.Store("initialize")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(flux.TraceHeader, requested.Load().(string))
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	seen := map[string]bool{"initialize": true}
	for _, id := range []string{"one", "two", "", ""} {
		requested.Store(id)
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "trace", Arguments: args{"test"}})
		if err != nil || res.IsError {
			t.Fatal(res, err)
		}
		data, _ := json.Marshal(res.StructuredContent)
		var got args
		if json.Unmarshal(data, &got) != nil || got.Name == "" || seen[got.Name] || id != "" && got.Name != id {
			t.Fatalf("trace %q: %s", id, data)
		}
		seen[got.Name] = true
	}
}

func TestPublishWith(t *testing.T) {
	// A standalone SDK server does not install mcpflux.New's middleware.
	s := mcp.NewServer(&mcp.Implementation{Name: "tools", Version: "1"}, nil)
	var summaries atomic.Int32
	op := flux.DefineContext("lookup", "Find a record", func(c flux.Context, a args) (result, error) {
		if c.Transport() != flux.MCP || c.TraceID() == "" || c.Operation() != "lookup" {
			return result{}, errors.New("missing metadata")
		}
		if a.Name == "fail" {
			return result{"private", "private"}, errors.New("private")
		}
		return result{"one", a.Name}, nil
	})
	open := false
	hints := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &open}
	mcpflux.PublishWith(s, op, mcpflux.ToolOptions[result]{
		Title: "Find a record", Annotations: hints,
		Text: func(out result) string {
			summaries.Add(1)
			if out.Name == "fallback" {
				return ""
			}
			return "Found " + out.Name
		},
	})
	open = true
	hints.ReadOnlyHint = false
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	agent := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
	session, err := agent.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 1 {
		t.Fatal(list, err)
	}
	tool := list.Tools[0]
	a := tool.Annotations
	if tool.Title != "Find a record" || tool.InputSchema == nil || tool.OutputSchema == nil || a == nil || !a.ReadOnlyHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Fatalf("discovery %+v hints %+v", tool, a)
	}
	call := func(name string) *mcp.CallToolResult {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "lookup", Arguments: args{name}})
		if err != nil || len(res.Content) != 1 {
			t.Fatal(res, err)
		}
		return res
	}
	res := call("Ada")
	if res.IsError || res.Content[0].(*mcp.TextContent).Text != "Found Ada" {
		t.Fatal(res)
	}
	obj, ok := res.StructuredContent.(map[string]any)
	if !ok || obj["replica"] != "one" || obj["name"] != "Ada" {
		t.Fatal(obj)
	}
	res = call("fallback")
	var got result
	if json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &got) != nil || got != (result{"one", "fallback"}) {
		t.Fatal(res)
	}
	res = call("fail")
	data, _ := json.Marshal(res)
	if !res.IsError || strings.Contains(string(data), "private") || summaries.Load() != 2 {
		t.Fatal(string(data))
	}
}

func TestStreamableResponseType(t *testing.T) {
	for single, want := range map[bool]string{false: "text/event-stream", true: "application/json"} {
		s := mcpflux.New("response", "1")
		h := flux.Compile(mcpflux.Streamable("/mcp", s, mcpflux.Options{JSONResponse: single}))
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), want) {
			t.Fatalf("JSONResponse=%v got %d %v %s", single, w.Code, w.Header(), w.Body)
		}
	}
}
