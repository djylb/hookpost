package hookpost

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/djylb/timeshim"
)

// Event holds caller-supplied metadata and an already encoded, immutable body.
// An empty ID or Type omits the corresponding HTTP header.
type Event struct {
	ID, Type string
	Body     []byte
}

// Headers configures field names and the values of Content-Type and User-Agent.
// Each empty field selects its default independently. The event ID, event type
// and attempt number are not covered by the signature.
type Headers struct {
	EventID, EventType, Attempt, Timestamp, Signature string
	ContentType, UserAgent                            string
}

// WithDefaults fills in omitted fields so senders and receivers can share
// the same header configuration.
func (h Headers) WithDefaults() Headers {
	h.ContentType = cmp.Or(h.ContentType, "application/json")
	h.UserAgent = cmp.Or(h.UserAgent, "hookpost")
	h.EventID = cmp.Or(h.EventID, "Webhook-Id")
	h.EventType = cmp.Or(h.EventType, "Webhook-Type")
	h.Attempt = cmp.Or(h.Attempt, "Webhook-Attempt")
	h.Timestamp = cmp.Or(h.Timestamp, "Webhook-Timestamp")
	h.Signature = cmp.Or(h.Signature, "Webhook-Signature")
	return h
}

// Client posts to one absolute HTTP or HTTPS destination. Configure it before
// use and keep the secret and configuration immutable. The caller owns the transport.
type Client struct {
	// URL is the destination. A user name and password in it are sent as
	// Basic authentication.
	URL       string
	Transport http.RoundTripper // Missing transport yields Malformed for HTTP.
	Clock     timeshim.Clock    // Nil uses real time.
	Headers   Headers
	Secret    []byte // Empty disables signing.
	// RetryAfterMax caps positive integer Retry-After seconds on HTTP 429 only.
	// Nonpositive values default to one minute. A positive cap below one
	// second limits every valid positive delay to that exact duration.
	RetryAfterMax time.Duration
}

// Post sends attempt n (one-based) without following redirects. A nonpositive
// timeout uses only the caller's context. Use BindDialer on an http.Transport
// to cancel connection setup when the attempt ends.
func (c *Client) Post(ctx context.Context, event Event, n int, timeout time.Duration) Result {
	return c.attempt(ctx, event, n, timeout, c.post)
}

func (c *Client) attempt(ctx context.Context, event Event, n int, timeout time.Duration, send func(context.Context, Event, int) Result) Result {
	var cancel context.CancelFunc
	if timeout <= 0 {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = timeshim.WithTimeout(ctx, timeshim.Or(c.Clock), timeout)
	}
	defer cancel()
	return send(context.WithValue(ctx, attemptKey{}, ctx), event, n)
}

func (c *Client) post(ctx context.Context, event Event, n int) Result {
	if c.Transport == nil {
		return Result{Reason: Malformed}
	}
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(event.Body))
	if err != nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || req.URL.Host == "" {
		return Result{Reason: Malformed}
	}
	c.setHeaders(req.Header, event, n)
	if user := req.URL.User; user != nil && req.Header.Get("Authorization") == "" {
		password, _ := user.Password()
		req.SetBasicAuth(user.Username(), password)
	}
	// A single RoundTrip never interprets a redirect's Location.
	resp, err := c.Transport.RoundTrip(req)
	if err != nil {
		return Classify(err, connected.Load())
	}
	if resp.Body != nil {
		const drainLimit = 64 << 10
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
		_ = resp.Body.Close()
	}
	return statusResult(resp, c.RetryAfterMax)
}

func (c *Client) setHeaders(header http.Header, event Event, n int) {
	h := c.Headers.WithDefaults()
	ts := timeshim.Or(c.Clock).Now().Unix()
	header.Set("Content-Type", h.ContentType)
	header.Set("User-Agent", h.UserAgent)
	if event.ID != "" {
		header.Set(h.EventID, event.ID)
	}
	if event.Type != "" {
		header.Set(h.EventType, event.Type)
	}
	header.Set(h.Attempt, strconv.Itoa(n))
	header.Set(h.Timestamp, strconv.FormatInt(ts, 10))
	if len(c.Secret) > 0 {
		header.Set(h.Signature, Sign(c.Secret, ts, event.Body))
	}
}
