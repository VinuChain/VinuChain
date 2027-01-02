package rlpstore

import (
	"errors"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/stretchr/testify/require"
)

type readTable struct {
	kvdb.Store
	raw     []byte
	present bool
	hasErr  error
}

func (db readTable) Get([]byte) ([]byte, error) { return db.raw, nil }
func (db readTable) Has([]byte) (bool, error)   { return db.present, db.hasErr }

func TestReadDistinguishesEmptyRecords(t *testing.T) {
	key := []byte("block")
	value, err := Read[uint64](readTable{}, key)
	require.NoError(t, err)
	require.Nil(t, value)

	// A reopened LevelDB can return nil for an existing empty value.
	for _, raw := range [][]byte{nil, {}} {
		value, err = Read[uint64](readTable{raw: raw, present: true}, key)
		require.ErrorContains(t, err, "decode record")
		require.Nil(t, value)
	}
	failure := errors.New("presence lookup failed")
	value, err = Read[uint64](readTable{hasErr: failure}, key)
	require.ErrorIs(t, err, failure)
	require.Nil(t, value)
	// Valid RLP, including the integer zero, needs only Get.
	value, err = Read[uint64](readTable{raw: []byte{0x80}, hasErr: failure}, key)
	require.NoError(t, err)
	require.Equal(t, uint64(0), *value)
}
