package launcher

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/cmd/utils"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/status-im/keycard-go/hexutils"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/gossip/emitter"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/opera/genesisstore"
	"github.com/Fantom-foundation/go-opera/utils/ioread"
)

const maxImportStreamSize = 600 * 1024 * 1024

// nextRLPRecord decodes the next RLP record from buffered into target, if
// there is one. stream.Reset(buffered, recordLimit) is called before every
// record, giving it a fresh recordLimit-byte budget each time; recordLimit
// bounds that one record, not the whole file. ok is false only when buffered
// is genuinely exhausted right before a new record would start: without the
// per-record Reset, a single stream's budget running out exactly between two
// records reads back as the same io.EOF as a genuine end of file, so this
// still can't tell a limit cut off from a file actually truncated there by
// something else (an interrupted write, for instance) — see the import
// commands' help text for that case. Any other error, decoding included, is
// returned. Shared by importTraceFile (txtracingcmd.go) and
// importEventRecords below, so the same tests cover both commands' use of
// it.
func nextRLPRecord(buffered *bufio.Reader, stream *rlp.Stream, recordLimit uint64, target interface{}) (ok bool, err error) {
	if _, err := buffered.Peek(1); err != nil {
		if err == io.EOF {
			return false, nil
		}
		return false, err
	}
	stream.Reset(buffered, recordLimit)
	if err := stream.Decode(target); err != nil {
		return false, err
	}
	return true, nil
}

func importEvm(ctx *cli.Context) error {
	if len(ctx.Args()) < 1 {
		utils.Fatalf("This command requires an argument.")
	}

	cfg := makeAllConfigs(ctx)

	rawDbs := makeDirectDBsProducer(cfg)
	gdb := makeGossipStore(rawDbs, cfg)
	defer gdb.Close()

	for _, fn := range ctx.Args() {
		log.Info("Importing EVM storage from file", "file", fn)
		if err := importEvmFile(fn, gdb); err != nil {
			log.Error("Import error", "file", fn, "err", err)
			return err
		}
		log.Info("Imported EVM storage from file", "file", fn)
	}

	return nil
}

func importEvmFile(fn string, gdb *gossip.Store) error {
	// Open the file handle and potentially unwrap the gzip stream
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

	return gdb.EvmStore().ImportEvm(reader)
}

func importEvents(ctx *cli.Context) error {
	if len(ctx.Args()) < 1 {
		utils.Fatalf("This command requires an argument.")
	}

	// avoid P2P interaction, API calls and events emitting
	cfg := makeAllConfigs(ctx)
	genesisStore := mayGetGenesisStore(ctx, cfg.Node.DataDir)
	cfg.Opera.Protocol.EventsSemaphoreLimit.Size = math.MaxUint32
	cfg.Opera.Protocol.EventsSemaphoreLimit.Num = math.MaxUint32
	cfg.Emitter.Validator = emitter.ValidatorConfig{}
	cfg.TxPool.Journal = ""
	cfg.Node.IPCPath = ""
	cfg.Node.HTTPHost = ""
	cfg.Node.WSHost = ""
	cfg.Node.NoUSB = true
	cfg.Node.P2P.ListenAddr = ""
	cfg.Node.P2P.NoDiscovery = true
	cfg.Node.P2P.BootstrapNodes = nil
	cfg.Node.P2P.DiscoveryV5 = false
	cfg.Node.P2P.BootstrapNodesV5 = nil
	cfg.Node.P2P.StaticNodes = nil
	cfg.Node.P2P.TrustedNodes = nil

	err := importEventsToNode(ctx, cfg, genesisStore, ctx.Args()...)
	if err != nil {
		return err
	}

	return nil
}

func importEventsToNode(ctx *cli.Context, cfg *config, genesisStore *genesisstore.Store, args ...string) error {
	node, svc, nodeClose := makeNode(ctx, cfg, genesisStore)
	defer nodeClose()
	startNode(ctx, node)

	for _, fn := range args {
		log.Info("Importing events from file", "file", fn)
		if err := importEventsFile(svc, fn); err != nil {
			log.Error("Import error", "file", fn, "err", err)
			return err
		}
	}
	return nil
}

func checkEventsFileHeader(reader io.Reader) error {
	headerAndVersion := make([]byte, len(eventsFileHeader)+len(eventsFileVersion))
	err := ioread.ReadAll(reader, headerAndVersion)
	if err != nil {
		return err
	}
	if !bytes.Equal(headerAndVersion[:len(eventsFileHeader)], eventsFileHeader) {
		return errors.New("expected an events file, mismatched file header")
	}
	if !bytes.Equal(headerAndVersion[len(eventsFileHeader):], eventsFileVersion) {
		got := hexutils.BytesToHex(headerAndVersion[len(eventsFileHeader):])
		expected := hexutils.BytesToHex(eventsFileVersion)
		return fmt.Errorf("wrong version of events file, got=%s, expected=%s", got, expected)
	}
	return nil
}

func importEventsFile(srv *gossip.Service, fn string) error {
	// Watch for Ctrl-C while the import is running.
	// If a signal is received, the import will stop.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(interrupt)

	// wait until snapshot generation is complete
	for srv.EvmSnapshotGeneration() {
		select {
		case <-interrupt:
			return fmt.Errorf("interrupted")
		case <-time.After(100 * time.Millisecond):
			continue
		}
	}

	// Open the file handle and potentially unwrap the gzip stream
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

	buffered := bufio.NewReader(reader)

	// Check file version and header
	if err := checkEventsFileHeader(buffered); err != nil {
		return err
	}

	start := time.Now()
	processBatch := func(batch inter.EventPayloads) (hash.Event, error) {
		done := make(chan struct{})
		err := srv.DagProcessor().Enqueue("", batch.Bases(), true, nil, func() {
			done <- struct{}{}
		})
		if err != nil {
			return hash.Event{}, err
		}
		<-done
		return batch[batch.Len()-1].ID(), nil
	}

	events, txs, last, err := importEventRecords(buffered, maxImportStreamSize, interrupt, 8*1024*1024, processBatch)
	if err != nil {
		return err
	}
	srv.WaitBlockEnd()
	log.Info("Events import is finished", "file", fn, "last", last.String(), "imported", events, "txs", txs, "elapsed", common.PrettyDuration(time.Since(start)))

	return nil
}

// importEventRecords reads RLP-encoded event payloads from buffered, groups
// them into batches by epoch and a size budget, and calls processBatch for
// each complete batch. events and txs only count
// a batch once processBatch has actually returned success for it: a
// failure while decoding the next record, or while processing a batch,
// never reports an event as imported that was only ever appended to the
// waiting batch and never actually handed to processBatch.
func importEventRecords(buffered *bufio.Reader, recordLimit uint64, interrupt <-chan os.Signal, maxBatchSize int, processBatch func(inter.EventPayloads) (hash.Event, error)) (events, txs int, last hash.Event, err error) {
	stream := rlp.NewStream(nil, 0)
	batch := make(inter.EventPayloads, 0, 8*1024)
	batchSize := 0
	epoch := idx.Epoch(0)

	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		newLast, ferr := processBatch(batch)
		if ferr != nil {
			return ferr
		}
		last = newLast
		events += batch.Len()
		for _, e := range batch {
			txs += e.Txs().Len()
		}
		batch = batch[:0]
		batchSize = 0
		return nil
	}

	for {
		select {
		case <-interrupt:
			return events, txs, last, fmt.Errorf("interrupted after importing %d event(s)", events)
		default:
		}
		e := new(inter.EventPayload)
		ok, decErr := nextRLPRecord(buffered, stream, recordLimit, e)
		if decErr != nil {
			return events, txs, last, fmt.Errorf("after importing %d event(s): %w", events, decErr)
		}
		if !ok {
			if ferr := flush(); ferr != nil {
				return events, txs, last, fmt.Errorf("after importing %d event(s): %w", events, ferr)
			}
			return events, txs, last, nil
		}
		if e.Epoch() != epoch || batchSize >= maxBatchSize {
			if ferr := flush(); ferr != nil {
				return events, txs, last, fmt.Errorf("after importing %d event(s): %w", events, ferr)
			}
		}
		epoch = e.Epoch()
		batch = append(batch, e)
		batchSize += 1024 + e.Size()
	}
}
