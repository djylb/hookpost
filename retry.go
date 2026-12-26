package hookpost

import (
	"context"
	"time"

	"github.com/djylb/lifecycle/backoff"
	"github.com/djylb/timeshim"
)

// Policy applies to one delivery.
type Policy struct {
	// Attempts includes the first attempt. Zero means unlimited and
	// negative values allow one attempt.
	Attempts int
	// AttemptTimeout adds a deadline only when positive.
	AttemptTimeout time.Duration
	Backoff        backoff.Config
}

// Retry configures Deliver. Its zero value makes one HTTP attempt.
type Retry struct {
	// Policy is read initially, after failures and after waits.
	Policy func() Policy
	// Source supplies jitter. Nil disables jitter.
	Source backoff.Source
	// Before may return false to skip delivery before any attempt,
	// including a retry. The attempt number starts at one.
	Before func(context.Context, Event, int) bool
	// Attempt replaces HTTP. It must respect the attempt's bounded context.
	// To delegate to HTTP, call Post on the same Client with that context
	// and timeout 0 so the attempt uses its Clock and Transport.
	Attempt func(context.Context, Event, int) Result
}

// State describes how a delivery ended.
type State string

// Delivery states. Only GivenUp denotes a final failure.
const (
	Delivered State = "delivered"
	// GivenUp follows a permanent failure or the last allowed attempt.
	GivenUp State = "given_up"
	// Skipped means Retry.Before refused an attempt. Outcome.Last keeps the
	// failure of the attempt before it.
	Skipped State = "skipped"
	// Stopped means the context ended first.
	Stopped State = "stopped"
)

// Outcome counts attempts actually made. Last is zero if none ran.
type Outcome struct {
	State    State
	Last     Result
	Attempts int
}

func (r Retry) policy() Policy {
	if r.Policy == nil {
		return Policy{Attempts: 1}
	}
	return r.Policy()
}

func (p Policy) exhausted(attempts int) bool {
	return p.Attempts != 0 && attempts >= max(1, p.Attempts)
}

// Deliver retries one event synchronously. Policy changes preserve the
// current wait and delay sequence. Before and Attempt must not mutate Body.
func (c *Client) Deliver(ctx context.Context, event Event, retry Retry) Outcome {
	send := retry.Attempt
	if send == nil {
		send = c.post
	}
	out := Outcome{State: Stopped}
	for p := retry.policy(); ctx.Err() == nil && !p.exhausted(out.Attempts); p = retry.policy() {
		n := out.Attempts + 1
		allowed := retry.Before == nil || retry.Before(ctx, event, n)
		if ctx.Err() != nil {
			return out
		}
		if !allowed {
			out.State = Skipped
			return out
		}
		out.Attempts = n
		out.Last = c.attempt(ctx, event, n, p.AttemptTimeout, send)
		if out.Last.OK {
			out.State = Delivered
			return out
		}
		if !retry.wait(ctx, timeshim.Or(c.Clock), out) {
			break
		}
	}
	if ctx.Err() == nil {
		out.State = GivenUp
	}
	return out
}

func (r Retry) wait(ctx context.Context, clock timeshim.Clock, out Outcome) bool {
	if ctx.Err() != nil {
		return false
	}
	p := r.policy()
	if !out.Last.Retry || p.exhausted(out.Attempts) {
		return false
	}
	// Delay(n) is Next with the current configuration and no reset.
	delay := max(p.Backoff.Delay(out.Attempts, r.Source), out.Last.RetryAfter)
	return timeshim.Sleep(ctx, clock, delay) == nil
}
