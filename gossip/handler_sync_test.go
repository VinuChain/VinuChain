package gossip

import (
	"testing"

	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/protocols/dag/dagstream"
	"github.com/Fantom-foundation/go-opera/inter"
)

// Events from a stream count against the event quota. They must not use up the stream
// quota, which is for block votes, block records and epoch packs.
func TestEventsStreamResponse_UsesEventQuota(t *testing.T) {
	env := newTestEnv(1, 1)
	defer env.Close()
	h := env.handler
	h.syncStatus.Set(ssEvents)

	var event *inter.EventPayload
	require.NoError(t, env.EmitUntil(func() bool {
		env.store.ForEachEvent(env.store.GetEpoch(), func(e *inter.EventPayload) bool {
			event = e
			return false
		})
		return event != nil
	}))

	local, remote := p2p.MsgPipe()
	p := newPeer(ProtocolVersion, p2p.NewPeer(randFuzzID(), "test-peer", nil), local, DefaultPeerCacheConfig(cachescale.Identity))
	defer p.Close()
	p.SetProgress(PeerProgress{Epoch: env.store.GetEpoch() + 1})
	require.NoError(t, h.peers.RegisterPeer(p, nil))
	require.NoError(t, h.dagLeecher.RegisterPeer(p.id))

	// The leecher starts a session with the only peer. The handler drops events without one.
	h.dagLeecher.OnNewEpoch(env.store.GetEpoch())
	defer h.dagLeecher.Stop()
	defer func() { _ = remote.Close() }()
	msg, err := remote.ReadMsg()
	require.NoError(t, err)
	require.EqualValues(t, RequestEventsStream, msg.Code)
	var request dagstream.Request
	require.NoError(t, msg.Decode(&request))

	go func() {
		_ = p2p.Send(remote, EventsStreamResponse, dagChunk{
			SessionID: request.Session.ID,
			Events:    inter.EventPayloads{event},
		})
	}()
	require.NoError(t, h.handleMsg(p))

	// The event processor is not running, so the event keeps its place in the quota.
	require.Equal(t, 1, h.peerEventQuota.pending[p.id])
	require.Zero(t, h.peerStreamQuota.pending[p.id])
}
