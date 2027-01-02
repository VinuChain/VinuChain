package launcher

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/rlp"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/gossip"
)

// Block indexes are unsigned 64-bit integers.
func parseBlockNumber(s string) (idx.Block, error) {
	n, err := strconv.ParseUint(s, 10, 64)
	return idx.Block(n), err
}

// TracePayload is the RLP-encoded form for import/export of a single trace entry.
type TracePayload struct {
	Key    common.Hash
	Traces []byte
}

// writeTraceRecord refuses a backup record too large to restore. RLP byte
// strings and lists have equal header lengths, except that a single byte
// below 0x80 encodes itself. Check the size before allocating an encoding.
func writeTraceRecord(w io.Writer, p TracePayload, limit uint64) error {
	dataSize := rlp.ListSize(uint64(len(p.Traces)))
	if len(p.Traces) == 1 && p.Traces[0] < 0x80 {
		dataSize = 1
	}
	size := rlp.ListSize(rlp.ListSize(common.HashLength) + dataSize)
	if size > limit {
		return fmt.Errorf("trace for tx %s needs %d bytes, exceeding the %d-byte import limit", p.Key, size, limit)
	}
	return rlp.Encode(w, p)
}

// importTxTraces imports transaction traces from a file into the trace store.
func importTxTraces(ctx *cli.Context) error {
	if len(ctx.Args()) != 1 || ctx.Args().First() == "" {
		return errors.New("import txtraces requires exactly one file")
	}
	fn := ctx.Args().First()
	return withTraces(ctx, func(gdb *gossip.Store) error { return importTraceFile(fn, gdb, maxImportStreamSize) })
}

// importTraceFile imports transaction traces from fn into gdb. recordLimit
// bounds a single record, not the whole file: see nextRLPRecord in import.go.
func importTraceFile(fn string, gdb *gossip.Store, recordLimit uint64) error {
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(interrupt)

	fh, err := os.Open(fn)
	if err != nil {
		return err
	}
	defer func() { _ = fh.Close() }()

	var reader io.Reader = fh
	if strings.HasSuffix(fn, ".gz") {
		if reader, err = gzip.NewReader(reader); err != nil {
			return err
		}
		defer func() { _ = reader.(*gzip.Reader).Close() }()
	}

	log.Info("Importing transaction traces from file", "file", fn)
	return importTraceRecords(reader, gdb, recordLimit, interrupt)
}

func importTraceRecords(reader io.Reader, gdb *gossip.Store, recordLimit uint64, interrupt <-chan os.Signal) error {
	start, reported := time.Now(), time.Now()

	counter := 0
	checkInterrupt := func() error {
		select {
		case <-interrupt:
			return fmt.Errorf("interrupted after importing %d trace(s)", counter)
		default:
			return nil
		}
	}
	buffered := bufio.NewReader(reader)
	stream := rlp.NewStream(nil, 0)
	for {
		if err := checkInterrupt(); err != nil {
			return err
		}
		e := new(TracePayload)
		ok, err := nextRLPRecord(buffered, stream, recordLimit, e)
		if err != nil {
			return fmt.Errorf("after importing %d trace(s): %w", counter, err)
		}
		// A signal during a blocking read must also stop the last record or
		// the final EOF from being reported as successful completion.
		if err := checkInterrupt(); err != nil {
			return err
		}
		if !ok {
			break
		}
		if err := gdb.TxTraceStore().SetTxTrace(e.Key, e.Traces); err != nil {
			return fmt.Errorf("failed to store trace for tx %s after importing %d trace(s): %w", e.Key.Hex(), counter, err)
		}
		counter++
		if time.Since(reported) >= statsReportLimit {
			log.Info("Importing transaction traces", "imported", counter, "elapsed", common.PrettyDuration(time.Since(start)))
			reported = time.Now()
		}
	}
	log.Info("Imported transaction traces", "imported", counter, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}

// parseBlockRange parses the first and the last block of a range. Both are
// required.
func parseBlockRange(args []string) (from, to idx.Block, err error) {
	if len(args) != 2 {
		return 0, 0, errors.New("the first and the last block are required")
	}
	first, err := parseBlockNumber(args[0])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid from block: %w", err)
	}
	last, err := parseBlockNumber(args[1])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid to block: %w", err)
	}
	if first > last {
		return 0, 0, fmt.Errorf("the first block %d is after the last block %d", first, last)
	}
	return first, last, nil
}

// deleteTxTraces removes transaction traces for the specified block range.
func deleteTxTraces(ctx *cli.Context) error {
	from, to, err := parseBlockRange(ctx.Args())
	if err != nil {
		return err
	}
	return withTraces(ctx, func(gdb *gossip.Store) error { return deleteTraces(gdb, from, to) })
}

type traceRange struct{ from, to idx.Block }

// Only omitted bounds select the entire trace store. Even a range covering
// every block must exclude imported traces that no block references.
func parseExportArgs(args []string) (string, *traceRange, error) {
	if len(args) == 0 || args[0] == "" {
		return "", nil, errors.New("a destination filename is required")
	}
	switch len(args) {
	case 1:
		return args[0], nil, nil
	case 2:
		from, err := parseBlockNumber(args[1])
		if err != nil {
			return "", nil, fmt.Errorf("invalid from block: %w", err)
		}
		return args[0], &traceRange{from, math.MaxUint64}, nil
	case 3:
		from, to, err := parseBlockRange(args[1:])
		if err != nil {
			return "", nil, err
		}
		return args[0], &traceRange{from, to}, nil
	default:
		return "", nil, errors.New("the arguments must be a file, and optionally the first and the last block")
	}
}

// exportTxTraces exports transaction traces for the specified block range to a file.
func exportTxTraces(ctx *cli.Context) error {
	fn, bounds, err := parseExportArgs(ctx.Args())
	if err != nil {
		return err
	}
	return withTraces(ctx, func(gdb *gossip.Store) error { return exportTraceToFile(fn, gdb, bounds) })
}

// limitRange returns the last block of the range that exists.
func limitRange(gdb *gossip.Store, from, to idx.Block) (idx.Block, error) {
	latest, err := gdb.TraceBlockHeight()
	if err != nil {
		return 0, err
	}
	if from > latest {
		return 0, fmt.Errorf("the first block %d is after the latest block %d", from, latest)
	}
	return min(to, latest), nil
}

// exportTraceToFile publishes regular files only after the export is complete.
// Existing pipes and devices receive the output directly.
func exportTraceToFile(fn string, gdb *gossip.Store, bounds *traceRange) error {
	return exportTraceToFileWithLimit(fn, gdb, bounds, maxImportStreamSize)
}

func exportTraceToFileWithLimit(fn string, gdb *gossip.Store, bounds *traceRange, recordLimit uint64) error {
	write := func(w io.Writer) error { return exportAllTraceTo(w, gdb, recordLimit) }
	if bounds != nil {
		to, err := limitRange(gdb, bounds.from, bounds.to)
		if err != nil {
			return err
		}
		write = func(w io.Writer) error { return exportTraceTo(w, gdb, bounds.from, to, recordLimit) }
	} else if _, err := gdb.TraceBlockHeight(); err != nil {
		// An uninitialized data directory must not look like an empty backup.
		return err
	}
	pattern := filepath.Base(fn) + ".*.partial"
	if strings.HasSuffix(fn, ".gz") {
		// A complete file retained after a failed publication must be
		// directly importable. The importer selects gzip by the last suffix.
		pattern = strings.TrimSuffix(filepath.Base(fn), ".gz") + ".*.partial.gz"
		encode := write
		write = func(w io.Writer) error { return exportTraceGz(w, encode) }
	}
	log.Info("Exporting transaction traces to file", "file", fn)

	if info, err := os.Stat(fn); err == nil && isTraceStream(info) {
		return writeTraceStream(fn, write)
	}
	if err := checkNoFile(fn); err != nil {
		return err
	}
	fh, err := os.CreateTemp(traceExportDir(fn), pattern)
	if err != nil {
		return err
	}
	return writeTraceFileAndPublish(fn, fh, write)
}

// Keep the directory exactly as the OS will resolve it for publication.
// Cleaning link/../backup first can select a different directory on Unix.
func traceExportDir(fn string) string {
	dir, _ := filepath.Split(fn)
	if dir == "" || dir == filepath.VolumeName(fn) {
		// A bare filename needs "." (or "C:." for a drive-relative name).
		return filepath.Dir(fn)
	}
	return dir
}

func isTraceStream(info os.FileInfo) bool {
	return info.Mode()&(os.ModeNamedPipe|os.ModeDevice) != 0
}

func writeTraceStream(fn string, write func(io.Writer) error) error {
	fh, err := os.OpenFile(fn, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	// The name could have changed after Stat. Check the open handle before
	// writing any bytes, including the gzip header.
	info, err := fh.Stat()
	if err != nil {
		return errors.Join(err, fh.Close())
	}
	if !isTraceStream(info) {
		return errors.Join(fmt.Errorf("%s is no longer a pipe or device", fn), fh.Close())
	}
	if err := errors.Join(write(fh), fh.Close()); err != nil {
		return fmt.Errorf("%s is not complete: %w", fn, err)
	}
	return nil
}

type traceExportFile interface {
	io.WriteCloser
	Sync() error
	Name() string
}

type traceDirectory interface {
	io.Closer
	Sync() error
}

var openTraceDirectory = func(dir string) (traceDirectory, error) {
	if runtime.GOOS == "windows" {
		return nil, errors.ErrUnsupported
	}
	return os.Open(dir)
}

// The file has already been synced and closed. Keep it on any directory
// error and tell the operator which name needs to be checked.
func syncTraceExportName(fn string) error {
	d, err := openTraceDirectory(traceExportDir(fn))
	if err == nil {
		err = d.Sync()
		// Some filesystems reject fsync on directory handles with EINVAL.
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
			log.Warn("Directory sync is unavailable for the trace export", "file", fn, "err", err)
			err = nil
		}
		err = errors.Join(err, d.Close())
	} else if errors.Is(err, errors.ErrUnsupported) {
		log.Warn("Directory sync is unavailable for the trace export", "file", fn, "err", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("the export is complete at %s, but its directory could not be synced and closed. "+
			"Verify the backup before deleting traces: %w", fn, err)
	}
	return nil
}

func writeTraceFileAndPublish(fn string, fh traceExportFile, write func(io.Writer) error) error {
	if err := errors.Join(write(fh), fh.Sync(), fh.Close()); err != nil {
		return errors.Join(fmt.Errorf("the export is not complete and did not publish %s: %w", fn, err), os.Remove(fh.Name()))
	}
	linked, err := linkOrRenameForExport(fh.Name(), fn)
	if !linked {
		if err == nil {
			err = errors.New("linkOrRenameIfAbsent reported failure without an error")
		}
		return errors.Join(fmt.Errorf("the export is in %s: %w", fh.Name(), err), syncTraceExportName(fh.Name()))
	}
	// Both links name the same complete file if temporary-name removal
	// failed. A cleanup warning must not hide a directory sync error.
	if err != nil {
		log.Warn("Export finished, but removing its temporary file failed", "file", fn, "tmp", fh.Name(), "err", err)
	}
	return syncTraceExportName(fn)
}

func checkNoFile(fn string) error {
	if _, err := os.Lstat(fn); err == nil {
		return fmt.Errorf("%s exists already. Choose another name", fn)
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

// linkOrRenameIfAbsent gives tmp the name fn, but only if fn still doesn't
// exist. Where the filesystem supports hard links, it never replaces an
// existing fn: it links tmp to fn and then removes tmp, which is atomic — fn
// either does not exist yet, or already has its finished content, never a
// half-written one, and a second call racing to the same fn fails instead of
// silently overwriting the first. Only an explicit unsupported error falls
// back to checking fn is still absent and then renaming tmp to it; that
// leaves a short window, between the check and the rename, where a second
// export to the same name can still overwrite this one. The returned linked
// is true once fn has the complete content under its final name, even if the
// error is a failure to remove the now-harmless tmp afterwards.
func linkOrRenameIfAbsent(tmp, fn string) (linked bool, err error) {
	return linkOrRenameWith(tmp, fn, os.Link, os.Rename)
}

func linkOrRenameWith(tmp, fn string, link, rename func(string, string) error) (linked bool, err error) {
	err = link(tmp, fn)
	if err == nil {
		return true, removeAfterLink(tmp)
	}
	if errors.Is(err, fs.ErrExist) {
		return false, fmt.Errorf("%s exists already. Choose another name", fn)
	}
	if !errors.Is(err, errors.ErrUnsupported) {
		return false, err
	}
	if err := checkNoFile(fn); err != nil {
		return false, err
	}
	err = rename(tmp, fn)
	return err == nil, err
}

// removeAfterLink removes the now-harmless tmp file after a successful link.
// It's a variable, not a direct os.Remove call, only so a test can make it
// fail without needing an actual permissions or filesystem trick: see
// TestExportTraceToFileSucceedsWhenRemovingPartialFails in txtracingcmd_test.go.
var removeAfterLink = os.Remove

// linkOrRenameForExport is a variable, not a direct call to
// linkOrRenameIfAbsent, only so a test can make it report failure without an
// error, exercising exportTraceToFile's defensive fallback for that case: see
// TestExportTraceToFileAlwaysErrorsWhenNotLinked in txtracingcmd_test.go.
var linkOrRenameForExport = linkOrRenameIfAbsent

func exportTraceGz(w io.Writer, encode func(io.Writer) error) error {
	writer := gzip.NewWriter(w)
	if err := encode(writer); err != nil {
		// A pipe can already contain bytes. Do not give partial output a
		// valid gzip trailer after a read or write failed.
		return err
	}
	return writer.Close()
}

// withTraces opens the databases of the node for fn. It also returns an error if
// a database can't be closed, because then the last changes may be missing.
func withTraces(ctx *cli.Context, fn func(*gossip.Store) error) error {
	cfg := makeAllConfigs(ctx)
	return withTracesFrom(makeCheckedDBsProducers(cfg), cfg, fn)
}

func withTracesFrom(producers map[multidb.TypeName]kvdb.IterableDBProducer, cfg *config, fn func(*gossip.Store) error) error {
	dbs := &openDBs{open: make(map[*trackedDB]bool)}
	gdb, err := makeGossipStoreTrace(makeDirectDBsProducerFrom(dbs.track(producers), cfg), cfg)
	if err != nil {
		return errors.Join(err, dbs.close())
	}
	err = fn(gdb)
	gdb.Close() // only logs errors
	return errors.Join(err, dbs.close())
}

// openDBs keeps the databases that are open, and the errors of closing them.
type openDBs struct {
	mu   sync.Mutex
	open map[*trackedDB]bool
	err  error
}

type trackedProducer struct {
	kvdb.IterableDBProducer
	dbs *openDBs
}

type trackedDB struct {
	kvdb.Store
	dbs *openDBs
}

func (dbs *openDBs) track(producers map[multidb.TypeName]kvdb.IterableDBProducer) map[multidb.TypeName]kvdb.IterableDBProducer {
	res := make(map[multidb.TypeName]kvdb.IterableDBProducer, len(producers))
	for typ, producer := range producers {
		res[typ] = &trackedProducer{producer, dbs}
	}
	return res
}

func (p *trackedProducer) OpenDB(name string) (kvdb.Store, error) {
	db, err := p.IterableDBProducer.OpenDB(name)
	if err != nil {
		return nil, err
	}
	tracked := &trackedDB{db, p.dbs}
	p.dbs.mu.Lock()
	defer p.dbs.mu.Unlock()
	p.dbs.open[tracked] = true
	return tracked, nil
}

func (db *trackedDB) Close() error {
	db.dbs.mu.Lock()
	defer db.dbs.mu.Unlock()
	delete(db.dbs.open, db)
	err := db.Store.Close()
	db.dbs.err = errors.Join(db.dbs.err, err)
	return err
}

// close closes the databases that are still open, and returns the errors of all.
func (dbs *openDBs) close() error {
	dbs.mu.Lock()
	defer dbs.mu.Unlock()
	for db := range dbs.open {
		dbs.err = errors.Join(dbs.err, db.Store.Close())
		delete(dbs.open, db)
	}
	if dbs.err != nil {
		return fmt.Errorf("failed to close the databases, so the last changes may be missing: %w", dbs.err)
	}
	return nil
}

// makeGossipStoreTrace opens a gossip store with trace transactions enabled.
func makeGossipStoreTrace(producer kvdb.FlushableDBProducer, cfg *config) (*gossip.Store, error) {
	cfg.OperaStore.TraceTransactions = true
	gdb := gossip.NewStore(producer, cfg.OperaStore)
	if gdb.TxTraceStore() == nil {
		return nil, errors.New("transaction traces db store is not initialized")
	}
	return gdb, nil
}

func exportTraceTo(w io.Writer, gdb *gossip.Store, from, to idx.Block, recordLimit uint64) error {
	start, reported := time.Now(), time.Now()
	var counter, missing int
	for i := from; i <= to; i++ {
		txs, found, err := gdb.TraceBlockTransactions(i)
		if err != nil {
			return fmt.Errorf("block %d: %w", i, err)
		}
		if !found {
			missing++
		}
		for _, tx := range txs {
			traces, present, traceErr := gdb.TxTraceStore().LookupTx(tx.Hash())
			if traceErr != nil {
				return fmt.Errorf("block %d: failed to read trace for tx %s: %w", i, tx.Hash(), traceErr)
			}
			if present {
				counter++
				if err := writeTraceRecord(w, TracePayload{tx.Hash(), traces}, recordLimit); err != nil {
					return fmt.Errorf("block %d: failed to write trace for tx %s: %w", i, tx.Hash(), err)
				}
			}
			if time.Since(reported) >= statsReportLimit {
				log.Info("Exporting transaction traces", "at block", i, "exported", counter, "elapsed", common.PrettyDuration(time.Since(start)))
				reported = time.Now()
			}
		}
		if i == to { // Avoid wrapping at MaxUint64, even when the block is missing.
			break
		}
	}
	log.Info("Exported transaction traces", "from block", from, "to block", to, "exported", counter, "blocks not found", missing, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}

func exportAllTraceTo(w io.Writer, gdb *gossip.Store, recordLimit uint64) error {
	start, reported := time.Now(), time.Now()
	var counter int
	var exportErr error

	readErr := gdb.TxTraceStore().ForEachTxtrace(func(key common.Hash, traces []byte) bool {
		counter++
		exportErr = writeTraceRecord(w, TracePayload{key, traces}, recordLimit)
		if exportErr != nil {
			return false
		}
		if time.Since(reported) >= statsReportLimit {
			log.Info("Exporting all transaction traces", "exported", counter, "elapsed", common.PrettyDuration(time.Since(start)))
			reported = time.Now()
		}
		return true
	})
	if err := errors.Join(exportErr, readErr); err != nil {
		return err
	}
	log.Info("Exported all transaction traces", "exported", counter, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}

func deleteTraces(gdb *gossip.Store, from, to idx.Block) error {
	to, err := limitRange(gdb, from, to)
	if err != nil {
		return err
	}
	log.Info("Deleting transaction traces", "from block", from, "to block", to)
	start, reported := time.Now(), time.Now()
	var counter, missing int
	stopped := func(block idx.Block, tx common.Hash, err error) error {
		return fmt.Errorf("stopped at block %d, tx %s, after %d traces were deleted. The command can run again: %w", block, tx, counter, err)
	}

	for i := from; i <= to; i++ {
		txs, found, err := gdb.TraceBlockTransactions(i)
		if err != nil {
			return fmt.Errorf("stopped at block %d, after %d traces were deleted. The command can run again: %w", i, counter, err)
		}
		if !found {
			missing++
		}
		for _, tx := range txs {
			_, present, err := gdb.TxTraceStore().LookupTx(tx.Hash())
			if err != nil {
				return stopped(i, tx.Hash(), fmt.Errorf("failed to read trace: %w", err))
			}
			if present {
				if err := gdb.TxTraceStore().RemoveTxTrace(tx.Hash()); err != nil {
					return stopped(i, tx.Hash(), fmt.Errorf("failed to delete trace: %w", err))
				}
				counter++
				if time.Since(reported) >= statsReportLimit {
					log.Info("Deleting traces", "deleted", counter, "elapsed", common.PrettyDuration(time.Since(start)))
					reported = time.Now()
				}
			}
		}
		if i == to { // Avoid wrapping at MaxUint64, even when the block is missing.
			break
		}
	}
	log.Info("Deleting transaction traces done", "deleted", counter, "blocks not found", missing, "from block", from, "to block", to, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}
