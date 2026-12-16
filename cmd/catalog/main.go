package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	pb "mangahub/gen/catalogpb"
	"mangahub/internal/catalog"
	"mangahub/internal/config"

	"google.golang.org/grpc"
)

func main() {
	cfg := config.Load()

	store, err := catalog.OpenStore(cfg.CatalogDBPath)
	if err != nil {
		log.Fatalf("[catalog] failed to open database: %v", err)
	}
	defer store.Close()

	seedCtx, cancelSeed := context.WithTimeout(context.Background(), 5*time.Second)
	seeded, err := store.SeedIfEmpty(seedCtx, cfg.SeedFilePath)
	cancelSeed()
	if err != nil {
		log.Fatalf("[catalog] failed to seed database: %v", err)
	}
	if seeded > 0 {
		log.Printf("[catalog] seeded %d manga records from %s into %s", seeded, cfg.SeedFilePath, cfg.CatalogDBPath)
	} else {
		log.Printf("[catalog] loaded existing catalog from %s", cfg.CatalogDBPath)
	}

	lis, err := net.Listen("tcp", cfg.GRPCCatalogAddr)
	if err != nil {
		log.Fatalf("[catalog] failed to listen on %s: %v", cfg.GRPCCatalogAddr, err)
	}

	grpcServer := grpc.NewServer()
	pb.RegisterMangaCatalogServer(grpcServer, catalog.NewServer(store))

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go func() {
		<-sigCh
		log.Println("[catalog] shutting down gRPC server...")
		grpcServer.GracefulStop()
	}()

	log.Printf("[catalog] gRPC Manga Catalog Service listening on %s", cfg.GRPCCatalogAddr)
	if err := grpcServer.Serve(lis); err != nil {
		log.Fatalf("[catalog] serve error: %v", err)
	}
}
