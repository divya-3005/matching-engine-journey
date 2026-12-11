package main

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/divya-3005/matching-engine-journey/server/engine"
	"github.com/gorilla/websocket"
)

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = (pongWait * 9) / 10
	maxMessageSize = 512
	sendBufferSize = 256
)

func isAllowedOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Host == r.Host {
		return true
	}
	isLocalHost := r.Host == "localhost" || strings.HasPrefix(r.Host, "localhost:") ||
		r.Host == "127.0.0.1" || strings.HasPrefix(r.Host, "127.0.0.1:")
	if isLocalHost && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
		return true
	}
	if allowed := os.Getenv("ALLOWED_ORIGINS"); allowed != "" {
		for _, a := range strings.Split(allowed, ",") {
			if strings.TrimSpace(a) == origin {
				return true
			}
		}
	}
	return false
}

var upgrader = websocket.Upgrader{CheckOrigin: isAllowedOrigin}

// Client represents a single subscribed WebSocket connection.
type Client struct {
	hub  *Hub
	conn *websocket.Conn
	send chan []byte
}

func (c *Client) readPump() {
	defer func() {
		select {
		case c.hub.unregister <- c:
		case <-c.hub.stop:
		}
		_ = c.conn.Close()
	}()

	c.conn.SetReadLimit(maxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})
	c.conn.SetPingHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		if _, _, err := c.conn.ReadMessage(); err != nil {
			break
		}
	}
}

func (c *Client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		_ = c.conn.Close()
	}()

	for {
		select {
		case message, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				_ = c.conn.WriteMessage(
					websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, "connection closed"),
				)
				return
			}
			// Deliver one JSON payload per frame.
			if err := c.conn.WriteMessage(websocket.TextMessage, message); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// Hub fans out trade and book events to WebSocket clients without backpressuring the engine.
type Hub struct {
	clients    map[*Client]bool
	broadcast  chan []byte
	register   chan *Client
	unregister chan *Client
	stop       chan struct{}
	stopOnce   sync.Once
	done       chan struct{}

	tradesMu     sync.RWMutex
	recentTrades map[string][]*engine.Trade
}

// NewHub initializes a WebSocket broadcast hub.
func NewHub() *Hub {
	return &Hub{
		clients:      make(map[*Client]bool),
		broadcast:    make(chan []byte, 1024),
		register:     make(chan *Client),
		unregister:   make(chan *Client),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
		recentTrades: make(map[string][]*engine.Trade),
	}
}

// Run processes client registrations and broadcasts until Stop is called.
func (h *Hub) Run() {
	defer close(h.done)
	for {
		select {
		case <-h.stop:
			for client := range h.clients {
				close(client.send)
				delete(h.clients, client)
			}
			return
		case client := <-h.register:
			h.clients[client] = true
		case client := <-h.unregister:
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				close(client.send)
			}
		case message := <-h.broadcast:
			for client := range h.clients {
				select {
				case client.send <- message:
				default:
					// Evict slow subscribers instead of blocking broadcast delivery.
					close(client.send)
					delete(h.clients, client)
				}
			}
		}
	}
}

// Stop closes all client channels and waits for the hub goroutine to exit.
func (h *Hub) Stop() {
	h.stopOnce.Do(func() {
		close(h.stop)
	})
	<-h.done
}

// BroadcastJSON encodes v and queues it for delivery, dropping the event if full.
func (h *Hub) BroadcastJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("json marshal error: %v", err)
		return
	}
	select {
	case <-h.stop:
	case h.broadcast <- data:
	default:
		log.Printf("hub: broadcast queue full (%d), dropping event", cap(h.broadcast))
	}
}

// RecordTrades keeps the latest 200 trades per symbol in chronological order.
func (h *Hub) RecordTrades(symbol string, trades []*engine.Trade) {
	if len(trades) == 0 {
		return
	}
	h.tradesMu.Lock()
	defer h.tradesMu.Unlock()

	list := append(h.recentTrades[symbol], trades...)
	if len(list) > 200 {
		trimmed := make([]*engine.Trade, 200)
		copy(trimmed, list[len(list)-200:])
		list = trimmed
	}
	h.recentTrades[symbol] = list
}

// ClearTrades wipes recorded trade history across all symbols.
func (h *Hub) ClearTrades() {
	h.tradesMu.Lock()
	defer h.tradesMu.Unlock()
	h.recentTrades = make(map[string][]*engine.Trade)
}

// GetRecentTrades returns a snapshot slice of recent trades for symbol.
func (h *Hub) GetRecentTrades(symbol string) []*engine.Trade {
	h.tradesMu.RLock()
	defer h.tradesMu.RUnlock()

	list := h.recentTrades[symbol]
	if len(list) == 0 {
		return []*engine.Trade{}
	}
	res := make([]*engine.Trade, len(list))
	copy(res, list)
	return res
}
