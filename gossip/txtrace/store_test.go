package txtrace

import (
	"errors"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

type traceTable struct {
	kvdb.Store
	iterErr  error
	released bool
}

type traceIterator struct {
	kvdb.Iterator
	db *traceTable
}

func (db *traceTable) NewIterator(prefix, start []byte) kvdb.Iterator {
	db.released = false
	return &traceIterator{db.Store.NewIterator(prefix, start), db}
}

func (it *traceIterator) Error() error { return errors.Join(it.Iterator.Error(), it.db.iterErr) }
func (it *traceIterator) Release() {
	it.db.released = true
	it.Iterator.Release()
}

func TestTraceStoreIteration(t *testing.T) {
	mem, err := memorydb.NewProducer("").OpenDB("traces")
	require.NoError(t, err)
	db := &traceTable{Store: mem}
	s := NewStore(db)
	defer s.Close()
	id := common.Hash{1}
	_, present, err := s.LookupTx(id)
	require.NoError(t, err)
	require.False(t, present)
	require.NoError(t, s.SetTxTrace(id, []byte{}))
	raw, present, err := s.LookupTx(id)
	require.NoError(t, err)
	require.True(t, present)
	require.Empty(t, raw)
	require.NoError(t, s.SetTxTrace(common.Hash{2}, []byte{2}))
	var seen []common.Hash
	require.NoError(t, s.ForEachTxtrace(func(key common.Hash, value []byte) bool {
		seen = append(seen, key)
		return false
	}))
	require.Len(t, seen, 1)
	require.True(t, db.released)
	db.iterErr = errors.New("iteration failed")
	seen = nil
	err = s.ForEachTxtrace(func(key common.Hash, value []byte) bool {
		seen = append(seen, key)
		return true
	})
	require.ErrorIs(t, err, db.iterErr)
	require.ElementsMatch(t, []common.Hash{id, {2}}, seen)
	require.True(t, db.released)
}

func TestTraceStoreRejectsMalformedKeys(t *testing.T) {
	for _, n := range []int{common.HashLength - 1, common.HashLength + 1} {
		mem, err := memorydb.NewProducer("").OpenDB("traces")
		require.NoError(t, err)
		db := &traceTable{Store: mem}
		s := NewStore(db)
		require.NoError(t, db.Put(make([]byte, n), []byte{42}))
		called := false
		err = s.ForEachTxtrace(func(common.Hash, []byte) bool {
			called = true
			return true
		})
		require.ErrorContains(t, err, "trace key")
		require.False(t, called)
		require.True(t, db.released)
		s.Close()
	}
}
