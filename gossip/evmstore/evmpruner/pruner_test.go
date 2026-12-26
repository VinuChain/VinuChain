package evmpruner

import (
	"errors"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/state/snapshot"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/stretchr/testify/require"
)

var (
	errInterrupted = errors.New("interrupted")
	errFullDisk    = errors.New("disk is full")
)

// interruptedDB fails after some batches.
type interruptedDB struct {
	ethdb.Database
	batches int
}

type interruptedBatch struct {
	ethdb.Batch
	db *interruptedDB
}

func (db *interruptedDB) NewBatch() ethdb.Batch { return &interruptedBatch{db.Database.NewBatch(), db} }

func (b *interruptedBatch) Write() error {
	if b.db.batches == 0 {
		return errInterrupted
	}
	b.db.batches--
	return b.Batch.Write()
}

// failingSet fails after some writes, like a full disk. Codes don't fail here,
// because rawdb.WriteCode ends the process then.
type failingSet struct {
	StateBloom
	mu   sync.Mutex
	puts int
}

func (s *failingSet) Put(key, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.puts == 0 && len(key) == common.HashLength {
		return errFullDisk
	}
	if s.puts > 0 {
		s.puts--
	}
	return s.StateBloom.Put(key, value)
}

// A prune can be interrupted before it deletes anything, or later. The head state
// stays complete, and the next prune finishes the work.
func TestPruneAfterInterruption(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	sdb := state.NewDatabase(db)
	commit := func(root common.Hash, change func(*state.StateDB)) common.Hash {
		st, err := state.New(root, sdb, nil)
		require.NoError(t, err)
		change(st)
		root, err = st.Commit(false)
		require.NoError(t, err)
		require.NoError(t, sdb.TrieDB().Commit(root, false, nil))
		return root
	}
	setAll := func(value int64) func(*state.StateDB) {
		return func(st *state.StateDB) {
			for i := int64(1); i <= 5000; i++ {
				st.SetBalance(common.BigToAddress(big.NewInt(i)), big.NewInt(value))
			}
			contract := common.Address{1}
			st.SetCode(contract, []byte{byte(value)})
			for i := int64(1); i <= 100; i++ {
				st.SetState(contract, common.BigToHash(big.NewInt(i)), common.BigToHash(big.NewInt(value)))
			}
		}
	}
	old := commit(common.Hash{}, setAll(1))
	oldKeys := stateKeys(t, db, old)
	root := commit(old, setAll(2))
	keys := stateKeys(t, db, root)
	snaps, err := snapshot.New(db, sdb.TrieDB(), 16, root, false, true, false)
	require.NoError(t, err)
	_, err = snaps.Journal(root)
	require.NoError(t, err)

	stale := func() (n int) {
		for key := range oldKeys {
			if _, ok := keys[key]; ok {
				continue
			}
			if ok, _ := db.Has(key.Bytes()); ok {
				n++
			} else if ok, _ := db.Has(append(append([]byte{}, rawdb.CodePrefix...), key.Bytes()...)); ok {
				n++
			}
		}
		return n
	}
	all := stale()
	require.Greater(t, all, 5000)

	pruneWith := func(db ethdb.Database, genesis common.Hash, puts int) error {
		bloom, err := NewProbabilisticSet(256)
		require.NoError(t, err)
		p, err := NewPruner(db, genesis, root, &failingSet{StateBloom: bloom, puts: puts})
		require.NoError(t, err)
		return p.Prune(common.Hash{})
	}
	prune := func(db ethdb.Database) error { return pruneWith(db, common.Hash{}, math.MaxInt) }

	// if a key of a state to keep can't be saved, nothing is deleted
	require.ErrorIs(t, pruneWith(db, common.Hash{}, 0), errFullDisk)
	require.ErrorIs(t, pruneWith(db, common.Hash{}, 1000), errFullDisk)
	require.ErrorIs(t, pruneWith(db, old, len(keys)+1000), errFullDisk)
	require.Equal(t, all, stale())
	require.Equal(t, keys, stateKeys(t, db, root))
	for batches := 0; batches < 2; batches++ {
		require.ErrorIs(t, prune(&interruptedDB{db, batches}), errInterrupted)
		require.Equal(t, keys, stateKeys(t, db, root), "the head state")
		require.NotZero(t, stale())
		require.Equal(t, batches == 0, stale() == all)
	}
	require.NoError(t, prune(db))
	require.Equal(t, keys, stateKeys(t, db, root), "the head state")
	require.Zero(t, stale())
}

// failingIterDB's iterator ends right away and reports a fixed error.
type failingIterDB struct {
	ethdb.Database
	err error
}

func (db *failingIterDB) NewIterator(prefix, start []byte) ethdb.Iterator {
	return &failingIterator{err: db.err}
}

type failingIterator struct {
	ethdb.Iterator
	err error
}

func (it *failingIterator) Next() bool   { return false }
func (it *failingIterator) Error() error { return it.err }
func (it *failingIterator) Release()     {}

// A read error during the deletes must not be reported as a successful prune.
func TestPruneReportsIteratorError(t *testing.T) {
	want := errors.New("the disk failed")
	db := &failingIterDB{Database: rawdb.NewMemoryDatabase(), err: want}
	bloom, err := NewProbabilisticSet(256)
	require.NoError(t, err)
	require.ErrorIs(t, prune(nil, common.Hash{}, db, bloom, nil, time.Now()), want)
}

// stateKeys returns the hashes of all trie nodes and codes of a state, and fails
// if one is missing.
func stateKeys(t *testing.T, db ethdb.Database, root common.Hash) map[common.Hash]struct{} {
	st, err := state.New(root, state.NewDatabase(db), nil)
	require.NoError(t, err)
	keys := make(map[common.Hash]struct{})
	it := state.NewNodeIterator(st)
	for it.Next() {
		if it.Hash != (common.Hash{}) {
			keys[it.Hash] = struct{}{}
		}
	}
	require.NoError(t, it.Error)
	return keys
}

func TestRemoveUnfinished(t *testing.T) {
	dir := t.TempDir()
	hash := common.Hash{0xab}.Hex()
	for name, removed := range map[string]bool{
		"statebloom." + hash + ".bf.gz":                           true,
		"statebloom." + hash + ".bf.gz.tmp":                       true,
		"statebloom." + strings.TrimPrefix(hash, "0x") + ".bf.gz": true,
		ExactSetName:                        true,
		"statebloom.bf.gz":                  false,
		"statebloom." + hash + "00.bf.gz":   false,
		"statebloom." + hash + ".bf.gz.old": false,
		"other":                             false,
	} {
		file := filepath.Join(dir, name, "file")
		require.NoError(t, os.Mkdir(filepath.Dir(file), 0700))
		require.NoError(t, os.WriteFile(file, nil, 0600))
		require.NoError(t, RemoveUnfinished(dir))
		if removed {
			require.NoDirExists(t, filepath.Dir(file))
		} else {
			require.FileExists(t, file)
		}
	}
	require.Error(t, RemoveUnfinished(filepath.Join(dir, "missing")))
}

// TestPrunerSnapshotsCount verifies that snapshotsCount is 128, matching
// the upstream go-ethereum diff layer window size.
func TestPrunerSnapshotsCount(t *testing.T) {
	const want = 128
	if snapshotsCount != want {
		t.Fatalf("snapshotsCount = %d, want %d", snapshotsCount, want)
	}
}
