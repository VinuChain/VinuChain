package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/ethereum/go-ethereum/log"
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
	// PathRoutes lists the routes that name a store which the backends don't list.
	PathRoutes []string
	// Links lists the symbolic links among the stores. They aren't listed either.
	Links  []string
	legacy bool
	data   bool // a backend directory or the legacy gossip holds something
}

// WarnUnchecked says which stores the checks on chaindata don't cover. A
// command can add what else it does or doesn't do with them.
func (s ChainDataState) WarnUnchecked(also ...string) {
	unchecked := append(append([]string{}, s.PathRoutes...), s.Links...)
	if len(unchecked) == 0 {
		return
	}
	msg := "Database stores on a path or behind a symbolic link aren't checked. If one is on another disk, " +
		"make sure that it is mounted, because the node otherwise creates empty stores there"
	log.Warn(strings.Join(append([]string{msg}, also...), ". "), "stores", strings.Join(unchecked, ", "))
}

// checkPathGossipStore refuses a start whose gossip store is on a path and
// isn't there. Opening it would create an empty store and then fail.
func checkPathGossipStore(dir string, routing RoutingConfig) error {
	router, err := multidb.NewProducer(nil, routing.Table, TablesKey)
	if err != nil {
		return err
	}
	// The gossip store opens its tables by these names, and the genesis ID is
	// in "gossip/g". Each can be routed on its own, or by the default route.
	for _, req := range []string{"gossip/_", "gossip/g"} {
		route := router.RouteOf(req)
		if !isUnlistedDBName(route.Name) {
			continue
		}
		store := filepath.Join(dir, string(route.Type), route.Name)
		entries, err := os.ReadDir(store)
		if os.IsNotExist(err) || (err == nil && len(entries) == 0) {
			return fmt.Errorf("genesis not applied: the gossip store at %s is missing or empty. If it is on another disk, "+
				"make sure that it is mounted. Nothing was changed", store)
		}
		// Opening the store reports any other error.
	}
	return nil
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
		if !isUnlistedDBName(route.Name) {
			return ChainDataState{}, fmt.Errorf("invalid database name %q for %q: expected a single directory name", route.Name, req)
		}
		if state.Empty {
			return ChainDataState{}, fmt.Errorf("invalid database name %q for %q: a first start needs single "+
				"directory names, as %s holds no chain data. Nothing was changed. If this node already has data, "+
				"check --datadir and that its disks are mounted", route.Name, req, dir)
		}
		shown := req
		if shown == "" {
			shown = "default"
		}
		state.PathRoutes = append(state.PathRoutes, fmt.Sprintf("%s (%s) -> %s", shown, route.Type, filepath.Join(dir, string(route.Type), route.Name)))
	}
	sort.Strings(state.PathRoutes)
	// Compile the same routing templates used to open stores, without
	// opening any. All runtime expansions are checked by localDBProducer.
	router, err := multidb.NewProducer(nil, routing.Table, TablesKey)
	if err != nil {
		return ChainDataState{}, fmt.Errorf("invalid database routing: %w", err)
	}
	// With nothing in the backend directories, a store that belongs there is
	// missing. Opening the stores outside would write to them and then fail.
	if len(state.PathRoutes) != 0 && !state.data {
		for _, req := range []string{"gossip", "lachesis"} {
			if validDBName(router.RouteOf(req).Name) {
				return ChainDataState{}, fmt.Errorf("%s holds no database, but the %s store belongs there. Nothing was changed. "+
					"Check --datadir and that its disks are mounted", dir, req)
			}
		}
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
			state.data = true
			if entry.Name() == "gossip" {
				state.legacy = true
				continue
			}
		}
		for _, store := range contents {
			if store.Type()&os.ModeSymlink != 0 && entry.Name() != "gossip" {
				state.Links = append(state.Links, filepath.Join(chaindataDir, entry.Name(), store.Name()))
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
	if len(state.PathRoutes) != 0 {
		return errors.New("invalid database name: this command doesn't support a route on a path, " +
			"as it reads only the stores that the backends list. Nothing was changed")
	}
	if len(state.Links) != 0 {
		return fmt.Errorf("this command doesn't support a store that is a symbolic link (%s), "+
			"as it reads only the stores that the backends list. Nothing was changed", strings.Join(state.Links, ", "))
	}
	return nil
}

// CheckNoTransformLeftovers refuses a command that removes the datadir's tmp
// directory while it holds databases. An interrupted db transform can leave the
// only copy of a store there.
func CheckNoTransformLeftovers(tmpDir string) error {
	for typ := range dbBackends {
		dir := filepath.Join(tmpDir, string(typ))
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot inspect %s: %w", dir, err)
		}
		if len(entries) != 0 {
			return fmt.Errorf("%s holds databases that an interrupted db transform left, possibly the only copy. "+
				"Nothing was changed. Back up the datadir and recover them before you run this command", dir)
		}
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
