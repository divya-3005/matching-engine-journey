package engine

import (
	"errors"
	"sort"
	"sync"
	"testing"
	"time"
)

func assertBookInvariants(tb testing.TB, ob *OrderBook) {
	tb.Helper()

	bid, hasBid, ask, hasAsk := ob.TopOfBook()
	if hasBid && hasAsk && bid >= ask {
		tb.Fatalf("crossed book: best bid %d >= best ask %d", bid, ask)
	}

	checkLevels := func(name string, levels []*PriceLevel) {
		for _, level := range levels {
			var vol uint64
			var prev *Order
			for curr := level.Head; curr != nil; curr = curr.Next {
				vol += curr.Amount
				if curr.Prev != prev {
					tb.Fatalf("%s DLL broken prev pointer at order %d", name, curr.ID)
				}
				prev = curr
			}
			if level.Tail != prev {
				tb.Fatalf("%s DLL tail mismatch at price %d", name, level.Price)
			}
			if vol != level.TotalVolume {
				tb.Fatalf("%s volume mismatch at price %d: got %d, want %d", name, level.Price, level.TotalVolume, vol)
			}
		}
	}

	checkLevels("bids", ob.Bids)
	checkLevels("asks", ob.Asks)

	for id, ord := range ob.Orders {
		if ord.ID != id {
			tb.Fatalf("order map ID mismatch: key %d != order %d", id, ord.ID)
		}
		if ord.Amount == 0 {
			tb.Fatalf("resting order %d has zero remaining amount", id)
		}
	}
}

func TestFullMatch(t *testing.T) {
	ob := NewOrderBook("AAPL")

	trades, err := ob.ProcessOrder(&Order{ID: 1, Symbol: "AAPL", Side: Sell, Price: 100, Amount: 10})
	if err != nil || len(trades) != 0 {
		t.Fatalf("resting ask failed: trades=%d err=%v", len(trades), err)
	}

	trades, err = ob.ProcessOrder(&Order{ID: 2, Symbol: "AAPL", Side: Buy, Price: 100, Amount: 10})
	if err != nil || len(trades) != 1 {
		t.Fatalf("expected 1 trade, got trades=%d err=%v", len(trades), err)
	}
	if trades[0].MakerOrderID != 1 || trades[0].TakerOrderID != 2 || trades[0].Amount != 10 || trades[0].Price != 100 {
		t.Fatalf("unexpected trade: %+v", trades[0])
	}
	if len(ob.Orders) != 0 {
		t.Fatalf("expected empty book, got %d resting orders", len(ob.Orders))
	}
}

func TestPartialFillAndFIFO(t *testing.T) {
	ob := NewOrderBook("AAPL")

	if _, err := ob.ProcessOrder(&Order{ID: 1, Symbol: "AAPL", Side: Sell, Price: 100, Amount: 10, Timestamp: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.ProcessOrder(&Order{ID: 2, Symbol: "AAPL", Side: Sell, Price: 100, Amount: 10, Timestamp: 2}); err != nil {
		t.Fatal(err)
	}

	trades, err := ob.ProcessOrder(&Order{ID: 3, Symbol: "AAPL", Side: Buy, Price: 100, Amount: 15, Timestamp: 3})
	if err != nil || len(trades) != 2 {
		t.Fatalf("expected 2 FIFO trades, got trades=%d err=%v", len(trades), err)
	}
	if trades[0].MakerOrderID != 1 || trades[0].Amount != 10 {
		t.Fatalf("first fill violated FIFO: %+v", trades[0])
	}
	if trades[1].MakerOrderID != 2 || trades[1].Amount != 5 {
		t.Fatalf("second fill mismatch: %+v", trades[1])
	}

	rem, exists := ob.Orders[2]
	if !exists || rem.Amount != 5 {
		t.Fatalf("expected order 2 to rest with 5 units, got exists=%v order=%+v", exists, rem)
	}
}

func TestCancelOrder(t *testing.T) {
	ob := NewOrderBook("AAPL")

	if _, err := ob.ProcessOrder(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Price: 100, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	if err := ob.CancelOrder(1); err != nil {
		t.Fatalf("cancel failed: %v", err)
	}
	if len(ob.Orders) != 0 || len(ob.Bids) != 0 {
		t.Fatalf("expected empty book after cancel, got orders=%d bids=%d", len(ob.Orders), len(ob.Bids))
	}
	if err := ob.CancelOrder(1); !errors.Is(err, ErrOrderNotFound) {
		t.Fatalf("expected ErrOrderNotFound on second cancel, got %v", err)
	}
}

func TestDuplicateOrderID(t *testing.T) {
	ob := NewOrderBook("AAPL")

	if _, err := ob.ProcessOrder(&Order{ID: 42, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.ProcessOrder(&Order{ID: 42, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 105, Amount: 5}); !errors.Is(err, ErrDuplicateOrderID) {
		t.Fatalf("expected ErrDuplicateOrderID, got %v", err)
	}

	resting, exists := ob.Orders[42]
	if !exists || resting.Price != 100 || resting.Amount != 10 {
		t.Fatalf("original order mutated: %+v", resting)
	}
}

func TestMarketOrder(t *testing.T) {
	ob := NewOrderBook("AAPL")

	if _, err := ob.ProcessOrder(&Order{ID: 1, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 100, Amount: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.ProcessOrder(&Order{ID: 2, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 105, Amount: 10}); err != nil {
		t.Fatal(err)
	}

	trades, err := ob.ProcessOrder(&Order{ID: 3, Symbol: "AAPL", Side: Buy, Type: Market, Amount: 12})
	if err != nil || len(trades) != 2 {
		t.Fatalf("expected 2 trades, got trades=%d err=%v", len(trades), err)
	}
	if trades[0].MakerOrderID != 1 || trades[0].Amount != 5 || trades[0].Price != 100 {
		t.Fatalf("trade 0 mismatch: %+v", trades[0])
	}
	if trades[1].MakerOrderID != 2 || trades[1].Amount != 7 || trades[1].Price != 105 {
		t.Fatalf("trade 1 mismatch: %+v", trades[1])
	}

	if rem, ok := ob.Orders[2]; !ok || rem.Amount != 3 {
		t.Fatalf("expected order 2 to have 3 units left, got %+v", rem)
	}
	if _, ok := ob.Orders[3]; ok {
		t.Fatalf("market order remainder should never rest on book")
	}
}

func TestConcurrentOrders(t *testing.T) {
	ob := NewOrderBook("AAPL")
	const goroutines = 16
	const ordersPerRoutine = 200

	var wg sync.WaitGroup
	wg.Add(goroutines)

	for g := 0; g < goroutines; g++ {
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < ordersPerRoutine; i++ {
				id := uint64(gid*100000 + i + 1)
				side := Buy
				if i%2 == 0 {
					side = Sell
				}
				_, _ = ob.ProcessOrder(&Order{
					ID:     id,
					Symbol: "AAPL",
					Side:   side,
					Type:   Limit,
					Price:  uint64(100 + (i % 20)),
					Amount: 5,
				})
				if i%10 == 0 {
					ob.GetSnapshot()
					ob.TopOfBook()
				}
				if i%4 == 0 {
					_ = ob.CancelOrder(id)
				}
			}
		}(g)
	}

	wg.Wait()
	assertBookInvariants(t, ob)
}

func TestOrderValidationAndSafety(t *testing.T) {
	ob := NewOrderBook("AAPL")

	invalid := []struct {
		name  string
		order *Order
	}{
		{"nil order", nil},
		{"zero ID", &Order{ID: 0, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 10}},
		{"symbol mismatch", &Order{ID: 1, Symbol: "TSLA", Side: Buy, Type: Limit, Price: 100, Amount: 10}},
		{"invalid side", &Order{ID: 1, Symbol: "AAPL", Side: Side(9), Type: Limit, Price: 100, Amount: 10}},
		{"invalid type", &Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: OrderType(9), Price: 100, Amount: 10}},
		{"zero amount", &Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 0}},
		{"oversized amount", &Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: MaxOrderAmount + 1}},
		{"zero limit price", &Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 0, Amount: 10}},
		{"oversized limit price", &Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: MaxOrderPrice + 1, Amount: 10}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ob.ProcessOrder(tc.order); !errors.Is(err, ErrInvalidOrder) {
				t.Fatalf("expected ErrInvalidOrder, got %v", err)
			}
		})
	}

	pl := NewPriceLevel(100)
	o1 := &Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 10}
	o2 := &Order{ID: 2, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 20}
	pl.AddOrder(o1)
	pl.AddOrder(o2)

	pl.RemoveOrder(&Order{ID: 3, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 50})
	pl.RemoveOrder(&Order{ID: 4, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 200, Amount: 10})

	if pl.Head != o1 || pl.Tail != o2 || pl.TotalVolume != 30 {
		t.Fatalf("invalid remove corrupted price level: head=%v tail=%v vol=%d", pl.Head, pl.Tail, pl.TotalVolume)
	}
}

func TestEngineMultiSymbolConcurrency(t *testing.T) {
	eng := NewEngine()
	symbols := []string{"AAPL", "TSLA", "BTC-USD"}
	for _, sym := range symbols {
		eng.RegisterSymbol(sym)
	}

	var wg sync.WaitGroup
	for _, sym := range symbols {
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func(symbol string) {
				defer wg.Done()
				for i := 0; i < 100; i++ {
					id := eng.NextOrderID()
					side := Buy
					if i%2 == 0 {
						side = Sell
					}
					_, _ = eng.ProcessOrder(&Order{
						ID:     id,
						Symbol: symbol,
						Side:   side,
						Type:   Limit,
						Price:  uint64(1000 + (i % 15)),
						Amount: 3,
					})
					if i%5 == 0 {
						eng.GetOpenOrders(symbol)
					}
					if i%3 == 0 {
						_ = eng.CancelOrder(symbol, id)
					}
				}
			}(sym)
		}
	}
	wg.Wait()

	for _, sym := range symbols {
		ob, _ := eng.GetOrderBook(sym)
		assertBookInvariants(t, ob)
	}
}

func TestOrderBookWALErrorAndEngineReset(t *testing.T) {
	wal, err := OpenWAL(t.TempDir() + "/engine_wal.log")
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine()
	eng.RegisterSymbol("AAPL")
	eng.SetWAL(wal)

	if _, err := eng.ProcessOrder(&Order{ID: eng.NextOrderID(), Symbol: "AAPL", Side: Buy, Type: Limit, Price: 15000, Amount: 10}); err != nil {
		t.Fatal(err)
	}

	_ = wal.Close()

	failedID := eng.NextOrderID()
	if _, err := eng.ProcessOrder(&Order{ID: failedID, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 15000, Amount: 5}); !errors.Is(err, ErrWAL) {
		t.Fatalf("expected ErrWAL on broken WAL placement, got %v", err)
	}
	if err := eng.CancelOrder("AAPL", 1); !errors.Is(err, ErrWAL) {
		t.Fatalf("expected ErrWAL on broken WAL cancel, got %v", err)
	}

	ob, _ := eng.GetOrderBook("AAPL")
	if len(ob.Orders) != 1 || ob.Orders[1].Amount != 10 {
		t.Fatalf("resting order mutated despite WAL failure: %+v", ob.Orders)
	}
	if _, seen := ob.seenOrders[failedID]; seen {
		t.Fatalf("failed WAL order ID %d must not remain in seenOrders", failedID)
	}

	wal2, err := OpenWAL(t.TempDir() + "/reset_wal.log")
	if err != nil {
		t.Fatal(err)
	}
	defer wal2.Close()
	eng.SetWAL(wal2)
	eng.Reset()

	obReset, _ := eng.GetOrderBook("AAPL")
	if len(obReset.Orders) != 0 {
		t.Fatalf("expected empty book after reset, got %d orders", len(obReset.Orders))
	}
	if id := eng.NextOrderID(); id != 1 {
		t.Fatalf("expected NextOrderID reset to 1, got %d", id)
	}
}

func TestSeenRingBoundsAndEviction(t *testing.T) {
	ob := NewOrderBook("AAPL")

	// Place resting order #1 and keep it active on the book across >maxSeenOrders updates.
	if _, err := ob.ProcessOrder(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 5}); err != nil {
		t.Fatal(err)
	}
	// Pre-populate remainder of the ring directly so we can assert wrap-around eviction cleanly in milliseconds.
	for id := uint64(2); id <= maxSeenOrders; id++ {
		ob.recordSeen(id)
	}
	if len(ob.seenOrders) != maxSeenOrders {
		t.Fatalf("expected %d tracked IDs, got %d", maxSeenOrders, len(ob.seenOrders))
	}

	// Next recorded ID must evict order #1 from seenOrders without dropping map bounds.
	ob.recordSeen(maxSeenOrders + 1)
	if len(ob.seenOrders) != maxSeenOrders {
		t.Fatalf("expected seenOrders capped at %d, got %d", maxSeenOrders, len(ob.seenOrders))
	}
	if _, stillInSeen := ob.seenOrders[1]; stillInSeen {
		t.Fatal("expected oldest ID 1 evicted from seenOrders")
	}
	// Even after eviction from seenOrders, active resting order #1 remains guarded by ob.Orders.
	if _, err := ob.ProcessOrder(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 5}); !errors.Is(err, ErrDuplicateOrderID) {
		t.Fatalf("expected active order #1 to reject duplicate ID, got %v", err)
	}
	// Order #2 was evicted and is inactive, so seenOrders stays strictly bounded as new orders arrive.
	ob.recordSeen(maxSeenOrders + 2)
	if _, stillInSeen := ob.seenOrders[2]; stillInSeen {
		t.Fatal("expected inactive ID 2 evicted from seenOrders")
	}
}

func TestDuplicateOrderIDAfterExecutionAndCancel(t *testing.T) {
	ob := NewOrderBook("AAPL")

	if _, err := ob.ProcessOrder(&Order{ID: 100, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 15000, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.ProcessOrder(&Order{ID: 101, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 15000, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.ProcessOrder(&Order{ID: 100, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 14000, Amount: 5}); !errors.Is(err, ErrDuplicateOrderID) {
		t.Fatalf("expected ErrDuplicateOrderID for executed order 100, got %v", err)
	}
	if _, err := ob.ProcessOrder(&Order{ID: 101, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 16000, Amount: 5}); !errors.Is(err, ErrDuplicateOrderID) {
		t.Fatalf("expected ErrDuplicateOrderID for executed order 101, got %v", err)
	}

	if _, err := ob.ProcessOrder(&Order{ID: 200, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 14000, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	if err := ob.CancelOrder(200); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.ProcessOrder(&Order{ID: 200, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 14000, Amount: 5}); !errors.Is(err, ErrDuplicateOrderID) {
		t.Fatalf("expected ErrDuplicateOrderID for cancelled order 200, got %v", err)
	}
}

func TestGetOpenOrders(t *testing.T) {
	eng := NewEngine()
	eng.RegisterSymbol("AAPL")

	_, _ = eng.ProcessOrder(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 14000, Amount: 5, Timestamp: 1000})
	_, _ = eng.ProcessOrder(&Order{ID: 2, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 14500, Amount: 10, Timestamp: 2000})
	_, _ = eng.ProcessOrder(&Order{ID: 3, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 15500, Amount: 8, Timestamp: 3000})

	orders, ok := eng.GetOpenOrders("AAPL")
	if !ok || len(orders) != 3 {
		t.Fatalf("expected 3 open orders, got ok=%v len=%d", ok, len(orders))
	}
	if _, ok := eng.GetOpenOrders("UNKNOWN"); ok {
		t.Fatalf("expected unknown symbol to return ok=false")
	}
}

func TestSelfTradePrevention(t *testing.T) {
	ob := NewOrderBook("AAPL")

	if _, err := ob.ProcessOrder(&Order{ID: 1, TraderID: 42, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 100, Amount: 10}); err != nil {
		t.Fatal(err)
	}

	trades, err := ob.ProcessOrder(&Order{ID: 2, TraderID: 99, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 4})
	if err != nil || len(trades) != 1 || trades[0].Amount != 4 {
		t.Fatalf("expected match for distinct trader, got trades=%v err=%v", trades, err)
	}

	stpTrades, err := ob.ProcessOrder(&Order{ID: 3, TraderID: 42, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 6})
	if err != nil || len(stpTrades) != 0 {
		t.Fatalf("expected STP cancel-taker with 0 trades, got trades=%v err=%v", stpTrades, err)
	}
	if ob.Orders[1].Amount != 6 {
		t.Fatalf("resting order volume changed after STP: got %d", ob.Orders[1].Amount)
	}
	if _, exists := ob.Orders[3]; exists {
		t.Fatalf("STP-cancelled aggressor should not rest on the book")
	}
}

func BenchmarkProcessOrder(b *testing.B) {
	ob := NewOrderBook("AAPL")
	nextID := uint64(1)
	for i := 0; i < 1000; i++ {
		_, _ = ob.ProcessOrder(&Order{
			ID: nextID, Symbol: "AAPL", Side: Sell,
			Price: uint64(100 + (i % 10)), Amount: 10, Timestamp: int64(i),
		})
		nextID++
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		trades, err := ob.ProcessOrder(&Order{
			ID: nextID, Symbol: "AAPL", Side: Buy, Type: Limit,
			Price: 105, Amount: 1, Timestamp: int64(i),
		})
		nextID++
		if err != nil || len(trades) != 1 {
			b.Fatalf("iteration %d: buy must match one resting ask (err=%v, trades=%d)", i, err, len(trades))
		}
		// Replenish the consumed ask unit at the traded price to hold book shape constant.
		if _, err := ob.ProcessOrder(&Order{
			ID: nextID, Symbol: "AAPL", Side: Sell, Type: Limit,
			Price: trades[0].Price, Amount: 1, Timestamp: int64(i),
		}); err != nil {
			b.Fatal(err)
		}
		nextID++
	}
}

func BenchmarkProcessOrderWithWAL(b *testing.B) {
	wal, err := OpenWAL(b.TempDir() + "/bench_wal.log")
	if err != nil {
		b.Fatal(err)
	}
	defer wal.Close()

	ob := NewOrderBook("AAPL")
	ob.SetWAL(wal)
	nextID := uint64(1)
	for i := 0; i < 1000; i++ {
		_, _ = ob.ProcessOrder(&Order{
			ID: nextID, Symbol: "AAPL", Side: Sell,
			Price: uint64(100 + (i % 10)), Amount: 10, Timestamp: int64(i),
		})
		nextID++
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		trades, err := ob.ProcessOrder(&Order{
			ID: nextID, Symbol: "AAPL", Side: Buy, Type: Limit,
			Price: 105, Amount: 1, Timestamp: int64(i),
		})
		nextID++
		if err != nil || len(trades) != 1 {
			b.Fatalf("iteration %d: buy must match one resting ask (err=%v, trades=%d)", i, err, len(trades))
		}
		if _, err := ob.ProcessOrder(&Order{
			ID: nextID, Symbol: "AAPL", Side: Sell, Type: Limit,
			Price: trades[0].Price, Amount: 1, Timestamp: int64(i),
		}); err != nil {
			b.Fatal(err)
		}
		nextID++
	}
}

func TestOrderLatencyDistribution(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping latency distribution test in short mode")
	}

	ob := NewOrderBook("AAPL")
	nextID := uint64(1)
	for i := 0; i < 500; i++ {
		_, _ = ob.ProcessOrder(&Order{
			ID: nextID, Symbol: "AAPL", Side: Sell,
			Price: uint64(100 + (i % 20)), Amount: 50, Timestamp: int64(i),
		})
		nextID++
	}

	const samples = 100_000
	latencies := make([]int64, samples)

	for i := 0; i < samples; i++ {
		order := &Order{ID: nextID, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 110, Amount: 1}
		nextID++

		start := time.Now()
		trades, err := ob.ProcessOrder(order)
		latencies[i] = time.Since(start).Nanoseconds()

		if err != nil || len(trades) != 1 {
			t.Fatalf("unexpected matching failure: %v", err)
		}
		_, _ = ob.ProcessOrder(&Order{ID: nextID, Symbol: "AAPL", Side: Sell, Type: Limit, Price: trades[0].Price, Amount: 1})
		nextID++
	}

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })

	p50 := latencies[int(float64(samples)*0.50)]
	p90 := latencies[int(float64(samples)*0.90)]
	p99 := latencies[int(float64(samples)*0.99)]
	p999 := latencies[int(float64(samples)*0.999)]
	maxLat := latencies[samples-1]

	t.Logf("=== Matching Latency Distribution (N=%d) ===", samples)
	t.Logf("  p50   : %d ns", p50)
	t.Logf("  p90   : %d ns", p90)
	t.Logf("  p99   : %d ns", p99)
	t.Logf("  p99.9 : %d ns", p999)
	t.Logf("  max   : %d ns", maxLat)

	if p99 > 10_000 {
		t.Errorf("p99 latency exceeded 10us SLA: got %d ns", p99)
	}
}

func FuzzOrderMatchingInvariants(f *testing.F) {
	f.Add(uint8(0), uint8(0), uint8(0), uint64(100), uint64(10), uint8(0))
	f.Add(uint8(0), uint8(1), uint8(0), uint64(105), uint64(15), uint8(1))
	f.Add(uint8(0), uint8(0), uint8(1), uint64(0), uint64(5), uint8(2))
	f.Add(uint8(1), uint8(0), uint8(0), uint64(100), uint64(1), uint8(0))

	ob := NewOrderBook("AAPL")
	nextID := uint64(1)

	f.Fuzz(func(t *testing.T, op uint8, rawSide uint8, rawType uint8, rawPrice uint64, rawAmount uint64, trader uint8) {
		// Periodically exercise cancellations alongside order placement and STP.
		if op%5 == 0 && nextID > 1 {
			_ = ob.CancelOrder((rawPrice % nextID) + 1)
		} else {
			order := &Order{
				ID:        nextID,
				TraderID:  uint64(trader % 4),
				Symbol:    "AAPL",
				Side:      Side(rawSide % 2),
				Type:      OrderType(rawType % 2),
				Price:     (rawPrice % 1000) + 1,
				Amount:    (rawAmount % 500) + 1,
				Timestamp: time.Now().UnixMilli(),
			}
			nextID++
			_, _ = ob.ProcessOrder(order)
		}

		assertBookInvariants(t, ob)
	})
}
