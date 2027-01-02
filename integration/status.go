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

// CheckGenesisMarker refuses startup and maintenance in a marked chaindata
// directory. The marker cannot distinguish an interrupted genesis from a
// later restore. Even a dangling link must stop the command.
func CheckGenesisMarker(dir string) error {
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

// FirstLaunchPending reports whether the directory holds no chain state.
// A bare marker is empty for default directory selection. Commands still
// have to call CheckGenesisMarker before using the selected directory.
func FirstLaunchPending(chaindataDir string) bool {
	state, err := inspectChainData(chaindataDir)
	return err == nil && state.empty
}

type chainDataState struct {
	empty  bool
	legacy bool
}

// Startup must distinguish an existing database from one it cannot inspect.
// An unreadable directory must never cause us to open or create stores.
func inspectChainData(chaindataDir string) (chainDataState, error) {
	entries, err := os.ReadDir(chaindataDir)
	if os.IsNotExist(err) {
		return chainDataState{empty: true}, nil
	}
	if err != nil {
		return chainDataState{}, err
	}
	state := chainDataState{empty: true}
	for _, entry := range entries {
		switch entry.Name() {
		case "unfinished":
			info, err := entry.Info()
			if err != nil {
				return chainDataState{}, err
			}
			if !info.Mode().IsRegular() || info.Size() != 0 {
				state.empty = false
			}
			continue
		case "gossip":
			// Even an empty legacy directory is outside the fresh skeleton.
			// Only a nonempty one needs migration.
			state.empty = false
		case "leveldb-fsh", "leveldb-flg", "leveldb-drc", "pebble-fsh", "pebble-flg", "pebble-drc":
			if !entry.IsDir() {
				state.empty = false
				continue
			}
		default:
			state.empty = false
			continue
		}
		contents, err := os.ReadDir(filepath.Join(chaindataDir, entry.Name()))
		if err != nil {
			return chainDataState{}, err
		}
		if len(contents) != 0 {
			state.empty = false
			if entry.Name() == "gossip" {
				state.legacy = true
			}
		}
	}
	return state, nil
}

func requireEmptyForGenesis(dir string) error {
	state, err := inspectChainData(dir)
	if err != nil {
		return fmt.Errorf("cannot inspect chain data: %w", err)
	}
	if !state.empty {
		return fmt.Errorf("chain data changed before genesis in %s. Another node may be running or another start may have finished. "+
			"Once all nodes are stopped, verify the data and try starting without --genesis only if there is no unfinished marker", dir)
	}
	return nil
}

func setGenesisProcessing(dir string) (*os.File, error) {
	// Avoid putting a temporary marker over an already completed start.
	if err := requireEmptyForGenesis(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "unfinished"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	// Another start could have finished after our first empty-directory
	// check but before this exclusive create. Never apply genesis twice.
	if err := requireEmptyForGenesis(dir); err != nil {
		return nil, errors.Join(err, setGenesisComplete(dir, f))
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
