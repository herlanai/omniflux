package omniflux

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestSingleQueryAllocationBound(t *testing.T) {
	if customQueryLimit() || strings.Contains(os.Getenv("GODEBUG"), "urlmaxqueryparams=") {
		t.Skip("custom parameter limits use net/url")
	}
	u := &url.URL{RawQuery: strings.Repeat("tag=value&", 512) + "page=last"}
	c := Context{Request: &http.Request{URL: u}}
	var got string
	allocs := testing.AllocsPerRun(100, func() { got = c.Query("page") })
	if got != "last" {
		t.Fatal(got)
	}
	// Allow a small constant overhead across toolchains. Materializing
	// all values for the repeated field would exceed this bound.
	if allocs > 2 {
		t.Fatalf("single lookup took %.0f allocations", allocs)
	}
}
