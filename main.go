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

func positiveInt(log *slog.Logger, key, def string) int64 {
	v, err := strconv.ParseInt(env(key, def), 10, 64)
	if err != nil || v <= 0 {
		log.Error(key + " must be a positive number of bytes")
		os.Exit(1)
	}
	return v
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	maxBytes := positiveInt(log, "MAX_UPLOAD_BYTES", "10485760")
	// the app limits files to 4 MiB; the rest is room for the multipart framing
	maxFileBytes := positiveInt(log, "MAX_FILE_UPLOAD_BYTES", "5242880")
	allowRoomFiles, err := strconv.ParseBool(env("ALLOW_ROOM_FILES", "true"))
	if err != nil {
		log.Error("ALLOW_ROOM_FILES must be true or false")
		os.Exit(1)
	}

	store, err := NewFileStore(env("DATA_DIR", "/data"))
	if err != nil {
		log.Error("init storage", "err", err)
		os.Exit(1)
	}

	srv := &Server{
		store:          store,
		maxBytes:       maxBytes,
		maxFileBytes:   maxFileBytes,
		allowRoomFiles: allowRoomFiles,
		corsOrigin:     env("CORS_ORIGIN", "*"),
		log:            log,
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
		log.Info("listening", "addr", httpServer.Addr, "max_upload_bytes", maxBytes,
			"max_file_upload_bytes", maxFileBytes, "allow_room_files", allowRoomFiles)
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
