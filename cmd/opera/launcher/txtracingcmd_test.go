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
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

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

// Block indexes span the full uint64 range.
func TestBlockNumberOverflowIsDetected(t *testing.T) {
	_, err := parseBlockNumber("18446744073709551616")
	require.Error(t, err)

	for input, want := range map[string]idx.Block{
		"0": 0, "100": 100, "4294967296": 1 << 32, "18446744073709551615": math.MaxUint64,
	} {
		n, err := parseBlockNumber(input)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
}

// tracesDB injects failures after the specified number of successful writes
// or deletes, or on the next read, presence check or iteration.
type tracesDB struct {
	kvdb.Store
	getErr, hasErr, putErr, deleteErr, iterErr error
	onGet                                      func()
	putsLeft, deletesLeft                      int
}

func (db *tracesDB) Put(key, value []byte) error {
	if db.putErr != nil {
		if db.putsLeft == 0 {
			return db.putErr
		}
		db.putsLeft--
	}
	return db.Store.Put(key, value)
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

func (db *tracesDB) Has(key []byte) (bool, error) {
	if db.hasErr != nil {
		return false, db.hasErr
	}
	return db.Store.Has(key)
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

// tracePayload makes a distinct TracePayload for tests, keyed and filled by i.
func tracePayload(i byte, size int) TracePayload {
	return TracePayload{Key: common.Hash{i}, Traces: bytes.Repeat([]byte{i}, size)}
}

// encodedLen returns the exact RLP-encoded byte length of p.
func encodedLen(t *testing.T, p TracePayload) int {
	var buf bytes.Buffer
	require.NoError(t, rlp.Encode(&buf, p))
	return buf.Len()
}

// writeTraceFile RLP-encodes each payload in order, concatenated, optionally
// gzipped, to a new file.
func writeTraceFile(t *testing.T, dir, name string, gz bool, payloads ...TracePayload) string {
	fn := filepath.Join(dir, name)
	fh, err := os.Create(fn)
	require.NoError(t, err)
	defer func() { require.NoError(t, fh.Close()) }()
	var w io.Writer = fh
	var gzw *gzip.Writer
	if gz {
		gzw = gzip.NewWriter(fh)
		w = gzw
	}
	for _, p := range payloads {
		require.NoError(t, rlp.Encode(w, p))
	}
	if gzw != nil {
		require.NoError(t, gzw.Close())
	}
	return fn
}

func newEmptyTracesStore() *gossip.Store {
	cfg := gossip.LiteStoreConfig()
	cfg.TraceTransactions = true
	producer := &tracesProducer{DBProducer: memorydb.NewProducer("")}
	return gossip.NewStore(producer, cfg)
}

func TestImportTraceWriteFailure(t *testing.T) {
	store, db, _ := newTracesStore(t)
	defer store.Close()
	first, second := tracePayload(7, 1), tracePayload(8, 2)
	fn := writeTraceFile(t, t.TempDir(), "traces.gz", true, first, second)
	db.putErr, db.putsLeft = errors.New("trace write failed"), 1
	err := importTraceFile(fn, store, maxImportStreamSize)
	require.ErrorIs(t, err, db.putErr)
	require.ErrorContains(t, err, "after importing 1 trace(s)")
	require.ErrorContains(t, err, second.Key.Hex())
	raw, ok, err := store.TxTraceStore().LookupTx(first.Key)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, first.Traces, raw)
	_, ok, err = store.TxTraceStore().LookupTx(second.Key)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestImportTraceInputs(t *testing.T) {
	store := newEmptyTracesStore()
	defer store.Close()
	dir := t.TempDir()
	require.ErrorIs(t, importTraceFile(filepath.Join(dir, "absent"), store, maxImportStreamSize), os.ErrNotExist)
	require.Error(t, importTraceFile(dir, store, maxImportStreamSize))
	for _, name := range []string{"empty", "empty.gz"} {
		fn := writeTraceFile(t, dir, name, strings.HasSuffix(name, ".gz"))
		require.NoError(t, importTraceFile(fn, store, maxImportStreamSize))
		require.Equal(t, 0, savedTraces(t, store))
		require.NoError(t, os.WriteFile(fn, []byte{0xff}, 0600))
		require.Error(t, importTraceFile(fn, store, maxImportStreamSize))
	}
	first, last := tracePayload(1, 2), tracePayload(1, 4)
	fn := writeTraceFile(t, dir, "duplicate", false, first, last)
	require.NoError(t, importTraceFile(fn, store, maxImportStreamSize))
	require.Equal(t, 1, savedTraces(t, store))
	raw, err := store.TxTraceStore().GetTx(first.Key)
	require.NoError(t, err)
	require.Equal(t, last.Traces, raw)
}

type interruptAtEOF chan os.Signal

func (interrupt interruptAtEOF) Read([]byte) (int, error) {
	interrupt <- os.Interrupt
	return 0, io.EOF
}

func TestTraceImportInterruption(t *testing.T) {
	store := newEmptyTracesStore()
	defer store.Close()
	record := tracePayload(5, 2)
	data, err := rlp.EncodeToBytes(record)
	require.NoError(t, err)
	stop := make(interruptAtEOF, 1)
	stop <- os.Interrupt
	err = importTraceRecords(bytes.NewReader(data), store, maxImportStreamSize, stop)
	require.ErrorContains(t, err, "interrupted after importing 0 trace(s)")
	require.Zero(t, savedTraces(t, store))
	// A signal can arrive while the final read is waiting for EOF.
	err = importTraceRecords(io.MultiReader(bytes.NewReader(data), stop), store, maxImportStreamSize, stop)
	require.ErrorContains(t, err, "interrupted after importing 1 trace(s)")
	raw, err := store.TxTraceStore().GetTx(record.Key)
	require.NoError(t, err)
	require.Equal(t, record.Traces, raw)
}

func TestTraceGzipIncompleteOnReadFailure(t *testing.T) {
	var w bytes.Buffer
	failure := errors.New("read failed after one trace")
	err := exportTraceGz(&w, func(output io.Writer) error {
		require.NoError(t, rlp.Encode(output, tracePayload(2, 3)))
		return failure
	})
	require.ErrorIs(t, err, failure)
	reader, err := gzip.NewReader(&w)
	require.NoError(t, err)
	defer func() { _ = reader.Close() }()
	_, err = io.ReadAll(reader)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
}

func TestTraceRecordLimit(t *testing.T) {
	// Include both one-byte RLP forms, the list header transition, and the
	// short/long string boundary. Compare with the real encoder.
	for _, size := range []int{0, 1, 21, 22, 55, 56, 255, 256, 65536} {
		for _, b := range []byte{1, 0x80} {
			record := tracePayload(b, size)
			want, err := rlp.EncodeToBytes(record)
			require.NoError(t, err)
			limit := uint64(len(want))
			var w bytes.Buffer
			require.ErrorContains(t, writeTraceRecord(&w, record, limit-1), "import limit")
			require.Empty(t, w.Bytes())
			require.NoError(t, writeTraceRecord(&w, record, limit))
			require.Equal(t, want, w.Bytes())
		}
	}
}

func TestTraceExportRecordLimit(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	data, err := rlp.EncodeToBytes(TracePayload{hashes[0], []byte{1}})
	require.NoError(t, err)
	limit := uint64(len(data))
	for _, tc := range []struct {
		name   string
		bounds *traceRange
	}{
		{"all", nil}, {"range", &traceRange{1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"backup", "backup.gz"} {
				dir := t.TempDir()
				fn := filepath.Join(dir, name)
				require.ErrorContains(t, exportTraceToFileWithLimit(fn, store, tc.bounds, limit-1), "import limit")
				require.Empty(t, fileNames(t, dir))
				require.NoError(t, exportTraceToFileWithLimit(fn, store, tc.bounds, limit))
				require.ElementsMatch(t, hashes, exportedTraces(t, fn))
			}
		})
	}
}

func TestTraceCommandsRequireState(t *testing.T) {
	store := newEmptyTracesStore()
	defer store.Close()
	dir := t.TempDir()
	for _, bounds := range []*traceRange{nil, {0, 0}} {
		err := exportTraceToFile(filepath.Join(dir, "output"), store, bounds)
		require.ErrorContains(t, err, "latest block state is missing")
	}
	require.Empty(t, fileNames(t, dir))
	require.ErrorContains(t, deleteTraces(store, 0, 0), "latest block state is missing")
}

func TestTraceImportRejectsMalformedKey(t *testing.T) {
	store := newEmptyTracesStore()
	defer store.Close()
	for _, size := range []int{0, common.HashLength - 1, common.HashLength + 1} {
		data, err := rlp.EncodeToBytes([][]byte{make([]byte, size), {7}})
		require.NoError(t, err)
		fn := filepath.Join(t.TempDir(), "traces")
		require.NoError(t, os.WriteFile(fn, data, 0600))
		require.ErrorContains(t, importTraceFile(fn, store, maxImportStreamSize), "after importing 0 trace(s)")
		require.Zero(t, savedTraces(t, store))
	}
}

// TestImportTraceFileRecordsTogetherExceedLimit proves the per-record limit
// lets two records import successfully even though their combined size is
// over the limit, as long as neither record alone is. The limit is
// len1+len2-1, not max(len1,len2): with the limit equal to one record's own
// length, the remaining budget would hit exactly zero after the first
// record — that's TestImportTraceFileLimitEndsExactlyBetweenRecords's case,
// where the old, single-stream-for-the-whole-file code doesn't fail at all;
// it silently stops after one record and reports success. len1+len2-1
// leaves a nonzero but insufficient remainder instead, so the old code
// would fail loudly, with "rlp: value size exceeds available input length".
func TestImportTraceFileRecordsTogetherExceedLimit(t *testing.T) {
	p1, p2 := tracePayload(1, 40), tracePayload(2, 40)
	len1, len2 := encodedLen(t, p1), encodedLen(t, p2)
	limit := uint64(len1 + len2 - 1)
	require.Greater(t, int(limit), max(len1, len2), "test setup: the limit must exceed either record alone")
	require.Less(t, int(limit), len1+len2, "test setup: the limit must be below the combined size")

	store := newEmptyTracesStore()
	fn := writeTraceFile(t, t.TempDir(), "traces", false, p1, p2)
	require.NoError(t, importTraceFile(fn, store, limit))
	require.Equal(t, 2, savedTraces(t, store))
}

// TestImportTraceFileLimitEndsExactlyBetweenRecords proves the rare case
// where the limit's budget runs out exactly at a record boundary: the
// import still reads the next record instead of mistaking the boundary for
// the end of the file and silently reporting success with it missing. Both
// payloads are the same size, so one record's own length is exactly where
// the old single whole-file stream's budget would have run out after the
// first record.
func TestImportTraceFileLimitEndsExactlyBetweenRecords(t *testing.T) {
	p1, p2 := tracePayload(1, 40), tracePayload(2, 40)
	len1, len2 := encodedLen(t, p1), encodedLen(t, p2)
	require.Equal(t, len1, len2, "test setup: both records must be the same size")

	store := newEmptyTracesStore()
	fn := writeTraceFile(t, t.TempDir(), "traces", false, p1, p2)
	require.NoError(t, importTraceFile(fn, store, uint64(len1)))
	require.Equal(t, 2, savedTraces(t, store))
	trace, err := store.TxTraceStore().GetTx(p2.Key)
	require.NoError(t, err)
	require.Equal(t, p2.Traces, trace)
}

// TestImportTraceFileTruncatedGzFails proves a .gz file cut off exactly
// between two records makes the import fail, rather than reporting success
// having imported only the one record before the cut, and that the record
// successfully imported before the cut stays imported. gzw.Flush ends the
// first record's compressed data at a deflate block boundary, so truncating
// there (not at an arbitrary byte) cuts exactly between records 1 and 2.
func TestImportTraceFileTruncatedGzFails(t *testing.T) {
	dir := t.TempDir()
	fn := filepath.Join(dir, "traces.gz")
	fh, err := os.Create(fn)
	require.NoError(t, err)
	gzw := gzip.NewWriter(fh)
	require.NoError(t, rlp.Encode(gzw, tracePayload(1, 200)))
	require.NoError(t, gzw.Flush())
	cut, err := fh.Seek(0, io.SeekCurrent)
	require.NoError(t, err)
	require.NoError(t, rlp.Encode(gzw, tracePayload(2, 200)))
	require.NoError(t, rlp.Encode(gzw, tracePayload(3, 200)))
	require.NoError(t, gzw.Close())
	require.NoError(t, fh.Close())
	require.NoError(t, os.Truncate(fn, cut))

	store := newEmptyTracesStore()
	require.Error(t, importTraceFile(fn, store, maxImportStreamSize))
	require.Equal(t, 1, savedTraces(t, store))
}

func TestImportTraceFileRejectsOversizedRecord(t *testing.T) {
	first, tooLarge := tracePayload(1, 8), tracePayload(2, 200)
	file := writeTraceFile(t, t.TempDir(), "traces", false, first, tooLarge)
	store := newEmptyTracesStore()
	err := importTraceFile(file, store, uint64(encodedLen(t, tooLarge)-1))
	require.ErrorContains(t, err, "after importing 1 trace(s)")
	require.Equal(t, 1, savedTraces(t, store))
	got, err := store.TxTraceStore().GetTx(first.Key)
	require.NoError(t, err)
	require.Equal(t, first.Traces, got)
}

func TestDeleteTxTracesNeedsRange(t *testing.T) {
	for _, args := range [][]string{{}, {"1"}, {"1", "2", "3"}, {"x", "2"}, {"1", "x"}, {"2", "1"}, {"1", "18446744073709551616"}} {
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
	for _, args := range [][]string{{}, {""}, {"", "1"}, {"", "1", "2"}, {"file", "1", "2", "3"}, {"file", "x"}, {"file", "1", "x"}, {"file", "200", "100"}, {"file", "18446744073709551616"}} {
		_, _, err := parseExportArgs(args)
		require.Error(t, err, args)
	}
	for _, c := range []struct {
		args   []string
		bounds *traceRange
	}{
		{[]string{"file"}, nil},
		{[]string{"file", "0"}, &traceRange{0, math.MaxUint64}},
		{[]string{"file", "0", "0"}, &traceRange{0, 0}},
		{[]string{"file", "5"}, &traceRange{5, math.MaxUint64}},
		{[]string{"file", "4294967296"}, &traceRange{1 << 32, math.MaxUint64}},
		{[]string{"file", "5", "7"}, &traceRange{5, 7}},
	} {
		fn, bounds, err := parseExportArgs(c.args)
		require.NoError(t, err, c.args)
		require.Equal(t, "file", fn)
		require.Equal(t, c.bounds, bounds, c.args)
	}
}

func TestTraceGenesisRange(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	state, epoch := store.GetBlockEpochState()
	state.LastBlock.Idx = 0
	store.SetBlockEpochState(state, epoch)
	dir := t.TempDir()
	// A trace store populated by import can contain traces even at height 0.
	all := filepath.Join(dir, "all")
	_, bounds, err := parseExportArgs([]string{all})
	require.NoError(t, err)
	require.NoError(t, exportTraceToFile(all, store, bounds))
	require.ElementsMatch(t, hashes, exportedTraces(t, all))
	genesis := filepath.Join(dir, "genesis")
	require.NoError(t, exportTraceToFile(genesis, store, &traceRange{0, 0}))
	require.Empty(t, exportedTraces(t, genesis))
	require.NoError(t, deleteTraces(store, 0, 0))
	for _, bounds := range [][]string{{"1"}, {"1", "1"}} {
		fn := filepath.Join(dir, "past-tip")
		_, selected, err := parseExportArgs(append([]string{fn}, bounds...))
		require.NoError(t, err)
		require.ErrorContains(t, exportTraceToFile(fn, store, selected), "after the latest block 0")
		require.NoFileExists(t, fn)
	}
	require.ErrorContains(t, deleteTraces(store, 1, 1), "after the latest block 0")
	require.Equal(t, 3, savedTraces(t, store))
}

func TestTraceRangeExcludesUnreferencedEntries(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	require.NoError(t, store.TxTraceStore().RemoveTxTrace(hashes[1]))
	unrelated := tracePayload(7, 3)
	require.NoError(t, store.TxTraceStore().SetTxTrace(unrelated.Key, unrelated.Traces))
	for _, bounds := range [][2]idx.Block{{1, 2}, {1, 3}, {0, math.MaxUint64}} {
		fn := filepath.Join(t.TempDir(), "range.gz")
		require.NoError(t, exportTraceToFile(fn, store, &traceRange{bounds[0], bounds[1]}))
		want := []common.Hash{hashes[0]}
		if bounds[1] >= 3 {
			want = append(want, hashes[2])
		}
		require.Equal(t, want, exportedTraces(t, fn))
	}
	require.NoError(t, deleteTraces(store, 0, math.MaxUint64))
	data, ok, err := store.TxTraceStore().LookupTx(unrelated.Key)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, unrelated.Traces, data)
	require.Equal(t, 1, savedTraces(t, store))
}

func TestTraceTransactionKeyMismatch(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	store.EvmStore().SetTx(hashes[1], store.EvmStore().GetTx(hashes[2]))
	t.Run("export", func(t *testing.T) {
		dir := t.TempDir()
		err := exportTraceToFile(filepath.Join(dir, "range"), store, &traceRange{1, 2})
		require.ErrorContains(t, err, "block 2")
		require.ErrorContains(t, err, hashes[1].Hex())
		require.ErrorContains(t, err, hashes[2].Hex())
		require.Empty(t, fileNames(t, dir))
	})
	t.Run("delete", func(t *testing.T) {
		err := deleteTraces(store, 1, 2)
		require.ErrorContains(t, err, "stopped at block 2")
		require.ErrorContains(t, err, "after 1 traces were deleted")
		require.ErrorContains(t, err, hashes[1].Hex())
		require.ErrorContains(t, err, hashes[2].Hex())
		for i, id := range hashes {
			raw, present, err := store.TxTraceStore().LookupTx(id)
			require.NoError(t, err)
			require.Equal(t, i != 0, present)
			if present {
				require.Equal(t, []byte{byte(i + 1)}, raw)
			}
		}
	})
}

func TestTraceRangeAboveUint32(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	tip := idx.Block(math.MaxUint64)
	state, epoch := store.GetBlockEpochState()
	state.LastBlock.Idx = tip
	store.SetBlockEpochState(state, epoch)
	// A missing final block must also stop the scan before the counter wraps.
	missing := filepath.Join(t.TempDir(), "missing")
	require.NoError(t, exportTraceToFile(missing, store, &traceRange{tip, tip}))
	require.Empty(t, exportedTraces(t, missing))
	require.NoError(t, deleteTraces(store, tip, tip))
	require.Equal(t, 3, savedTraces(t, store))
	store.SetBlock(tip, &inter.Block{Txs: []common.Hash{hashes[1]}})
	_, bounds, err := parseExportArgs([]string{"all"})
	require.NoError(t, err)
	require.Nil(t, bounds)
	last, err := limitRange(store, 0, math.MaxUint64)
	require.NoError(t, err)
	require.Equal(t, tip, last)
	dir := t.TempDir()
	all := filepath.Join(dir, "all")
	require.NoError(t, exportTraceToFile(all, store, bounds))
	require.ElementsMatch(t, hashes, exportedTraces(t, all))

	_, bounds, err = parseExportArgs([]string{"last", "18446744073709551615"})
	require.NoError(t, err)
	file := filepath.Join(dir, "last")
	require.NoError(t, exportTraceToFile(file, store, bounds))
	require.Equal(t, []common.Hash{hashes[1]}, exportedTraces(t, file))
	require.NoError(t, deleteTraces(store, tip, tip))
	require.Equal(t, 2, savedTraces(t, store))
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

func TestDeleteTracesStopsInsideBlock(t *testing.T) {
	store, db, hashes := newTracesStore(t)
	defer store.Close()
	store.SetBlock(1, &inter.Block{Txs: hashes[:2]})
	db.deleteErr, db.deletesLeft = errors.New("second delete failed"), 1

	err := deleteTraces(store, 1, 1)
	require.ErrorIs(t, err, db.deleteErr)
	require.ErrorContains(t, err, "block 1, tx "+hashes[1].Hex()+", after 1 traces")
	_, present, err := store.TxTraceStore().LookupTx(hashes[0])
	require.NoError(t, err)
	require.False(t, present)
	value, present, err := store.TxTraceStore().LookupTx(hashes[1])
	require.NoError(t, err)
	require.True(t, present)
	require.Equal(t, []byte{2}, value)

	db.deleteErr = nil
	require.NoError(t, deleteTraces(store, 1, 1))
	_, present, err = store.TxTraceStore().LookupTx(hashes[1])
	require.NoError(t, err)
	require.False(t, present)
	require.Equal(t, 1, savedTraces(t, store))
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

// TestExportTraceCountsMissingBlocks proves that a range export skips and
// counts a block missing from the middle of the range, instead of failing or
// silently leaving it out of the reported count. Every explicit range uses
// the block scan, even if it includes the latest block.
func TestExportTraceCountsMissingBlocks(t *testing.T) {
	cfg := gossip.LiteStoreConfig()
	cfg.TraceTransactions = true
	producer := &tracesProducer{DBProducer: memorydb.NewProducer("")}
	store := gossip.NewStore(producer, cfg)
	store.SetBlockEpochState(iblockproc.BlockState{LastBlock: iblockproc.BlockCtx{Idx: 3}}, iblockproc.EpochState{
		Validators: pos.EqualWeightValidators([]idx.ValidatorID{1}, 1),
		Rules:      opera.FakeNetRules(),
	})
	// block 2 is never stored: the export must count it as missing and skip
	// it instead of failing.
	var want []common.Hash
	for _, i := range []idx.Block{1, 3} {
		tx := types.NewTransaction(uint64(i), common.Address{}, new(big.Int), 0, new(big.Int), nil)
		store.EvmStore().SetTx(tx.Hash(), tx)
		store.SetBlock(i, &inter.Block{Txs: []common.Hash{tx.Hash()}})
		require.NoError(t, store.TxTraceStore().SetTxTrace(tx.Hash(), []byte{byte(i)}))
		if i == 1 {
			want = append(want, tx.Hash())
		}
	}

	var missing interface{}
	prevHandler := log.Root().GetHandler()
	defer log.Root().SetHandler(prevHandler)
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Msg == "Exported transaction traces" {
			for i := 0; i+1 < len(r.Ctx); i += 2 {
				if r.Ctx[i] == "blocks not found" {
					missing = r.Ctx[i+1]
				}
			}
		}
		return prevHandler.Log(r)
	}))

	fn := filepath.Join(t.TempDir(), "traces")
	require.NoError(t, exportTraceToFile(fn, store, &traceRange{1, 2}))
	require.Equal(t, 1, missing)
	require.Equal(t, want, exportedTraces(t, fn))
}

// TestExportTraceToPipe proves exportTraceToFile's pipe/device path on a
// real named pipe: the export is written straight to it and read back by a
// concurrent reader, with no regular file ever created. Opening a FIFO for
// read blocks until a writer opens it too, so if exportTraceToFile ever fails
// before opening the pipe for writing, that open (and this test) would hang
// until the whole package's test run times out instead of failing on its
// own — the explicit timeout below turns that into a clear, immediate
// failure of this test alone.
func TestExportTraceToPipe(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	fn := filepath.Join(t.TempDir(), "pipe")
	mkfifoForTest(t, fn)

	exportErr := make(chan error, 1)
	go func() { exportErr <- exportTraceToFile(fn, store, &traceRange{1, 3}) }()

	type readResult struct {
		data []byte
		err  error
	}
	readDone := make(chan readResult, 1)
	go func() {
		fh, err := os.Open(fn)
		if err != nil {
			readDone <- readResult{err: err}
			return
		}
		data, err := io.ReadAll(fh)
		readDone <- readResult{data, errors.Join(err, fh.Close())}
	}()

	var data []byte
	select {
	case res := <-readDone:
		require.NoError(t, res.err)
		data = res.data
	case <-time.After(10 * time.Second):
		t.Fatal("timed out opening or reading the pipe: exportTraceToFile likely never opened it for writing")
	}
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
	require.Equal(t, hashes, got)
}

func TestTraceStreamRejectsRegularFile(t *testing.T) {
	// Simulate replacement after the caller selected the stream path, before
	// the command opened it. Opening for write must leave the new file intact.
	fn := filepath.Join(t.TempDir(), "output")
	original := []byte("existing data")
	require.NoError(t, os.WriteFile(fn, original, 0600))
	wrote := false
	err := writeTraceStream(fn, func(w io.Writer) error {
		wrote = true
		_, err := w.Write([]byte("traces"))
		return err
	})
	require.ErrorContains(t, err, "pipe or device")
	require.False(t, wrote)
	content, err := os.ReadFile(fn)
	require.NoError(t, err)
	require.Equal(t, original, content)
}

func TestTraceEmptyValueRoundTrip(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	dir := t.TempDir()
	empty := TracePayload{Key: hashes[1], Traces: []byte{}}
	input := writeTraceFile(t, dir, "input", false, empty)
	require.NoError(t, importTraceFile(input, store, maxImportStreamSize))
	assertEmpty := func() {
		t.Helper()
		value, err := store.TxTraceStore().GetTx(empty.Key)
		require.NoError(t, err)
		require.NotNil(t, value)
		require.Empty(t, value)
	}
	assertEmpty()
	backup := filepath.Join(dir, "backup")
	require.NoError(t, exportTraceToFile(backup, store, &traceRange{2, 2}))
	want, err := os.ReadFile(input)
	require.NoError(t, err)
	got, err := os.ReadFile(backup)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.NoError(t, deleteTraces(store, 2, 2))
	require.Equal(t, 2, savedTraces(t, store))
	require.NoError(t, importTraceFile(backup, store, maxImportStreamSize))
	require.Equal(t, 3, savedTraces(t, store))
	assertEmpty()
}

func TestTracePresenceCheckErrors(t *testing.T) {
	store, db, hashes := newTracesStore(t)
	defer store.Close()
	require.NoError(t, store.TxTraceStore().RemoveTxTrace(hashes[1]))
	db.hasErr = errors.New("presence check failed")
	dir := t.TempDir()
	err := exportTraceToFile(filepath.Join(dir, "output"), store, &traceRange{1, 2})
	require.ErrorIs(t, err, db.hasErr)
	require.ErrorContains(t, err, "block 2")
	require.Empty(t, fileNames(t, dir))
	err = deleteTraces(store, 1, 2)
	require.ErrorIs(t, err, db.hasErr)
	require.ErrorContains(t, err, "stopped at block 2")
	require.ErrorContains(t, err, "after 1 traces were deleted")
	require.Equal(t, 1, savedTraces(t, store))
}

func TestTraceEmptyValueOnDisk(t *testing.T) {
	dir, dbsCfg, hashes := tracesFolder(t)
	cfg := &config{DBs: dbsCfg, OperaStore: gossip.LiteStoreConfig()}
	open := func(fn func(*gossip.Store) error) {
		t.Helper()
		producers, _ := integration.SupportedDBs(filepath.Join(dir, "chaindata"), dbsCfg.RuntimeCache)
		require.NoError(t, withTracesFrom(producers, cfg, fn))
	}
	files := t.TempDir()
	input := writeTraceFile(t, files, "input", false, TracePayload{Key: hashes[1], Traces: []byte{}})
	backup := filepath.Join(files, "backup")
	restored := filepath.Join(files, "restored")
	open(func(s *gossip.Store) error { return importTraceFile(input, s, maxImportStreamSize) })
	open(func(s *gossip.Store) error { return exportTraceToFile(backup, s, &traceRange{2, 2}) })
	want, err := os.ReadFile(input)
	require.NoError(t, err)
	got, err := os.ReadFile(backup)
	require.NoError(t, err)
	require.Equal(t, want, got)
	open(func(s *gossip.Store) error { return deleteTraces(s, 2, 2) })
	var remaining int
	open(func(s *gossip.Store) error {
		remaining = savedTraces(t, s)
		return importTraceFile(backup, s, maxImportStreamSize)
	})
	require.Equal(t, 2, remaining)
	open(func(s *gossip.Store) error { return exportTraceToFile(restored, s, &traceRange{2, 2}) })
	got, err = os.ReadFile(restored)
	require.NoError(t, err)
	require.Equal(t, want, got)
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
		require.NoError(t, exportTraceToFile(fn, store, &traceRange{from, to}))
		require.NoError(t, exportTraceToFile(fn+".gz", store, &traceRange{from, to}))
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
	writeAll := func(w io.Writer) error { return exportAllTraceTo(w, store, maxImportStreamSize) }
	require.ErrorIs(t, exportTraceGz(&fullWriter{0}, writeAll), errFull)
	require.ErrorIs(t, exportTraceGz(&fullWriter{1}, writeAll), errFull)
	require.ErrorIs(t, writeAll(&fullWriter{0}), errFull)
	require.ErrorIs(t, exportTraceTo(&fullWriter{0}, store, 1, 3, maxImportStreamSize), errFull)
	require.ErrorIs(t, exportTraceTo(&fullWriter{0}, store, 2, 3, maxImportStreamSize), errFull)
	dir := t.TempDir()
	if _, err := os.Stat("/dev/full"); err == nil {
		require.NoError(t, os.Symlink("/dev/full", filepath.Join(dir, "full.gz")))
		require.ErrorContains(t, exportTraceToFile(filepath.Join(dir, "full.gz"), store, &traceRange{1, 3}), "no space left")
	}

	// a failed export leaves no file
	dir = t.TempDir()
	db.getErr = errors.New("read failed")
	db.iterErr = errors.New("iterator failed")
	for _, name := range []string{"traces", "traces.gz"} {
		err := exportTraceToFile(filepath.Join(dir, name), store, nil)
		require.ErrorIs(t, err, db.iterErr)
		require.ErrorContains(t, err, "is not complete")
		for from := idx.Block(1); from <= 2; from++ {
			err := exportTraceToFile(filepath.Join(dir, name), store, &traceRange{from, 3})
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
	require.Error(t, exportTraceToFile(fn, store, &traceRange{1, 3}))
}

type failingTraceFile struct {
	*os.File
	syncErr, closeErr error
	calls             []string
	fileCloseErr      error
}

func (f *failingTraceFile) Sync() error {
	f.calls = append(f.calls, "sync")
	return f.syncErr
}

func (f *failingTraceFile) Close() error {
	f.calls = append(f.calls, "close")
	f.fileCloseErr = f.File.Close()
	return errors.Join(f.fileCloseErr, f.closeErr)
}

func TestTraceExportFinalizationErrors(t *testing.T) {
	syncErr, closeErr := errors.New("sync failed"), errors.New("close failed")
	for _, tc := range []struct {
		name              string
		syncErr, closeErr error
	}{
		{"sync", syncErr, nil},
		{"close", nil, closeErr},
		{"both", syncErr, closeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tmp, err := os.CreateTemp(dir, "*.partial")
			require.NoError(t, err)
			t.Cleanup(func() { _ = tmp.Close() })
			f := &failingTraceFile{File: tmp, syncErr: tc.syncErr, closeErr: tc.closeErr}
			err = writeTraceFileAndPublish(filepath.Join(dir, "out"), f, func(w io.Writer) error {
				_, err := w.Write([]byte("data"))
				return err
			})
			for _, want := range []error{tc.syncErr, tc.closeErr} {
				if want != nil {
					require.ErrorIs(t, err, want)
				}
			}
			// Stat on a closed file returns different errors across platforms.
			require.Equal(t, []string{"sync", "close"}, f.calls)
			require.NoError(t, f.fileCloseErr)
			require.Empty(t, fileNames(t, dir))
		})
	}
}

func TestTraceExportFailureWithCompetingFile(t *testing.T) {
	dir := t.TempDir()
	fn := filepath.Join(dir, "backup")
	tmp, err := os.CreateTemp(dir, "*.partial")
	require.NoError(t, err)
	t.Cleanup(func() { _ = tmp.Close() })
	f := &failingTraceFile{File: tmp, syncErr: errors.New("sync failed")}
	err = writeTraceFileAndPublish(fn, f, func(w io.Writer) error {
		require.NoError(t, os.WriteFile(fn, []byte("winner"), 0600))
		_, err := w.Write([]byte("loser"))
		return err
	})
	require.ErrorIs(t, err, f.syncErr)
	data, readErr := os.ReadFile(fn)
	require.NoError(t, readErr)
	require.Equal(t, "winner", string(data))
	require.NoFileExists(t, tmp.Name())
	require.ErrorContains(t, err, "did not publish "+fn)
}

func TestTraceExportLiteralParent(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	checkTraceExportParent(t, "relative.gz", dir)
	if runtime.GOOS == "windows" {
		checkTraceExportParent(t, filepath.VolumeName(dir)+"backup.gz", dir)
		return
	}
	real := filepath.Join(dir, "real")
	child := filepath.Join(real, "child")
	require.NoError(t, os.MkdirAll(child, 0700))
	alias := filepath.Join(dir, "alias")
	require.NoError(t, os.Symlink(child, alias))
	// Joining these components would erase the link before the OS sees it.
	checkTraceExportParent(t, alias+"/../backup.gz", real)
	require.NoFileExists(t, filepath.Join(dir, "backup.gz"))
}

func checkTraceExportParent(t *testing.T, fn, dir string) {
	t.Helper()
	want, err := os.Stat(dir)
	require.NoError(t, err)
	var staged, synced os.FileInfo
	publish, open := linkOrRenameForExport, openTraceDirectory
	defer func() { linkOrRenameForExport, openTraceDirectory = publish, open }()
	linkOrRenameForExport = func(tmp, final string) (bool, error) {
		parent, _ := filepath.Split(tmp)
		var err error
		staged, err = os.Stat(parent)
		if err != nil {
			return false, err
		}
		return publish(tmp, final)
	}
	openTraceDirectory = func(parent string) (traceDirectory, error) {
		var err error
		synced, err = os.Stat(parent)
		if err != nil {
			return nil, err
		}
		return open(parent)
	}
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	require.NoError(t, exportTraceToFile(fn, store, nil))
	require.ElementsMatch(t, hashes, exportedTraces(t, filepath.Join(dir, filepath.Base(fn))))
	require.Equal(t, []bool{true, true}, []bool{os.SameFile(want, staged), os.SameFile(want, synced)},
		"staging and directory sync must both use the published file's directory")
}

func TestTraceExportDirectoryErrors(t *testing.T) {
	openErr := errors.New("directory open failed")
	syncErr := errors.New("directory sync failed")
	closeErr := errors.New("directory close failed")
	for _, tc := range []struct {
		name                       string
		openErr, syncErr, closeErr error
		unsupported                bool
	}{
		{"open", openErr, nil, nil, false},
		{"sync", nil, syncErr, nil, false},
		{"close", nil, nil, closeErr, false},
		{"sync and close", nil, syncErr, closeErr, false},
		{"unsupported platform", errors.ErrUnsupported, nil, nil, true},
		{"unsupported filesystem", nil, errors.ErrUnsupported, nil, true},
		{"invalid sync operation", nil, syscall.EINVAL, nil, true},
		{"unsupported sync and failed close", nil, errors.ErrUnsupported, closeErr, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _, hashes := newTracesStore(t)
			defer store.Close()
			dir := t.TempDir()
			fn := filepath.Join(dir, "traces")
			var f *failingTraceFile
			previous := openTraceDirectory
			t.Cleanup(func() { openTraceDirectory = previous })
			openTraceDirectory = func(name string) (traceDirectory, error) {
				require.Equal(t, dir, filepath.Clean(name))
				require.FileExists(t, fn)
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				file, err := os.Open(name)
				require.NoError(t, err)
				f = &failingTraceFile{File: file, syncErr: tc.syncErr, closeErr: tc.closeErr}
				return f, nil
			}
			warned := false
			handler := log.Root().GetHandler()
			defer log.Root().SetHandler(handler)
			log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
				if r.Msg == "Directory sync is unavailable for the trace export" {
					warned = true
				}
				return handler.Log(r)
			}))
			err := exportTraceToFile(fn, store, nil)
			require.Equal(t, tc.unsupported, warned)
			if tc.unsupported && tc.closeErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, fn)
				for _, want := range []error{openErr, syncErr, closeErr} {
					if want == tc.openErr || want == tc.syncErr || want == tc.closeErr {
						require.ErrorIs(t, err, want)
					}
				}
			}
			if tc.openErr == nil {
				require.NotNil(t, f)
				require.Equal(t, []string{"sync", "close"}, f.calls)
				require.NoError(t, f.fileCloseErr)
			}
			require.Equal(t, []string{"traces"}, fileNames(t, dir))
			require.ElementsMatch(t, hashes, exportedTraces(t, fn))
		})
	}
}

func TestTraceExportRetainedGzip(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	fn := filepath.Join(t.TempDir(), "backup.gz")
	publication := errors.New("publication failed")
	var partial string
	previous := linkOrRenameForExport
	t.Cleanup(func() { linkOrRenameForExport = previous })
	open := openTraceDirectory
	t.Cleanup(func() { openTraceDirectory = open })
	directoryErr := errors.New("directory open failed")
	openTraceDirectory = func(dir string) (traceDirectory, error) {
		require.Equal(t, filepath.Dir(fn), filepath.Clean(dir))
		require.FileExists(t, partial)
		return nil, directoryErr
	}
	linkOrRenameForExport = func(tmp, final string) (bool, error) {
		require.Equal(t, fn, final)
		partial = tmp
		return false, publication
	}
	err := exportTraceToFile(fn, store, &traceRange{1, 3})
	require.ErrorIs(t, err, publication)
	require.ErrorIs(t, err, directoryErr)
	require.NotEmpty(t, partial)
	require.ErrorContains(t, err, partial)
	require.NoFileExists(t, fn)
	restored := newEmptyTracesStore()
	defer restored.Close()
	require.NoError(t, importTraceFile(partial, restored, maxImportStreamSize))
	require.True(t, strings.HasSuffix(partial, ".partial.gz"))
	require.Equal(t, len(hashes), savedTraces(t, restored))
	for i, hash := range hashes {
		value, present, err := restored.TxTraceStore().LookupTx(hash)
		require.NoError(t, err)
		require.True(t, present)
		require.Equal(t, []byte{byte(i + 1)}, value)
	}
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
	require.ErrorContains(t, exportTraceToFile(fn, store, &traceRange{1, 3}), "exists already")
	check()
	require.ErrorContains(t, exportTraceToFile(fn, store, &traceRange{4, 5}), "after the latest block 3")
	check()
	db.getErr, db.iterErr = errors.New("read failed"), errors.New("read failed")
	require.Error(t, exportTraceToFile(fn, store, &traceRange{1, 3}))
	require.Error(t, exportTraceToFile(fn, store, &traceRange{2, 3}))
	check()
	db.getErr, db.iterErr = nil, nil

	require.ErrorContains(t, exportTraceToFile(dir, store, &traceRange{1, 3}), "exists already")
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "link")); err == nil {
		require.ErrorContains(t, exportTraceToFile(filepath.Join(dir, "link"), store, &traceRange{1, 3}), "exists already")
		require.NoError(t, os.Remove(filepath.Join(dir, "link")))
	}
	require.Equal(t, []string{"traces"}, fileNames(t, dir))

	// a file that appears during the export
	db.onGet = func() { require.NoError(t, os.WriteFile(fn+"2", old, 0o600)) }
	require.ErrorContains(t, exportTraceToFile(fn+"2", store, &traceRange{2, 3}), "exists already")
	data, err := os.ReadFile(fn + "2")
	require.NoError(t, err)
	require.Equal(t, old, data)
}

func TestExportTraceLinkFallback(t *testing.T) {
	linkFailure := errors.New("link I/O failure")
	renameFailure := errors.New("rename failed")
	for _, tc := range []struct {
		name                     string
		linkErr, renameErr       error
		createWinner, wantRename bool
	}{
		{"unsupported", errors.ErrUnsupported, nil, false, true},
		{"existing destination", errors.ErrUnsupported, nil, true, false},
		{"rename failure", errors.ErrUnsupported, renameFailure, false, true},
		{"unexpected link error", linkFailure, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _, hashes := newTracesStore(t)
			dir := t.TempDir()
			file := filepath.Join(dir, "traces")
			var partial string
			renamed := false
			link := func(from, to string) error {
				partial = from
				if tc.createWinner {
					require.NoError(t, os.WriteFile(to, []byte("winner"), 0600))
				}
				return &os.LinkError{Op: "link", Old: from, New: to, Err: tc.linkErr}
			}
			rename := func(from, to string) error {
				renamed = true
				if tc.renameErr != nil {
					return tc.renameErr
				}
				return os.Rename(from, to)
			}
			previous := linkOrRenameForExport
			t.Cleanup(func() { linkOrRenameForExport = previous })
			linkOrRenameForExport = func(tmp, fn string) (bool, error) {
				return linkOrRenameWith(tmp, fn, link, rename)
			}
			err := exportTraceToFile(file, store, &traceRange{1, 3})
			require.Equal(t, tc.wantRename, renamed)
			require.NotEmpty(t, partial)
			if tc.wantRename && tc.renameErr == nil {
				require.NoError(t, err)
				require.ElementsMatch(t, hashes, exportedTraces(t, file))
				require.NoFileExists(t, partial)
				return
			}
			require.ErrorContains(t, err, partial)
			require.ElementsMatch(t, hashes, exportedTraces(t, partial))
			if tc.createWinner {
				require.ErrorContains(t, err, "exists already")
				got, err := os.ReadFile(file)
				require.NoError(t, err)
				require.Equal(t, "winner", string(got))
				return
			}
			require.NoFileExists(t, file)
			if tc.renameErr != nil {
				require.ErrorIs(t, err, tc.renameErr)
			} else {
				require.ErrorIs(t, err, linkFailure)
			}
		})
	}
}

// TestLinkOrRenameIfAbsentKeepsWinner proves a file that already exists under
// the target name before the call starts is kept, and the losing call's temp
// file is left in place instead of being discarded. This alone doesn't prove
// the check-and-rename race itself is closed, since even the old
// check-then-rename code gets this right when the file exists before the
// check runs at all — see TestLinkOrRenameIfAbsentClosesTheRenameRace for that.
func TestLinkOrRenameIfAbsentKeepsWinner(t *testing.T) {
	dir := t.TempDir()
	fn := filepath.Join(dir, "traces")
	tmp := filepath.Join(dir, "traces.1.partial")
	require.NoError(t, os.WriteFile(tmp, []byte("the loser"), 0o600))

	require.NoError(t, os.WriteFile(fn, []byte("the winner"), 0o600))

	linked, err := linkOrRenameIfAbsent(tmp, fn)
	require.False(t, linked)
	require.ErrorContains(t, err, "exists already")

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

	linked, err := linkOrRenameIfAbsent(tmp, fn)
	require.NoError(t, err)
	require.True(t, linked)

	data, err := os.ReadFile(fn)
	require.NoError(t, err)
	require.Equal(t, []byte("the export"), data)
	_, err = os.Lstat(tmp)
	require.True(t, os.IsNotExist(err))
}

// withFailingRemoveAfterLink makes removeAfterLink fail for the duration of
// fn, without needing a real permissions or filesystem trick.
func withFailingRemoveAfterLink(t *testing.T, injected error, fn func()) {
	prev := removeAfterLink
	removeAfterLink = func(string) error { return injected }
	defer func() { removeAfterLink = prev }()
	fn()
}

func requireTraceHardLinks(t *testing.T, dir string) {
	t.Helper()
	src, dst := filepath.Join(dir, "probe"), filepath.Join(dir, "probe-link")
	require.NoError(t, os.WriteFile(src, nil, 0600))
	err := os.Link(src, dst)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skipf("hard links unavailable in test directory: %v", err)
	}
	require.NoError(t, err)
	require.NoError(t, os.Remove(dst))
	require.NoError(t, os.Remove(src))
}

// TestLinkOrRenameIfAbsentReportsLinkedEvenIfRemoveFails proves that a
// successful link already gives fn its complete, final content, so a
// failure to remove the now-harmless tmp afterwards must still be reported
// as linked, not as the export having failed.
func TestLinkOrRenameIfAbsentReportsLinkedEvenIfRemoveFails(t *testing.T) {
	dir := t.TempDir()
	requireTraceHardLinks(t, dir)
	fn := filepath.Join(dir, "traces")
	tmp := filepath.Join(dir, "traces.1.partial")
	require.NoError(t, os.WriteFile(tmp, []byte("the export"), 0o600))

	injected := errors.New("remove failed")
	var linked bool
	var err error
	withFailingRemoveAfterLink(t, injected, func() {
		linked, err = linkOrRenameIfAbsent(tmp, fn)
	})
	require.True(t, linked)
	require.ErrorIs(t, err, injected)

	data, err := os.ReadFile(fn)
	require.NoError(t, err)
	require.Equal(t, []byte("the export"), data)
	// tmp is still there: the injected failure means it was never removed.
	data, err = os.ReadFile(tmp)
	require.NoError(t, err)
	require.Equal(t, []byte("the export"), data)
}

// TestExportTraceToFileSucceedsWhenRemovingPartialFails proves exportTraceToFile
// itself treats that case as a complete export, not a failure: no error, the
// exported content is correct and complete under fn, the leftover .partial
// stays on disk, and a warning is logged instead of the export failing.
func TestExportTraceToFileSucceedsWhenRemovingPartialFails(t *testing.T) {
	store, _, hashes := newTracesStore(t)
	defer store.Close()
	dir := t.TempDir()
	requireTraceHardLinks(t, dir)
	fn := filepath.Join(dir, "traces")

	var warned bool
	prevHandler := log.Root().GetHandler()
	defer log.Root().SetHandler(prevHandler)
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Msg == "Export finished, but removing its temporary file failed" {
			warned = true
		}
		return prevHandler.Log(r)
	}))

	withFailingRemoveAfterLink(t, errors.New("remove failed"), func() {
		require.NoError(t, exportTraceToFile(fn, store, &traceRange{1, 3}))
	})
	require.True(t, warned, "the leftover .partial should be logged as a warning, not fail the export")
	require.ElementsMatch(t, hashes, exportedTraces(t, fn))
	require.Len(t, fileNames(t, dir), 2, "fn and the leftover .partial should both be on disk")
}

// TestExportTraceToFileAlwaysErrorsWhenNotLinked proves exportTraceToFile
// never reports success when linkOrRenameIfAbsent reports !linked, even on
// the otherwise-impossible case where it does so without an error: nothing in
// the real implementation returns (false, nil) today, but exportTraceToFile
// must not silently treat that combination as success if it ever did.
func TestExportTraceToFileAlwaysErrorsWhenNotLinked(t *testing.T) {
	store, _, _ := newTracesStore(t)
	dir := t.TempDir()
	fn := filepath.Join(dir, "traces")

	prev := linkOrRenameForExport
	linkOrRenameForExport = func(string, string) (bool, error) { return false, nil }
	defer func() { linkOrRenameForExport = prev }()

	err := exportTraceToFile(fn, store, &traceRange{1, 3})
	require.Error(t, err)
	require.NoFileExists(t, fn)
}

// checkThenRenameIfAbsent is the old, non-atomic logic linkOrRenameIfAbsent
// replaced: check fn is absent, then rename tmp to it. A real race between
// two calls can let both pass the check before either renames, so the second
// rename silently overwrites the first instead of failing.
func checkThenRenameIfAbsent(tmp, fn string) (linked bool, err error) {
	if err := checkNoFile(fn); err != nil {
		return false, err
	}
	err = os.Rename(tmp, fn)
	return err == nil, err
}

// TestCheckThenRenameIfAbsentRenames proves the old logic's ordinary,
// non-concurrent behavior matches linkOrRenameIfAbsent's: it is only the
// window between its check and its rename that the fix closes, not its
// single-threaded correctness, which TestLinkOrRenameIfAbsentClosesTheRenameRace
// relies on when it swaps the two implementations in.
func TestCheckThenRenameIfAbsentRenames(t *testing.T) {
	dir := t.TempDir()
	fn := filepath.Join(dir, "traces")
	tmp := filepath.Join(dir, "traces.1.partial")
	require.NoError(t, os.WriteFile(tmp, []byte("the export"), 0o600))

	linked, err := checkThenRenameIfAbsent(tmp, fn)
	require.NoError(t, err)
	require.True(t, linked)
	data, err := os.ReadFile(fn)
	require.NoError(t, err)
	require.Equal(t, []byte("the export"), data)

	linked, err = checkThenRenameIfAbsent(tmp, fn)
	require.False(t, linked)
	require.ErrorContains(t, err, "exists already")
}

// TestLinkOrRenameIfAbsentClosesTheRenameRace proves the actual check-and-act
// race is closed: many pairs of genuinely concurrent calls race for the same
// fn, and in every pair exactly one must succeed. Run with
// linkOrRenameTestImpl set to checkThenRenameIfAbsent (the old logic), this
// same test must fail — that is the mutation proof that the race is real.
func TestLinkOrRenameIfAbsentClosesTheRenameRace(t *testing.T) {
	const rounds = 200
	root := t.TempDir()
	requireTraceHardLinks(t, root)
	for round := 0; round < rounds; round++ {
		dir, err := os.MkdirTemp(root, "round-")
		require.NoError(t, err)
		fn := filepath.Join(dir, "traces")
		tmpA := filepath.Join(dir, "a.partial")
		tmpB := filepath.Join(dir, "b.partial")
		require.NoError(t, os.WriteFile(tmpA, []byte("a"), 0o600))
		require.NoError(t, os.WriteFile(tmpB, []byte("b"), 0o600))

		start := make(chan struct{})
		results := make(chan bool, 2)
		race := func(tmp string) {
			<-start
			linked, _ := linkOrRenameTestImpl(tmp, fn)
			results <- linked
		}
		go race(tmpA)
		go race(tmpB)
		close(start)

		linkedCount := 0
		for i := 0; i < 2; i++ {
			if <-results {
				linkedCount++
			}
		}
		require.Equal(t, 1, linkedCount, "round %d: exactly one of the two concurrent calls must win", round)
	}
}

// linkOrRenameTestImpl is linkOrRenameIfAbsent by default. The mutation proof
// for the rename race overrides it to checkThenRenameIfAbsent and confirms
// TestLinkOrRenameIfAbsentClosesTheRenameRace then fails.
var linkOrRenameTestImpl = linkOrRenameIfAbsent

// tracesFolder makes the databases of a stopped node with three saved traces.
func tracesFolder(t *testing.T, edits ...func(*gossip.Store)) (dir string, cfg integration.DBsConfig, hashes []common.Hash) {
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
	for _, edit := range edits {
		edit(store)
	}
	store.FlushBlockEpochState()
	store.Close()
	for _, producer := range producers {
		require.NoError(t, clearDirtyFlags([]byte("stopped"), producer))
	}
	return dir, cfg, hashes
}

func traceCommandRunner(t *testing.T, dir string) func(...string) (int, string) {
	t.Helper()
	return func(args ...string) (int, string) {
		cli := &testcli{Datadir: dir}
		cli.TestCmd = cmdtest.NewTestCmd(t, cli)
		cli.Run("opera-test", append([]string{"--datadir", dir}, args...)...)
		cli.WaitExit()
		return cli.ExitStatus(), cli.StderrText()
	}
}

func TestTracesCommands(t *testing.T) {
	dir, _, hashes := tracesFolder(t)
	run := traceCommandRunner(t, dir)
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
	fails("exactly one file", "import", "txtraces")
	fails("exactly one file", "import", "txtraces", "")
	fails("exactly one file", "import", "txtraces", file("all"), file("rest"))
	ok("import", "txtraces", file("all"))
	ok("export", "txtraces", file("restored"))
	require.ElementsMatch(t, hashes, exportedTraces(t, file("restored")))
	data, err := os.ReadFile(file("all"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file("cut"), data[:len(data)-1], 0600))
	fails("after importing 2 trace(s)", "import", "txtraces", file("cut"))
	extra := tracePayload(7, 4)
	writeTraceFile(t, out, "extra", false, extra)
	ok("import", "txtraces", file("extra"))
	ok("export", "txtraces", file("whole.gz"))
	require.ElementsMatch(t, append(hashes, extra.Key), exportedTraces(t, file("whole.gz")))
	for _, args := range [][]string{{"0"}, {"0", "3"}, {"1"}} {
		fn := file("bounded-" + strings.Join(args, "-"))
		ok(append([]string{"export", "txtraces", fn}, args...)...)
		require.Equal(t, hashes, exportedTraces(t, fn))
	}
}

func TestTraceCommandsReportMissingTransaction(t *testing.T) {
	dir, _, hashes := tracesFolder(t, func(store *gossip.Store) {
		store.SetBlock(2, &inter.Block{InternalTxs: []common.Hash{{99}}})
	})
	run := traceCommandRunner(t, dir)
	out := t.TempDir()
	code, msg := run("delete", "txtraces", "1", "3")
	require.NotZero(t, code)
	require.Contains(t, msg, "stopped at block 2")
	require.Contains(t, msg, "after 1 traces were deleted")
	code, msg = run("export", "txtraces", filepath.Join(out, "part"), "1", "2")
	require.NotZero(t, code)
	require.Contains(t, msg, "block 2")
	require.Empty(t, fileNames(t, out))
	// A new process must be able to reopen the store after both failures.
	file := filepath.Join(out, "remaining")
	code, msg = run("export", "txtraces", file)
	require.Zero(t, code, msg)
	require.ElementsMatch(t, hashes[1:], exportedTraces(t, file))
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
	failing := func() map[multidb.TypeName]kvdb.IterableDBProducer {
		dbs := producers()
		for typ, producer := range dbs {
			dbs[typ] = closeFails{producer}
		}
		return dbs
	}
	require.ErrorIs(t, withTracesFrom(failing(), cfg, remove), errClose)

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
	err := withTracesFrom(failing(), cfg, func(*gossip.Store) error { return errRun })
	require.ErrorIs(t, err, errRun)
	require.ErrorIs(t, err, errClose)
}
