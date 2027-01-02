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
	"github.com/ethereum/go-ethereum/trie"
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
		count := 0
		p, err := NewPruner(&failingIterDB{Database: db, count: &count}, genesis, root, &failingSet{StateBloom: bloom, puts: puts})
		require.NoError(t, err)
		err = p.Prune(common.Hash{})
		require.Zero(t, count, "every iterator the delete loop acquires must be released exactly once")
		return err
	}
	prune := func(db ethdb.Database) error { return pruneWith(db, common.Hash{}, math.MaxInt) }

	// if a key of a state to keep can't be saved, nothing is deleted
	require.ErrorIs(t, pruneWith(db, common.Hash{}, 0), errFullDisk)
	require.ErrorIs(t, pruneWith(db, common.Hash{}, 1000), errFullDisk)
	require.ErrorIs(t, pruneWith(db, old, len(keys)+1000), errFullDisk)
	require.Equal(t, all, stale())
	require.Equal(t, keys, stateKeys(t, db, root))

	// a prune asked to keep the genesis state must not delete any of its keys.
	// Proving this on this test's full 5,000-account, 100-slot, coded state
	// (rather than a one-account state) actually exercises extractGenesis's
	// storage and code handling, not just its account handling.
	require.NoError(t, pruneWith(db, old, math.MaxInt))
	require.Equal(t, all, stale())
	require.Equal(t, keys, stateKeys(t, db, root), "the head state")

	for batches := 0; batches < 2; batches++ {
		require.ErrorIs(t, prune(&interruptedDB{db, batches}), errInterrupted)
		require.Equal(t, keys, stateKeys(t, db, root), "the head state")
		require.NotZero(t, stale())
		require.Equal(t, batches == 0, stale() == all)
	}

	// A read error partway through the deletes, after some are already gone,
	// must not be reported as a successful prune. The budget only counts the
	// delete loop's own iterators (the ones with no prefix); it leaves alone
	// the ones go-ethereum's trie generation creates with a prefix to rebuild
	// the kept state first. That phase runs earlier, from several goroutines
	// at once, so counting its iterators too would both fail the wrong phase
	// (leaving nothing for the delete loop to fail partway through) and race.
	total := func() (n int) {
		it := db.NewIterator(nil, nil)
		defer it.Release()
		for it.Next() {
			n++
		}
		require.NoError(t, it.Error())
		return n
	}()
	left := total * 3 / 4
	readErr := errors.New("the disk failed")
	before := stale()
	require.ErrorIs(t, prune(&failingIterDB{Database: db, left: &left, err: readErr}), readErr)
	require.Equal(t, keys, stateKeys(t, db, root), "the head state")
	require.NotZero(t, stale())
	require.Less(t, stale(), before)

	require.NoError(t, prune(db))
	require.Equal(t, keys, stateKeys(t, db, root), "the head state")
	require.Zero(t, stale())
}

// failingIterDB wraps the iterators the delete loop itself creates, the ones
// with no prefix, so a test can make them fail with a fixed error once a
// budget of reads runs out, like a disk that stops answering partway through,
// and/or count how many are still unreleased. Iterators go-ethereum's trie
// generation creates with a prefix, to rebuild the kept state before the
// delete loop starts, are passed through untouched: failing or counting one
// of those would test the wrong phase, and that phase runs from several
// goroutines at once, where this package's single-threaded delete loop never
// does.
type failingIterDB struct {
	ethdb.Database
	left  *int // nil: never fails. Otherwise: remaining allowed Next() calls.
	err   error
	count *int // nil: not counted. Otherwise: net acquired-but-unreleased iterators.
}

func (db *failingIterDB) NewIterator(prefix, start []byte) ethdb.Iterator {
	it := db.Database.NewIterator(prefix, start)
	if prefix != nil {
		return it
	}
	if db.count != nil {
		*db.count++
	}
	return &failingIterator{Iterator: it, left: db.left, err: db.err, count: db.count}
}

type failingIterator struct {
	ethdb.Iterator
	left   *int
	err    error
	failed bool
	count  *int
}

func (it *failingIterator) Next() bool {
	if it.left != nil {
		if *it.left <= 0 {
			it.failed = true
			return false
		}
		*it.left--
	}
	return it.Iterator.Next()
}

func (it *failingIterator) Error() error {
	if it.failed {
		return it.err
	}
	return it.Iterator.Error()
}

func (it *failingIterator) Release() {
	if it.count != nil {
		*it.count--
	}
	it.Iterator.Release()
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

// A plain file by the old bloom-filter's exact name is removed; the same
// name as a directory, or spelled any other way, is left alone: the real
// writer only ever produced one exact regular-file name.
func TestRemoveUnfinishedOldBloomFile(t *testing.T) {
	dir := t.TempDir()
	hash := common.Hash{0xab}.Hex()
	for name, removed := range map[string]bool{
		"statebloom." + hash + ".bf.gz":                           true,
		"statebloom." + hash + ".bf.gz.tmp":                       true,
		"statebloom." + strings.TrimPrefix(hash, "0x") + ".bf.gz": false,
		"statebloom.bf.gz":                                        false,
		"statebloom." + hash + "00.bf.gz":                         false,
		"statebloom." + hash + ".bf.gz.old":                       false,
		"other":                                                   false,
	} {
		file := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(file, nil, 0600))
		require.NoError(t, RemoveUnfinished(dir))
		if removed {
			require.NoFileExists(t, file)
		} else {
			require.FileExists(t, file)
			require.NoError(t, os.Remove(file))
		}
	}
	require.Error(t, RemoveUnfinished(filepath.Join(dir, "missing")))
}

// A directory that merely shares the old bloom-filter's exact name must not
// be recursively deleted: historical bloom writers only ever created a
// regular file by that name, never a directory.
func TestRemoveUnfinishedRefusesABloomNamedDirectory(t *testing.T) {
	dir := t.TempDir()
	hash := common.Hash{0xab}.Hex()
	name := "statebloom." + hash + ".bf.gz"
	inside := filepath.Join(dir, name, "not-a-bloom-file")
	require.NoError(t, os.Mkdir(filepath.Dir(inside), 0700))
	require.NoError(t, os.WriteFile(inside, []byte("real data"), 0600))

	require.Error(t, RemoveUnfinished(dir))
	require.FileExists(t, inside, "refusing must not have deleted it")
}

// The ExactSetName directory is removed only when this package itself
// created it: an unrelated directory, or file, that merely shares the name
// must be left alone, not guessed at as a leftover prune.
func TestRemoveUnfinishedExactSet(t *testing.T) {
	dir := t.TempDir()

	// An unrelated directory of the same name, with no ownership marker.
	unrelatedDir := filepath.Join(dir, ExactSetName)
	unrelatedFile := filepath.Join(unrelatedDir, "someone-elses-file")
	require.NoError(t, os.Mkdir(unrelatedDir, 0700))
	require.NoError(t, os.WriteFile(unrelatedFile, []byte("keep"), 0600))
	require.Error(t, RemoveUnfinished(dir))
	require.FileExists(t, unrelatedFile)

	// A real one this package created: NewLevelDBSet marks it.
	require.NoError(t, os.RemoveAll(unrelatedDir))
	_, closer, err := NewLevelDBSet(unrelatedDir)
	require.NoError(t, err)
	require.NoError(t, closer.Close())
	require.NoError(t, RemoveUnfinished(dir))
	require.NoDirExists(t, unrelatedDir)

	// An unrelated plain file named ExactSetName, not a directory at all.
	asFile := filepath.Join(dir, ExactSetName)
	require.NoError(t, os.WriteFile(asFile, []byte("not a directory"), 0600))
	require.Error(t, RemoveUnfinished(dir))
	require.FileExists(t, asFile)
}

// A symlinked staging directory must never be followed: an entry it
// recognizes by name inside the link's target is not this package's own,
// however it's spelled, so the whole call refuses instead of reaching
// through the link.
func TestRemoveUnfinishedRefusesASymlinkedDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.Mkdir(target, 0700))
	outside := filepath.Join(target, ExactSetName)
	require.NoError(t, os.Mkdir(outside, 0700))
	require.NoError(t, markOwned(outside))
	kept := filepath.Join(outside, "important")
	require.NoError(t, os.WriteFile(kept, []byte("do not touch"), 0600))

	link := filepath.Join(dir, "tmp")
	require.NoError(t, os.Symlink(target, link))

	require.Error(t, RemoveUnfinished(link))
	require.FileExists(t, kept)
}

// A genesis account whose code reference can no longer be resolved must
// stop the prune with an error naming the missing code, not silently mark
// it kept and report success.
func TestExtractGenesisRequiresCode(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	sdb := state.NewDatabase(db)
	st, err := state.New(common.Hash{}, sdb, nil)
	require.NoError(t, err)
	contract := common.Address{1}
	st.SetCode(contract, []byte{0x60, 0x00})
	codeHash := st.GetCodeHash(contract)
	root, err := st.Commit(false)
	require.NoError(t, err)
	require.NoError(t, sdb.TrieDB().Commit(root, false, nil))

	// The account trie still references codeHash, but the code itself is
	// already gone, as if an earlier incomplete genesis import lost it.
	rawdb.DeleteCode(db, codeHash)

	bloom, err := NewProbabilisticSet(256)
	require.NoError(t, err)
	err = extractGenesis(db, root, bloom)
	require.Error(t, err)
	require.Contains(t, err.Error(), codeHash.Hex())
	require.Contains(t, err.Error(), "leave out --prune.genesis=false")

	err = extractGenesis(db, common.Hash{0xaa}, bloom)
	require.ErrorContains(t, err, "leave out --prune.genesis=false", "a missing trie node names the flag too")

	// With the code back in place, extraction succeeds: the error above was
	// specifically about the missing code, not some other mismatch.
	rawdb.WriteCode(db, codeHash, []byte{0x60, 0x00})
	require.NoError(t, extractGenesis(db, root, bloom))
}

// An explicit root other than the head state must be refused by name, not
// resolved and pruned to: this package has no way to guarantee the head
// state survives a prune aimed at anything else.
func TestPruneRefusesANonHeadRoot(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	sdb := state.NewDatabase(db)
	st, err := state.New(common.Hash{}, sdb, nil)
	require.NoError(t, err)
	st.SetBalance(common.Address{1}, big.NewInt(1))
	root, err := st.Commit(false)
	require.NoError(t, err)
	require.NoError(t, sdb.TrieDB().Commit(root, false, nil))
	snaps, err := snapshot.New(db, sdb.TrieDB(), 16, root, false, true, false)
	require.NoError(t, err)
	_, err = snaps.Journal(root)
	require.NoError(t, err)

	bloom, err := NewProbabilisticSet(256)
	require.NoError(t, err)
	p, err := NewPruner(db, common.Hash{}, root, bloom)
	require.NoError(t, err)

	other := common.Hash{0xaa}
	err = p.Prune(other)
	require.Error(t, err)
	require.Contains(t, err.Error(), "isn't supported",
		"must refuse this root by name, not fail by accident trying to resolve it")

	require.NoError(t, p.Prune(common.Hash{}), "the zero value still means the head state")
	require.NoError(t, p.Prune(root), "the head state's own root, given explicitly, must still work")
}

// With a snapshot diff layer above the disk layer, pruning must keep the head
// state, which is the diff layer's, and refuse the older one by name.
func TestPruneKeepsTheHeadAboveADiffLayer(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	sdb := state.NewDatabase(db)
	st, err := state.New(common.Hash{}, sdb, nil)
	require.NoError(t, err)
	st.SetBalance(common.Address{1}, big.NewInt(1))
	old, err := st.Commit(false)
	require.NoError(t, err)
	require.NoError(t, sdb.TrieDB().Commit(old, false, nil))
	snaps, err := snapshot.New(db, sdb.TrieDB(), 16, old, false, true, false)
	require.NoError(t, err)

	st, err = state.New(old, sdb, snaps)
	require.NoError(t, err)
	st.SetBalance(common.Address{2}, big.NewInt(2))
	head, err := st.Commit(false)
	require.NoError(t, err)
	require.NoError(t, sdb.TrieDB().Commit(head, false, nil))
	_, err = snaps.Journal(head)
	require.NoError(t, err)

	bloom, err := NewProbabilisticSet(256)
	require.NoError(t, err)
	p, err := NewPruner(db, common.Hash{}, head, bloom)
	require.NoError(t, err)
	require.Len(t, p.snaptree.Snapshots(head, 8, false), 2, "a diff layer on the disk layer")

	require.Error(t, p.Prune(old), "an older layer's root must be refused")
	require.NoError(t, p.Prune(common.Hash{}))
	_, err = trie.NewSecure(head, trie.NewDatabase(db))
	require.NoError(t, err, "the head state must survive")
	_, err = trie.NewSecure(old, trie.NewDatabase(db))
	require.Error(t, err, "the older state is stale")
}

// deleteFailingBatch fails Delete after some number of calls, like the
// Pebble adapter can on a real disk error.
type deleteFailingBatch struct {
	ethdb.Batch
	left *int
	err  error
}

func (b *deleteFailingBatch) Delete(key []byte) error {
	if *b.left <= 0 {
		return b.err
	}
	*b.left--
	return b.Batch.Delete(key)
}

type deleteFailingDB struct {
	ethdb.Database
	left *int
	err  error
}

func (db *deleteFailingDB) NewBatch() ethdb.Batch {
	return &deleteFailingBatch{Batch: db.Database.NewBatch(), left: db.left, err: db.err}
}

// A batch that fails to enqueue a delete must stop the delete loop with that
// error, not report the key deleted anyway.
func TestDeleteStaleTrieNodesReportsEnqueueErrors(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	for i := 0; i < 10; i++ {
		key := common.BigToHash(big.NewInt(int64(i))).Bytes()
		require.NoError(t, db.Put(key, []byte("trie node")))
	}
	bloom, err := NewProbabilisticSet(256)
	require.NoError(t, err)

	left := 3
	failErr := errors.New("disk is full")
	count, _, err := deleteStaleTrieNodes(&deleteFailingDB{Database: db, left: &left, err: failErr}, bloom, nil, time.Now())
	require.ErrorIs(t, err, failErr)
	require.Equal(t, 3, count, "only the deletes that were actually enqueued must be counted")
}

// corruptingIterator zeroes the bytes of the key slice it last returned from
// Key(), as soon as it is released: a stand-in for a real database whose
// iterator reuses or frees that buffer once released. It directly tests
// whether the delete loop clones its restart key before releasing the
// iterator that owns it, without depending on any particular backing
// database's actual buffer-reuse behavior.
type corruptingIterator struct {
	ethdb.Iterator
	lastKey []byte
}

func (it *corruptingIterator) Key() []byte {
	it.lastKey = it.Iterator.Key()
	return it.lastKey
}

func (it *corruptingIterator) Release() {
	for i := range it.lastKey {
		it.lastKey[i] = 0xff
	}
	it.Iterator.Release()
}

type corruptingDB struct {
	ethdb.Database
}

func (db *corruptingDB) NewIterator(prefix, start []byte) ethdb.Iterator {
	return &corruptingIterator{Iterator: db.Database.NewIterator(prefix, start)}
}

// The delete loop restarts its iterator after every batch rollover, using
// the last key it saw as the new start. That key must be cloned before the
// old iterator is released, or a database whose iterator reuses its key
// buffer on release can make the restart silently skip everything after a
// corrupted start key, leaving most of the state undeleted while still
// reporting success.
func TestDeleteStaleTrieNodesClonesTheRestartKey(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	// A delete only ever adds its key's length (32 bytes) to the batch's
	// ValueSize, never the original value's: comfortably more than
	// ethdb.IdealBatchSize/32 keys forces at least one rollover.
	const n = 4000
	keys := make([][]byte, n)
	for i := 0; i < n; i++ {
		key := common.BigToHash(big.NewInt(int64(i + 1))).Bytes()
		keys[i] = key
		require.NoError(t, db.Put(key, []byte{1}))
	}
	bloom, err := NewProbabilisticSet(256)
	require.NoError(t, err)

	count, _, err := deleteStaleTrieNodes(&corruptingDB{Database: db}, bloom, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, n, count)
	for _, key := range keys {
		ok, err := db.Has(key)
		require.NoError(t, err)
		require.False(t, ok, "every key must actually be gone, not just counted")
	}
}
