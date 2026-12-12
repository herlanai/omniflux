package omniflux_test

import (
	"html/template"
	"net/http"
	"testing"
	"testing/fstest"

	flux "github.com/herlanai/omniflux"
)

func TestRender(t *testing.T) {
	tmpl := template.Must(template.New("page").Parse("<h1>{{.}}</h1>"))
	app := flux.Compile(
		flux.Route("GET /html", func(flux.Context) flux.Reply { return flux.HTML(200, tmpl, "page", "<hello>") }),
		flux.Route("GET /xml", func(flux.Context) flux.Reply { return flux.XML(200, "hi") }),
		flux.Route("GET /redirect", func(flux.Context) flux.Reply { return flux.Redirect(http.StatusFound, "/html") }),
		flux.Scope("/web", flux.Files("/public", fstest.MapFS{"a.txt": {Data: []byte("hello")}})),
	)
	for path, want := range map[string]string{"/html": "<h1>&lt;hello&gt;</h1>", "/xml": "<string>hi</string>", "/web/public/a.txt": "hello"} {
		w := request(app, "GET", path)
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: %d %q", path, w.Code, w.Body.String())
		}
	}
	w := request(app, "HEAD", "/web/public/a.txt")
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatal(w)
	}
	if w = request(app, "GET", "/redirect"); w.Code != 302 || w.Header().Get("Location") != "/html" {
		t.Fatal(w)
	}
}
