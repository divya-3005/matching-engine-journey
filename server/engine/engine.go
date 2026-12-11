package engine

import (
	"fmt"
	"sync"
	"sync/atomic"
)

// Engine routes orders across per-symbol OrderBooks and issues monotonic order IDs.
type Engine struct {
	mu          sync.RWMutex
	orderBooks  map[string]*OrderBook
	nextOrderID uint64
	wal         *WAL
}

// NewEngine creates an empty matching engine.
func NewEngine() *Engine {
	return &Engine{
		orderBooks: make(map[string]*OrderBook),
	}
}

// SetWAL attaches a WAL to all current and future symbol books.
func (e *Engine) SetWAL(wal *WAL) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.wal = wal
	for _, ob := range e.orderBooks {
		ob.SetWAL(wal)
	}
}

// Reset clears every symbol book and resets the order ID sequence back to 0.
func (e *Engine) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()

	atomic.StoreUint64(&e.nextOrderID, 0)
	for sym := range e.orderBooks {
		ob := NewOrderBook(sym)
		if e.wal != nil {
			ob.SetWAL(e.wal)
		}
		e.orderBooks[sym] = ob
	}
}

// NextOrderID returns a monotonically increasing server-side order ID.
func (e *Engine) NextOrderID() uint64 {
	return atomic.AddUint64(&e.nextOrderID, 1)
}

// SetMinOrderID advances the ID sequence past minID after WAL recovery.
func (e *Engine) SetMinOrderID(minID uint64) {
	for {
		current := atomic.LoadUint64(&e.nextOrderID)
		if current >= minID {
			return
		}
		if atomic.CompareAndSwapUint64(&e.nextOrderID, current, minID) {
			return
		}
	}
}

// RegisterSymbol initializes an OrderBook for symbol if not already registered.
func (e *Engine) RegisterSymbol(symbol string) *OrderBook {
	if symbol == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if ob, exists := e.orderBooks[symbol]; exists {
		return ob
	}
	ob := NewOrderBook(symbol)
	if e.wal != nil {
		ob.SetWAL(e.wal)
	}
	e.orderBooks[symbol] = ob
	return ob
}

// GetOrderBook looks up a symbol's OrderBook.
func (e *Engine) GetOrderBook(symbol string) (*OrderBook, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	ob, exists := e.orderBooks[symbol]
	return ob, exists
}

// ProcessOrder validates and routes an order to its symbol OrderBook.
func (e *Engine) ProcessOrder(order *Order) ([]*Trade, error) {
	if order == nil {
		return nil, fmt.Errorf("%w: order cannot be nil", ErrInvalidOrder)
	}
	ob, exists := e.GetOrderBook(order.Symbol)
	if !exists {
		return nil, fmt.Errorf("%w: %q", ErrUnknownSymbol, order.Symbol)
	}
	return ob.ProcessOrder(order)
}

// CancelOrder cancels a resting order on the given symbol's book.
func (e *Engine) CancelOrder(symbol string, orderID uint64) error {
	ob, exists := e.GetOrderBook(symbol)
	if !exists {
		return fmt.Errorf("%w: %q", ErrUnknownSymbol, symbol)
	}
	return ob.CancelOrder(orderID)
}

// GetOpenOrders returns a snapshot of resting orders for symbol.
func (e *Engine) GetOpenOrders(symbol string) ([]OpenOrderSummary, bool) {
	ob, exists := e.GetOrderBook(symbol)
	if !exists {
		return nil, false
	}
	return ob.GetOpenOrders(), true
}
