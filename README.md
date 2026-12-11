# Order Matching Engine

[![CI](https://github.com/divya-3005/matching-engine-journey/actions/workflows/ci.yml/badge.svg)](https://github.com/divya-3005/matching-engine-journey/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.22+-00ADD8?style=flat&logo=go)](https://golang.org)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](https://opensource.org/licenses/MIT)

A Price-Time Priority (FIFO) financial order matching engine, write-ahead log, and real-time L2 WebSocket market feed built from scratch in Go.

Only one external package is used (`github.com/gorilla/websocket`); HTTP routing, concurrency, persistence, testing, and fuzzing rely on the Go standard library. The frontend (`server/public/`) is plain HTML, CSS, and JavaScript with no build step.

---

## Performance Benchmarks

Measured on Apple M3 (`darwin/arm64`, `Go 1.26.5`):

```bash
goos: darwin
goarch: arm64
pkg: github.com/divya-3005/matching-engine-journey/server/engine
cpu: Apple M3
BenchmarkProcessOrder-8          	 4032619	       319.0 ns/op	     238 B/op	       4 allocs/op
BenchmarkProcessOrderWithWAL-8   	     208	   5861007 ns/op	     612 B/op	       8 allocs/op
```

Each benchmark iteration executes one matching cycle (an aggressive crossing buy order plus a replenishing resting sell order):
- **Throughput**: ~3.13M matching cycles/sec (~6.27M orders/sec), **~159.5 ns** per order.
- **Allocations**: 238 B/cycle (119 B/order), 4 allocs/cycle (the intrusive FIFO queue adds zero node allocations).
- **WAL Durability**: ~5.86 ms/cycle (~2.93 ms per synchronous `fsync` order, ~341 durable orders/sec on SSD).

### Tail Latency ($N = 100,000$ matching cycles, median of 3 runs)

| Percentile | Latency | Notes |
| :--- | :--- | :--- |
| **p50** | **125 ns** | Steady-state top-of-book match |
| **p90** | **167 ns** | Level transition and trade allocation |
| **p99** | **292 ns** | Order map updates |
| **p99.9** | **9.5 µs** | OS scheduler preemption |
| **Max** | **171.6 µs** | Worst-case GC / OS pause |

---

## Architecture

```mermaid
graph TD
    Client["Browser UI / API Clients"] -->|HTTP REST + WS| Server["Go net/http Server"]
    Server --> Engine["Engine (Symbol Router & Atomic IDs)"]

    Engine --> AAPL["AAPL OrderBook (sync.RWMutex)"]
    Engine --> TSLA["TSLA OrderBook (sync.RWMutex)"]
    Engine --> BTC["BTC-USD OrderBook (sync.RWMutex)"]

    AAPL --> Bids["Sorted Bids (Descending Slice)"]
    AAPL --> Asks["Sorted Asks (Ascending Slice)"]
    Bids --> Level["PriceLevel (Intrusive FIFO DLL)"]

    AAPL -->|fsync before mutation| WAL["Write-Ahead Log (wal.log)"]
    AAPL -.->|Non-blocking broadcast| Hub["WebSocket Hub"]
    Hub -.->|Evicts slow clients| Client
```

### Core Design Choices

- **Intrusive Doubly Linked Lists**: Orders embed `Prev *Order` and `Next *Order` pointers directly (`server/engine/order.go`), so enqueueing (`AddOrder`), head matching, and mid-queue cancellation (`RemoveOrder` via `Orders map[uint64]*Order`) run in $O(1)$ without wrapper node allocations.
- **Sorted Price-Level Slices**: Active price levels sit in contiguous sorted slices (`[]*PriceLevel`) searched via binary search (`sort.Search` in $O(\log P)$), favoring CPU cache locality around the inside spread over heap-allocated search trees. Empty trailing slice slots are nil-cleared on pop to avoid pointer retention.
- **Fixed-Point Arithmetic**: Prices and quantities use integer ticks/cents (`uint64`) bounded by `MaxOrderAmount = 1,000,000,000` and `MaxOrderPrice = 1,000,000,000,000`, avoiding float rounding errors while remaining safely inside JavaScript's exact integer range ($< 2^{53}$).
- **Per-Symbol Locking**: Each `OrderBook` owns its own `sync.RWMutex` so trading on `AAPL` does not block `TSLA` or `BTC-USD`.
- **Fail-Closed WAL & Tail Recovery**: `WAL` writes and `fsync`s JSON records before mutating memory. Write or `fsync` failures roll back the partial offset and latch the WAL as broken (returning `503 Service Unavailable`). On startup, `Recover()` replays valid entries, trims torn trailing writes, and refuses to boot on mid-file corruption so acknowledged history is never truncated silently. `EnsureMarketLiquidity()` seeds only empty sides on startup so recovered WAL depth is preserved without crossing quotes.
- **Backpressure-Isolated WebSocket Hub**: Each subscriber gets a 256-message send channel; slow clients are disconnected rather than blocking broadcasts or engine locks.
- **Self-Trade Prevention & Bounded Deduplication**: Matching skips/cancels aggressive orders that share a non-zero `TraderID` with the resting maker (Cancel-Taker STP). Duplicate order IDs are rejected across a bounded `200,000`-ID circular ring buffer so memory stays constant.

---

## Testing & Verification

Property-based fuzzing (`make fuzz`) checks four invariants after randomized mixes of limit/market orders, cancellations, and self-trades:
1. Resting books never cross (`BestBid < BestAsk`).
2. `PriceLevel.TotalVolume` matches the sum of resting order quantities in its queue.
3. Intrusive `Prev`/`Next`/`Tail` pointers remain consistent at every level.
4. Every entry in `Orders` has a matching ID and non-zero remaining quantity.

---

## Project Layout

```
matching-engine-journey/
├── .github/workflows/ci.yml
├── LICENSE
├── Makefile
├── README.md
├── render.yaml
└── server/
    ├── go.mod / go.sum
    ├── main.go                 # HTTP API, origin checks, graceful shutdown
    ├── main_test.go
    ├── hub.go                  # Non-blocking WebSocket fan-out & recent trade buffer
    ├── hub_test.go
    ├── simulator.go            # Background order flow generator & market reset
    ├── simulator_test.go
    ├── public/
    │   ├── index.html
    │   ├── style.css
    │   └── app.js
    └── engine/
        ├── engine.go           # Multi-symbol routing & atomic order IDs
        ├── errors.go           # Sentinel errors & domain limits
        ├── order.go            # Order types & intrusive pointers
        ├── order_book.go       # Matching loop, L2 book, STP, deduplication ring
        ├── order_book_test.go  # Unit tests, -race concurrency, benchmarks, latency, fuzzing
        ├── price_level.go      # Intrusive FIFO queue
        ├── trade.go            # Executed trade record
        ├── wal.go              # Append-only fsync WAL & recovery
        └── wal_test.go
```

---

## Running Locally

Requires **Go 1.22+**.

```bash
make build      # Build server/bin/server
make run        # Start server on http://localhost:8080 (falls back to :8081 if busy)
make test       # Run unit & integration tests with -race
make bench      # Run engine benchmarks with allocation stats
make fuzz       # Run 10s property-based fuzz testing
make latency    # Measure 100k-sample matching latency percentiles
make vet        # Run go vet
make fmt        # Format Go files
make clean      # Remove build artifacts, logs, and profiles
make reset      # Reset active market books, WAL, and order IDs via HTTP
```

CPU and memory profiles can also be captured via:
```bash
make profile-cpu && go tool pprof -top server/cpu.pprof
make profile-mem && go tool pprof -top server/mem.pprof
```

---

## API Overview

| Method & Path | Purpose |
| :--- | :--- |
| `POST /order` | Place a limit (`type: 0`) or market (`type: 1`) order (`side: 0` buy, `1` sell; price in integer cents) |
| `DELETE /order?symbol=AAPL&id=1` | Cancel a resting order |
| `GET /orderbook?symbol=AAPL` | Current L2 bid/ask depth snapshot |
| `GET /trades?symbol=AAPL&limit=50` | Recent executed trades (up to 200 cached in memory) |
| `GET /orders?symbol=AAPL` | Currently resting open orders |
| `GET /ws` | WebSocket stream (`trades`, `book_update`, `order_cancelled`, `market_reset`) |
| `POST /simulator/toggle` | Pause or resume background simulator |
| `POST /simulator/reset` | Truncate WAL, reset sequence IDs to `#1`, and re-seed all books |
| `GET /simulator/status` | Check simulator status |

### Example: Submit & Cancel Order

```bash
# Limit Buy 10 AAPL @ $150.00 (15000 cents)
curl -X POST http://localhost:8080/order \
  -H "Content-Type: application/json" \
  -d '{"symbol":"AAPL","side":0,"type":0,"price":15000,"amount":10,"trader_id":101}'

# Cancel order #1
curl -X DELETE "http://localhost:8080/order?symbol=AAPL&id=1"
```

Example `POST /order` response:
```json
{
  "order": {
    "id": 15,
    "trader_id": 101,
    "symbol": "AAPL",
    "side": 0,
    "type": 0,
    "price": 15000,
    "amount": 10,
    "timestamp": 1710000000000
  },
  "trades": [
    {
      "symbol": "AAPL",
      "maker_order_id": 3,
      "taker_order_id": 15,
      "side": 0,
      "amount": 10,
      "price": 15000,
      "timestamp": 1710000000000
    }
  ],
  "requested_amount": 10,
  "filled_amount": 10,
  "remaining_amount": 0,
  "status": "FILLED"
}
```

---

## Design Trade-offs

- **Sorted slices vs. balanced trees**: Liquid price levels cluster tightly around the spread (typically 20–200 levels). Contiguous slices benefit from cache prefetching and binary search, though inserting deep levels requires shifting slice pointers in $O(P)$.
- **Per-book `sync.RWMutex` vs. goroutine-per-book channels**: Direct mutex acquisition avoids channel scheduler handoffs while allowing independent books (`AAPL`, `TSLA`, `BTC-USD`) to match in parallel across cores.
- **Per-order `fsync` vs. group commit**: Synchronous `fsync` guarantees strict single-request durability at ~2.93 ms/order; production exchanges batch dirty buffers every ~500 µs (group commit) when higher durable write throughput is required.

---

## License

MIT License — Divya Singh.
