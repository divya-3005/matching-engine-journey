package engine

// Side indicates whether an order is a buy or sell.
type Side int8

const (
	Buy Side = iota
	Sell
)

// OrderType specifies limit or market execution semantics.
type OrderType int8

const (
	Limit OrderType = iota
	Market
)

// Order holds fixed-point order parameters and intrusive queue pointers for a PriceLevel.
type Order struct {
	ID        uint64    `json:"id"`
	TraderID  uint64    `json:"trader_id,omitempty"`
	Symbol    string    `json:"symbol"`
	Side      Side      `json:"side"`
	Type      OrderType `json:"type"`
	Price     uint64    `json:"price"`     // Fixed-point ticks/cents (e.g., $150.00 = 15000)
	Amount    uint64    `json:"amount"`    // Remaining quantity
	Timestamp int64     `json:"timestamp"` // Unix milliseconds
	Prev      *Order    `json:"-"`
	Next      *Order    `json:"-"`
}
