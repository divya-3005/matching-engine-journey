package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWALRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test_wal.log")

	w, err := OpenWAL(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = w.LogPlace(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 10})
	_ = w.LogPlace(&Order{ID: 2, Symbol: "AAPL", Side: Sell, Type: Limit, Price: 100, Amount: 5})
	_ = w.LogPlace(&Order{ID: 3, Symbol: "TSLA", Side: Buy, Type: Limit, Price: 200, Amount: 10})
	_ = w.LogCancel("TSLA", 3)
	_ = w.Close()

	eng := NewEngine()
	reopened, err := OpenWAL(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	maxID, err := reopened.Recover(eng)
	if err != nil || maxID != 3 {
		t.Fatalf("expected maxID=3, got maxID=%d err=%v", maxID, err)
	}

	aapl, _ := eng.GetOrderBook("AAPL")
	if ord, ok := aapl.Orders[1]; !ok || ord.Amount != 5 {
		t.Fatalf("expected AAPL order 1 to rest with 5 units, got %+v", ord)
	}

	tsla, _ := eng.GetOrderBook("TSLA")
	if len(tsla.Orders) != 0 {
		t.Fatalf("expected TSLA book empty after cancel replay, got %d orders", len(tsla.Orders))
	}
}

func TestWALTailPruningAndAppendability(t *testing.T) {
	cases := []struct {
		name      string
		corrupt   string
		appendNew bool
	}{
		{
			name:      "corrupt trailing JSON",
			corrupt:   `{"action":"PLACE","order":{"id":3,"symbol":"AA` + "\n",
			appendNew: true,
		},
		{
			name:    "PLACE entry with nil order",
			corrupt: `{"action":"PLACE"}` + "\n",
		},
		{
			name:    "PLACE entry with invalid payload",
			corrupt: `{"action":"PLACE","order":{"id":2,"symbol":"AAPL","side":0,"type":0,"price":0,"amount":0}}` + "\n",
		},
		{
			name:    "PLACE entry with invalid side",
			corrupt: `{"action":"PLACE","order":{"id":2,"symbol":"AAPL","side":9,"type":0,"price":100,"amount":5}}` + "\n",
		},
		{
			name:    "PLACE entry with invalid type",
			corrupt: `{"action":"PLACE","order":{"id":2,"symbol":"AAPL","side":0,"type":9,"price":100,"amount":5}}` + "\n",
		},
		{
			name:    "PLACE entry with zero price limit",
			corrupt: `{"action":"PLACE","order":{"id":2,"symbol":"AAPL","side":0,"type":0,"price":0,"amount":5}}` + "\n",
		},
		{
			name:    "CANCEL entry missing order ID",
			corrupt: `{"action":"CANCEL","symbol":"AAPL","order_id":0}` + "\n",
		},
		{
			name:    "unknown WAL action",
			corrupt: `{"action":"BOGUS","symbol":"AAPL"}` + "\n",
		},
		{
			name:      "incomplete record missing newline",
			corrupt:   `{"action":"PLACE","order":{"id":2,"symbol":"AAPL","side":0,"type":0,"price":101,"amount":5}}`,
			appendNew: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wal.log")
			w, err := OpenWAL(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.LogPlace(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 10}); err != nil {
				t.Fatal(err)
			}
			_ = w.Close()

			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0644)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.WriteString(tc.corrupt)
			_ = f.Close()

			eng := NewEngine()
			w2, err := OpenWAL(path)
			if err != nil {
				t.Fatal(err)
			}
			maxID, err := w2.Recover(eng)
			if err != nil || maxID != 1 {
				t.Fatalf("unexpected recovery result: maxID=%d err=%v", maxID, err)
			}
			ob, _ := eng.GetOrderBook("AAPL")
			if len(ob.Orders) != 1 || ob.Orders[1] == nil {
				t.Fatalf("expected only order 1 recovered, got %d orders", len(ob.Orders))
			}

			if !tc.appendNew {
				_ = w2.Close()
				return
			}

			if err := w2.LogPlace(&Order{ID: 3, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 105, Amount: 5}); err != nil {
				t.Fatalf("append after prune failed: %v", err)
			}
			_ = w2.Close()

			eng2 := NewEngine()
			w3, err := OpenWAL(path)
			if err != nil {
				t.Fatal(err)
			}
			defer w3.Close()
			if max3, err := w3.Recover(eng2); err != nil || max3 != 3 {
				t.Fatalf("expected post-prune recovery maxID=3, got %d err=%v", max3, err)
			}
			ob2, _ := eng2.GetOrderBook("AAPL")
			if len(ob2.Orders) != 2 {
				t.Fatalf("expected 2 orders after second recovery, got %d", len(ob2.Orders))
			}
		})
	}
}

func TestWALRefusesToTruncateMidFileCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mid.log")

	w, _ := OpenWAL(path)
	_ = w.LogPlace(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 10})
	_ = w.Close()

	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0644)
	_, _ = f.WriteString("garbage-line\n")
	_ = f.Close()

	w2, _ := OpenWAL(path)
	_ = w2.LogPlace(&Order{ID: 2, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 101, Amount: 10})
	_ = w2.Close()

	before, _ := os.Stat(path)

	w3, _ := OpenWAL(path)
	defer w3.Close()
	if _, err := w3.Recover(NewEngine()); err == nil {
		t.Fatal("expected Recover to fail on mid-file corruption")
	}
	after, _ := os.Stat(path)
	if after.Size() != before.Size() {
		t.Fatalf("WAL truncated on mid-file corruption: %d -> %d bytes", before.Size(), after.Size())
	}
}

func TestWALFailsClosedAfterWriteError(t *testing.T) {
	w, err := OpenWAL(filepath.Join(t.TempDir(), "broken.log"))
	if err != nil {
		t.Fatal(err)
	}
	_ = w.file.Close()

	if err := w.LogPlace(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 1}); !errors.Is(err, ErrWAL) {
		t.Fatalf("expected ErrWAL, got %v", err)
	}
	if err := w.LogPlace(&Order{ID: 2, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 1}); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected WAL disabled after write error, got %v", err)
	}
}

func TestWALTruncateAndParentDirectories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "sub", "wal.log")
	w, err := OpenWAL(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if err := w.LogPlace(&Order{ID: 1, Symbol: "AAPL", Side: Buy, Type: Limit, Price: 100, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	if err := w.Truncate(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != 0 {
		t.Fatalf("expected empty WAL after truncate, size=%d err=%v", info.Size(), err)
	}
}
