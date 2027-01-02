package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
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
// A bare marker is empty for default directory selection. On an inspection
// error, keep the new default so CheckChainData can report the error.
func FirstLaunchPending(chaindataDir string) bool {
	state, err := inspectChainData(chaindataDir)
	return err == nil && state.Empty
}

// ChainDataState is valid only after a successful inspection.
type ChainDataState struct {
	Empty bool
	// PathRoutes is true if a route names a store by a path.
	PathRoutes bool
	legacy     bool
}

// CheckChainData checks the selected directory and routes before opening
// databases. Maintenance commands can still repair an unmarked dirty store.
func CheckChainData(dir string, routing RoutingConfig) (ChainDataState, error) {
	if err := CheckGenesisMarker(dir); err != nil {
		return ChainDataState{}, err
	}
	state, err := inspectChainData(dir)
	if err != nil {
		return ChainDataState{}, fmt.Errorf("cannot inspect chain data: %w", err)
	}
	for req, route := range routing.Table {
		if _, ok := dbBackends[route.Type]; !ok {
			return ChainDataState{}, fmt.Errorf("unknown database backend %q for %q", route.Type, req)
		}
		// The default route derives the database name from the request.
		if (req == "" && route.Name == "") || validDBName(route.Name) {
			continue
		}
		if !isPathDBName(route.Name) {
			return ChainDataState{}, fmt.Errorf("invalid database name %q for %q: expected a single directory name", route.Name, req)
		}
		if state.Empty {
			return ChainDataState{}, fmt.Errorf("invalid database name %q for %q: it is a path, and a first start needs single "+
				"directory names, as %s holds no chain data. Nothing was changed. If this node already has data, "+
				"check --datadir and that its disks are mounted", route.Name, req, dir)
		}
		state.PathRoutes = true
	}
	// Compile the same routing templates used to open stores, without
	// opening any. All runtime expansions are checked by localDBProducer.
	if _, err := multidb.NewProducer(nil, routing.Table, TablesKey); err != nil {
		return ChainDataState{}, fmt.Errorf("invalid database routing: %w", err)
	}
	// A concurrent first start can create its marker during inspection.
	if err := CheckGenesisMarker(dir); err != nil {
		return ChainDataState{}, err
	}
	return state, nil
}

// Startup must distinguish an existing database from one it cannot inspect.
// An unreadable directory must never cause us to open or create stores.
func inspectChainData(chaindataDir string) (ChainDataState, error) {
	entries, err := os.ReadDir(chaindataDir)
	if os.IsNotExist(err) {
		if _, statErr := os.Lstat(chaindataDir); os.IsNotExist(statErr) {
			return ChainDataState{Empty: true}, nil
		}
	}
	if err != nil {
		return ChainDataState{}, err
	}
	state := ChainDataState{Empty: true}
	for _, entry := range entries {
		switch entry.Name() {
		case "unfinished":
			info, err := entry.Info()
			if err != nil {
				return ChainDataState{}, err
			}
			if !info.Mode().IsRegular() || info.Size() != 0 {
				state.Empty = false
			}
			continue
		case "gossip":
			// Even an empty legacy directory is outside the fresh skeleton.
			// Only a nonempty one needs migration.
			state.Empty = false
		default:
			if _, known := dbBackends[multidb.TypeName(entry.Name())]; !known {
				state.Empty = false
				continue
			}
		}
		// The backend follows directory links, so inspect the same target.
		contents, err := os.ReadDir(filepath.Join(chaindataDir, entry.Name()))
		if err != nil {
			return ChainDataState{}, err
		}
		if len(contents) != 0 {
			state.Empty = false
			if entry.Name() == "gossip" {
				state.legacy = true
			}
		}
	}
	return state, nil
}

// CheckListableChainData is CheckChainData for commands that must see every
// store. Stores on a path aren't listed.
func CheckListableChainData(dir string, routing RoutingConfig) error {
	state, err := CheckChainData(dir, routing)
	if err != nil {
		return err
	}
	if state.PathRoutes {
		return errors.New("invalid database name: this command needs a single directory name for every route, " +
			"as it can't list a store on a path. Nothing was changed")
	}
	return nil
}

func requireEmptyForGenesis(dir string) error {
	state, err := inspectChainData(dir)
	if err != nil {
		return fmt.Errorf("cannot inspect chain data: %w", err)
	}
	if !state.Empty {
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
	return createGenesisMarker(dir)
}

func createGenesisMarker(dir string) (*os.File, error) {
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
