package hookpost_test

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/djylb/hookpost"
	"github.com/djylb/lifecycle/backoff"
	"github.com/djylb/timeshim"
)

func deliver(ctx context.Context, c *hookpost.Client, event hookpost.Event, retry hookpost.Retry) <-chan hookpost.Outcome {
	done := make(chan hookpost.Outcome, 1)
	go func() { done <- c.Deliver(ctx, event, retry) }()
	return done
}

func limit(n int) func() hookpost.Policy {
	return func() hookpost.Policy { return hookpost.Policy{Attempts: n} }
}

func advance(t *testing.T, clock *timeshim.Fake, delay time.Duration) {
	t.Helper()
	if err := clock.WaitPending(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	next, _ := clock.Next()
	if got := next.Sub(clock.Now()); got != delay {
		t.Fatalf("delay %v, want %v", got, delay)
	}
	clock.Advance(delay)
}

func TestAttemptLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason         hookpost.Reason
		code, attempts int
	}{
		{hookpost.Rejected, 403, 1},
		{hookpost.Unavailable, 408, 3},
		{hookpost.Unavailable, 429, 3},
		{hookpost.Unavailable, 500, 3},
		{hookpost.Unavailable, 502, 3},
		{hookpost.Unavailable, 503, 3},
		{hookpost.Unavailable, 599, 3},
	} {
		clock := new(timeshim.Fake)
		c := hookpost.Client{URL: testURL, Clock: clock, Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.code, Body: http.NoBody}, nil
		})}
		done := deliver(t.Context(), &c, hookpost.Event{}, hookpost.Retry{Policy: limit(3)})
		for i := 1; i < tc.attempts; i++ {
			advance(t, clock, time.Duration(i)*time.Second)
		}
		want := hookpost.Outcome{State: hookpost.GivenUp, Attempts: tc.attempts,
			Last: hookpost.Result{Status: tc.code, Reason: tc.reason, Retry: tc.attempts > 1}}
		if got := <-done; got != want {
			t.Errorf("status %d: got %+v, want %+v", tc.code, got, want)
		}
	}
}

type midpoint struct{}

func (midpoint) Int64N(n int64) int64 { return n / 2 }

func checkDeadline(ctx context.Context, t *testing.T, clock timeshim.Clock, n int) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if n == 1 {
		if ok {
			t.Error("unexpected initial deadline")
		}
	} else if !ok || !deadline.Equal(clock.Now().Add(time.Second)) {
		t.Errorf("attempt %d: deadline %v", n, deadline)
	}
}

func TestPolicyChanges(t *testing.T) {
	t.Parallel()
	clock := new(timeshim.Fake)
	c := hookpost.Client{Clock: clock}
	var current atomic.Pointer[hookpost.Policy]
	current.Store(&hookpost.Policy{Attempts: 1})
	var reads int
	retry := hookpost.Retry{
		Policy: func() hookpost.Policy { reads++; return *current.Load() },
		Source: midpoint{},
		Attempt: func(ctx context.Context, _ hookpost.Event, n int) hookpost.Result {
			checkDeadline(ctx, t, clock, n)
			if n == 1 {
				// The first failure must consult the updated attempts limit and backoff.
				current.Store(&hookpost.Policy{Backoff: backoff.Config{Initial: 20 * time.Second, Jitter: 0.5, Below: true}})
			}
			if n == 3 {
				return hookpost.Result{OK: true}
			}
			return hookpost.Result{Retry: true, RetryAfter: time.Second}
		},
	}
	done := deliver(t.Context(), &c, hookpost.Event{}, retry)
	if err := clock.WaitPending(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	current.Store(&hookpost.Policy{Attempts: 3, AttemptTimeout: time.Second,
		Backoff: backoff.Config{Initial: 10 * time.Second, Max: 30 * time.Second, Factor: 4}})
	advance(t, clock, 15*time.Second)
	if err := clock.WaitDeadline(t.Context(), clock.Now().Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	advance(t, clock, 30*time.Second)
	if got := <-done; got.State != hookpost.Delivered || got.Attempts != 3 || reads != 5 || clock.Pending() != 0 {
		t.Fatalf("got %+v, policy reads %d, timers %d", got, reads, clock.Pending())
	}
}

func TestStopDuringWait(t *testing.T) {
	t.Parallel()
	for _, state := range []hookpost.State{hookpost.Stopped, hookpost.GivenUp, hookpost.Skipped} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			clock := new(timeshim.Fake)
			c := hookpost.Client{Clock: clock}
			var attempts atomic.Int32
			var hooks []int
			last := hookpost.Result{Retry: true, Reason: hookpost.Other}
			retry := hookpost.Retry{
				Policy: func() hookpost.Policy { return hookpost.Policy{Attempts: int(attempts.Load())} },
				Before: func(_ context.Context, _ hookpost.Event, n int) bool {
					hooks = append(hooks, n)
					return n == 1
				},
				Attempt: func(context.Context, hookpost.Event, int) hookpost.Result { return last },
			}
			done := deliver(ctx, &c, hookpost.Event{}, retry)
			if err := clock.WaitPending(t.Context(), 1); err != nil {
				t.Fatal(err)
			}
			wantHooks := []int{1}
			switch state {
			case hookpost.Stopped:
				cancel()
			case hookpost.GivenUp:
				attempts.Store(1)
				clock.Advance(time.Second)
			case hookpost.Skipped:
				wantHooks = append(wantHooks, 2)
				clock.Advance(time.Second)
			default:
				t.Fatal("unexpected state")
			}
			want := hookpost.Outcome{State: state, Attempts: 1, Last: last}
			if got := <-done; got != want || !slices.Equal(hooks, wantHooks) || clock.Pending() != 0 {
				t.Fatalf("got %+v, hooks=%v timers=%d", got, hooks, clock.Pending())
			}
		})
	}
}

func TestBeforeAndOverride(t *testing.T) {
	t.Parallel()
	c := hookpost.Client{}
	event := hookpost.Event{ID: "42", Body: []byte("body")}
	retry := hookpost.Retry{
		Policy: limit(0),
		Before: func(context.Context, hookpost.Event, int) bool { return false },
		Attempt: func(_ context.Context, e hookpost.Event, n int) hookpost.Result {
			if e.ID != event.ID || string(e.Body) != "body" || n != 1 {
				t.Fatalf("attempt %d: %+v", n, e)
			}
			return hookpost.Result{Reason: hookpost.Rejected}
		},
	}
	if got := c.Deliver(t.Context(), event, retry); got != (hookpost.Outcome{State: hookpost.Skipped}) {
		t.Fatalf("skip: %+v", got)
	}
	retry.Before = nil
	if got := c.Deliver(t.Context(), event, retry); got.State != hookpost.GivenUp || got.Attempts != 1 || got.Last.Reason != hookpost.Rejected {
		t.Fatalf("refusal: %+v", got)
	}
}

func TestDefaultRetry(t *testing.T) {
	t.Parallel()
	var calls int
	c := hookpost.Client{URL: testURL, Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
	})}
	out := c.Deliver(t.Context(), hookpost.Event{}, hookpost.Retry{})
	if calls != 1 || out.Attempts != 1 || out.State != hookpost.GivenUp || !out.Last.Retry {
		t.Fatalf("got %+v, calls=%d", out, calls)
	}
}

func TestCancelBeforeAttempt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	retry := hookpost.Retry{
		Before: func(context.Context, hookpost.Event, int) bool {
			cancel()
			return true
		},
	}
	c := hookpost.Client{}
	if out := c.Deliver(ctx, hookpost.Event{}, retry); out != (hookpost.Outcome{State: hookpost.Stopped}) {
		t.Fatalf("got %+v", out)
	}
}

func TestNegativeAttempts(t *testing.T) {
	t.Parallel()
	clock := new(timeshim.Fake)
	c := hookpost.Client{Clock: clock}
	last := hookpost.Result{Reason: hookpost.Unavailable, Retry: true}
	retry := hookpost.Retry{
		Policy:  limit(-1),
		Attempt: func(context.Context, hookpost.Event, int) hookpost.Result { return last },
	}
	want := hookpost.Outcome{State: hookpost.GivenUp, Attempts: 1, Last: last}
	if got := c.Deliver(t.Context(), hookpost.Event{}, retry); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestNegativeAttemptTimeout(t *testing.T) {
	t.Parallel()
	clock := new(timeshim.Fake)
	c := hookpost.Client{Clock: clock}
	retry := once(-time.Second)
	retry.Attempt = func(ctx context.Context, _ hookpost.Event, _ int) hookpost.Result {
		clock.Advance(time.Hour)
		if _, ok := ctx.Deadline(); ok || ctx.Err() != nil {
			t.Error("negative attempt timeout added a deadline")
		}
		return hookpost.Result{OK: true}
	}
	if got := c.Deliver(t.Context(), hookpost.Event{}, retry); got.State != hookpost.Delivered {
		t.Fatalf("got %+v", got)
	}
}

func TestPermanentFailureDoesNotWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		clock := new(timeshim.Fake)
		c := hookpost.Client{URL: testURL, Clock: clock, Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
		})}
		done := deliver(ctx, &c, hookpost.Event{}, hookpost.Retry{Policy: limit(0)})
		synctest.Wait()
		select {
		case got := <-done:
			want := hookpost.Outcome{State: hookpost.GivenUp, Attempts: 1,
				Last: hookpost.Result{Status: http.StatusNotFound, Reason: hookpost.Rejected}}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		default:
			t.Fatalf("permanent failure blocked with %d timers", clock.Pending())
		}
	})
}
