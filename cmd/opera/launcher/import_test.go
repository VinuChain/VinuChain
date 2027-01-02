package launcher

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"flag"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/stretchr/testify/require"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/inter"
)

var errFakeProcessBatch = errors.New("fake processBatch failure")

// fakeEventPayload builds the minimal event needed to round-trip through RLP
// encode/decode, matching the inter package's own emptyEvent test helper
// (inter/event_serializer_test.go), which import_test.go can't import
// because it lives in a _test.go file.
func fakeEventPayload(epoch idx.Epoch) *inter.EventPayload {
	return eventWithExtra(epoch, nil)
}

func eventWithExtra(epoch idx.Epoch, extra []byte) *inter.EventPayload {
	e := inter.MutableEventPayload{}
	e.SetVersion(1)
	e.SetEpoch(epoch)
	e.SetParents(hash.Events{})
	e.SetExtra(extra)
	e.SetTxs(types.Transactions{})
	e.SetPayloadHash(inter.EmptyPayloadHash(1))
	return e.Build()
}

func encodeEventRecords(t *testing.T, events ...*inter.EventPayload) *bufio.Reader {
	t.Helper()
	var buf bytes.Buffer
	for _, e := range events {
		require.NoError(t, rlp.Encode(&buf, e))
	}
	return bufio.NewReader(&buf)
}

// TestImportEventRecordsCountsOnlyProcessedBatches proves that
// importEventRecords reports events (and txs) only for batches
// processBatch has actually succeeded on, never for a batch that was only
// ever appended while waiting for the next one, then handed to a
// processBatch call that failed.
func TestImportEventRecordsCountsOnlyProcessedBatches(t *testing.T) {
	e1 := eventWithTransactions(1, 2)
	e2 := eventWithTransactions(2, 3)
	buffered := encodeEventRecords(t, e1, e2)

	var processed int
	processBatch := func(batch inter.EventPayloads) (hash.Event, error) {
		processed++
		if processed == 1 {
			require.Equal(t, 1, batch.Len())
			return batch[0].ID(), nil
		}
		return hash.Event{}, errFakeProcessBatch
	}

	events, txs, last, err := importEventRecords(buffered, maxImportStreamSize, nil, 8*1024*1024, processBatch)

	require.ErrorIs(t, err, errFakeProcessBatch)
	require.Equal(t, 1, events, "only the first, successfully submitted batch should be counted")
	require.Equal(t, 2, txs)
	require.Equal(t, e1.ID(), last)
	require.Equal(t, 2, processed, "both batches must have reached processBatch")
}

// A change of epoch submits the first batch. EOF submits the second.
func TestImportEventRecordsCountsAllOnSuccess(t *testing.T) {
	e1 := eventWithTransactions(1, 2)
	e2 := eventWithTransactions(2, 3)
	buffered := encodeEventRecords(t, e1, e2)

	var submitted hash.Events
	processBatch := func(batch inter.EventPayloads) (hash.Event, error) {
		require.Equal(t, 1, batch.Len())
		submitted = append(submitted, batch[0].ID())
		return batch[0].ID(), nil
	}

	events, txs, last, err := importEventRecords(buffered, maxImportStreamSize, nil, 8*1024*1024, processBatch)

	require.NoError(t, err)
	require.Equal(t, hash.Events{e1.ID(), e2.ID()}, submitted)
	require.Equal(t, 2, events)
	require.Equal(t, 5, txs)
	require.Equal(t, e2.ID(), last)
}

// TestImportEventRecordsFailsOnTruncatedRecord proves a good record followed
// by one cut off mid-way fails the import, instead of silently stopping as
// if the good record were the last one in the file: cutting mid-record
// leaves a byte for buffered.Peek to see, so nextRLPRecord's decode attempt
// hits a real error, not the io.EOF a genuine end of file would give it.
func TestImportEventRecordsFailsOnTruncatedRecord(t *testing.T) {
	e1 := fakeEventPayload(1)
	e2 := fakeEventPayload(1)

	var buf bytes.Buffer
	require.NoError(t, rlp.Encode(&buf, e1))
	var e2buf bytes.Buffer
	require.NoError(t, rlp.Encode(&e2buf, e2))
	require.Greater(t, e2buf.Len(), 4, "test setup: e2 must have enough bytes to cut in half")
	buf.Write(e2buf.Bytes()[:e2buf.Len()/2])
	buffered := bufio.NewReader(&buf)

	processBatch := func(batch inter.EventPayloads) (hash.Event, error) {
		t.Fatal("processBatch must not be called: the truncated record should fail before the good one's batch is ever flushed")
		return hash.Event{}, nil
	}

	events, _, _, err := importEventRecords(buffered, maxImportStreamSize, nil, 8*1024*1024, processBatch)

	require.Error(t, err)
	require.Equal(t, 0, events, "the good record before the cut must not be reported as submitted")
}

func TestImportEventsRejectsOversizedRecord(t *testing.T) {
	first, pending := fakeEventPayload(1), fakeEventPayload(2)
	big := eventWithExtra(2, bytes.Repeat([]byte{1}, 256))
	data, err := rlp.EncodeToBytes(big)
	require.NoError(t, err)
	input := encodeEventRecords(t, first, pending, big)
	var submitted hash.Events
	process := func(batch inter.EventPayloads) (hash.Event, error) {
		for _, e := range batch {
			submitted = append(submitted, e.ID())
		}
		return batch[batch.Len()-1].ID(), nil
	}
	count, _, last, err := importEventRecords(input, uint64(len(data)-1), nil, 8*1024*1024, process)
	require.ErrorContains(t, err, "after submitting 1 event(s)")
	require.Equal(t, 1, count)
	require.Equal(t, first.ID(), last)
	require.Equal(t, hash.Events{first.ID()}, submitted)
}

func TestImportEventRecordBoundaries(t *testing.T) {
	event := fakeEventPayload(1)
	encoded, err := rlp.EncodeToBytes(event)
	require.NoError(t, err)
	limit := uint64(len(encoded))
	t.Run("exact limit and size flush", func(t *testing.T) {
		batches := 0
		count, _, _, err := importEventRecords(encodeEventRecords(t, event, event), limit, nil, 1, func(batch inter.EventPayloads) (hash.Event, error) {
			require.Equal(t, 1, batch.Len())
			batches++
			return batch[0].ID(), nil
		})
		require.NoError(t, err)
		require.Equal(t, 2, batches)
		require.Equal(t, 2, count)
	})
	t.Run("interrupt with a pending batch", func(t *testing.T) {
		stop := make(chan os.Signal, 1)
		count, _, last, err := importEventRecords(encodeEventRecords(t, event, event), limit, stop, 1, func(batch inter.EventPayloads) (hash.Event, error) {
			stop <- os.Interrupt
			return batch[0].ID(), nil
		})
		require.ErrorContains(t, err, "interrupted after submitting 1 event(s)")
		require.Equal(t, 1, count)
		require.Equal(t, event.ID(), last)
	})
	t.Run("interrupt during the final read", func(t *testing.T) {
		stop := make(interruptAtEOF, 1)
		input := bufio.NewReader(io.MultiReader(bytes.NewReader(encoded), stop))
		count, _, _, err := importEventRecords(input, limit, stop, 1, func(inter.EventPayloads) (hash.Event, error) {
			t.Fatal("an interrupted read must not submit the pending batch")
			return hash.Event{}, nil
		})
		require.ErrorContains(t, err, "interrupted after submitting 0 event(s)")
		require.Zero(t, count)
	})
	t.Run("missing gzip trailer", func(t *testing.T) {
		var compressed bytes.Buffer
		w := gzip.NewWriter(&compressed)
		_, err := w.Write(encoded)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		compressed.Truncate(compressed.Len() - 1)
		r, err := gzip.NewReader(&compressed)
		require.NoError(t, err)
		defer func() { _ = r.Close() }()
		count, _, _, err := importEventRecords(bufio.NewReader(r), limit, nil, 1, func(inter.EventPayloads) (hash.Event, error) {
			t.Fatal("a broken stream must not flush a pending batch")
			return hash.Event{}, nil
		})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Zero(t, count)
	})
}

func TestImportEventsReportsSubmissions(t *testing.T) {
	// The same record twice cannot be evidence of two distinct stored events.
	file := filepath.Join(t.TempDir(), "events")
	var data bytes.Buffer
	data.Write(eventsFileHeader)
	data.Write(eventsFileVersion)
	event := fakeEventPayload(1)
	require.NoError(t, rlp.Encode(&data, event))
	require.NoError(t, rlp.Encode(&data, event))
	require.NoError(t, os.WriteFile(file, data.Bytes(), 0600))
	cli := exec(t, "--datadir", t.TempDir(), "--fakenet", "0/1", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none", "import", "events", file)
	cli.WaitExit()
	out := cli.StderrText()
	require.Zero(t, cli.ExitStatus(), out)
	require.Contains(t, out, "submitted=2")
	require.NotContains(t, out, "imported=2")
}

func eventWithTransactions(epoch idx.Epoch, count int) *inter.EventPayload {
	e := new(inter.MutableEventPayload)
	e.SetVersion(1)
	e.SetEpoch(epoch)
	txs := make(types.Transactions, count)
	for i := range txs {
		txs[i] = types.NewTransaction(uint64(i+1), common.Address{}, new(big.Int), 0, new(big.Int), nil)
	}
	e.SetTxs(txs)
	e.SetPayloadHash(inter.CalcPayloadHash(e))
	return e.Build()
}

func TestImportEventsInterruptedDuringFinalBatch(t *testing.T) {
	event := eventWithTransactions(1, 2)
	stop := make(chan os.Signal, 1)
	events, txs, last, err := importEventRecords(encodeEventRecords(t, event), maxImportStreamSize, stop, 8*1024*1024, func(batch inter.EventPayloads) (hash.Event, error) {
		require.Len(t, batch, 1)
		stop <- os.Interrupt
		return batch[0].ID(), nil
	})
	require.ErrorContains(t, err, "interrupted after submitting 1 event(s)")
	require.Equal(t, 1, events)
	require.Equal(t, 2, txs)
	require.Equal(t, event.ID(), last)
}

func TestImportEventsHelp(t *testing.T) {
	require.NotContains(t, importCommand.ArgsUsage+importCommand.Description, "check=false")
	for _, command := range importCommand.Subcommands {
		if command.Name == "events" {
			require.NotContains(t, command.Description, "check=false")
			require.Contains(t, command.Description, "submitted")
			require.Contains(t, command.Description, "rejected")
			return
		}
	}
	t.Fatal("missing import events")
}

func TestImportEventFileInputs(t *testing.T) {
	for _, args := range [][]string{{}, {""}, {"events", ""}} {
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		require.NoError(t, flags.Parse(args))
		require.ErrorContains(t, importEvents(cli.NewContext(app, flags, nil)), "filename")
	}
	header := bytes.Join([][]byte{eventsFileHeader, eventsFileVersion}, nil)
	require.NoError(t, checkEventsFileHeader(bytes.NewReader(header)))
	for n := 0; n < len(header); n++ {
		require.Error(t, checkEventsFileHeader(bytes.NewReader(header[:n])))
	}
	wrong := bytes.Clone(header)
	wrong[0] ^= 1
	require.ErrorContains(t, checkEventsFileHeader(bytes.NewReader(wrong)), "mismatched file header")
	wrong = bytes.Clone(header)
	wrong[len(wrong)-1] ^= 1
	require.ErrorContains(t, checkEventsFileHeader(bytes.NewReader(wrong)), "wrong version")
}
