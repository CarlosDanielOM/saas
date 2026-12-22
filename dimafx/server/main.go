// Command dimafx-server is the Twitch Extension backend: it verifies Twitch JWTs and Bits receipts and
// forwards viewer requests to the dimabot API. It also serves the Local Test files, the Local Test
// diagnostic and the private review sandbox. Standard library only.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	log.SetFlags(0) // Docker already stamps every line.
	cfg := loadConfig(os.Getenv)
	if problem := cfg.problem(); problem != "" {
		// Stay up (health checks pass) but loud: every extension request answers 503 until this is fixed.
		log.Printf("%s. Set the missing values and redeploy dimafx-server.", problem)
	}
	srv := &http.Server{
		Addr:              ":" + cfg.port,
		Handler:           newServer(cfg, newTransport(), time.Now),
		ReadHeaderTimeout: time.Minute,
		ReadTimeout:       5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("DimaFX server listening on %s", cfg.port)

	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-stopping.Done()
		// Docker kills the container 10 seconds after SIGTERM: let a purchase in flight get its answer first.
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Printf("DimaFX server stopped with requests still open: %v", err)
		}
	}()
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-drained
}

// newTransport carries every outgoing request: dimabot, Twitch and the Local Test files.
func newTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, rootedAddress(addr))
	}
	// The dimabot API closes idle connections after 5 seconds, and a POST that loses that race is not retried.
	transport.IdleConnTimeout = 4 * time.Second
	transport.MaxIdleConnsPerHost = 32
	return transport
}

// rootedAddress makes a Docker service name absolute ("dima-server" -> "dima-server."). When such a name is
// briefly missing (its container is being replaced), Go would go on to try it under the host's DNS search
// domains and could hand the service token to a stranger.
func rootedAddress(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || host == "localhost" || strings.ContainsAny(host, ".:") {
		return addr
	}
	return net.JoinHostPort(host+".", port)
}
