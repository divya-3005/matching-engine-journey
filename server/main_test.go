package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/divya-3005/matching-engine-journey/server/engine"
)

func setupTestServer(t *testing.T) (*engine.Engine, *Hub, *engine.WAL, func()) {
	t.Helper()
	eng := engine.NewEngine()
	hub := NewHub()
	go hub.Run()

	wal, err := engine.OpenWAL(filepath.Join(t.TempDir(), "test_wal.log"))
	if err != nil {
		t.Fatal(err)
	}
	eng.RegisterSymbol("AAPL")
	eng.RegisterSymbol("TSLA")
	eng.SetWAL(wal)

	return eng, hub, wal, func() {
		hub.Stop()
		_ = wal.Close()
	}
}

func doJSONRequest(handler http.HandlerFunc, method, target string, payload any) *httptest.ResponseRecorder {
	var bodyReader *bytes.Reader
	if s, ok := payload.(string); ok {
		bodyReader = bytes.NewReader([]byte(s))
	} else {
		raw, _ := json.Marshal(payload)
		bodyReader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, bodyReader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func TestHandlePlaceOrderAndValidation(t *testing.T) {
	eng, hub, _, cleanup := setupTestServer(t)
	defer cleanup()
	h := handlePlaceOrder(eng, hub)

	rec := doJSONRequest(h, "POST", "/order", map[string]any{
		"symbol": "AAPL", "side": 0, "type": 0, "price": 15000, "amount": 10,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "RESTING" {
		t.Fatalf("expected RESTING, got %v", resp["status"])
	}
	if resp["order"].(map[string]any)["id"].(float64) == 0 {
		t.Fatal("expected server-assigned order ID")
	}

	rec = doJSONRequest(h, "POST", "/order", map[string]any{
		"symbol": "AAPL", "side": 1, "type": 0, "price": 15000, "amount": 10,
	})
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "FILLED" || len(resp["trades"].([]any)) != 1 {
		t.Fatalf("expected FILLED with 1 trade, got %+v", resp)
	}

	badCases := []struct {
		name string
		body any
		want int
	}{
		{"bad json", "{invalid-json", http.StatusBadRequest},
		{"bad side", map[string]any{"symbol": "AAPL", "side": 99, "type": 0, "price": 15000, "amount": 10}, http.StatusBadRequest},
		{"bad type", map[string]any{"symbol": "AAPL", "side": 0, "type": 99, "price": 15000, "amount": 10}, http.StatusBadRequest},
		{"client id", `{"id":101,"symbol":"AAPL","side":0,"type":0,"price":15000,"amount":1}`, http.StatusBadRequest},
		{"unknown symbol", map[string]any{"symbol": "NONE", "side": 0, "type": 0, "price": 15000, "amount": 10}, http.StatusNotFound},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if r := doJSONRequest(h, "POST", "/order", tc.body); r.Code != tc.want {
				t.Fatalf("got %d, want %d", r.Code, tc.want)
			}
		})
	}
}

func TestHandleMarketOrderVariations(t *testing.T) {
	eng, hub, _, cleanup := setupTestServer(t)
	defer cleanup()
	h := handlePlaceOrder(eng, hub)

	rec := doJSONRequest(h, "POST", "/order", `{"symbol":"AAPL","side":0,"type":1,"amount":5}`)
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "UNFILLED" {
		t.Fatalf("expected UNFILLED, got %v", resp["status"])
	}

	doJSONRequest(h, "POST", "/order", `{"symbol":"AAPL","side":1,"type":0,"price":15000,"amount":5}`)
	rec = doJSONRequest(h, "POST", "/order", `{"symbol":"AAPL","side":0,"type":1,"amount":10}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "PARTIALLY_FILLED" {
		t.Fatalf("expected PARTIALLY_FILLED, got %v", resp["status"])
	}
}

func TestPlaceOrderPartialRestResponse(t *testing.T) {
	eng, hub, _, cleanup := setupTestServer(t)
	defer cleanup()
	h := handlePlaceOrder(eng, hub)

	doJSONRequest(h, "POST", "/order", `{"symbol":"AAPL","side":1,"type":0,"price":15000,"amount":4}`)
	rec := doJSONRequest(h, "POST", "/order", `{"symbol":"AAPL","side":0,"type":0,"price":15000,"amount":10}`)

	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if got := resp["order"].(map[string]any)["amount"].(float64); got != 10 {
		t.Fatalf("order.amount must reflect submitted amount 10, got %v", got)
	}
	if resp["remaining_amount"].(float64) != 6 || resp["status"] != "PARTIALLY_FILLED_RESTING" {
		t.Fatalf("unexpected partial response: %+v", resp)
	}
}

func TestPlaceOrderSecurityAndLimits(t *testing.T) {
	eng, hub, wal, cleanup := setupTestServer(t)
	defer cleanup()
	h := handlePlaceOrder(eng, hub)

	req := httptest.NewRequest("POST", "/order", strings.NewReader(`{"symbol":"AAPL","side":0,"type":0,"price":1,"amount":1}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d", rec.Code)
	}

	guarded := requireAllowedOrigin(h)
	for _, origin := range []string{"http://evil.example", "http://localhost:3000"} {
		req = httptest.NewRequest("POST", "/order", strings.NewReader(`{"symbol":"AAPL","side":0,"type":0,"price":1,"amount":1}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Host = "production-exchange.com"
		rec = httptest.NewRecorder()
		guarded(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for origin %s, got %d", origin, rec.Code)
		}
	}

	huge := strings.Repeat("x", 2*1024*1024)
	if r := doJSONRequest(h, "POST", "/order", `{"symbol":"AAPL","pad":"`+huge+`"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized payload, got %d", r.Code)
	}

	_ = wal.Close()
	if r := doJSONRequest(h, "POST", "/order", `{"symbol":"AAPL","side":0,"type":0,"price":15000,"amount":1}`); r.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on WAL failure, got %d", r.Code)
	}
}

func TestHandleCancelOrderAndWALFailure(t *testing.T) {
	eng, hub, wal, cleanup := setupTestServer(t)
	defer cleanup()

	placeH := handlePlaceOrder(eng, hub)
	cancelH := handleCancelOrder(eng, hub)

	rec := doJSONRequest(placeH, "POST", "/order", `{"symbol":"AAPL","side":0,"type":0,"price":15000,"amount":10}`)
	var placed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &placed)
	orderID := uint64(placed["order"].(map[string]any)["id"].(float64))

	for _, url := range []string{"/order", "/order?symbol=AAPL", "/order?symbol=AAPL&id=abc", "/order?symbol=AAPL&id=0"} {
		rec = httptest.NewRecorder()
		cancelH(rec, httptest.NewRequest("DELETE", url, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", url, rec.Code)
		}
	}

	rec = httptest.NewRecorder()
	cancelH(rec, httptest.NewRequest("DELETE", "/order?symbol=AAPL&id=999999", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	cancelH(rec, httptest.NewRequest("DELETE", fmt.Sprintf("/order?symbol=AAPL&id=%d", orderID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	rec = doJSONRequest(placeH, "POST", "/order", `{"symbol":"AAPL","side":0,"type":0,"price":15000,"amount":1}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &placed)
	orderID2 := uint64(placed["order"].(map[string]any)["id"].(float64))
	_ = wal.Close()

	rec = httptest.NewRecorder()
	cancelH(rec, httptest.NewRequest("DELETE", fmt.Sprintf("/order?symbol=AAPL&id=%d", orderID2), nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on cancel WAL failure, got %d", rec.Code)
	}
}

func TestReadEndpoints(t *testing.T) {
	eng, hub, _, cleanup := setupTestServer(t)
	defer cleanup()

	placeH := handlePlaceOrder(eng, hub)
	doJSONRequest(placeH, "POST", "/order", `{"symbol":"AAPL","side":1,"type":0,"price":15000,"amount":10}`)
	doJSONRequest(placeH, "POST", "/order", `{"symbol":"AAPL","side":0,"type":0,"price":15000,"amount":5}`)
	doJSONRequest(placeH, "POST", "/order", `{"symbol":"AAPL","side":0,"type":0,"price":14000,"amount":8}`)

	checkStatus := func(h http.HandlerFunc, target string, want int) map[string]any {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("GET", target, nil))
		if rec.Code != want {
			t.Fatalf("GET %s: got %d, want %d", target, rec.Code, want)
		}
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return m
	}

	checkStatus(handleGetOrderBook(eng), "/orderbook", http.StatusBadRequest)
	checkStatus(handleGetOrderBook(eng), "/orderbook?symbol=NOPE", http.StatusNotFound)
	book := checkStatus(handleGetOrderBook(eng), "/orderbook?symbol=AAPL", http.StatusOK)
	if len(book["bids"].([]any)) != 1 || len(book["asks"].([]any)) != 1 {
		t.Fatalf("unexpected book snapshot: %+v", book)
	}

	checkStatus(handleGetTrades(eng, hub), "/trades", http.StatusBadRequest)
	checkStatus(handleGetTrades(eng, hub), "/trades?symbol=NOPE", http.StatusNotFound)
	trades := checkStatus(handleGetTrades(eng, hub), "/trades?symbol=AAPL&limit=10", http.StatusOK)
	if len(trades["trades"].([]any)) != 1 {
		t.Fatalf("expected 1 trade, got %+v", trades)
	}

	checkStatus(handleGetOrders(eng), "/orders", http.StatusBadRequest)
	checkStatus(handleGetOrders(eng), "/orders?symbol=NOPE", http.StatusNotFound)
	orders := checkStatus(handleGetOrders(eng), "/orders?symbol=AAPL", http.StatusOK)
	if len(orders["orders"].([]any)) != 2 {
		t.Fatalf("expected 2 open orders, got %+v", orders)
	}
}

func TestWebSocketEventBroadcasts(t *testing.T) {
	eng, hub, _, cleanup := setupTestServer(t)
	defer cleanup()

	client := &Client{hub: hub, send: make(chan []byte, 10)}
	hub.register <- client
	time.Sleep(10 * time.Millisecond)

	publishOrderEvents(hub, "AAPL", []*engine.Trade{{Symbol: "AAPL", Amount: 5, Price: 15000}}, false)
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case msg := <-client.send:
			var m map[string]any
			_ = json.Unmarshal(msg, &m)
			seen[m["type"].(string)] = true
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("timed out waiting for events: %+v", seen)
		}
	}
	if !seen["trades"] || !seen["book_update"] {
		t.Fatalf("expected trades + book_update, got %+v", seen)
	}

	rec := doJSONRequest(handlePlaceOrder(eng, hub), "POST", "/order", `{"symbol":"AAPL","side":0,"type":0,"price":14000,"amount":8}`)
	var placed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &placed)
	orderID := uint64(placed["order"].(map[string]any)["id"].(float64))
	<-client.send // drain initial book_update

	cancelRec := httptest.NewRecorder()
	handleCancelOrder(eng, hub)(cancelRec, httptest.NewRequest("DELETE", fmt.Sprintf("/order?symbol=AAPL&id=%d", orderID), nil))
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel failed: %d", cancelRec.Code)
	}

	seen = map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case msg := <-client.send:
			var m map[string]any
			_ = json.Unmarshal(msg, &m)
			seen[m["type"].(string)] = true
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("timed out waiting for cancel events: %+v", seen)
		}
	}
	if !seen["order_cancelled"] || !seen["book_update"] {
		t.Fatalf("expected order_cancelled + book_update, got %+v", seen)
	}
}

func TestSimulatorAndResetEndpoints(t *testing.T) {
	eng, hub, wal, cleanup := setupTestServer(t)
	defer cleanup()
	for _, sym := range supportedSymbols {
		eng.RegisterSymbol(sym)
	}
	sim := NewMarketSimulator(eng, hub)
	defer sim.Stop()
	mux := newRouter(eng, hub, sim, wal)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/simulator/status", nil))
	var status map[string]bool
	_ = json.Unmarshal(rec.Body.Bytes(), &status)
	if status["running"] {
		t.Fatal("expected simulator initially stopped")
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/simulator/toggle", nil))
	_ = json.Unmarshal(rec.Body.Bytes(), &status)
	if !status["running"] {
		t.Fatal("expected simulator running after toggle")
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/simulator/reset", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on reset, got %d: %s", rec.Code, rec.Body.String())
	}
	if !sim.IsRunning() {
		t.Fatal("expected simulator to remain running after reset")
	}
	if nextID := eng.NextOrderID(); nextID <= 1 {
		t.Fatalf("expected seeded orders after reset, got nextID=%d", nextID)
	}
}

func TestHandleOptionsPreflight(t *testing.T) {
	req := httptest.NewRequest("OPTIONS", "/order", nil)
	req.Header.Set("Origin", "http://localhost:8080")
	req.Host = "localhost:8080"
	rec := httptest.NewRecorder()
	handleOptions(rec, req)
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:8080" {
		t.Fatalf("unexpected preflight response: %d headers=%v", rec.Code, rec.Header())
	}

	reqBad := httptest.NewRequest("OPTIONS", "/order", nil)
	reqBad.Header.Set("Origin", "http://malicious.org")
	reqBad.Host = "internal-exchange.com"
	recBad := httptest.NewRecorder()
	handleOptions(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign origin preflight, got %d", recBad.Code)
	}
}

func TestResetMarketWALFailureReturns500(t *testing.T) {
	eng, hub, wal, cleanup := setupTestServer(t)
	defer cleanup()
	for _, sym := range supportedSymbols {
		eng.RegisterSymbol(sym)
	}
	sim := NewMarketSimulator(eng, hub)
	defer sim.Stop()
	mux := newRouter(eng, hub, sim, wal)

	_ = wal.Close()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/simulator/reset", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when WAL truncate fails during reset, got %d", rec.Code)
	}
}

func TestResolveConfigHelpers(t *testing.T) {
	t.Setenv("PORT", "9090")
	if got := resolvePort(); got != "9090" {
		t.Fatalf("expected PORT override 9090, got %q", got)
	}

	t.Setenv("WAL_PATH", "/tmp/custom_wal.log")
	if got := resolveWALPath(); got != "/tmp/custom_wal.log" {
		t.Fatalf("expected WAL_PATH override, got %q", got)
	}

	if dir := resolvePublicDir(); dir == "" {
		t.Fatal("resolvePublicDir returned empty path")
	}
}
