package launcher

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/abft"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/inter/pos"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/integration"
)

func TestTransformProbePreservesExistingEntries(t *testing.T) {
	for _, where := range []string{"type", "database", "working directory"} {
		for _, kind := range []string{"file", "link", "empty directory"} {
			t.Run(where+"/"+kind, func(t *testing.T) {
				dir := t.TempDir()
				db := multidb.DBLocator{Type: "leveldb-fsh", Name: "main"}
				typ := filepath.Join(dir, string(db.Type))
				live := dbPath(dir, db)
				work := integration.TransformDir(dir)
				require.NoError(t, os.MkdirAll(live, 0700))
				require.NoError(t, os.MkdirAll(work, 0700))
				parent := map[string]string{"type": typ, "database": live, "working directory": work}[where]
				name := filepath.Join(parent, transformProbe)
				target := name
				switch kind {
				case "link":
					target = filepath.Join(t.TempDir(), "keep")
					if err := os.Symlink(target, name); err != nil {
						t.Skip("needs file links:", err)
					}
				case "empty directory":
					require.NoError(t, os.Mkdir(name, 0700))
				}
				if kind != "empty directory" {
					require.NoError(t, os.WriteFile(target, []byte("keep"), 0600))
				}
				// A type-level collision must be rejected before enumerating DBs.
				err := checkLinks(dir, []multidb.TypeName{db.Type})
				if err == nil {
					err = checkMovable(dir, []multidb.DBLocator{db})
				}
				require.ErrorContains(t, err, name)
				info, err := os.Lstat(name)
				require.NoError(t, err)
				require.Equal(t, kind == "link", info.Mode()&os.ModeSymlink != 0)
				require.Equal(t, kind == "empty directory", info.IsDir())
				if kind != "empty directory" {
					data, err := os.ReadFile(target)
					require.NoError(t, err)
					require.Equal(t, "keep", string(data))
				}
			})
		}
	}
}

func TestTransformRetryChecksCopiesBeforeMoving(t *testing.T) {
	for _, tc := range []struct {
		name, layout, typ  string
		installed, badList bool
	}{
		{"missing staged copy", "ldb-1", "leveldb-fsh", false, false},
		{"missing replacement at reused path", "legacy-pbl", "pebble-fsh", false, false},
		{"staged table list", "ldb-1", "leveldb-fsh", false, true},
		{"installed table list", "legacy-pbl", "pebble-fsh", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test := newTransformTest(t, tc.layout, nil)
			t.Cleanup(resetSteps)
			dir := test.chaindata
			plan := integration.TransformPlan(dir)
			stop := errors.New("leave saved plan")
			renameDB = func(from, to string) error {
				if to != plan && !tc.installed {
					return stop
				}
				return os.Rename(from, to)
			}
			removeAll = func(name string) error {
				if name == plan {
					return stop
				}
				return os.RemoveAll(name)
			}
			require.ErrorIs(t, transformDBs(test.cfg), stop)
			resetSteps()
			root := copiesDir(dir)
			if tc.installed {
				root = dir
			}
			db := multidb.DBLocator{Type: multidb.TypeName(tc.typ), Name: "main"}
			name := dbPath(root, db)
			require.DirExists(t, name)
			var restore func()
			if tc.badList {
				raw, _ := integration.SupportedDBs(root, checkCache)
				write := func(tables []multidb.TableRecord) []multidb.TableRecord {
					t.Helper()
					store, err := raw[db.Type].OpenDB(db.Name)
					require.NoError(t, err)
					before, err := multidb.ReadTablesList(store, integration.TablesKey)
					require.NoError(t, err)
					require.NoError(t, errors.Join(multidb.WriteTablesList(store, integration.TablesKey, tables), store.Close()))
					return before
				}
				tables := write([]multidb.TableRecord{{Req: "unexpected"}})
				restore = func() { write(tables) }
			} else {
				aside := filepath.Join(test.cfg.Node.DataDir, "saved")
				require.NoError(t, os.Rename(name, aside))
				restore = func() { require.NoError(t, os.Rename(aside, name)) }
			}
			count := atStep(t, 0, false, false, nil)
			err := transformDBs(test.cfg)
			resetSteps()
			require.Error(t, err)
			require.Zero(t, *count, "validate copies before any move or removal")
			require.FileExists(t, plan)
			if !tc.installed {
				require.DirExists(t, filepath.Join(dir, "pebble-fsh", "main"))
				require.NoDirExists(t, filepath.Join(originalsDir(dir), "pebble-fsh", "main"))
			}
			restore()
			require.True(t, test.requireFinishes())
		})
	}
}

func TestTransformPreservesUnexpectedWorkspaceProbe(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	work := integration.TransformDir(test.chaindata)
	require.NoError(t, os.Mkdir(work, 0700))
	name := filepath.Join(work, transformProbe)
	require.NoError(t, os.WriteFile(name, []byte("keep"), 0600))
	require.ErrorContains(t, transformDBs(test.cfg), "isn't from 'db transform'")
	data, err := os.ReadFile(name)
	require.NoError(t, err)
	require.Equal(t, "keep", string(data))
	require.NoError(t, os.Rename(name, filepath.Join(test.cfg.Node.DataDir, "saved")))
	require.NoError(t, transformDBs(test.cfg))
	test.requireDone()
}

func TestInitializationClosesEarlierDatabases(t *testing.T) {
	for _, failure := range []string{"busy", "dirty"} {
		t.Run(failure, func(t *testing.T) {
			cfg := transformConfig(t.TempDir(), "ldb-1")
			dir := filepath.Join(cfg.Node.DataDir, "chaindata")
			integration.MakeDBDirs(dir)
			unlock, err := integration.LockChaindata(dir)
			require.NoError(t, err)
			defer unlock()
			raw, _ := integration.SupportedDBs(dir, checkCache)
			producer := raw["leveldb-fsh"]
			a, err := producer.OpenDB("a")
			require.NoError(t, err)
			require.NoError(t, a.Close())
			b, err := producer.OpenDB("b")
			require.NoError(t, err)
			if failure == "dirty" {
				require.NoError(t, b.Put(integration.FlushIDKey, []byte{flushable.DirtyPrefix, 1}))
				require.NoError(t, b.Close())
			}
			err = integration.CheckStateInitialized(dir, cfg.DBs)
			if failure == "busy" {
				require.NoError(t, b.Close())
				require.Error(t, err)
			} else {
				require.ErrorContains(t, err, "dirty state")
			}
			require.ErrorContains(t, integration.CheckTransform(dir), "Another opera process")
			for _, name := range []string{"a", "b"} {
				reopened, err := producer.OpenDB(name)
				require.NoError(t, err, "still open before unlocking: "+name)
				require.NoError(t, reopened.Close())
			}
		})
	}
}

func TestHealConsensusBeforeMarkingClean(t *testing.T) {
	for _, step := range []string{"apply", "close", "both", "success"} {
		t.Run(step, func(t *testing.T) {
			producer := newMetadataProducer(t)
			main, err := producer.OpenDB("main")
			require.NoError(t, err)
			require.NoError(t, main.Put(integration.FlushIDKey, []byte{flushable.DirtyPrefix, 1}))
			consensus := abft.NewStore(main, nil, panics("test"), abft.LiteStoreConfig())
			var genesis *abft.Genesis
			if step == "success" || step == "close" {
				genesis = &abft.Genesis{Epoch: 1, Validators: pos.EqualWeightValidators([]idx.ValidatorID{1}, 1)}
			}
			if step == "close" || step == "both" {
				producer.closeErr = errors.New("consensus close failed")
			}
			err = finishHeal(consensus, genesis, map[multidb.TypeName]kvdb.IterableDBProducer{"leveldb-fsh": producer})
			if genesis == nil {
				require.ErrorContains(t, err, "failed to init consensus database")
			}
			if producer.closeErr != nil {
				require.ErrorIs(t, err, producer.closeErr)
			}
			want := byte(flushable.DirtyPrefix)
			if step == "success" {
				require.NoError(t, err)
				want = flushable.CleanPrefix
				require.Equal(t, 2, producer.opens)
			} else {
				require.Equal(t, 1, producer.opens, "must not open a writer for clean markers")
			}
			require.Equal(t, producer.opens, producer.closes)
			db, err := producer.FullDBProducer.OpenDB("main")
			require.NoError(t, err)
			marker, err := db.Get(integration.FlushIDKey)
			require.NoError(t, errors.Join(err, db.Close()))
			require.NotEmpty(t, marker)
			require.Equal(t, want, marker[0])
		})
	}
}

func TestHealEraseClosesAfterFailedFlush(t *testing.T) {
	p := newMetadataProducer(t)
	db, err := p.FullDBProducer.OpenDB("main")
	require.NoError(t, err)
	require.NoError(t, errors.Join(db.Put([]byte("key"), []byte("value")), db.Close()))
	p.batchErr = errors.New("delete batch failed")
	p.closeErr = errors.New("close failed")
	err = eraseTable("main", p)
	require.ErrorIs(t, err, p.batchErr)
	require.ErrorIs(t, err, p.closeErr)
	require.Equal(t, 1, p.writes)
	require.Equal(t, 1, p.closes)
}

func TestHealEraseStopsOnIteratorError(t *testing.T) {
	p := newMetadataProducer(t)
	db, err := p.FullDBProducer.OpenDB("main")
	require.NoError(t, err)
	require.NoError(t, errors.Join(db.Put([]byte("key"), []byte("value")), db.Close()))
	p.iteratorErr = errors.New("iteration failed")
	p.closeErr = errors.New("close failed")
	err = eraseTable("main", p)
	require.ErrorIs(t, err, p.iteratorErr)
	require.ErrorIs(t, err, p.closeErr)
	require.Zero(t, p.writes)
	require.Equal(t, 1, p.closes)
	db, err = p.FullDBProducer.OpenDB("main")
	require.NoError(t, err)
	value, err := db.Get([]byte("key"))
	require.NoError(t, errors.Join(err, db.Close()))
	require.Equal(t, []byte("value"), value)
}

func TestTransformSyncBeforePublication(t *testing.T) {
	for _, step := range []string{"probe", "temporary plan", "copy file", "originals parent", "working folder", "chaindata"} {
		t.Run(step, func(t *testing.T) {
			test := newTransformTest(t, "ldb-1", nil)
			chain := test.chaindata
			t.Cleanup(func() { syncDir, syncFile = syncTransformDir, (*os.File).Sync })
			failure := errors.New("sync before publication failed")
			syncFile = func(file *os.File) error {
				name := file.Name()
				if step == "probe" && filepath.Base(name) == transformProbe ||
					step == "temporary plan" && name == filepath.Join(integration.TransformDir(chain), "plan.tmp") ||
					step == "copy file" && filepath.Dir(filepath.Dir(filepath.Dir(name))) == copiesDir(chain) {
					return failure
				}
				return file.Sync()
			}
			syncDir = func(dir string) error {
				if step == "originals parent" && filepath.Dir(dir) == originalsDir(chain) ||
					step == "working folder" && dir == integration.TransformDir(chain) ||
					step == "chaindata" && dir == chain {
					return failure
				}
				return syncTransformDir(dir)
			}
			require.ErrorIs(t, transformDBs(test.cfg), failure)
			syncDir, syncFile = syncTransformDir, (*os.File).Sync
			require.NoFileExists(t, integration.TransformPlan(chain))
			test.requireLayout(integration.Pbl1RoutingConfig())
			require.NoError(t, transformDBs(test.cfg))
			test.requireDone()
		})
	}
}

// Fail a directory sync after Rename has succeeded. A retry must establish
// durability for the completed move before doing any more work.
func TestTransformRetrySyncsMoves(t *testing.T) {
	for _, tc := range []struct {
		step, layout string
		source       bool
	}{
		{"plan", "ldb-1", false},
		{"original", "ldb-1", false}, {"original", "ldb-1", true},
		{"copy", "ldb-1", false}, {"copy", "ldb-1", true},
		{"rename", "renamed", false}, {"rename", "renamed", true},
	} {
		parent := "target"
		if tc.source {
			parent = "source"
		}
		t.Run(tc.step+"/"+parent, func(t *testing.T) {
			test := newTransformTest(t, tc.layout, nil)
			plan := integration.TransformPlan(test.chaindata)
			t.Cleanup(resetSteps)
			t.Cleanup(func() { syncDir = syncTransformDir })
			failure := errors.New("sync interrupted")
			var blocked string
			renameDB = func(from, to string) error {
				if err := os.Rename(from, to); err != nil {
					return err
				}
				step := ""
				switch {
				case to == plan:
					step = "plan"
				case filepath.Dir(filepath.Dir(to)) == originalsDir(test.chaindata):
					step = "original"
				case filepath.Dir(filepath.Dir(from)) == copiesDir(test.chaindata):
					step = "copy"
				case from == filepath.Join(test.chaindata, "pebble-drc", "evm-data"):
					step = "rename"
				}
				if step == tc.step {
					blocked = filepath.Dir(to)
					if tc.source {
						blocked = filepath.Dir(from)
					}
				}
				return nil
			}
			syncDir = func(dir string) error {
				if dir == blocked {
					return failure
				}
				return syncTransformDir(dir)
			}
			require.ErrorIs(t, transformDBs(test.cfg), failure)
			require.FileExists(t, plan)
			renameDB = func(from, to string) error {
				return errors.New("another move before the failed sync was retried")
			}
			require.ErrorIs(t, transformDBs(test.cfg), failure)
			require.FileExists(t, plan)
			resetSteps()
			syncDir = syncTransformDir
			require.True(t, test.requireFinishes())
		})
	}
}

func TestTransformRetryDuplicateOriginal(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	t.Cleanup(resetSteps)
	var live, backup string
	failure := errors.New("move left both names")
	renameDB = func(from, to string) error {
		if filepath.Dir(filepath.Dir(to)) == originalsDir(test.chaindata) {
			// ldb-1 has no replacement at this old Pebble location.
			live, backup = from, to
			require.NoError(t, os.CopyFS(to, os.DirFS(from)))
			return failure
		}
		return os.Rename(from, to)
	}
	require.ErrorIs(t, transformDBs(test.cfg), failure)
	resetSteps()
	err := transformDBs(test.cfg)
	require.ErrorContains(t, err, live)
	require.ErrorContains(t, err, backup)
	require.DirExists(t, live)
	require.DirExists(t, backup)
	require.FileExists(t, integration.TransformPlan(test.chaindata))
	// Remove only the extra copy made by the test.
	require.NoError(t, os.RemoveAll(backup))
	require.True(t, test.requireFinishes())
}

func TestTransformRetrySyncsPlanRemoval(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	plan := integration.TransformPlan(test.chaindata)
	t.Cleanup(resetSteps)
	t.Cleanup(func() { syncDir = syncTransformDir })
	failure := errors.New("plan removal not synced")
	removed := false
	removeAll = func(path string) error {
		if path == plan {
			removed = true
		}
		return os.RemoveAll(path)
	}
	syncDir = func(dir string) error {
		if removed && dir == filepath.Dir(plan) {
			return failure
		}
		return syncTransformDir(dir)
	}
	err := transformDBs(test.cfg)
	require.ErrorIs(t, err, failure)
	require.ErrorContains(t, err, "new layout is in place")
	require.ErrorContains(t, err, "same --db.preset")
	resetSteps()
	require.NoFileExists(t, plan)
	require.NoError(t, integration.CheckTransform(test.chaindata))
	require.DirExists(t, originalsDir(test.chaindata))
	require.ErrorIs(t, transformDBs(test.cfg), failure)
	require.DirExists(t, originalsDir(test.chaindata))
	syncDir = syncTransformDir
	require.NoError(t, transformDBs(test.cfg))
	test.requireDone()
}

// A readable plan can still have inconsistent move and table lists. Never
// allow an unrelated database to be carried away with the old layout.
func TestTransformRetryChecksInventory(t *testing.T) {
	for _, stage := range []string{"published", "moved"} {
		t.Run(stage, func(t *testing.T) {
			test := newTransformTest(t, "ldb-1", nil)
			chain := test.chaindata
			file := integration.TransformPlan(chain)
			t.Cleanup(resetSteps)
			failure := errors.New("leave pending")
			if stage == "published" {
				renameDB = func(from, to string) error {
					if to == file {
						return os.Rename(from, to)
					}
					return failure
				}
			} else {
				removeAll = func(name string) error {
					if name == file {
						return failure
					}
					return os.RemoveAll(name)
				}
			}
			require.ErrorIs(t, transformDBs(test.cfg), failure)
			resetSteps()
			saved, err := os.ReadFile(file)
			require.NoError(t, err)
			unrelated := multidb.DBLocator{Type: "leveldb-fsh", Name: "epoch-5"}
			live := dbPath(chain, unrelated)
			backup := dbPath(originalsDir(chain), unrelated)
			require.DirExists(t, live)
			for _, tc := range []struct {
				name   string
				change func(*transformPlan)
			}{
				{"extra original", func(plan *transformPlan) { plan.Originals = append(plan.Originals, unrelated) }},
				{"missing original", func(plan *transformPlan) { plan.Originals = plan.Originals[1:] }},
				{"duplicate original", func(plan *transformPlan) { plan.Originals = append(plan.Originals, plan.Originals[0]) }},
				{"missing copy", func(plan *transformPlan) { plan.Copies = plan.Copies[1:] }},
				{"extra copy", func(plan *transformPlan) { plan.Copies = append(plan.Copies, unrelated) }},
				{"duplicate copy", func(plan *transformPlan) { plan.Copies = append(plan.Copies, plan.Copies[0]) }},
				{"overlapping rename", func(plan *transformPlan) {
					plan.Renames = append(plan.Renames, dbRename{Old: unrelated, New: plan.Copies[0]})
				}},
				{"missing table", func(plan *transformPlan) {
					for req := range plan.Tables {
						delete(plan.Tables, req)
						break
					}
				}},
				{"invalid database name", func(plan *transformPlan) { plan.Originals[0].Name = "." }},
				{"unsupported database type", func(plan *transformPlan) { plan.Copies[0].Type = "unknown" }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var plan transformPlan
					require.NoError(t, json.Unmarshal(saved, &plan))
					tc.change(&plan)
					data, err := json.Marshal(plan)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(file, data, 0600))
					count := atStep(t, 0, false, false, nil)
					require.Error(t, transformDBs(test.cfg))
					require.Zero(t, *count, "reject before moving or removing anything")
					require.FileExists(t, file)
					require.DirExists(t, live)
					require.NoDirExists(t, backup)
					require.ErrorContains(t, integration.CheckTransform(chain), "interrupted")
				})
				if t.Failed() {
					return // a failed assertion may mean the fixture is no longer intact
				}
			}
			require.NoError(t, os.WriteFile(file, saved, 0600))
			// A backup omitted by a damaged plan must not be discarded as
			// leftover work, even when the remaining plan is consistent.
			require.NoError(t, os.MkdirAll(filepath.Dir(backup), 0700))
			require.NoError(t, os.Rename(live, backup))
			require.ErrorContains(t, transformDBs(test.cfg), "unplanned database")
			require.FileExists(t, file)
			require.DirExists(t, backup)
			require.NoError(t, os.Rename(backup, live))
			stray := filepath.Join(copiesDir(chain), "leveldb-fsh", "stray")
			require.NoError(t, os.Mkdir(stray, 0700))
			require.ErrorContains(t, transformDBs(test.cfg), "unplanned database")
			require.FileExists(t, file)
			require.NoError(t, os.Remove(stray))
			require.True(t, test.requireFinishes())
		})
	}
}

func TestTransformRetryChecksRenamedTables(t *testing.T) {
	test := newTransformTest(t, "renamed", nil)
	file := integration.TransformPlan(test.chaindata)
	t.Cleanup(resetSteps)
	failure := errors.New("leave pending")
	renameDB = func(from, to string) error {
		if to == file {
			return os.Rename(from, to)
		}
		return failure
	}
	require.ErrorIs(t, transformDBs(test.cfg), failure)
	resetSteps()
	saved, err := os.ReadFile(file)
	require.NoError(t, err)
	var plan transformPlan
	require.NoError(t, json.Unmarshal(saved, &plan))
	require.NotEmpty(t, plan.Renames)
	route := plan.Tables["gossip/e"]
	route.Table = "wrong"
	plan.Tables["gossip/e"] = route
	data, err := json.Marshal(plan)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, data, 0600))
	count := atStep(t, 0, false, false, nil)
	require.ErrorContains(t, transformDBs(test.cfg), "unexpected renamed table")
	require.Zero(t, *count)
	resetSteps()
	require.NoError(t, os.WriteFile(file, saved, 0600))
	require.True(t, test.requireFinishes())
}

// Leave a fully moved set with a pending plan. A bad plan or a dirty database
// on restart must still block startup and preserve the backups.
func TestTransformRetryVerifiesPlanAndMarkers(t *testing.T) {
	test := newTransformTest(t, "ldb-1", nil)
	t.Cleanup(resetSteps)
	plan := integration.TransformPlan(test.chaindata)
	failure := errors.New("could not retire plan")
	removeAll = func(name string) error {
		if name == plan {
			return failure
		}
		return os.RemoveAll(name)
	}
	require.ErrorIs(t, transformDBs(test.cfg), failure)
	resetSteps()
	checkBlocked := func() {
		t.Helper()
		require.ErrorContains(t, integration.CheckTransform(test.chaindata), "interrupted")
		require.FileExists(t, plan)
		require.DirExists(t, originalsDir(test.chaindata))
	}
	saved, err := os.ReadFile(plan)
	require.NoError(t, err)
	for _, data := range []string{"", "{", "{}"} {
		require.NoError(t, os.WriteFile(plan, []byte(data), 0600))
		require.Error(t, transformDBs(test.cfg))
		checkBlocked()
	}
	require.NoError(t, os.WriteFile(plan, saved, 0600))
	raw, _ := integration.SupportedDBs(test.chaindata, checkCache)
	producer := raw["leveldb-fsh"]
	names := producer.Names()
	require.NotEmpty(t, names)
	db, err := producer.OpenDB(names[0])
	require.NoError(t, err)
	id, err := db.Get(integration.FlushIDKey)
	require.NoError(t, err)
	require.NotEmpty(t, id)
	require.NoError(t, errors.Join(db.Put(integration.FlushIDKey, []byte{flushable.DirtyPrefix, 1}), db.Close()))
	require.ErrorContains(t, transformDBs(test.cfg), "dirty state")
	checkBlocked()
	db, err = producer.OpenDB(names[0])
	require.NoError(t, err)
	require.NoError(t, errors.Join(db.Put(integration.FlushIDKey, id), db.Close()))
	require.True(t, test.requireFinishes())
}

func TestTransformFinalCleanup(t *testing.T) {
	for _, name := range []string{"fresh", "resumed"} {
		t.Run(name, func(t *testing.T) {
			test := newTransformTest(t, "ldb-1", nil)
			plan := integration.TransformPlan(test.chaindata)
			t.Cleanup(resetSteps)
			if name == "resumed" {
				failure := errors.New("stopped after publishing plan")
				renameDB = func(from, to string) error {
					if to == plan {
						return os.Rename(from, to)
					}
					return failure
				}
				require.ErrorIs(t, transformDBs(test.cfg), failure)
				resetSteps()
			}
			attempts := 0
			removeAll = func(path string) error {
				if path == integration.TransformDir(test.chaindata) {
					attempts++
					return errors.New("old databases are busy")
				}
				return os.RemoveAll(path)
			}
			require.NoError(t, transformDBs(test.cfg))
			require.Equal(t, 1, attempts)
			require.NoFileExists(t, plan)
			require.DirExists(t, originalsDir(test.chaindata))
			test.requireLayout(test.cfg.DBs.Routing)
			resetSteps()
			require.NoError(t, transformDBs(test.cfg))
			test.requireDone()
		})
	}
}

// Keep the real LevelDB lock so a leaked handle also prevents a reopen.
type metadataProducer struct {
	kvdb.FullDBProducer
	putErr, closeErr error
	opens, closes    int
	batchErr         error
	iteratorErr      error
	writes           int
}

type metadataStore struct {
	kvdb.Store
	owner *metadataProducer
}

func (p *metadataProducer) OpenDB(name string) (kvdb.Store, error) {
	p.opens++
	db, err := p.FullDBProducer.OpenDB(name)
	if err != nil {
		return nil, err
	}
	if p.iteratorErr != nil {
		db = &brokenDB{Store: db, records: 1, err: p.iteratorErr}
	}
	return &metadataStore{db, p}, nil
}

func (db *metadataStore) Put(key, value []byte) error {
	if db.owner.putErr != nil {
		return db.owner.putErr
	}
	return db.Store.Put(key, value)
}

type metadataBatch struct {
	kvdb.Batch
	owner *metadataProducer
}

func (db *metadataStore) NewBatch() kvdb.Batch {
	return &metadataBatch{db.Store.NewBatch(), db.owner}
}

func (batch *metadataBatch) Write() error {
	batch.owner.writes++
	if batch.owner.batchErr != nil {
		return batch.owner.batchErr
	}
	return batch.Batch.Write()
}

func (db *metadataStore) Close() error {
	db.owner.closes++
	return errors.Join(db.Store.Close(), db.owner.closeErr)
}

func newMetadataProducer(t *testing.T) *metadataProducer {
	dir := t.TempDir()
	integration.MakeDBDirs(dir)
	raw, _ := integration.SupportedDBs(dir, checkCache)
	return &metadataProducer{FullDBProducer: &integration.DummyScopedProducer{IterableDBProducer: raw["leveldb-fsh"]}}
}

func TestCopyDBTableClosesOnWriteFailure(t *testing.T) {
	old, next := newMetadataProducer(t), newMetadataProducer(t)
	db, err := old.FullDBProducer.OpenDB("main")
	require.NoError(t, err)
	require.NoError(t, errors.Join(db.Put([]byte("e1"), []byte("record")), db.Close()))
	next.batchErr = errors.New("batch failed")
	next.closeErr = errors.New("close failed")
	route := multidb.Route{Type: "leveldb-fsh", Name: "main", Table: "e"}
	err = copyDBTable(map[multidb.TypeName]kvdb.FullDBProducer{route.Type: old},
		map[multidb.TypeName]kvdb.FullDBProducer{route.Type: next},
		dbMigrationEntry{Req: "gossip/e", Old: route, New: route})
	require.ErrorIs(t, err, next.batchErr)
	require.ErrorIs(t, err, next.closeErr)
	require.Equal(t, 1, next.writes)
	for _, p := range []*metadataProducer{old, next} {
		require.Equal(t, 1, p.opens)
		require.Equal(t, 1, p.closes)
		db, err := p.FullDBProducer.OpenDB("main")
		require.NoError(t, err)
		require.NoError(t, db.Close())
	}
}

func TestWriteFlushIDClosesOnFailure(t *testing.T) {
	for _, step := range []string{"write", "close", "both"} {
		t.Run(step, func(t *testing.T) {
			p := newMetadataProducer(t)
			if step != "close" {
				p.putErr = errors.New("flush marker write failed")
			}
			if step != "write" {
				p.closeErr = errors.New("flush marker close failed")
			}
			locator := multidb.DBLocator{Type: "leveldb-fsh", Name: "main"}
			err := writeFlushID(map[multidb.TypeName]kvdb.FullDBProducer{locator.Type: p}, locator, []byte("flush"))
			if p.putErr != nil {
				require.ErrorIs(t, err, p.putErr)
			}
			if p.closeErr != nil {
				require.ErrorIs(t, err, p.closeErr)
			}
			require.Equal(t, 1, p.opens)
			require.Equal(t, 1, p.closes)
			db, err := p.FullDBProducer.OpenDB("main")
			require.NoError(t, err)
			marked, err := db.Has(integration.FlushIDKey)
			require.NoError(t, errors.Join(err, db.Close()))
			require.Equal(t, step == "close", marked)
		})
	}
}

func TestClearDirtyFlagsClosesOnWriteError(t *testing.T) {
	p := newMetadataProducer(t)
	db, err := p.FullDBProducer.OpenDB("main")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	p.putErr = errors.New("write failed")
	p.closeErr = errors.New("close failed")
	err = clearDirtyFlags([]byte("clean"), p)
	require.ErrorIs(t, err, p.putErr)
	require.ErrorIs(t, err, p.closeErr)
	require.Equal(t, 1, p.closes)
	db, err = p.FullDBProducer.OpenDB("main")
	require.NoError(t, err)
	require.NoError(t, db.Close())
}

func TestWriteMetadataStopsOnFailure(t *testing.T) {
	for _, step := range []string{"write", "close", "both"} {
		t.Run(step, func(t *testing.T) {
			p := newMetadataProducer(t)
			if step != "close" {
				p.putErr = errors.New("table list write failed")
			}
			if step != "write" {
				p.closeErr = errors.New("table list close failed")
			}
			route := multidb.Route{Type: "leveldb-fsh", Name: "main", Table: "e"}
			err := writeMetadata(map[multidb.TypeName]kvdb.FullDBProducer{route.Type: p},
				map[string]dbMigrationEntry{"gossip/e": {Req: "gossip/e", New: route}}, []byte("flush"))
			if p.putErr != nil {
				require.ErrorIs(t, err, p.putErr)
			}
			if p.closeErr != nil {
				require.ErrorIs(t, err, p.closeErr)
			}
			require.Equal(t, 1, p.opens)
			require.Equal(t, 1, p.closes)
			db, err := p.FullDBProducer.OpenDB("main")
			require.NoError(t, err)
			marked, err := db.Has(integration.FlushIDKey)
			require.NoError(t, errors.Join(err, db.Close()))
			require.False(t, marked)
		})
	}
}
