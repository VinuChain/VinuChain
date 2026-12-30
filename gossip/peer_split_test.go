package gossip

import (
	"testing"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
)

// A peer drops the set-code transactions of a batch that exceed its budget.
func TestSplitTransactions_AuthorizationBudget(t *testing.T) {
	var txs types.Transactions
	for nonce, authorizations := range []int{0, 301, 301, 0, 301, 301, 1, 1500, 0, 1, 1000, 0} {
		if authorizations == 0 {
			txs = append(txs, types.NewTx(&types.LegacyTx{Nonce: uint64(nonce)}))
			continue
		}
		txs = append(txs, types.NewTx(&types.SetCodeTx{
			Nonce:    uint64(nonce),
			AuthList: make([]types.SetCodeAuthorization, authorizations),
		}))
	}

	var sent types.Transactions
	var sizes []int
	SplitTransactions(txs, func(batch types.Transactions) {
		var receiver evmcore.AuthorizationBudget
		for _, tx := range batch {
			require.True(t, receiver.Take(tx))
		}
		sent = append(sent, batch...)
		sizes = append(sizes, len(batch))
	})
	require.Equal(t, txs, sent)
	require.Equal(t, []int{5, 2, 2, 1, 2}, sizes)
}
