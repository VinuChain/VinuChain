package integration

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/abft"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/cachedproducer"
	"github.com/Fantom-foundation/lachesis-base/kvdb/leveldb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/pebble"
	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/integration/makefakegenesis"
	"github.com/Fantom-foundation/go-opera/opera/genesis"
	"github.com/Fantom-foundation/go-opera/utils"
	"github.com/Fantom-foundation/go-opera/vecmt"
)

func startupConfig(layout string) Configs {
	preset := Ldb1DBsConfig
	switch layout {
	case "pebble":
		preset = Pbl1DBsConfig
	case "legacy-leveldb":
		preset = LdbLegacyDBsConfig
	case "legacy-pebble":
		preset = PblLegacyDBsConfig
	}
	dbs := preset(func(n uint64) uint64 { return min(n, 8<<20) }, 256)
	dbs.MigrationMode = "reformat"
	return Configs{
		Opera:         gossip.DefaultConfig(cachescale.Identity),
		OperaStore:    gossip.DefaultStoreConfig(cachescale.Identity),
		Lachesis:      abft.DefaultConfig(),
		LachesisStore: abft.DefaultStoreConfig(cachescale.Identity),
		VectorClock:   vecmt.DefaultConfig(cachescale.Identity),
		DBs:           dbs,
	}
}

func startupGenesis(t *testing.T) genesis.Genesis {
	t.Helper()
	store := makefakegenesis.FakeGenesisStore(1, utils.ToVC(1), utils.ToVC(1))
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return store.Genesis()
}

func startAndClose(t *testing.T, dir string, g *genesis.Genesis, cfg Configs) {
	t.Helper()
	_, _, gdb, cdb, _, closeDBs := MakeEngine(dir, g, cfg)
	require.NotNil(t, gdb.GetGenesisID())
	gdb.Close()
	require.NoError(t, cdb.Close())
	require.NoError(t, closeDBs())
}

type startupItems func(func([]byte, []byte) bool)

func (items startupItems) ForEach(fn func([]byte, []byte) bool) { items(fn) }

// MakeEngine exits on error. Run just that start in a subprocess, with the
// test's temporary data directory as its working directory.
func TestGenesisStartChild(t *testing.T) {
	if flag.NArg() != 3 || flag.Arg(0) != "genesis-start-child" {
		return
	}
	root, err := os.Getwd()
	require.NoError(t, err)
	dir := filepath.Join(root, "chaindata")
	var g *genesis.Genesis
	switch flag.Arg(2) {
	case "custom":
		cfg := startupConfig(flag.Arg(1))
		route := cfg.DBs.Routing.Table["gossip"]
		route.Name, err = filepath.Rel(filepath.Join(dir, string(route.Type)), filepath.Join(root, "other", "main"))
		require.NoError(t, err)
		cfg.DBs.Routing.Table["gossip"] = route
		valid := startupGenesis(t)
		startAndClose(t, dir, &valid, cfg)
		return
	case "core-outside", "evm-outside":
		cfg := startupConfig(flag.Arg(1))
		reqs := []string{"gossip", "lachesis"}
		if flag.Arg(2) == "evm-outside" {
			reqs = []string{"evm/M"}
		}
		for _, req := range reqs {
			route := cfg.DBs.Routing.Table[req]
			if route.Type == "" {
				route.Type = cfg.DBs.Routing.Table[""].Type
			}
			name := "missing-" + req
			if flag.Arg(2) == "evm-outside" {
				name = "main"
			}
			route.Name, err = filepath.Rel(filepath.Join(dir, string(route.Type)), filepath.Join(root, "other", name))
			require.NoError(t, err)
			cfg.DBs.Routing.Table[req] = route
		}
		valid := startupGenesis(t)
		startAndClose(t, dir, &valid, cfg)
		return
	case "delayed":
		// The other start finished between the empty-directory check and
		// exclusive marker creation. Resume with the stale first-launch flag.
		valid := startupGenesis(t)
		_, _, _, _, _, _, err := makeEngine(dir, &valid, true, startupConfig(flag.Arg(1)))
		require.NoError(t, err)
		return
	case "with-genesis":
		valid := startupGenesis(t)
		g = &valid
	case "invalid":
		invalid := startupGenesis(t)
		invalid.NetworkName += "-wrong"
		g = &invalid
	case "cannot-unlink":
		valid := startupGenesis(t)
		items := valid.RawEvmItems
		valid.RawEvmItems = startupItems(func(fn func([]byte, []byte) bool) {
			items.ForEach(fn)
			// Genesis has created its databases. Block unlinking the marker
			// without interfering with writes inside the database directories.
			if runtime.GOOS == "windows" {
				f, err := os.Open(filepath.Join(dir, "unfinished"))
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, f.Close()) })
			} else {
				require.NoError(t, os.Chmod(dir, 0500))
			}
		})
		g = &valid
	}
	startAndClose(t, dir, g, startupConfig(flag.Arg(1)))
}

func refusedStart(t *testing.T, dir, layout, mode string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGenesisStartChild$", "--", "genesis-start-child", layout, mode)
	cmd.Dir = filepath.Dir(dir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "%s", out)
	require.Equal(t, 1, exit.ExitCode(), "%s", out)
	return string(out)
}

// Compare names, directories and every file's contents, including DB metadata.
func startupTree(t *testing.T, root string) map[string][sha256.Size]byte {
	t.Helper()
	tree := make(map[string][sha256.Size]byte)
	require.NoError(t, fs.WalkDir(os.DirFS(root), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			tree[name+"/"] = [sha256.Size]byte{}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			dst, err := os.Readlink(filepath.Join(root, name))
			tree[name+"@"] = sha256.Sum256([]byte(dst))
			return err
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		if err == nil {
			tree[name] = sha256.Sum256(data)
		}
		return err
	}))
	return tree
}

func checkInterruptedStart(t *testing.T, dir, layout string) {
	t.Helper()
	before := startupTree(t, dir)
	out := refusedStart(t, dir, layout, "restart")
	require.DirExists(t, dir, "startup removed the data directory (%d entries): %s", len(before), out)
	require.Equal(t, before, startupTree(t, dir))
	require.Contains(t, out, "unfinished")
	require.Contains(t, out, dir)
	require.Contains(t, out, "new, empty datadir")
	require.False(t, FirstLaunchPending(dir))
}

func TestGenesisStartPreservesRestoredSnapshot(t *testing.T) {
	for _, layout := range []string{"leveldb", "pebble"} {
		t.Run(layout, func(t *testing.T) {
			cfg := startupConfig(layout)
			g := startupGenesis(t)
			snapshot := filepath.Join(t.TempDir(), "chaindata")
			startAndClose(t, snapshot, &g, cfg)
			startAndClose(t, snapshot, nil, cfg)

			dir := filepath.Join(t.TempDir(), "chaindata")
			MakeDBDirs(dir)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "unfinished"), nil, 0600))
			require.NoError(t, os.CopyFS(dir, os.DirFS(snapshot)))
			checkInterruptedStart(t, dir, layout)
		})
	}
}

func TestGenesisBuiltinPresetRestart(t *testing.T) {
	for _, preset := range []struct{ name, layout string }{
		{"ldb-1", "leveldb"}, {"pbl-1", "pebble"},
		{"legacy-ldb", "legacy-leveldb"}, {"legacy-pbl", "legacy-pebble"},
	} {
		t.Run(preset.name, func(t *testing.T) {
			cfg := startupConfig(preset.layout)
			cfg.DBs.MigrationMode = ""
			dir := filepath.Join(t.TempDir(), "chaindata")
			g := startupGenesis(t)
			startAndClose(t, dir, &g, cfg)

			// The modern layouts share an epoch DB. The legacy layouts
			// keep two DBs. Use the same key to check both logical stores.
			checkEpoch := func(write bool) {
				t.Helper()
				raw, scoped := SupportedDBs(dir, cfg.DBs.RuntimeCache)
				dbs, err := MakeMultiProducer(raw, scoped, cfg.DBs.Routing)
				require.NoError(t, err)
				defer func() { require.NoError(t, dbs.Close()) }()
				for _, name := range []string{"gossip-73", "lachesis-73"} {
					db, err := dbs.OpenDB(name)
					require.NoError(t, err)
					key := []byte("restart fixture")
					if write {
						require.NoError(t, db.Put(key, []byte(name)))
					} else {
						got, err := db.Get(key)
						require.NoError(t, err)
						require.Equal(t, []byte(name), got)
					}
					require.NoError(t, db.Close())
				}
				if write {
					require.NoError(t, dbs.Flush([]byte("epoch-73")))
				}
			}
			checkEpoch(true)
			// The next start replays these writes, and LevelDB may then compact
			// in the background. The start also walks chaindata for an
			// interrupted prune, and fails if compaction removes a file during
			// the walk. That race is older than this test (v2.0.51 has it), and
			// https://github.com/VinuChain/VinuChain/pull/89 removes the walk.
			// Compact first, so that the restart has no compaction to run.
			// Remove this once #89 is merged.
			raw, _ := SupportedDBs(dir, cfg.DBs.RuntimeCache)
			for typ, producer := range raw {
				for _, name := range producer.Names() {
					require.NoError(t, compactDB(typ, name, producer))
				}
			}
			startAndClose(t, dir, nil, cfg)
			checkEpoch(false)
		})
	}
}

func TestGenesisStartMarkerAlone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chaindata")
	require.NoError(t, os.Mkdir(dir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "unfinished"), nil, 0600))
	before := startupTree(t, dir)
	for _, mode := range []string{"restart", "with-genesis"} {
		out := refusedStart(t, dir, "leveldb", mode)
		require.Contains(t, out, filepath.Join(dir, "unfinished"))
		require.Contains(t, out, "Preserve "+dir+" and its contents")
		require.Contains(t, out, "use --datadir with a new, empty datadir")
		require.Contains(t, out, "restore a snapshot")
		require.Contains(t, out, "no other node")
		require.Contains(t, out, "older version")
		require.Contains(t, out, "keystore")
		require.Contains(t, out, "Do not delete the marker")
		require.Equal(t, before, startupTree(t, dir))
	}
}

func TestGenesisDelayedStartPreservesCompletedState(t *testing.T) {
	for _, layout := range []string{"leveldb", "pebble"} {
		t.Run(layout, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			cfg := startupConfig(layout)
			g := startupGenesis(t)
			require.True(t, FirstLaunchPending(dir))
			startAndClose(t, dir, &g, cfg)
			before := startupTree(t, dir)
			out := refusedStart(t, dir, layout, "delayed")
			require.Contains(t, out, "chain data changed")
			require.Equal(t, before, startupTree(t, dir))
			require.NoFileExists(t, filepath.Join(dir, "unfinished"))
			startAndClose(t, dir, nil, cfg)
		})
	}
}

func TestGenesisStartCompletesBetweenCheckAndCreate(t *testing.T) {
	for _, backend := range []string{"leveldb", "pebble"} {
		t.Run(backend, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			MakeDBDirs(dir)
			require.NoError(t, requireEmptyForGenesis(dir))

			// Pause the first caller immediately before the exclusive create.
			// Another caller starts, finishes genesis and releases its marker.
			cfg := startupConfig(backend)
			g := startupGenesis(t)
			startAndClose(t, dir, &g, cfg)
			before := startupTree(t, dir)

			// Resume at the create itself. Only the post-create inspection
			// can now see that the earlier emptiness check is stale.
			marker, err := createGenesisMarker(dir)
			if marker != nil {
				require.NoError(t, marker.Close())
			}
			require.ErrorContains(t, err, "chain data changed")
			require.NoFileExists(t, filepath.Join(dir, "unfinished"))
			require.Equal(t, before, startupTree(t, dir))
			startAndClose(t, dir, nil, cfg)
		})
	}
}

// Fail a physical close after actually releasing its file handles.
type failGenesisClose struct {
	kvdb.IterableDBProducer
	failures *[]error
}

func (p failGenesisClose) OpenDB(name string) (kvdb.Store, error) {
	db, err := p.IterableDBProducer.OpenDB(name)
	if err != nil {
		return nil, err
	}
	fail := errors.New("physical genesis close failed for " + name)
	*p.failures = append(*p.failures, fail)
	return &cachedproducer.StoreWithFn{Store: db, DropFn: db.Drop, CloseFn: func() error {
		return errors.Join(db.Close(), fail)
	}}, nil
}

func TestGenesisReportsPhysicalCloseFailure(t *testing.T) {
	for _, layout := range []string{"leveldb", "pebble"} {
		t.Run(layout, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			MakeDBDirs(dir)
			cfg := startupConfig(layout)
			g := startupGenesis(t)
			raw, _ := SupportedDBs(dir, cfg.DBs.GenesisCache)
			var failures []error
			for typ, p := range raw {
				raw[typ] = failGenesisClose{p, &failures}
			}
			err := writeGenesis(dir, g, cfg, raw)
			require.NotEmpty(t, failures)
			for _, failure := range failures {
				require.ErrorIs(t, err, failure)
			}
			require.FileExists(t, filepath.Join(dir, "unfinished"))
			checkInterruptedStart(t, dir, layout)
			// A failed close must not strand any other open store.
			reopen, _ := SupportedDBs(dir, cfg.DBs.RuntimeCache)
			for _, producer := range reopen {
				for _, name := range producer.Names() {
					db, err := producer.OpenDB(name)
					require.NoError(t, err, name)
					require.NoError(t, db.Close(), name)
				}
			}
		})
	}
}

func TestGenesisMarkerRecreated(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "unfinished")
	created, err := setGenesisProcessing(dir)
	require.NoError(t, err)
	original, err := os.Lstat(marker)
	require.NoError(t, err)
	if err := os.Remove(marker); runtime.GOOS == "windows" && err != nil {
		// Windows can deny deletion until the creator closes its handle.
		require.NoError(t, setGenesisComplete(dir, created))
		require.NoFileExists(t, marker)
		return
	} else {
		require.NoError(t, err)
	}
	require.NoError(t, os.WriteFile(marker, nil, 0600))
	replacement, err := os.Lstat(marker)
	require.NoError(t, err)
	require.ErrorContains(t, setGenesisComplete(dir, created), "changed")
	require.False(t, os.SameFile(original, replacement))
	require.FileExists(t, marker)
}

func TestGenesisCannotListDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix directory permissions")
	}
	for _, name := range []string{".", "leveldb-fsh", "gossip"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			blocked := filepath.Join(dir, name)
			require.NoError(t, os.MkdirAll(blocked, 0700))
			before := startupTree(t, dir)
			t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
			require.NoError(t, os.Chmod(blocked, 0300))
			require.False(t, FirstLaunchPending(dir))
			out := refusedStart(t, dir, "leveldb", "with-genesis")
			require.NoError(t, os.Chmod(blocked, 0700))
			require.Contains(t, out, "cannot inspect chain data")
			require.Contains(t, out, blocked)
			require.Equal(t, before, startupTree(t, dir))
		})
	}
}

func TestGenesisCustomDatabaseRoute(t *testing.T) {
	for _, backend := range []string{"leveldb", "pebble"} {
		t.Run(backend+"/separate store", func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "chaindata")
			require.NoError(t, os.Mkdir(dir, 0700))
			other := filepath.Join(root, "other")
			cache := func(string) (int, int) { return 8 << 20, 64 }
			p := leveldb.NewProducer(other, cache)
			if backend == "pebble" {
				p = pebble.NewProducer(other, cache)
			}
			db, err := p.OpenDB("main")
			require.NoError(t, err)
			require.NoError(t, db.Put([]byte("original"), []byte("unrelated store")))
			require.NoError(t, db.Close())
			before := startupTree(t, root)
			original := startupTree(t, other)
			t.Cleanup(func() {
				require.True(t, maps.Equal(original, startupTree(t, other)), "the independent database changed")
				require.True(t, maps.Equal(before, startupTree(t, root)), "the startup or independent store changed")
			})
			out := refusedStart(t, dir, backend, "custom")
			require.Contains(t, out, "invalid database name")
			require.Contains(t, out, "gossip")
		})
		t.Run(backend+"/local name", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			cfg := startupConfig(backend)
			for req, route := range cfg.DBs.Routing.Table {
				if route.Name == "main" {
					route.Name = "custom-main"
					cfg.DBs.Routing.Table[req] = route
				}
			}
			g := startupGenesis(t)
			startAndClose(t, dir, &g, cfg)
			require.DirExists(t, filepath.Join(dir, backend+"-fsh", "custom-main"))
			startAndClose(t, dir, nil, cfg)
		})
	}
}

// A path route was accepted by earlier releases. It stays usable for data that
// exists, and is refused where genesis could be applied.
func TestGenesisPathRouteOnExistingData(t *testing.T) {
	for _, backend := range []string{"leveldb", "pebble"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "chaindata")
			cfg := startupConfig(backend)
			gossipRoute := cfg.DBs.Routing.Table["gossip"]
			gossipRoute.Type = multidb.TypeName(backend + "-drc")
			gossipRoute.Name = "apart"
			cfg.DBs.Routing.Table["gossip"] = gossipRoute
			g := startupGenesis(t)
			startAndClose(t, dir, &g, cfg)

			// Move the store out of chaindata and name it by a path.
			outside := filepath.Join(root, "outside", "store")
			require.NoError(t, os.Mkdir(filepath.Dir(outside), 0700))
			local := filepath.Join(dir, string(gossipRoute.Type), gossipRoute.Name)
			require.NoError(t, os.Rename(local, outside))
			name, err := filepath.Rel(filepath.Dir(local), outside)
			require.NoError(t, err)
			gossipRoute.Name = name
			cfg.DBs.Routing.Table["gossip"] = gossipRoute

			state, err := CheckChainData(dir, cfg.DBs.Routing)
			require.NoError(t, err)
			require.Len(t, state.PathRoutes, 1)
			require.Contains(t, state.PathRoutes[0], outside)
			require.ErrorContains(t, CheckListableChainData(dir, cfg.DBs.Routing), "invalid database name")
			startAndClose(t, dir, nil, cfg)
			startAndClose(t, dir, nil, cfg)
			require.NoDirExists(t, local)

			// As with a disk that isn't mounted.
			require.NoError(t, os.Rename(outside, outside+".away"))
			require.ErrorContains(t, checkPathGossipStore(dir, cfg.DBs.Routing), "make sure that it is mounted")
			require.NoError(t, os.Mkdir(outside, 0700))
			require.ErrorContains(t, checkPathGossipStore(dir, cfg.DBs.Routing), "make sure that it is mounted")
			require.NoError(t, os.Remove(outside))
			require.NoError(t, os.Rename(outside+".away", outside))
			require.NoError(t, checkPathGossipStore(dir, cfg.DBs.Routing))

			empty := filepath.Join(t.TempDir(), "chaindata")
			_, err = CheckChainData(empty, cfg.DBs.Routing)
			require.ErrorContains(t, err, "a first start needs single directory names")
			require.NoDirExists(t, empty)
		})
	}
}

func TestGenesisRejectsUnresolvableRouting(t *testing.T) {
	for _, kind := range []string{"missing default", "unknown backend", "invalid template"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			routing := Ldb1RoutingConfig()
			switch kind {
			case "missing default":
				delete(routing.Table, "")
			case "unknown backend":
				routing.Table["gossip"] = multidb.Route{Type: "unknown", Name: "main"}
			case "invalid template":
				routing.Table["custom-%d"] = multidb.Route{Type: "leveldb-fsh", Name: "custom-%s"}
			}
			_, err := CheckChainData(dir, routing)
			require.Error(t, err)
			require.NoDirExists(t, dir)
		})
	}
}

func TestGenesisChecksResolvedDatabaseNames(t *testing.T) {
	for _, backend := range []string{"leveldb", "pebble"} {
		t.Run(backend, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			cfg := startupConfig(backend)
			route := cfg.DBs.Routing.Table["gossip"]
			route.Name = "%s"
			cfg.DBs.Routing.Table["custom-%s"] = route
			require.NoError(t, os.Mkdir(dir, 0700))
			before := startupTree(t, dir)
			raw, _ := SupportedDBs(dir, cfg.DBs.GenesisCache)
			router, err := multidb.NewProducer(map[multidb.TypeName]kvdb.FullDBProducer{
				route.Type: &DummyScopedProducer{raw[route.Type]},
			}, cfg.DBs.Routing.Table, TablesKey)
			require.NoError(t, err)
			_, err = router.OpenDB("custom-nested/store")
			require.ErrorContains(t, err, "invalid database name")
			require.Equal(t, before, startupTree(t, dir))
		})
	}
}

func TestGenesisLinkedBackendInspection(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix directory permissions")
	}
	for _, backend := range []string{"leveldb", "pebble"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "chaindata")
			blocked := filepath.Join(root, "blocked")
			require.NoError(t, os.Mkdir(dir, 0700))
			require.NoError(t, os.Mkdir(blocked, 0700))
			link := filepath.Join(dir, backend+"-fsh")
			require.NoError(t, os.Symlink(blocked, link))
			before := startupTree(t, root)
			t.Cleanup(func() {
				require.True(t, maps.Equal(before, startupTree(t, root)), "startup wrote despite an unreadable linked backend")
			})
			t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
			require.NoError(t, os.Chmod(blocked, 0300))
			out := refusedStart(t, dir, backend, "with-genesis")
			require.NoError(t, os.Chmod(blocked, 0700))
			require.Contains(t, out, "cannot inspect chain data")
			require.Contains(t, out, link)
		})
	}
}

func TestGenesisLegacyDirectoryInspection(t *testing.T) {
	dir := t.TempDir()
	gossip := filepath.Join(dir, "gossip")
	state, err := inspectChainData(dir)
	require.NoError(t, err)
	require.Equal(t, ChainDataState{Empty: true}, state)

	require.NoError(t, os.Mkdir(gossip, 0700))
	state, err = inspectChainData(dir)
	require.NoError(t, err)
	require.Equal(t, ChainDataState{}, state)

	require.NoError(t, os.WriteFile(filepath.Join(gossip, "CURRENT"), []byte("keep"), 0600))
	state, err = inspectChainData(dir)
	require.NoError(t, err)
	require.Equal(t, ChainDataState{legacy: true, data: true}, state)
}

func TestGenesisDelayedStartChecksBeforeWritingMarker(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix directory permissions")
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "CURRENT"), []byte("keep"), 0600))
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	// A stale start can detect completed data without even trying to
	// write a marker, which would fail on this read-only directory.
	require.NoError(t, os.Chmod(dir, 0500))
	_, err := setGenesisProcessing(dir)
	require.ErrorContains(t, err, "chain data changed")
	require.ErrorContains(t, err, "another start")
	require.ErrorContains(t, err, "without --genesis")
	require.NoFileExists(t, filepath.Join(dir, "unfinished"))
}

func TestGenesisMarkerOwnership(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "unfinished")
	created, err := setGenesisProcessing(dir)
	require.NoError(t, err)
	_, err = setGenesisProcessing(dir)
	require.ErrorIs(t, err, os.ErrExist)
	if err := os.Rename(marker, marker+".original"); runtime.GOOS == "windows" && err != nil {
		require.NoError(t, setGenesisComplete(dir, created))
		require.NoFileExists(t, marker)
		return
	} else {
		require.NoError(t, err)
	}
	require.NoError(t, os.WriteFile(marker, nil, 0600))
	require.ErrorContains(t, setGenesisComplete(dir, created), "changed")
	require.FileExists(t, marker)
	require.FileExists(t, marker+".original")
}

func TestGenesisMarkerInspectionFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix directory permissions")
	}
	dir := filepath.Join(t.TempDir(), "chaindata")
	require.NoError(t, os.Mkdir(dir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "unfinished"), nil, 0600))
	before := startupTree(t, dir)
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	require.NoError(t, os.Chmod(dir, 0))
	require.False(t, FirstLaunchPending(dir))
	require.ErrorIs(t, CheckStateInitialized(dir, startupConfig("leveldb").DBs), os.ErrPermission)
	out := refusedStart(t, dir, "leveldb", "restart")
	require.Contains(t, out, "cannot inspect genesis marker")
	require.Contains(t, out, "new, empty datadir")
	require.NoError(t, os.Chmod(dir, 0700))
	require.Equal(t, before, startupTree(t, dir))
}

func TestGenesisStartRejectsUncertainMarker(t *testing.T) {
	for _, kind := range []string{"directory", "nonempty", "link", "dangling"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			MakeDBDirs(dir)
			marker := filepath.Join(dir, "unfinished")
			switch kind {
			case "directory":
				require.NoError(t, os.Mkdir(marker, 0700))
			case "nonempty":
				require.NoError(t, os.WriteFile(marker, []byte("keep"), 0600))
			case "link", "dangling":
				target := filepath.Join(t.TempDir(), "target")
				if kind == "link" {
					require.NoError(t, os.WriteFile(target, []byte("outside"), 0600))
				}
				if err := os.Symlink(target, marker); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("cannot create test symlink: %v", err)
					}
					t.Fatal(err)
				}
			}
			checkInterruptedStart(t, dir, "leveldb")
			require.ErrorContains(t, CheckStateInitialized(dir, startupConfig("leveldb").DBs), "unfinished")
		})
	}
}

func TestGenesisStartEmptySkeleton(t *testing.T) {
	for _, skeleton := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "chaindata")
		require.NoError(t, os.Mkdir(dir, 0700))
		if skeleton {
			MakeDBDirs(dir)
		}
		require.True(t, FirstLaunchPending(dir))
		g := startupGenesis(t)
		startAndClose(t, dir, &g, startupConfig("leveldb"))
		require.NoFileExists(t, filepath.Join(dir, "unfinished"))
		require.False(t, FirstLaunchPending(dir))
	}
}

func TestGenesisStartProtectsLegacyGossip(t *testing.T) {
	for _, backend := range []string{"leveldb", "pebble"} {
		t.Run(backend, func(t *testing.T) {
			layout := "legacy-" + backend
			cfg := startupConfig(layout)
			dir := filepath.Join(t.TempDir(), "chaindata")
			cache := func(string) (int, int) { return 8 << 20, 64 }
			producer := leveldb.NewProducer(dir, cache)
			if backend == "pebble" {
				producer = pebble.NewProducer(dir, cache)
			}
			db, err := producer.OpenDB("gossip")
			require.NoError(t, err)
			require.NoError(t, db.Put([]byte("original"), []byte("legacy data")))
			require.NoError(t, db.Close())

			// The same bytes must also survive a legitimate reformat without
			// a marker. Work on a separate copy, never clear the marker.
			clean := filepath.Join(t.TempDir(), "chaindata")
			require.NoError(t, os.CopyFS(clean, os.DirFS(dir)))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "unfinished"), nil, 0600))
			checkInterruptedStart(t, dir, layout)

			original := startupTree(t, filepath.Join(clean, "gossip"))
			MakeDBDirs(clean)
			require.NoError(t, migrateLegacyDBs(clean, nil, "reformat", cfg.DBs.Routing))
			require.NoDirExists(t, filepath.Join(clean, "gossip"))
			require.Equal(t, original, startupTree(t, filepath.Join(clean, backend+"-fsh", "main")))
		})
	}
}

func TestGenesisStartFailureKeepsSkeleton(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chaindata")
	MakeDBDirs(dir)
	before := startupTree(t, dir)
	out := refusedStart(t, dir, "leveldb", "missing")
	require.Contains(t, out, "missing --genesis")
	require.DirExists(t, dir, "missing genesis removed the existing skeleton")
	require.Equal(t, before, startupTree(t, dir))
}

func TestGenesisStartPreservesFailedGenesis(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chaindata")
	MakeDBDirs(dir)
	out := refusedStart(t, dir, "leveldb", "invalid")
	require.Contains(t, out, "network ID/name mismatch")
	require.FileExists(t, filepath.Join(dir, "unfinished"), "%s", out)
	require.Contains(t, out, dir)
	require.Contains(t, out, "new, empty datadir")
	checkInterruptedStart(t, dir, "leveldb")
}

func TestGenesisStartFailedMarkerRemoval(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	for _, layout := range []string{"leveldb", "pebble"} {
		t.Run(layout, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "chaindata")
			t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			out := refusedStart(t, dir, layout, "cannot-unlink")
			require.NoError(t, os.Chmod(dir, 0700), "%s", out)
			t.Logf("after failed removal, %d entries remain: %s", len(startupTree(t, dir)), out)
			require.FileExists(t, filepath.Join(dir, "unfinished"), "%s", out)
			checkInterruptedStart(t, dir, layout)
			require.Contains(t, out, "remove")
			require.Contains(t, out, "unfinished")
			require.Contains(t, out, "new, empty datadir")

			// Prove genesis finished by opening a separate copy of the DBs.
			clean := filepath.Join(t.TempDir(), "chaindata")
			cfg := startupConfig(layout)
			dbs, _ := SupportedDBs(dir, cfg.DBs.RuntimeCache)
			for name := range dbs {
				require.NoError(t, os.CopyFS(filepath.Join(clean, string(name)), os.DirFS(filepath.Join(dir, string(name)))))
			}
			startAndClose(t, clean, nil, cfg)
		})
	}
}

// Earlier releases also ran with no name, or ".", as a database name. The store
// is then the backend directory itself.
func TestGenesisUnnamedStoreOnExistingData(t *testing.T) {
	for _, backend := range []string{"leveldb", "pebble"} {
		for _, name := range []string{"", "."} {
			t.Run(backend+"/name "+name, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "chaindata")
				cfg := startupConfig(backend)
				route := cfg.DBs.Routing.Table["gossip"]
				route.Type = multidb.TypeName(backend + "-drc")
				route.Name = "apart"
				cfg.DBs.Routing.Table["gossip"] = route
				g := startupGenesis(t)
				startAndClose(t, dir, &g, cfg)

				root := filepath.Join(dir, string(route.Type))
				files, err := os.ReadDir(filepath.Join(root, "apart"))
				require.NoError(t, err)
				for _, f := range files {
					require.NoError(t, os.Rename(filepath.Join(root, "apart", f.Name()), filepath.Join(root, f.Name())))
				}
				require.NoError(t, os.Remove(filepath.Join(root, "apart")))
				route.Name = name
				cfg.DBs.Routing.Table["gossip"] = route

				state, err := CheckChainData(dir, cfg.DBs.Routing)
				require.NoError(t, err)
				require.Len(t, state.PathRoutes, 1)
				startAndClose(t, dir, nil, cfg)
				startAndClose(t, dir, nil, cfg)

				_, err = CheckChainData(filepath.Join(t.TempDir(), "chaindata"), cfg.DBs.Routing)
				require.ErrorContains(t, err, "a first start needs single directory names")
			})
		}
	}
}

// The gossip store can be on a path through the default route, or through the
// route of one of its tables.
func TestGenesisMissingGossipByIndirectRoute(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chaindata")
	for _, req := range []string{"", "gossip", "gossip/g"} {
		t.Run("route "+req, func(t *testing.T) {
			routing := Ldb1RoutingConfig()
			if req == "" {
				delete(routing.Table, "gossip")
				routing.Table[""] = multidb.Route{Type: "leveldb-fsh", Name: "../../outside/"}
			} else {
				routing.Table[req] = multidb.Route{Type: "leveldb-fsh", Name: "../../outside"}
			}
			require.ErrorContains(t, checkPathGossipStore(dir, routing), "make sure that it is mounted")
		})
	}
	require.NoError(t, checkPathGossipStore(dir, Ldb1RoutingConfig()))
}

func TestGenesisPathRouteNeedsCoreStores(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chaindata")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "lost+found"), 0700))
	routing := Ldb1RoutingConfig()
	routing.Table["gossip"] = multidb.Route{Type: "leveldb-drc", Name: "../../outside"}
	_, err := CheckChainData(dir, routing)
	require.ErrorContains(t, err, "holds no database")
}

func TestGenesisLinkedStoreIsUnchecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symbolic links")
	}
	dir := filepath.Join(t.TempDir(), "chaindata")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "leveldb-drc"), 0700))
	link := filepath.Join(dir, "leveldb-drc", "evm-data")
	require.NoError(t, os.Symlink(t.TempDir(), link))
	state, err := CheckChainData(dir, Ldb1RoutingConfig())
	require.NoError(t, err)
	require.Equal(t, []string{link}, state.Links)
	require.ErrorContains(t, CheckListableChainData(dir, Ldb1RoutingConfig()), link)
}

func TestCheckNoTransformLeftovers(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "tmp")
	require.NoError(t, CheckNoTransformLeftovers(tmp))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "leveldb-drc"), 0700))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "keys-in-use"), 0700))
	require.NoError(t, CheckNoTransformLeftovers(tmp))
	require.NoError(t, os.Mkdir(filepath.Join(tmp, "leveldb-drc", "gossip"), 0700))
	require.ErrorContains(t, CheckNoTransformLeftovers(tmp), "interrupted db transform")
}

// A chaindata with only a stray file, as a wrongly mounted disk can be, never
// gets genesis and nothing is written to a store outside.
func TestGenesisStrayFileWithPathRoutes(t *testing.T) {
	for _, backend := range []string{"leveldb", "pebble"} {
		for _, tc := range []struct{ mode, message string }{
			// Every core store outside, and none of them there.
			{"core-outside", "is missing or empty"},
			// One store outside, and it is there.
			{"evm-outside", "holds no database"},
		} {
			t.Run(backend+"/"+tc.mode, func(t *testing.T) {
				root := t.TempDir()
				dir := filepath.Join(root, "chaindata")
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "lost+found"), 0700))
				if tc.mode == "evm-outside" {
					cache := func(string) (int, int) { return 8 << 20, 64 }
					p := leveldb.NewProducer(filepath.Join(root, "other"), cache)
					if backend == "pebble" {
						p = pebble.NewProducer(filepath.Join(root, "other"), cache)
					}
					db, err := p.OpenDB("main")
					require.NoError(t, err)
					require.NoError(t, db.Put([]byte("original"), []byte("outside store")))
					require.NoError(t, db.Close())
				}
				before := startupTree(t, root)
				out := refusedStart(t, dir, backend, tc.mode)
				require.Contains(t, out, tc.message)
				require.True(t, maps.Equal(before, startupTree(t, root)), "the refused start changed a file")
			})
		}
	}
}
