// Package hookpost signs and verifies webhook bodies and delivers a single
// event with optional retries. Callers supply the encoded body, transport
// and retry policy. Delivery is synchronous and holds no queue.
package hookpost

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"
	"time"
)

// Sign authenticates decimal Unix seconds, a period and the exact body bytes.
// The result is "sha256=" and the HMAC-SHA256 in lowercase hex.
func Sign(secret []byte, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(strconv.FormatInt(ts, 10)))
	_, _ = mac.Write([]byte{'.'})
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify checks the complete signature header in constant time for equal
// lengths. The timestamp must fall within now ± skew, inclusive. An empty
// secret or negative skew always fails.
func Verify(secret []byte, ts int64, body []byte, signature string, now time.Time, skew time.Duration) bool {
	if len(secret) == 0 || skew < 0 || !withinSkew(ts, now, skew) {
		return false
	}
	return hmac.Equal([]byte(Sign(secret, ts, body)), []byte(signature))
}

// Clamp the window to the Unix seconds range before doing arithmetic.
// Splitting whole and fractional seconds avoids overflowing time.Time or
// time.Duration even at the largest skew.
func withinSkew(ts int64, now time.Time, skew time.Duration) bool {
	sec, fraction := now.Unix(), time.Duration(now.Nanosecond())
	if ts <= sec {
		if skew < fraction {
			return false
		}
		past := int64((skew - fraction) / time.Second)
		return sec < math.MinInt64+past || ts >= sec-past
	}
	future := int64(skew / time.Second)
	if fraction+skew%time.Second >= time.Second {
		future++
	}
	return sec > math.MaxInt64-future || ts <= sec+future
}
