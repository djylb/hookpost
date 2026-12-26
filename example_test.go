package hookpost_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"time"

	"github.com/djylb/hookpost"
)

func send(ctx context.Context, endpoint string, secret, body []byte) hookpost.Outcome {
	tr := &http.Transport{ForceAttemptHTTP2: true}
	hookpost.BindDialer(tr, new(net.Dialer).DialContext)
	defer tr.CloseIdleConnections()

	client := hookpost.Client{URL: endpoint, Secret: secret, Transport: tr}
	event := hookpost.Event{ID: "42", Type: "order.paid", Body: body}
	return client.Deliver(ctx, event, hookpost.Retry{
		Policy: func() hookpost.Policy {
			return hookpost.Policy{Attempts: 5, AttemptTimeout: 10 * time.Second}
		},
	})
}

func valid(r *http.Request, secret, body []byte) bool {
	h := hookpost.Headers{}.WithDefaults()
	ts, err := strconv.ParseInt(r.Header.Get(h.Timestamp), 10, 64)
	return err == nil && hookpost.Verify(secret, ts, body,
		r.Header.Get(h.Signature), time.Now(), 5*time.Minute)
}

func Example() {
	secret := []byte("shared key")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !valid(r, secret, body) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	out := send(context.Background(), srv.URL, secret, []byte(`{"order":42}`))
	fmt.Println(out.State, out.Attempts, out.Last.Status)
	// Output: delivered 1 204
}

func ExampleVerify() {
	secret := []byte("shared key")
	body := []byte(`{"value":42}`)
	now := time.Unix(1731542400, 0)
	ts := now.Unix()
	signature := hookpost.Sign(secret, ts, body)
	fmt.Println(hookpost.Verify(secret, ts, body, signature, now, time.Minute))
	// Output: true
}
