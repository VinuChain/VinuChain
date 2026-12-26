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
		}, map[multidb.TypeName]kvdb.FullDBProducer{
			"leveldb-fsh": flushable.NewSyncedPool(leveldbFsh, FlushIDKey),
			"leveldb-flg": flaggedproducer.Wrap(leveldbFlg, FlushIDKey),
			"leveldb-drc": &DummyScopedProducer{leveldbDrc},
			"pebble-fsh":  asyncflushproducer.Wrap(flushable.NewSyncedPool(pebbleFsh, FlushIDKey), 200000),
			"pebble-flg":  flaggedproducer.Wrap(pebbleFlg, FlushIDKey),
			"pebble-drc":  &DummyScopedProducer{pebbleDrc},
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

// recognizedDBDir reports whether name is one of the database directories
// SupportedDBs creates directly under chaindataDir: the only directories
// dropAllDBs may remove.
func recognizedDBDir(name string) bool {
	switch name {
	case "leveldb-fsh", "leveldb-flg", "leveldb-drc", "pebble-fsh", "pebble-flg", "pebble-drc":
		return true
	default:
		return false
	}
}

// dropAllDBs removes the databases and the "unfinished" marker that this
// node's own first start can leave in a real, non-symlinked chaindataDir,
// and nothing else: a lost+found folder is always left alone, and so is
// anything else this function doesn't recognize by its exact name and
// type — it refuses instead, naming the unexpected path, rather than
// guess. This cleanup only ever runs for an unfinished first start
// (dropAllDBsIfInterrupted, or a failed attempt that has just written its
// own marker), never for an established, healthy node, so refusing here
// never affects a healthy start, a symlinked chaindataDir included.
//
// Nothing is removed until every entry has been checked, so a refusal never
// leaves a half-cleaned directory; and the marker itself is removed last,
// only once every other removal has already succeeded, so a cleanup that
// fails partway through still leaves chaindataDir correctly flagged as
// interrupted for the next start to retry.
func dropAllDBs(chaindataDir string) error {
	info, err := os.Lstat(chaindataDir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to clean up %s: it is a symlink", chaindataDir)
	}
	entries, err := os.ReadDir(chaindataDir)
	if err != nil {
		return err
	}
	var marker os.DirEntry
	var dbDirs []os.DirEntry
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case name == lostAndFound:
		case name == "unfinished":
			if entry.IsDir() {
				return fmt.Errorf("refusing to clean up %s: %s is a directory, not the marker file", chaindataDir, name)
			}
			marker = entry
		case recognizedDBDir(name):
			if !entry.IsDir() {
				return fmt.Errorf("refusing to clean up %s: %s is not a directory", chaindataDir, name)
			}
			dbDirs = append(dbDirs, entry)
		default:
			return fmt.Errorf("refusing to clean up %s: unexpected entry %s", chaindataDir, name)
		}
	}
	for _, entry := range dbDirs {
		if err := os.RemoveAll(path.Join(chaindataDir, entry.Name())); err != nil {
			return err
		}
	}
	if marker != nil {
		if err := os.Remove(path.Join(chaindataDir, marker.Name())); err != nil {
			return err
		}
	}
	// Only succeeds when chaindataDir is now actually empty, i.e. there was
	// no lost+found to keep it non-empty on purpose.
	_ = os.Remove(chaindataDir)
	return nil
}

func dropAllDBsIfInterrupted(chaindataDir string) error {
	if !isInterrupted(chaindataDir) {
		return nil
	}
	log.Info("Restarting genesis processing")
	return dropAllDBs(chaindataDir)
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
