// Command dima-growth is a private, first-party, metadata-only product
// analytics engine: producers POST pseudonymous events, operators read
// aggregate summaries. It stores no raw IDs, URLs or free text.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const shutdownTimeout = 15 * time.Second

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("dima-growth stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}
	pcfg, err := poolConfig(cfg.DatabaseURL)
	if err != nil {
		return err
	}
	if err := configureTrust(pcfg, cfg.PGCert); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store := &pgStore{}
	srv := newServer(cfg, store)
	httpSrv := &http.Server{
		Handler:           srv.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpSrv.Serve(ln) }()
	slog.Info("listening", "addr", listenAddr)

	// /health answers 503 until the schema is in place.
	if err := store.connect(ctx, pcfg, startupTimeout); err != nil {
		shutdown(httpSrv)
		return err
	}
	srv.setWrap(wrapHandler(store.pool.Load()))
	slog.Info("database ready")

	var wg sync.WaitGroup
	wg.Go(func() { store.cleanupLoop(ctx) })

	select {
	case <-ctx.Done():
		slog.Info("shutting down")
		err = nil
	case err = <-serveErr:
		stop()
	}
	shutdown(httpSrv)
	wg.Wait()
	store.close()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func shutdown(s *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		_ = s.Close()
	}
}
