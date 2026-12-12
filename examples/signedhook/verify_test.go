package signedhook_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/examples/signedhook"
)

// signedRequest shows the sender's side of this example protocol.
func signedRequest(key []byte, target, body string, timestamp int64) *http.Request {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	stamp := strconv.FormatInt(timestamp, 10)
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s\nPOST\n%s\n%s", stamp, target, body)
	req.Header.Set("X-Timestamp", stamp)
	req.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
	return req
}

func TestVerify(t *testing.T) {
	key := []byte("test-only-key")
	const target = "/hooks/orders?x=a%20b"
	const body = "{ \"id\": \"42\" }\n"
	now := time.Now().Unix()
	calls := 0
	handler := func(c flux.Context) flux.Reply {
		calls++
		if got := c.Get("signed_at"); got != now {
			t.Errorf("unexpected verified timestamp: %v", got)
		}
		var event struct {
			ID string `json:"id"`
		}
		if err := c.Decode(&event); err != nil || event.ID != "42" || c.Path("topic") != "orders" {
			t.Errorf("unexpected context or body: %+v %v", event, err)
		}
		return flux.Empty(http.StatusNoContent)
	}
	app := flux.Compile(flux.Scope("/hooks",
		flux.POST("/{topic}", handler),
		flux.PUT("/{topic}", handler),
	).Through(signedhook.Verify(key, 64)))
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		want   int
	}{
		{"valid", func(*http.Request) {}, 204},
		{"missing", func(r *http.Request) { r.Header.Del("X-Signature") }, 401},
		{"duplicate", func(r *http.Request) { r.Header.Add("X-Timestamp", r.Header.Get("X-Timestamp")) }, 401},
		{"bad hex", func(r *http.Request) { r.Header.Set("X-Signature", strings.Repeat("z", 64)) }, 401},
		{"wrong key", func(r *http.Request) { r.Header = signedRequest([]byte("other"), target, body, now).Header }, 401},
		{"expired", func(r *http.Request) { r.Header = signedRequest(key, target, body, now-600).Header }, 401},
		{"future", func(r *http.Request) { r.Header = signedRequest(key, target, body, now+600).Header }, 401},
		{"method", func(r *http.Request) { r.Method = "PUT" }, 401},
		{"path", func(r *http.Request) { r.URL.Path = "/hooks/refunds" }, 401},
		{"query", func(r *http.Request) { r.URL.RawQuery = "x=a+b" }, 401},
		{"whitespace", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(strings.TrimSpace(body))) }, 401},
		{"read error", func(r *http.Request) { r.Body = io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF)) }, 400},
		{"large", func(r *http.Request) { r.ContentLength = 65 }, 413},
		{"chunked", func(r *http.Request) {
			r.ContentLength = -1
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", 65)))
		}, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := signedRequest(key, target, body, now)
			tc.change(r)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
		})
	}
	if calls != 1 {
		t.Fatalf("unexpected handler calls: %d", calls)
	}
}

func TestMissingSecret(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("missing secret accepted")
		}
	}()
	signedhook.Verify(nil, 1024)
}
