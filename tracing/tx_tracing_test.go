package tracing

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// TestFinishTx_RemovesSpan checks that FinishTx removes the span, and that
// repeated StartTx and FinishTx calls for the same tx are safe.
func TestFinishTx_RemovesSpan(t *testing.T) {
	SetEnabled(true)
	defer SetEnabled(false)

	h := common.HexToHash("0x1234")
	tracked := func() bool {
		txSpansMu.RLock()
		defer txSpansMu.RUnlock()
		_, ok := txSpans[h]
		return ok
	}

	StartTx(h, "test.enter")
	StartTx(h, "test.enter2")
	if !tracked() {
		t.Fatal("StartTx must add the span")
	}

	FinishTx(h, "test.exit")
	if tracked() {
		t.Fatal("FinishTx must remove the span")
	}
	FinishTx(h, "test.exit2")

	StartTx(h, "test.reenter")
	if !tracked() {
		t.Fatal("StartTx must add a new span after FinishTx")
	}
}

// TestSetEnabled_DrainsPendingSpans verifies that SetEnabled(false) finishes
// and removes all in-flight spans so they don't leak.
func TestSetEnabled_DrainsPendingSpans(t *testing.T) {
	SetEnabled(true)

	h1 := common.HexToHash("0xaaaa")
	h2 := common.HexToHash("0xbbbb")
	StartTx(h1, "test.enter")
	StartTx(h2, "test.enter")

	txSpansMu.RLock()
	count := len(txSpans)
	txSpansMu.RUnlock()
	if count != 2 {
		t.Fatalf("expected 2 spans before disable, got %d", count)
	}

	SetEnabled(false)

	txSpansMu.RLock()
	count = len(txSpans)
	txSpansMu.RUnlock()
	if count != 0 {
		t.Fatalf("expected 0 spans after SetEnabled(false), got %d", count)
	}
}
