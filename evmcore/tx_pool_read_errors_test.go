package evmcore

import (
	"crypto/ecdsa"
	"errors"
	"math/big"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/metrics"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

const (
	readErrorsNonce = 5
	readError       = "getDeleteStateObject"
)

// unreliableDB fails to read accounts from the state trie while fail is set.
// The state can still be opened, unless failRoot is set too.
type unreliableDB struct {
	ethdb.Database
	root           common.Hash
	fail, failRoot atomic.Bool
}

func (db *unreliableDB) Get(key []byte) ([]byte, error) {
	if db.fail.Load() && len(key) == common.HashLength && (db.failRoot.Load() || common.BytesToHash(key) != db.root) {
		return nil, errors.New("read failed")
	}
	return db.Database.Get(key)
}

// unreliableChain opens its state from an unreliableDB, with nothing cached.
type unreliableChain struct {
	*testBlockChain
	db *unreliableDB
}

func (bc *unreliableChain) StateAt(common.Hash) (*state.StateDB, error) {
	return state.New(bc.db.root, state.NewDatabase(bc.db), nil)
}

// newUnreliableChain creates three accounts with enough funds. The first two
// have a nonce of readErrorsNonce, the last one has a nonce of zero.
func newUnreliableChain(t *testing.T) (*unreliableChain, []*ecdsa.PrivateKey) {
	db := &unreliableDB{Database: rawdb.NewMemoryDatabase()}
	sdb := state.NewDatabase(db)
	statedb, err := state.New(common.Hash{}, sdb, nil)
	require.NoError(t, err)

	keys := make([]*ecdsa.PrivateKey, 3)
	for i := range keys {
		keys[i], err = crypto.GenerateKey()
		require.NoError(t, err)
		addr := crypto.PubkeyToAddress(keys[i].PublicKey)
		if i < 2 {
			statedb.SetNonce(addr, readErrorsNonce)
		}
		statedb.SetBalance(addr, big.NewInt(1_000_000_000))
	}
	db.root, err = statedb.Commit(false)
	require.NoError(t, err)
	require.NoError(t, sdb.TrieDB().Commit(db.root, false, nil))

	return &unreliableChain{newTestBlockChain(nil, 10000000), db}, keys
}

func setupUnreliablePool(t *testing.T) (*TxPool, *unreliableDB, []*ecdsa.PrivateKey) {
	chain, keys := newUnreliableChain(t)
	pool := NewTxPool(testTxPoolConfig, params.TestChainConfig, chain)
	t.Cleanup(pool.Stop)
	return pool, chain.db, keys
}

func requireStats(t *testing.T, pool *TxPool, pending, queued int) {
	t.Helper()
	gotPending, gotQueued := pool.Stats()
	require.Equal(t, []int{pending, queued}, []int{gotPending, gotQueued}, "pending and queued")
	require.NoError(t, validateTxPoolInternals(pool))
}

// A failed read must give an error, and must not block later calls.
func TestPoolReportsReadErrors(t *testing.T) {
	pool, db, keys := setupUnreliablePool(t)
	addr := crypto.PubkeyToAddress(keys[0].PublicKey)
	tx := transaction(readErrorsNonce, 100000, keys[0])
	defer func(meter metrics.Meter) { invalidTxMeter = meter }(invalidTxMeter)
	invalidTxMeter = metrics.NewMeterForced()

	db.fail.Store(true)
	for i := 0; i < 2; i++ {
		_, err := pool.Nonce(addr)
		require.ErrorContains(t, err, readError)
		require.ErrorContains(t, pool.addRemoteSync(tx), readError)
	}
	requireStats(t, pool, 0, 0)
	require.Zero(t, invalidTxMeter.Count(), "it is not known to be invalid")

	// no new block arrives in between
	db.fail.Store(false)
	nonce, err := pool.Nonce(addr)
	require.NoError(t, err)
	require.EqualValues(t, readErrorsNonce, nonce)
	require.ErrorIs(t, pool.addRemoteSync(transaction(readErrorsNonce-1, 100000, keys[0])), ErrNonceTooLow)
	require.EqualValues(t, 1, invalidTxMeter.Count())
	require.NoError(t, pool.addRemoteSync(tx))
	requireStats(t, pool, 1, 0)
	nonce, err = pool.Nonce(addr)
	require.NoError(t, err)
	require.EqualValues(t, readErrorsNonce+1, nonce)
}

// The same must hold if the state cannot be opened again after a failed read.
func TestPoolReportsUnreadableRoot(t *testing.T) {
	pool, db, keys := setupUnreliablePool(t)
	addr := crypto.PubkeyToAddress(keys[0].PublicKey)
	tx := transaction(readErrorsNonce, 100000, keys[0])

	db.fail.Store(true)
	_, err := pool.Nonce(addr)
	require.ErrorContains(t, err, readError)
	require.ErrorContains(t, pool.addRemoteSync(tx), readError)

	db.failRoot.Store(true)
	for i := 0; i < 2; i++ {
		_, err = pool.Nonce(addr)
		require.ErrorContains(t, err, "missing trie node")
		require.ErrorContains(t, pool.addRemoteSync(tx), "missing trie node")
		<-pool.requestReset(nil, nil)
	}
	requireStats(t, pool, 0, 0)

	db.failRoot.Store(false)
	db.fail.Store(false)
	nonce, err := pool.Nonce(addr)
	require.NoError(t, err)
	require.EqualValues(t, readErrorsNonce, nonce)
	require.NoError(t, pool.addRemoteSync(tx))
	requireStats(t, pool, 1, 0)
}

// A new block must not drop the transactions of an account that cannot be read.
func TestPoolKeepsTransactionsAfterReadErrors(t *testing.T) {
	pool, db, keys := setupUnreliablePool(t)
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce, 100000, keys[0])))
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce+2, 100000, keys[0])))
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce+1, 100000, keys[1])))
	requireStats(t, pool, 1, 2)

	db.fail.Store(true)
	<-pool.requestReset(nil, nil)
	requireStats(t, pool, 1, 2)

	db.fail.Store(false)
	<-pool.requestReset(nil, nil)
	requireStats(t, pool, 1, 2)
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce+1, 100000, keys[0])))
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce, 100000, keys[1])))
	requireStats(t, pool, 5, 0)
}

// The same must hold if the pool already knows the pending nonce, so that only
// the read of the account's nonce and balance fails.
func TestPoolKeepsQueuedTransactionsWithKnownNonce(t *testing.T) {
	pool, db, keys := setupUnreliablePool(t)
	addr := crypto.PubkeyToAddress(keys[0].PublicKey)
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce+1, 100000, keys[0])))
	_, err := pool.Nonce(addr)
	require.NoError(t, err)

	db.fail.Store(true)
	pool.mu.Lock()
	pool.currentState, err = pool.reopenState() // with no account cached
	promoted := pool.promoteExecutables([]common.Address{addr})
	pool.mu.Unlock()
	require.NoError(t, err)
	require.Empty(t, promoted)
	requireStats(t, pool, 0, 1)

	db.fail.Store(false)
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce, 100000, keys[0])))
	requireStats(t, pool, 2, 0)
}

// If only the read of the pending nonce fails, transactions must stay queued.
// Old transactions are still dropped, but not those over the account's limit:
// some of them may be executable.
func TestPoolKeepsQueuedTransactionsWithUnknownPendingNonce(t *testing.T) {
	pool, db, keys := setupUnreliablePool(t)
	addr := crypto.PubkeyToAddress(keys[2].PublicKey)
	count := int(pool.config.AccountQueue) + 2
	txs := make([]*types.Transaction, count)
	for i := range txs {
		txs[i] = transaction(uint64(i), 100000, keys[2])
	}

	pool.mu.Lock()
	errs, _ := pool.addTxsLocked(txs, false, nil) // reads the account, but not the pending nonce
	db.fail.Store(true)
	promoted := pool.promoteExecutables([]common.Address{addr})
	pool.mu.Unlock()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Empty(t, promoted)
	requireStats(t, pool, 0, count)

	pool.mu.Lock()
	pool.currentState.SetNonce(addr, 1)
	promoted = pool.promoteExecutables([]common.Address{addr})
	pool.mu.Unlock()
	require.Empty(t, promoted)
	requireStats(t, pool, 0, count-1)

	db.fail.Store(false)
	pool.mu.Lock()
	pool.currentState.SetNonce(addr, 0)
	pool.mu.Unlock()
	require.NoError(t, pool.addRemoteSync(txs[0]))
	requireStats(t, pool, count, 0)
}

// Lowering the nonce of an account that cannot be read must not make one up.
func TestNoncerSetIfLowerAfterReadError(t *testing.T) {
	pool, db, keys := setupUnreliablePool(t)
	addr := crypto.PubkeyToAddress(keys[0].PublicKey)

	db.fail.Store(true)
	pool.pendingNonces.setIfLower(addr, readErrorsNonce+3)
	db.fail.Store(false)
	nonce, err := pool.pendingNonces.get(addr)
	require.NoError(t, err)
	require.EqualValues(t, readErrorsNonce, nonce)

	pool.pendingNonces.setIfLower(addr, readErrorsNonce-1)
	nonce, err = pool.pendingNonces.get(addr)
	require.NoError(t, err)
	require.EqualValues(t, readErrorsNonce-1, nonce)
}

// Reads that fail now and then must not race with each other or with new
// blocks, and must never give a wrong nonce.
func TestPoolReadErrorsConcurrently(t *testing.T) {
	pool, db, keys := setupUnreliablePool(t)
	addrs := []common.Address{crypto.PubkeyToAddress(keys[0].PublicKey), crypto.PubkeyToAddress(keys[1].PublicKey)}

	const rounds = 200
	var wg sync.WaitGroup
	run := func(f func(i int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				f(i)
			}
		}()
	}
	run(func(i int) { db.fail.Store(i%2 == 0) })
	run(func(int) { <-pool.requestReset(nil, nil) })
	for i := 0; i < 2; i++ {
		run(func(i int) {
			// keys[1] has no transactions, so its nonce never changes
			if nonce, err := pool.Nonce(addrs[1]); err == nil && nonce != readErrorsNonce {
				t.Errorf("wrong nonce: %d", nonce)
			}
			_, _ = pool.Nonce(addrs[0])
		})
		run(func(i int) {
			_ = pool.addRemoteSync(transaction(readErrorsNonce+uint64(i%20), 100000, keys[0]))
		})
	}
	wg.Wait()

	db.fail.Store(false)
	<-pool.requestReset(nil, nil)
	nonce, err := pool.Nonce(addrs[1])
	require.NoError(t, err)
	require.EqualValues(t, readErrorsNonce, nonce)
	require.NoError(t, validateTxPoolInternals(pool))
}

// journaledTxs returns the hashes of the transactions in a journal file.
func journaledTxs(t *testing.T, path string) []common.Hash {
	t.Helper()
	var hashes []common.Hash
	require.NoError(t, newTxJournal(path).load(func(txs []*types.Transaction) []error {
		for _, tx := range txs {
			hashes = append(hashes, tx.Hash())
		}
		return make([]error, len(txs))
	}))
	return hashes
}

// Journaled transactions that cannot be checked when the pool starts must stay
// in the file, and must be added once their accounts can be read.
func TestPoolKeepsJournalAfterReadErrors(t *testing.T) {
	for _, test := range []struct {
		name     string
		failRoot bool
		resend   func(*TxPool, *types.Transaction) error // sends the waiting transaction again
		cheaper  bool                                    // sends one with the same nonce and a lower price instead
		err      string
		added    int
		known    int
	}{
		{"account cannot be read", false, nil, false, readError, 1, 0},
		{"state cannot be opened", true, nil, false, "missing trie node", 1, 0},
		{"user sends the transaction again", false, (*TxPool).AddLocal, false, readError, 0, 1},
		{"peer sends the transaction again", false, (*TxPool).addRemoteSync, false, readError, 0, 1},
		{"peer sends a cheaper version", false, (*TxPool).addRemoteSync, true, readError, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			chain, keys := newUnreliableChain(t)
			addr := crypto.PubkeyToAddress(keys[0].PublicKey)
			valid := pricedTransaction(readErrorsNonce, 100000, big.NewInt(2), keys[0])
			resent := valid
			if test.cheaper {
				resent = transaction(readErrorsNonce, 100000, keys[0])
			}
			old := transaction(readErrorsNonce-1, 100000, keys[1])
			both := []common.Hash{valid.Hash(), old.Hash()}

			config := testTxPoolConfig
			config.Journal = filepath.Join(t.TempDir(), "transactions.rlp")
			journal := newTxJournal(config.Journal)
			require.NoError(t, journal.rotate(map[common.Address]types.Transactions{{}: {valid, old}}))
			require.NoError(t, journal.close())

			var (
				retriesMu sync.Mutex
				retries   [][]interface{}
			)
			defer log.Root().SetHandler(log.Root().GetHandler())
			log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
				if r.Msg == "Checked journaled transactions again" {
					retriesMu.Lock()
					defer retriesMu.Unlock()
					retries = append(retries, r.Ctx)
				}
				return nil
			}))

			// start twice without a readable account
			chain.db.fail.Store(true)
			chain.db.failRoot.Store(test.failRoot)
			for i := 0; i < 2; i++ {
				pool := NewTxPool(config, params.TestChainConfig, chain)
				_, err := pool.Nonce(addr)
				require.ErrorContains(t, err, test.err)
				<-pool.requestReset(nil, nil)
				requireStats(t, pool, 0, 0)
				pool.Stop()
				require.ElementsMatch(t, both, journaledTxs(t, config.Journal))
			}

			pool := NewTxPool(config, params.TestChainConfig, chain)
			defer pool.Stop()
			chain.db.failRoot.Store(false)
			chain.db.fail.Store(false)

			// the pool works again before the next block
			nonce, err := pool.Nonce(addr)
			require.NoError(t, err)
			require.EqualValues(t, readErrorsNonce, nonce)
			tx := transaction(0, 100000, keys[2])
			require.NoError(t, pool.AddLocal(tx))
			requireStats(t, pool, 1, 0)
			if test.resend != nil {
				require.NoError(t, test.resend(pool, resent))
				requireStats(t, pool, 2, 0)
			}

			<-pool.requestReset(nil, nil)
			requireStats(t, pool, 2, 0)
			require.NotNil(t, pool.Get(valid.Hash()))
			<-pool.requestReset(nil, nil) // nothing is waiting any more
			retriesMu.Lock()
			defer retriesMu.Unlock()
			require.Equal(t, [][]interface{}{{"added", test.added, "known", test.known, "dropped", 1, "waiting", 0}}, retries)
			pool.mu.Lock()
			defer pool.mu.Unlock()
			require.Len(t, pool.locals.accounts, 2)
			require.True(t, pool.locals.contains(addr), "the sender must be local again")
			require.NotNil(t, pool.all.GetLocal(valid.Hash()), "its transaction must be local again")
			require.ElementsMatch(t, []common.Hash{valid.Hash(), tx.Hash()}, journaledTxs(t, config.Journal))
		})
	}
}

// newPoolWithJournal returns a pool that couldn't check the transactions in its
// journal file yet, because their accounts couldn't be read. Now it can.
func newPoolWithJournal(t *testing.T, config TxPoolConfig, chain *unreliableChain, txs ...*types.Transaction) *TxPool {
	journal := newTxJournal(config.Journal)
	require.NoError(t, journal.rotate(map[common.Address]types.Transactions{{}: txs}))
	require.NoError(t, journal.close())
	chain.db.fail.Store(true)
	pool := NewTxPool(config, params.TestChainConfig, chain)
	t.Cleanup(pool.Stop)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	require.Len(t, pool.journal.unchecked, len(txs))
	chain.db.fail.Store(false)
	return pool
}

// With a full pool, the retry of a journaled transaction must not push out
// another one that a peer has sent again.
func TestPoolKeepsKnownJournaledTransactionWhenFull(t *testing.T) {
	chain, keys := newUnreliableChain(t)
	config := testTxPoolConfig
	config.Journal = filepath.Join(t.TempDir(), "transactions.rlp")
	config.GlobalSlots, config.GlobalQueue = 1, 1
	known := transaction(readErrorsNonce, 100000, keys[0])
	waiting := transaction(readErrorsNonce, 100000, keys[1])
	pool := newPoolWithJournal(t, config, chain, known, waiting)

	require.NoError(t, pool.addRemoteSync(known))
	other := pricedTransaction(0, 100000, big.NewInt(2), keys[2])
	require.NoError(t, pool.addRemoteSync(other))
	<-pool.requestReset(nil, nil)

	require.NotNil(t, pool.Get(known.Hash()), "the known transaction")
	require.NotNil(t, pool.Get(waiting.Hash()), "the waiting transaction")
	require.Nil(t, pool.Get(other.Hash()), "the transaction of a peer")
	require.ElementsMatch(t, []common.Hash{known.Hash(), waiting.Hash()}, journaledTxs(t, config.Journal))
}

// The metric must have the number of local transactions after every kind of
// change, also when remote ones become local.
func TestLocalTransactionsGauge(t *testing.T) {
	previous := localGauge
	t.Cleanup(func() { localGauge = previous }) // after the pool has stopped
	localGauge = &metrics.StandardGauge{}
	chain, keys := newUnreliableChain(t)
	config := testTxPoolConfig
	config.Journal = filepath.Join(t.TempDir(), "transactions.rlp")
	config.AccountQueue = 2
	journaled := transaction(readErrorsNonce, 100000, keys[0])
	pool := newPoolWithJournal(t, config, chain, journaled)
	check := func(want int, step string) {
		t.Helper()
		require.EqualValues(t, want, localGauge.Value(), step)
		require.Equal(t, want, pool.all.LocalCount(), step)
	}

	require.NoError(t, pool.addRemoteSync(journaled))
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce+1, 100000, keys[0])))
	check(0, "remote transactions")
	<-pool.requestReset(nil, nil)
	check(2, "the retry makes the sender local")
	require.NoError(t, pool.addRemoteSync(transaction(readErrorsNonce+3, 100000, keys[0])))
	check(3, "a peer sends one of a local account, which has to wait")
	require.NoError(t, pool.AddLocal(pricedTransaction(readErrorsNonce+3, 100000, big.NewInt(2), keys[0])))
	check(3, "a waiting one is replaced")
	require.NoError(t, pool.AddLocal(pricedTransaction(readErrorsNonce, 100000, big.NewInt(2), keys[0])))
	check(3, "a pending one is replaced")

	require.NoError(t, pool.addRemoteSync(transaction(0, 100000, keys[2])))
	check(3, "another account")
	require.NoError(t, pool.AddLocal(pricedTransaction(0, 100000, big.NewInt(2), keys[2])))
	check(4, "a local one replaces a remote one")
	pool.mu.Lock()
	for hash := range pool.all.locals {
		pool.removeTx(hash, true)
	}
	pool.mu.Unlock()
	check(0, "all are removed")
}

// The same must hold for a set-code transaction. The pool must not recover its
// authorities before it can read the account, and must then reserve them.
func TestPoolKeepsSetCodeJournalAfterReadErrors(t *testing.T) {
	defer func(meter metrics.Meter) { invalidTxMeter = meter }(invalidTxMeter)
	invalidTxMeter = metrics.NewMeterForced()
	defer invalidTxMeter.Stop()
	chain, keys := newUnreliableChain(t)
	auth := signedAuth(t, newKey(t))
	setCode := pricedSetCodeTx(t, readErrorsNonce, 1, keys[0], auth)
	legacy := transaction(readErrorsNonce, 100000, keys[1])
	both := []common.Hash{setCode.Hash(), legacy.Hash()}

	config := testTxPoolConfig
	config.Journal = filepath.Join(t.TempDir(), "transactions.rlp")
	journal := newTxJournal(config.Journal)
	require.NoError(t, journal.rotate(map[common.Address]types.Transactions{{}: {setCode, legacy}}))
	require.NoError(t, journal.close())

	chain.db.fail.Store(true)
	pool := NewTxPool(config, pragueTxPoolConfig(), chain)
	defer pool.Stop()
	recovered := new(atomic.Int64)
	pool.mu.Lock()
	pool.recoverAuthority = func(auth *types.SetCodeAuthorization) (common.Address, error) {
		recovered.Add(1)
		return auth.Authority()
	}
	pool.mu.Unlock()
	<-pool.requestReset(nil, nil)
	require.ErrorContains(t, pool.addRemoteSync(setCode), readError)
	requireStats(t, pool, 0, 0)
	pool.mu.Lock()
	unchecked := len(pool.journal.unchecked)
	pool.mu.Unlock()
	require.Equal(t, 2, unchecked)
	require.ElementsMatch(t, both, journaledTxs(t, config.Journal))
	require.Zero(t, recovered.Load())
	require.Zero(t, invalidTxMeter.Count(), "they are not known to be invalid")

	chain.db.fail.Store(false)
	<-pool.requestReset(nil, nil)
	requireStats(t, pool, 2, 0)
	require.EqualValues(t, 1, recovered.Load())
	require.NotNil(t, pool.all.GetLocal(setCode.Hash()))
	require.ErrorIs(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, keys[2], auth)), ErrAuthorityReserved)
}
