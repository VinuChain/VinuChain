package evmcore

import (
	"bytes"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

// FakeKey must be a pure function of n: fakenet validators and tests rely on
// every call (and every process) seeing the same key.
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

// Pin the fixed keys and the first derived one, so a change to any of them is
// noticed: every node of a fakenet must agree on these keys.
func TestFakeKeyPinned(t *testing.T) {
	for n, want := range []string{
		"0x9b761aEf8C0B5c751D20217634f8188dCE866EbA",
		"0x5Bb0880ab787b348C48ee51D00e41e3cBc134272",
		"0x626e9F7f9C101Fb0dBf14E0f175BbFFd757F5e2C",
		"0x7421Af93A2B5E8b63C7Cb2267903967784Bd9fd4",
		"0x520a2cb0f6dD03ffc474e452A7437856E224F2A1",
	} {
		if got := crypto.PubkeyToAddress(FakeKey(n).PublicKey).Hex(); got != want {
			t.Errorf("FakeKey(%d) address = %s, want %s", n, got, want)
		}
	}
}
