package backend_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	pb "mangahub/gen/catalogpb"
	"mangahub/internal/backend"
	"mangahub/internal/catalog"
	"mangahub/internal/protocol"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
)

type testEnv struct {
	router      *gin.Engine
	server      *backend.Server
	stopCatalog func()
	cleanup     func()
}

func setupTestEnv(t *testing.T, backendDBPath string) *testEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	// Start real standalone gRPC Catalog Service on an ephemeral localhost port
	catDBPath := filepath.Join(t.TempDir(), "catalog.db")
	catStore, err := catalog.OpenStore(catDBPath)
	if err != nil {
		t.Fatalf("catalog.OpenStore: %v", err)
	}
	seedPath := filepath.Join("..", "..", "data", "manga_seed.json")
	if _, err := catStore.SeedIfEmpty(context.Background(), seedPath); err != nil {
		_ = catStore.Close()
		t.Fatalf("catalog.SeedIfEmpty: %v", err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = catStore.Close()
		t.Fatalf("net.Listen: %v", err)
	}
	grpcSrv := grpc.NewServer()
	pb.RegisterMangaCatalogServer(grpcSrv, catalog.NewServer(catStore))
	go func() { _ = grpcSrv.Serve(lis) }()

	stoppedCatalog := false
	stopCatalog := func() {
		if !stoppedCatalog {
			stoppedCatalog = true
			grpcSrv.Stop()
			_ = catStore.Close()
		}
	}

	// Open Backend SQLite store & connect gRPC client with bounded timeout
	beStore, err := backend.OpenStore(backendDBPath)
	if err != nil {
		stopCatalog()
		t.Fatalf("backend.OpenStore: %v", err)
	}
	catClient, err := backend.NewGRPCCatalogClient(lis.Addr().String(), 1*time.Second)
	if err != nil {
		_ = beStore.Close()
		stopCatalog()
		t.Fatalf("NewGRPCCatalogClient: %v", err)
	}

	authSvc := backend.NewAuthService("test-jwt-secret", 24)
	srv := backend.NewServer(beStore, authSvc, catClient, "test-admin-key")

	cleanup := func() {
		_ = catClient.Close()
		_ = beStore.Close()
		stopCatalog()
	}

	return &testEnv{
		router:      srv.NewRouter(),
		server:      srv,
		stopCatalog: stopCatalog,
		cleanup:     cleanup,
	}
}

func doJSON(t *testing.T, router http.Handler, method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode request: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestAuthRegisterLoginAndPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "backend.db")

	// Session 1: register, duplicate conflict, wrong password, valid login
	env1 := setupTestEnv(t, dbPath)

	rec := doJSON(t, env1.router, http.MethodPost, "/api/auth/register", protocol.AuthRequest{
		Username: "alice",
		Password: "password123",
	}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Duplicate username -> 409 Conflict
	dup := doJSON(t, env1.router, http.MethodPost, "/api/auth/register", protocol.AuthRequest{
		Username: "alice",
		Password: "password123",
	}, nil)
	if dup.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict, got %d", dup.Code)
	}

	// Wrong password -> 401 Unauthorized
	badLogin := doJSON(t, env1.router, http.MethodPost, "/api/auth/login", protocol.AuthRequest{
		Username: "alice",
		Password: "wrong-password",
	}, nil)
	if badLogin.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", badLogin.Code)
	}

	env1.cleanup()

	// Session 2: reopen same backend.db and verify alice still logs in
	env2 := setupTestEnv(t, dbPath)
	defer env2.cleanup()

	okLogin := doJSON(t, env2.router, http.MethodPost, "/api/auth/login", protocol.AuthRequest{
		Username: "alice",
		Password: "password123",
	}, nil)
	if okLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 OK after restart, got %d (%s)", okLogin.Code, okLogin.Body.String())
	}
	var authResp protocol.AuthResponse
	if err := json.Unmarshal(okLogin.Body.Bytes(), &authResp); err != nil {
		t.Fatalf("unmarshal login response: %v", err)
	}
	if authResp.Token == "" || authResp.Username != "alice" {
		t.Fatalf("unexpected auth response: %+v", authResp)
	}
}

func TestMangaDiscoveryThroughGRPCAndUnavailable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "backend.db")
	env := setupTestEnv(t, dbPath)
	defer env.cleanup()

	// Search by title
	rec := doJSON(t, env.router, http.MethodGet, "/api/manga?q=one+piece", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d (%s)", rec.Code, rec.Body.String())
	}
	var searchResp protocol.MangaSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &searchResp); err != nil {
		t.Fatalf("unmarshal search: %v", err)
	}
	if searchResp.Total != 1 || searchResp.Manga[0].ID != "one-piece" {
		t.Fatalf("unexpected search result: %+v", searchResp)
	}

	// Valid detail & unknown detail (404)
	det := doJSON(t, env.router, http.MethodGet, "/api/manga/one-piece", nil, nil)
	if det.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", det.Code)
	}
	notFound := doJSON(t, env.router, http.MethodGet, "/api/manga/nonexistent-manga", nil, nil)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("expected 404 NotFound, got %d", notFound.Code)
	}

	// Stop gRPC Catalog Service -> controlled 503 Service Unavailable
	env.stopCatalog()
	down := doJSON(t, env.router, http.MethodGet, "/api/manga?q=one", nil, nil)
	if down.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 Service Unavailable when catalog stops, got %d (%s)", down.Code, down.Body.String())
	}
}

func TestPersonalLibraryProgressAndUserIsolation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "backend.db")
	env := setupTestEnv(t, dbPath)
	defer env.cleanup()

	var hookUserID int64
	var hookEntry protocol.LibraryEntryDTO
	env.server.OnProgressUpdated = func(userID int64, _ string, entry protocol.LibraryEntryDTO) {
		hookUserID = userID
		hookEntry = entry
	}

	// Unauthenticated request -> 401
	unauth := doJSON(t, env.router, http.MethodGet, "/api/library", nil, nil)
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", unauth.Code)
	}

	// Register Alice & Bob
	register := func(username string) protocol.AuthResponse {
		r := doJSON(t, env.router, http.MethodPost, "/api/auth/register", protocol.AuthRequest{
			Username: username,
			Password: "password123",
		}, nil)
		if r.Code != http.StatusCreated {
			t.Fatalf("register %s failed: %d", username, r.Code)
		}
		var out protocol.AuthResponse
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		return out
	}
	alice := register("alice")
	bob := register("bob")
	aliceHdr := map[string]string{"Authorization": "Bearer " + alice.Token}
	bobHdr := map[string]string{"Authorization": "Bearer " + bob.Token}

	// Alice adds one-piece -> 201
	add := doJSON(t, env.router, http.MethodPost, "/api/library", protocol.AddLibraryRequest{
		MangaID: "one-piece",
	}, aliceHdr)
	if add.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d (%s)", add.Code, add.Body.String())
	}

	// Duplicate add -> 409
	dupAdd := doJSON(t, env.router, http.MethodPost, "/api/library", protocol.AddLibraryRequest{
		MangaID: "one-piece",
	}, aliceHdr)
	if dupAdd.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict, got %d", dupAdd.Code)
	}

	// Invalid chapter > total_chapters -> 400
	tooHigh := doJSON(t, env.router, http.MethodPut, "/api/library/one-piece/progress", protocol.UpdateProgressRequest{
		Status:         "reading",
		CurrentChapter: 99999,
	}, aliceHdr)
	if tooHigh.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for chapter > total_chapters, got %d", tooHigh.Code)
	}

	// Valid progress update -> 200, version increments 1 -> 2, hook fires
	upd := doJSON(t, env.router, http.MethodPut, "/api/library/one-piece/progress", protocol.UpdateProgressRequest{
		Status:         "reading",
		CurrentChapter: 25,
	}, aliceHdr)
	if upd.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d (%s)", upd.Code, upd.Body.String())
	}
	var updatedDTO protocol.LibraryEntryDTO
	_ = json.Unmarshal(upd.Body.Bytes(), &updatedDTO)
	if updatedDTO.CurrentChapter != 25 || updatedDTO.Version != 2 || updatedDTO.Status != "reading" {
		t.Fatalf("unexpected updated entry: %+v", updatedDTO)
	}
	if hookUserID != alice.UserID || hookEntry.CurrentChapter != 25 || hookEntry.Version != 2 {
		t.Fatalf("expected OnProgressUpdated hook for alice ch=25 v=2, got uid=%d entry=%+v", hookUserID, hookEntry)
	}

	// Cross-user isolation: Bob's library must be empty & Bob cannot update Alice's entry
	bobList := doJSON(t, env.router, http.MethodGet, "/api/library", nil, bobHdr)
	var bobEntries []protocol.LibraryEntryDTO
	_ = json.Unmarshal(bobList.Body.Bytes(), &bobEntries)
	if len(bobEntries) != 0 {
		t.Fatalf("expected Bob library to be empty, got %d entries", len(bobEntries))
	}

	bobEdit := doJSON(t, env.router, http.MethodPut, "/api/library/one-piece/progress", protocol.UpdateProgressRequest{
		Status:         "completed",
		CurrentChapter: 100,
	}, bobHdr)
	if bobEdit.Code != http.StatusNotFound {
		t.Fatalf("expected 404 NotFound when Bob updates Alice's library item, got %d", bobEdit.Code)
	}
}

func TestAdminReleaseThroughGRPC(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "backend.db")
	env := setupTestEnv(t, dbPath)
	defer env.cleanup()

	var released protocol.MangaDTO
	env.server.OnChapterReleased = func(m protocol.MangaDTO) {
		released = m
	}

	// Missing key -> 401; wrong key -> 403
	noKey := doJSON(t, env.router, http.MethodPost, "/api/admin/manga/one-piece/release", protocol.ReleaseChapterRequest{TotalChapters: 1135}, nil)
	if noKey.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", noKey.Code)
	}
	badKey := doJSON(t, env.router, http.MethodPost, "/api/admin/manga/one-piece/release", protocol.ReleaseChapterRequest{TotalChapters: 1135}, map[string]string{"X-Admin-Key": "wrong"})
	if badKey.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden, got %d", badKey.Code)
	}

	// Valid release -> updates Catalog via gRPC and triggers hook
	ok := doJSON(t, env.router, http.MethodPost, "/api/admin/manga/one-piece/release", protocol.ReleaseChapterRequest{TotalChapters: 1135}, map[string]string{"X-Admin-Key": "test-admin-key"})
	if ok.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d (%s)", ok.Code, ok.Body.String())
	}
	if released.ID != "one-piece" || released.TotalChapters != 1135 {
		t.Fatalf("expected release hook for one-piece ch=1135, got %+v", released)
	}
}
