package tui_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "mangahub/gen/catalogpb"
	"mangahub/internal/backend"
	"mangahub/internal/catalog"
	"mangahub/internal/protocol"
	"mangahub/internal/tui"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
)

func TestTUIClientsEndToEndAllFiveProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// 1. Start standalone gRPC Catalog Service
	catStore, err := catalog.OpenStore(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("catalog.OpenStore: %v", err)
	}
	defer catStore.Close()

	seedPath := filepath.Join("..", "..", "data", "manga_seed.json")
	if _, err := catStore.SeedIfEmpty(context.Background(), seedPath); err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}

	grpcLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("grpc net.Listen: %v", err)
	}
	grpcSrv := grpc.NewServer()
	pb.RegisterMangaCatalogServer(grpcSrv, catalog.NewServer(catStore))
	go func() { _ = grpcSrv.Serve(grpcLis) }()
	defer grpcSrv.Stop()

	// 2. Start Backend (HTTP + WS + TCP + UDP + gRPC Client)
	beStore, err := backend.OpenStore(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatalf("backend.OpenStore: %v", err)
	}
	defer beStore.Close()

	catClient, err := backend.NewGRPCCatalogClient(grpcLis.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewGRPCCatalogClient: %v", err)
	}
	defer catClient.Close()

	authSvc := backend.NewAuthService("tui-test-secret", 24)
	tcpHub := backend.NewTCPHub(authSvc)
	if err := tcpHub.Listen("127.0.0.1:0"); err != nil {
		t.Fatalf("tcpHub.Listen: %v", err)
	}
	defer tcpHub.Close()
	go tcpHub.Serve()

	udpHub := backend.NewUDPHub(authSvc)
	if err := udpHub.Listen("127.0.0.1:0"); err != nil {
		t.Fatalf("udpHub.Listen: %v", err)
	}
	defer udpHub.Close()
	go udpHub.Serve()

	wsHub := backend.NewWSHub(authSvc)
	defer wsHub.Close()

	beSrv := backend.NewServer(beStore, authSvc, catClient, "tui-admin-key")
	beSrv.OnProgressUpdated = tcpHub.BroadcastProgress
	beSrv.OnChapterReleased = udpHub.BroadcastNewChapter
	beSrv.WSHandler = wsHub.HandleWS

	httpSrv := httptest.NewServer(beSrv.NewRouter())
	defer httpSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws"

	// 3. TUI Client A & B under same user ("alice")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	httpA := tui.NewHTTPClient(httpSrv.URL, "tui-a")
	httpB := tui.NewHTTPClient(httpSrv.URL, "tui-b")

	aliceAuth, err := httpA.Register(ctx, "alice", "alice123")
	if err != nil {
		t.Fatalf("httpA.Register: %v", err)
	}
	if _, err := httpB.Login(ctx, "alice", "alice123"); err != nil {
		t.Fatalf("httpB.Login: %v", err)
	}

	// HTTP -> gRPC search
	search, err := httpA.SearchManga(ctx, "one piece", "")
	if err != nil || search.Total != 1 {
		t.Fatalf("SearchManga failed: total=%d err=%v", search.Total, err)
	}

	// Add to library via HTTP
	if _, err := httpA.AddToLibrary(ctx, "one-piece", "reading"); err != nil {
		t.Fatalf("AddToLibrary: %v", err)
	}

	// TCP sync: connect both A and B; A updates progress -> B receives push
	tcpBCh := make(chan protocol.TCPMessage, 4)
	tcpA := tui.NewTCPClient(tcpHub.Addr(), nil, nil)
	defer tcpA.Close()
	tcpB := tui.NewTCPClient(tcpHub.Addr(), func(m protocol.TCPMessage) { tcpBCh <- m }, nil)
	defer tcpB.Close()

	if err := tcpA.Connect(aliceAuth.Token, "tui-a"); err != nil {
		t.Fatalf("tcpA.Connect: %v", err)
	}
	if err := tcpB.Connect(httpB.Token(), "tui-b"); err != nil {
		t.Fatalf("tcpB.Connect: %v", err)
	}

	if _, err := httpA.UpdateProgress(ctx, "one-piece", "reading", 33); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}

	select {
	case evt := <-tcpBCh:
		if evt.MangaID != "one-piece" || evt.Chapter != 33 || evt.Version != 2 {
			t.Fatalf("unexpected TCP push on TUI B: %+v", evt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TCP progress push on TUI B")
	}

	// UDP chapter alert: subscribe TUI B, trigger admin release
	udpAlertCh := make(chan protocol.UDPMessage, 4)
	udpAckCh := make(chan string, 4)
	udpB, err := tui.NewUDPClient(udpHub.Addr(), func(m protocol.UDPMessage) {
		if m.Type == protocol.UDPTypeAck {
			udpAckCh <- m.Message
		}
		if m.Type == protocol.UDPTypeNewChapter {
			udpAlertCh <- m
		}
	}, nil)
	if err != nil {
		t.Fatalf("NewUDPClient: %v", err)
	}
	defer udpB.Close()

	if err := udpB.Subscribe(httpB.Token()); err != nil {
		t.Fatalf("udpB.Subscribe: %v", err)
	}
	select {
	case ack := <-udpAckCh:
		if ack != "subscribed" {
			t.Fatalf("expected subscribed ack, got %q", ack)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for UDP subscribe ack")
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, httpSrv.URL+"/api/admin/manga/one-piece/release", strings.NewReader(`{"total_chapters":1138}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Key", "tui-admin-key")
	relResp, err := http.DefaultClient.Do(req)
	if err != nil || relResp.StatusCode != http.StatusOK {
		t.Fatalf("admin release failed: err=%v resp=%v", err, relResp)
	}
	_ = relResp.Body.Close()

	select {
	case alert := <-udpAlertCh:
		if alert.MangaID != "one-piece" || alert.Chapter != 1138 {
			t.Fatalf("unexpected UDP alert: %+v", alert)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for UDP new_chapter alert on TUI B")
	}

	// WebSocket chat: TUI A & TUI B exchange message in "general"
	wsBCh := make(chan protocol.WSMessage, 8)
	wsA := tui.NewWSClient(wsURL, nil, nil)
	defer wsA.Close()
	wsB := tui.NewWSClient(wsURL, func(m protocol.WSMessage) {
		if m.Type == protocol.WSTypeChat {
			wsBCh <- m
		}
	}, nil)
	defer wsB.Close()

	if err := wsA.Connect(aliceAuth.Token); err != nil {
		t.Fatalf("wsA.Connect: %v", err)
	}
	if err := wsB.Connect(httpB.Token()); err != nil {
		t.Fatalf("wsB.Connect: %v", err)
	}
	if err := wsA.JoinRoom("general"); err != nil {
		t.Fatalf("wsA.JoinRoom: %v", err)
	}
	if err := wsB.JoinRoom("general"); err != nil {
		t.Fatalf("wsB.JoinRoom: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	if err := wsA.SendChat("general", "Hello from TUI A!"); err != nil {
		t.Fatalf("wsA.SendChat: %v", err)
	}

	select {
	case chat := <-wsBCh:
		if chat.Room != "general" || chat.Sender != "alice" || chat.Text != "Hello from TUI A!" {
			t.Fatalf("unexpected WS chat on TUI B: %+v", chat)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WebSocket chat on TUI B")
	}
}
