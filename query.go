package omniflux

import (
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
)

// net/url checks the total field count before returning even the first
// value. Leave custom limits (build-time or runtime) to net/url.
const defaultMaxQueryFields = 10000

var customQueryLimit = sync.OnceValue(func() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return true
	}
	for _, s := range info.Settings {
		if s.Key == "DefaultGODEBUG" && strings.Contains(s.Value, "urlmaxqueryparams=") {
			return true
		}
	}
	return false
})

func queryValue(u *url.URL, key string) string {
	raw := u.RawQuery
	if customQueryLimit() || strings.Contains(os.Getenv("GODEBUG"), "urlmaxqueryparams=") {
		return u.Query().Get(key)
	}
	// Only count separators when the query could exceed the default.
	if len(raw) >= defaultMaxQueryFields && strings.Count(raw, "&") >= defaultMaxQueryFields {
		return ""
	}

	if len(key) > 0 && len(key) < 32 && !strings.HasPrefix(raw, key) && !strings.ContainsAny(key, "&=+%;") {
		raw = raw[queryStart(raw, "&"+key):]
	}
	for raw != "" {
		pair, tail, _ := strings.Cut(raw, "&")
		raw = tail
		if pair == "" || strings.Contains(pair, ";") {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(k)
		if err != nil || name != key {
			continue
		}
		if value, err := url.QueryUnescape(v); err == nil {
			return value
		}
	}
	return ""
}

// queryStart skips plain fields that cannot match. An escape could encode
// an earlier occurrence of the same key, so restart from the beginning if
// one precedes the candidate. The caller checks the full field and value.
func queryStart(raw, pattern string) int {
	for start := 0; ; {
		lo, hi := queryWindow(raw[start:], pattern)
		window := raw[start+lo : start+hi]
		i := strings.Index(window, pattern)
		if i >= 0 {
			window = window[:i]
		}
		if strings.Contains(window, "%") || strings.Contains(window, "+") {
			return 0
		}
		if i >= 0 {
			return start + lo + i + 1
		}
		if start+hi == len(raw) {
			return len(raw)
		}
		// Keep any partial pattern at the boundary of the next window.
		start += hi - len(pattern) + 1
	}
}
