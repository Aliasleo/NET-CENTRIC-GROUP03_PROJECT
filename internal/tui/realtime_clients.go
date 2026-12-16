package tui

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mangahub/internal/protocol"

	"github.com/gorilla/websocket"
)

// ===== TCP Progress Sync Client (NDJSON) =====

type TCPClient struct {
	addr       string
	onProgress func(protocol.TCPMessage)
	onStatus   func(connected bool, detail string)

	mu     sync.Mutex
	conn   net.Conn
	closed atomic.Bool
}

func NewTCPClient(addr string, onProgress func(protocol.TCPMessage), onStatus func(bool, string)) *TCPClient {
	return &TCPClient{
		addr:       addr,
		onProgress: onProgress,
		onStatus:   onStatus,
	}
}

func (c *TCPClient) Connect(token, sessionID string) error {
	c.Close()
	c.closed.Store(false)

	conn, err := net.DialTimeout("tcp", c.addr, 3*time.Second)
	if err != nil {
		c.notifyStatus(false, "connect failed: "+err.Error())
		return err
	}

	authLine, err := json.Marshal(protocol.TCPMessage{
		Type:      protocol.TCPTypeAuth,
		Token:     token,
		SessionID: sessionID,
	})
	if err != nil {
		_ = conn.Close()
		return err
	}
	authLine = append(authLine, '\n')

	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write(authLine); err != nil {
		_ = conn.Close()
		c.notifyStatus(false, "auth write failed")
		return err
	}
	_ = conn.SetWriteDeadline(time.Time{})

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), 64*1024)

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if !scanner.Scan() {
		scanErr := scanner.Err()
		_ = conn.Close()
		if scanErr == nil {
			scanErr = errors.New("TCP closed during auth")
		}
		c.notifyStatus(false, scanErr.Error())
		return scanErr
	}
	_ = conn.SetReadDeadline(time.Time{})

	var ack protocol.TCPMessage
	if err := json.Unmarshal(scanner.Bytes(), &ack); err != nil || ack.Type != protocol.TCPTypeAuthOK {
		_ = conn.Close()
		msg := "TCP auth rejected"
		if ack.Error != "" {
			msg = ack.Error
		}
		c.notifyStatus(false, msg)
		return errors.New(msg)
	}

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()

	c.notifyStatus(true, fmt.Sprintf("connected (%s)", c.addr))
	go c.readLoop(conn, scanner)
	return nil
}

func (c *TCPClient) readLoop(conn net.Conn, scanner *bufio.Scanner) {
	defer func() {
		_ = conn.Close()
		if !c.closed.Load() {
			c.notifyStatus(false, "disconnected")
		}
	}()

	for scanner.Scan() {
		var msg protocol.TCPMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		if msg.Type == protocol.TCPTypeProgressUpdated && c.onProgress != nil {
			c.onProgress(msg)
		}
	}
	if err := scanner.Err(); err != nil && !c.closed.Load() && !errors.Is(err, net.ErrClosed) {
		c.notifyStatus(false, "read error: "+err.Error())
	}
}

func (c *TCPClient) Close() {
	c.closed.Store(true)
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	c.mu.Unlock()
}

func (c *TCPClient) notifyStatus(connected bool, detail string) {
	if c.onStatus != nil {
		c.onStatus(connected, detail)
	}
}

// ===== UDP New-Chapter Alerts Client =====

type UDPClient struct {
	serverAddr *net.UDPAddr
	onMessage  func(protocol.UDPMessage)
	onStatus   func(subscribed bool, localAddr, detail string)

	mu         sync.Mutex
	conn       *net.UDPConn
	subscribed bool
	closed     atomic.Bool
}

func NewUDPClient(serverAddr string, onMessage func(protocol.UDPMessage), onStatus func(bool, string, string)) (*UDPClient, error) {
	resolved, err := net.ResolveUDPAddr("udp", serverAddr)
	if err != nil {
		return nil, err
	}
	return &UDPClient{
		serverAddr: resolved,
		onMessage:  onMessage,
		onStatus:   onStatus,
	}, nil
}

func (c *UDPClient) Start() error {
	c.mu.Lock()
	if c.conn != nil {
		c.mu.Unlock()
		return nil
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		c.mu.Unlock()
		return err
	}
	c.conn = conn
	c.closed.Store(false)
	local := conn.LocalAddr().String()
	c.mu.Unlock()

	c.notifyStatus(false, local, "ready (unsubscribed)")
	go c.readLoop(conn)
	return nil
}

func (c *UDPClient) LocalAddr() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return "not bound"
	}
	return c.conn.LocalAddr().String()
}

func (c *UDPClient) Subscribe(token string) error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.send(protocol.UDPMessage{
		Type:  protocol.UDPTypeSubscribe,
		Token: token,
	})
}

func (c *UDPClient) Unsubscribe(token string) error {
	c.mu.Lock()
	hasConn := c.conn != nil
	c.mu.Unlock()
	if !hasConn {
		return nil
	}
	return c.send(protocol.UDPMessage{
		Type:  protocol.UDPTypeUnsubscribe,
		Token: token,
	})
}

func (c *UDPClient) send(msg protocol.UDPMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errors.New("UDP socket not started")
	}
	_, err = conn.WriteToUDP(data, c.serverAddr)
	return err
}

func (c *UDPClient) readLoop(conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if c.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if n == 0 {
			continue
		}
		var msg protocol.UDPMessage
		if err := json.Unmarshal(buf[:n], &msg); err != nil {
			continue
		}
		if msg.Type == protocol.UDPTypeAck {
			local := c.LocalAddr()
			switch msg.Message {
			case "subscribed":
				c.mu.Lock()
				c.subscribed = true
				c.mu.Unlock()
				c.notifyStatus(true, local, "subscribed")
			case "unsubscribed":
				c.mu.Lock()
				c.subscribed = false
				c.mu.Unlock()
				c.notifyStatus(false, local, "unsubscribed")
			default:
				c.notifyStatus(false, local, msg.Message)
			}
		}
		if c.onMessage != nil {
			c.onMessage(msg)
		}
	}
}

func (c *UDPClient) Close() {
	c.closed.Store(true)
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	c.subscribed = false
	c.mu.Unlock()
}

func (c *UDPClient) notifyStatus(subscribed bool, localAddr, detail string) {
	if c.onStatus != nil {
		c.onStatus(subscribed, localAddr, detail)
	}
}

// ===== WebSocket Discussion Client =====

type WSClient struct {
	url       string
	onMessage func(protocol.WSMessage)
	onStatus  func(connected bool, detail string)

	mu      sync.Mutex
	writeMu sync.Mutex
	conn    *websocket.Conn
	closed  atomic.Bool
}

func NewWSClient(wsURL string, onMessage func(protocol.WSMessage), onStatus func(bool, string)) *WSClient {
	return &WSClient{
		url:       wsURL,
		onMessage: onMessage,
		onStatus:  onStatus,
	}
}

func (c *WSClient) Connect(token string) error {
	c.Close()
	c.closed.Store(false)

	hdr := http.Header{}
	if strings.TrimSpace(token) != "" {
		hdr.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}

	dialer := websocket.Dialer{HandshakeTimeout: 4 * time.Second}
	conn, _, err := dialer.Dial(c.url, hdr)
	if err != nil {
		c.notifyStatus(false, "connect failed: "+err.Error())
		return err
	}

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()

	c.notifyStatus(true, "connected")
	go c.readLoop(conn)
	return nil
}

func (c *WSClient) JoinRoom(room string) error {
	return c.writeJSON(protocol.WSMessage{
		Type: protocol.WSTypeJoin,
		Room: strings.TrimSpace(room),
	})
}

func (c *WSClient) LeaveRoom(room string) error {
	return c.writeJSON(protocol.WSMessage{
		Type: protocol.WSTypeLeave,
		Room: strings.TrimSpace(room),
	})
}

func (c *WSClient) SendChat(room, text string) error {
	return c.writeJSON(protocol.WSMessage{
		Type: protocol.WSTypeChat,
		Room: strings.TrimSpace(room),
		Text: strings.TrimSpace(text),
	})
}

func (c *WSClient) writeJSON(msg protocol.WSMessage) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errors.New("WebSocket not connected")
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return conn.WriteJSON(msg)
}

func (c *WSClient) readLoop(conn *websocket.Conn) {
	defer func() {
		_ = conn.Close()
		if !c.closed.Load() {
			c.notifyStatus(false, "disconnected")
		}
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var msg protocol.WSMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if c.onMessage != nil {
			c.onMessage(msg)
		}
	}
}

func (c *WSClient) Close() {
	c.closed.Store(true)
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	c.mu.Unlock()
}

func (c *WSClient) notifyStatus(connected bool, detail string) {
	if c.onStatus != nil {
		c.onStatus(connected, detail)
	}
}
