package launcher

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/stretchr/testify/require"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
)

// TestBlockNumberOverflowIsDetected verifies that block numbers exceeding
// idx.Block (uint32) are rejected with an error rather than silently truncated.
func TestBlockNumberOverflowIsDetected(t *testing.T) {
	_, err := parseBlockNumber("4294967296") // 2^32, overflows uint32
	require.Error(t, err)

	n, err := parseBlockNumber("100")
	require.NoError(t, err)
	require.Equal(t, uint32(100), n)

	n, err = parseBlockNumber("0")
	require.NoError(t, err)
	require.Equal(t, uint32(0), n)
}

// tracesDB is the database of the saved traces. Its calls fail with err.
type tracesDB struct {
	kvdb.Store
	getErr, deleteErr, iterErr error
}

func (db *tracesDB) Get(key []byte) ([]byte, error) {
	if db.getErr != nil {
		return nil, db.getErr
	}
	return db.Store.Get(key)
}

func (db *tracesDB) Delete(key []byte) error {
	if db.deleteErr != nil {
		return db.deleteErr
	}
	return db.Store.Delete(key)
}

func (db *tracesDB) NewIterator(prefix, start []byte) kvdb.Iterator {
	return &tracesIterator{db.Store.NewIterator(prefix, start), db.iterErr}
}

type tracesIterator struct {
	kvdb.Iterator
	err error
}

func (it *tracesIterator) Next() bool   { return it.err == nil && it.Iterator.Next() }
func (it *tracesIterator) Error() error { return it.err }

type tracesProducer struct {
	kvdb.DBProducer
	traces *tracesDB
}

func (p *tracesProducer) NotFlushedSizeEst() int { return 0 }
func (p *tracesProducer) Flush([]byte) error     { return nil }
func (p *tracesProducer) OpenDB(name string) (kvdb.Store, error) {
	db, err := p.DBProducer.OpenDB(name)
	if name == "gossip/t" {
		p.traces = &tracesDB{Store: db}
		return p.traces, err
	}
	return db, err
}

// newTracesStore returns a store with one saved trace in each of three blocks.
func newTracesStore(t *testing.T) (*gossip.Store, *tracesDB, []common.Hash) {
	cfg := gossip.LiteStoreConfig()
	cfg.TraceTransactions = true
	producer := &tracesProducer{DBProducer: memorydb.NewProducer("")}
	store := gossip.NewStore(producer, cfg)
	store.SetBlockEpochState(iblockproc.BlockState{LastBlock: iblockproc.BlockCtx{Idx: 3}}, iblockproc.EpochState{})
	hashes := make([]common.Hash, 3)
	for i := range hashes {
		tx := types.NewTransaction(uint64(i), common.Address{}, new(big.Int), 0, new(big.Int), nil)
		hashes[i] = tx.Hash()
		store.EvmStore().SetTx(tx.Hash(), tx)
		store.SetBlock(idx.Block(i+1), &inter.Block{Txs: []common.Hash{tx.Hash()}})
		require.NoError(t, store.TxTraceStore().SetTxTrace(tx.Hash(), []byte{byte(i + 1)}))
	}
	return store, producer.traces, hashes
}

func savedTraces(t *testing.T, store *gossip.Store) int {
	count := 0
	require.NoError(t, store.TxTraceStore().ForEachTxtrace(func(common.Hash, []byte) bool {
		count++
		return true
	}))
	return count
}

func TestDeleteTxTracesNeedsRange(t *testing.T) {
	for _, args := range [][]string{{}, {"1"}, {"1", "2", "3"}, {"x", "2"}, {"1", "x"}, {"2", "1"}, {"1", "4294967296"}} {
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		require.NoError(t, flags.Parse(args))
		// it returns before it reads the config or opens a database
		require.Error(t, deleteTxTraces(cli.NewContext(app, flags, nil)), args)
	}
	from, to, err := parseBlockRange([]string{"5", "5"})
	require.NoError(t, err)
	require.Equal(t, []idx.Block{5, 5}, []idx.Block{from, to})
}

func TestDeleteTraces(t *testing.T) {
	store, db, hashes := newTracesStore(t)
	db.getErr = errors.New("read failed")
	require.ErrorIs(t, deleteTraces(store, 1, 3), db.getErr)
	db.getErr, db.deleteErr = nil, errors.New("delete failed")
	require.ErrorIs(t, deleteTraces(store, 1, 3), db.deleteErr)
	db.deleteErr = nil
	require.Equal(t, 3, savedTraces(t, store))

	require.NoError(t, deleteTraces(store, 2, 2))
	require.Equal(t, 2, savedTraces(t, store))
	trace, err := store.TxTraceStore().GetTx(hashes[1])
	require.NoError(t, err)
	require.Nil(t, trace)
	// a last block after the latest one
	require.NoError(t, deleteTraces(store, 2, math.MaxUint32))
	require.Equal(t, 1, savedTraces(t, store))
}

// fullWriter only has space for the first writes.
type fullWriter struct{ writes int }

var errFull = errors.New("no space")

func (w *fullWriter) Write(data []byte) (int, error) {
	if w.writes == 0 {
		return 0, errFull
	}
	w.writes--
	return len(data), nil
}

func TestExportTraces(t *testing.T) {
	store, db, hashes := newTracesStore(t)
	export := func(from, to idx.Block) (res []common.Hash) {
		var buf bytes.Buffer
		require.NoError(t, exportTraceTo(&buf, store, from, to))
		stream := rlp.NewStream(&buf, 0)
		for {
			var trace TracePayload
			err := stream.Decode(&trace)
			if err == io.EOF {
				return res
			}
			require.NoError(t, err)
			res = append(res, trace.Key)
		}
	}
	require.ElementsMatch(t, hashes, export(1, 3))
	require.ElementsMatch(t, hashes, export(0, math.MaxUint32))
	require.Equal(t, hashes[1:], export(2, math.MaxUint32))
	require.Equal(t, hashes[1:2], export(2, 2))

	dir := t.TempDir()
	for _, name := range []string{"traces", "traces.gz"} {
		require.NoError(t, exportTraceToFile(filepath.Join(dir, name), store, 1, 3))
	}
	db.getErr = errors.New("read failed")
	db.iterErr = db.getErr
	for _, name := range []string{"traces", "traces.gz"} {
		for from := idx.Block(1); from <= 2; from++ {
			err := exportTraceToFile(filepath.Join(dir, name), store, from, 3)
			require.ErrorIs(t, err, db.getErr)
			require.ErrorContains(t, err, "is not complete")
		}
	}
	db.getErr, db.iterErr = nil, nil
	// gzip writes its header at once, and the rest when it is closed
	require.ErrorIs(t, exportTraceGz(&fullWriter{0}, store, 1, 3), errFull)
	require.ErrorIs(t, exportTraceGz(&fullWriter{1}, store, 1, 3), errFull)
	if _, err := os.Stat("/dev/full"); err == nil {
		require.NoError(t, os.Symlink("/dev/full", filepath.Join(dir, "full.gz")))
		require.ErrorContains(t, exportTraceToFile(filepath.Join(dir, "full.gz"), store, 1, 3), "no space left")
	}
}
