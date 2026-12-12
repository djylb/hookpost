package hookpost_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/djylb/hookpost"
)

func ExampleVerify() {
	secret := []byte("shared key")
	body := []byte(`{"value":42}`)
	now := time.Unix(1731542400, 0)
	ts := now.Unix()
	signature := hookpost.Sign(secret, ts, body)
	fmt.Println(hookpost.Verify(secret, ts, body, signature, now, time.Minute))
	// Output: true
}

func ExampleClient_Deliver() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	tr := &http.Transport{ForceAttemptHTTP2: true}
	hookpost.BindDialer(tr, new(net.Dialer).DialContext)
	defer tr.CloseIdleConnections()
	client := hookpost.Client{URL: srv.URL, Secret: []byte("shared key"), Transport: tr}
	event := hookpost.Event{ID: "42", Type: "sample", Body: []byte(`{"value":42}`)}
	retry := hookpost.Retry{Policy: func() hookpost.Policy {
		return hookpost.Policy{Attempts: 3}
	}}
	out := client.Deliver(context.Background(), event, retry)
	fmt.Println(out.State, out.Attempts, out.Last.Status)
	// Output: delivered 1 204
}
