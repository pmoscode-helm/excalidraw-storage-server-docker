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

func nonNegativeInt(log *slog.Logger, key, def string) int64 {
	v, err := strconv.ParseInt(env(key, def), 10, 64)
	if err != nil || v < 0 {
		log.Error(key + " must be 0 or a positive number")
		os.Exit(1)
	}
	return v
}

// days reads a number of days; 0 (the default) means forever.
func days(log *slog.Logger, key string) time.Duration {
	return time.Duration(nonNegativeInt(log, key, "0")) * 24 * time.Hour
}

// runCleanup deletes expired data at start and then every interval.
func runCleanup(ctx context.Context, log *slog.Logger, store *FileStore, ret Retention, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		res, err := store.Cleanup(ret, time.Now())
		if err != nil {
			log.Error("cleanup", "err", err)
		}
		if res.Scenes+res.ShareLinkFileDirs+res.Rooms+res.RoomFiles+res.TempFiles > 0 {
			log.Info("cleanup", "scenes", res.Scenes, "share_link_file_dirs", res.ShareLinkFileDirs, "rooms", res.Rooms,
				"room_files", res.RoomFiles, "temp_files", res.TempFiles,
				"freed_bytes", res.Freed, "used_bytes", res.Used)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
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

	allowRooms, err := strconv.ParseBool(env("ALLOW_ROOMS", "true"))
	if err != nil {
		log.Error("ALLOW_ROOMS must be true or false")
		os.Exit(1)
	}

	maxStorageBytes := nonNegativeInt(log, "MAX_STORAGE_BYTES", "0")
	retention := Retention{
		Scenes:    days(log, "RETENTION_DAYS"),
		RoomFiles: days(log, "ROOM_FILES_RETENTION_DAYS"),
		Rooms:     days(log, "ROOM_RETENTION_DAYS"),
	}
	cleanupInterval, err := time.ParseDuration(env("CLEANUP_INTERVAL", "1h"))
	if err != nil || cleanupInterval < time.Minute {
		log.Error("CLEANUP_INTERVAL must be a duration of at least 1m, e.g. 1h")
		os.Exit(1)
	}

	store, err := NewFileStore(env("DATA_DIR", "/data"), maxStorageBytes)
	if err != nil {
		log.Error("init storage", "err", err)
		os.Exit(1)
	}
	log.Info("storage", "used_bytes", store.Used(), "max_storage_bytes", maxStorageBytes,
		"retention", retention.Scenes, "room_files_retention", retention.RoomFiles,
		"room_retention", retention.Rooms)

	srv := &Server{
		store:          store,
		maxBytes:       maxBytes,
		maxFileBytes:   maxFileBytes,
		allowRoomFiles: allowRoomFiles,
		allowRooms:     allowRooms,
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
			"max_file_upload_bytes", maxFileBytes, "allow_room_files", allowRoomFiles, "allow_rooms", allowRooms)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server stopped", "err", err)
			os.Exit(1)
		}
	}()

	go runCleanup(ctx, log, store, retention, cleanupInterval)

	<-ctx.Done()
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown", "err", err)
	}
}
