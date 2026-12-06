package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	maxBytes, err := strconv.ParseInt(env("MAX_UPLOAD_BYTES", "10485760"), 10, 64)
	if err != nil || maxBytes <= 0 {
		log.Error("MAX_UPLOAD_BYTES must be a positive number of bytes")
		os.Exit(1)
	}

	store, err := NewFileStore(env("DATA_DIR", "/data"))
	if err != nil {
		log.Error("init storage", "err", err)
		os.Exit(1)
	}

	srv := &Server{
		store:      store,
		maxBytes:   maxBytes,
		corsOrigin: env("CORS_ORIGIN", "*"),
		log:        log,
	}

	httpServer := &http.Server{
		Addr:              ":" + env("PORT", "8080"),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info("listening", "addr", httpServer.Addr, "max_upload_bytes", maxBytes)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server stopped", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown", "err", err)
	}
}
