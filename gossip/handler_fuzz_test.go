package gossip

import (
	"bytes"
	"math/rand"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/ethereum/go-ethereum/p2p/enode"
)

// The fuzz targets in this file send messages with arbitrary payloads to
// handler.handleMsg. An error for malformed input is expected. A panic or a hang is a
// bug. FUZZING.md says when each target runs.

// FuzzHandleMsg fuzzes a synced handler. It starts fewer components than
// FuzzHandleMsgDeep, so it leaves out the Request*Stream codes: they need the seeders.
func FuzzHandleMsg(f *testing.F) {
	f.Add([]byte{0x00})
	f.Add([]byte{0x04, 0x01, 0x02, 0x03})
	f.Add([]byte{0x02})

	fuzzHandleMsg(f, ssEvents, false, []uint64{
		HandshakeMsg,
		ProgressMsg,
		EvmTxsMsg,
		NewEvmTxHashesMsg,
		GetEvmTxsMsg,
		NewEventIDsMsg,
		GetEventsMsg,
		EventsMsg,
		EventsStreamResponse,
		BVsStreamResponse,
		BRsStreamResponse,
		EPsStreamResponse,
	})
}

// FuzzHandleMsgDeep fuzzes a synced handler with all message codes.
func FuzzHandleMsgDeep(f *testing.F) {
	f.Add([]byte{0x00})
	f.Add([]byte{0x04, 0x01, 0x02, 0x03})
	f.Add([]byte{0x02})
	f.Add([]byte{0x08})             // RequestEventsStream
	f.Add([]byte{0x0a, 0x01, 0x02}) // RequestBVsStream
	f.Add([]byte{0x0c, 0x03, 0x04}) // RequestBRsStream
	f.Add([]byte{0x0e, 0x05, 0x06}) // RequestEPsStream

	fuzzHandleMsg(f, ssEvents, true, []uint64{
		HandshakeMsg,
		ProgressMsg,
		EvmTxsMsg,
		NewEvmTxHashesMsg,
		GetEvmTxsMsg,
		NewEventIDsMsg,
		GetEventsMsg,
		EventsMsg,
		RequestEventsStream,
		EventsStreamResponse,
		RequestBVsStream,
		BVsStreamResponse,
		RequestBRsStream,
		BRsStreamResponse,
		RequestEPsStream,
		EPsStreamResponse,
	})
}

// FuzzHandleMsgDeepLLR fuzzes a handler that is not synced yet. Only then does the
// handler decode the BVs, BRs and EPs stream responses. FuzzHandleMsgDeep covers the tx
// and event codes, because the handler ignores incoming txs and events in this stage.
func FuzzHandleMsgDeepLLR(f *testing.F) {
	f.Add([]byte{0x00})             // HandshakeMsg
	f.Add([]byte{0x03, 0x01})       // BVsStreamResponse
	f.Add([]byte{0x05, 0x02})       // BRsStreamResponse
	f.Add([]byte{0x07, 0x03})       // EPsStreamResponse
	f.Add([]byte{0x02, 0x04, 0x05}) // RequestBVsStream

	fuzzHandleMsg(f, ssUnknown, true, []uint64{
		HandshakeMsg,
		ProgressMsg,
		RequestBVsStream,
		BVsStreamResponse,
		RequestBRsStream,
		BRsStreamResponse,
		RequestEPsStream,
		EPsStreamResponse,
	})
}

// fuzzHandleMsg fuzzes handleMsg in the given sync stage. The first byte of the input
// selects one of the codes, and the rest is the payload.
func fuzzHandleMsg(f *testing.F, stage syncStage, startSeeders bool, codes []uint64) {
	// An earlier test may have left the global logger writing to its own t.Log, which
	// panics after that test has ended.
	prevHandler := log.Root().GetHandler()
	log.Root().SetHandler(log.DiscardHandler())
	defer log.Root().SetHandler(prevHandler)

	env := newTestEnv(1, 3)
	defer env.Close()
	h := env.handler
	// In the wrong stage, the handler drops txs, events or stream responses before it
	// decodes them, without an error. Txs also need MarkMaybeSynced.
	h.syncStatus.MarkMaybeSynced()
	h.syncStatus.Set(stage)

	// Start the components that handleMsg can send work to. Without a running reader, it
	// would block once a component's channel is full. The leechers stay off: no peer is
	// registered with them, so they would have nothing to do. No stream session is active
	// either, so the handler drops every stream response before a processor gets it.
	components := []interface {
		Start()
		Stop()
	}{h.dagFetcher, h.txFetcher, h.checkers.Heavycheck, h.dagProcessor}
	if startSeeders {
		components = append(components, h.dagSeeder, h.epProcessor, h.epSeeder,
			h.bvProcessor, h.bvSeeder, h.brProcessor, h.brSeeder)
	}
	for _, c := range components {
		c.Start()
		defer c.Stop()
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		msg := p2p.Msg{
			Code:    codes[int(data[0])%len(codes)],
			Size:    uint32(len(data) - 1),
			Payload: bytes.NewReader(data[1:]),
		}
		// Each input gets a new ID, so inputs do not share a rate limit or a quota.
		peer := newPeer(
			ProtocolVersion,
			p2p.NewPeer(randFuzzID(), "fuzz-peer", []p2p.Cap{}),
			&fuzzRW{msg},
			DefaultPeerCacheConfig(cachescale.Identity),
		)
		defer peer.Close()
		// The peer is never registered, so unregisterPeer does not remove these.
		defer func() {
			h.peerRateLimit.RemovePeer(peer.id)
			h.peerEventQuota.RemovePeer(peer.id)
			h.peerStreamQuota.RemovePeer(peer.id)
		}()
		_ = h.handleMsg(peer)
	})
}

// fuzzRW is a p2p.MsgReadWriter that returns one message and ignores writes.
type fuzzRW struct {
	msg p2p.Msg
}

func (rw *fuzzRW) ReadMsg() (p2p.Msg, error) {
	return rw.msg, nil
}

func (rw *fuzzRW) WriteMsg(p2p.Msg) error {
	return nil
}

func randFuzzID() (id enode.ID) {
	for i := range id {
		id[i] = byte(rand.Intn(255))
	}
	return id
}
