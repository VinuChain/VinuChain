package evmcore

import (
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

// validateAuthorityIndex checks the index against authorities that are
// recovered again from the pooled transactions. The pool lock must be held.
func validateAuthorityIndex(pool *TxPool) error {
	want := make(map[common.Address]map[common.Hash]struct{})
	setCode := 0
	pool.all.Range(func(hash common.Hash, tx *types.Transaction, _ bool) bool {
		auths := tx.SetCodeAuthorizations()
		valid := false
		for i := range auths {
			authority, err := auths[i].Authority()
			if err != nil {
				continue
			}
			valid = true
			if want[authority] == nil {
				want[authority] = make(map[common.Hash]struct{})
			}
			want[authority][hash] = struct{}{}
		}
		if valid {
			setCode++
		}
		return true
	}, true, true)

	if have := len(pool.all.authorities); have != setCode {
		return fmt.Errorf("authorities of %d transactions, want %d", have, setCode)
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

// authorityPool is a pool that counts the authorities it recovers.
func authorityPool(t testing.TB) (*TxPool, *atomic.Int64) {
	pool, _ := setupTxPoolWithConfig(pragueTxPoolConfig())
	t.Cleanup(pool.Stop)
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

// Transactions that are added under the lock, such as after a reset, must get
// into the index too.
func TestSetCodeAuthoritiesAddedUnderLock(t *testing.T) {
	pool, recovered := authorityPool(t)
	key, _ := fundedKey(t, pool)
	auth := signedAuth(t, newKey(t))

	pool.mu.Lock()
	errs, _ := pool.addTxsLocked([]*types.Transaction{pricedSetCodeTx(t, 0, 1, key, auth)}, false)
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
}

// Transactions that arrive at the same time must not share an authority.
func TestSetCodeAuthorityConcurrentAdds(t *testing.T) {
	pool, _ := authorityPool(t)
	auths := []types.SetCodeAuthorization{signedAuth(t, newKey(t)), signedAuth(t, newKey(t)), signedAuth(t, newKey(t))}

	var wg sync.WaitGroup
	var added atomic.Int64
	for i := 0; i < 12; i++ {
		key, _ := fundedKey(t, pool)
		tx := pricedSetCodeTx(t, 0, 1, key, auths[i%len(auths)])
		wg.Add(1)
		go func() {
			defer wg.Done()
			if pool.addRemoteSync(tx) == nil {
				added.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, len(auths), added.Load())
	require.NoError(t, validateTxPoolInternals(pool))
}
