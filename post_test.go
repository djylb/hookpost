package hookpost_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djylb/hookpost"
	"github.com/djylb/timeshim"
)

const (
	testURL  = "https://example.com"
	testType = "sample"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func checkReplacedHeaders(t *testing.T, h http.Header) {
	t.Helper()
	defaults := hookpost.Headers{}.WithDefaults()
	for _, name := range []string{defaults.EventID, defaults.EventType, defaults.Attempt, defaults.Timestamp, defaults.Signature} {
		if h.Values(name) != nil {
			t.Errorf("unexpected default header %s", name)
		}
	}
}

func TestSignedRetries(t *testing.T) {
	t.Parallel()
	clock := timeshim.NewFake(time.Unix(123456789, 0))
	event := hookpost.Event{ID: "42", Type: testType, Body: []byte("a\n\x00b")}
	key := []byte("key")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, event.Body) || r.Method != http.MethodPost {
			t.Errorf("request %d: %s %q, %v", n, r.Method, body, err)
		}
		ts := clock.Now().Unix()
		checkReplacedHeaders(t, r.Header)
		for name, want := range map[string]string{
			"X-Id": event.ID, "X-Type": event.Type, "X-Number": strconv.Itoa(int(n)),
			"X-Time": strconv.FormatInt(ts, 10), "X-Mac": hookpost.Sign(key, ts, body),
			"Content-Type": "application/octet-stream", "User-Agent": "test-client",
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("attempt %d, %s = %q, want %q", n, name, got, want)
			}
		}
		if n == 1 {
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := hookpost.Client{URL: srv.URL, Transport: srv.Client().Transport, Secret: key, Clock: clock,
		Headers: hookpost.Headers{EventID: "X-Id", EventType: "X-Type", Attempt: "X-Number",
			Timestamp: "X-Time", Signature: "X-Mac", ContentType: "application/octet-stream", UserAgent: "test-client"}}
	done := deliver(t.Context(), &c, event, hookpost.Retry{Policy: limit(2)})
	advance(t, clock, time.Minute)
	want := hookpost.Outcome{State: hookpost.Delivered, Attempts: 2, Last: hookpost.Result{Status: 204, OK: true}}
	if got := <-done; got != want || calls.Load() != 2 {
		t.Fatalf("got %+v, calls=%d", got, calls.Load())
	}
}

type drainBody struct {
	*bytes.Reader
	closed bool
}

func (b *drainBody) Close() error {
	b.closed = true
	return nil
}

func TestUnsignedAndDrain(t *testing.T) {
	t.Parallel()
	body := &drainBody{Reader: bytes.NewReader(make([]byte, (64<<10)+1))}
	c := hookpost.Client{URL: testURL, Clock: timeshim.NewFake(time.Unix(42, 0)),
		Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			for name, want := range map[string]string{
				"Webhook-Signature": "", "Webhook-Id": "id", "Webhook-Type": testType,
				"Webhook-Attempt": "3", "Webhook-Timestamp": "42", "Content-Type": "application/json", "User-Agent": "hookpost",
			} {
				if got := r.Header.Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})}
	got := c.Post(t.Context(), hookpost.Event{ID: "id", Type: testType}, 3, 0)
	if !got.OK || !body.closed || body.Len() != 1 {
		t.Fatalf("got %+v, closed=%t, remaining=%d", got, body.closed, body.Len())
	}
}

func TestRedirect(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	c := hookpost.Client{URL: srv.URL, Transport: srv.Client().Transport}
	out := c.Deliver(t.Context(), hookpost.Event{}, hookpost.Retry{Policy: limit(3)})
	if out.State != hookpost.GivenUp || out.Attempts != 1 || calls.Load() != 1 ||
		out.Last != (hookpost.Result{Status: 302, Reason: hookpost.Rejected}) {
		t.Fatalf("redirect: %+v, requests=%d", out, calls.Load())
	}
}

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value     string
		code      int
		cap, want time.Duration
	}{
		{" 3 ", 429, 0, 3 * time.Second},
		{"-1", 429, 0, 0},
		{"1.5", 429, 0, 0},
		{http.TimeFormat, 429, 0, 0},
		{"90", 429, 0, time.Minute},
		{"90", 429, 1250 * time.Millisecond, 1250 * time.Millisecond},
		{"1", 429, 250 * time.Millisecond, 250 * time.Millisecond},
		{"90", 503, 0, 0},
	} {
		c := hookpost.Client{URL: testURL, RetryAfterMax: tc.cap,
			Transport: roundTrip(func(*http.Request) (*http.Response, error) {
				h := http.Header{}
				h.Set("Retry-After", tc.value)
				return &http.Response{StatusCode: tc.code, Header: h, Body: http.NoBody}, nil
			})}
		got := c.Post(t.Context(), hookpost.Event{}, 1, 0)
		if !got.Retry || got.RetryAfter != tc.want {
			t.Errorf("%+v: got %+v", tc, got)
		}
	}
}

var (
	errRefused = errors.New("connection refused")
	errHost    = errors.New("no route to host")
	errNetwork = errors.New("network is unreachable")
)

func TestTransportErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		reason hookpost.Reason
	}{
		{context.Canceled, hookpost.Canceled},
		{context.DeadlineExceeded, hookpost.ConnectTimeout},
		{&net.DNSError{IsTimeout: true}, hookpost.ConnectTimeout},
		{&net.DNSError{IsNotFound: true}, hookpost.DNSFailure},
		{errRefused, hookpost.Refused},
		{errHost, hookpost.Unreachable},
		{errNetwork, hookpost.Unreachable},
		{tls.RecordHeaderError{}, hookpost.TLSFailure},
		{&tls.CertificateVerificationError{Err: io.EOF}, hookpost.TLSFailure},
		{x509.UnknownAuthorityError{}, hookpost.TLSFailure},
		{x509.HostnameError{}, hookpost.TLSFailure},
		{x509.CertificateInvalidError{}, hookpost.TLSFailure},
		{tls.AlertError(1), hookpost.TLSFailure},
		{io.EOF, hookpost.Other},
	} {
		const target = "https://example.com/timeout?token=private"
		c := hookpost.Client{URL: target, Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return nil, &url.Error{URL: target, Op: "Post", Err: tc.err}
		})}
		got := c.Post(t.Context(), hookpost.Event{}, 1, 0)
		want := hookpost.Result{Reason: tc.reason, Retry: tc.reason != hookpost.Canceled, TLS: tc.reason == hookpost.TLSFailure}
		if got != want || strings.Contains(fmt.Sprintf("%#v", got), "private") {
			t.Errorf("%T: got %+v, want %+v", tc.err, got, want)
		}
	}
}

func TestMalformed(t *testing.T) {
	t.Parallel()
	for _, c := range []hookpost.Client{
		{URL: "://private", Transport: http.DefaultTransport},
		{URL: testURL},
	} {
		if got := c.Post(t.Context(), hookpost.Event{}, 1, 0); got != (hookpost.Result{Reason: hookpost.Malformed}) {
			t.Fatalf("got %+v", got)
		}
	}
}

func TestOptionalEventHeaders(t *testing.T) {
	t.Parallel()
	for _, event := range []hookpost.Event{{}, {ID: "42"}, {Type: testType}} {
		c := hookpost.Client{URL: testURL, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			for name, value := range map[string]string{"Webhook-Id": event.ID, "Webhook-Type": event.Type} {
				if got := r.Header.Values(name); (value == "" && got != nil) || r.Header.Get(name) != value {
					t.Errorf("%s = %q for event %+v", name, got, event)
				}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})}
		if result := c.Post(t.Context(), event, 1, 0); !result.OK {
			t.Fatalf("got %+v", result)
		}
	}
}

func TestURLUserinfo(t *testing.T) {
	t.Parallel()
	target := url.URL{Scheme: "https", Host: "example.com", User: url.UserPassword("user", "pass word")}
	for _, auth := range []string{"", "Bearer sample"} {
		c := hookpost.Client{
			URL:     target.String(),
			Headers: hookpost.Headers{EventID: "Authorization"},
			Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				if auth == "" {
					if user, pass, ok := r.BasicAuth(); !ok || user != "user" || pass != "pass word" {
						t.Error("expected Basic auth from URL userinfo")
					}
				} else if got := r.Header.Get("Authorization"); got != auth {
					t.Errorf("existing Authorization changed to %q", got)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}),
		}
		if got := c.Post(t.Context(), hookpost.Event{ID: auth}, 1, 0); !got.OK {
			t.Fatalf("got %+v", got)
		}
	}
}
