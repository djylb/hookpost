# hookpost

Sign, verify and deliver an already encoded webhook in Go. The caller supplies
the event ID, body, destination and HTTP transport.

## Verify a request

The signature is `sha256=` followed by the lowercase hex HMAC-SHA256 of
`decimal Unix seconds + "." + raw body`, keyed by the shared secret. The ID,
type and attempt headers are outside the signature. Read the body once and
verify the original bytes before decoding.

```go
func valid(r *http.Request, secret, body []byte) bool {
    h := hookpost.Headers{}.WithDefaults()
    ts, err := strconv.ParseInt(r.Header.Get(h.Timestamp), 10, 64)
    return err == nil && hookpost.Verify(secret, ts, body,
        r.Header.Get(h.Signature), time.Now(), 5*time.Minute)
}
```

`Verify` checks the time window and signature. Receivers that need replay
protection can deduplicate on an ID included in the signed body.

## Deliver one event

```go
tr := &http.Transport{ForceAttemptHTTP2: true}
hookpost.BindDialer(tr, new(net.Dialer).DialContext)
defer tr.CloseIdleConnections()

client := hookpost.Client{URL: endpoint, Secret: secret, Transport: tr}
event := hookpost.Event{ID: "42", Type: "sample", Body: body}
out := client.Deliver(ctx, event, hookpost.Retry{
    Policy: func() hookpost.Policy {
        return hookpost.Policy{Attempts: 3, AttemptTimeout: 5 * time.Second}
    },
})
fmt.Println(out.State, out.Attempts, out.Last.Status, out.Last.Reason)
```

Reuse the transport. Pass your own dialer to enforce outbound policy.
On direct connections, `BindDialer` bounds dialing and the TLS handshake by
the attempt and sets the TLS server name to the dialed host. Through an HTTP
proxy, `http.Transport` performs the destination TLS handshake itself.
`Client.Post` makes one attempt. The destination must be an absolute HTTP or
HTTPS URL with a host; invalid destinations return permanent `Malformed`
failures without invoking the transport. An empty secret disables signing.
`Headers` overrides the default `Webhook-Id`, `Webhook-Type`, `Webhook-Attempt`,
`Webhook-Timestamp`, `Webhook-Signature`, content type and user agent.
Empty event IDs and types omit their respective headers.

A nil policy or negative `Attempts` allows one attempt. An explicit policy
with zero attempts retries indefinitely. A nonpositive `AttemptTimeout` adds
no deadline. Each retry uses a fresh timestamp and the same body.
The policy is read after failures and again after waiting. Set `Retry.Source`
for jitter, `Before` to skip delivery, or `Attempt` to replace HTTP.

Only HTTP 429 reads `Retry-After`, in positive integer seconds.
`RetryAfterMax` defaults to one minute for nonpositive values. A positive cap
below one second limits every valid positive value to that exact duration.
The wait is the longer of the capped delay and the backoff.

## Results

Success has an empty `Reason`. Failures use the following values.

| Reason | Value |
| --- | --- |
| `Malformed` | `malformed` |
| `Rejected` | `rejected` |
| `Unavailable` | `unavailable` |
| `Canceled` | `canceled` |
| `TLSFailure` | `tls_failure` |
| `ConnectTimeout` | `connect_timeout` |
| `Timeout` | `timeout` |
| `DNSFailure` | `dns_failure` |
| `Refused` | `refused` |
| `Unreachable` | `unreachable` |
| `Other` | `other` |

**Migration note.** `Skipped` means the host decided to stop sending this
event, for example because the recipient can no longer see it. The host
decides whether to advance its stream position. `Outcome.Last` retains the
previous failure if the host skipped a retry.

## Try locally

Set the same nonempty `HOOKPOST_SECRET` environment variable in both shells.
Start `go run ./cmd/hookpost-recv` in one and run this in the other.

```sh
printf '%s' '{"value":42}' | go run ./cmd/hookpost-send -id 42 http://localhost:8080/
```

Apache-2.0 · D-Jy
