package hookpost

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
)

type attemptKey struct{}

// DialContext reconnects a transport's detached dial context to the current
// attempt's cancellation, retaining transport values. Outside an attempt it
// returns ctx unchanged. Always call the returned cancel function.
func DialContext(ctx context.Context) (context.Context, context.CancelFunc) {
	attempt, ok := ctx.Value(attemptKey{}).(context.Context)
	if !ok {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(attempt, cancel)
	if attempt.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}

// BindDialer installs DialContext and DialTLSContext on an unused direct
// transport. Both use dial, and cancellation also covers the TLS handshake.
// Set ForceAttemptHTTP2 to enable automatic HTTP/2 negotiation with a custom
// dialer. Each TLS connection uses a cloned config with ServerName set to
// the dialed host, overriding any name in the shared config. With an HTTP
// proxy, only the connection to the proxy goes through these functions: the
// transport makes the TLS handshake with the destination itself.
func BindDialer(tr *http.Transport, dial func(context.Context, string, string) (net.Conn, error)) {
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := DialContext(ctx)
		defer cancel()
		return dial(ctx, network, addr)
	}
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := DialContext(ctx)
		defer cancel()
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("split TLS address: %w", err)
		}
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		// Read after transport setup so the clone includes negotiated ALPN options.
		cfg := tr.TLSClientConfig.Clone()
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		cfg.ServerName = host
		client := tls.Client(conn, cfg)
		if err := client.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("TLS handshake: %w", err)
		}
		return client, nil
	}
}
