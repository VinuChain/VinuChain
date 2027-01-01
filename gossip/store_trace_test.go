package gossip

import (
	"errors"
	"math/big"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter"
)

type failingTraceTable struct {
	kvdb.Store
	err error
}

func (db failingTraceTable) Get([]byte) ([]byte, error) { return nil, db.err }

func TestTraceStoreLookupFailures(t *testing.T) {
	s := NewMemStore()
	defer s.Close()
	_, err := s.TraceBlockHeight()
	require.ErrorContains(t, err, "latest block state is missing")
	require.NoError(t, s.table.BlockEpochState.Put([]byte(sKey), []byte{0xff}))
	_, err = s.TraceBlockHeight()
	require.ErrorContains(t, err, "decode record")

	txs, found, err := s.TraceBlockTransactions(0)
	require.NoError(t, err)
	require.True(t, found)
	require.Empty(t, txs)
	txs, found, err = s.TraceBlockTransactions(1)
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, txs)
	require.NoError(t, s.table.Blocks.Put(idx.Block(1).Bytes(), []byte{0xff}))
	_, _, err = s.TraceBlockTransactions(1)
	require.ErrorContains(t, err, "decode record")

	for _, block := range []*inter.Block{
		{InternalTxs: []common.Hash{{1}}},
		{Txs: []common.Hash{{2}}},
		{Events: hash.Events{{3}}},
	} {
		s.SetBlock(1, block)
		txs, found, err := s.TraceBlockTransactions(1)
		require.ErrorContains(t, err, "not found")
		require.True(t, found)
		require.Empty(t, txs)
	}
	readErr := errors.New("read failed")
	s.table.Events = failingTraceTable{s.table.Events, readErr}
	_, _, err = s.TraceBlockTransactions(1)
	require.ErrorIs(t, err, readErr)
	s.table.Blocks = failingTraceTable{s.table.Blocks, readErr}
	_, _, err = s.TraceBlockTransactions(1)
	require.ErrorIs(t, err, readErr)
	s.table.BlockEpochState = failingTraceTable{s.table.BlockEpochState, readErr}
	_, err = s.TraceBlockHeight()
	require.ErrorIs(t, err, readErr)
}

func TestTraceBlockTransactionsMatchNode(t *testing.T) {
	s := NewMemStore()
	defer s.Close()
	newTx := func(n uint64) *types.Transaction {
		return types.NewTransaction(n, common.Address{}, new(big.Int), 0, new(big.Int), nil)
	}
	internal, regular, skipped, applied := newTx(1), newTx(2), newTx(3), newTx(4)
	s.EvmStore().SetTx(internal.Hash(), internal)
	s.EvmStore().SetTx(regular.Hash(), regular)
	e := new(inter.MutableEventPayload)
	e.SetVersion(1)
	e.SetEpoch(1)
	e.SetTxs(types.Transactions{skipped, applied})
	e.SetPayloadHash(inter.CalcPayloadHash(e))
	event := e.Build()
	s.SetEvent(event)
	block := &inter.Block{
		InternalTxs: []common.Hash{internal.Hash()},
		Txs:         []common.Hash{regular.Hash()},
		Events:      hash.Events{event.ID()},
		SkippedTxs:  []uint32{2},
	}
	s.SetBlock(1, block)
	txs, found, err := s.TraceBlockTransactions(1)
	require.NoError(t, err)
	require.True(t, found)
	want := s.GetBlockTxs(1, block)
	require.Len(t, want, 3)
	require.Len(t, txs, len(want))
	for i, tx := range want {
		require.Equal(t, tx.Hash(), txs[i].Hash())
	}
}
