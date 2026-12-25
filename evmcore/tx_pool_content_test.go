package evmcore

import (
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// TestConcurrentContentFrom reads one address's transactions from several
// goroutines at once. Each round first adds a transaction, so that the pool has
// to sort and cache the list again. It relies on the race detector.
func TestConcurrentContentFrom(t *testing.T) {
	const rounds, readers = 30, 8 // the pool keeps up to 32 queued transactions per address

	pool, key := setupTxPool()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	testAddBalance(pool, addr, big.NewInt(1000000000))

	for round := 1; round <= rounds; round++ {
		// Nonce 0 is never sent, so every transaction stays queued.
		if err := pool.addRemoteSync(transaction(uint64(round), 100000, key)); err != nil {
			t.Fatal(err)
		}
		var (
			start   = make(chan struct{})
			pending [readers]types.Transactions
			queued  [readers]types.Transactions
			wg      sync.WaitGroup
		)
		for i := 0; i < readers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				pending[i], queued[i] = pool.ContentFrom(addr)
			}(i)
		}
		close(start)
		wg.Wait()

		for i := 0; i < readers; i++ {
			if len(pending[i]) != 0 || len(queued[i]) != round {
				t.Fatalf("round %d: have %d pending and %d queued, want 0 and %d", round, len(pending[i]), len(queued[i]), round)
			}
			for j, tx := range queued[i] {
				if tx.Nonce() != uint64(j+1) {
					t.Fatalf("round %d: queued transaction %d has nonce %d, want %d", round, j, tx.Nonce(), j+1)
				}
			}
		}
	}
}
