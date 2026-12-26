package launcher

import (
	"bytes"
	"compress/gzip"
	"errors"
	"flag"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/inter/pos"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/ethereum/go-ethereum/cmd/utils"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/stretchr/testify/require"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/cmd/cmdtest"
	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/integration"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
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
// deletesLeft, when deleteErr is also set, lets that many Delete calls
// succeed before deleteErr starts firing.
type tracesDB struct {
	kvdb.Store
	getErr, deleteErr, iterErr error
	onGet                      func()
	deletesLeft                int
}

func (db *tracesDB) Get(key []byte) ([]byte, error) {
	if db.onGet != nil {
		db.onGet()
	}
	if db.getErr != nil {
		return nil, db.getErr
	}
	return db.Store.Get(key)
}

func (db *tracesDB) Delete(key []byte) error {
	if db.deleteErr != nil {
		if db.deletesLeft > 0 {
			db.deletesLeft--
			return db.Store.Delete(key)
		}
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
	return store, producer.traces, saveTraces(t, store)
}

// saveTraces adds three blocks with one saved trace each.
func saveTraces(t *testing.T, store *gossip.Store) []common.Hash {
	store.SetBlockEpochState(iblockproc.BlockState{LastBlock: iblockproc.BlockCtx{Idx: 3}}, iblockproc.EpochState{
		Validators: pos.EqualWeightValidators([]idx.ValidatorID{1}, 1),
		Rules:      opera.FakeNetRules(),
	})
	hashes := make([]common.Hash, 3)
	for i := range hashes {
		tx := types.NewTransaction(uint64(i), common.Address{}, new(big.Int), 0, new(big.Int), nil)
		hashes[i] = tx.Hash()
		store.EvmStore().SetTx(tx.Hash(), tx)
		store.SetBlock(idx.Block(i+1), &inter.Block{Txs: []common.Hash{tx.Hash()}})
		require.NoError(t, store.TxTraceStore().SetTxTrace(tx.Hash(), []byte{byte(i + 1)}))
	}
	return hashes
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
		flags.String(utils.DataDirFlag.Name, t.TempDir(), "")
		require.NoError(t, flags.Parse(args))
		// it returns before it reads the config or opens a database
		require.Error(t, deleteTxTraces(cli.NewContext(app, flags, nil)), args)
	}
	from, to, err := parseBlockRange([]string{"5", "5"})
	require.NoError(t, err)
	require.Equal(t, []idx.Block{5, 5}, []idx.Block{from, to})
	from, to, err = parseBlockRange([]string{"5", "7"})
	require.NoError(t, err)
	require.Equal(t, []idx.Block{5, 7}, []idx.Block{from, to})
}

func TestExportTxTracesArgs(t *testing.T) {
	for _, args := range [][]string{{}, {"file", "1", "2", "3"}, {"file", "x"}, {"file", "1", "x"}, {"file", "200", "100"}, {"file", "4294967296"}} {
		_, _, _, err := parseExportArgs(args)
		require.Error(t, err, args)
	}
	for _, c := range []struct {
		args     []string
		from, to idx.Block
	}{
		{[]string{"file"}, 1, math.MaxUint32},
		{[]string{"file", "5"}, 5, math.MaxUint32},
		{[]string{"file", "5", "7"}, 5, 7},
	} {
		fn, from, to, err := parseExportArgs(c.args)
		require.NoError(t, err, c.args)
		require.Equal(t, "file", fn)
		require.Equal(t, []idx.Block{c.from, c.to}, []idx.Block{from, to}, c.args)
	}
}

func TestDeleteTraces(t *testing.T) {
	store, db, hashes := newTracesStore(t)
	db.getErr = errors.New("read failed")
	require.ErrorIs(t, deleteTraces(store, 1, 3), db.getErr)
	db.getErr, db.deleteErr = nil, errors.New("delete failed")
	require.ErrorIs(t, deleteTraces(store, 2, 3), db.deleteErr)
	require.ErrorContains(t, deleteTraces(store, 2, 3), "block 2,")
	db.deleteErr = nil
	require.ErrorContains(t, deleteTraces(store, 4, 5), "after the latest block 3")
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

// TestDeleteTracesFailsPartway proves that a failure partway through a range
// reports how many traces it managed to delete before it stopped, so the
// caller knows the command does not have to redo that part when it runs
// again.
func TestDeleteTracesFailsPartway(t *testing.T) {
	store, db, _ := newTracesStore(t)
	db.deleteErr, db.deletesLeft = errors.New("delete failed"), 1

	err := deleteTraces(store, 1, 3)
	require.ErrorIs(t, err, db.deleteErr)
	require.ErrorContains(t, err, "after 1 traces")
	require.Equal(t, 2, savedTraces(t, store))
}

// TestDeleteTracesCountsMissingBlocks proves that a block missing from the
// middle of the range is skipped and counted, not treated as a failure.
func TestDeleteTracesCountsMissingBlocks(t *testing.T) {
	cfg := gossip.LiteStoreConfig()
	cfg.TraceTransactions = true
	producer := &tracesProducer{DBProducer: memorydb.NewProducer("")}
	store := gossip.NewStore(producer, cfg)
	store.SetBlockEpochState(iblockproc.BlockState{LastBlock: iblockproc.BlockCtx{Idx: 3}}, iblockproc.EpochState{
		Validators: pos.EqualWeightValidators([]idx.ValidatorID{1}, 1),
		Rules:      opera.FakeNetRules(),
	})
	// block 2 is never stored: deleteTraces must count it as missing and
	// skip it instead of failing.
	for _, i := range []idx.Block{1, 3} {
		tx := types.NewTransaction(uint64(i), common.Address{}, new(big.Int), 0, new(big.Int), nil)
		store.EvmStore().SetTx(tx.Hash(), tx)
		store.SetBlock(i, &inter.Block{Txs: []common.Hash{tx.Hash()}})
		require.NoError(t, store.TxTraceStore().SetTxTrace(tx.Hash(), []byte{byte(i)}))
	}

	var missing interface{}
	prevHandler := log.Root().GetHandler()
	defer log.Root().SetHandler(prevHandler)
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Msg == "Deleting transaction traces done" {
			for i := 0; i+1 < len(r.Ctx); i += 2 {
				if r.Ctx[i] == "blocks not found" {
					missing = r.Ctx[i+1]
				}
			}
		}
		return prevHandler.Log(r)
	}))

	require.NoError(t, deleteTraces(store, 1, 3))
	require.Equal(t, 1, missing)
	require.Equal(t, 0, savedTraces(t, store))
}

// TestExportTraceToPipe proves exportTraceToFile's pipe/device path on a
// real named pipe: the export is written straight to it and read back by a
// concurrent reader, with no regular file ever created.
func TestExportTraceToPipe(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	fn := filepath.Join(t.TempDir(), "pipe")
	mkfifoForTest(t, fn)

	exportErr := make(chan error, 1)
	go func() { exportErr <- exportTraceToFile(fn, store, 1, 3) }()

	fh, err := os.Open(fn)
	require.NoError(t, err)
	data, err := io.ReadAll(fh)
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	require.NoError(t, <-exportErr)

	stream := rlp.NewStream(bytes.NewReader(data), 0)
	var got []common.Hash
	for {
		var trace TracePayload
		err := stream.Decode(&trace)
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		require.NotEmpty(t, trace.Traces)
		got = append(got, trace.Key)
	}
	// from block 1 to the latest one takes the "export everything" path,
	// which doesn't read in block order.
	require.ElementsMatch(t, hashes, got)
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

// exportedTraces returns the transactions in a file.
func exportedTraces(t *testing.T, fn string) (res []common.Hash) {
	fh, err := os.Open(fn)
	require.NoError(t, err)
	defer func() { require.NoError(t, fh.Close()) }()
	var r io.Reader = fh
	if strings.HasSuffix(fn, ".gz") {
		r, err = gzip.NewReader(fh)
		require.NoError(t, err)
	}
	stream := rlp.NewStream(r, 0)
	for {
		var trace TracePayload
		err := stream.Decode(&trace)
		if err == io.EOF {
			return res
		}
		require.NoError(t, err)
		require.NotEmpty(t, trace.Traces)
		res = append(res, trace.Key)
	}
}

func fileNames(t *testing.T, dir string) (res []string) {
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		res = append(res, entry.Name())
	}
	return res
}

func TestExportTraces(t *testing.T) {
	store, db, hashes := newTracesStore(t)
	export := func(from, to idx.Block) []common.Hash {
		fn := filepath.Join(t.TempDir(), "traces")
		require.NoError(t, exportTraceToFile(fn, store, from, to))
		require.NoError(t, exportTraceToFile(fn+".gz", store, from, to))
		require.Len(t, fileNames(t, filepath.Dir(fn)), 2)
		res := exportedTraces(t, fn)
		require.Equal(t, res, exportedTraces(t, fn+".gz"))
		return res
	}
	require.ElementsMatch(t, hashes, export(1, 3))
	require.ElementsMatch(t, hashes, export(0, math.MaxUint32))
	require.Equal(t, hashes[1:], export(2, math.MaxUint32))
	require.Equal(t, hashes[1:2], export(2, 2))
	require.Equal(t, hashes[:2], export(1, 2))

	// gzip writes its header at once, and the rest when it is closed
	require.ErrorIs(t, exportTraceGz(&fullWriter{0}, store, 1, 3), errFull)
	require.ErrorIs(t, exportTraceGz(&fullWriter{1}, store, 1, 3), errFull)
	require.ErrorIs(t, exportTraceTo(&fullWriter{0}, store, 1, 3), errFull)
	require.ErrorIs(t, exportTraceTo(&fullWriter{0}, store, 2, 3), errFull)
	dir := t.TempDir()
	if _, err := os.Stat("/dev/full"); err == nil {
		require.NoError(t, os.Symlink("/dev/full", filepath.Join(dir, "full.gz")))
		require.ErrorContains(t, exportTraceToFile(filepath.Join(dir, "full.gz"), store, 1, 3), "no space left")
	}

	// a failed export leaves no file
	dir = t.TempDir()
	db.getErr = errors.New("read failed")
	db.iterErr = db.getErr
	for _, name := range []string{"traces", "traces.gz"} {
		for from := idx.Block(1); from <= 2; from++ {
			err := exportTraceToFile(filepath.Join(dir, name), store, from, 3)
			require.ErrorIs(t, err, db.getErr)
			require.ErrorContains(t, err, "is not complete")
		}
	}
	require.Empty(t, fileNames(t, dir))
}

// TestExportTraceToFileCreateTempFails proves the export fails cleanly when
// its own temp file can't be created, such as when the destination
// directory doesn't exist.
func TestExportTraceToFileCreateTempFails(t *testing.T) {
	store, _, _ := newTracesStore(t)
	fn := filepath.Join(t.TempDir(), "missing-dir", "traces")
	require.Error(t, exportTraceToFile(fn, store, 1, 3))
}

// TestExportTracesKeepsFiles checks that an export never changes a file that
// was there before.
func TestExportTracesKeepsFiles(t *testing.T) {
	store, db, _ := newTracesStore(t)
	dir := t.TempDir()
	fn := filepath.Join(dir, "traces")
	old := []byte("an older export")
	require.NoError(t, os.WriteFile(fn, old, 0o600))
	check := func() {
		data, err := os.ReadFile(fn)
		require.NoError(t, err)
		require.Equal(t, old, data)
	}
	require.ErrorContains(t, exportTraceToFile(fn, store, 1, 3), "exists already")
	check()
	require.ErrorContains(t, exportTraceToFile(fn, store, 4, 5), "after the latest block 3")
	check()
	db.getErr, db.iterErr = errors.New("read failed"), errors.New("read failed")
	require.Error(t, exportTraceToFile(fn, store, 1, 3))
	require.Error(t, exportTraceToFile(fn, store, 2, 3))
	check()
	db.getErr, db.iterErr = nil, nil

	require.ErrorContains(t, exportTraceToFile(dir, store, 1, 3), "exists already")
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "link")); err == nil {
		require.ErrorContains(t, exportTraceToFile(filepath.Join(dir, "link"), store, 1, 3), "exists already")
		require.NoError(t, os.Remove(filepath.Join(dir, "link")))
	}
	require.Equal(t, []string{"traces"}, fileNames(t, dir))

	// a file that appears during the export
	db.onGet = func() { require.NoError(t, os.WriteFile(fn+"2", old, 0o600)) }
	require.ErrorContains(t, exportTraceToFile(fn+"2", store, 2, 3), "exists already")
	data, err := os.ReadFile(fn + "2")
	require.NoError(t, err)
	require.Equal(t, old, data)
}

// TestLinkOrRenameIfAbsentKeepsWinner proves the race that exportTraceToFile
// used to have is closed: even a file that appears for the target name right
// up to the moment the export is committed, after every earlier check has
// already passed, is kept, and the losing export's temp file is left in
// place instead of being discarded.
func TestLinkOrRenameIfAbsentKeepsWinner(t *testing.T) {
	dir := t.TempDir()
	fn := filepath.Join(dir, "traces")
	tmp := filepath.Join(dir, "traces.1.partial")
	require.NoError(t, os.WriteFile(tmp, []byte("the loser"), 0o600))

	// the race: fn is claimed only now, after every check this call could
	// have made has already passed.
	require.NoError(t, os.WriteFile(fn, []byte("the winner"), 0o600))

	require.ErrorContains(t, linkOrRenameIfAbsent(tmp, fn), "exists already")

	data, err := os.ReadFile(fn)
	require.NoError(t, err)
	require.Equal(t, []byte("the winner"), data)
	data, err = os.ReadFile(tmp)
	require.NoError(t, err)
	require.Equal(t, []byte("the loser"), data)
}

// TestLinkOrRenameIfAbsentGivesTheFileItsName proves the ordinary case: when
// nothing else has claimed fn, the temp file is given that name and the temp
// name itself stops existing.
func TestLinkOrRenameIfAbsentGivesTheFileItsName(t *testing.T) {
	dir := t.TempDir()
	fn := filepath.Join(dir, "traces")
	tmp := filepath.Join(dir, "traces.1.partial")
	require.NoError(t, os.WriteFile(tmp, []byte("the export"), 0o600))

	require.NoError(t, linkOrRenameIfAbsent(tmp, fn))

	data, err := os.ReadFile(fn)
	require.NoError(t, err)
	require.Equal(t, []byte("the export"), data)
	_, err = os.Lstat(tmp)
	require.True(t, os.IsNotExist(err))
}

// tracesFolder makes the databases of a stopped node with three saved traces.
func tracesFolder(t *testing.T) (dir string, cfg integration.DBsConfig, hashes []common.Hash) {
	dir = t.TempDir()
	chaindata := filepath.Join(dir, "chaindata")
	integration.MakeDBDirs(chaindata)
	cfg = integration.DefaultDBsConfig(func(v uint64) uint64 { return v }, 64)
	producers, _ := integration.SupportedDBs(chaindata, cfg.RuntimeCache)
	producer, err := integration.MakeDirectMultiProducer(producers, cfg.Routing)
	require.NoError(t, err)
	storeCfg := gossip.LiteStoreConfig()
	storeCfg.TraceTransactions = true
	store := gossip.NewStore(producer, storeCfg)
	hashes = saveTraces(t, store)
	store.FlushBlockEpochState()
	store.Close()
	for _, producer := range producers {
		require.NoError(t, clearDirtyFlags([]byte("stopped"), producer))
	}
	return dir, cfg, hashes
}

func TestTracesCommands(t *testing.T) {
	dir, _, hashes := tracesFolder(t)
	run := func(args ...string) (int, string) {
		cli := &testcli{Datadir: dir}
		cli.TestCmd = cmdtest.NewTestCmd(t, cli)
		cli.Run("opera-test", append([]string{"--datadir", dir}, args...)...)
		cli.WaitExit()
		return cli.ExitStatus(), cli.StderrText()
	}
	ok := func(args ...string) {
		code, out := run(args...)
		require.Zero(t, code, out)
	}
	fails := func(text string, args ...string) {
		code, out := run(args...)
		require.NotZero(t, code, out)
		require.Contains(t, out, text)
	}
	out := t.TempDir()
	file := func(name string) string { return filepath.Join(out, name) }

	ok("export", "txtraces", file("two.gz"), "1", "2")
	require.Equal(t, hashes[:2], exportedTraces(t, file("two.gz")))
	fails("exists already", "export", "txtraces", file("two.gz"), "2")
	fails("after the last block", "export", "txtraces", file("two.gz"), "200", "100")
	fails("after the latest block 3", "export", "txtraces", file("late"), "4")
	require.Equal(t, hashes[:2], exportedTraces(t, file("two.gz")))

	fails("are required", "delete", "txtraces")
	fails("after the latest block 3", "delete", "txtraces", "4", "5")
	ok("export", "txtraces", file("all"))
	require.ElementsMatch(t, hashes, exportedTraces(t, file("all")))
	ok("delete", "txtraces", "2", "2")
	ok("export", "txtraces", file("rest"), "1")
	require.ElementsMatch(t, []common.Hash{hashes[0], hashes[2]}, exportedTraces(t, file("rest")))
	require.ElementsMatch(t, []string{"two.gz", "all", "rest"}, fileNames(t, out))
}

// closeFails returns databases that can't be closed without an error.
type closeFails struct{ kvdb.IterableDBProducer }

type closeFailsDB struct{ kvdb.Store }

var errClose = errors.New("close failed")

func (p closeFails) OpenDB(name string) (kvdb.Store, error) {
	db, err := p.IterableDBProducer.OpenDB(name)
	return closeFailsDB{db}, err
}

func (db closeFailsDB) Close() error { return errors.Join(db.Store.Close(), errClose) }

func TestTracesCommandsReturnCloseErrors(t *testing.T) {
	dir, dbsCfg, hashes := tracesFolder(t)
	cfg := &config{DBs: dbsCfg, OperaStore: gossip.LiteStoreConfig()}
	producers := func() map[multidb.TypeName]kvdb.IterableDBProducer {
		res, _ := integration.SupportedDBs(filepath.Join(dir, "chaindata"), dbsCfg.RuntimeCache)
		return res
	}
	remove := func(store *gossip.Store) error { return deleteTraces(store, 1, 1) }
	failing := producers()
	for typ, producer := range failing {
		failing[typ] = closeFails{producer}
	}
	require.ErrorIs(t, withTracesFrom(failing, cfg, remove), errClose)

	// every database was closed, so they can be opened again
	require.NoError(t, withTracesFrom(producers(), cfg, func(store *gossip.Store) error {
		trace, err := store.TxTraceStore().GetTx(hashes[0])
		require.NoError(t, err)
		require.Nil(t, trace)
		require.Equal(t, 2, savedTraces(t, store))
		return nil
	}))
	errRun := errors.New("run failed")
	require.ErrorIs(t, withTracesFrom(producers(), cfg, func(*gossip.Store) error { return errRun }), errRun)
}
