package evmcore

import (
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/metrics"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

// validateAuthorityIndex checks the index against authorities that are
// recovered again from the pooled transactions. The pool lock must be held.
func validateAuthorityIndex(pool *TxPool) error {
	want := make(map[common.Address]map[common.Hash]struct{})
	wantOfTx := make(map[common.Hash][]common.Address)
	pool.all.Range(func(hash common.Hash, tx *types.Transaction, _ bool) bool {
		auths := tx.SetCodeAuthorizations()
		for i := range auths {
			authority, err := auths[i].Authority()
			if err != nil {
				continue
			}
			if !slices.Contains(wantOfTx[hash], authority) {
				wantOfTx[hash] = append(wantOfTx[hash], authority)
			}
			if want[authority] == nil {
				want[authority] = make(map[common.Hash]struct{})
			}
			want[authority][hash] = struct{}{}
		}
		return true
	}, true, true)

	if have := len(pool.all.authorities); have != len(wantOfTx) {
		return fmt.Errorf("authorities of %d transactions, want %d", have, len(wantOfTx))
	}
	for hash, authorities := range wantOfTx {
		if have := pool.all.authorities[hash]; !slices.Equal(have, authorities) {
			return fmt.Errorf("transaction %s has authorities %v, want %v", hash, have, authorities)
		}
	}
	if have := len(pool.all.byAuthority); have != len(want) {
		return fmt.Errorf("%d indexed authorities, want %d", have, len(want))
	}
	for authority, hashes := range want {
		if have := len(pool.all.byAuthority[authority]); have != len(hashes) {
			return fmt.Errorf("authority %s has %d transactions, want %d", authority, have, len(hashes))
		}
		for hash := range hashes {
			if _, ok := pool.all.byAuthority[authority][hash]; !ok {
				return fmt.Errorf("authority %s misses transaction %s", authority, hash)
			}
		}
	}
	return nil
}

func signedAuth(t testing.TB, key *ecdsa.PrivateKey) types.SetCodeAuthorization {
	auth, err := types.SignSetCode(key, types.SetCodeAuthorization{
		ChainID: params.TestChainConfig.ChainID,
		Address: common.HexToAddress("0x5678"),
	})
	require.NoError(t, err)
	return auth
}

func pricedSetCodeTx(t testing.TB, nonce uint64, price int64, key *ecdsa.PrivateKey, auths ...types.SetCodeAuthorization) *types.Transaction {
	tx, err := types.SignNewTx(key, types.NewPragueSigner(params.TestChainConfig.ChainID), &types.SetCodeTx{
		ChainID:   params.TestChainConfig.ChainID,
		Nonce:     nonce,
		GasTipCap: big.NewInt(price),
		GasFeeCap: big.NewInt(price),
		Gas:       params.TxGas + uint64(len(auths))*params.CallNewAccountGas,
		Value:     new(big.Int),
		AuthList:  auths,
	})
	require.NoError(t, err)
	return tx
}

func configuredPool(t testing.TB, configure func(*TxPoolConfig)) *TxPool {
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	config := testTxPoolConfig
	configure(&config)
	pool := NewTxPool(config, pragueTxPoolConfig(), &testBlockChain{statedb, 10_000_000, new(event.Feed)})
	t.Cleanup(pool.Stop)
	return pool
}

// authorityPool is a pool that counts the authorities it recovers.
func authorityPool(t testing.TB) (*TxPool, *atomic.Int64) {
	pool := configuredPool(t, func(*TxPoolConfig) {})
	recovered := new(atomic.Int64)
	pool.mu.Lock()
	pool.recoverAuthority = func(auth *types.SetCodeAuthorization) (common.Address, error) {
		recovered.Add(1)
		return auth.Authority()
	}
	pool.mu.Unlock()
	return pool, recovered
}

func fundedKey(t testing.TB, pool *TxPool) (*ecdsa.PrivateKey, common.Address) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	addr := crypto.PubkeyToAddress(key.PublicKey)
	testAddBalance(pool, addr, big.NewInt(1_000_000_000_000))
	return key, addr
}

func newKey(t testing.TB) *ecdsa.PrivateKey {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	return key
}

// The pool must reject a transaction for its balance or gas before it recovers
// any authority.
func TestSetCodeTxBasicChecksComeFirst(t *testing.T) {
	pool, recovered := authorityPool(t)
	auths := []types.SetCodeAuthorization{signedAuth(t, newKey(t)), signedAuth(t, newKey(t))}

	unfunded := pricedSetCodeTx(t, 0, 1, newKey(t), auths...)
	require.ErrorIs(t, pool.addRemoteSync(unfunded), ErrInsufficientFunds)

	key, _ := fundedKey(t, pool)
	require.ErrorIs(t, pool.addRemoteSync(setCodeTx(0, params.TxGas, key, auths)), ErrIntrinsicGas)
	require.Zero(t, recovered.Load())

	require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, auths...)))
	require.EqualValues(t, len(auths), recovered.Load(), "each authority must be recovered once")
	require.NoError(t, validateTxPoolInternals(pool))
}

// The pool must not hold its lock while it recovers authorities.
func TestSetCodeAuthoritiesRecoveredWithoutLock(t *testing.T) {
	pool, _ := authorityPool(t)
	key, _ := fundedKey(t, pool)

	locked := false
	pool.mu.Lock()
	pool.recoverAuthority = func(auth *types.SetCodeAuthorization) (common.Address, error) {
		// The background loop can hold the lock for a moment
		for deadline := time.Now().Add(5 * time.Second); !pool.mu.TryLock(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				locked = true
				return auth.Authority()
			}
		}
		pool.mu.Unlock()
		return auth.Authority()
	}
	pool.mu.Unlock()

	require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, newKey(t)))))
	require.False(t, locked)
}

// A transaction that fails the checks before the recovery must stay rejected if
// it would pass them later. Its authorities would be recovered under the lock.
func TestSetCodeTxFundedDuringRecovery(t *testing.T) {
	pool, _ := authorityPool(t)
	funded, _ := fundedKey(t, pool)
	late := newKey(t)

	txs := []*types.Transaction{pricedSetCodeTx(t, 0, 1, funded, signedAuth(t, newKey(t)))}
	for nonce := uint64(0); nonce < 5; nonce++ {
		txs = append(txs, pricedSetCodeTx(t, nonce, 1, late, signedAuth(t, newKey(t))))
	}
	recovered := 0
	pool.mu.Lock()
	pool.recoverAuthority = func(auth *types.SetCodeAuthorization) (common.Address, error) {
		if recovered++; recovered == 1 {
			testAddBalance(pool, crypto.PubkeyToAddress(late.PublicKey), big.NewInt(1_000_000_000_000))
		}
		return auth.Authority()
	}
	pool.mu.Unlock()

	errs := pool.AddRemotesSync(txs)
	require.NoError(t, errs[0])
	for _, err := range errs[1:] {
		require.ErrorIs(t, err, ErrInsufficientFunds)
	}
	require.Equal(t, 1, recovered)
	require.NoError(t, pool.addRemoteSync(txs[1]), "it can be sent again")
	require.NoError(t, validateTxPoolInternals(pool))
}

// A batch of remote transactions has a limit for authorizations, but no
// transaction is too large on its own.
func TestRemoteAuthorizationsLimit(t *testing.T) {
	const count = maxRemoteAuthorizations*3/10 + 1 // the limit is within the fourth transaction
	batch := func(pool *TxPool) (txs []*types.Transaction) {
		for i := 0; i < 5; i++ {
			key, _ := fundedKey(t, pool)
			auths := slices.Repeat([]types.SetCodeAuthorization{signedAuth(t, newKey(t))}, count)
			if i == 4 {
				auths = auths[:1]
			}
			txs = append(txs, pricedSetCodeTx(t, 0, 1, key, auths...))
		}
		return txs
	}

	defer func(meter metrics.Meter) { invalidTxMeter = meter }(invalidTxMeter)
	invalidTxMeter = metrics.NewMeterForced()
	defer invalidTxMeter.Stop()

	pool, recovered := authorityPool(t)
	txs := batch(pool)
	errs := pool.AddRemotesSync(txs)
	for i, err := range errs {
		if i == 3 {
			require.ErrorIs(t, err, ErrTooManyAuthorizations)
		} else {
			require.NoError(t, err)
		}
	}
	require.LessOrEqual(t, recovered.Load(), int64(maxRemoteAuthorizations))
	require.Zero(t, invalidTxMeter.Count(), "it is not known to be invalid")
	require.NoError(t, pool.addRemoteSync(txs[3]))
	require.NoError(t, validateTxPoolInternals(pool))

	pool, _ = authorityPool(t)
	for _, err := range pool.addTxs(batch(pool), true, true) {
		require.NoError(t, err, "local transactions have no limit")
	}
}

// Each error must be at the position of its transaction, whichever step finds it.
func TestAddTxsErrorPositions(t *testing.T) {
	pool, _ := authorityPool(t)
	key := func() *ecdsa.PrivateKey {
		key, _ := fundedKey(t, pool)
		return key
	}
	known := transaction(0, 100000, key())
	require.NoError(t, pool.addRemoteSync(known))
	wrongChain, err := types.SignNewTx(key(), types.NewEIP155Signer(big.NewInt(99)), &types.LegacyTx{Gas: 100000, GasPrice: big.NewInt(1)})
	require.NoError(t, err)
	reserved := signedAuth(t, newKey(t))

	batch := []struct {
		tx   *types.Transaction
		want error
	}{
		{pricedSetCodeTx(t, 0, 1, newKey(t), signedAuth(t, newKey(t))), ErrInsufficientFunds}, // before the recovery
		{known, ErrAlreadyKnown},
		{pricedSetCodeTx(t, 0, 1, key(), reserved), nil},
		{wrongChain, ErrInvalidSender},
		{pricedSetCodeTx(t, 0, 1, key(), reserved), ErrAuthorityReserved}, // under the lock
		{transaction(0, 100000, key()), nil},
		{pricedSetCodeTx(t, 0, 1, newKey(t), signedAuth(t, newKey(t))), ErrInsufficientFunds},
		{transaction(0, 100000, newKey(t)), ErrInsufficientFunds}, // under the lock
		{known, ErrAlreadyKnown},
		{pricedSetCodeTx(t, 0, 1, key(), signedAuth(t, newKey(t))), nil},
	}
	txs := make([]*types.Transaction, len(batch))
	for i := range batch {
		txs[i] = batch[i].tx
	}
	errs := pool.AddRemotesSync(txs)
	require.Len(t, errs, len(batch))
	for i := range batch {
		require.ErrorIs(t, errs[i], batch[i].want, i)
	}
	require.NoError(t, validateTxPoolInternals(pool))
}

// Transactions that are added under the lock, such as after a reset, must get
// into the index too.
func TestSetCodeAuthoritiesAddedUnderLock(t *testing.T) {
	pool, recovered := authorityPool(t)
	key, _ := fundedKey(t, pool)
	auth := signedAuth(t, newKey(t))

	pool.mu.Lock()
	errs, _ := pool.addTxsLocked([]*types.Transaction{pricedSetCodeTx(t, 0, 1, key, auth)}, false, nil)
	pool.mu.Unlock()
	require.NoError(t, errs[0])
	require.EqualValues(t, 1, recovered.Load())
	require.NoError(t, validateTxPoolInternals(pool))
	require.Nil(t, pool.authorities)

	other, _ := fundedKey(t, pool)
	require.ErrorIs(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, other, auth)), ErrAuthorityReserved)
}

// An authority is reserved exactly as long as a transaction in the pool uses it.
func TestSetCodeAuthorityIndex(t *testing.T) {
	first, second := newKey(t), newKey(t)

	// other checks whether another sender may use the authority now
	other := func(t *testing.T, pool *TxPool, authority *ecdsa.PrivateKey, want error) {
		t.Helper()
		require.NoError(t, validateTxPoolInternals(pool))
		key, _ := fundedKey(t, pool)
		tx := pricedSetCodeTx(t, 0, 100, key, signedAuth(t, authority))
		err := pool.addRemoteSync(tx)
		if want != nil {
			require.ErrorIs(t, err, want)
			return
		}
		require.NoError(t, err)
		pool.mu.Lock()
		pool.removeTx(tx.Hash(), true)
		pool.mu.Unlock()
		require.NoError(t, validateTxPoolInternals(pool))
	}

	t.Run("add", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, _ := fundedKey(t, pool)
		invalid := signedAuth(t, second)
		invalid.V = 9
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first), signedAuth(t, first), invalid)))
		other(t, pool, first, ErrAuthorityReserved)
		other(t, pool, second, nil)
	})

	t.Run("replace pending", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first))))
		// The same authority is allowed in a replacement
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 10, key, signedAuth(t, first), signedAuth(t, second))))
		other(t, pool, first, ErrAuthorityReserved)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 20, key, signedAuth(t, second))))
		other(t, pool, first, nil)
		other(t, pool, second, ErrAuthorityReserved)
		// A replacement that is too cheap changes nothing
		require.ErrorIs(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 20, key, signedAuth(t, first))), ErrReplaceUnderpriced)
		other(t, pool, first, nil)
	})

	t.Run("replace queued", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 1, 1, key, signedAuth(t, first))))
		other(t, pool, first, ErrAuthorityReserved)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 1, 10, key, signedAuth(t, second))))
		other(t, pool, first, nil)
		other(t, pool, second, ErrAuthorityReserved)
	})

	t.Run("same sender, other nonce", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first))))
		require.ErrorIs(t, pool.addRemoteSync(pricedSetCodeTx(t, 1, 1, key, signedAuth(t, first))), ErrAuthorityReserved)
	})

	t.Run("drop", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first))))
		pool.SetGasPrice(big.NewInt(50))
		require.Zero(t, pool.all.Count())
		other(t, pool, first, nil)
	})

	t.Run("block inclusion", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, addr := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first))))
		<-pool.requestReset(nil, nil)
		other(t, pool, first, ErrAuthorityReserved)
		testSetNonce(pool, addr, 1)
		<-pool.requestReset(nil, nil)
		require.Zero(t, pool.all.Count())
		other(t, pool, first, nil)
	})

	t.Run("local", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first))))
		// The first transaction becomes local together with its sender
		require.NoError(t, pool.AddLocal(pricedSetCodeTx(t, 1, 1, key, signedAuth(t, second))))
		require.Zero(t, pool.all.RemoteCount())
		other(t, pool, first, ErrAuthorityReserved)
		other(t, pool, second, ErrAuthorityReserved)
	})

	t.Run("journal", func(t *testing.T) {
		journal := func(config *TxPoolConfig) {
			config.NoLocals, config.Journal = false, filepath.Join(t.TempDir(), "transactions.rlp")
		}
		pool := configuredPool(t, journal)
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.AddLocal(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first))))
		// The same configuration and state, as after a restart
		restarted := NewTxPool(pool.config, pool.chainconfig, pool.chain)
		defer restarted.Stop()
		require.Equal(t, 1, restarted.all.Count())
		other(t, restarted, first, ErrAuthorityReserved)
	})

	t.Run("full pool", func(t *testing.T) {
		pool := configuredPool(t, func(config *TxPoolConfig) { config.GlobalSlots, config.GlobalQueue = 1, 1 })
		for i, authority := range []*ecdsa.PrivateKey{first, second, newKey(t)} {
			key, _ := fundedKey(t, pool)
			require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, int64(1+i), key, signedAuth(t, authority))))
		}
		require.Equal(t, 2, pool.all.Count())
		require.NoError(t, validateTxPoolInternals(pool))
		require.NotContains(t, pool.all.byAuthority, crypto.PubkeyToAddress(first.PublicKey))
		require.Contains(t, pool.all.byAuthority, crypto.PubkeyToAddress(second.PublicKey))
	})

	t.Run("queue expiry", func(t *testing.T) {
		defer func(old time.Duration) { evictionInterval = old }(evictionInterval)
		evictionInterval = 20 * time.Millisecond
		pool := configuredPool(t, func(config *TxPoolConfig) { config.Lifetime = time.Second })
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 1, 1, key, signedAuth(t, first))))
		require.Eventually(t, func() bool { return pool.all.Count() == 0 }, 10*time.Second, 10*time.Millisecond)
		other(t, pool, first, nil)
	})

	t.Run("account queue limit", func(t *testing.T) {
		pool := configuredPool(t, func(config *TxPoolConfig) { config.AccountQueue = 1 })
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 1, 1, key, signedAuth(t, first))))
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 2, 1, key, signedAuth(t, second))))
		require.Equal(t, 1, pool.all.Count())
		other(t, pool, first, ErrAuthorityReserved)
		other(t, pool, second, nil)
	})

	t.Run("queue truncation", func(t *testing.T) {
		pool := configuredPool(t, func(config *TxPoolConfig) { config.GlobalQueue = 1 })
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 1, 1, key, signedAuth(t, first))))
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 2, 1, key, signedAuth(t, second))))
		require.Equal(t, 1, pool.all.Count())
		other(t, pool, first, ErrAuthorityReserved)
		other(t, pool, second, nil)
	})

	t.Run("pending truncation", func(t *testing.T) {
		pool := configuredPool(t, func(config *TxPoolConfig) { config.AccountSlots, config.GlobalSlots = 1, 1 })
		key, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first))))
		// Truncation compares accounts, so it needs a second one
		neighbor, _ := fundedKey(t, pool)
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, neighbor, signedAuth(t, newKey(t)))))
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 1, 1, key, signedAuth(t, second))))
		require.Equal(t, 2, pool.all.Count())
		require.NoError(t, validateTxPoolInternals(pool))
		require.Contains(t, pool.all.byAuthority, crypto.PubkeyToAddress(first.PublicKey))
		require.NotContains(t, pool.all.byAuthority, crypto.PubkeyToAddress(second.PublicKey))
	})

	t.Run("demotion", func(t *testing.T) {
		pool, _ := authorityPool(t)
		key, addr := fundedKey(t, pool)
		cheap := pricedSetCodeTx(t, 1, 1, key, signedAuth(t, second))
		require.NoError(t, pool.addRemoteSync(pricedSetCodeTx(t, 0, 1, key, signedAuth(t, first), signedAuth(t, first))))
		require.NoError(t, pool.addRemoteSync(cheap))
		pool.mu.Lock()
		pool.currentState.SetBalance(addr, cheap.Cost())
		pool.mu.Unlock()
		<-pool.requestReset(nil, nil)
		pending, queued := pool.Stats()
		require.Equal(t, []int{0, 1}, []int{pending, queued})
		other(t, pool, first, nil)
		other(t, pool, second, ErrAuthorityReserved)
	})
}

// Transactions that arrive at the same time must not share an authority.
func TestSetCodeAuthorityConcurrentAdds(t *testing.T) {
	pool, _ := authorityPool(t)
	auths := []types.SetCodeAuthorization{signedAuth(t, newKey(t)), signedAuth(t, newKey(t)), signedAuth(t, newKey(t))}

	txs := make([]*types.Transaction, 12)
	for i := range txs {
		key, _ := fundedKey(t, pool)
		txs[i] = pricedSetCodeTx(t, 0, 1, key, auths[i%len(auths)])
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, len(txs))
	for i := range txs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = pool.addRemoteSync(txs[i])
		}()
	}
	close(start)
	wg.Wait()
	added := 0
	for _, err := range errs {
		if err == nil {
			added++
		} else {
			require.ErrorIs(t, err, ErrAuthorityReserved)
		}
	}
	require.Equal(t, len(auths), added)
	require.NoError(t, validateTxPoolInternals(pool))
}
