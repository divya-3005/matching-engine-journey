package engine

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

const maxSeenOrders = 200_000

// PriceLevelSummary describes resting liquidity at a single price point.
type PriceLevelSummary struct {
	Price  uint64 `json:"price"`
	Volume uint64 `json:"volume"`
}

// OpenOrderSummary describes a resting order snapshot.
type OpenOrderSummary struct {
	ID        uint64    `json:"id"`
	Symbol    string    `json:"symbol"`
	Side      Side      `json:"side"`
	Type      OrderType `json:"type"`
	Price     uint64    `json:"price"`
	Amount    uint64    `json:"amount"`
	Timestamp int64     `json:"timestamp"`
}

// OrderBook maintains bids, asks, and order lookup indexes for one symbol.
type OrderBook struct {
	mu         sync.RWMutex
	Symbol     string
	Bids       []*PriceLevel // Descending by price
	Asks       []*PriceLevel // Ascending by price
	Orders     map[uint64]*Order
	seenOrders map[uint64]struct{}
	seenRing   []uint64
	seenHead   int
	wal        *WAL
}

// NewOrderBook creates an empty OrderBook for symbol.
func NewOrderBook(symbol string) *OrderBook {
	return &OrderBook{
		Symbol:     symbol,
		Bids:       make([]*PriceLevel, 0),
		Asks:       make([]*PriceLevel, 0),
		Orders:     make(map[uint64]*Order),
		seenOrders: make(map[uint64]struct{}),
		seenRing:   make([]uint64, 0, 1024),
	}
}

// SetWAL configures optional WAL persistence for this book.
func (ob *OrderBook) SetWAL(wal *WAL) {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	ob.wal = wal
}

// ProcessOrder validates, logs, and matches an incoming order using Price-Time priority.
func (ob *OrderBook) ProcessOrder(order *Order) ([]*Trade, error) {
	ob.mu.Lock()
	defer ob.mu.Unlock()

	if err := ob.validate(order); err != nil {
		return nil, err
	}
	if ob.wal != nil {
		if err := ob.wal.LogPlace(order); err != nil {
			return nil, err
		}
	}
	ob.recordSeen(order.ID)

	return ob.match(order), nil
}

// CancelOrder removes a resting order by ID in O(log P) level lookup + O(1) unlink.
func (ob *OrderBook) CancelOrder(orderID uint64) error {
	ob.mu.Lock()
	defer ob.mu.Unlock()

	order, exists := ob.Orders[orderID]
	if !exists {
		return fmt.Errorf("%w: %d", ErrOrderNotFound, orderID)
	}
	if ob.wal != nil {
		if err := ob.wal.LogCancel(ob.Symbol, orderID); err != nil {
			return err
		}
	}

	if levels, idx, found := ob.findLevel(order.Side, order.Price); found {
		level := (*levels)[idx]
		level.RemoveOrder(order)
		if level.IsEmpty() {
			removeLevelAt(levels, idx)
		}
	}
	delete(ob.Orders, orderID)
	return nil
}

// TopOfBook returns the current best bid and ask prices.
func (ob *OrderBook) TopOfBook() (bid uint64, hasBid bool, ask uint64, hasAsk bool) {
	ob.mu.RLock()
	defer ob.mu.RUnlock()
	if len(ob.Bids) > 0 {
		bid, hasBid = ob.Bids[0].Price, true
	}
	if len(ob.Asks) > 0 {
		ask, hasAsk = ob.Asks[0].Price, true
	}
	return
}

// GetSnapshot returns a point-in-time L2 summary of resting bid and ask levels.
func (ob *OrderBook) GetSnapshot() ([]PriceLevelSummary, []PriceLevelSummary) {
	ob.mu.RLock()
	defer ob.mu.RUnlock()

	bids := make([]PriceLevelSummary, len(ob.Bids))
	for i, b := range ob.Bids {
		bids[i] = PriceLevelSummary{Price: b.Price, Volume: b.TotalVolume}
	}
	asks := make([]PriceLevelSummary, len(ob.Asks))
	for i, a := range ob.Asks {
		asks[i] = PriceLevelSummary{Price: a.Price, Volume: a.TotalVolume}
	}
	return bids, asks
}

// GetOpenOrders returns a snapshot of all resting orders on the book.
func (ob *OrderBook) GetOpenOrders() []OpenOrderSummary {
	ob.mu.RLock()
	defer ob.mu.RUnlock()

	orders := make([]OpenOrderSummary, 0, len(ob.Orders))
	for _, o := range ob.Orders {
		orders = append(orders, OpenOrderSummary{
			ID:        o.ID,
			Symbol:    o.Symbol,
			Side:      o.Side,
			Type:      o.Type,
			Price:     o.Price,
			Amount:    o.Amount,
			Timestamp: o.Timestamp,
		})
	}
	return orders
}

func (ob *OrderBook) validate(order *Order) error {
	if order == nil {
		return fmt.Errorf("%w: order cannot be nil", ErrInvalidOrder)
	}
	if order.ID == 0 {
		return fmt.Errorf("%w: order ID must be positive", ErrInvalidOrder)
	}
	if order.Symbol != ob.Symbol {
		return fmt.Errorf("%w: symbol %q does not match order book %q", ErrInvalidOrder, order.Symbol, ob.Symbol)
	}
	if _, seen := ob.seenOrders[order.ID]; seen {
		return fmt.Errorf("%w: %d", ErrDuplicateOrderID, order.ID)
	}
	if _, active := ob.Orders[order.ID]; active {
		return fmt.Errorf("%w: %d", ErrDuplicateOrderID, order.ID)
	}
	if order.Side != Buy && order.Side != Sell {
		return fmt.Errorf("%w: invalid side %d (must be 0 for Buy or 1 for Sell)", ErrInvalidOrder, order.Side)
	}
	if order.Type != Limit && order.Type != Market {
		return fmt.Errorf("%w: invalid type %d (must be 0 for Limit or 1 for Market)", ErrInvalidOrder, order.Type)
	}
	if order.Amount == 0 || order.Amount > MaxOrderAmount {
		return fmt.Errorf("%w: amount must be between 1 and %d", ErrInvalidOrder, MaxOrderAmount)
	}
	if order.Type == Limit && (order.Price == 0 || order.Price > MaxOrderPrice) {
		return fmt.Errorf("%w: limit price must be between 1 and %d", ErrInvalidOrder, MaxOrderPrice)
	}
	return nil
}

func (ob *OrderBook) recordSeen(id uint64) {
	if len(ob.seenRing) < maxSeenOrders {
		ob.seenRing = append(ob.seenRing, id)
	} else {
		delete(ob.seenOrders, ob.seenRing[ob.seenHead])
		ob.seenRing[ob.seenHead] = id
		ob.seenHead = (ob.seenHead + 1) % maxSeenOrders
	}
	ob.seenOrders[id] = struct{}{}
}

func (ob *OrderBook) findLevel(side Side, price uint64) (*[]*PriceLevel, int, bool) {
	levels := &ob.Bids
	if side == Sell {
		levels = &ob.Asks
	}
	idx := sort.Search(len(*levels), func(i int) bool {
		if side == Buy {
			return (*levels)[i].Price <= price
		}
		return (*levels)[i].Price >= price
	})
	return levels, idx, idx < len(*levels) && (*levels)[idx].Price == price
}

func (ob *OrderBook) getOrCreateLevel(side Side, price uint64) *PriceLevel {
	levels, idx, found := ob.findLevel(side, price)
	if found {
		return (*levels)[idx]
	}
	level := NewPriceLevel(price)
	*levels = append(*levels, nil)
	copy((*levels)[idx+1:], (*levels)[idx:])
	(*levels)[idx] = level
	return level
}

func removeLevelAt(levels *[]*PriceLevel, idx int) {
	copy((*levels)[idx:], (*levels)[idx+1:])
	(*levels)[len(*levels)-1] = nil // Avoid retaining popped PriceLevel pointers
	*levels = (*levels)[:len(*levels)-1]
}

func (ob *OrderBook) match(order *Order) []*Trade {
	isBuy := order.Side == Buy
	counter := &ob.Asks
	if !isBuy {
		counter = &ob.Bids
	}

	var trades []*Trade
	var now int64

	for len(*counter) > 0 && order.Amount > 0 {
		best := (*counter)[0]
		if order.Type == Limit {
			if (isBuy && order.Price < best.Price) || (!isBuy && order.Price > best.Price) {
				break
			}
		}

		for maker := best.Head; maker != nil && order.Amount > 0; {
			next := maker.Next
			// Self-trade prevention (Cancel-Taker) when both orders carry the same non-zero TraderID.
			if order.TraderID != 0 && maker.TraderID == order.TraderID {
				order.Amount = 0
				break
			}

			qty := min(order.Amount, maker.Amount)
			order.Amount -= qty
			maker.Amount -= qty
			if best.TotalVolume >= qty {
				best.TotalVolume -= qty
			} else {
				best.TotalVolume = 0
			}

			if now == 0 {
				now = time.Now().UnixMilli()
			}
			trades = append(trades, &Trade{
				Symbol:       ob.Symbol,
				MakerOrderID: maker.ID,
				TakerOrderID: order.ID,
				Side:         order.Side,
				Amount:       qty,
				Price:        maker.Price,
				Timestamp:    now,
			})

			if maker.Amount == 0 {
				best.RemoveOrder(maker)
				delete(ob.Orders, maker.ID)
			}
			maker = next
		}

		if best.IsEmpty() {
			removeLevelAt(counter, 0)
		}
	}

	if order.Type == Limit && order.Amount > 0 {
		level := ob.getOrCreateLevel(order.Side, order.Price)
		level.AddOrder(order)
		ob.Orders[order.ID] = order
	}

	return trades
}
