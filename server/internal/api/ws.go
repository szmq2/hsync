package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"hsync/server/internal/store"
)

type wsMessage struct {
	Type       string   `json:"type"`
	SyncSetIDs []string `json:"sync_set_ids,omitempty"`
	SyncSetID  string   `json:"sync_set_id,omitempty"`
	Seq        int64    `json:"seq,omitempty"`
	Code       string   `json:"code,omitempty"`
	Message    string   `json:"message,omitempty"`
}

// Hub tracks WebSocket subscribers and fans out change notifications.
type Hub struct {
	store   *store.Store
	mu      sync.RWMutex
	clients map[*wsClient]struct{}
}

type wsClient struct {
	hub      *Hub
	conn     *websocket.Conn
	deviceID string
	send     chan []byte
	done     chan struct{}
	closeOne sync.Once

	mu   sync.RWMutex
	subs map[string]bool
}

func NewHub(st *store.Store) *Hub {
	return &Hub{store: st, clients: map[*wsClient]struct{}{}}
}

func (h *Hub) register(c *wsClient) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

func (h *Hub) unregister(c *wsClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
	c.closeOne.Do(func() { close(c.done) })
}

// Notify queues a notification for clients subscribed to the sync set.
func (h *Hub) Notify(syncSetID string, seq int64) {
	body, err := json.Marshal(wsMessage{Type: "notify", SyncSetID: syncSetID, Seq: seq})
	if err != nil {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.clients {
		c.mu.RLock()
		subscribed := c.subs[syncSetID]
		c.mu.RUnlock()
		if !subscribed {
			continue
		}
		select {
		case c.send <- body:
		default:
		}
	}
}

func (a *API) websocket(w http.ResponseWriter, r *http.Request) {
	device := deviceFrom(r)
	upgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := &wsClient{
		hub:      a.hub,
		conn:     conn,
		deviceID: device.ID,
		send:     make(chan []byte, 64),
		done:     make(chan struct{}),
		subs:     map[string]bool{},
	}
	a.hub.register(c)
	go c.writeLoop()
	c.readLoop()
	a.hub.unregister(c)
	_ = conn.Close()
}

func (c *wsClient) enqueue(v any) {
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case c.send <- body:
	default:
	}
}

func (c *wsClient) writeLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			c.enqueue(wsMessage{Type: "ping"})
		case body := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, body); err != nil {
				c.close()
				return
			}
		}
	}
}

func (c *wsClient) readLoop() {
	c.conn.SetReadLimit(1 << 20)
	_ = c.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for {
		_, body, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		var msg wsMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			c.enqueue(wsMessage{Type: "error", Code: "invalid_request", Message: "invalid JSON message"})
			continue
		}
		switch msg.Type {
		case "subscribe":
			c.handleSubscribe(msg.SyncSetIDs)
		case "pong":
		case "ping":
			c.enqueue(wsMessage{Type: "pong"})
		default:
			c.enqueue(wsMessage{Type: "error", Code: "invalid_request", Message: "unknown message type"})
		}
	}
}

func (c *wsClient) handleSubscribe(ids []string) {
	allowed := make([]string, 0, len(ids))
	var rejected []string
	for _, id := range ids {
		if _, err := c.hub.store.GetSyncSetForDevice(context.Background(), c.deviceID, id); err != nil {
			rejected = append(rejected, id)
			continue
		}
		allowed = append(allowed, id)
	}
	c.mu.Lock()
	for _, id := range allowed {
		c.subs[id] = true
	}
	c.mu.Unlock()
	c.enqueue(wsMessage{Type: "subscribed", SyncSetIDs: allowed})
	for _, id := range rejected {
		c.enqueue(wsMessage{Type: "error", Code: "not_found", Message: "sync set not accessible: " + id})
	}
}

func (c *wsClient) close() {
	c.closeOne.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}
