package evmstore

import (
	"errors"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

type failingTxTable struct {
	kvdb.Store
	err error
}

func (db failingTxTable) Get([]byte) ([]byte, error) { return nil, db.err }

func TestReadTxReturnsLookupErrors(t *testing.T) {
	s := cachedStore()
	defer s.Close()
	id := common.Hash{1}
	tx, err := s.ReadTx(id)
	require.NoError(t, err)
	require.Nil(t, tx)

	require.NoError(t, s.table.Txs.Put(id.Bytes(), []byte{0xff}))
	tx, err = s.ReadTx(id)
	require.ErrorContains(t, err, "decode record")
	require.Nil(t, tx)

	failure := errors.New("read failed")
	s.table.Txs = failingTxTable{s.table.Txs, failure}
	tx, err = s.ReadTx(id)
	require.ErrorIs(t, err, failure)
	require.Nil(t, tx)
}
