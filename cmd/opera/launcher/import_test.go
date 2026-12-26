package launcher

import (
	"bufio"
	"bytes"
	"errors"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter"
)

var errFakeProcessBatch = errors.New("fake processBatch failure")

// fakeEventPayload builds the minimal event needed to round-trip through RLP
// encode/decode, matching the inter package's own emptyEvent test helper
// (inter/event_serializer_test.go), which import_test.go can't import
// because it lives in a _test.go file.
func fakeEventPayload(epoch idx.Epoch) *inter.EventPayload {
	e := inter.MutableEventPayload{}
	e.SetVersion(1)
	e.SetEpoch(epoch)
	e.SetParents(hash.Events{})
	e.SetExtra([]byte{})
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
	e1 := fakeEventPayload(1)
	e2 := fakeEventPayload(2)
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

	events, txs, _, err := importEventRecords(buffered, maxImportStreamSize, nil, 8*1024*1024, processBatch)

	require.ErrorIs(t, err, errFakeProcessBatch)
	require.Equal(t, 1, events, "only the first, successfully processed batch should be counted")
	require.Equal(t, 0, txs)
	require.Equal(t, 2, processed, "both batches must have reached processBatch")
}

// TestImportEventRecordsCountsAllOnSuccess is a sanity check that when every
// batch succeeds, every event ends up counted, so the fix for overcounting
// a failed batch's events didn't just make importEventRecords undercount
// everything instead.
func TestImportEventRecordsCountsAllOnSuccess(t *testing.T) {
	e1 := fakeEventPayload(1)
	e2 := fakeEventPayload(2)
	buffered := encodeEventRecords(t, e1, e2)

	processBatch := func(batch inter.EventPayloads) (hash.Event, error) {
		return batch[batch.Len()-1].ID(), nil
	}

	events, _, _, err := importEventRecords(buffered, maxImportStreamSize, nil, 8*1024*1024, processBatch)

	require.NoError(t, err)
	require.Equal(t, 2, events)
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
	require.Equal(t, 0, events, "the good record before the cut must not be reported as imported")
}
