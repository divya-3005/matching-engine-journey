package engine

// PriceLevel is a FIFO queue of orders at one price using intrusive links on Order.
type PriceLevel struct {
	Price       uint64
	TotalVolume uint64
	Head        *Order
	Tail        *Order
}

// NewPriceLevel creates an empty queue at the given fixed-point price.
func NewPriceLevel(price uint64) *PriceLevel {
	return &PriceLevel{Price: price}
}

// AddOrder appends an order to the tail of the FIFO queue in O(1) time.
func (pl *PriceLevel) AddOrder(order *Order) {
	pl.TotalVolume += order.Amount
	if pl.Head == nil {
		pl.Head = order
		pl.Tail = order
		order.Prev = nil
		order.Next = nil
		return
	}

	pl.Tail.Next = order
	order.Prev = pl.Tail
	order.Next = nil
	pl.Tail = order
}

// RemoveOrder unlinks an order from this level in O(1) time if it belongs here.
func (pl *PriceLevel) RemoveOrder(order *Order) {
	if order == nil || pl.Head == nil || order.Price != pl.Price {
		return
	}
	if order != pl.Head && (order.Prev == nil || order.Prev.Next != order) {
		return
	}
	if order == pl.Head && order.Prev != nil {
		return
	}

	if pl.TotalVolume >= order.Amount {
		pl.TotalVolume -= order.Amount
	} else {
		pl.TotalVolume = 0
	}

	if order.Prev != nil {
		order.Prev.Next = order.Next
	} else {
		pl.Head = order.Next
	}

	if order.Next != nil {
		order.Next.Prev = order.Prev
	} else {
		pl.Tail = order.Prev
	}

	order.Prev = nil
	order.Next = nil
}

// IsEmpty reports whether no resting orders remain at this price.
func (pl *PriceLevel) IsEmpty() bool {
	return pl.Head == nil
}
