package gossip

import (
	"encoding/json"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/opentracing/opentracing-go"
	"github.com/opentracing/opentracing-go/mocktracer"
	"github.com/stretchr/testify/require"

	gossiptxtrace "github.com/Fantom-foundation/go-opera/gossip/txtrace"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/logger"
	"github.com/Fantom-foundation/go-opera/tracing"
	"github.com/Fantom-foundation/go-opera/txtrace"
	"github.com/Fantom-foundation/go-opera/utils"
)

// A block that skips a transaction must close that transaction's tracing span, and no
// other one. It must also correct the position in the stored traces of the later ones.
func TestBlockWithSkippedTx(t *testing.T) {
	logger.SetTestMode(t)

	tracer := mocktracer.New()
	prevTracer := opentracing.GlobalTracer()
	opentracing.SetGlobalTracer(tracer)
	tracing.SetEnabled(true)
	defer func() {
		tracing.SetEnabled(false)
		opentracing.SetGlobalTracer(prevTracer)
	}()

	env := newTestEnv(2, 3)
	defer env.Close()
	env.store.txtraceStore = gossiptxtrace.NewStore(memorydb.New())

	applied := env.Transfer(1, 2, utils.ToVC(1))
	env.incNonce(env.Address(1)) // the nonce gap makes the block skip the next transaction
	skipped := env.Transfer(1, 2, utils.ToVC(1))
	moved := env.Transfer(2, 3, utils.ToVC(1))
	for _, tx := range []*types.Transaction{applied, skipped} {
		tracing.StartTx(tx.Hash(), "test")
	}

	// Put the three transactions into exactly one event. An event that is built but
	// not emitted is built again with the same sequence number.
	const creator = idx.ValidatorID(1)
	var seq idx.Event
	env.callback.buildEvent = func(e *inter.MutableEventPayload) {
		if e.Creator() != creator {
			return
		}
		if seq == 0 {
			seq = e.Seq()
		}
		if e.Seq() == seq {
			e.SetTxs(types.Transactions{applied, skipped, moved})
		}
	}
	// Make the next block seal the epoch. That adds internal transactions, which
	// come first and shift the positions of the transactions above.
	bs, es := env.store.GetBlockEpochState()
	bs.AdvanceEpochs = 1
	env.store.SetBlockEpochState(bs, es)
	confirmed := false
	env.callback.onEventConfirmed = func(e inter.EventI) {
		confirmed = confirmed || e.AnyTxs()
	}
	require.NoError(t, env.EmitUntil(func() bool { return confirmed }))
	require.Equal(t, es.Epoch+1, env.store.GetEpoch(), "the block must seal the epoch")
	require.Equal(t, uint64(1), env.State().GetNonce(env.Address(1)), "only the first transaction of validator 1 must be applied")

	var closed []string
	for _, span := range tracer.FinishedSpans() {
		if span.Tag("exit") == "BlockProcessor.skipped" {
			closed = append(closed, span.Tag("txhash").(string))
		}
	}
	require.Equal(t, []string{skipped.Hash().String()}, closed)

	for _, tx := range []*types.Transaction{applied, moved} {
		raw, err := env.store.TxTraceStore().GetTx(tx.Hash())
		require.NoError(t, err)
		var traces []txtrace.ActionTrace
		require.NoError(t, json.Unmarshal(raw, &traces))
		require.NotEmpty(t, traces)
		pos := env.store.evm.GetTxPosition(tx.Hash())
		require.NotNil(t, pos)
		require.Equal(t, uint64(pos.BlockOffset), traces[0].TransactionPosition)
	}
}
