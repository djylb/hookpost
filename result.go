package hookpost

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/djylb/netx"
)

// Reason identifies a failure without retaining the URL or error text.
type Reason string

// Failure reasons. Success has an empty reason.
const (
	// Malformed is an unusable destination URL or a missing transport.
	Malformed Reason = "malformed"
	// Rejected is a status that another attempt would not change, redirects
	// included.
	Rejected Reason = "rejected"
	// Unavailable is status 408, 429 or 5xx.
	Unavailable    Reason = "unavailable"
	Canceled       Reason = "canceled"
	TLSFailure     Reason = "tls_failure"
	ConnectTimeout Reason = "connect_timeout" // no connection in time
	Timeout        Reason = "timeout"         // connected, but no answer in time
	DNSFailure     Reason = "dns_failure"
	Refused        Reason = "refused"
	Unreachable    Reason = "unreachable"
	Other          Reason = "other"
)

// Result describes one attempt. A failure is permanent unless Retry is set.
// Status is zero when no HTTP response was received.
type Result struct {
	Reason         Reason
	Status         int
	RetryAfter     time.Duration
	OK, Retry, TLS bool
}

func statusResult(resp *http.Response, limit time.Duration) Result {
	code := resp.StatusCode
	switch {
	case code >= http.StatusOK && code < http.StatusMultipleChoices:
		return Result{OK: true, Status: code}
	case code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= http.StatusInternalServerError:
		r := Result{Status: code, Reason: Unavailable, Retry: true}
		if code == http.StatusTooManyRequests {
			r.RetryAfter = retryAfter(resp.Header.Get("Retry-After"), limit)
		}
		return r
	default:
		return Result{Status: code, Reason: Rejected}
	}
}

func retryAfter(value string, limit time.Duration) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds <= 0 {
		return 0
	}
	if limit <= 0 {
		limit = time.Minute
	}
	if int64(seconds) > int64(limit/time.Second) {
		return limit
	}
	return time.Duration(seconds) * time.Second
}

// Classify converts a transport error into a URL-free result. connected
// reports whether a connection was obtained. A nil error means success.
func Classify(err error, connected bool) Result {
	if err == nil {
		return Result{OK: true}
	}
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	r := Result{Retry: true}
	switch {
	case errors.Is(err, context.Canceled):
		r.Reason, r.Retry = Canceled, false
	case tlsError(err):
		r.Reason, r.TLS = TLSFailure, true
	case errors.Is(err, context.DeadlineExceeded), netx.IsTimeout(err):
		r.Reason = timeoutReason(connected)
	case netx.IsDNSError(err):
		r.Reason = DNSFailure
	case netx.IsConnRefused(err):
		r.Reason = Refused
	case netx.IsHostUnreachable(err), netx.IsNetworkUnreachable(err):
		r.Reason = Unreachable
	default:
		r.Reason = Other
	}
	return r
}

func timeoutReason(connected bool) Reason {
	if connected {
		return Timeout
	}
	return ConnectTimeout
}

func tlsError(err error) bool {
	var (
		header    tls.RecordHeaderError
		cert      *tls.CertificateVerificationError
		authority x509.UnknownAuthorityError
		host      x509.HostnameError
		invalid   x509.CertificateInvalidError
		alert     tls.AlertError
	)
	return errors.As(err, &header) || errors.As(err, &cert) ||
		errors.As(err, &authority) || errors.As(err, &host) ||
		errors.As(err, &invalid) || errors.As(err, &alert)
}
