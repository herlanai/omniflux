package benchmarks

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
)

// wireProbe reuses the request bytes and response buffer. Depth one
// matches http.Client's closed loop. Only TestPipeline sets larger depths.
func wireProbe(base string, traced bool, depth int) (func() error, func(), error) {
	addr := strings.TrimPrefix(base, "http://")
	conn, err := net.DialTimeout("tcp4", addr, 3*time.Second)
	if err != nil {
		return nil, nil, err
	}
	var req []byte
	want := make([]string, depth)
	for i := range depth {
		id := 10 + (32+i)%90
		req = fmt.Appendf(req, "GET /json/%d HTTP/1.1\r\nHost: %s\r\nUser-Agent: Go-http-client/1.1\r\nAccept-Encoding: gzip\r\n\r\n", id, addr)
		want[i] = fmt.Sprintf(`{"id":"%d"}`, id)
	}
	r := bufio.NewReader(conn)
	call := func() error {
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			return err
		}
		if _, err := conn.Write(req); err != nil {
			return err
		}
		for _, body := range want {
			if err := readJSONResponse(r, traced, body); err != nil {
				return err
			}
		}
		return nil
	}
	return call, func() { conn.Close() }, nil
}

func readJSONResponse(r *bufio.Reader, traced bool, want string) error {
	status, err := r.ReadSlice('\n')
	if err != nil {
		return err
	}
	if string(status) != "HTTP/1.1 200 OK\r\n" {
		return fmt.Errorf("unexpected status %q", status)
	}
	var length, trace, json bool
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			return err
		}
		if string(line) == "\r\n" {
			break
		}
		k, v, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			return fmt.Errorf("invalid header %q", line)
		}
		v = bytes.TrimSpace(v)
		switch {
		case bytes.EqualFold(k, []byte("Content-Length")):
			if length || string(v) != "11" {
				return fmt.Errorf("invalid content length %q", v)
			}
			length = true
		case bytes.EqualFold(k, []byte("Content-Type")):
			json = string(v) == "application/json; charset=utf-8"
		case bytes.EqualFold(k, []byte(flux.TraceHeader)):
			if trace || len(v) != 32 || len(bytes.Trim(v, "0123456789abcdef")) != 0 || string(v) == "00000000000000000000000000000000" {
				return fmt.Errorf("invalid trace ID %q", v)
			}
			trace = true
		case bytes.EqualFold(k, []byte("Transfer-Encoding")):
			return fmt.Errorf("unexpected transfer encoding %q", v)
		}
	}
	if !length || !json || trace != traced {
		return fmt.Errorf("unexpected headers: length=%t json=%t trace=%t", length, json, trace)
	}
	body, err := r.Peek(len(want))
	if err != nil {
		return err
	}
	if string(body) != want {
		return fmt.Errorf("unexpected JSON %q", body)
	}
	_, err = r.Discard(len(want))
	return err
}

func TestWireResponse(t *testing.T) {
	const h = "HTTP/1.1 200 OK\r\nContent-Type: application/json; charset=utf-8\r\nContent-Length: 11\r\n"
	const id = "X-Trace-Id: 0123456789abcdef0123456789abcdef\r\n"
	const want = `{"id":"42"}`
	const body = "\r\n" + want
	r := bufio.NewReader(strings.NewReader(h + id + body + h + body))
	for _, traced := range []bool{true, false} {
		if err := readJSONResponse(r, traced, want); err != nil {
			t.Fatal(err)
		}
	}
	if err := readJSONResponse(r, false, want); err != io.EOF {
		t.Fatal(err)
	}
	for _, bad := range []string{h + body, h + id + id + body, h + id + "\r\n" + `{"id":"43"}`, h + id + "\r\n{}", h + id + "Transfer-Encoding: chunked\r\n" + body} {
		if readJSONResponse(bufio.NewReader(strings.NewReader(bad)), true, want) == nil {
			t.Fatal("accepted invalid response")
		}
	}
}
