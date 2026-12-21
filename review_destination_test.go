package hookpost_test

import (
	"net/http"
	"testing"

	"github.com/djylb/hookpost"
)

func TestReviewInvalidDestinationIsPermanent(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"", "/events", "receiver.invalid/events", "https:///events", "ftp://receiver.invalid/events"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			tr := &http.Transport{}
			defer tr.CloseIdleConnections()
			c := hookpost.Client{URL: target, Transport: tr}
			got := c.Post(t.Context(), hookpost.Event{}, 1, 0)
			if got != (hookpost.Result{Reason: hookpost.Malformed}) {
				t.Fatalf("invalid destination result = %+v, want permanent malformed", got)
			}
		})
	}
}

func BenchmarkReviewPost(b *testing.B) {
	c := hookpost.Client{URL: "https://example.org/events", Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	})}
	event := hookpost.Event{ID: "42", Type: "sample", Body: []byte(`{"message":"ready"}`)}
	b.ReportAllocs()
	for b.Loop() {
		if got := c.Post(b.Context(), event, 1, 0); !got.OK {
			b.Fatal(got)
		}
	}
}
