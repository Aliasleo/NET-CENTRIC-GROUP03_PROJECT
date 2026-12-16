package backend

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"sync"
	"sync/atomic"

	"mangahub/internal/protocol"
)

type UDPHub struct {
	auth *AuthService
	conn *net.UDPConn

	mu          sync.RWMutex
	subscribers map[string]*net.UDPAddr
	closed      atomic.Bool
}

func NewUDPHub(auth *AuthService) *UDPHub {
	return &UDPHub{
		auth:        auth,
		subscribers: make(map[string]*net.UDPAddr),
	}
}

func (h *UDPHub) Listen(addr string) error {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return err
	}
	h.conn = conn
	return nil
}

func (h *UDPHub) Addr() string {
	if h.conn == nil {
		return ""
	}
	return h.conn.LocalAddr().String()
}

func (h *UDPHub) Serve() {
	if h.conn == nil {
		return
	}
	buf := make([]byte, 4096)
	for {
		n, remoteAddr, err := h.conn.ReadFromUDP(buf)
		if err != nil {
			if h.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			// On Windows, sending to a closed local UDP receiver triggers ICMP WSAECONNRESET
			// on the next read; continue serving rather than crashing the UDP listener.
			continue
		}
		if n == 0 || remoteAddr == nil {
			continue
		}
		payload := make([]byte, n)
		copy(payload, buf[:n])
		h.handlePacket(remoteAddr, payload)
	}
}

func (h *UDPHub) Close() error {
	h.closed.Store(true)
	if h.conn != nil {
		return h.conn.Close()
	}
	return nil
}

func (h *UDPHub) SubscriberCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subscribers)
}

func (h *UDPHub) handlePacket(remoteAddr *net.UDPAddr, data []byte) {
	var msg protocol.UDPMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}

	if _, err := h.auth.ParseToken(msg.Token); err != nil {
		h.sendJSON(remoteAddr, protocol.UDPMessage{
			Type:    protocol.UDPTypeAck,
			Message: "unauthorized",
		})
		return
	}

	switch msg.Type {
	case protocol.UDPTypeSubscribe:
		addrCopy := *remoteAddr
		h.mu.Lock()
		h.subscribers[remoteAddr.String()] = &addrCopy
		h.mu.Unlock()

		h.sendJSON(remoteAddr, protocol.UDPMessage{
			Type:    protocol.UDPTypeAck,
			Message: "subscribed",
		})
	case protocol.UDPTypeUnsubscribe:
		h.mu.Lock()
		delete(h.subscribers, remoteAddr.String())
		h.mu.Unlock()

		h.sendJSON(remoteAddr, protocol.UDPMessage{
			Type:    protocol.UDPTypeAck,
			Message: "unsubscribed",
		})
	}
}

// BroadcastNewChapter sends a best-effort new_chapter datagram to all subscribed clients.
func (h *UDPHub) BroadcastNewChapter(manga protocol.MangaDTO) {
	if h.conn == nil || h.closed.Load() {
		return
	}

	payload, err := json.Marshal(protocol.UDPMessage{
		Type:    protocol.UDPTypeNewChapter,
		MangaID: manga.ID,
		Title:   manga.Title,
		Chapter: manga.TotalChapters,
	})
	if err != nil {
		log.Printf("[udp] marshal new_chapter error: %v", err)
		return
	}

	h.mu.RLock()
	targets := make([]*net.UDPAddr, 0, len(h.subscribers))
	for _, addr := range h.subscribers {
		targets = append(targets, addr)
	}
	h.mu.RUnlock()

	for _, addr := range targets {
		if _, err := h.conn.WriteToUDP(payload, addr); err != nil {
			log.Printf("[udp] best-effort send to %s failed: %v", addr.String(), err)
		}
	}
}

func (h *UDPHub) sendJSON(target *net.UDPAddr, msg protocol.UDPMessage) {
	if h.conn == nil || h.closed.Load() {
		return
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	_, _ = h.conn.WriteToUDP(data, target)
}
