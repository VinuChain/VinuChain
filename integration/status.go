package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func genesisRecovery(dir string) string {
	return fmt.Sprintf("Preserve %s and its contents. To retry genesis, use --datadir with a new, empty datadir", dir)
}

// A marker cannot tell us which databases came from an interrupted genesis
// and which were restored afterwards. Even a dangling link must stop startup.
func checkGenesisMarker(dir string) error {
	marker := filepath.Join(dir, "unfinished")
	info, err := os.Lstat(marker)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot inspect genesis marker: %w. %s", err, genesisRecovery(dir))
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return fmt.Errorf("invalid genesis marker %s. %s", marker, genesisRecovery(dir))
	}
	return fmt.Errorf("found genesis marker %s. %s", marker, genesisRecovery(dir))
}

// FirstLaunchPending reports whether there is no chain state, for default
// directory selection and genesis preset checks. A marker alone holds no
// state, but MakeEngine still refuses to reuse a marked directory.
func FirstLaunchPending(chaindataDir string) bool {
	entries, err := os.ReadDir(chaindataDir)
	if err != nil {
		return os.IsNotExist(err)
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "unfinished":
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
				return false
			}
			continue
		case "leveldb-fsh", "leveldb-flg", "leveldb-drc", "pebble-fsh", "pebble-flg", "pebble-drc":
		default:
			return false
		}
		if !entry.IsDir() {
			return false
		}
		contents, err := os.ReadDir(filepath.Join(chaindataDir, entry.Name()))
		if err != nil || len(contents) != 0 {
			return false
		}
	}
	return true
}

func setGenesisProcessing(dir string) (os.FileInfo, error) {
	f, err := os.OpenFile(filepath.Join(dir, "unfinished"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	return info, errors.Join(err, f.Sync(), f.Close())
}

func setGenesisComplete(dir string, created os.FileInfo) error {
	marker := filepath.Join(dir, "unfinished")
	info, err := os.Lstat(marker)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != 0 || !os.SameFile(created, info) {
		return fmt.Errorf("genesis marker %s changed during startup", marker)
	}
	return os.Remove(marker)
}
