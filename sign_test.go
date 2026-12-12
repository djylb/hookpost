package hookpost_test

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/djylb/hookpost"
)

func TestSignVectors(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/webhook_sign.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Cases []struct {
			Name   string `json:"name"`
			Output struct {
				Signature string `json:"signature"`
			} `json:"output"`
			Input struct {
				Secret    string `json:"secret"`
				Body      string `json:"body"`
				Timestamp int64  `json:"timestamp"`
			} `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Cases) == 0 {
		t.Fatal("no signature vectors")
	}
	for _, v := range vectors.Cases {
		secret, ts, body := []byte(v.Input.Secret), v.Input.Timestamp, []byte(v.Input.Body)
		if got := hookpost.Sign(secret, ts, body); got != v.Output.Signature {
			t.Errorf("%s: got %q, want %q", v.Name, got, v.Output.Signature)
		}
		if !hookpost.Verify(secret, ts, body, v.Output.Signature, time.Unix(ts, 0), 0) {
			t.Errorf("%s: signature rejected", v.Name)
		}
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()
	key, body := []byte("key"), []byte{0, 255}
	const ts = 123456789
	now := time.Unix(ts, 0)
	sig := hookpost.Sign(key, ts, body)
	for _, offset := range []time.Duration{-time.Minute, time.Minute, time.Minute + 1, -time.Minute - 1} {
		got := hookpost.Verify(key, ts, body, sig, now.Add(offset), time.Minute)
		if got != (offset.Abs() <= time.Minute) {
			t.Errorf("offset %v: verified=%t", offset, got)
		}
	}
	for _, bad := range []string{"", sig[1:], sig + " ", strings.ToUpper(sig), hookpost.Sign(key, ts+1, body), hookpost.Sign(key, ts, nil)} {
		if hookpost.Verify(key, ts, body, bad, now, time.Minute) {
			t.Errorf("accepted invalid signature %q", bad)
		}
	}
	for _, extreme := range []int64{math.MinInt64, math.MaxInt64} {
		if hookpost.Verify(key, extreme, body, hookpost.Sign(key, extreme, body), now, time.Minute) {
			t.Errorf("accepted timestamp %d", extreme)
		}
	}
	if hookpost.Verify(nil, ts, body, hookpost.Sign(nil, ts, body), now, 0) ||
		hookpost.Verify(key, ts, body, sig, now, -1) {
		t.Error("accepted empty key or negative skew")
	}
}

func TestVerifyHugeSkew(t *testing.T) {
	t.Parallel()
	const skew = time.Duration(math.MaxInt64)
	const seconds = int64(skew / time.Second)
	const remainder = int64(skew % time.Second)
	const carry = int64(time.Second) - remainder
	key := []byte("key")
	// Near the end of time.Time's internal seconds range, addition would
	// saturate before crossing the Unix timestamp boundary.
	edge := int64(math.MaxInt64) + time.Time{}.Unix()
	for _, tc := range []struct {
		now  time.Time
		ts   int64
		want bool
	}{
		{time.Unix(0, 0), seconds, true},
		{time.Unix(0, 0), seconds + 1, false},
		{time.Unix(0, 0), -seconds - 1, false},
		{time.Unix(0, carry), seconds + 1, true},
		{time.Unix(0, carry-1), seconds + 1, false},
		{time.Unix(0, remainder), -seconds, true},
		{time.Unix(0, remainder+1), -seconds, false},
		{time.Unix(edge, 0), edge + 1, true},
		{time.Unix(math.MaxInt64-1, 0), math.MaxInt64, true},
		{time.Unix(math.MaxInt64, 0), math.MaxInt64 - 1, true},
		{time.Unix(math.MinInt64, 0), math.MinInt64 + 1, true},
		{time.Unix(math.MaxInt64, 0), math.MinInt64, false},
		{time.Unix(math.MinInt64, 0), math.MaxInt64, false},
	} {
		sig := hookpost.Sign(key, tc.ts, nil)
		if got := hookpost.Verify(key, tc.ts, nil, sig, tc.now, skew); got != tc.want {
			t.Errorf("now=%d.%09d ts=%d: verified=%t, want %t", tc.now.Unix(), tc.now.Nanosecond(), tc.ts, got, tc.want)
		}
	}
}
