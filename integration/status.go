package integration

import (
	"errors"
	"os"
	"path"
)

func isInterrupted(chaindataDir string) bool {
	_, err := os.Stat(path.Join(chaindataDir, "unfinished"))
	return err == nil
}

// FirstLaunchPending reports whether the next MakeEngine call will apply a
// genesis to chaindataDir: the directory is empty, or holds only the remains
// of an interrupted genesis processing (which get dropped and re-applied).
func FirstLaunchPending(chaindataDir string) bool {
	return isInterrupted(chaindataDir) || isEmpty(chaindataDir) || isEmptyDBSkeleton(chaindataDir)
}

func isDBDirectory(entry os.DirEntry) bool {
	switch entry.Name() {
	case "leveldb-fsh", "leveldb-flg", "leveldb-drc", "pebble-fsh", "pebble-flg", "pebble-drc":
		return entry.IsDir()
	}
	return false
}

// isEmptyDBSkeleton recognizes a MakeEngine crash between creating its database
// directories and writing the unfinished marker.
func isEmptyDBSkeleton(chaindataDir string) bool {
	entries, err := os.ReadDir(chaindataDir)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, entry := range entries {
		if entry.Name() == chaindataLock {
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
				return false
			}
			continue
		}
		if !isDBDirectory(entry) {
			return false
		}
		contents, err := os.ReadDir(path.Join(chaindataDir, entry.Name()))
		if err != nil || len(contents) != 0 {
			return false
		}
	}
	return true
}

func setGenesisProcessing(chaindataDir string) error {
	f, err := os.OpenFile(path.Join(chaindataDir, "unfinished"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func setGenesisComplete(chaindataDir string) error {
	return os.Remove(path.Join(chaindataDir, "unfinished"))
}
