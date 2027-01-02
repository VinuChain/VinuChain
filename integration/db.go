package integration

import (
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/dag"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flaggedproducer"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/Fantom-foundation/lachesis-base/kvdb/leveldb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/pebble"
	"github.com/Fantom-foundation/lachesis-base/utils/fmtfilter"
	"github.com/ethereum/go-ethereum/cmd/utils"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/metrics"

	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/utils/dbutil/asyncflushproducer"
)

type DBsConfig struct {
	Routing       RoutingConfig
	RuntimeCache  DBsCacheConfig
	GenesisCache  DBsCacheConfig
	MigrationMode string
}

type DBCacheConfig struct {
	Cache   uint64
	Fdlimit uint64
}

type DBsCacheConfig struct {
	Table map[string]DBCacheConfig
}

func SupportedDBs(chaindataDir string, cfg DBsCacheConfig) (map[multidb.TypeName]kvdb.IterableDBProducer, map[multidb.TypeName]kvdb.FullDBProducer) {
	raw := rawDBs(chaindataDir, cfg)
	return raw, scopedDBs(raw)
}

func rawDBs(chaindataDir string, cfg DBsCacheConfig) map[multidb.TypeName]kvdb.IterableDBProducer {
	if chaindataDir == "inmemory" || chaindataDir == "" {
		var mkdirErr error
		chaindataDir, mkdirErr = os.MkdirTemp("", "opera-tmp")
		if mkdirErr != nil {
			utils.Fatalf("Failed to create temp chaindata dir: %v", mkdirErr)
		}
	}
	cacher, err := dbCacheFdlimit(cfg)
	if err != nil {
		utils.Fatalf("Failed to create DB cacher: %v", err)
	}

	leveldbFsh := leveldb.NewProducer(path.Join(chaindataDir, "leveldb-fsh"), cacher)
	leveldbFlg := leveldb.NewProducer(path.Join(chaindataDir, "leveldb-flg"), cacher)
	leveldbDrc := leveldb.NewProducer(path.Join(chaindataDir, "leveldb-drc"), cacher)
	pebbleFsh := pebble.NewProducer(path.Join(chaindataDir, "pebble-fsh"), cacher)
	pebbleFlg := pebble.NewProducer(path.Join(chaindataDir, "pebble-flg"), cacher)
	pebbleDrc := pebble.NewProducer(path.Join(chaindataDir, "pebble-drc"), cacher)

	if metrics.Enabled {
		leveldbFsh = WrapDatabaseWithMetrics(leveldbFsh)
		leveldbFlg = WrapDatabaseWithMetrics(leveldbFlg)
		leveldbDrc = WrapDatabaseWithMetrics(leveldbDrc)
		pebbleFsh = WrapDatabaseWithMetrics(pebbleFsh)
		pebbleFlg = WrapDatabaseWithMetrics(pebbleFlg)
		pebbleDrc = WrapDatabaseWithMetrics(pebbleDrc)
	}

	return map[multidb.TypeName]kvdb.IterableDBProducer{
		"leveldb-fsh": leveldbFsh,
		"leveldb-flg": leveldbFlg,
		"leveldb-drc": leveldbDrc,
		"pebble-fsh":  pebbleFsh,
		"pebble-flg":  pebbleFlg,
		"pebble-drc":  pebbleDrc,
	}
}

func scopedDBs(raw map[multidb.TypeName]kvdb.IterableDBProducer) map[multidb.TypeName]kvdb.FullDBProducer {
	return map[multidb.TypeName]kvdb.FullDBProducer{
		"leveldb-fsh": flushable.NewSyncedPool(raw["leveldb-fsh"], FlushIDKey),
		"leveldb-flg": flaggedproducer.Wrap(raw["leveldb-flg"], FlushIDKey),
		"leveldb-drc": &DummyScopedProducer{raw["leveldb-drc"]},
		"pebble-fsh":  asyncflushproducer.Wrap(flushable.NewSyncedPool(raw["pebble-fsh"], FlushIDKey), 200000),
		"pebble-flg":  flaggedproducer.Wrap(raw["pebble-flg"], FlushIDKey),
		"pebble-drc":  &DummyScopedProducer{raw["pebble-drc"]},
	}
}

func dbCacheFdlimit(cfg DBsCacheConfig) (func(string) (int, int), error) {
	fmts := make([]func(req string) (string, error), 0, len(cfg.Table))
	fmtsCaches := make([]DBCacheConfig, 0, len(cfg.Table))
	exactTable := make(map[string]DBCacheConfig, len(cfg.Table))
	// build scanf filters
	for name, cache := range cfg.Table {
		if !strings.ContainsRune(name, '%') {
			exactTable[name] = cache
		} else {
			fn, err := fmtfilter.CompileFilter(name, name)
			if err != nil {
				return nil, err
			}
			fmts = append(fmts, fn)
			fmtsCaches = append(fmtsCaches, cache)
		}
	}
	return func(name string) (int, int) {
		// try exact match
		if cache, ok := cfg.Table[name]; ok {
			return int(cache.Cache), int(cache.Fdlimit)
		}
		// try regexp
		for i, fn := range fmts {
			if _, err := fn(name); err == nil {
				return int(fmtsCaches[i].Cache), int(fmtsCaches[i].Fdlimit)
			}
		}
		// default
		return int(cfg.Table[""].Cache), int(cfg.Table[""].Fdlimit)
	}, nil
}

func isEmpty(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return true
	}
	defer func() { _ = f.Close() }()
	_, err = f.Readdirnames(1)
	return err == io.EOF
}

// Keep the root, its aliases and the held lock intact. Check the complete
// directory before deleting any database, and remove the retry marker last.
func dropAllDBs(chaindataDir string) error {
	info, err := os.Lstat(chaindataDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to clean up linked chaindata %s. Check the target before retrying from its real directory", chaindataDir)
	}
	entries, err := os.ReadDir(chaindataDir)
	if err != nil {
		return err
	}
	var dirs []string
	haveMarker := false
	for _, entry := range entries {
		name := path.Join(chaindataDir, entry.Name())
		switch {
		case isDBDirectory(entry):
			dirs = append(dirs, name)
		case entry.Name() == chaindataLock || entry.Name() == "unfinished":
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || info.Size() != 0 {
				return fmt.Errorf("expected an empty regular file at %s during genesis cleanup", name)
			}
			if entry.Name() == "unfinished" {
				haveMarker = true
			}
		default:
			return fmt.Errorf("unexpected entry %s during genesis cleanup. Preserve the directory and check its contents", name)
		}
	}
	// Compaction or migration can fail after the initial marker was removed.
	// Restore it before deleting any data so an interrupted cleanup is retried.
	if !haveMarker {
		if err := setGenesisProcessing(chaindataDir); err != nil {
			return fmt.Errorf("failed to mark genesis cleanup: %w", err)
		}
	}
	for _, dir := range dirs {
		// A database type directory may itself be a mount point.
		children, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := os.RemoveAll(path.Join(dir, child.Name())); err != nil {
				return err
			}
		}
	}
	return setGenesisComplete(chaindataDir)
}

func dropAllDBsIfInterrupted(chaindataDir string) error {
	if isInterrupted(chaindataDir) {
		log.Info("Restarting genesis processing")
		return dropAllDBs(chaindataDir)
	}
	return nil
}

type GossipStoreAdapter struct {
	*gossip.Store
}

func (g *GossipStoreAdapter) GetEvent(id hash.Event) dag.Event {
	e := g.Store.GetEvent(id)
	if e == nil {
		return nil
	}
	return e
}

func MakeDBDirs(chaindataDir string) {
	dbs, _ := SupportedDBs(chaindataDir, DBsCacheConfig{})
	for typ := range dbs {
		if err := os.MkdirAll(path.Join(chaindataDir, string(typ)), 0700); err != nil {
			utils.Fatalf("Failed to create chaindata/leveldb directory: %v", err)
		}
	}
}

type DummyScopedProducer struct {
	kvdb.IterableDBProducer
}

func (d DummyScopedProducer) NotFlushedSizeEst() int {
	return 0
}

func (d DummyScopedProducer) Flush(_ []byte) error {
	return nil
}

func (d DummyScopedProducer) Initialize(_ []string, flushID []byte) ([]byte, error) {
	return flushID, nil
}

func (d DummyScopedProducer) Close() error {
	return nil
}
