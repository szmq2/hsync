package api

import (
	"context"
	"encoding/json"
	"log"
	"math/rand"
	"time"

	"github.com/gorilla/websocket"
)

type wsMessage struct {
	Type       string   `json:"type"`
	SyncSetIDs []string `json:"sync_set_ids,omitempty"`
	SyncSetID  string   `json:"sync_set_id,omitempty"`
	Seq        int64    `json:"seq,omitempty"`
	Code       string   `json:"code,omitempty"`
	Message    string   `json:"message,omitempty"`
}

// RunWS keeps a WebSocket subscription alive until ctx is cancelled.
// onNotify is called with the sync set id whenever a notify frame arrives.
func (c *Client) RunWS(ctx context.Context, syncSetIDs []string, onNotify func(syncSetID string)) {
	wsURL, err := c.WSURL()
	if err != nil {
		log.Printf("ws: %v", err)
		return
	}
	backoff := time.Second
	for ctx.Err() == nil {
		connected := c.wsOnce(ctx, wsURL, syncSetIDs, onNotify)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = time.Second
		}
		jitter := time.Duration(rand.Int63n(int64(backoff/2) + 1))
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff + jitter):
		}
		if backoff < 60*time.Second {
			backoff *= 2
			if backoff > 60*time.Second {
				backoff = 60 * time.Second
			}
		}
	}
}

func (c *Client) wsOnce(ctx context.Context, wsURL string, ids []string, onNotify func(string)) bool {
	header, err := websocketHeaders(wsURL, c.DeviceID, c.Key)
	if err != nil {
		log.Printf("ws: %v", err)
		return false
	}
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, wsURL, header)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		log.Printf("ws connect: %v", err)
		return false
	}
	defer conn.Close()

	if err := conn.WriteJSON(wsMessage{Type: "subscribe", SyncSetIDs: ids}); err != nil {
		return false
	}
	_ = conn.SetReadDeadline(time.Now().Add(75 * time.Second))

	// Cancel the connection when ctx is done.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	for {
		_, body, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("ws read: %v", err)
			}
			return true
		}
		_ = conn.SetReadDeadline(time.Now().Add(75 * time.Second))
		var msg wsMessage
		if json.Unmarshal(body, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "ping":
			_ = conn.WriteJSON(wsMessage{Type: "pong"})
		case "notify":
			if onNotify != nil && msg.SyncSetID != "" {
				onNotify(msg.SyncSetID)
			}
		case "error":
			log.Printf("ws server error: %s: %s", msg.Code, msg.Message)
		}
	}
}
