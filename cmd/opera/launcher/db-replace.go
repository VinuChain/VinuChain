package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"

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
	for _, db := range dbs {
		for _, dir := range []string{filepath.Join(chaindataDir, string(db.Type)), dbPath(chaindataDir, db)} {
			if found, err := exists(dir); err != nil {
				return err
			} else if !found {
				continue
			}
			file := filepath.Join(dir, transformProbe)
			if err := writeSynced(file, nil); err != nil {
				return err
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
		_ = os.Remove(filepath.Join(dir, transformProbe)) // from an interrupted run
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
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
	err := replaceDBs(chaindataDir, planFile)
	if err == nil {
		// without the plan, the originals aren't needed
		err = errors.Join(removeAll(planFile), syncDir(filepath.Dir(planFile)))
	}
	if err != nil {
		return errors.Join(fmt.Errorf("failed to replace the databases: %w", err), integration.CheckTransformFinished(chaindataDir))
	}
	// A successful removal must also leave the databases usable on restart.
	if err := integration.CheckTransformFinished(chaindataDir); err != nil {
		return err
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

// Listing the databases that happen to be present cannot detect a missing
// database. Check each destination and its entire table list against the plan.
func checkMovedTables(chaindataDir string, plan transformPlan) error {
	expected := make(map[multidb.DBLocator]map[string]string)
	for req, route := range plan.Tables {
		locator := dbLocatorOf(route)
		if expected[locator] == nil {
			expected[locator] = make(map[string]string)
		}
		expected[locator][req] = route.Table
	}
	raw, _ := integration.SupportedDBs(chaindataDir, checkCache)
	for locator, want := range expected {
		name := dbPath(chaindataDir, locator)
		info, err := os.Lstat(name)
		if err != nil {
			return err
		}
		if !info.IsDir() || raw[locator.Type] == nil {
			return fmt.Errorf("invalid database for planned tables: %s", name)
		}
		db, err := raw[locator.Type].OpenDB(locator.Name)
		if err != nil {
			return err
		}
		tables, err := multidb.ReadTablesList(db, integration.TablesKey)
		if err := errors.Join(err, db.Close()); err != nil {
			return fmt.Errorf("read tables of %s: %w", name, err)
		}
		for _, table := range tables {
			if prefix, ok := want[table.Req]; !ok || prefix != table.Table {
				return fmt.Errorf("unexpected table %q in %s", table.Req, name)
			}
			delete(want, table.Req)
		}
		if len(want) != 0 {
			return fmt.Errorf("missing planned tables in %s", name)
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
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	return errors.Join(err, syncFile(f), f.Close())
}

func sortedDBs(dbs map[multidb.DBLocator]bool) []multidb.DBLocator {
	res := make([]multidb.DBLocator, 0, len(dbs))
	for db := range dbs {
		res = append(res, db)
	}
	sort.Slice(res, func(i, j int) bool { return dbPath("", res[i]) < dbPath("", res[j]) })
	return res
}
