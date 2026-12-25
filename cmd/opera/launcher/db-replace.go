package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/ethereum/go-ethereum/log"

	"github.com/Fantom-foundation/go-opera/integration"
)

var renameDB = os.Rename // tests replace it

func dbPath(dir string, db multidb.DBLocator) string {
	return path.Join(dir, string(db.Type), db.Name)
}

// copiesDir is where 'db transform' writes the new databases.
func copiesDir(chaindataDir string) string {
	return path.Join(integration.TransformDir(chaindataDir), "copies")
}

// checkOldTransformDir returns an error if an interrupted 'db transform' of an
// earlier version left databases in its folder.
func checkOldTransformDir(dir string) error {
	for _, pattern := range []string{"leveldb-*", "pebble-*"} {
		dbs, err := filepath.Glob(filepath.Join(dir, pattern, "*"))
		if err != nil {
			return err
		}
		if len(dbs) != 0 {
			return fmt.Errorf("%s has databases from an interrupted 'db transform'. They can be the only copy. "+
				"Make a backup of the data directory, and check whether chaindata still has these databases. Move back the ones that it doesn't have, and then remove the folder", dir)
		}
	}
	return nil
}

// syncFiles writes the content of all files in the folder to the disk.
func syncFiles(dir string) error {
	return filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		return errors.Join(f.Sync(), f.Close())
	})
}

func sortedPaths(dbs map[multidb.DBLocator]bool) []multidb.DBLocator {
	res := make([]multidb.DBLocator, 0, len(dbs))
	for db := range dbs {
		res = append(res, db)
	}
	sort.Slice(res, func(i, j int) bool { return dbPath("", res[i]) < dbPath("", res[j]) })
	return res
}

type dbMove struct{ from, to string }

// replaceDBs moves the original databases out of chaindata and the copies in.
// It removes the originals only after that. If a move fails, it moves all
// databases back.
func replaceDBs(chaindataDir string, originals, copies map[multidb.DBLocator]bool) error {
	originalsDir := integration.TransformOriginalsDir(chaindataDir)
	if err := checkTargets(chaindataDir, originals, copies); err != nil {
		return err
	}

	// If this is interrupted, the file says how to undo it
	steps := []string{"To get the databases from before it, make a backup of " + chaindataDir + ", and then do these steps in this order:"}
	var moves []dbMove
	for _, db := range sortedPaths(originals) {
		move := dbMove{dbPath(chaindataDir, db), dbPath(originalsDir, db)}
		moves = append(moves, move)
		steps = append(steps, fmt.Sprintf("- If %s exists, replace %s with it.", move.to, move.from))
	}
	for _, db := range sortedPaths(copies) {
		move := dbMove{dbPath(copiesDir(chaindataDir), db), dbPath(chaindataDir, db)}
		moves = append(moves, move)
		if !originals[db] {
			steps = append(steps, fmt.Sprintf("- If %s exists, delete it.", move.to))
		}
	}
	steps = append(steps, "- Delete "+integration.TransformDir(chaindataDir)+".")
	// the last move tells that all databases are replaced
	replacedDir := path.Join(integration.TransformDir(chaindataDir), "replaced")
	moves = append(moves, dbMove{originalsDir, replacedDir})

	for _, db := range sortedPaths(originals) {
		if err := os.MkdirAll(path.Dir(dbPath(originalsDir, db)), 0700); err != nil {
			return errors.Join(err, os.RemoveAll(originalsDir))
		}
	}
	if err := writeSynced(integration.TransformRecoveryFile(chaindataDir), strings.Join(steps, "\n")+"\n"); err != nil {
		return errors.Join(err, os.RemoveAll(originalsDir))
	}

	for i, move := range moves {
		log.Info("Moving DB", "old", move.from, "new", move.to)
		err := renameDB(move.from, move.to)
		if err == nil {
			continue
		}
		for i--; i >= 0; i-- {
			if undoErr := renameDB(moves[i].to, moves[i].from); undoErr != nil {
				return errors.Join(err, undoErr, integration.CheckTransformFinished(chaindataDir))
			}
		}
		// all originals are back, so this folder has none
		return errors.Join(err, os.RemoveAll(originalsDir))
	}

	log.Info("Removing old DBs", "path", replacedDir)
	if err := os.RemoveAll(replacedDir); err != nil {
		log.Warn("Failed to remove old DBs. They are no longer needed", "path", replacedDir, "err", err)
	}
	return nil
}

// checkTargets returns an error if a copy would replace a folder that isn't one
// of the originals.
func checkTargets(chaindataDir string, originals, copies map[multidb.DBLocator]bool) error {
	for db := range copies {
		if originals[db] {
			continue
		}
		target := dbPath(chaindataDir, db)
		if _, err := os.Lstat(target); err == nil {
			return fmt.Errorf("%s exists already, but isn't one of the databases to transform", target)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// checkMovable returns an error if databases of these types can't be moved
// between chaindata and the working folder.
func checkMovable(chaindataDir string, types map[multidb.TypeName]bool) error {
	probe := path.Join(integration.TransformDir(chaindataDir), "probe")
	if err := os.Mkdir(probe, 0700); err != nil {
		return err
	}
	defer func() { _ = os.Remove(probe) }()
	for typ := range types {
		dir := path.Join(chaindataDir, string(typ))
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		moved := path.Join(dir, "transform-probe")
		if err := os.Rename(probe, moved); err != nil {
			return fmt.Errorf("databases can't be moved to %s. It must be on the same filesystem as %s: %w", dir, chaindataDir, err)
		}
		if err := os.Rename(moved, probe); err != nil {
			return errors.Join(err, os.Remove(moved))
		}
	}
	return nil
}

func writeSynced(name, text string) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Sync(), f.Close())
}
