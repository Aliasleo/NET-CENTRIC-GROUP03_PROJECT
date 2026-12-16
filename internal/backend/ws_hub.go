package backend

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"mangahub/internal/protocol"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

const (
	wsWriteWait  = 10 * time.Second
	wsPongWait   = 60 * time.Second
	wsPingPeriod = 30 * time.Second
	wsMaxMsgSize = 8192
)

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

type wsClient struct {
	hub      *WSHub
	conn     *websocket.Conn
	userID   int64
	username string
	rooms    map[string]struct{}
	send     chan []byte
}

type WSHub struct {
	auth *AuthService

	mu      sync.RWMutex
	clients map[*wsClient]struct{}
	rooms   map[string]map[*wsClient]struct{}
}

func NewWSHub(auth *AuthService) *WSHub {
	return &WSHub{
		auth:    auth,
		clients: make(map[*wsClient]struct{}),
		rooms:   make(map[string]map[*wsClient]struct{}),
	}
}

func (h *WSHub) Close() {
	h.mu.RLock()
	for c := range h.clients {
		_ = c.conn.Close()
	}
	h.mu.RUnlock()
}

func (h *WSHub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

func (h *WSHub) RoomMemberCount(room string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.rooms[room])
}

func (h *WSHub) HandleWS(c *gin.Context) {
	token := extractWSToken(c)
	claims, err := h.auth.ParseToken(token)
	if err != nil {
		c.JSON(http.StatusUnauthorized, protocol.ErrorResponse{Error: "invalid or expired token"})
		return
	}

	conn, err := wsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		log.Printf("[ws] upgrade error: %v", err)
		return
	}

	client := &wsClient{
		hub:      h,
		conn:     conn,
		userID:   claims.UserID,
		username: claims.Username,
		rooms:    make(map[string]struct{}),
		send:     make(chan []byte, 64),
	}

	h.register(client)
	go client.writePump()
	client.readPump()
}

func extractWSToken(c *gin.Context) string {
	rawHeader := strings.TrimSpace(c.GetHeader("Authorization"))
	const prefix = "Bearer "
	if strings.HasPrefix(rawHeader, prefix) {
		return strings.TrimSpace(strings.TrimPrefix(rawHeader, prefix))
	}
	return strings.TrimSpace(c.Query("token"))
}

func (h *WSHub) register(c *wsClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clients[c] = struct{}{}
}

func (h *WSHub) unregister(c *wsClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c]; !ok {
		return
	}
	delete(h.clients, c)
	for room := range c.rooms {
		if members, exists := h.rooms[room]; exists {
			delete(members, c)
			if len(members) == 0 {
				delete(h.rooms, room)
			}
		}
	}
	c.rooms = make(map[string]struct{})
	close(c.send)
}

func (h *WSHub) joinRoom(c *wsClient, room string) {
	room = strings.TrimSpace(room)
	if room == "" {
		h.sendToClient(c, protocol.WSMessage{
			Type: protocol.WSTypeError,
			Text: "room name is required",
		})
		return
	}

	h.mu.Lock()
	if _, ok := h.clients[c]; !ok {
		h.mu.Unlock()
		return
	}
	if h.rooms[room] == nil {
		h.rooms[room] = make(map[*wsClient]struct{})
	}
	h.rooms[room][c] = struct{}{}
	c.rooms[room] = struct{}{}
	h.mu.Unlock()

	h.broadcastToRoom(room, protocol.WSMessage{
		Type:      protocol.WSTypeSystem,
		Room:      room,
		Sender:    "system",
		Text:      c.username + " joined " + room,
		Timestamp: time.Now().UTC(),
	})
}

func (h *WSHub) leaveRoom(c *wsClient, room string) {
	room = strings.TrimSpace(room)
	if room == "" {
		return
	}

	var left bool
	h.mu.Lock()
	if _, member := c.rooms[room]; member {
		delete(c.rooms, room)
		if members, exists := h.rooms[room]; exists {
			delete(members, c)
			if len(members) == 0 {
				delete(h.rooms, room)
			}
		}
		left = true
	}
	h.mu.Unlock()

	if left {
		h.broadcastToRoom(room, protocol.WSMessage{
			Type:      protocol.WSTypeSystem,
			Room:      room,
			Sender:    "system",
			Text:      c.username + " left " + room,
			Timestamp: time.Now().UTC(),
		})
	}
}

func (h *WSHub) handleChat(c *wsClient, room, text string) {
	room = strings.TrimSpace(room)
	text = strings.TrimSpace(text)
	if room == "" || text == "" {
		h.sendToClient(c, protocol.WSMessage{
			Type: protocol.WSTypeError,
			Room: room,
			Text: "room and text are required",
		})
		return
	}

	// Enforce room membership server-side before broadcasting.
	h.mu.RLock()
	_, isMember := c.rooms[room]
	h.mu.RUnlock()

	if !isMember {
		h.sendToClient(c, protocol.WSMessage{
			Type: protocol.WSTypeError,
			Room: room,
			Text: "you must join room " + room + " before chatting",
		})
		return
	}

	h.broadcastToRoom(room, protocol.WSMessage{
		Type:      protocol.WSTypeChat,
		Room:      room,
		Sender:    c.username,
		Text:      text,
		Timestamp: time.Now().UTC(),
	})
}

func (h *WSHub) broadcastToRoom(room string, msg protocol.WSMessage) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	for member := range h.rooms[room] {
		select {
		case member.send <- payload:
		default:
			log.Printf("[ws] dropping message for slow client user=%s room=%s", member.username, room)
		}
	}
}

func (h *WSHub) sendToClient(c *wsClient, msg protocol.WSMessage) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}

	h.mu.RLock()
	defer h.mu.RUnlock()
	if _, ok := h.clients[c]; !ok {
		return
	}
	select {
	case c.send <- payload:
	default:
	}
}

func (c *wsClient) readPump() {
	defer func() {
		c.hub.unregister(c)
		_ = c.conn.Close()
	}()

	c.conn.SetReadLimit(wsMaxMsgSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(wsPongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})

	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}

		var msg protocol.WSMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			c.hub.sendToClient(c, protocol.WSMessage{
				Type: protocol.WSTypeError,
				Text: "invalid JSON message",
			})
			continue
		}

		switch msg.Type {
		case protocol.WSTypeJoin:
			c.hub.joinRoom(c, msg.Room)
		case protocol.WSTypeLeave:
			c.hub.leaveRoom(c, msg.Room)
		case protocol.WSTypeChat:
			c.hub.handleChat(c, msg.Room, msg.Text)
		default:
			c.hub.sendToClient(c, protocol.WSMessage{
				Type: protocol.WSTypeError,
				Text: "unsupported message type",
			})
		}
	}
}

func (c *wsClient) writePump() {
	ticker := time.NewTicker(wsPingPeriod)
	defer func() {
		ticker.Stop()
		_ = c.conn.Close()
	}()

	for {
		select {
		case payload, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, payload); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
