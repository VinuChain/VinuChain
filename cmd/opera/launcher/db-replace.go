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
)

const transformProbe = "transform-probe"

// transformPlan says which databases 'db transform' replaces. It is written when
// all copies are complete, and removed when they are in place. So without a plan,
// chaindata is complete, and with one, a new run finishes the work.
type transformPlan struct {
	Originals []multidb.DBLocator // to move out of chaindata
	Copies    []multidb.DBLocator // to move into chaindata
	Renames   []dbRename          // only get another name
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
			return fmt.Errorf("%s has databases from an interrupted 'db transform' of an earlier version. They can be the only copy. "+
				"Make a backup of the data directory first. If a database is missing or incomplete in chaindata, or the log of that run has \"Dropping old DB\", "+
				"move all databases from this folder into the same folders of chaindata, and replace those with the same name. "+
				"Otherwise no original was removed, and you can delete this folder. If you aren't sure, keep it", dir)
		}
	}
	return nil
}

// removeTransformDir removes the working folder, which must not have a plan.
func removeTransformDir(chaindataDir string) error {
	if err := integration.CheckTransformFinished(chaindataDir); err != nil {
		return err
	}
	dir := integration.TransformDir(chaindataDir)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "copies", "originals", "plan.tmp", transformProbe:
		default:
			return fmt.Errorf("%s isn't from 'db transform'. Move it to another place", filepath.Join(dir, entry.Name()))
		}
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
	if err != nil {
		left, leftErr := exists(from)
		moved, movedErr := exists(to)
		if left || !moved || leftErr != nil || movedErr != nil {
			return errors.Join(err, leftErr, movedErr)
		}
		log.Warn("A move was reported as failed, but it was done", "old", from, "new", to, "err", err)
	}
	return errors.Join(syncDir(filepath.Dir(to)), syncDir(filepath.Dir(from)))
}

// finishTransform replaces the databases of the plan. It does only the moves that
// an interrupted run didn't do, and changes nothing without a plan. It removes the
// originals when all new databases are in place and a node accepts them.
func finishTransform(chaindataDir string) error {
	if integration.CheckTransformFinished(chaindataDir) == nil {
		return nil
	}
	planFile := integration.TransformPlan(chaindataDir)
	err := replaceDBs(chaindataDir, planFile)
	if err == nil {
		// without the plan, the originals aren't needed
		err = errors.Join(removeAll(planFile), syncDir(filepath.Dir(planFile)))
	}
	if err != nil {
		return errors.Join(fmt.Errorf("failed to replace the databases: %w", err), integration.CheckTransformFinished(chaindataDir))
	}
	log.Info("Removing old DBs")
	if err := removeTransformDir(chaindataDir); err != nil {
		log.Warn("Failed to remove old DBs. They are no longer needed", "path", integration.TransformDir(chaindataDir), "err", err)
	}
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
	// moveOnce moves the database unless an earlier run did
	moveOnce := func(from, to string) error {
		if left, err := exists(from); err != nil {
			return err
		} else if left {
			log.Info("Moving DB", "old", from, "new", to)
			return moveDB(from, to)
		}
		if moved, err := exists(to); err != nil {
			return err
		} else if !moved {
			return fmt.Errorf("neither %s nor %s exists", from, to)
		}
		return nil
	}
	for _, db := range plan.Originals {
		to := dbPath(originalsDir(chaindataDir), db)
		if moved, err := exists(to); err != nil {
			return err
		} else if moved {
			continue // chaindata can have the new database with the same name
		}
		if err := moveOnce(dbPath(chaindataDir, db), to); err != nil {
			return err
		}
	}
	for _, db := range plan.Copies {
		if err := moveOnce(dbPath(copiesDir(chaindataDir), db), dbPath(chaindataDir, db)); err != nil {
			return err
		}
	}
	for _, db := range plan.Renames {
		if err := moveOnce(dbPath(chaindataDir, db.Old), dbPath(chaindataDir, db.New)); err != nil {
			return err
		}
	}
	_, err = integration.ReadFlushID(chaindataDir, checkCache)
	return err
}

// syncTree writes the files and folders in the folder to the disk.
func syncTree(dir string) error {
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
		return errors.Join(f.Sync(), f.Close())
	})
}

// syncDir writes the names in the folder to the disk. Windows can't do that.
func syncDir(dir string) error {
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
	return errors.Join(err, f.Sync(), f.Close())
}

func sortedDBs(dbs map[multidb.DBLocator]bool) []multidb.DBLocator {
	res := make([]multidb.DBLocator, 0, len(dbs))
	for db := range dbs {
		res = append(res, db)
	}
	sort.Slice(res, func(i, j int) bool { return dbPath("", res[i]) < dbPath("", res[j]) })
	return res
}
