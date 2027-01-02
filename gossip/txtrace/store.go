package txtrace

import (
	"fmt"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/ethereum/go-ethereum/common"

	"github.com/Fantom-foundation/go-opera/logger"
)

// Store is a transaction traces persistent storage working over physical key-value database.
type Store struct {
	mainDB kvdb.Store
	logger.Instance
}

// NewStore creates store over key-value db.
func NewStore(mainDB kvdb.Store) *Store {
	s := &Store{
		mainDB:   mainDB,
		Instance: logger.New("TxTrace Store"),
	}
	return s
}

// Close closes underlying database.
func (s *Store) Close() {
	_ = s.mainDB.Close()
}

// SetTxTrace stores []byte representation of transaction traces.
func (s *Store) SetTxTrace(txID common.Hash, txTraces []byte) error {
	return s.mainDB.Put(txID.Bytes(), txTraces)
}

// GetTx returns the stored bytes. Missing keys and empty values may both
// return nil without an error. Use LookupTx for offline presence checks.
func (s *Store) GetTx(txID common.Hash) ([]byte, error) {
	buf, err := s.mainDB.Get(txID.Bytes())
	if err != nil {
		return nil, err
	}
	return buf, nil
}

// LookupTx distinguishes an empty trace from a missing record when exporting
// or deleting offline. LevelDB can return nil for either, so only an ambiguous
// read needs a second lookup. The store must not change between the reads.
func (s *Store) LookupTx(txID common.Hash) ([]byte, bool, error) {
	value, err := s.GetTx(txID)
	if err != nil {
		return nil, false, err
	}
	if value != nil {
		return value, true, nil
	}
	found, err := s.mainDB.Has(txID.Bytes())
	return nil, found, err
}

// RemoveTxTrace removes key and []byte representation of transaction traces.
func (s *Store) RemoveTxTrace(txID common.Hash) error {
	return s.mainDB.Delete(txID.Bytes())
}

// ForEachTxtrace iterates over all transaction traces in db. It returns an error
// if they can't all be read.
func (s *Store) ForEachTxtrace(onEvent func(key common.Hash, traces []byte) bool) error {
	it := s.mainDB.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		key := it.Key()
		if len(key) != common.HashLength {
			return fmt.Errorf("invalid trace key length %d, want %d", len(key), common.HashLength)
		}
		if !onEvent(common.BytesToHash(key), it.Value()) {
			return nil
		}
	}
	return it.Error()
}
