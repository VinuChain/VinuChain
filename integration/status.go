package integration

import (
	"os"
	"path"
)

// lostAndFound is the folder that ext file systems create at the top of a volume.
// It can be in chaindata, and never belongs to the node.
const lostAndFound = "lost+found"

func isInterrupted(chaindataDir string) bool {
	_, err := os.Stat(path.Join(chaindataDir, "unfinished"))
	return err == nil
}

// FirstLaunchPending reports whether the next MakeEngine call will apply a
// genesis to chaindataDir: the directory is empty, or holds only the remains
// of an interrupted genesis processing (which get dropped and re-applied).
// A lost+found folder doesn't count.
func FirstLaunchPending(chaindataDir string) bool {
	return isInterrupted(chaindataDir) || isEmpty(chaindataDir) || isEmptyDBSkeleton(chaindataDir)
}

// isEmptyDBSkeleton recognizes a MakeEngine crash between creating its database
// directories and writing the unfinished marker. It also recognizes a directory
// with only a lost+found folder.
func isEmptyDBSkeleton(chaindataDir string) bool {
	entries, err := os.ReadDir(chaindataDir)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, entry := range entries {
		switch entry.Name() {
		case lostAndFound:
			continue
		case "leveldb-fsh", "leveldb-flg", "leveldb-drc", "pebble-fsh", "pebble-flg", "pebble-drc":
		default:
			return false
		}
		contents, err := os.ReadDir(path.Join(chaindataDir, entry.Name()))
		if err != nil || !entry.IsDir() || len(contents) != 0 {
			return false
		}
	}
	return true
}

func setGenesisProcessing(chaindataDir string) {
	f, _ := os.Create(path.Join(chaindataDir, "unfinished"))
	if f != nil {
		_ = f.Close()
	}
}

func setGenesisComplete(chaindataDir string) {
	_ = os.Remove(path.Join(chaindataDir, "unfinished"))
}
