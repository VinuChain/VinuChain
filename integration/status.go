package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func genesisRecovery(dir string) string {
	return fmt.Sprintf("Make sure no other node is using this directory. Preserve %s and its contents. "+
		"Do not delete the marker or start an older version on this directory. "+
		"Back up the original datadir, including the keystore and validator keys. "+
		"To retry genesis or restore a snapshot, use --datadir with a new, empty datadir", dir)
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
	empty, err := inspectChainData(chaindataDir)
	return err == nil && empty
}

// Startup must distinguish an existing database from one it cannot inspect.
// An unreadable directory must never cause us to open or create stores.
func inspectChainData(chaindataDir string) (bool, error) {
	entries, err := os.ReadDir(chaindataDir)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	empty := true
	for _, entry := range entries {
		switch entry.Name() {
		case "unfinished":
			info, err := entry.Info()
			if err != nil {
				return false, err
			}
			if !info.Mode().IsRegular() || info.Size() != 0 {
				empty = false
			}
			continue
		case "leveldb-fsh", "leveldb-flg", "leveldb-drc", "pebble-fsh", "pebble-flg", "pebble-drc":
		default:
			empty = false
			continue
		}
		if !entry.IsDir() {
			empty = false
			continue
		}
		contents, err := os.ReadDir(filepath.Join(chaindataDir, entry.Name()))
		if err != nil {
			return false, err
		}
		if len(contents) != 0 {
			empty = false
		}
	}
	return empty, nil
}

func setGenesisProcessing(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "unfinished"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	// Another start could have finished after our first empty-directory
	// check but before this exclusive create. Never apply genesis twice.
	empty, err := inspectChainData(dir)
	if err != nil || !empty {
		return nil, errors.Join(fmt.Errorf("chain data changed before genesis in %s", dir), err, setGenesisComplete(dir, f))
	}
	if err := verifyGenesisMarker(f.Name(), f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// Holding the original handle until the identity check prevents an unlinked
// marker's file ID from being reused for a replacement.
func verifyGenesisMarker(marker string, created *os.File) error {
	original, err := created.Stat()
	if err != nil {
		return err
	}
	info, err := os.Lstat(marker)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != 0 || !os.SameFile(original, info) {
		return fmt.Errorf("genesis marker %s changed during startup", marker)
	}
	return nil
}

func setGenesisComplete(dir string, created *os.File) error {
	marker := filepath.Join(dir, "unfinished")
	// Windows can deny removal while our handle is open.
	if err := errors.Join(verifyGenesisMarker(marker, created), created.Close()); err != nil {
		return err
	}
	return os.Remove(marker)
}
