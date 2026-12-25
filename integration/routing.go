package integration

import (
	"errors"
	"fmt"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/cachedproducer"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/skipkeys"
)

type RoutingConfig struct {
	Table map[string]multidb.Route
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
func ReadFlushID(chaindataDir string, cfg DBsCacheConfig) ([]byte, error) {
	rawProducers, scopedProducers := SupportedDBs(chaindataDir, cfg)
	flushID, err := initialize(rawProducers, scopedProducers)
	for _, producer := range scopedProducers {
		err = errors.Join(err, producer.Close())
	}
	return flushID, err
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
