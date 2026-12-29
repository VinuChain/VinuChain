package gossip

import (
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/protocols/dag/dagstream"
	"github.com/Fantom-foundation/go-opera/inter"
)

// Events from a stream use only the event quota. The stream quota is for block votes,
// block records and epoch packs. When it is full, events must still get through.
func TestEventsStreamResponse_UsesEventQuota(t *testing.T) {
	env := newTestEnv(1, 1)
	defer env.Close()
	h := env.handler
	h.syncStatus.Set(ssEvents)

	event, err := env.emitters[0].EmitEvent()
	require.NoError(t, err)
	require.NotNil(t, event)

	local, remote := p2p.MsgPipe()
	// If a message never comes, fail instead of blocking until the go test timeout.
	timer := time.AfterFunc(30*time.Second, func() { _ = remote.Close() })
	defer timer.Stop()
	p := newPeer(ProtocolVersion, p2p.NewPeer(randFuzzID(), "test-peer", nil), local, DefaultPeerCacheConfig(cachescale.Identity))
	defer p.Close()
	p.SetProgress(PeerProgress{Epoch: env.store.GetEpoch() + 1})
	require.NoError(t, h.peers.RegisterPeer(p, nil))
	require.NoError(t, h.dagLeecher.RegisterPeer(p.id))
	require.True(t, h.peerStreamQuota.Acquire(p.id, defaultMaxPendingPerPeer))

	// The handler drops stream events that are not part of a session. The leecher starts
	// a session with the only peer.
	h.dagLeecher.OnNewEpoch(env.store.GetEpoch())
	defer h.dagLeecher.Stop()
	// Close the pipe before Stop: the leecher may be blocked sending its next request.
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
	require.Equal(t, defaultMaxPendingPerPeer, h.peerStreamQuota.pending[p.id])
}
