package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/divya-3005/matching-engine-journey/server/engine"
)

func setupTestSimulator(t *testing.T) (*MarketSimulator, *engine.Engine, *Hub, func()) {
	t.Helper()
	eng := engine.NewEngine()
	hub := NewHub()
	go hub.Run()

	sim := NewMarketSimulator(eng, hub)
	return sim, eng, hub, func() {
		sim.Stop()
		hub.Stop()
	}
}

func TestSimulatorSeedSymbolAndMarket(t *testing.T) {
	sim, eng, _, cleanup := setupTestSimulator(t)
	defer cleanup()

	for _, sym := range supportedSymbols {
		eng.RegisterSymbol(sym)
	}
	sim.SeedMarket()

	for _, sym := range supportedSymbols {
		ob, ok := eng.GetOrderBook(sym)
		if !ok {
			t.Fatalf("missing book for %s", sym)
		}
		bids, asks := ob.GetSnapshot()
		if len(bids) != 10 || len(asks) != 10 {
			t.Fatalf("%s expected 10/10 seeded levels, got %d/%d", sym, len(bids), len(asks))
		}
	}

	sim.SeedSymbol("UNKNOWN")
	if _, exists := eng.GetOrderBook("UNKNOWN"); exists {
		t.Fatal("unsupported symbol should not be registered")
	}
}

func TestSimulatorStartStopAndRapidToggle(t *testing.T) {
	sim, eng, _, cleanup := setupTestSimulator(t)
	defer cleanup()

	for _, sym := range supportedSymbols {
		eng.RegisterSymbol(sym)
	}
	sim.SeedMarket()

	if sim.IsRunning() {
		t.Fatal("expected simulator stopped initially")
	}
	if !sim.Toggle() || !sim.IsRunning() {
		t.Fatal("expected simulator running after toggle")
	}
	sim.Start() // idempotent when already running
	if !sim.IsRunning() {
		t.Fatal("expected simulator to remain running")
	}
	if sim.Toggle() || sim.IsRunning() {
		t.Fatal("expected simulator stopped after second toggle")
	}

	for i := 0; i < 20; i++ {
		sim.Toggle()
	}
	if sim.IsRunning() {
		t.Fatal("expected simulator stopped after even toggle count")
	}
}

func TestSimulatorLiveOrderExecution(t *testing.T) {
	sim, eng, hub, cleanup := setupTestSimulator(t)
	defer cleanup()

	for _, sym := range supportedSymbols {
		eng.RegisterSymbol(sym)
	}
	sim.SeedMarket()

	client := &Client{hub: hub, send: make(chan []byte, 100)}
	hub.register <- client
	time.Sleep(10 * time.Millisecond)

	sim.Start()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case msg := <-client.send:
			var event map[string]any
			if err := json.Unmarshal(msg, &event); err == nil && event["type"] == "trades" {
				sim.Stop()
				return
			}
		case <-timeout:
			t.Fatal("timed out waiting for simulated trade broadcast")
		}
	}
}

func TestSimulatorRefillsEmptySide(t *testing.T) {
	sim, eng, _, cleanup := setupTestSimulator(t)
	defer cleanup()
	eng.RegisterSymbol("AAPL")
	sim.placeLadder("AAPL", engine.Buy, 15000)

	sim.EnsureLiquidity("AAPL")

	ob, _ := eng.GetOrderBook("AAPL")
	bid, hasBid, ask, hasAsk := ob.TopOfBook()
	if !hasBid || !hasAsk || ask <= bid {
		t.Fatalf("unexpected top of book after refill: hasBid=%v (%d) hasAsk=%v (%d)", hasBid, bid, hasAsk, ask)
	}
}

func TestSimulatorNarrowsWideSpread(t *testing.T) {
	sim, eng, _, cleanup := setupTestSimulator(t)
	defer cleanup()
	eng.RegisterSymbol("AAPL")

	ob, _ := eng.GetOrderBook("AAPL")
	_, _ = ob.ProcessOrder(&engine.Order{ID: 1, Symbol: "AAPL", Side: engine.Buy, Type: engine.Limit, Price: 14000, Amount: 10})
	_, _ = ob.ProcessOrder(&engine.Order{ID: 2, Symbol: "AAPL", Side: engine.Sell, Type: engine.Limit, Price: 16000, Amount: 10})
	eng.SetMinOrderID(2)

	for i := 0; i < 20; i++ {
		sim.step()
	}

	bid, hasBid, ask, hasAsk := ob.TopOfBook()
	if !hasBid || !hasAsk {
		t.Fatal("expected both sides present")
	}
	if bid < 14000 || ask > 16000 || ask-bid >= 2000 {
		t.Fatalf("expected narrowed spread within [14000,16000], got bid=%d ask=%d", bid, ask)
	}
}

func TestSimulatorEnsureMarketPreservesRecoveredBook(t *testing.T) {
	sim, eng, _, cleanup := setupTestSimulator(t)
	defer cleanup()

	for _, sym := range supportedSymbols {
		eng.RegisterSymbol(sym)
	}

	// Simulate WAL recovery leaving AAPL at a shifted price ($152.00 / $152.10) while TSLA/BTC-USD are empty.
	_, _ = eng.ProcessOrder(&engine.Order{ID: 1, Symbol: "AAPL", Side: engine.Buy, Type: engine.Limit, Price: 15200, Amount: 12})
	_, _ = eng.ProcessOrder(&engine.Order{ID: 2, Symbol: "AAPL", Side: engine.Sell, Type: engine.Limit, Price: 15210, Amount: 15})
	eng.SetMinOrderID(2)

	sim.EnsureMarketLiquidity()

	aapl, _ := eng.GetOrderBook("AAPL")
	bids, asks := aapl.GetSnapshot()
	if len(bids) != 1 || bids[0].Price != 15200 || len(asks) != 1 || asks[0].Price != 15210 {
		t.Fatalf("EnsureMarketLiquidity clobbered recovered AAPL book: bids=%v asks=%v", bids, asks)
	}

	tsla, _ := eng.GetOrderBook("TSLA")
	tBids, tAsks := tsla.GetSnapshot()
	if len(tBids) != 10 || len(tAsks) != 10 {
		t.Fatalf("expected empty TSLA book to be seeded cleanly, got bids=%d asks=%d", len(tBids), len(tAsks))
	}
}
