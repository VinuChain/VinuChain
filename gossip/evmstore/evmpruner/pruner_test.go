package evmpruner

import (
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/state/snapshot"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/stretchr/testify/require"
)

var errInterrupted = errors.New("interrupted")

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

	prune := func(db ethdb.Database) error {
		bloom, err := NewProbabilisticSet(256)
		require.NoError(t, err)
		p, err := NewPruner(db, common.Hash{}, root, bloom)
		require.NoError(t, err)
		return p.Prune(common.Hash{})
	}
	for batches := 0; batches < 2; batches++ {
		err := prune(&interruptedDB{db, batches})
		require.ErrorIs(t, err, errInterrupted)
		require.ErrorIs(t, err, ErrPartlyPruned)
		require.Equal(t, keys, stateKeys(t, db, root), "the head state")
		require.NotZero(t, stale())
		require.Equal(t, batches == 0, stale() == all)
	}
	// Compact even this small prune. No iterator may be open then.
	defer func(n int) { rangeCompactionThreshold = n }(rangeCompactionThreshold)
	rangeCompactionThreshold = 1
	counting := &iteratorCountDB{Database: db}
	require.NoError(t, prune(counting))
	require.NotZero(t, counting.compactions)
	require.Zero(t, counting.openAtCompaction)
	require.Equal(t, keys, stateKeys(t, db, root), "the head state")
	require.Zero(t, stale())
}

// iteratorCountDB counts the iterators that are open at each compaction.
type iteratorCountDB struct {
	ethdb.Database
	open, openAtCompaction, compactions int
}

type countedIterator struct {
	ethdb.Iterator
	db *iteratorCountDB
}

func (db *iteratorCountDB) NewIterator(prefix, start []byte) ethdb.Iterator {
	db.open++
	return &countedIterator{db.Database.NewIterator(prefix, start), db}
}

func (it *countedIterator) Release() {
	it.db.open--
	it.Iterator.Release()
}

func (db *iteratorCountDB) Compact(start, limit []byte) error {
	db.compactions++
	db.openAtCompaction += db.open
	return db.Database.Compact(start, limit)
}

// A prune that deletes genesis state can be interrupted. A later one that should
// keep the genesis state then stops before it deletes anything.
func TestPruneKeepingIncompleteGenesis(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	sdb := state.NewDatabase(db)
	commit := func(root common.Hash, value int64) common.Hash {
		st, err := state.New(root, sdb, nil)
		require.NoError(t, err)
		for i := int64(1); i <= 5000; i++ {
			st.SetBalance(common.BigToAddress(big.NewInt(i)), big.NewInt(value))
		}
		st.SetCode(common.Address{1}, []byte{byte(value)})
		root, err = st.Commit(false)
		require.NoError(t, err)
		require.NoError(t, sdb.TrieDB().Commit(root, false, nil))
		return root
	}
	genesis := commit(common.Hash{}, 1)
	root := commit(genesis, 2)
	keys := stateKeys(t, db, root)
	snaps, err := snapshot.New(db, sdb.TrieDB(), 16, root, false, true, false)
	require.NoError(t, err)
	_, err = snaps.Journal(root)
	require.NoError(t, err)

	count := func() (n int) {
		it := db.NewIterator(nil, nil)
		defer it.Release()
		for it.Next() {
			n++
		}
		return n
	}
	prune := func(db ethdb.Database, genesisRoot common.Hash) error {
		bloom, err := NewProbabilisticSet(256)
		require.NoError(t, err)
		p, err := NewPruner(db, genesisRoot, root, bloom)
		require.NoError(t, err)
		return p.Prune(common.Hash{})
	}
	refused := func() {
		before := count()
		require.ErrorIs(t, prune(db, genesis), ErrGenesisIncomplete)
		require.Equal(t, before, count(), "nothing deleted")
		require.Equal(t, keys, stateKeys(t, db, root), "the head state")
	}

	// Only the code of the genesis state is missing.
	code := crypto.Keccak256Hash([]byte{1})
	rawdb.DeleteCode(db, code)
	refused()
	rawdb.WriteCode(db, code, []byte{1})

	// Complete, it is kept.
	require.NoError(t, prune(db, genesis))
	stateKeys(t, db, genesis)

	// Interrupted after it deleted a part of the genesis state.
	require.ErrorIs(t, prune(&interruptedDB{db, 1}, common.Hash{}), errInterrupted)
	refused()

	// All of it deleted, also its root.
	require.NoError(t, prune(db, common.Hash{}))
	has, err := db.Has(genesis.Bytes())
	require.NoError(t, err)
	require.False(t, has)
	refused()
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
	write := func(name string) string {
		file := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
		require.NoError(t, os.WriteFile(file, nil, 0600))
		return file
	}
	removed := []string{
		write("statebloom." + hash + ".bf.gz"),
		write("statebloom." + hash + ".bf.gz.tmp"),
	}
	kept := []string{
		write("statebloom.bf.gz"),
		write("statebloom." + hash + "00.bf.gz"),
		write("statebloom." + hash + ".bf.gz.old"),
		write("leveldb-fsh/gossip/CURRENT"),
		write("genesis-brs-tmp-0"),
		write("statebloom." + common.Hash{0xcd}.Hex() + ".bf.gz/file"),
	}
	set, closer, err := NewLevelDBSet(filepath.Join(dir, ExactSetName))
	require.NoError(t, err)
	require.NoError(t, set.Put(common.Hash{1}.Bytes(), nil))
	require.NoError(t, closer.Close())

	require.NoError(t, RemoveUnfinished(dir))
	require.NoDirExists(t, filepath.Join(dir, ExactSetName))
	for _, file := range removed {
		require.NoFileExists(t, file)
	}
	for _, file := range kept {
		require.FileExists(t, file)
	}

	// A folder of that name with other files in it stays.
	other := write(ExactSetName + "/notes")
	require.Error(t, RemoveUnfinished(dir))
	require.FileExists(t, other)

	require.NoError(t, RemoveUnfinished(filepath.Join(dir, "missing")))
}

var errBroken = errors.New("broken")

// brokenSet can't save keys after some, or can't be read.
type brokenSet struct {
	StateBloom
	puts    int
	noReads bool
	mu      sync.Mutex
}

func (s *brokenSet) Put(key, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.puts == 0 {
		return errBroken
	}
	s.puts--
	return s.StateBloom.Put(key, value)
}

func (s *brokenSet) Contain(key []byte) (bool, error) {
	if s.noReads {
		return false, errBroken
	}
	return s.StateBloom.Contain(key)
}

// brokenIterDB ends an iteration early with an error.
type brokenIterDB struct{ ethdb.Database }

type brokenIterator struct {
	ethdb.Iterator
	left int
}

func (db brokenIterDB) NewIterator(prefix, start []byte) ethdb.Iterator {
	return &brokenIterator{db.Database.NewIterator(prefix, start), 10}
}

func (it *brokenIterator) Next() bool {
	it.left--
	return it.left >= 0 && it.Iterator.Next()
}

func (it *brokenIterator) Error() error {
	if it.left < 0 {
		return errBroken
	}
	return it.Iterator.Error()
}

// A prune that can't record or look up the keys to keep, or can't read the
// whole database, fails.
func TestPruneFailures(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	sdb := state.NewDatabase(db)
	commit := func(root common.Hash, value int64) common.Hash {
		st, err := state.New(root, sdb, nil)
		require.NoError(t, err)
		for i := int64(1); i <= 100; i++ {
			st.SetBalance(common.BigToAddress(big.NewInt(i)), big.NewInt(value))
		}
		st.SetCode(common.Address{1}, []byte{byte(value)})
		root, err = st.Commit(false)
		require.NoError(t, err)
		require.NoError(t, sdb.TrieDB().Commit(root, false, nil))
		return root
	}
	root := commit(commit(common.Hash{}, 1), 2)
	keys := stateKeys(t, db, root)
	snaps, err := snapshot.New(db, sdb.TrieDB(), 16, root, false, true, false)
	require.NoError(t, err)
	_, err = snaps.Journal(root)
	require.NoError(t, err)
	count := func() (n int) {
		it := db.NewIterator(nil, nil)
		defer it.Release()
		for it.Next() {
			n++
		}
		return n
	}
	before := count()
	pruner := func(set func(StateBloom) StateBloom) *Pruner {
		bloom, err := NewProbabilisticSet(256)
		require.NoError(t, err)
		p, err := NewPruner(db, common.Hash{}, root, set(bloom))
		require.NoError(t, err)
		return p
	}
	unchanged := func() {
		require.Equal(t, before, count(), "nothing deleted")
		require.Equal(t, keys, stateKeys(t, db, root), "the head state")
	}

	for _, puts := range []int{0, 1, len(keys) - 1} {
		err := pruner(func(s StateBloom) StateBloom { return &brokenSet{StateBloom: s, puts: puts} }).Prune(common.Hash{})
		require.ErrorIs(t, err, ErrKeysNotRecorded)
		require.ErrorIs(t, err, errBroken)
		require.NotErrorIs(t, err, ErrPartlyPruned)
		unchanged()
	}
	err = pruner(func(s StateBloom) StateBloom { return &brokenSet{StateBloom: s, puts: -1, noReads: true} }).Prune(common.Hash{})
	require.ErrorIs(t, err, errBroken)
	unchanged()

	p := pruner(func(s StateBloom) StateBloom { return s })
	p.db = brokenIterDB{db}
	require.ErrorIs(t, p.Prune(common.Hash{}), errBroken)
	require.Equal(t, keys, stateKeys(t, db, root), "the head state")

	// Without the head state on disk the older ones stay.
	node, err := db.Get(root.Bytes())
	require.NoError(t, err)
	require.NoError(t, db.Delete(root.Bytes()))
	left := count()
	require.Error(t, pruner(func(s StateBloom) StateBloom { return s }).Prune(common.Hash{}))
	require.Equal(t, left, count())
	require.NoError(t, db.Put(root.Bytes(), node))
}

// TestPrunerSnapshotsCount verifies that snapshotsCount is 128, matching
// the upstream go-ethereum diff layer window size.
func TestPrunerSnapshotsCount(t *testing.T) {
	const want = 128
	if snapshotsCount != want {
		t.Fatalf("snapshotsCount = %d, want %d", snapshotsCount, want)
	}
}
