package backend

import (
	"bufio"
	"encoding/json"
	"errors"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mangahub/internal/protocol"
)

type tcpClient struct {
	userID    int64
	sessionID string
	conn      net.Conn
	send      chan []byte
}

type TCPHub struct {
	auth     *AuthService
	listener net.Listener

	mu      sync.RWMutex
	clients map[int64]map[*tcpClient]struct{}
	closed  atomic.Bool
}

func NewTCPHub(auth *AuthService) *TCPHub {
	return &TCPHub{
		auth:    auth,
		clients: make(map[int64]map[*tcpClient]struct{}),
	}
}

func (h *TCPHub) Listen(addr string) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	h.listener = lis
	return nil
}

func (h *TCPHub) Addr() string {
	if h.listener == nil {
		return ""
	}
	return h.listener.Addr().String()
}

func (h *TCPHub) Serve() {
	if h.listener == nil {
		return
	}
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			if h.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			log.Printf("[tcp] accept error: %v", err)
			continue
		}
		go h.handleConn(conn)
	}
}

func (h *TCPHub) Close() error {
	h.closed.Store(true)
	var err error
	if h.listener != nil {
		err = h.listener.Close()
	}

	h.mu.RLock()
	for _, set := range h.clients {
		for c := range set {
			_ = c.conn.Close()
		}
	}
	h.mu.RUnlock()
	return err
}

func (h *TCPHub) SessionCount(userID int64) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients[userID])
}

// BroadcastProgress pushes a progress_updated NDJSON frame to other connected sessions of userID.
func (h *TCPHub) BroadcastProgress(userID int64, excludeSessionID string, entry protocol.LibraryEntryDTO) {
	msg := protocol.TCPMessage{
		Type:    protocol.TCPTypeProgressUpdated,
		UserID:  userID,
		MangaID: entry.MangaID,
		Status:  entry.Status,
		Chapter: entry.CurrentChapter,
		Version: entry.Version,
	}
	line, err := encodeNDJSON(msg)
	if err != nil {
		log.Printf("[tcp] marshal progress event error: %v", err)
		return
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	set := h.clients[userID]
	for c := range set {
		if excludeSessionID != "" && c.sessionID == excludeSessionID {
			continue
		}
		select {
		case c.send <- line:
		default:
			log.Printf("[tcp] dropping progress event for slow client user_id=%d remote=%s", userID, c.conn.RemoteAddr())
		}
	}
}

func (h *TCPHub) handleConn(conn net.Conn) {
	defer conn.Close()

	// Require JWT authentication as the first NDJSON line within 5 seconds.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), 64*1024)

	if !scanner.Scan() {
		if err := scanner.Err(); err != nil && !h.closed.Load() && !errors.Is(err, net.ErrClosed) {
			log.Printf("[tcp] auth read error from %s: %v", conn.RemoteAddr(), err)
		}
		return
	}

	var authMsg protocol.TCPMessage
	if err := json.Unmarshal(scanner.Bytes(), &authMsg); err != nil || authMsg.Type != protocol.TCPTypeAuth {
		_ = writeLine(conn, protocol.TCPMessage{
			Type:  protocol.TCPTypeAuthError,
			Error: "first message must be JSON auth frame",
		})
		return
	}

	claims, err := h.auth.ParseToken(authMsg.Token)
	if err != nil {
		_ = writeLine(conn, protocol.TCPMessage{
			Type:  protocol.TCPTypeAuthError,
			Error: "invalid or expired token",
		})
		return
	}

	// Clear read deadline once authenticated so idle sessions stay open.
	_ = conn.SetReadDeadline(time.Time{})

	if err := writeLine(conn, protocol.TCPMessage{
		Type:      protocol.TCPTypeAuthOK,
		UserID:    claims.UserID,
		SessionID: strings.TrimSpace(authMsg.SessionID),
	}); err != nil {
		return
	}

	client := &tcpClient{
		userID:    claims.UserID,
		sessionID: strings.TrimSpace(authMsg.SessionID),
		conn:      conn,
		send:      make(chan []byte, 32),
	}

	h.register(client)
	defer h.unregister(client)

	go h.writeLoop(client)

	// Drain any subsequent frames until the client disconnects.
	for scanner.Scan() {
		// Client-to-server frames after auth are currently ignored (keepalive safe).
	}
	if err := scanner.Err(); err != nil && !h.closed.Load() && !errors.Is(err, net.ErrClosed) {
		log.Printf("[tcp] read error user_id=%d remote=%s: %v", client.userID, conn.RemoteAddr(), err)
	}
}

func (h *TCPHub) writeLoop(c *tcpClient) {
	for line := range c.send {
		_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.conn.Write(line); err != nil {
			_ = c.conn.Close()
			return
		}
	}
}

func (h *TCPHub) register(c *tcpClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c.userID] == nil {
		h.clients[c.userID] = make(map[*tcpClient]struct{})
	}
	h.clients[c.userID][c] = struct{}{}
}

func (h *TCPHub) unregister(c *tcpClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.clients[c.userID]; ok {
		if _, exists := set[c]; exists {
			delete(set, c)
			if len(set) == 0 {
				delete(h.clients, c.userID)
			}
			close(c.send)
		}
	}
}

func encodeNDJSON(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func writeLine(conn net.Conn, v any) error {
	line, err := encodeNDJSON(v)
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = conn.Write(line)
	return err
}
