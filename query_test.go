package omniflux_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	flux "github.com/herlanai/omniflux"
)

func checkQuery(t *testing.T, raw, key string) {
	t.Helper()
	u := &url.URL{RawQuery: raw}
	c := flux.Context{Request: &http.Request{URL: u}}
	if got, want := c.Query(key), u.Query().Get(key); got != want {
		t.Fatalf("Query(%q) with %q = %q, want %q", key, raw, got, want)
	}
}

func FuzzQuery(f *testing.F) {
	for _, tc := range [][2]string{
		{"", ""}, {"&&=ok&=second", ""}, {"name&name=x", "name"},
		{"name=&name=x", "name"}, {"a=1&name2=x&name=last", "name"},
		{"a=b=c&b=1+2%2B3", "b"}, {"a=1&%6Eame=first&name=next", "name"},
		{"first+name=Ada&first name=other", "first name"},
		{"q=a;b&q=%zz&q=valid%3Bvalue", "q"}, {"bad=%&%zz=1&q=ok", "q"},
		{"k=%3D&abc=123", "abc"}, {"%2B=plus&+=space", "+"},
		{"%26a%3Db=hi", "&a=b"}, {"k=&名字=中文", "名字"},
		{"name=x&x=abc&name=again", "missing"},
	} {
		f.Add(tc[0], tc[1])
	}
	f.Fuzz(checkQuery)
}

func TestQueryLimits(t *testing.T) {
	checkQuery(t, "x="+strings.Repeat("z", 65536)+"&q=long", "q")
	for _, suffix := range []string{strings.Repeat("&", 9999), strings.Repeat("&", 10000)} {
		checkQuery(t, "q=ok"+suffix, "q")
		checkQuery(t, suffix+"q=ok", "q")
	}
	for _, limit := range []string{"2", "3", "0"} {
		t.Setenv("GODEBUG", "urlmaxqueryparams="+limit)
		checkQuery(t, "q=one&x=two", "q")
		checkQuery(t, "x=two&q=one&&", "q")
		checkQuery(t, "q=one"+strings.Repeat("&", 10000), "q")
	}
}

func TestQueryScanBoundaries(t *testing.T) {
	// Move the delimiter and the end of the key across every byte of a
	// vector, including matches spanning two vectors and the final tail.
	for size := 1; size <= 33; size++ {
		key := strings.Repeat("k", size)
		for offset := range 64 {
			prefix := "skip=" + strings.Repeat("x", offset)
			suffix := "&" + key + "=later&padding=" + strings.Repeat("z", 64)
			checkQuery(t, prefix+"&"+key+"=first"+suffix, key)
			checkQuery(t, prefix+"&"+key+"=tail", key)
			checkQuery(t, prefix+"&%6b"+key[1:]+"=encoded"+suffix, key)
			checkQuery(t, prefix+"&"+key+"+name=space&"+key+" name=later"+suffix, key+" name")
			checkQuery(t, prefix+"&"+key+"=invalid%"+suffix, key)
			if size > 2 {
				// Same suffix and length, different full key.
				checkQuery(t, prefix+"&x"+key[1:]+"=wrong"+suffix, key)
			}
		}
	}
}
