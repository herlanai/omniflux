package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"testing"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/mcpflux"
)

func TestRun(t *testing.T) {
	s := mcpflux.New("test", "1.0.0")
	type input struct {
		Name string `json:"name"`
	}
	greet := flux.Define("greet", "Greet", func(_ context.Context, in input) (input, error) { return in, nil })
	mcpflux.Publish(s, greet)
	app := flux.Compile(mcpflux.Streamable("/mcp", s, mcpflux.Options{}))
	ts := httptest.NewServer(app)
	defer ts.Close()
	var out bytes.Buffer
	if err := run(ts.URL+"/mcp", "Ada", &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{\"name\":\"Ada\"}\n" {
		t.Fatal(out.String())
	}
}
