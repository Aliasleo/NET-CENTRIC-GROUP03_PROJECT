package backend_test

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangahub/internal/backend"
	"mangahub/internal/protocol"

	"github.com/gorilla/websocket"
)

func registerTestUser(t *testing.T, router http.Handler, username string) protocol.AuthResponse {
	t.Helper()
	rec := doJSON(t, router, http.MethodPost, "/api/auth/register", protocol.AuthRequest{
		Username: username,
		Password: "password123",
	}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %s failed: status=%d body=%s", username, rec.Code, rec.Body.String())
	}
	var resp protocol.AuthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal register %s: %v", username, err)
	}
	return resp
}

func dialAndAuthTCP(t *testing.T, addr, token, sessionID string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial tcp: %v", err)
	}
	line, _ := json.Marshal(protocol.TCPMessage{
		Type:      protocol.TCPTypeAuth,
		Token:     token,
		SessionID: sessionID,
	})
	line = append(line, '\n')
	if _, err := conn.Write(line); err != nil {
		_ = conn.Close()
		t.Fatalf("write tcp auth: %v", err)
	}

	reader := bufio.NewReader(conn)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	raw, err := reader.ReadBytes('\n')
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read tcp auth_ok: %v", err)
	}
	var ack protocol.TCPMessage
	if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != protocol.TCPTypeAuthOK {
		_ = conn.Close()
		t.Fatalf("expected auth_ok, got %q (err=%v)", string(raw), err)
	}
	return conn, reader
}

func TestTCPProgressSyncSameUserAndIsolation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "backend.db")
	env := setupTestEnv(t, dbPath)
	defer env.cleanup()

	authSvc := backend.NewAuthService("test-jwt-secret", 24)
	tcpHub := backend.NewTCPHub(authSvc)
	if err := tcpHub.Listen("127.0.0.1:0"); err != nil {
		t.Fatalf("tcpHub.Listen: %v", err)
	}
	defer tcpHub.Close()
	go tcpHub.Serve()

	env.server.OnProgressUpdated = tcpHub.BroadcastProgress
	router := env.server.NewRouter()

	alice := registerTestUser(t, router, "alice")
	charlie := registerTestUser(t, router, "charlie")

	// Reject unauthenticated TCP client
	badConn, err := net.DialTimeout("tcp", tcpHub.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial bad tcp: %v", err)
	}
	_, _ = badConn.Write([]byte(`{"type":"auth","token":"invalid-token"}` + "\n"))
	_ = badConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	badResp, _ := bufio.NewReader(badConn).ReadString('\n')
	_ = badConn.Close()
	if !strings.Contains(badResp, protocol.TCPTypeAuthError) {
		t.Fatalf("expected auth_error for invalid TCP token, got %q", badResp)
	}

	// Connect Alice session A, Alice session B, and Charlie session C
	connA, readerA := dialAndAuthTCP(t, tcpHub.Addr(), alice.Token, "sess-a")
	defer connA.Close()
	connB, readerB := dialAndAuthTCP(t, tcpHub.Addr(), alice.Token, "sess-b")
	defer connB.Close()
	connC, readerC := dialAndAuthTCP(t, tcpHub.Addr(), charlie.Token, "sess-c")
	defer connC.Close()

	// Alice adds one-piece & updates progress from session A
	aliceHdr := map[string]string{
		"Authorization": "Bearer " + alice.Token,
		"X-Session-ID":  "sess-a",
	}
	addRec := doJSON(t, router, http.MethodPost, "/api/library", protocol.AddLibraryRequest{MangaID: "one-piece"}, aliceHdr)
	if addRec.Code != http.StatusCreated {
		t.Fatalf("add library failed: %d %s", addRec.Code, addRec.Body.String())
	}

	updRec := doJSON(t, router, http.MethodPut, "/api/library/one-piece/progress", protocol.UpdateProgressRequest{
		Status:         "reading",
		CurrentChapter: 42,
	}, aliceHdr)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update progress failed: %d %s", updRec.Code, updRec.Body.String())
	}

	// Session B (same user) must receive progress_updated without polling
	_ = connB.SetReadDeadline(time.Now().Add(2 * time.Second))
	lineB, err := readerB.ReadBytes('\n')
	if err != nil {
		t.Fatalf("session B did not receive TCP progress update: %v", err)
	}
	var evt protocol.TCPMessage
	if err := json.Unmarshal(lineB, &evt); err != nil {
		t.Fatalf("unmarshal session B frame: %v", err)
	}
	if evt.Type != protocol.TCPTypeProgressUpdated || evt.MangaID != "one-piece" || evt.Chapter != 42 || evt.Version != 2 {
		t.Fatalf("unexpected TCP event on session B: %+v", evt)
	}

	// Originating session A must NOT receive duplicate echo
	_ = connA.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if extra, err := readerA.ReadBytes('\n'); err == nil {
		t.Fatalf("session A should not receive its own update echo, got %q", string(extra))
	}

	// Different user Charlie (session C) must NOT receive Alice's private event
	_ = connC.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if leak, err := readerC.ReadBytes('\n'); err == nil {
		t.Fatalf("charlie leaked alice's TCP progress event: %q", string(leak))
	}
}

func TestUDPChapterReleaseAndUnreachableReceiver(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "backend.db")
	env := setupTestEnv(t, dbPath)
	defer env.cleanup()

	authSvc := backend.NewAuthService("test-jwt-secret", 24)
	udpHub := backend.NewUDPHub(authSvc)
	if err := udpHub.Listen("127.0.0.1:0"); err != nil {
		t.Fatalf("udpHub.Listen: %v", err)
	}
	defer udpHub.Close()
	go udpHub.Serve()

	env.server.OnChapterReleased = udpHub.BroadcastNewChapter
	router := env.server.NewRouter()

	alice := registerTestUser(t, router, "alice")
	bob := registerTestUser(t, router, "bob")

	serverAddr, err := net.ResolveUDPAddr("udp", udpHub.Addr())
	if err != nil {
		t.Fatalf("ResolveUDPAddr: %v", err)
	}

	subscribeUDP := func(token string) *net.UDPConn {
		c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		req, _ := json.Marshal(protocol.UDPMessage{Type: protocol.UDPTypeSubscribe, Token: token})
		if _, err := c.WriteToUDP(req, serverAddr); err != nil {
			_ = c.Close()
			t.Fatalf("WriteToUDP subscribe: %v", err)
		}
		buf := make([]byte, 1024)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			_ = c.Close()
			t.Fatalf("read subscribe ack: %v", err)
		}
		var ack protocol.UDPMessage
		if err := json.Unmarshal(buf[:n], &ack); err != nil || ack.Message != "subscribed" {
			_ = c.Close()
			t.Fatalf("expected subscribed ack, got %q", string(buf[:n]))
		}
		return c
	}

	// Subscribed clients: Alice, Bob, and one closed receiver (to prove server resilience)
	subAlice := subscribeUDP(alice.Token)
	defer subAlice.Close()
	subBob := subscribeUDP(bob.Token)
	defer subBob.Close()
	closedSub := subscribeUDP(alice.Token)
	_ = closedSub.Close()

	// Unsubscribed UDP client
	unsub, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP unsub: %v", err)
	}
	defer unsub.Close()

	// Trigger chapter release via admin HTTP endpoint -> gRPC -> UDP broadcast
	relRec := doJSON(t, router, http.MethodPost, "/api/admin/manga/one-piece/release",
		protocol.ReleaseChapterRequest{TotalChapters: 1136},
		map[string]string{"X-Admin-Key": "test-admin-key"},
	)
	if relRec.Code != http.StatusOK {
		t.Fatalf("admin release failed: %d %s", relRec.Code, relRec.Body.String())
	}

	assertReceiveNewChapter := func(name string, c *net.UDPConn, expectedCh int32) {
		buf := make([]byte, 2048)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("%s did not receive UDP new_chapter datagram: %v", name, err)
		}
		var msg protocol.UDPMessage
		if err := json.Unmarshal(buf[:n], &msg); err != nil {
			t.Fatalf("%s unmarshal datagram: %v", name, err)
		}
		if msg.Type != protocol.UDPTypeNewChapter || msg.MangaID != "one-piece" || msg.Chapter != expectedCh {
			t.Fatalf("%s unexpected UDP datagram: %+v", name, msg)
		}
	}

	assertReceiveNewChapter("alice", subAlice, 1136)
	assertReceiveNewChapter("bob", subBob, 1136)

	// Unsubscribed client must NOT receive the alert
	buf := make([]byte, 1024)
	_ = unsub.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if n, _, err := unsub.ReadFromUDP(buf); err == nil {
		t.Fatalf("unsubscribed UDP client unexpectedly received %q", string(buf[:n]))
	}

	// Verify server still accepts new broadcasts even after sending to closedSub
	relRec2 := doJSON(t, router, http.MethodPost, "/api/admin/manga/one-piece/release",
		protocol.ReleaseChapterRequest{TotalChapters: 1137},
		map[string]string{"X-Admin-Key": "test-admin-key"},
	)
	if relRec2.Code != http.StatusOK {
		t.Fatalf("second release failed: %d", relRec2.Code)
	}
	assertReceiveNewChapter("alice-2", subAlice, 1137)
}

func TestWebSocketRoomIsolationAndDisconnect(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "backend.db")
	env := setupTestEnv(t, dbPath)
	defer env.cleanup()

	authSvc := backend.NewAuthService("test-jwt-secret", 24)
	wsHub := backend.NewWSHub(authSvc)
	defer wsHub.Close()

	env.server.WSHandler = wsHub.HandleWS
	httpSrv := httptest.NewServer(env.server.NewRouter())
	defer httpSrv.Close()

	alice := registerTestUser(t, env.server.NewRouter(), "alice")
	bob := registerTestUser(t, env.server.NewRouter(), "bob")
	charlie := registerTestUser(t, env.server.NewRouter(), "charlie")

	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws"

	// Unauthenticated WS upgrade must return 401
	_, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated WS dial, got err=%v resp=%v", err, resp)
	}

	dialWS := func(token string) *websocket.Conn {
		hdr := http.Header{"Authorization": []string{"Bearer " + token}}
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("dial WS: %v", err)
		}
		return conn
	}

	readNextOfType := func(conn *websocket.Conn, wantType string) protocol.WSMessage {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			_, raw, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read WS message (want %s): %v", wantType, err)
			}
			var m protocol.WSMessage
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal WS message: %v", err)
			}
			if m.Type == wantType {
				return m
			}
		}
		t.Fatalf("timed out waiting for WS message type %s", wantType)
		return protocol.WSMessage{}
	}

	connAlice := dialWS(alice.Token)
	defer connAlice.Close()
	connBob := dialWS(bob.Token)
	defer connBob.Close()
	connCharlie := dialWS(charlie.Token)
	defer connCharlie.Close()

	// Alice & Bob join "general"; Charlie joins "spoilers"
	_ = connAlice.WriteJSON(protocol.WSMessage{Type: protocol.WSTypeJoin, Room: "general"})
	_ = readNextOfType(connAlice, protocol.WSTypeSystem)

	_ = connBob.WriteJSON(protocol.WSMessage{Type: protocol.WSTypeJoin, Room: "general"})
	_ = readNextOfType(connBob, protocol.WSTypeSystem)

	_ = connCharlie.WriteJSON(protocol.WSMessage{Type: protocol.WSTypeJoin, Room: "spoilers"})
	_ = readNextOfType(connCharlie, protocol.WSTypeSystem)

	// Alice sends chat in "general" -> Bob receives it immediately; Charlie does NOT
	_ = connAlice.WriteJSON(protocol.WSMessage{
		Type: protocol.WSTypeChat,
		Room: "general",
		Text: "Chapter 1136 is out!",
	})

	gotAliceFirst := readNextOfType(connAlice, protocol.WSTypeChat)
	if gotAliceFirst.Room != "general" || gotAliceFirst.Sender != "alice" || gotAliceFirst.Text != "Chapter 1136 is out!" {
		t.Fatalf("unexpected first WS chat received by Alice: %+v", gotAliceFirst)
	}

	gotBob := readNextOfType(connBob, protocol.WSTypeChat)
	if gotBob.Room != "general" || gotBob.Sender != "alice" || gotBob.Text != "Chapter 1136 is out!" {
		t.Fatalf("unexpected WS chat received by Bob: %+v", gotBob)
	}

	_ = connCharlie.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, leak, err := connCharlie.ReadMessage(); err == nil {
		t.Fatalf("charlie in room spoilers leaked general message: %q", string(leak))
	}

	// Bob disconnects -> hub unregisters Bob cleanly and Alice keeps chatting
	_ = connBob.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && wsHub.RoomMemberCount("general") != 1 {
		time.Sleep(20 * time.Millisecond)
	}
	if wsHub.RoomMemberCount("general") != 1 {
		t.Fatalf("expected 1 member remaining in general after Bob disconnects, got %d", wsHub.RoomMemberCount("general"))
	}

	_ = connAlice.WriteJSON(protocol.WSMessage{
		Type: protocol.WSTypeChat,
		Room: "general",
		Text: "Still connected after Bob left",
	})
	gotAlice := readNextOfType(connAlice, protocol.WSTypeChat)
	if gotAlice.Text != "Still connected after Bob left" {
		t.Fatalf("unexpected chat after Bob disconnect: %+v", gotAlice)
	}
}
