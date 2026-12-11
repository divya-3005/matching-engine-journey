package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/divya-3005/matching-engine-journey/server/engine"
	"github.com/gorilla/websocket"
)

func TestCheckOrigin(t *testing.T) {
	tests := []struct {
		name           string
		origin         string
		host           string
		allowedOrigins string
		expected       bool
	}{
		{name: "no origin header", origin: "", host: "localhost:8080", expected: true},
		{name: "localhost origin", origin: "http://localhost:8080", host: "localhost:8080", expected: true},
		{name: "127.0.0.1 origin", origin: "http://127.0.0.1:8080", host: "127.0.0.1:8080", expected: true},
		{name: "same host match", origin: "http://myexchange.internal:9000", host: "myexchange.internal:9000", expected: true},
		{name: "disallowed origin", origin: "http://malicious-site.com", host: "production-api.com", expected: false},
		{name: "malformed origin URL", origin: "://not-a-valid-url", host: "localhost:8080", expected: false},
		{
			name:           "custom allowed origin",
			origin:         "https://trading.company.org",
			host:           "internal-api.com",
			allowedOrigins: "https://foo.com,https://trading.company.org",
			expected:       true,
		},
		{
			name:           "origin absent from ALLOWED_ORIGINS",
			origin:         "https://unauthorized.org",
			host:           "internal-api.com",
			allowedOrigins: "https://foo.com,https://bar.com",
			expected:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.allowedOrigins != "" {
				t.Setenv("ALLOWED_ORIGINS", tc.allowedOrigins)
			} else {
				_ = os.Unsetenv("ALLOWED_ORIGINS")
			}

			req := httptest.NewRequest("GET", "/ws", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			req.Host = tc.host

			if got := upgrader.CheckOrigin(req); got != tc.expected {
				t.Errorf("CheckOrigin(%q, host=%q) = %v; want %v", tc.origin, tc.host, got, tc.expected)
			}
		})
	}
}

func TestHubLifecycleAndBroadcast(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()

	client := &Client{hub: hub, send: make(chan []byte, 10)}
	hub.register <- client
	time.Sleep(10 * time.Millisecond)

	hub.BroadcastJSON(map[string]string{"type": "trades", "symbol": "AAPL"})

	select {
	case msg, ok := <-client.send:
		if !ok {
			t.Fatal("client.send closed unexpectedly")
		}
		var got map[string]string
		if err := json.Unmarshal(msg, &got); err != nil {
			t.Fatal(err)
		}
		if got["symbol"] != "AAPL" || got["type"] != "trades" {
			t.Fatalf("unexpected broadcast payload: %+v", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for broadcast")
	}

	hub.unregister <- client
	select {
	case _, ok := <-client.send:
		if ok {
			t.Fatal("expected client.send closed after unregister")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for client close")
	}
}

func TestHubSlowClientDrop(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()

	slow := &Client{hub: hub, send: make(chan []byte, 1)}
	hub.register <- slow
	time.Sleep(20 * time.Millisecond)

	slow.send <- []byte("first_message")
	hub.broadcast <- []byte("second_message")
	time.Sleep(50 * time.Millisecond)

	msg, ok := <-slow.send
	if !ok || string(msg) != "first_message" {
		t.Fatalf("expected first_message, got %q ok=%v", string(msg), ok)
	}

	select {
	case _, ok := <-slow.send:
		if ok {
			t.Fatal("expected slow client channel closed after drop")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for slow client drop")
	}
}

func TestWebSocketIntegration(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()

	srv := httptest.NewServer(handleWebSocket(hub))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(20 * time.Millisecond)

	hub.BroadcastJSON(map[string]any{"type": "trades", "symbol": "TSLA", "price": 24000})

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	msgType, p, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if msgType != websocket.TextMessage {
		t.Fatalf("expected TextMessage, got %d", msgType)
	}

	var data map[string]any
	if err := json.Unmarshal(p, &data); err != nil {
		t.Fatal(err)
	}
	if data["symbol"] != "TSLA" {
		t.Fatalf("expected TSLA, got %v", data["symbol"])
	}
}

func TestWebSocketOneEventPerFrame(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()

	srv := httptest.NewServer(handleWebSocket(hub))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(20 * time.Millisecond)

	for i := 0; i < 20; i++ {
		hub.BroadcastJSON(map[string]int{"seq": i})
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for i := 0; i < 20; i++ {
		_, p, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		var m map[string]int
		if err := json.Unmarshal(p, &m); err != nil {
			t.Fatalf("frame %d not single JSON object: %q", i, p)
		}
		if m["seq"] != i {
			t.Fatalf("out of order: got %d want %d", m["seq"], i)
		}
	}
}

func TestHubBroadcastNonBlockingWhenFull(t *testing.T) {
	hub := NewHub()
	for i := 0; i < 1024; i++ {
		hub.broadcast <- []byte("fill")
	}

	done := make(chan struct{})
	go func() {
		hub.BroadcastJSON(map[string]string{"type": "trades"})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("BroadcastJSON blocked on full channel")
	}
}

func TestHubStopClosesClients(t *testing.T) {
	hub := NewHub()
	go hub.Run()

	srv := httptest.NewServer(handleWebSocket(hub))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(20 * time.Millisecond)

	hub.Stop()
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("expected error reading from closed connection")
	}
}

func TestHubStopConcurrentSafe(t *testing.T) {
	hub := NewHub()
	go hub.Run()

	const n = 20
	done := make(chan struct{}, n)
	for i := 0; i < n; i++ {
		go func() {
			hub.Stop()
			done <- struct{}{}
		}()
	}
	for i := 0; i < n; i++ {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for concurrent Stop")
		}
	}
}

func TestHubRecentTrades(t *testing.T) {
	hub := NewHub()
	if got := hub.GetRecentTrades("AAPL"); len(got) != 0 {
		t.Fatalf("expected 0 initial trades, got %d", len(got))
	}

	makeTrades := func(count int, basePrice uint64) []*engine.Trade {
		out := make([]*engine.Trade, count)
		for i := range out {
			out[i] = &engine.Trade{Symbol: "AAPL", Price: basePrice + uint64(i), Amount: 1, Timestamp: int64(i)}
		}
		return out
	}

	hub.RecordTrades("AAPL", makeTrades(60, 15000))
	got := hub.GetRecentTrades("AAPL")
	if len(got) != 60 || got[59].Price != 15059 {
		t.Fatalf("unexpected trades snapshot: len=%d", len(got))
	}

	hub.RecordTrades("AAPL", makeTrades(160, 16000))
	if got := hub.GetRecentTrades("AAPL"); len(got) != 200 {
		t.Fatalf("expected cap at 200, got %d", len(got))
	}
	if got := hub.GetRecentTrades("TSLA"); len(got) != 0 {
		t.Fatalf("expected TSLA isolated with 0 trades, got %d", len(got))
	}
}
