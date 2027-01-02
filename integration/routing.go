package integration

import (
	"errors"
	"fmt"
	"sync"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/cachedproducer"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/skipkeys"
)

type RoutingConfig struct {
	Table map[string]multidb.Route
}

// A failed lazy opener makes it unsafe to close a partially initialized pool.
// Track only real stores opened during the synchronous startup check, so even
// an initialization or close failure releases every other database.
type checkProducer struct {
	kvdb.IterableDBProducer
	closers []func() error
}

func (p *checkProducer) OpenDB(name string) (kvdb.Store, error) {
	db, err := p.IterableDBProducer.OpenDB(name)
	if err != nil {
		return nil, err
	}
	closeDB := sync.OnceValue(db.Close)
	p.closers = append(p.closers, closeDB)
	return &cachedproducer.StoreWithFn{Store: db, CloseFn: closeDB, DropFn: db.Drop}, nil
}

func (p *checkProducer) closeRemaining(err *error) {
	for _, closeDB := range p.closers {
		if closeErr := closeDB(); closeErr != nil && !errors.Is(*err, closeErr) {
			*err = errors.Join(*err, closeErr)
		}
	}
}

// initialize opens the databases, and returns the flush marker that they share.
func initialize(rawProducers map[multidb.TypeName]kvdb.IterableDBProducer, scopedProducers map[multidb.TypeName]kvdb.FullDBProducer) (flushID []byte, err error) {
	for typ, producer := range scopedProducers {
		flushID, err = producer.Initialize(rawProducers[typ].Names(), flushID)
		if err != nil {
			return nil, err
		}
	}
	return flushID, nil
}

// ReadFlushID returns the flush marker of the databases, or nil if they have none.
// It returns an error if a node wouldn't accept them, because they have different
// markers or weren't closed cleanly.
func ReadFlushID(chaindataDir string, cfg DBsCacheConfig) (id []byte, err error) {
	rawProducers, scopedProducers := SupportedDBs(chaindataDir, cfg)
	// A pool can contain both open stores and a failed lazy opener. Closing
	// the pool can then panic, while skipping it leaves the open stores locked.
	// Check the same markers directly and close only stores we actually opened.
	dbs := make(map[string]kvdb.Store)
	defer func() {
		for _, db := range dbs {
			err = errors.Join(err, db.Close())
		}
	}()
	for typ, producer := range rawProducers {
		if _, direct := scopedProducers[typ].(*DummyScopedProducer); direct {
			continue // direct databases have no flush marker
		}
		for _, name := range producer.Names() {
			db, err := producer.OpenDB(name)
			if err != nil {
				return nil, fmt.Errorf("open %s/%s: %w", typ, name, err)
			}
			dbs[string(typ)+"/"+name] = db
		}
	}
	return flushable.CheckDBsSynced(dbs, FlushIDKey, nil)
}

func MakeMultiProducer(rawProducers map[multidb.TypeName]kvdb.IterableDBProducer, scopedProducers map[multidb.TypeName]kvdb.FullDBProducer, cfg RoutingConfig) (kvdb.FullDBProducer, error) {
	if _, err := initialize(rawProducers, scopedProducers); err != nil {
		return nil, fmt.Errorf("failed to open existing databases: %v. Try to use 'db heal' to recover", err)
	}
	cachedProducers := make(map[multidb.TypeName]kvdb.FullDBProducer)
	for typ, producer := range scopedProducers {
		cachedProducers[typ] = cachedproducer.WrapAll(producer)
	}

	p, err := makeMultiProducer(cachedProducers, cfg)
	return p, err
}

func MakeDirectMultiProducer(rawProducers map[multidb.TypeName]kvdb.IterableDBProducer, cfg RoutingConfig) (kvdb.FullDBProducer, error) {
	dproducers := map[multidb.TypeName]kvdb.FullDBProducer{}
	for typ, producer := range rawProducers {
		dproducers[typ] = &DummyScopedProducer{producer}
	}
	return MakeMultiProducer(rawProducers, dproducers, cfg)
}

func makeMultiProducer(scopedProducers map[multidb.TypeName]kvdb.FullDBProducer, cfg RoutingConfig) (kvdb.FullDBProducer, error) {
	multi, err := multidb.NewProducer(scopedProducers, cfg.Table, TablesKey)
	if err != nil {
		return nil, fmt.Errorf("failed to construct multidb: %v", err)
	}

	err = multi.Verify()
	if err != nil {
		return nil, fmt.Errorf("incompatible chainstore DB layout: %v. Check that --db.preset matches the existing databases. To change their layout, make a backup of the data directory first, and then use 'db transform'", err)
	}
	return skipkeys.WrapAllProducer(multi, MetadataPrefix), nil
}
