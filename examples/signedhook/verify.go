// Package signedhook demonstrates HMAC verification for a custom webhook protocol.
package signedhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	flux "github.com/herlanai/omniflux"
)

// Verify authenticates the timestamp, method, request target and raw body.
// Both peers must agree on this format. Use a separate key per service.
// The time window limits replay but does not deduplicate events.
func Verify(secret []byte, maxBytes int64) flux.Middleware {
	if len(secret) == 0 {
		panic("signedhook: missing secret")
	}
	key := bytes.Clone(secret)
	if maxBytes <= 0 {
		panic("signedhook: invalid body limit")
	}
	return func(c flux.Context, next flux.Next) flux.Reply {
		r := c.Request
		if r.ContentLength > maxBytes {
			return flux.Empty(http.StatusRequestEntityTooLarge)
		}
		stamps := r.Header.Values("X-Timestamp")
		signatures := r.Header.Values("X-Signature")
		if len(stamps) != 1 || len(signatures) != 1 || len(signatures[0]) != 2*sha256.Size {
			return flux.Empty(http.StatusUnauthorized)
		}
		ts, err := strconv.ParseInt(stamps[0], 10, 64)
		now := time.Now().Unix()
		if err != nil || ts < now-300 || ts > now+30 {
			return flux.Empty(http.StatusUnauthorized)
		}
		got, err := hex.DecodeString(signatures[0])
		if err != nil {
			return flux.Empty(http.StatusUnauthorized)
		}

		body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return flux.Empty(http.StatusRequestEntityTooLarge)
			}
			return flux.Empty(http.StatusBadRequest)
		}
		mac := hmac.New(sha256.New, key)
		io.WriteString(mac, stamps[0]+"\n"+r.Method+"\n"+r.URL.RequestURI()+"\n")
		mac.Write(body)
		if !hmac.Equal(mac.Sum(nil), got) {
			return flux.Empty(http.StatusUnauthorized)
		}

		// Only authenticated bytes reach the decoder. The server owns the
		// original request body and closes it when the handler returns.
		r.Body = io.NopCloser(bytes.NewReader(body))
		c.Set("signed_at", ts)
		return next(c)
	}
}
