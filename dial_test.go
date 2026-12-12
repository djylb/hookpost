package hookpost_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djylb/hookpost"
	"github.com/djylb/timeshim"
)

func once(timeout time.Duration) hookpost.Retry {
	return hookpost.Retry{Policy: func() hookpost.Policy { return hookpost.Policy{Attempts: 1, AttemptTimeout: timeout} }}
}

func TestResponseTimeout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   hookpost.State
		reason  hookpost.Reason
		timeout time.Duration
	}{
		{"expired", hookpost.GivenUp, hookpost.Timeout, 75 * time.Millisecond},
		{"no deadline", hookpost.Delivered, "", 0},
		{"canceled", hookpost.Stopped, hookpost.Canceled, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			started, release := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				select {
				case <-release:
					w.WriteHeader(http.StatusNoContent)
				case <-r.Context().Done():
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			clock := new(timeshim.Fake)
			c := hookpost.Client{Clock: clock, Transport: srv.Client().Transport, URL: srv.URL}
			done := deliver(ctx, &c, hookpost.Event{}, once(tc.timeout))
			<-started
			if tc.timeout != 0 {
				advance(t, clock, tc.timeout)
			} else {
				clock.Advance(time.Hour)
				if tc.state == hookpost.Stopped {
					cancel()
				} else {
					close(release)
				}
			}
			if got := <-done; got.State != tc.state || got.Last.Reason != tc.reason || got.Last.Retry != (tc.timeout > 0) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestBoundDial(t *testing.T) {
	t.Parallel()
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "retained")
	clock := new(timeshim.Fake)
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	started, ended := make(chan struct{}), make(chan struct{})
	hookpost.BindDialer(tr, func(ctx context.Context, _, _ string) (net.Conn, error) {
		defer close(ended)
		if ctx.Value(key{}) != "retained" {
			t.Error("lost request value")
		}
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	c := hookpost.Client{Clock: clock, Transport: tr, URL: "http://example.com"}
	done := deliver(ctx, &c, hookpost.Event{}, once(time.Second))
	<-started
	advance(t, clock, time.Second)
	if got := <-done; got.Last.Reason != hookpost.ConnectTimeout || !got.Last.Retry {
		t.Fatalf("got %+v", got)
	}
	<-ended
}

func TestBoundTLSHandshake(t *testing.T) {
	t.Parallel()
	clock := new(timeshim.Fake)
	client, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	hookpost.BindDialer(tr, func(context.Context, string, string) (net.Conn, error) { return client, nil })
	c := hookpost.Client{Clock: clock, Transport: tr, URL: testURL}
	done := deliver(t.Context(), &c, hookpost.Event{}, once(time.Second))
	if _, err := io.ReadFull(peer, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	advance(t, clock, time.Second)
	if got := <-done; got.Last.Reason != hookpost.ConnectTimeout || !got.Last.Retry {
		t.Fatalf("got %+v", got)
	}
	// The peer sees EOF even though the transport detached the dial context.
	if _, err := io.Copy(io.Discard, peer); err != nil {
		t.Fatal(err)
	}
}

func TestTLSReuse(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("protocol %s", r.Proto)
		}
		w.WriteHeader(http.StatusOK)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	tr := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer tr.CloseIdleConnections()
	var dials atomic.Int32
	hookpost.BindDialer(tr, func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return new(net.Dialer).DialContext(ctx, network, addr)
	})
	c := hookpost.Client{Transport: tr, URL: srv.URL}
	for i := range 3 {
		if got := c.Post(t.Context(), hookpost.Event{}, i+1, 0); !got.OK {
			t.Fatalf("got %+v", got)
		}
	}
	if dials.Load() != 1 {
		t.Fatalf("dials=%d", dials.Load())
	}
}

func TestDialContext(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	plain, release := hookpost.DialContext(ctx)
	release()
	if plain != ctx || ctx.Err() != nil {
		t.Fatal("outside an attempt the original context must be left intact")
	}

	// Simulate a transport starting a detached dial after the attempt ended.
	detached := make(chan context.Context, 1)
	c := hookpost.Client{}
	retry := hookpost.Retry{Attempt: func(ctx context.Context, _ hookpost.Event, _ int) hookpost.Result {
		detached <- context.WithoutCancel(ctx)
		return hookpost.Result{OK: true}
	}}
	c.Deliver(ctx, hookpost.Event{}, retry)
	dial, cancel := hookpost.DialContext(<-detached)
	defer cancel()
	if !errors.Is(dial.Err(), context.Canceled) {
		t.Fatalf("late dial must start canceled, got %v", dial.Err())
	}
}

func TestBindDialerServerName(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != r.Host {
			t.Errorf("TLS server name %q, want %q", r.TLS.ServerName, r.Host)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	const sharedName = "shared.example.com"
	cfg := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, ServerName: sharedName}
	tr := &http.Transport{TLSClientConfig: cfg}
	defer tr.CloseIdleConnections()
	hookpost.BindDialer(tr, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
	})
	for _, host := range []string{"one.example.com", "two.example.com"} {
		c := hookpost.Client{Transport: tr, URL: "https://" + host}
		if got := c.Post(t.Context(), hookpost.Event{}, 1, 0); !got.OK {
			t.Fatalf("%s: %+v", host, got)
		}
	}
	if cfg.ServerName != sharedName {
		t.Errorf("shared server name changed to %q", cfg.ServerName)
	}
}
