package main

import (
	"log"
	"math/rand"
	"sync"
	"time"

	"github.com/divya-3005/matching-engine-journey/server/engine"
)

// MarketSimulator seeds initial book depth and submits periodic maker/taker orders.
type MarketSimulator struct {
	eng *engine.Engine
	hub *Hub

	mu      sync.Mutex
	running bool
	stop    chan struct{}
	done    chan struct{}
}

// NewMarketSimulator creates a MarketSimulator attached to eng and hub.
func NewMarketSimulator(eng *engine.Engine, hub *Hub) *MarketSimulator {
	return &MarketSimulator{eng: eng, hub: hub}
}

func referenceMid(symbol string) (uint64, bool) {
	switch symbol {
	case "AAPL":
		return 15000, true
	case "TSLA":
		return 24000, true
	case "BTC-USD":
		return 6400000, true
	}
	return 0, false
}

func tickSize(symbol string) uint64 {
	if symbol == "BTC-USD" {
		return 1000
	}
	return 10
}

func (sim *MarketSimulator) placeLadder(symbol string, side engine.Side, anchor uint64) {
	step := tickSize(symbol)
	for i := 1; i <= 10; i++ {
		diff := uint64(i) * step
		var price uint64
		if side == engine.Buy {
			if anchor <= diff {
				break
			}
			price = anchor - diff
		} else {
			price = anchor + diff
		}
		order := &engine.Order{
			ID:        sim.eng.NextOrderID(),
			Symbol:    symbol,
			Side:      side,
			Type:      engine.Limit,
			Price:     price,
			Amount:    uint64(5 + rand.Intn(25)),
			Timestamp: time.Now().UnixMilli(),
		}
		trades, err := sim.eng.ProcessOrder(order)
		if err != nil {
			log.Printf("simulator: ladder order %d failed: %v", order.ID, err)
			continue
		}
		publishOrderEvents(sim.hub, symbol, trades, order.Amount > 0)
	}
}

// SeedSymbol places 10 bid and 10 ask levels around symbol's reference midpoint.
func (sim *MarketSimulator) SeedSymbol(symbol string) {
	mid, ok := referenceMid(symbol)
	if !ok {
		return
	}
	sim.placeLadder(symbol, engine.Buy, mid)
	sim.placeLadder(symbol, engine.Sell, mid)
}

// SeedMarket initializes liquidity for all supported symbols.
func (sim *MarketSimulator) SeedMarket() {
	for _, sym := range supportedSymbols {
		sim.SeedSymbol(sym)
	}
}

// EnsureMarketLiquidity seeds only missing sides across registered symbols so
// state restored from WAL is preserved without injecting crossing quotes.
func (sim *MarketSimulator) EnsureMarketLiquidity() {
	for _, sym := range supportedSymbols {
		sim.EnsureLiquidity(sym)
	}
}

// EnsureLiquidity replenishes any empty book side so matching can continue.
func (sim *MarketSimulator) EnsureLiquidity(symbol string) {
	ob, ok := sim.eng.GetOrderBook(symbol)
	if !ok {
		return
	}
	bid, hasBid, ask, hasAsk := ob.TopOfBook()
	switch {
	case !hasBid && !hasAsk:
		sim.SeedSymbol(symbol)
	case !hasAsk:
		sim.placeLadder(symbol, engine.Sell, bid)
	case !hasBid:
		if ask <= tickSize(symbol) {
			if ask > 1 {
				_, _ = sim.eng.ProcessOrder(&engine.Order{
					ID:        sim.eng.NextOrderID(),
					Symbol:    symbol,
					Side:      engine.Buy,
					Type:      engine.Limit,
					Price:     1,
					Amount:    uint64(5 + rand.Intn(25)),
					Timestamp: time.Now().UnixMilli(),
				})
			}
		} else {
			sim.placeLadder(symbol, engine.Buy, ask)
		}
	}
}

// Start starts the background simulation loop if not already active.
func (sim *MarketSimulator) Start() {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	sim.startLocked()
}

func (sim *MarketSimulator) startLocked() {
	if sim.running {
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	sim.stop, sim.done, sim.running = stop, done, true
	go sim.loop(stop, done)
}

func (sim *MarketSimulator) stopAndWait() bool {
	sim.mu.Lock()
	if !sim.running {
		sim.mu.Unlock()
		return false
	}
	close(sim.stop)
	done := sim.done
	sim.running = false
	sim.mu.Unlock()
	<-done
	return true
}

// Stop halts the background simulator and waits for its goroutine to exit.
func (sim *MarketSimulator) Stop() {
	sim.stopAndWait()
}

// Toggle flips the simulator state between running and paused.
func (sim *MarketSimulator) Toggle() bool {
	sim.mu.Lock()
	if sim.running {
		close(sim.stop)
		done := sim.done
		sim.running = false
		sim.mu.Unlock()
		<-done
		return false
	}
	sim.startLocked()
	sim.mu.Unlock()
	return true
}

// IsRunning reports whether the background simulator loop is currently active.
func (sim *MarketSimulator) IsRunning() bool {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	return sim.running
}

// ResetMarket pauses simulation, truncates the WAL, clears books/history, and re-seeds from order #1.
func (sim *MarketSimulator) ResetMarket(wal *engine.WAL) error {
	wasRunning := sim.stopAndWait()

	if wal != nil {
		if err := wal.Truncate(); err != nil {
			return err
		}
	}

	sim.eng.Reset()
	sim.hub.ClearTrades()
	sim.SeedMarket()
	sim.hub.BroadcastJSON(map[string]any{"type": "market_reset"})

	if wasRunning {
		sim.Start()
	}
	return nil
}

func (sim *MarketSimulator) loop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(1200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			sim.step()
		}
	}
}

func (sim *MarketSimulator) step() {
	symbol := supportedSymbols[rand.Intn(len(supportedSymbols))]
	ob, exists := sim.eng.GetOrderBook(symbol)
	if !exists {
		return
	}

	bestBid, hasBid, bestAsk, hasAsk := ob.TopOfBook()
	if !hasBid || !hasAsk {
		sim.EnsureLiquidity(symbol)
		return
	}

	step := tickSize(symbol)
	side := engine.Side(rand.Intn(2))
	qty := uint64(1 + rand.Intn(6))

	var orderType engine.OrderType
	var price uint64

	switch {
	case bestAsk > bestBid+2*step:
		// Narrow wide spreads with a limit quote inside the spread.
		orderType = engine.Limit
		if side == engine.Buy {
			price = bestBid + step
		} else {
			price = bestAsk - step
		}
	case rand.Float32() < 0.45:
		orderType = engine.Market
		if side == engine.Buy {
			price = bestAsk
		} else {
			price = bestBid
		}
	default:
		orderType = engine.Limit
		offset := uint64(rand.Intn(3)) * step
		if side == engine.Buy {
			if bestBid > offset {
				price = bestBid - offset
			} else {
				price = 1
			}
		} else {
			price = bestAsk + offset
		}
	}

	order := &engine.Order{
		ID:        sim.eng.NextOrderID(),
		Symbol:    symbol,
		Side:      side,
		Type:      orderType,
		Price:     price,
		Amount:    qty,
		Timestamp: time.Now().UnixMilli(),
	}
	trades, err := sim.eng.ProcessOrder(order)
	if err != nil {
		log.Printf("simulator: order %d rejected: %v", order.ID, err)
		return
	}
	publishOrderEvents(sim.hub, symbol, trades, order.Type == engine.Limit && order.Amount > 0)
}
