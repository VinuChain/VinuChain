package launcher

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/integration"
)

// transformTest is a data directory with the pbl-1 layout, which is transformed
// to the ldb-1 layout.
type transformTest struct {
	*testing.T
	cfg       *config
	chaindata string
}

var transformReqs = []string{"gossip/e", "gossip/b", "lachesis/c", "evm/M", "evm/s", "evm-logs/r", "gossip-5/h", "lachesis-5/r"}

func newTransformTest(t *testing.T, prepare func(dataDir string)) *transformTest {
	cfg := &config{}
	cfg.Node.DataDir = t.TempDir()
	cfg.DBs.Routing = integration.Ldb1RoutingConfig()
	if prepare != nil {
		prepare(cfg.Node.DataDir)
	}
	test := &transformTest{t, cfg, path.Join(cfg.Node.DataDir, "chaindata")}
	integration.MakeDBDirs(test.chaindata)
	test.withDBs(integration.Pbl1RoutingConfig(), func(req string, db kvdb.Store) {
		for i := 0; i < 300; i++ {
			require.NoError(t, db.Put([]byte(fmt.Sprintf("key%d", i)), []byte(fmt.Sprintf("%s value %d", req, i))))
		}
	})
	return test
}

func (t *transformTest) withDBs(routing integration.RoutingConfig, fn func(req string, db kvdb.Store)) {
	producers := map[multidb.TypeName]kvdb.IterableDBProducer{}
	for typ, producer := range makeUncheckedCachedDBsProducers(t.chaindata) {
		producers[typ] = producer
	}
	dbs, err := integration.MakeDirectMultiProducer(producers, routing)
	require.NoError(t, err)
	for _, req := range transformReqs {
		db, err := dbs.OpenDB(req)
		require.NoError(t, err, req)
		fn(req, db)
		require.NoError(t, db.Close())
	}
	require.NoError(t, dbs.Close())
}

func (t *transformTest) requireData(routing integration.RoutingConfig) {
	t.Helper()
	t.withDBs(routing, func(req string, db kvdb.Store) {
		for i := 0; i < 300; i++ {
			value, err := db.Get([]byte(fmt.Sprintf("key%d", i)))
			require.NoError(t, err)
			require.Equal(t, fmt.Sprintf("%s value %d", req, i), string(value))
		}
	})
}

func (t *transformTest) requireUnchanged() {
	t.Helper()
	require.NoDirExists(t, integration.TransformDir(t.chaindata))
	t.requireData(integration.Pbl1RoutingConfig())
}

// failRenames lets the renames fail for which fail returns true.
func failRenames(t *testing.T, fail func(n int) bool) (count *int) {
	count = new(int)
	renameDB = func(from, to string) error {
		*count++
		if fail(*count) {
			return errors.New("rename failed")
		}
		return os.Rename(from, to)
	}
	t.Cleanup(func() { renameDB = os.Rename })
	return count
}

func TestTransformDBs(t *testing.T) {
	test := newTransformTest(t, nil)
	count := failRenames(t, func(int) bool { return false })
	require.NoError(t, transformDBs(test.cfg))
	require.Greater(t, *count, 3)
	require.NoDirExists(t, integration.TransformDir(test.chaindata))
	test.requireData(test.cfg.DBs.Routing)
}

// The databases stay the same if any single move fails.
func TestTransformDBsFailedMove(t *testing.T) {
	for failed := 1; ; failed++ {
		test := newTransformTest(t, nil)
		count := failRenames(t, func(n int) bool { return n == failed })
		err := transformDBs(test.cfg)
		if *count < failed {
			require.NoError(t, err)
			require.Greater(t, failed, 3)
			return
		}
		require.ErrorContains(t, err, "rename failed")
		renameDB = os.Rename
		// a component that was replaced before the failure has the new layout
		require.NoDirExists(t, integration.TransformDir(test.chaindata))
		require.NoError(t, transformDBs(test.cfg))
		test.requireData(test.cfg.DBs.Routing)
	}
}

var regexpDelete = regexp.MustCompile(`- If (.*) exists, delete it\.`)

// If the moves can't be undone either, both sets of databases stay, and nothing
// starts until they are restored.
func TestTransformDBsInterrupted(t *testing.T) {
	interrupted := 0
	for failed := 1; ; failed++ {
		test := newTransformTest(t, nil)
		count := failRenames(t, func(n int) bool { return n >= failed })
		transformErr := transformDBs(test.cfg)
		if *count < failed {
			require.NoError(t, transformErr)
			require.Greater(t, interrupted, 1)
			return
		}
		require.ErrorContains(t, transformErr, "rename failed")
		renameDB = os.Rename

		originals := integration.TransformOriginalsDir(test.chaindata)
		if _, err := os.Stat(originals); err == nil {
			interrupted++
			for _, err := range []error{
				transformErr,
				transformDBs(test.cfg),
				integration.CheckStateInitialized(test.chaindata, test.cfg.DBs),
			} {
				require.ErrorContains(t, err, "'db transform' was interrupted")
			}

			// the steps of the recovery file
			steps, err := os.ReadFile(integration.TransformRecoveryFile(test.chaindata))
			require.NoError(t, err)
			saved, err := filepath.Glob(filepath.Join(originals, "*", "*"))
			require.NoError(t, err)
			require.NotEmpty(t, saved)
			for _, from := range saved {
				require.Contains(t, string(steps), filepath.ToSlash(from))
				rel, err := filepath.Rel(originals, from)
				require.NoError(t, err)
				to := filepath.Join(test.chaindata, rel)
				require.NoError(t, os.RemoveAll(to))
				require.NoError(t, os.Rename(from, to))
			}
			for _, name := range regexpDelete.FindAllStringSubmatch(string(steps), -1) {
				require.NoError(t, os.RemoveAll(name[1]))
			}
			require.NoError(t, os.RemoveAll(integration.TransformDir(test.chaindata)))
		}
		require.NoError(t, transformDBs(test.cfg))
		test.requireData(test.cfg.DBs.Routing)
	}
}

// chaindata, or one type of databases, is on another filesystem.
func TestTransformDBsOtherFilesystem(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /dev/shm")
	}
	link := func(t *testing.T, name string) {
		dir, err := os.MkdirTemp("/dev/shm", "transform-test")
		if err != nil {
			t.Skip("needs /dev/shm:", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		require.NoError(t, os.MkdirAll(path.Dir(name), 0700))
		require.NoError(t, os.Symlink(dir, name))
	}
	t.Run("chaindata", func(t *testing.T) {
		test := newTransformTest(t, func(dataDir string) { link(t, path.Join(dataDir, "chaindata")) })
		require.NoError(t, transformDBs(test.cfg))
		test.requireData(test.cfg.DBs.Routing)
	})
	t.Run("one type", func(t *testing.T) {
		test := newTransformTest(t, func(dataDir string) { link(t, path.Join(dataDir, "chaindata", "leveldb-fsh")) })
		require.ErrorContains(t, transformDBs(test.cfg), "databases can't be moved")
		test.requireUnchanged()
	})
}

// Databases from an interrupted run of an earlier version are not removed.
func TestTransformDBsKeepsOldFolder(t *testing.T) {
	test := newTransformTest(t, nil)
	old := path.Join(test.cfg.Node.DataDir, "tmp", "leveldb-fsh", "main")
	require.NoError(t, os.MkdirAll(old, 0700))
	require.ErrorContains(t, transformDBs(test.cfg), "interrupted 'db transform'")
	require.DirExists(t, old)
	test.requireUnchanged()
	require.NoError(t, os.RemoveAll(old))
	require.NoError(t, transformDBs(test.cfg))
}

// brokenDB reads only some records, and then returns err.
type brokenDB struct {
	kvdb.Store
	records int
	err     error
}

type brokenIterator struct {
	kvdb.Iterator
	db   *brokenDB
	read int
}

func (db *brokenDB) NewIterator(prefix, start []byte) kvdb.Iterator {
	return &brokenIterator{db.Store.NewIterator(prefix, start), db, 0}
}

func (it *brokenIterator) Next() bool {
	it.read++
	return it.read <= it.db.records && it.Iterator.Next()
}

func (it *brokenIterator) Error() error { return it.db.err }

// shortReads returns a database without its last records when it is opened for
// the first time.
type shortReads struct {
	kvdb.FullDBProducer
	opened int
}

func (p *shortReads) OpenDB(name string) (kvdb.Store, error) {
	db, err := p.FullDBProducer.OpenDB(name)
	if p.opened++; err == nil && p.opened == 1 {
		return &brokenDB{db, 5, nil}, nil
	}
	return db, err
}

// A copy that isn't complete never replaces the original.
func TestTransformComponentShortCopy(t *testing.T) {
	test := newTransformTest(t, nil)
	dbTypes := makeUncheckedCachedDBsProducers(test.chaindata)
	old := multidb.Route{Type: "pebble-fsh", Name: "events"}
	reads := &shortReads{FullDBProducer: dbTypes[old.Type]}
	dbTypes[old.Type] = reads
	copies := copiesDir(test.chaindata)
	integration.MakeDBDirs(copies)
	err := transformComponent(test.chaindata, dbTypes, makeUncheckedCachedDBsProducers(copies), map[string]dbMigrationEntry{
		"gossip/e": {Req: "gossip/e", Old: old, New: multidb.Route{Type: "leveldb-fsh", Name: "main", Table: "e"}},
	})
	require.ErrorContains(t, err, "failed to verify the copy of gossip/e")
	require.Equal(t, 2, reads.opened)
	require.NoError(t, os.RemoveAll(integration.TransformDir(test.chaindata)))
	test.requireUnchanged()
}

// A copy never replaces a folder that isn't one of the originals.
func TestReplaceDBsKeepsOtherFolder(t *testing.T) {
	test := newTransformTest(t, nil)
	original := multidb.DBLocator{Type: "pebble-fsh", Name: "events"}
	copied := multidb.DBLocator{Type: "leveldb-fsh", Name: "main"}
	other := dbPath(test.chaindata, copied)
	require.NoError(t, os.MkdirAll(other, 0700))
	require.NoError(t, os.MkdirAll(dbPath(copiesDir(test.chaindata), copied), 0700))
	err := replaceDBs(test.chaindata, map[multidb.DBLocator]bool{original: true}, map[multidb.DBLocator]bool{copied: true})
	require.ErrorContains(t, err, "exists already")
	require.DirExists(t, other)
	require.NoError(t, os.RemoveAll(integration.TransformDir(test.chaindata)))
	test.requireUnchanged()
}

func TestCopyAndVerifyTable(t *testing.T) {
	original := memorydb.New()
	for i := 0; i < 10; i++ {
		require.NoError(t, original.Put([]byte{byte(i)}, []byte{byte(i)}))
	}
	readError := errors.New("read failed")
	require.ErrorIs(t, copyTable(&brokenDB{original, 5, readError}, memorydb.New()), readError)

	copied := memorydb.New()
	require.NoError(t, copyTable(original, copied))
	require.NoError(t, verifyTable(original, copied))
	require.NoError(t, copied.Put([]byte{3, 1}, []byte{1}))
	require.NoError(t, verifyTable(original, copied), "more records")
	require.ErrorIs(t, verifyTable(&brokenDB{original, 5, readError}, copied), readError)
	require.ErrorIs(t, verifyTable(original, &brokenDB{copied, 5, readError}), readError)

	short := memorydb.New()
	require.NoError(t, copyTable(&brokenDB{original, 5, nil}, short))
	require.ErrorContains(t, verifyTable(original, short), "doesn't have the key 05")
	require.NoError(t, copied.Put([]byte{7}, []byte{1}))
	require.ErrorContains(t, verifyTable(original, copied), "another value for the key 07")
	require.NoError(t, copied.Delete([]byte{4}))
	require.ErrorContains(t, verifyTable(original, copied), "doesn't have the key 04")
}
