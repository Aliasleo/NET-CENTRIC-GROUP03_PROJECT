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

	// Start TCP Progress Sync Hub (F03)
	tcpHub := backend.NewTCPHub(authSvc)
	if err := tcpHub.Listen(cfg.TCPAddr); err != nil {
		log.Fatalf("[backend] failed to start TCP listener on %s: %v", cfg.TCPAddr, err)
	}
	defer tcpHub.Close()
	go tcpHub.Serve()

	// Start UDP Chapter Notification Hub (F04)
	udpHub := backend.NewUDPHub(authSvc)
	if err := udpHub.Listen(cfg.UDPAddr); err != nil {
		log.Fatalf("[backend] failed to start UDP listener on %s: %v", cfg.UDPAddr, err)
	}
	defer udpHub.Close()
	go udpHub.Serve()

	// Initialize WebSocket Discussion Hub (F05)
	wsHub := backend.NewWSHub(authSvc)
	defer wsHub.Close()

	// Wire HTTP server with TCP, UDP, and WebSocket hubs
	srv := backend.NewServer(store, authSvc, catalogClient, cfg.AdminAPIKey)
	srv.OnProgressUpdated = tcpHub.BroadcastProgress
	srv.OnChapterReleased = udpHub.BroadcastNewChapter
	srv.WSHandler = wsHub.HandleWS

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
		log.Println("[backend] shutting down HTTP, TCP, UDP, and WebSocket services...")
		wsHub.Close()
		_ = tcpHub.Close()
		_ = udpHub.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			log.Printf("[backend] HTTP shutdown error: %v", err)
		}
	}()

	log.Printf("[backend] HTTP/WS listening on %s | TCP on %s | UDP on %s | gRPC catalog -> %s",
		cfg.HTTPAddr, tcpHub.Addr(), udpHub.Addr(), cfg.GRPCCatalogAddr)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("[backend] HTTP serve error: %v", err)
	}
}
