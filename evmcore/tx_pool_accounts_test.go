package evmcore

import (
	"crypto/ecdsa"
	"math/big"
	"sort"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
)

func TestAccountSetMerge(t *testing.T) {
	a, b, c := common.Address{0xa}, common.Address{0xb}, common.Address{0xc}
	signer := types.HomesteadSigner{}
	set := newAccountSet(signer, a, b)
	other := newAccountSet(signer, b, c)

	// fill the flatten cache, so that a stale cache would be noticed
	require.ElementsMatch(t, []common.Address{a, b}, set.flatten())

	set.merge(other)

	require.ElementsMatch(t, []common.Address{a, b, c}, set.flatten())
	for _, addr := range []common.Address{a, b, c} {
		require.True(t, set.contains(addr))
	}
	require.ElementsMatch(t, []common.Address{b, c}, other.flatten(), "merged set must not change")
}

func TestAddressesByHeartbeatSort(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	at := func(id byte, seconds int) addressByHeartbeat {
		return addressByHeartbeat{common.Address{id}, start.Add(time.Duration(seconds) * time.Second)}
	}
	addresses := addressesByHeartbeat{at(3, 30), at(1, 10), at(4, 40), at(2, 20)}

	sort.Sort(addresses)

	require.Equal(t, addressesByHeartbeat{at(1, 10), at(2, 20), at(3, 30), at(4, 40)}, addresses)
}

// Promotion requests that arrive while a reorg is running must be merged into
// the next run, so that no account is left behind in the queue.
func TestPromoteRequestsMergedDuringReorg(t *testing.T) {
	pool, key1 := setupTxPool()
	defer pool.Stop()
	key2, err := crypto.GenerateKey()
	require.NoError(t, err)
	key3, err := crypto.GenerateKey()
	require.NoError(t, err)

	// Holding the pool lock keeps the first reorg running, so the second and
	// third requests are both waiting when it ends.
	pool.mu.Lock()
	var (
		accounts []common.Address
		done     []chan struct{}
		errs     []error
	)
	for _, key := range []*ecdsa.PrivateKey{key1, key2, key3} {
		addr := crypto.PubkeyToAddress(key.PublicKey)
		tx := transaction(0, 100000, key)
		pool.currentState.AddBalance(addr, big.NewInt(1_000_000))
		_, err := pool.enqueueTx(tx.Hash(), tx, false, true)
		accounts = append(accounts, addr)
		errs = append(errs, err)
	}
	for _, addr := range accounts {
		done = append(done, pool.requestPromoteExecutables(newAccountSet(pool.signer, addr)))
	}
	pool.mu.Unlock()

	for i := range accounts {
		require.NoError(t, errs[i])
		select {
		case <-done[i]:
		case <-time.After(10 * time.Second):
			t.Fatalf("promotion %d did not finish", i)
		}
	}
	require.True(t, done[1] == done[2], "waiting requests must share one run")
	require.False(t, done[0] == done[1], "a request must not join a run that has started")

	pool.mu.RLock()
	defer pool.mu.RUnlock()
	for i, addr := range accounts {
		require.NotNil(t, pool.pending[addr], "account %d was not promoted", i)
		require.Nil(t, pool.queue[addr], "account %d is still queued", i)
	}
}
