// Command hookpost-send signs and delivers standard input as one webhook.
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/djylb/hookpost"
)

func main() {
	const defaultTimeout = 10 * time.Second
	id := flag.String("id", "", "event ID")
	kind := flag.String("type", "", "event type")
	attempts := flag.Int("attempts", 1, "total attempts (0 for unlimited)")
	timeout := flag.Duration("timeout", defaultTimeout, "timeout per attempt (0 for none)")
	content := flag.String("content-type", "application/json", "body media type")
	flag.Parse()
	secret := os.Getenv("HOOKPOST_SECRET")
	if flag.NArg() != 1 || secret == "" || *attempts < 0 || *timeout < 0 {
		log.Fatal("set HOOKPOST_SECRET and run hookpost-send [flags] URL with nonnegative attempts and timeout")
	}
	body, err := io.ReadAll(os.Stdin)
	if err != nil {
		log.Fatal(err)
	}
	tr := &http.Transport{ForceAttemptHTTP2: true}
	hookpost.BindDialer(tr, new(net.Dialer).DialContext)
	client := hookpost.Client{
		URL: flag.Arg(0), Secret: []byte(secret), Transport: tr,
		Headers: hookpost.Headers{ContentType: *content},
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	out := client.Deliver(ctx, hookpost.Event{ID: *id, Type: *kind, Body: body}, hookpost.Retry{
		Policy: func() hookpost.Policy {
			return hookpost.Policy{Attempts: *attempts, AttemptTimeout: *timeout}
		},
	})
	stop()
	tr.CloseIdleConnections()
	log.Printf("%s attempts=%d status=%d reason=%s", out.State, out.Attempts, out.Last.Status, out.Last.Reason)
	if out.State != hookpost.Delivered {
		os.Exit(1)
	}
}
