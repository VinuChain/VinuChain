package evmcore

import (
	"bytes"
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
		if !bytes.Equal(crypto.FromECDSA(a), crypto.FromECDSA(b)) {
			t.Fatalf("FakeKey(%d) differs between calls", n)
		}
		addr := crypto.PubkeyToAddress(a.PublicKey).Hex()
		if prev, dup := seen[addr]; dup {
			t.Fatalf("FakeKey(%d) and FakeKey(%d) share address %s", n, prev, addr)
		}
		seen[addr] = n
	}
}

// Pin one derived address so a change to the derivation input is noticed:
// every node of a fakenet must agree on these keys.
func TestFakeKeyPinned(t *testing.T) {
	got := crypto.PubkeyToAddress(FakeKey(4).PublicKey).Hex()
	if got != "0x520a2cb0f6dD03ffc474e452A7437856E224F2A1" {
		t.Fatalf("FakeKey(4) address = %s", got)
	}
}
