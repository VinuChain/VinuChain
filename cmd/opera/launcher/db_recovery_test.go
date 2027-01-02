package launcher

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/integration"
)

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
