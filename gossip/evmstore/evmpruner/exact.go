package evmpruner

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/leveldb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

type exactSetStore struct {
	db kvdb.Store
}

// NewLevelDBSet opens (creating if needed) the LevelDB directory a
// --prune.exact run uses to track the keys of the state to keep, and marks
// it as this package's own, so a later interrupted-prune cleanup can tell it
// apart from an unrelated directory that happens to share its name.
func NewLevelDBSet(name string) (*exactSetStore, io.Closer, error) {
	if err := os.MkdirAll(name, 0700); err != nil {
		return nil, nil, err
	}
	if err := markOwned(name); err != nil {
		return nil, nil, err
	}
	db, err := leveldb.New(name, 256*opt.MiB, 0, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	return &exactSetStore{db}, db, nil
}

func markOwned(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, ownerMarkerName), os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

func (set *exactSetStore) Put(key []byte, _ []byte) error {
	// If the key length is not 32bytes, ensure it's contract code
	// entry with new scheme.
	if len(key) != common.HashLength {
		isCode, codeKey := rawdb.IsCodeKey(key)
		if !isCode {
			return errors.New("invalid entry")
		}
		return set.db.Put(codeKey, []byte{})
	}
	return set.db.Put(key, []byte{})
}

func (set *exactSetStore) Delete(key []byte) error { panic("not supported") }

func (set *exactSetStore) Contain(key []byte) (bool, error) {
	return set.db.Has(key)
}
