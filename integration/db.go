package integration

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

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

// Inspection, directory creation and store opening share the same roots.
var dbBackends = map[multidb.TypeName]func(string, func(string) (int, int)) kvdb.IterableDBProducer{
	"leveldb-fsh": leveldb.NewProducer,
	"leveldb-flg": leveldb.NewProducer,
	"leveldb-drc": leveldb.NewProducer,
	"pebble-fsh":  pebble.NewProducer,
	"pebble-flg":  pebble.NewProducer,
	"pebble-drc":  pebble.NewProducer,
}

func validDBName(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && name != "." && !strings.ContainsRune(name, 0)
}

// Earlier releases also accepted a path, ".", ".." or no name at all as a
// database name. The backends don't list such a store, so it isn't part of the
// checks on chaindata.
func isUnlistedDBName(name string) bool {
	return !validDBName(name) && !strings.ContainsRune(name, 0)
}

type localDBProducer struct {
	kvdb.IterableDBProducer
	unlisted bool     // chaindata already held data when the producer was made
	warned   sync.Map // names
}

// Check the final name too. A formatted route can expand differently for
// every request, while the backend lists only its immediate children.
func (p *localDBProducer) OpenDB(name string) (kvdb.Store, error) {
	if !validDBName(name) {
		if !p.unlisted || !isUnlistedDBName(name) {
			return nil, fmt.Errorf("invalid database name %q: expected a single directory name", name)
		}
		// A template can expand to such a name, which no check before can see.
		if _, seen := p.warned.LoadOrStore(name, true); !seen {
			log.Warn("Opening a database that isn't checked", "name", name)
		}
	}
	return p.IterableDBProducer.OpenDB(name)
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

	// An unlisted store is only for data that exists: a first start must stay
	// inside the directories that it can inspect.
	state, err := inspectChainData(chaindataDir)
	unlisted := err == nil && !state.Empty

	raw := make(map[multidb.TypeName]kvdb.IterableDBProducer, len(dbBackends))
	for typ, create := range dbBackends {
		p := create(path.Join(chaindataDir, string(typ)), cacher)
		if metrics.Enabled {
			p = WrapDatabaseWithMetrics(p)
		}
		raw[typ] = &localDBProducer{IterableDBProducer: p, unlisted: unlisted}
	}
	return raw, map[multidb.TypeName]kvdb.FullDBProducer{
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
	for typ := range dbBackends {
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
