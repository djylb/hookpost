// Command hookpost-recv prints verified webhook bodies on a loopback server.
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/djylb/hookpost"
)

func main() {
	const defaultSkew = 5 * time.Minute
	const defaultSize = 1 << 20
	port := flag.String("port", "8080", "local port")
	skew := flag.Duration("skew", defaultSkew, "allowed timestamp skew")
	size := flag.Int64("max-body", defaultSize, "maximum body in bytes")
	flag.Parse()
	secret := os.Getenv("HOOKPOST_SECRET")
	if secret == "" || *skew < 0 || *size < 0 {
		log.Fatal("set HOOKPOST_SECRET and use nonnegative skew and body size")
	}
	mux := http.NewServeMux()
	mux.Handle("POST /", receiver([]byte(secret), *skew, *size))
	const timeout = 10 * time.Second
	srv := &http.Server{Addr: net.JoinHostPort("localhost", *port), Handler: mux,
		ReadHeaderTimeout: timeout, ReadTimeout: timeout, WriteTimeout: timeout}
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", srv.Addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s", ln.Addr())
	log.Fatal(srv.Serve(ln))
}

func receiver(secret []byte, skew time.Duration, size int64) http.HandlerFunc {
	headers := hookpost.Headers{}.WithDefaults()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, size))
		if err != nil {
			http.Error(w, "cannot read body", http.StatusBadRequest)
			return
		}
		ts, err := strconv.ParseInt(r.Header.Get(headers.Timestamp), 10, 64)
		if err != nil || !hookpost.Verify(secret, ts, body, r.Header.Get(headers.Signature), time.Now(), skew) {
			http.Error(w, "invalid signature or timestamp", http.StatusUnauthorized)
			return
		}
		if _, err := os.Stdout.Write(append(body, '\n')); err != nil {
			http.Error(w, "cannot print body", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
