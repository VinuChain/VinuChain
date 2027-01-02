package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/syndtr/goleveldb/leveldb/opt"

	"github.com/Fantom-foundation/go-opera/integration"
)

// tests replace these
var (
	renameDB  = os.Rename
	removeAll = os.RemoveAll
	syncTree  = syncTransformTree
	syncDir   = syncTransformDir
	syncFile  = (*os.File).Sync
)

const transformProbe = "transform-probe"

// transformPlan says which databases 'db transform' replaces. It is written when
// all copies are complete, and removed when they are in place. So without a plan,
// chaindata is complete, and with one, a new run finishes the work.
type transformPlan struct {
	Originals []multidb.DBLocator      // to move out of chaindata
	Copies    []multidb.DBLocator      // to move into chaindata
	Renames   []dbRename               // only get another name
	Tables    map[string]multidb.Route // expected in the moved databases
}

type dbRename struct{ Old, New multidb.DBLocator }

func dbPath(dir string, db multidb.DBLocator) string {
	return filepath.Join(dir, string(db.Type), db.Name)
}

// copiesDir is where 'db transform' writes the new databases.
func copiesDir(chaindataDir string) string {
	return filepath.Join(integration.TransformDir(chaindataDir), "copies")
}

// originalsDir is where 'db transform' moves the databases that it replaces.
func originalsDir(chaindataDir string) string {
	return filepath.Join(integration.TransformDir(chaindataDir), "originals")
}

func exists(name string) (bool, error) {
	if _, err := os.Lstat(name); os.IsNotExist(err) {
		return false, nil
	} else {
		return err == nil, err
	}
}

// checkOldTransformDir returns an error if an interrupted 'db transform' of an
// earlier version left databases in its folder.
func checkOldTransformDir(dataDir string) error {
	dir := filepath.Join(dataDir, "tmp")
	for _, typ := range []string{"leveldb-fsh", "leveldb-flg", "leveldb-drc", "pebble-fsh", "pebble-flg", "pebble-drc"} {
		entries, err := os.ReadDir(filepath.Join(dir, typ))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("%s has databases from an interrupted 'db transform' of an earlier version. "+
				"Keep both chaindata and tmp. Stop the node and back up the entire data directory. "+
				"Either folder can contain the only copy of a database, and a copy in tmp may be incomplete. "+
				"Do not move, overwrite or delete files based on the log alone. "+
				"Restore a verified backup in a separate data directory or ask a maintainer to check both copies", dir)
		}
	}
	return nil
}

// removeTransformDir removes the working folder, which must not have a plan.
func removeTransformDir(chaindataDir string) error {
	if err := integration.CheckTransformLeftover(chaindataDir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	dir := integration.TransformDir(chaindataDir)
	// A previous run may have unlinked the plan but failed to persist that
	// change. Do not remove its backups until the absence is durable.
	if err := syncDir(dir); err != nil {
		return err
	}
	return removeAll(dir)
}

// checkMovable returns an error if one of these databases or folders can't be
// moved, because it is on another filesystem than chaindata.
func checkMovable(chaindataDir string, dbs []multidb.DBLocator) error {
	probe := filepath.Join(integration.TransformDir(chaindataDir), transformProbe)
	if found, err := exists(probe); err != nil {
		return err
	} else if found {
		return fmt.Errorf("unexpected move probe at %s. Preserve it and check its contents", probe)
	}
	for _, db := range dbs {
		for _, dir := range []string{filepath.Join(chaindataDir, string(db.Type)), dbPath(chaindataDir, db)} {
			if found, err := exists(dir); err != nil {
				return err
			} else if !found {
				continue
			}
			file := filepath.Join(dir, transformProbe)
			if err := writeSynced(file, nil); err != nil {
				return fmt.Errorf("cannot create move probe %s. Check for an existing entry before retrying: %w", file, err)
			}
			if err := os.Rename(file, probe); err != nil {
				return errors.Join(fmt.Errorf("databases can't be moved from %s. It must be on the same filesystem as %s: %w", dir, chaindataDir, err), os.Remove(file))
			}
			if err := os.Remove(probe); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkLinks returns an error if a database is only a link. A node and
// 'db transform' don't find those when they list the databases.
func checkLinks(chaindataDir string, types []multidb.TypeName) error {
	for _, typ := range types {
		dir := filepath.Join(chaindataDir, string(typ))
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Name() == transformProbe {
				return fmt.Errorf("unexpected move probe at %s. Preserve it and check its contents", filepath.Join(dir, entry.Name()))
			}
			if entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
				return fmt.Errorf("%s is a link. Replace it with the database itself", filepath.Join(dir, entry.Name()))
			}
		}
	}
	return nil
}

// checkSpace returns an error if there isn't enough space for copies of these
// databases.
func checkSpace(chaindataDir string, dbs []multidb.DBLocator) error {
	size := uint64(0)
	for _, db := range dbs {
		if err := filepath.WalkDir(dbPath(chaindataDir, db), func(_ string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err == nil && info.Mode().IsRegular() {
				size += uint64(info.Size())
			}
			return err
		}); err != nil {
			return err
		}
	}
	free, err := freeDiskSpace(chaindataDir)
	if err != nil {
		return fmt.Errorf("failed to read the free disk space: %w", err)
	}
	if need := size + size/10; free < need { // the copies can be a bit larger
		return fmt.Errorf("the copies need %d MiB of free disk space, but there are only %d MiB", need/opt.MiB, free/opt.MiB)
	}
	return nil
}

var freeDiskSpace = integration.FreeDiskSpace // tests replace it

func writePlan(chaindataDir string, plan transformPlan) error {
	// Persist the parent directories for all moves before publishing the plan.
	for _, db := range plan.Originals {
		if err := os.MkdirAll(filepath.Dir(dbPath(originalsDir(chaindataDir), db)), 0700); err != nil {
			return err
		}
	}
	text, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	dir := integration.TransformDir(chaindataDir)
	tmp := filepath.Join(dir, "plan.tmp")
	if err := writeSynced(tmp, text); err != nil {
		return err
	}
	if err := syncTree(dir); err != nil {
		return err
	}
	if err := syncDir(chaindataDir); err != nil {
		return err
	}
	return moveDB(tmp, integration.TransformPlan(chaindataDir))
}

// moveDB moves a file or a folder to a name that isn't in use. A network
// filesystem can report an error for a move that it has done.
func moveDB(from, to string) error {
	if found, err := exists(to); err != nil {
		return err
	} else if found {
		return fmt.Errorf("%s exists already", to)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	err := renameDB(from, to)
	left, leftErr := exists(from)
	moved, movedErr := exists(to)
	if left || !moved || leftErr != nil || movedErr != nil {
		return errors.Join(fmt.Errorf("could not verify move from %s to %s", from, to), err, leftErr, movedErr)
	}
	if err != nil {
		log.Warn("A move was reported as failed, but it was done", "old", from, "new", to, "err", err)
	}
	return syncMove(from, to)
}

// A rename can be visible even when its directory sync failed or never ran.
// Persist the new name first, then the removal of the old one.
func syncMove(from, to string) error {
	src, dst := filepath.Dir(from), filepath.Dir(to)
	if err := syncDir(dst); err != nil || src == dst {
		return err
	}
	return syncDir(src)
}

// finishTransform replaces the databases of the plan. It does only the moves that
// an interrupted run didn't do. It removes the originals only after the moves,
// table lists and flush markers have been checked.
func finishTransform(chaindataDir string) error {
	planFile := integration.TransformPlan(chaindataDir)
	if err := replaceDBs(chaindataDir, planFile); err != nil {
		return errors.Join(fmt.Errorf("failed to replace the databases: %w", err), integration.CheckTransformFinished(chaindataDir))
	}
	// A removed plan no longer stops startup, even if its directory sync
	// failed. Retain the backups and make the correct retry explicit.
	err := errors.Join(removeAll(planFile), syncDir(filepath.Dir(planFile)))
	if pending := integration.CheckTransformFinished(chaindataDir); pending != nil {
		return errors.Join(err, pending)
	}
	if err != nil {
		return fmt.Errorf("the new layout is in place, but plan removal could not be confirmed. "+
			"Rerun the same 'opera db transform' command with the same --db.preset before starting the node: %w", err)
	}
	log.Info("Removing old DBs")
	if err := removeTransformDir(chaindataDir); err != nil {
		log.Warn("Failed to remove old DBs. They are no longer needed", "path", integration.TransformDir(chaindataDir), "err", err)
	}
	log.Info("DB transformation is complete")
	return nil
}

func replaceDBs(chaindataDir, planFile string) error {
	text, err := os.ReadFile(planFile)
	if err != nil {
		return err
	}
	var plan transformPlan
	if err := json.Unmarshal(text, &plan); err != nil {
		return err
	}
	if len(plan.Tables) == 0 {
		return errors.New("transform plan has no table list")
	}
	// On a retry even the rename that published the plan may still need
	// its directory sync. The plan must survive before any database moves.
	if err := syncDir(filepath.Dir(planFile)); err != nil {
		return err
	}
	if err := checkTransformInventory(chaindataDir, plan); err != nil {
		return fmt.Errorf("cannot verify transform plan: %w", err)
	}
	moveOnce := func(from, to string, reused bool) error {
		left, err := exists(from)
		if err != nil {
			return err
		}
		moved, err := exists(to)
		if err != nil {
			return err
		}
		switch {
		case moved && left && !reused:
			return fmt.Errorf("both %s and %s exist", from, to)
		case moved:
			return syncMove(from, to)
		case !left:
			return fmt.Errorf("neither %s nor %s exists", from, to)
		}
		log.Info("Moving DB", "old", from, "new", to)
		return moveDB(from, to)
	}
	// An original may have been replaced at the same path. The copy move
	// must then have completed too, and its tables are checked below.
	reused := make(map[multidb.DBLocator]bool, len(plan.Copies))
	for _, db := range plan.Copies {
		reused[db] = true
	}
	for _, db := range plan.Originals {
		if err := moveOnce(dbPath(chaindataDir, db), dbPath(originalsDir(chaindataDir), db), reused[db]); err != nil {
			return err
		}
	}
	for _, db := range plan.Copies {
		if err := moveOnce(dbPath(copiesDir(chaindataDir), db), dbPath(chaindataDir, db), false); err != nil {
			return err
		}
	}
	for _, db := range plan.Renames {
		if err := moveOnce(dbPath(chaindataDir, db.Old), dbPath(chaindataDir, db.New), false); err != nil {
			return err
		}
	}
	if err := checkMovedTables(chaindataDir, plan); err != nil {
		return err
	}
	_, err = integration.ReadFlushID(chaindataDir, checkCache)
	return err
}

// A damaged plan can still be valid JSON. Before moving anything, account for
// every source table exactly once, including those already in backups. A
// destination check alone cannot detect an unrelated database in Originals.
func checkTransformInventory(dir string, plan transformPlan) error {
	live, types := integration.SupportedDBs(dir, checkCache)
	backups, _ := integration.SupportedDBs(originalsDir(dir), checkCache)
	originals := make(map[multidb.DBLocator]bool)
	copies := make(map[multidb.DBLocator]bool)
	add := func(set map[multidb.DBLocator]bool, db multidb.DBLocator) error {
		if set[db] || live[db.Type] == nil || !filepath.IsLocal(db.Name) || filepath.Base(db.Name) != db.Name || db.Name == "." {
			return fmt.Errorf("invalid or duplicate database %q/%q", db.Type, db.Name)
		}
		set[db] = true
		return nil
	}
	for _, db := range plan.Originals {
		if err := add(originals, db); err != nil {
			return err
		}
	}
	for _, db := range plan.Copies {
		if err := add(copies, db); err != nil {
			return err
		}
	}
	if err := checkStagedDBs(originalsDir(dir), originals, live); err != nil {
		return err
	}
	if err := checkStagedDBs(copiesDir(dir), copies, live); err != nil {
		return err
	}
	// A rename must be separate from both the copy moves and other renames.
	destinations := maps.Clone(copies)
	used := maps.Clone(originals)
	maps.Copy(used, copies)
	for _, change := range plan.Renames {
		if err := add(used, change.Old); err != nil {
			return err
		}
		if err := add(used, change.New); err != nil {
			return err
		}
		if !interchangeableType(change.Old.Type, change.New.Type, types) {
			return fmt.Errorf("incompatible rename from %s to %s", change.Old.Type, change.New.Type)
		}
		destinations[change.New] = true
	}
	for _, route := range plan.Tables {
		delete(destinations, dbLocatorOf(route))
	}
	if len(destinations) != 0 {
		return errors.New("transform plan has a destination without tables")
	}
	remaining := maps.Clone(plan.Tables)
	stillOriginal := maps.Clone(originals)
	for _, db := range plan.Originals {
		root, raw := dir, live
		if moved, err := exists(dbPath(originalsDir(dir), db)); err != nil {
			return err
		} else if moved {
			root, raw = originalsDir(dir), backups
			delete(stillOriginal, db)
			if !copies[db] {
				if found, err := exists(dbPath(dir, db)); err != nil {
					return err
				} else if found {
					return fmt.Errorf("both %s and %s exist", dbPath(dir, db), dbPath(root, db))
				}
			}
		}
		tables, err := readTransformTables(root, db, raw)
		if err != nil {
			return err
		}
		for _, table := range tables {
			route, ok := remaining[table.Req]
			if !ok || !copies[dbLocatorOf(route)] {
				return fmt.Errorf("no matching copy for table %q in %s", table.Req, dbPath(root, db))
			}
			delete(remaining, table.Req)
		}
	}
	for _, change := range plan.Renames {
		db := change.Old
		if moved, err := exists(dbPath(dir, change.New)); err != nil {
			return err
		} else if moved {
			if found, err := exists(dbPath(dir, change.Old)); err != nil {
				return err
			} else if found {
				return fmt.Errorf("both %s and %s exist", dbPath(dir, change.Old), dbPath(dir, change.New))
			}
			db = change.New
		}
		tables, err := readTransformTables(dir, db, live)
		if err != nil {
			return err
		}
		for _, table := range tables {
			route, ok := remaining[table.Req]
			if !ok || dbLocatorOf(route) != change.New || route.Table != table.Table {
				return fmt.Errorf("unexpected renamed table %q in %s", table.Req, dbPath(dir, db))
			}
			delete(remaining, table.Req)
		}
	}
	if len(remaining) != 0 {
		return errors.New("transform plan has tables without a source")
	}
	// Every copy must be accounted for before the first move. A live
	// database at a reused path is still the original until it is backed up.
	staged, _ := integration.SupportedDBs(copiesDir(dir), checkCache)
	expected := plan.expectedTables()
	for _, db := range plan.Copies {
		root, raw := copiesDir(dir), staged
		pending, err := exists(dbPath(root, db))
		if err != nil {
			return err
		}
		installed, err := exists(dbPath(dir, db))
		if err != nil {
			return err
		}
		if installed && !stillOriginal[db] {
			if pending {
				return fmt.Errorf("both %s and %s exist", dbPath(root, db), dbPath(dir, db))
			}
			root, raw = dir, live
		} else if !pending {
			return fmt.Errorf("missing copy at %s", dbPath(root, db))
		}
		if err := checkTransformTables(root, db, raw, expected[db]); err != nil {
			return err
		}
	}
	return nil
}

// All staging entries will be deleted after verification. An unlisted
// backup or copy can be the only remaining copy of a database.
func checkStagedDBs(root string, planned map[multidb.DBLocator]bool, types map[multidb.TypeName]kvdb.IterableDBProducer) error {
	info, err := os.Lstat(root)
	if os.IsNotExist(err) && len(planned) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected a real directory at %s", root)
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range dirs {
		typ := multidb.TypeName(entry.Name())
		name := filepath.Join(root, entry.Name())
		if !entry.IsDir() || types[typ] == nil {
			return fmt.Errorf("unexpected working directory entry %s", name)
		}
		dbs, err := os.ReadDir(name)
		if err != nil {
			return err
		}
		for _, db := range dbs {
			if !db.IsDir() || !planned[multidb.DBLocator{Type: typ, Name: db.Name()}] {
				return fmt.Errorf("unplanned database or file %s", filepath.Join(name, db.Name()))
			}
		}
	}
	return nil
}

func readTransformTables(dir string, db multidb.DBLocator, raw map[multidb.TypeName]kvdb.IterableDBProducer) ([]multidb.TableRecord, error) {
	name := dbPath(dir, db)
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || raw[db.Type] == nil {
		return nil, fmt.Errorf("invalid database for planned tables: %s", name)
	}
	store, err := raw[db.Type].OpenDB(db.Name)
	if err != nil {
		return nil, err
	}
	tables, err := multidb.ReadTablesList(store, integration.TablesKey)
	if err := errors.Join(err, store.Close()); err != nil {
		return nil, fmt.Errorf("read tables of %s: %w", name, err)
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("missing table list in %s", name)
	}
	return tables, nil
}

func (plan transformPlan) expectedTables() map[multidb.DBLocator]map[string]string {
	expected := make(map[multidb.DBLocator]map[string]string)
	for req, route := range plan.Tables {
		locator := dbLocatorOf(route)
		if expected[locator] == nil {
			expected[locator] = make(map[string]string)
		}
		expected[locator][req] = route.Table
	}
	return expected
}

// Consume one expected list so duplicates, omissions and extra tables all fail.
func checkTransformTables(root string, db multidb.DBLocator, raw map[multidb.TypeName]kvdb.IterableDBProducer, want map[string]string) error {
	tables, err := readTransformTables(root, db, raw)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if prefix, ok := want[table.Req]; !ok || prefix != table.Table {
			return fmt.Errorf("unexpected table %q in %s", table.Req, dbPath(root, db))
		}
		delete(want, table.Req)
	}
	if len(want) != 0 {
		return fmt.Errorf("missing planned tables in %s", dbPath(root, db))
	}
	return nil
}

// Check the destinations again after the moves, before retiring backups.
func checkMovedTables(chaindataDir string, plan transformPlan) error {
	raw, _ := integration.SupportedDBs(chaindataDir, checkCache)
	for locator, want := range plan.expectedTables() {
		if err := checkTransformTables(chaindataDir, locator, raw, want); err != nil {
			return err
		}
	}
	return nil
}

// syncTransformTree writes the files and folders in the folder to the disk.
func syncTransformTree(dir string) error {
	return filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return syncDir(name)
		}
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		return errors.Join(syncFile(f), f.Close())
	})
}

// syncTransformDir writes the names in the folder to the disk. Windows can't do that.
func syncTransformDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func writeSynced(name string, text []byte) error {
	// A probe can be inside an original database. Never follow or replace
	// an existing entry, even if it looks like an earlier probe.
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	if err := errors.Join(err, syncFile(f), f.Close()); err != nil {
		return errors.Join(err, os.Remove(name))
	}
	return nil
}

func sortedDBs(dbs map[multidb.DBLocator]bool) []multidb.DBLocator {
	res := make([]multidb.DBLocator, 0, len(dbs))
	for db := range dbs {
		res = append(res, db)
	}
	sort.Slice(res, func(i, j int) bool { return dbPath("", res[i]) < dbPath("", res[j]) })
	return res
}
