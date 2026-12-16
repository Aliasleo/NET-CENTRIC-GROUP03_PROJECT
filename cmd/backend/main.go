package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mangahub/internal/backend"
	"mangahub/internal/config"
)

func main() {
	cfg := config.Load()

	store, err := backend.OpenStore(cfg.BackendDBPath)
	if err != nil {
		log.Fatalf("[backend] failed to open database: %v", err)
	}
	defer store.Close()

	catalogClient, err := backend.NewGRPCCatalogClient(cfg.GRPCCatalogAddr, cfg.GRPCTimeout)
	if err != nil {
		log.Fatalf("[backend] failed to initialize gRPC catalog client: %v", err)
	}
	defer catalogClient.Close()

	authSvc := backend.NewAuthService(cfg.JWTSecret, cfg.JWTExpiryHours)
	srv := backend.NewServer(store, authSvc, catalogClient, cfg.AdminAPIKey)

	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.NewRouter(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go func() {
		<-sigCh
		log.Println("[backend] shutting down HTTP server...")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			log.Printf("[backend] HTTP shutdown error: %v", err)
		}
	}()

	log.Printf("[backend] HTTP server listening on %s (gRPC catalog -> %s)", cfg.HTTPAddr, cfg.GRPCCatalogAddr)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("[backend] HTTP serve error: %v", err)
	}
}
