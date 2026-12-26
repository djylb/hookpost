# hookpost

**Send signed webhooks with retries, and check the signature of the ones you
receive.**

Use it when

- your service calls a URL that a customer entered, for example after a
  payment, and the customer must be able to tell that the call is yours;
- the receiver may be down for a moment and you want to try again, but not
  after an answer such as 404 that will not change;
- you receive such calls and want to reject forged and old ones.

It is not a queue. `Deliver` runs in your goroutine and stores nothing, so an
event that must survive a restart needs a table or a queue of yours in front.
For a single request without a signature, `http.Post` is enough.

What it does beyond `http.Client` and a loop:

- **Signature with a time.** HMAC-SHA256 over the timestamp and the exact body.
  Every retry gets a fresh timestamp.
- **Sorted failures.** 408, 429, 5xx and network errors are tried again; other
  statuses end the delivery. Redirects are never followed.
- **Reasons you can show.** A result says `dns_failure` or `tls_failure` and
  never contains the URL, which may hold a secret.
- **Limits that change on the way.** The retry policy is read again after every
  failure and every wait.
- **Your own dialer.** `BindDialer` lets you refuse internal addresses and ends
  a connection attempt together with the delivery attempt.

```sh
go get github.com/djylb/hookpost
```

Requires Go 1.27.3.

## Send

```go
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
```

The outcome has the state (`delivered`, `given_up`, `skipped` or `stopped`), the
number of attempts and the last result. In a service, keep one transport for
all deliveries.

## Receive

```go
func valid(r *http.Request, secret, body []byte) bool {
	h := hookpost.Headers{}.WithDefaults()
	ts, err := strconv.ParseInt(r.Header.Get(h.Timestamp), 10, 64)
	return err == nil && hookpost.Verify(secret, ts, body,
		r.Header.Get(h.Signature), time.Now(), 5*time.Minute)
}
```

A receiver in another language computes the same value: `sha256=` and the
lowercase hex HMAC-SHA256 of `<Unix seconds>.<body>`.

## Good to know

- Verify the bytes as they arrived, before decoding them.
- The signature covers the time and the body, not the ID and type headers. Put
  an ID into the body if the receiver has to recognize repeated events.
- `Attempts: 0` in a policy means no limit. Without a policy there is one
  attempt.
- An empty secret sends the event unsigned.

To try both sides, set the same `HOOKPOST_SECRET` in two shells:

```sh
go run ./cmd/hookpost-recv
printf '{"value":42}' | go run ./cmd/hookpost-send -id 42 http://localhost:8080/
```

See the [API reference](https://pkg.go.dev/github.com/djylb/hookpost) for the
rest.

## License

[Apache-2.0](LICENSE)
