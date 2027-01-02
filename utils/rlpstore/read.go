package rlpstore

import (
	"fmt"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/ethereum/go-ethereum/rlp"
)

// Read returns nil for a missing record in an offline store. The table must
// remain unchanged between Get and Has. A present empty value is invalid RLP.
func Read[T any](table kvdb.Store, key []byte) (*T, error) {
	raw, err := table.Get(key)
	if err != nil {
		return nil, fmt.Errorf("read record: %w", err)
	}
	if raw == nil {
		present, err := table.Has(key)
		if err != nil {
			return nil, fmt.Errorf("check record presence: %w", err)
		}
		if !present {
			return nil, nil
		}
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("decode record: empty value")
	}
	var value T
	if err := rlp.DecodeBytes(raw, &value); err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}
	return &value, nil
}
