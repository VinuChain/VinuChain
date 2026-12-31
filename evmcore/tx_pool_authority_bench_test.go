package evmcore

import (
	"crypto/ecdsa"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

// BenchmarkSetCodeTx measures how long the pool needs to reject a set-code
// transaction, depending on the set-code transactions that it already holds.
func BenchmarkSetCodeTx(b *testing.B) {
	b.Run("empty pool", func(b *testing.B) { benchmarkSetCodeTx(b, 0, 0) })
	b.Run("100 small transactions", func(b *testing.B) { benchmarkSetCodeTx(b, 100, 3) })
	b.Run("one large transaction", func(b *testing.B) { benchmarkSetCodeTx(b, 1, 300) })
}

func benchmarkSetCodeTx(b *testing.B, pooled, pooledAuths int) {
	const auths = 3

	pool, _ := setupTxPoolWithConfig(pragueTxPoolConfig())
	defer pool.Stop()

	newTx := func(funded bool, count int, last *ecdsa.PrivateKey) *types.Transaction {
		key, err := crypto.GenerateKey()
		require.NoError(b, err)
		if funded {
			testAddBalance(pool, crypto.PubkeyToAddress(key.PublicKey), big.NewInt(1_000_000_000))
		}
		list := make([]types.SetCodeAuthorization, count)
		for i := range list {
			authority := last
			if authority == nil || i < count-1 {
				authority, err = crypto.GenerateKey()
				require.NoError(b, err)
			}
			list[i], err = types.SignSetCode(authority, types.SetCodeAuthorization{
				ChainID: params.TestChainConfig.ChainID,
				Address: common.HexToAddress("0x5678"),
			})
			require.NoError(b, err)
		}
		return setCodeTx(0, params.TxGas+uint64(count)*params.CallNewAccountGas, key, list)
	}

	reserved, err := crypto.GenerateKey()
	require.NoError(b, err)
	for i := 0; i < pooled; i++ {
		last := reserved
		if i > 0 {
			last = nil
		}
		require.NoError(b, pool.addRemoteSync(newTx(true, pooledAuths, last)))
	}

	for _, test := range []struct {
		name string
		tx   *types.Transaction
		want error
	}{
		{"unfunded", newTx(false, auths, nil), ErrInsufficientFunds},
		{"reserved", newTx(true, auths, reserved), ErrAuthorityReserved},
	} {
		if pooled == 0 && test.want == ErrAuthorityReserved {
			continue
		}
		b.Run(test.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				require.ErrorIs(b, pool.AddRemotes([]*types.Transaction{test.tx})[0], test.want)
			}
		})
	}
}
