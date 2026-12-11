package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/divya-3005/matching-engine-journey/server/engine"
)

var supportedSymbols = []string{"AAPL", "TSLA", "BTC-USD"}

func resolvePublicDir() string {
	if info, err := os.Stat("./public"); err == nil && info.IsDir() {
		return "./public"
	}
	if info, err := os.Stat("./server/public"); err == nil && info.IsDir() {
		return "./server/public"
	}
	return "./public"
}

func resolvePort() string {
	if p := os.Getenv("PORT"); p != "" {
		return p
	}
	if l, err := net.Listen("tcp4", ":8080"); err == nil {
		_ = l.Close()
		return "8080"
	}
	return "8081"
}

func resolveWALPath() string {
	if p := os.Getenv("WAL_PATH"); p != "" {
		return p
	}
	if info, err := os.Stat("./server"); err == nil && info.IsDir() {
		return "server/wal.log"
	}
	return "wal.log"
}

func main() {
	eng := engine.NewEngine()
	for _, sym := range supportedSymbols {
		eng.RegisterSymbol(sym)
	}

	wal, err := engine.OpenWAL(resolveWALPath())
	if err != nil {
		log.Fatalf("failed to open WAL: %v", err)
	}
	maxID, err := wal.Recover(eng)
	if err != nil {
		_ = wal.Close()
		log.Fatalf("WAL recovery failed, refusing to start: %v", err)
	}
	log.Printf("WAL recovery complete (highest order ID: %d)", maxID)
	eng.SetWAL(wal)

	hub := NewHub()
	go hub.Run()

	sim := NewMarketSimulator(eng, hub)
	sim.EnsureMarketLiquidity()
	sim.Start()
	log.Println("Market simulator active")

	mux := newRouter(eng, hub, sim, wal)
	port := resolvePort()
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serverErr := make(chan error, 1)
	go func() { serverErr <- srv.ListenAndServe() }()
	log.Printf("Order Matching Engine listening on http://localhost:%s", port)

	exitCode := 0
	select {
	case <-ctx.Done():
		log.Println("shutdown signal received")
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("HTTP server error: %v", err)
			exitCode = 1
		}
	}

	// Shut down in dependency order: stop HTTP ingress, stop simulator, flush WS hub, close WAL.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP shutdown: %v", err)
	}
	sim.Stop()
	hub.Stop()
	if err := wal.Close(); err != nil {
		log.Printf("WAL close: %v", err)
		exitCode = 1
	}
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}

func newRouter(eng *engine.Engine, hub *Hub, sim *MarketSimulator, wal *engine.WAL) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("OPTIONS /order", handleOptions)
	mux.HandleFunc("OPTIONS /simulator/toggle", handleOptions)
	mux.HandleFunc("OPTIONS /simulator/reset", handleOptions)

	mux.HandleFunc("POST /order", requireAllowedOrigin(handlePlaceOrder(eng, hub)))
	mux.HandleFunc("DELETE /order", requireAllowedOrigin(handleCancelOrder(eng, hub)))
	mux.HandleFunc("GET /orderbook", handleGetOrderBook(eng))
	mux.HandleFunc("GET /trades", handleGetTrades(eng, hub))
	mux.HandleFunc("GET /orders", handleGetOrders(eng))
	mux.HandleFunc("/ws", handleWebSocket(hub))

	mux.HandleFunc("POST /simulator/toggle", requireAllowedOrigin(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]bool{"running": sim.Toggle()})
	}))
	mux.HandleFunc("POST /simulator/reset", requireAllowedOrigin(func(w http.ResponseWriter, r *http.Request) {
		if err := sim.ResetMarket(wal); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"success": true, "message": "market reset complete"})
	}))
	mux.HandleFunc("GET /simulator/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]bool{"running": sim.IsRunning()})
	})

	fileServer := http.FileServer(http.Dir(resolvePublicDir()))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		fileServer.ServeHTTP(w, r)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func requireAllowedOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedOrigin(r) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		next(w, r)
	}
}

func handleOptions(w http.ResponseWriter, r *http.Request) {
	if !isAllowedOrigin(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "POST, DELETE, GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	}
	w.WriteHeader(http.StatusNoContent)
}

func isJSONRequest(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

func writeEngineError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, engine.ErrInvalidOrder):
		status = http.StatusBadRequest
	case errors.Is(err, engine.ErrUnknownSymbol), errors.Is(err, engine.ErrOrderNotFound):
		status = http.StatusNotFound
	case errors.Is(err, engine.ErrDuplicateOrderID):
		status = http.StatusConflict
	case errors.Is(err, engine.ErrWAL):
		status = http.StatusServiceUnavailable
	}
	http.Error(w, err.Error(), status)
}

func orderStatus(orderType engine.OrderType, requested, filled uint64) string {
	remaining := requested - filled
	if remaining == 0 {
		return "FILLED"
	}
	if orderType == engine.Market {
		if filled == 0 {
			return "UNFILLED"
		}
		return "PARTIALLY_FILLED"
	}
	if filled == 0 {
		return "RESTING"
	}
	return "PARTIALLY_FILLED_RESTING"
}

func publishOrderEvents(hub *Hub, symbol string, trades []*engine.Trade, rested bool) {
	if len(trades) > 0 {
		hub.RecordTrades(symbol, trades)
		hub.BroadcastJSON(map[string]any{
			"type":   "trades",
			"symbol": symbol,
			"data":   trades,
		})
	}
	if len(trades) > 0 || rested {
		hub.BroadcastJSON(map[string]any{
			"type":   "book_update",
			"symbol": symbol,
		})
	}
}

func handleWebSocket(hub *Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("websocket upgrade failed: %v", err)
			return
		}
		client := &Client{
			hub:  hub,
			conn: conn,
			send: make(chan []byte, sendBufferSize),
		}
		select {
		case hub.register <- client:
		case <-hub.stop:
			_ = conn.Close()
			return
		}
		go client.writePump()
		go client.readPump()
	}
}

func handlePlaceOrder(eng *engine.Engine, hub *Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isJSONRequest(r) {
			http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

		var order engine.Order
		if err := json.NewDecoder(r.Body).Decode(&order); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if order.ID != 0 {
			http.Error(w, "id must not be supplied; the server assigns order IDs", http.StatusBadRequest)
			return
		}

		order.ID = eng.NextOrderID()
		order.Timestamp = time.Now().UnixMilli()
		submitted := order // Snapshot submitted fields before matching decrements order.Amount.

		trades, err := eng.ProcessOrder(&order)
		if err != nil {
			writeEngineError(w, err)
			return
		}

		var filled uint64
		for _, t := range trades {
			filled += t.Amount
		}
		remaining := submitted.Amount - filled

		publishOrderEvents(hub, order.Symbol, trades, remaining > 0 && order.Type == engine.Limit)

		writeJSON(w, map[string]any{
			"order":            submitted,
			"trades":           trades,
			"requested_amount": submitted.Amount,
			"filled_amount":    filled,
			"remaining_amount": remaining,
			"status":           orderStatus(order.Type, submitted.Amount, filled),
		})
	}
}

func handleCancelOrder(eng *engine.Engine, hub *Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		symbol := r.URL.Query().Get("symbol")
		idStr := r.URL.Query().Get("id")
		if symbol == "" || idStr == "" {
			http.Error(w, "query params 'symbol' and 'id' are required", http.StatusBadRequest)
			return
		}

		orderID, err := strconv.ParseUint(idStr, 10, 64)
		if err != nil || orderID == 0 {
			http.Error(w, "query param 'id' must be a positive integer", http.StatusBadRequest)
			return
		}

		if err := eng.CancelOrder(symbol, orderID); err != nil {
			writeEngineError(w, err)
			return
		}

		hub.BroadcastJSON(map[string]any{
			"type":     "order_cancelled",
			"symbol":   symbol,
			"order_id": orderID,
		})
		hub.BroadcastJSON(map[string]any{
			"type":   "book_update",
			"symbol": symbol,
		})

		writeJSON(w, map[string]any{
			"success":  true,
			"order_id": orderID,
		})
	}
}

func handleGetOrderBook(eng *engine.Engine) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		symbol := r.URL.Query().Get("symbol")
		if symbol == "" {
			http.Error(w, "query param 'symbol' is required", http.StatusBadRequest)
			return
		}
		ob, exists := eng.GetOrderBook(symbol)
		if !exists {
			http.Error(w, "symbol not found", http.StatusNotFound)
			return
		}
		bids, asks := ob.GetSnapshot()
		writeJSON(w, map[string]any{
			"symbol": symbol,
			"bids":   bids,
			"asks":   asks,
		})
	}
}

func handleGetTrades(eng *engine.Engine, hub *Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		symbol := r.URL.Query().Get("symbol")
		if symbol == "" {
			http.Error(w, "query param 'symbol' is required", http.StatusBadRequest)
			return
		}
		if _, exists := eng.GetOrderBook(symbol); !exists {
			http.Error(w, "symbol not found", http.StatusNotFound)
			return
		}
		trades := hub.GetRecentTrades(symbol)
		if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
			if n, err := strconv.Atoi(limitStr); err == nil && n > 0 && n < len(trades) {
				trades = trades[len(trades)-n:]
			}
		}
		writeJSON(w, map[string]any{
			"symbol": symbol,
			"trades": trades,
		})
	}
}

func handleGetOrders(eng *engine.Engine) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		symbol := r.URL.Query().Get("symbol")
		if symbol == "" {
			http.Error(w, "query param 'symbol' is required", http.StatusBadRequest)
			return
		}
		orders, exists := eng.GetOpenOrders(symbol)
		if !exists {
			http.Error(w, "symbol not found", http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{
			"symbol": symbol,
			"orders": orders,
		})
	}
}
