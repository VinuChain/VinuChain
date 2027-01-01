package rlpstore

import (
	"fmt"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/ethereum/go-ethereum/rlp"
)

// Read returns nil for a missing record. Offline commands need read and
// decoding errors returned to the caller so they can close the databases.
func Read[T any](table kvdb.Store, key []byte) (*T, error) {
	raw, err := table.Get(key)
	if err != nil {
		return nil, fmt.Errorf("read record: %w", err)
	}
	if raw == nil {
		return nil, nil
	}
	var value T
	if err := rlp.DecodeBytes(raw, &value); err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}
	return &value, nil
}
