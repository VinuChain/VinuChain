package launcher

import (
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/cachedproducer"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/integration"
)

// transformTest is a data directory with the databases of a node that used the
// pbl-1 layout.
type transformTest struct {
	*testing.T
	cfg       *config
	chaindata string
	original  []string // the folders before the transformation
}

var transformReqs = []string{"gossip/e", "gossip/b", "lachesis/c", "evm/M", "evm/s", "evm-logs/r", "gossip-5/h", "lachesis-5/r"}

// renamedRoutingConfig only gives one database of pbl-1 another name, and another
// one another type that needs a flush marker.
func renamedRoutingConfig() integration.RoutingConfig {
	routing := integration.Pbl1RoutingConfig()
	routing.Table["gossip/e"] = multidb.Route{Type: "pebble-fsh", Name: "events-2"}
	routing.Table["evm/M"] = multidb.Route{Type: "pebble-flg", Name: "evm-data"}
	return routing
}

var transformLayouts = map[string]func() integration.RoutingConfig{
	"ldb-1":      integration.Ldb1RoutingConfig,
	"legacy-pbl": integration.PblLegacyRoutingConfig, // has several groups of databases
	"renamed":    renamedRoutingConfig,
}

func transformConfig(dataDir, layout string) *config {
	cfg := &config{}
	cfg.Node.DataDir = dataDir
	cfg.DBs.Routing = transformLayouts[layout]()
	cfg.DBs.RuntimeCache = checkCache
	return cfg
}

func newTransformTest(t *testing.T, layout string, prepare func(dataDir string)) *transformTest {
	cfg := transformConfig(t.TempDir(), layout)
	if prepare != nil {
		prepare(cfg.Node.DataDir)
	}
	test := &transformTest{T: t, cfg: cfg, chaindata: filepath.Join(cfg.Node.DataDir, "chaindata")}
	integration.MakeDBDirs(test.chaindata)
	test.withDBs(integration.Pbl1RoutingConfig(), func(req string, db kvdb.Store) {
		for i := 0; i < 300; i++ {
			require.NoError(t, db.Put([]byte(fmt.Sprintf("key%d", i)), []byte(fmt.Sprintf("%s value %d", req, i))))
		}
	})
	for typ, producer := range makeUncheckedCachedDBsProducers(test.chaindata) {
		if typ != "pebble-drc" { // a node writes no flush marker there
			require.NoError(t, clearDirtyFlags([]byte("stopped"), producer))
		}
	}
	require.NoError(t, test.nodeAccepts(integration.Pbl1RoutingConfig()))
	require.NoError(t, integration.CheckTransform(test.chaindata))
	test.original = test.folders()
	return test
}

// prepareTransform builds one closed, populated node per group of interruptions.
// Copy each database into a fresh directory so an interrupted move or a write
// during recovery cannot affect the next attempt.
func prepareTransform(t *testing.T, layout string) func(*testing.T) *transformTest {
	seed := newTransformTest(t, layout, nil)
	return func(t *testing.T) *transformTest {
		t.Helper()
		cfg := transformConfig(t.TempDir(), layout)
		test := &transformTest{T: t, cfg: cfg, chaindata: filepath.Join(cfg.Node.DataDir, "chaindata")}
		require.NoError(t, os.CopyFS(test.chaindata, os.DirFS(seed.chaindata)))
		require.NoError(t, test.nodeAccepts(integration.Pbl1RoutingConfig()))
		test.original = test.folders()
		return test
	}
}

func (t *transformTest) nodeAccepts(routing integration.RoutingConfig) error {
	return integration.CheckStateInitialized(t.chaindata, integration.DBsConfig{Routing: routing, RuntimeCache: checkCache})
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

// requireLayout checks that a node with this layout accepts the databases, and
// that they have all records and no others.
func (t *transformTest) requireLayout(routing integration.RoutingConfig) {
	t.Helper()
	require.NoError(t, t.nodeAccepts(routing))
	t.withDBs(routing, func(req string, db kvdb.Store) {
		for i := 0; i < 300; i++ {
			index := strconv.Itoa(i)
			value, err := db.Get([]byte("key" + index))
			if err != nil {
				t.Fatalf("%s key%d: %v", req, i, err)
			}
			if want := req + " value " + index; string(value) != want {
				t.Fatalf("%s key%d: got %q, want %q", req, i, value, want)
			}
		}
		it := db.NewIterator(nil, nil)
		defer it.Release()
		records := 0
		for it.Next() {
			records++
		}
		require.NoError(t, it.Error(), req)
		require.Equal(t, 300, records, req)
	})
}

func (t *transformTest) requireDone() {
	t.Helper()
	require.NoDirExists(t, integration.TransformDir(t.chaindata))
	t.requireLayout(t.cfg.DBs.Routing)
}

// folders returns the names of all folders and links in chaindata.
func (t *transformTest) folders() (res []string) {
	for _, pattern := range []string{"*", "*/*"} {
		names, err := filepath.Glob(filepath.Join(t.chaindata, pattern))
		require.NoError(t, err)
		res = append(res, names...)
	}
	return res
}

func TestTransformDBs(t *testing.T) {
	for layout := range transformLayouts {
		t.Run(layout, func(t *testing.T) {
			test := newTransformTest(t, layout, nil)
			require.NoError(t, transformDBs(test.cfg))
			test.requireDone()
			require.NoError(t, transformDBs(test.cfg), "nothing to do")
			test.requireDone()

			test.cfg.DBs.Routing = integration.Pbl1RoutingConfig()
			require.NoError(t, transformDBs(test.cfg), "back to the first layout")
			test.requireDone()
		})
	}
}

type transformStep func(do func() error) error

// failAtStep calls stop before or after one of the moves and removals, or for all of
// them from there on. The operation returns the error of stop.
func failAtStep(n int, after, onward bool, stop func() error) (step transformStep, count *int) {
	count = new(int)
	step = func(do func() error) error {
		*count++
		if *count != n && (!onward || *count < n) {
			return do()
		}
		if after {
			if err := do(); err != nil {
				return err
			}
		}
		return stop()
	}
	return step, count
}

func atStep(t testing.TB, n int, after, onward bool, stop func() error) *int {
	step, count := failAtStep(n, after, onward, stop)
	renameDB = func(from, to string) error { return step(func() error { return os.Rename(from, to) }) }
	removeAll = func(name string) error { return step(func() error { return os.RemoveAll(name) }) }
	t.Cleanup(resetSteps)
	return count
}

func resetSteps() { renameDB, removeAll = os.Rename, os.RemoveAll }

// requireFinishes checks a data directory after an interrupted 'db transform'. A
// node either accepts it with the old or the new layout, or asks to run the command
// again. The next run must finish the work.
func (t *transformTest) requireFinishes() (refused bool) {
	t.Helper()
	if err := integration.CheckTransform(t.chaindata); err != nil {
		refused = true
		require.ErrorContains(t, err, "'opera db transform' was interrupted")
		require.Equal(t, err, t.nodeAccepts(t.cfg.DBs.Routing))
	} else if folders := t.folders(); slices.ContainsFunc(t.original, func(name string) bool { return !slices.Contains(folders, name) }) {
		t.requireLayout(t.cfg.DBs.Routing)
	} else {
		t.requireLayout(integration.Pbl1RoutingConfig())
	}
	require.NoError(t, transformDBs(t.cfg))
	t.requireDone()
	return refused
}

// Run each interruption against its own data directory. The parent installs
// the hooks once and restores them after all its parallel subtests have exited.
// Recovery and all operations outside the registered directory use the real OS.
func parallelTransforms(t *testing.T, includeRemovals bool) func(*transformTest, transformStep) error {
	var active sync.Map // absolute chaindata path -> transformStep
	apply := func(name string, do func() error) error {
		for dir := filepath.Dir(name); ; dir = filepath.Dir(dir) {
			if step, ok := active.Load(dir); ok {
				return step.(transformStep)(do)
			}
			if filepath.Dir(dir) == dir {
				return do()
			}
		}
	}
	renameDB = func(from, to string) error { return apply(from, func() error { return os.Rename(from, to) }) }
	if includeRemovals {
		removeAll = func(name string) error { return apply(name, func() error { return os.RemoveAll(name) }) }
	}
	t.Cleanup(resetSteps)
	return func(test *transformTest, step transformStep) error {
		dir, err := filepath.Abs(test.chaindata)
		require.NoError(test, err)
		active.Store(dir, step)
		defer active.Delete(dir)
		return transformDBs(test.cfg)
	}
}

// A move or a removal fails, or is reported as failed although it was done.
func TestTransformDBsFailedStep(t *testing.T) {
	failure := errors.New("connection lost")
	transform := parallelTransforms(t, true)
	for layout := range transformLayouts {
		newAttempt := prepareTransform(t, layout)
		for _, after := range []bool{false, true} {
			for _, onward := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/after=%v/onward=%v", layout, after, onward), func(t *testing.T) {
					t.Parallel()
					refused := 0
					for n := 1; ; n++ {
						test := newAttempt(t)
						step, count := failAtStep(n, after, onward, func() error { return failure })
						err := transform(test, step)
						if *count < n {
							require.NoError(t, err)
							require.Greater(t, n, 4)
							require.Equal(t, after, refused < 2)
							return
						}
						if test.requireFinishes() {
							refused++
							require.ErrorIs(t, err, failure)
							require.ErrorContains(t, err, "'opera db transform' was interrupted")
						}
					}
				})
			}
		}
	}
}

// A successful return from Rename is not enough to retire the originals.
func TestTransformDBsMissingMove(t *testing.T) {
	transform := parallelTransforms(t, false)
	for layout := range transformLayouts {
		newAttempt := prepareTransform(t, layout)
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			for n := 1; ; n++ {
				test := newAttempt(t)
				// Report success without performing the nth rename.
				step, moves := failAtStep(n, false, false, func() error { return nil })
				err := transform(test, step)
				if *moves < n {
					require.NoError(t, err)
					require.Greater(t, *moves, 1)
					test.requireDone()
					return
				}
				require.Error(t, err, "move %d", n)
				test.requireFinishes()
			}
		})
	}
}

func TestTransformDBsPlanRemoval(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	t.Cleanup(resetSteps)
	plan := integration.TransformPlan(test.chaindata)
	removeAll = func(name string) error {
		if name == plan {
			return nil // the filesystem reported success, but the plan remains
		}
		return os.RemoveAll(name)
	}
	err := transformDBs(test.cfg)
	resetSteps()
	require.ErrorContains(t, err, "'opera db transform' was interrupted")
	require.FileExists(t, plan)
	require.DirExists(t, originalsDir(test.chaindata))
	require.True(t, test.requireFinishes())
}

// A plan, once published, determines the layout even if the operator omits
// the original preset on the recovery run.
func TestTransformDBsResumeOnly(t *testing.T) {
	test := newTransformTest(t, "renamed", nil)
	t.Cleanup(resetSteps)
	renameDB = func(from, to string) error {
		if to == integration.TransformPlan(test.chaindata) {
			return os.Rename(from, to)
		}
		return errors.New("stopped after writing the plan")
	}
	require.ErrorContains(t, transformDBs(test.cfg), "stopped after writing the plan")
	resetSteps()
	require.NoError(t, transformDBs(transformConfig(test.cfg.Node.DataDir, "ldb-1")))
	test.requireDone()
}

func TestTransformDBsSyncBeforePlan(t *testing.T) {
	t.Run("renamed database", func(t *testing.T) {
		test := newTransformTest(t, "renamed", nil)
		t.Cleanup(func() { syncTree = syncTransformTree })
		failure := errors.New("could not sync the new flush marker")
		syncTree = func(dir string) error {
			if dir == filepath.Join(test.chaindata, "pebble-drc", "evm-data") {
				return failure
			}
			return syncTransformTree(dir)
		}
		require.ErrorIs(t, transformDBs(test.cfg), failure)
		require.NoFileExists(t, integration.TransformPlan(test.chaindata))
		test.requireLayout(integration.Pbl1RoutingConfig())
	})
	t.Run("originals directory", func(t *testing.T) {
		test := newTransformTest(t, "ldb-1", nil)
		t.Cleanup(func() { syncTree = syncTransformTree })
		checked := false
		syncTree = func(dir string) error {
			if dir == integration.TransformDir(test.chaindata) {
				require.DirExists(t, filepath.Join(originalsDir(test.chaindata), "pebble-fsh"))
				require.NoFileExists(t, integration.TransformPlan(test.chaindata))
				checked = true
			}
			return syncTransformTree(dir)
		}
		require.NoError(t, transformDBs(test.cfg))
		require.True(t, checked)
		test.requireDone()
	})
}

// If a moved database has lost its table list, its marker alone must not
// authorize removing the plan and originals.
func TestTransformDBsChecksMovedTables(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	t.Cleanup(resetSteps)
	changed := false
	var restore func()
	renameDB = func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			return err
		}
		if changed || filepath.Dir(filepath.Dir(from)) != copiesDir(test.chaindata) {
			return nil
		}
		producer := makeUncheckedCachedDBsProducers(test.chaindata)[multidb.TypeName(filepath.Base(filepath.Dir(to)))]
		name := filepath.Base(to)
		db, err := producer.OpenDB(name)
		require.NoError(t, err)
		tables, err := db.Get(integration.TablesKey)
		require.NoError(t, err)
		require.NotEmpty(t, tables)
		require.NoError(t, errors.Join(db.Delete(integration.TablesKey), db.Close()))
		changed = true
		restore = func() {
			db, err := producer.OpenDB(name)
			require.NoError(t, err)
			require.NoError(t, errors.Join(db.Put(integration.TablesKey, tables), db.Close()))
		}
		return nil
	}
	err := transformDBs(test.cfg)
	resetSteps()
	require.True(t, changed)
	require.ErrorContains(t, err, "table")
	require.FileExists(t, integration.TransformPlan(test.chaindata))
	require.DirExists(t, originalsDir(test.chaindata))
	restore()
	require.True(t, test.requireFinishes())
}

const transformKilled = 9

// TestTransformDBsKilled ends the process at each step.
func TestTransformDBsKilled(t *testing.T) {
	if dir := os.Getenv("TRANSFORM_TEST_DIR"); dir != "" {
		n, err := strconv.Atoi(os.Getenv("TRANSFORM_TEST_STEP"))
		require.NoError(t, err)
		atStep(t, n, os.Getenv("TRANSFORM_TEST_AFTER") == "true", false, func() error {
			os.Exit(transformKilled)
			return nil
		})
		require.NoError(t, transformDBs(transformConfig(dir, os.Getenv("TRANSFORM_TEST_LAYOUT"))))
		return
	}
	for layout := range transformLayouts {
		newAttempt := prepareTransform(t, layout)
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/after=%v", layout, after), func(t *testing.T) {
				// Only the child process changes the filesystem hooks.
				t.Parallel()
				refused := 0
				for n := 1; ; n++ {
					test := newAttempt(t)
					cmd := osexec.Command(os.Args[0], "-test.run=^TestTransformDBsKilled$")
					cmd.Env = append(os.Environ(), "TRANSFORM_TEST_DIR="+test.cfg.Node.DataDir, "TRANSFORM_TEST_LAYOUT="+layout,
						"TRANSFORM_TEST_STEP="+strconv.Itoa(n), "TRANSFORM_TEST_AFTER="+strconv.FormatBool(after))
					out, err := cmd.CombinedOutput()
					require.NotContains(t, string(out), "WARNING: DATA RACE")
					if err == nil {
						test.requireDone()
						require.Greater(t, n, 4)
						require.Greater(t, refused, 1)
						return
					}
					require.Equal(t, transformKilled, cmd.ProcessState.ExitCode(), string(out))
					if test.requireFinishes() {
						refused++
					}
				}
			})
		}
	}
}

// All problems that are known before the copies are found then, and change nothing.
func TestTransformDBsRefuses(t *testing.T) {
	put := func(test *transformTest, typ multidb.TypeName, name string, key, value []byte) {
		db, err := makeUncheckedCachedDBsProducers(test.chaindata)[typ].OpenDB(name)
		require.NoError(t, err)
		require.NoError(t, errors.Join(db.Put(key, value), db.Close()))
	}
	mkdir := func(names ...string) {
		require.NoError(t, os.MkdirAll(filepath.Join(names...), 0700))
	}
	clean := append([]byte{flushable.CleanPrefix}, "stopped"...)
	for name, tt := range map[string]struct {
		prepare func(t *testing.T, test *transformTest)
		message string
	}{
		"dirty database": {func(t *testing.T, test *transformTest) {
			put(test, "pebble-fsh", "main", integration.FlushIDKey, []byte{flushable.DirtyPrefix, 1})
		}, "dirty state"},
		"databases of different times": {func(t *testing.T, test *transformTest) {
			put(test, "pebble-fsh", "events", integration.FlushIDKey, []byte{flushable.CleanPrefix, 1})
		}, "not synced"},
		"database without a marker": {func(t *testing.T, test *transformTest) {
			put(test, "leveldb-fsh", "other", []byte{1}, []byte{1})
		}, "non-initialized DB state"},
		"table in two databases": {func(t *testing.T, test *transformTest) {
			db, err := makeUncheckedCachedDBsProducers(test.chaindata)["leveldb-fsh"].OpenDB("other")
			require.NoError(t, err)
			require.NoError(t, multidb.WriteTablesList(db, integration.TablesKey, []multidb.TableRecord{{Req: "gossip/e", Table: "e"}}))
			require.NoError(t, errors.Join(db.Put(integration.FlushIDKey, clean), db.Close()))
		}, "have the table of gossip/e"},
		"record outside of the tables": {func(t *testing.T, test *transformTest) {
			put(test, "pebble-fsh", "main", []byte{0xff}, []byte{1})
		}, "the key ff isn't in a table"},
		"other folder with the new name": {func(t *testing.T, test *transformTest) {
			put(test, "leveldb-fsh", "main", integration.FlushIDKey, clean)
		}, "exists already"},
		"link to a database": {func(t *testing.T, test *transformTest) {
			db := filepath.Join(test.chaindata, "pebble-drc", "evm-data")
			other := filepath.Join(t.TempDir(), "evm-data")
			require.NoError(t, os.Rename(db, other))
			if err := os.Symlink(other, db); err != nil {
				t.Skip("needs links:", err)
			}
		}, "evm-data is a link"},
		"too little space": {func(t *testing.T, test *transformTest) {
			freeDiskSpace = func(string) (uint64, error) { return 1000, nil }
			t.Cleanup(func() { freeDiskSpace = integration.FreeDiskSpace })
		}, "of free disk space"},
		"databases of an earlier version": {func(t *testing.T, test *transformTest) {
			mkdir(test.cfg.Node.DataDir, "tmp", "leveldb-fsh", "main")
		}, "Keep both chaindata and tmp"},
		"other files in the working folder": {func(t *testing.T, test *transformTest) {
			mkdir(test.chaindata, "transform", "mine")
			require.Error(t, integration.CheckTransformLeftover(test.chaindata))
		}, "isn't from 'db transform'"},
		"another process": {func(t *testing.T, test *transformTest) {
			unlock, err := integration.LockChaindata(test.chaindata)
			require.NoError(t, err)
			t.Cleanup(unlock)
			require.ErrorContains(t, integration.CheckTransform(test.chaindata), "Another opera process")
		}, "Another opera process"},
		"a database is already open": {func(t *testing.T, test *transformTest) {
			db, err := makeUncheckedCachedDBsProducers(test.chaindata)["leveldb-fsh"].OpenDB("epoch-5")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
		}, "can't be transformed"},
	} {
		t.Run(name, func(t *testing.T) {
			test := newTransformTest(t, "ldb-1", nil)
			tt.prepare(t, test)
			before := test.folders()
			count := atStep(t, 0, false, false, nil)
			err := transformDBs(test.cfg)
			require.ErrorContains(t, err, tt.message)
			require.NotContains(t, err.Error(), "Start the node")
			require.LessOrEqual(t, *count, 1, "only the working folder is removed")
			require.Equal(t, before, test.folders())
		})
	}
}

func TestTransformDBsLinkedPlan(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	other := t.TempDir()
	if err := os.Symlink(other, integration.TransformDir(test.chaindata)); err != nil {
		t.Skip("needs links:", err)
	}
	plan := filepath.Join(other, "plan.json")
	require.NoError(t, os.WriteFile(plan, []byte("{}"), 0600))
	require.Error(t, test.nodeAccepts(integration.Pbl1RoutingConfig()))
	require.Error(t, transformDBs(test.cfg))
	require.FileExists(t, plan)
}

// A failed check must release every handle it opened, even in the producer
// that failed. LevelDB lists the databases in name order.
func TestReadFlushIDReleasesDatabases(t *testing.T) {
	for _, failure := range []string{"locked", "dirty"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			integration.MakeDBDirs(dir)
			raw, _ := integration.SupportedDBs(dir, checkCache)
			producer := raw["leveldb-fsh"]
			first, err := producer.OpenDB("a")
			require.NoError(t, err)
			require.NoError(t, first.Close())
			second, err := producer.OpenDB("b")
			require.NoError(t, err)
			if failure == "dirty" {
				require.NoError(t, second.Put(integration.FlushIDKey, []byte{flushable.DirtyPrefix, 1}))
				require.NoError(t, second.Close())
			}
			_, err = integration.ReadFlushID(dir, checkCache)
			if failure == "locked" {
				require.NoError(t, second.Close())
				require.Error(t, err)
			} else {
				require.ErrorContains(t, err, "dirty state")
			}
			for _, name := range []string{"a", "b"} {
				db, err := producer.OpenDB(name)
				require.NoError(t, err, name)
				require.NoError(t, db.Close())
			}
		})
	}
}

// The private workspace can contain copies, originals and an empty probe.
// Names in live database directories are checked separately and preserved.
func TestTransformDBsRemovesLeftovers(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	for _, name := range []string{"transform/copies/leveldb-fsh/main", "transform/originals/pebble-fsh/main"} {
		require.NoError(t, os.MkdirAll(filepath.Join(test.chaindata, name), 0700))
	}
	probe := filepath.Join(integration.TransformDir(test.chaindata), transformProbe)
	require.NoError(t, os.WriteFile(probe, nil, 0600))
	require.NoError(t, transformDBs(test.cfg))
	test.requireDone()
	require.NoFileExists(t, probe)
}

// chaindata, one type of databases, or one database is on another filesystem.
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
		// Keep the physical directory and its lock inside the fixture.
		target := filepath.Join(dir, "target")
		require.NoError(t, os.Mkdir(target, 0700))
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0700))
		require.NoError(t, os.Symlink(target, name))
	}
	t.Run("chaindata", func(t *testing.T) {
		test := newTransformTest(t, "ldb-1", func(dataDir string) { link(t, filepath.Join(dataDir, "chaindata")) })
		require.NoError(t, transformDBs(test.cfg))
		test.requireDone()
	})
	t.Run("type", func(t *testing.T) {
		test := newTransformTest(t, "ldb-1", func(dataDir string) { link(t, filepath.Join(dataDir, "chaindata", "leveldb-fsh")) })
		before := test.folders()
		require.ErrorContains(t, transformDBs(test.cfg), "databases can't be moved")
		require.Equal(t, before, test.folders())
		test.requireLayout(integration.Pbl1RoutingConfig())
	})
	t.Run("database", func(t *testing.T) {
		// a link behaves like a mounted folder here
		chaindata := t.TempDir()
		db := multidb.DBLocator{Type: "pebble-drc", Name: "evm-data"}
		link(t, dbPath(chaindata, db))
		require.NoError(t, os.Mkdir(integration.TransformDir(chaindata), 0700))
		require.ErrorContains(t, checkMovable(chaindata, []multidb.DBLocator{db}), "databases can't be moved from "+dbPath(chaindata, db))
		left, err := os.ReadDir(dbPath(chaindata, db))
		require.NoError(t, err)
		require.Empty(t, left)
	})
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
func TestCopyComponentShortCopy(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	dbTypes := makeUncheckedCachedDBsProducers(test.chaindata)
	old := multidb.Route{Type: "pebble-fsh", Name: "events"}
	reads := &shortReads{FullDBProducer: dbTypes[old.Type]}
	dbTypes[old.Type] = reads
	copies := copiesDir(test.chaindata)
	integration.MakeDBDirs(copies)
	err := copyComponent(dbTypes, makeUncheckedCachedDBsProducers(copies), map[string]dbMigrationEntry{
		"gossip/e": {Req: "gossip/e", Old: old, New: multidb.Route{Type: "leveldb-fsh", Name: "main", Table: "e"}},
	}, nil)
	require.ErrorContains(t, err, "failed to verify the copy of pebble-fsh/events")
	require.Equal(t, 2, reads.opened)
}

type verificationProducer struct {
	kvdb.FullDBProducer
	db kvdb.Store
}

func (p verificationProducer) OpenDB(string) (kvdb.Store, error) { return p.db, nil }

func TestVerifyDBReportsCloseFailure(t *testing.T) {
	failure := errors.New("failed to close the verified copy")
	copyDB := &cachedproducer.StoreWithFn{
		Store:   memorydb.New(),
		CloseFn: func() error { return failure },
	}
	originals := map[multidb.TypeName]kvdb.FullDBProducer{"src": verificationProducer{db: memorydb.New()}}
	copies := map[multidb.TypeName]kvdb.FullDBProducer{"dst": verificationProducer{db: copyDB}}
	entries := []dbMigrationEntry{{New: multidb.Route{Type: "dst"}}}
	require.ErrorIs(t, verifyDB(originals, copies, multidb.DBLocator{Type: "src"}, entries), failure)
}

func TestCopyAndVerifyTables(t *testing.T) {
	original := memorydb.New()
	for i := 0; i < 10; i++ {
		require.NoError(t, original.Put([]byte{'a' + byte(i%2), byte(i)}, []byte{byte(i)}))
	}
	require.NoError(t, original.Put(integration.TablesKey, []byte{1}))
	copyTables := func() (a, b *memorydb.Database, copies map[string]kvdb.Iteratee) {
		a, b = memorydb.New(), memorydb.New()
		require.NoError(t, copyTable(original, []byte("a"), a))
		require.NoError(t, copyTable(original, []byte("b"), b))
		return a, b, map[string]kvdb.Iteratee{"a": a, "b": b}
	}
	a, b, copies := copyTables()
	require.NoError(t, verifyTables(original, copies))
	all := memorydb.New()
	require.NoError(t, copyTable(original, nil, all))
	require.NoError(t, verifyTables(original, map[string]kvdb.Iteratee{"": all}))
	hasList, err := all.Has(integration.TablesKey)
	require.NoError(t, err)
	require.False(t, hasList, "metadata")

	readError := errors.New("read failed")
	require.ErrorIs(t, copyTable(&brokenDB{original, 5, readError}, nil, memorydb.New()), readError)
	require.ErrorIs(t, verifyTables(&brokenDB{original, 5, readError}, copies), readError)
	require.ErrorIs(t, verifyTables(original, map[string]kvdb.Iteratee{"a": &brokenDB{a, 2, readError}, "b": b}), readError)
	require.ErrorIs(t, verifyTables(original, map[string]kvdb.Iteratee{"a": &brokenDB{a, 5, readError}, "b": b}), readError)

	require.ErrorContains(t, verifyTables(original, map[string]kvdb.Iteratee{"a": a}), "the key 6201 isn't in a table")
	require.NoError(t, a.Put([]byte{9}, []byte{1}))
	require.ErrorContains(t, verifyTables(original, copies), "has the key 09")
	a, _, copies = copyTables()
	require.NoError(t, a.Put([]byte{3}, []byte{1}))
	require.ErrorContains(t, verifyTables(original, copies), "first at 6104")
	a, _, copies = copyTables()
	require.NoError(t, a.Put([]byte{4}, []byte{1}))
	require.ErrorContains(t, verifyTables(original, copies), "another value for the key 6104")
	a, _, copies = copyTables()
	require.NoError(t, a.Delete([]byte{8}))
	require.ErrorContains(t, verifyTables(original, copies), "first at 6108")
}

// A transform must not start between two databases of an offline command.
func TestCommandKeepsTransformLock(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	cmd := transformConfig(test.cfg.Node.DataDir, "ldb-1")
	cmd.DBs.Routing = integration.Pbl1RoutingConfig()
	producers, unlock := makeCheckedDBsProducers(cmd)
	func() {
		defer unlock()
		db, err := producers["leveldb-fsh"].OpenDB("epoch-5")
		require.NoError(t, err)
		require.NoError(t, db.Close())
		require.ErrorContains(t, transformDBs(test.cfg), "Another opera process")
	}()
	require.NoError(t, transformDBs(test.cfg))
	test.requireDone()
}

// Nothing uses the databases while 'db transform' replaces them, and no other
// command removes the databases of an earlier version.
func TestCommandsRespectTransform(t *testing.T) {
	node := []string{"--fakenet", "0/1", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none"}
	command := func(t *testing.T, dataDir, message string, args ...string) {
		cli := exec(t, append([]string{"--datadir", dataDir}, args...)...)
		cli.WaitExit()
		require.NotZero(t, cli.ExitStatus())
		stderr := cli.StderrText()
		require.NotContains(t, stderr, "WARNING: DATA RACE")
		require.Contains(t, stderr, message)
	}
	commands := map[string][]string{
		"node":         node,
		"db heal":      {"db", "heal", "--experimental"},
		"db compact":   {"db", "compact"},
		"prune-state":  {"snapshot", "prune-state"},
		"export":       {"export", "genesis", filepath.Join(t.TempDir(), "genesis.g")},
		"db transform": {"db", "transform"},
	}
	for name, args := range commands {
		t.Run("interrupted/"+name, func(t *testing.T) {
			dataDir := t.TempDir()
			plan := integration.TransformPlan(filepath.Join(dataDir, "chaindata"))
			require.NoError(t, os.MkdirAll(filepath.Dir(plan), 0700))
			require.NoError(t, os.WriteFile(plan, []byte(`{"Copies": [{"Type": "leveldb-fsh", "Name": "`+common.Hash{}.Hex()+`"}]}`), 0600))
			command(t, dataDir, "'opera db transform' was interrupted", args...)
			require.FileExists(t, plan)
		})
		t.Run("running/"+name, func(t *testing.T) {
			dataDir := t.TempDir()
			unlock, err := integration.LockChaindata(filepath.Join(dataDir, "chaindata"))
			require.NoError(t, err)
			defer unlock()
			command(t, dataDir, "Another opera process uses the databases", args...)
		})
	}
	for _, name := range []string{"prune-state", "export", "db transform"} {
		t.Run("earlier version/"+name, func(t *testing.T) {
			dataDir := t.TempDir()
			old := filepath.Join(dataDir, "tmp", "leveldb-fsh", "main")
			require.NoError(t, os.MkdirAll(old, 0700))
			command(t, dataDir, "of an earlier version", commands[name]...)
			require.DirExists(t, old)
		})
	}
	t.Run("leftover", func(t *testing.T) {
		dataDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "chaindata", "leveldb-fsh"), 0700))
		require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "chaindata", "transform", "copies"), 0700))
		command(t, dataDir, "left a folder that isn't needed", node...) // without a genesis, it stops afterwards
	})
}
