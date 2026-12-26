package launcher

import (
	"errors"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip"
)

var (
	errDiskFull = errors.New("disk full")
	errRead     = errors.New("read failed")
)

// limitedWriter accepts a number of writes, and then fails.
type limitedWriter struct{ left int }

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.left == 0 {
		return 0, errDiskFull
	}
	w.left--
	return len(p), nil
}

// gzip writes its own header at once, and the rest of a small export when it is
// closed. An error at that point must not be lost.
func TestExportEventsReportsFailedClose(t *testing.T) {
	store := gossip.NewMemStore()
	defer store.Close()
	require.NoError(t, writeEvents(&limitedWriter{100}, true, store, 1, 0))
	require.ErrorIs(t, writeEvents(&limitedWriter{1}, true, store, 1, 0), errDiskFull)
}

type failingDB struct{ kvdb.Store }

func (failingDB) Close() error { return errDiskFull }

type failingIterator struct{ kvdb.Iterator }

func (failingIterator) Error() error { return errRead }

// Closing the database writes the last keys, so an error there must not be lost.
// The same goes for an error that ends the reading early.
func TestExportEvmKeysReportsErrors(t *testing.T) {
	noKeys := func() kvdb.Iterator { return memorydb.New().NewIterator(nil, nil) }
	require.NoError(t, copyEvmKeys(memorydb.New(), noKeys()))
	require.ErrorIs(t, copyEvmKeys(failingDB{memorydb.New()}, noKeys()), errDiskFull)
	require.ErrorIs(t, copyEvmKeys(memorydb.New(), failingIterator{noKeys()}), errRead)
}
