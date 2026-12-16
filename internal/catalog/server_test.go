package catalog_test

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	pb "mangahub/gen/catalogpb"
	"mangahub/internal/catalog"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func startTestCatalog(t *testing.T, dbPath string, opts ...grpc.ServerOption) (pb.MangaCatalogClient, func()) {
	t.Helper()

	store, err := catalog.OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	seedPath := filepath.Join("..", "..", "data", "manga_seed.json")
	if _, err := store.SeedIfEmpty(context.Background(), seedPath); err != nil {
		_ = store.Close()
		t.Fatalf("SeedIfEmpty: %v", err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = store.Close()
		t.Fatalf("net.Listen: %v", err)
	}

	srv := grpc.NewServer(opts...)
	pb.RegisterMangaCatalogServer(srv, catalog.NewServer(store))
	go func() { _ = srv.Serve(lis) }()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		srv.Stop()
		_ = store.Close()
		t.Fatalf("grpc.NewClient: %v", err)
	}

	cleanup := func() {
		_ = conn.Close()
		srv.Stop()
		_ = store.Close()
	}
	return pb.NewMangaCatalogClient(conn), cleanup
}

func TestSeedIdempotentAndSearch(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	client, cleanup := startTestCatalog(t, dbPath)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Empty query returns all 30 seeded manga
	allResp, err := client.SearchManga(ctx, &pb.SearchMangaRequest{})
	if err != nil {
		t.Fatalf("SearchManga(all): %v", err)
	}
	if allResp.GetTotal() != 30 {
		t.Fatalf("expected 30 seeded manga, got %d", allResp.GetTotal())
	}

	// Search by title
	opResp, err := client.SearchManga(ctx, &pb.SearchMangaRequest{Query: "one piece"})
	if err != nil {
		t.Fatalf("SearchManga(one piece): %v", err)
	}
	if opResp.GetTotal() != 1 || opResp.GetManga()[0].GetId() != "one-piece" {
		t.Fatalf("expected 1 match for one-piece, got total=%d", opResp.GetTotal())
	}

	// Filter by genre
	sportsResp, err := client.SearchManga(ctx, &pb.SearchMangaRequest{Genre: "Sports"})
	if err != nil {
		t.Fatalf("SearchManga(genre=Sports): %v", err)
	}
	if sportsResp.GetTotal() < 3 {
		t.Fatalf("expected at least 3 Sports manga, got %d", sportsResp.GetTotal())
	}

	// No-result query
	emptyResp, err := client.SearchManga(ctx, &pb.SearchMangaRequest{Query: "no-such-manga-xyz"})
	if err != nil {
		t.Fatalf("SearchManga(empty): %v", err)
	}
	if emptyResp.GetTotal() != 0 {
		t.Fatalf("expected 0 matches, got %d", emptyResp.GetTotal())
	}
}

func TestGetMangaNormalAndErrors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	client, cleanup := startTestCatalog(t, dbPath)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	got, err := client.GetManga(ctx, &pb.GetMangaRequest{Id: "one-piece"})
	if err != nil {
		t.Fatalf("GetManga(one-piece): %v", err)
	}
	if got.GetManga().GetTitle() != "One Piece" || got.GetManga().GetTotalChapters() != 1134 {
		t.Fatalf("unexpected manga payload: %+v", got.GetManga())
	}

	if _, err := client.GetManga(ctx, &pb.GetMangaRequest{Id: "   "}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", status.Code(err))
	}

	if _, err := client.GetManga(ctx, &pb.GetMangaRequest{Id: "does-not-exist"}); status.Code(err) != codes.NotFound {
		t.Fatalf("expected NotFound, got %v", status.Code(err))
	}
}

func TestUpdateChaptersPersistenceAndValidation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")

	// Session 1: validation errors + valid chapter update
	client1, cleanup1 := startTestCatalog(t, dbPath)
	ctx1, cancel1 := context.WithTimeout(context.Background(), 2*time.Second)

	if _, err := client1.UpdateChapters(ctx1, &pb.UpdateChaptersRequest{Id: "", TotalChapters: 10}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for blank id, got %v", status.Code(err))
	}
	if _, err := client1.UpdateChapters(ctx1, &pb.UpdateChaptersRequest{Id: "one-piece", TotalChapters: 0}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for chapters=0, got %v", status.Code(err))
	}
	if _, err := client1.UpdateChapters(ctx1, &pb.UpdateChaptersRequest{Id: "one-piece", TotalChapters: -5}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for negative chapters, got %v", status.Code(err))
	}
	if _, err := client1.UpdateChapters(ctx1, &pb.UpdateChaptersRequest{Id: "missing-id", TotalChapters: 50}); status.Code(err) != codes.NotFound {
		t.Fatalf("expected NotFound for missing id, got %v", status.Code(err))
	}

	upd, err := client1.UpdateChapters(ctx1, &pb.UpdateChaptersRequest{Id: "one-piece", TotalChapters: 1140})
	if err != nil {
		t.Fatalf("UpdateChapters valid: %v", err)
	}
	if upd.GetManga().GetTotalChapters() != 1140 {
		t.Fatalf("expected 1140 chapters, got %d", upd.GetManga().GetTotalChapters())
	}
	cancel1()
	cleanup1()

	// Session 2: reopen same SQLite file to verify persistence & idempotent seeding
	client2, cleanup2 := startTestCatalog(t, dbPath)
	defer cleanup2()

	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()

	after, err := client2.GetManga(ctx2, &pb.GetMangaRequest{Id: "one-piece"})
	if err != nil {
		t.Fatalf("GetManga after restart: %v", err)
	}
	if after.GetManga().GetTotalChapters() != 1140 {
		t.Fatalf("expected persisted 1140 chapters after restart, got %d", after.GetManga().GetTotalChapters())
	}
}

func TestStoppedServerReturnsUnavailable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	client, cleanup := startTestCatalog(t, dbPath)

	// Stop server before invoking RPC
	cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	_, err := client.GetManga(ctx, &pb.GetMangaRequest{Id: "one-piece"})
	code := status.Code(err)
	if code != codes.Unavailable && code != codes.Canceled {
		t.Fatalf("expected Unavailable/Canceled when catalog service is stopped, got %v (err=%v)", code, err)
	}
}

func TestDeadlineExceeded(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	slowInterceptor := grpc.UnaryInterceptor(func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		select {
		case <-time.After(150 * time.Millisecond):
			return handler(ctx, req)
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	})

	client, cleanup := startTestCatalog(t, dbPath, slowInterceptor)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	_, err := client.GetManga(ctx, &pb.GetMangaRequest{Id: "one-piece"})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("expected DeadlineExceeded, got %v (err=%v)", status.Code(err), err)
	}
}
