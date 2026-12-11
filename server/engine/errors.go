package engine

import "errors"

var (
	ErrInvalidOrder     = errors.New("invalid order")
	ErrDuplicateOrderID = errors.New("duplicate order ID")
	ErrUnknownSymbol    = errors.New("symbol not supported")
	ErrOrderNotFound    = errors.New("order not found")
	ErrWAL              = errors.New("write-ahead log failure")
)

// Domain bounds prevent uint64 overflow in volume totals and keep values
// representable without precision loss in JavaScript numbers (< 2^53).
const (
	MaxOrderAmount uint64 = 1_000_000_000
	MaxOrderPrice  uint64 = 1_000_000_000_000
)
