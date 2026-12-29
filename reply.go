package omniflux

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"strings"

	"github.com/herlanai/omniflux/internal/transport"
	"github.com/herlanai/omnison"
)

// Reply describes a response before the HTTP boundary commits it.
// The zero value means 204 No Content. Use HTTP for streaming responses.
type Reply struct {
	Status    int
	MediaType string
	Header    http.Header
	Body      []byte
}

func (r Reply) write(w http.ResponseWriter) {
	if r.MediaType != "" {
		// A custom Header can override or remove Content-Type. Keep that
		// case on the ordinary header path on both transports.
		if x, ok := w.(transport.Exchange); ok && len(r.Header) == 0 {
			x.SetMediaType(r.MediaType)
		} else {
			w.Header()["Content-Type"] = []string{r.MediaType}
		}
	}
	if r.Header != nil {
		for key, values := range r.Header {
			w.Header()[key] = values
		}
	}
	if r.Status == 0 {
		r.Status = http.StatusNoContent
	}
	w.WriteHeader(r.Status)
	if len(r.Body) > 0 {
		_, _ = w.Write(r.Body)
	}
}

// Empty constructs a status-only reply.
func Empty(status int) Reply { return Reply{Status: status} }

// Bytes sends an already encoded body. Do not modify data after returning it.
func Bytes(status int, mediaType string, data []byte) Reply {
	return Reply{Status: status, MediaType: mediaType, Body: data}
}

// Text constructs a UTF-8 plain text reply.
func Text(status int, text string) Reply {
	return Bytes(status, "text/plain; charset=utf-8", []byte(text))
}

// JSON encodes v before sending headers. Encoding errors result in a bare 500.
func JSON(status int, v any) Reply {
	data, err := omnison.Marshal(v)
	if err != nil {
		return Empty(http.StatusInternalServerError)
	}
	return Bytes(status, "application/json; charset=utf-8", data)
}

// XML encodes an XML document before sending headers.
func XML(status int, v any) Reply {
	data, err := xml.Marshal(v)
	if err != nil {
		return Empty(http.StatusInternalServerError)
	}
	return Bytes(status, "application/xml; charset=utf-8", data)
}

// HTML renders a pre-parsed named template with contextual escaping.
func HTML(status int, t *template.Template, name string, data any) Reply {
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		return Empty(http.StatusInternalServerError)
	}
	return Bytes(status, "text/html; charset=utf-8", buf.Bytes())
}

// Redirect sets a Location header for a trusted destination.
func Redirect(status int, location string) Reply {
	return Reply{Status: status, Header: http.Header{"Location": {location}}}
}

// Event writes and flushes a JSON-encoded SSE event from a native HTTP handler.
func Event(w http.ResponseWriter, name string, v any) error {
	if strings.ContainsAny(name, "\r\n") {
		return errors.New("omniflux: invalid event name")
	}
	data, err := omnison.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	if _, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

// Files serves GET and HEAD from a public filesystem under a literal prefix.
// As with http.FileServerFS, directories without an index may be listed.
func Files(prefix string, files fs.FS) Binding {
	if files == nil {
		panic("omniflux: nil filesystem")
	}
	build := func(path string, _ *[]field) http.Handler {
		if strings.ContainsAny(strings.TrimSuffix(path, "/{file...}"), "{}") {
			panic("omniflux: files need a fixed prefix")
		}
		return http.StripPrefix(strings.TrimSuffix(path, "/{file...}"), http.FileServerFS(files))
	}
	return Scope(prefix, bind(http.MethodGet, "/{file...}", nil, build), bind(http.MethodHead, "/{file...}", nil, build))
}
