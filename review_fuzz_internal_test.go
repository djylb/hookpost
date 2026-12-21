package hookpost

import (
	"net/http"
	"testing"
	"time"
)

// Exercise response classification and bounded delay arithmetic independently
// of HTTP I/O or signing. The input size is capped to keep this a small parser
// and result-contract test.
func FuzzReviewResponseResult(f *testing.F) {
	f.Add(uint16(429), "3", int64(time.Minute))
	f.Add(uint16(204), "", int64(0))
	f.Add(uint16(503), "90", int64(time.Second))
	f.Fuzz(func(t *testing.T, raw uint16, value string, capNanos int64) {
		if len(value) > 256 {
			t.Skip()
		}
		code := 100 + int(raw)%500
		capDelay := time.Duration(capNanos)
		resp := &http.Response{StatusCode: code, Header: http.Header{"Retry-After": []string{value}}}
		got := statusResult(resp, capDelay)
		limit := capDelay
		if limit <= 0 {
			limit = time.Minute
		}
		if got.Status != code || got.OK != (code >= 200 && code < 300) {
			t.Fatalf("inconsistent HTTP status result: %+v", got)
		}
		if got.RetryAfter < 0 || got.RetryAfter > limit || code != 429 && got.RetryAfter != 0 {
			t.Fatalf("delay out of bounds: %+v, limit %v", got, limit)
		}
	})
}
