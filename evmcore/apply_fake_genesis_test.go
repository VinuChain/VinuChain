package evmcore

import (
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

// FakeKey must be a pure function of n: fakenet validators and tests rely on
// every call (and every process) seeing the same key. Go 1.26 ignores the
// reader passed to ecdsa.GenerateKey, so the old seeded derivation broke this.
func TestFakeKeyDeterministic(t *testing.T) {
	seen := map[string]int{}
	for n := 0; n < 32; n++ {
		a, b := FakeKey(n), FakeKey(n)
		if a.D.Cmp(b.D) != 0 {
			t.Fatalf("FakeKey(%d) differs between calls", n)
		}
		addr := crypto.PubkeyToAddress(a.PublicKey).Hex()
		if prev, dup := seen[addr]; dup {
			t.Fatalf("FakeKey(%d) and FakeKey(%d) share address %s", n, prev, addr)
		}
		seen[addr] = n
	}
}
