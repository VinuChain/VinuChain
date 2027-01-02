package gossip

import (
	"errors"
	"math/big"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter"
)

type failingTraceTable struct {
	kvdb.Store
	err error
}

func (db failingTraceTable) Get(key []byte) ([]byte, error) {
	if db.err != nil {
		return nil, db.err
	}
	return db.Store.Get(key)
}

type traceTxProducer struct {
	kvdb.FlushableDBProducer
	txs *failingTraceTable
}

func (p *traceTxProducer) OpenDB(name string) (kvdb.Store, error) {
	db, err := p.FlushableDBProducer.OpenDB(name)
	if err == nil && name == "evm/X" {
		p.txs = &failingTraceTable{Store: db}
		return p.txs, nil
	}
	return db, err
}

func TestTraceBlockTransactionReadErrors(t *testing.T) {
	p := &traceTxProducer{FlushableDBProducer: flushable.NewSyncedPool(memorydb.NewProducer(""), []byte{0})}
	s := NewStore(p, LiteStoreConfig())
	defer s.Close()
	require.NotNil(t, p.txs)
	id := common.Hash{42}
	s.SetBlock(1, &inter.Block{Txs: []common.Hash{id}})
	require.NoError(t, p.txs.Put(id.Bytes(), []byte{0xff}))
	txs, found, err := s.TraceBlockTransactions(1)
	require.ErrorContains(t, err, "decode record")
	require.ErrorContains(t, err, id.Hex())
	require.True(t, found)
	require.Empty(t, txs)
	p.txs.err = errors.New("transaction read failed")
	txs, found, err = s.TraceBlockTransactions(1)
	require.ErrorIs(t, err, p.txs.err)
	require.True(t, found)
	require.Empty(t, txs)
}

func TestTraceBlockInconsistentRecords(t *testing.T) {
	s := NewMemStore()
	defer s.Close()
	tx := types.NewTransaction(1, common.Address{}, new(big.Int), 0, new(big.Int), nil)
	s.EvmStore().SetTx(tx.Hash(), tx)
	wrong := common.Hash{9}
	s.EvmStore().SetTx(wrong, tx)
	check := func(t *testing.T, block *inter.Block, want string) {
		t.Helper()
		s.SetBlock(1, block)
		txs, found, err := s.TraceBlockTransactions(1)
		require.ErrorContains(t, err, want)
		require.True(t, found)
		require.Empty(t, txs)
	}
	t.Run("internal", func(t *testing.T) {
		check(t, &inter.Block{InternalTxs: []common.Hash{wrong}}, "transaction hash")
	})
	t.Run("ordinary", func(t *testing.T) {
		check(t, &inter.Block{Txs: []common.Hash{wrong}}, "transaction hash")
	})
	e := new(inter.MutableEventPayload)
	e.SetVersion(1)
	e.SetEpoch(1)
	e.SetTxs(types.Transactions{tx})
	e.SetPayloadHash(inter.CalcPayloadHash(e))
	event := e.Build()
	t.Run("event key", func(t *testing.T) {
		id := hash.Event{9}
		data, err := rlp.EncodeToBytes(event)
		require.NoError(t, err)
		require.NoError(t, s.table.Events.Put(id.Bytes(), data))
		check(t, &inter.Block{Events: hash.Events{id}}, "event ID")
	})
	t.Run("event payload", func(t *testing.T) {
		e.SetPayloadHash(hash.Hash{7})
		bad := e.Build()
		s.SetEvent(bad)
		check(t, &inter.Block{Events: hash.Events{bad.ID()}}, "payload hash")
	})
	t.Run("corrupt event", func(t *testing.T) {
		require.NoError(t, s.table.Events.Put(event.ID().Bytes(), []byte{0xff}))
		check(t, &inter.Block{Events: hash.Events{event.ID()}}, "decode record")
	})
	s.SetEvent(event)
	for name, skipped := range map[string][]uint32{
		"past last": {2}, "duplicate": {0, 0}, "out of order": {1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			check(t, &inter.Block{Txs: []common.Hash{tx.Hash()}, Events: hash.Events{event.ID()}, SkippedTxs: skipped}, "skipped transaction")
		})
	}
}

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
