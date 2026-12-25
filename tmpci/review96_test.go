package launcher

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/stretchr/testify/require"
	"github.com/syndtr/goleveldb/leveldb/opt"

	"github.com/Fantom-foundation/go-opera/integration"
)

func checkNodeAccepts(t *transformTest, r integration.RoutingConfig) error {
	return integration.CheckStateInitialized(t.chaindata, integration.DBsConfig{Routing: r,
		RuntimeCache: integration.DBsCacheConfig{Table: map[string]integration.DBCacheConfig{"": {Cache: 16 * opt.MiB, Fdlimit: 64}}}})
}

func markClean(t *transformTest) {
	for _, p := range makeUncheckedCachedDBsProducers(t.chaindata) {
		require.NoError(t, clearDirtyFlags([]byte("mark"), p))
	}
	require.NoError(t, checkNodeAccepts(t, integration.Pbl1RoutingConfig()))
}

// T1 (Y1)
func TestReviewMoveDoneButReportedFailed(t *testing.T) {
	t.Cleanup(func() { renameDB = os.Rename })
	for n := 1; ; n++ {
		test, count := newTransformTest(t, nil), 0
		renameDB = func(from, to string) error {
			count++
			if err := os.Rename(from, to); err != nil || count != n {
				return err
			}
			return errors.New("connection lost")
		}
		err := transformDBs(test.cfg)
		if count < n {
			require.NoError(t, err)
			return
		}
		var left []string
		for _, p := range []string{"*/evm-data", "transform/*/*/evm-data", "leveldb-fsh/main", "transform/*/leveldb-fsh/main"} {
			found, _ := filepath.Glob(filepath.Join(test.chaindata, p))
			left = append(left, found...)
		}
		require.NotEmpty(t, left, "move %d: no copy of evm-data is left", n)
	}
}

// T2 (Y2)
func TestReviewKillAfterLastMove(t *testing.T) {
	test := newTransformTest(t, nil)
	markClean(test)
	replaced := path.Join(integration.TransformDir(test.chaindata), "replaced")
	t.Cleanup(func() { renameDB = os.Rename })
	renameDB = func(from, to string) error {
		err := os.Rename(from, to)
		if to == replaced {
			panic("kill")
		}
		return err
	}
	require.Panics(t, func() { _ = transformDBs(test.cfg) })
	renameDB = os.Rename
	require.NoError(t, transformDBs(test.cfg))
	require.NoError(t, checkNodeAccepts(test, test.cfg.DBs.Routing))
}

// T3 (Y5)
func TestReviewSymlinkedDB(t *testing.T) {
	test := newTransformTest(t, nil)
	db := dbPath(test.chaindata, multidb.DBLocator{Type: "pebble-drc", Name: "evm-data"})
	other := path.Join(t.TempDir(), "evm-data")
	require.NoError(t, os.Rename(db, other))
	require.NoError(t, os.Symlink(other, db))
	require.Error(t, transformDBs(test.cfg))
}

// T4 (Y8)
func TestReviewDirtyDBs(t *testing.T) {
	test := newTransformTest(t, nil)
	markClean(test)
	db, err := makeUncheckedCachedDBsProducers(test.chaindata)["pebble-fsh"].OpenDB("main")
	require.NoError(t, err)
	require.NoError(t, db.Put(integration.FlushIDKey, []byte{flushable.DirtyPrefix, 1}))
	require.NoError(t, db.Close())
	require.Error(t, transformDBs(test.cfg))
}

// T5 (Y12)
func TestReviewLeftoverProbe(t *testing.T) {
	test := newTransformTest(t, nil)
	markClean(test)
	require.NoError(t, os.Mkdir(path.Join(test.chaindata, "leveldb-fsh", "transform-probe"), 0700))
	require.NoError(t, transformDBs(test.cfg))
	require.NoError(t, checkNodeAccepts(test, test.cfg.DBs.Routing))
}
