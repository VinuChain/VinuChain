package gossip

import (
	"slices"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/gossip/itemsfetcher"
	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
)

// rejectingPool stores no transactions, and gives them these errors.
type rejectingPool struct {
	TxPool
	errs []error
}

func (pool rejectingPool) AddRemotes([]*types.Transaction) []error { return pool.errs }

// A transaction that didn't fit the budget must be fetched from its other
// announcers. Otherwise a peer could delay it with a batch that is too large.
// One that is rejected must not be fetched again.
func TestHandleTxs_FetchesDroppedTxAgain(t *testing.T) {
	h := &handler{
		txpool: rejectingPool{errs: []error{evmcore.ErrUnderpriced, evmcore.ErrTooManyAuthorizations}},
		txFetcher: itemsfetcher.New(DefaultConfig(cachescale.Identity).Protocol.TxFetcher, itemsfetcher.Callback{
			OnlyInterested: func(ids []interface{}) []interface{} { return ids },
			Suspend:        func() bool { return false },
		}),
	}
	h.txFetcher.Start()
	defer h.txFetcher.Stop()

	p := newPeer(ProtocolVersion, p2p.NewPeer(randFuzzID(), "sender", nil), &fuzzRW{}, DefaultPeerCacheConfig(cachescale.Identity))
	defer p.Close()

	rejected := types.NewTx(&types.LegacyTx{Nonce: 1})
	dropped := types.NewTx(&types.LegacyTx{Nonce: 2})
	requests := make(chan []interface{}, 10)
	request := func(ids []interface{}) error {
		requests <- ids
		return nil
	}
	timeout := time.After(10 * time.Second)
	next := func() []interface{} {
		select {
		case ids := <-requests:
			return ids
		case <-timeout:
			t.Fatal("nothing was requested")
			return nil
		}
	}
	ids := []interface{}{rejected.Hash(), dropped.Hash()}
	require.NoError(t, h.txFetcher.NotifyAnnounces("other", ids, time.Now(), request))
	require.Equal(t, ids, next())

	h.handleTxs(p, types.Transactions{rejected, dropped})
	got := next()
	for slices.Contains(got, interface{}(rejected.Hash())) { // requested before the fetcher knew
		got = next()
	}
	require.Equal(t, []interface{}{dropped.Hash()}, got)
}

// Announcements carry no authorizations, so only the number of hashes splits them.
func TestBroadcastTxs_SplitsHashesByNumber(t *testing.T) {
	local, remote := p2p.MsgPipe()
	defer func() { _ = local.Close() }()
	p := newPeer(ProtocolVersion, p2p.NewPeer(randFuzzID(), "receiver", nil), local, DefaultPeerCacheConfig(cachescale.Identity))
	defer p.Close()

	h := &handler{peers: newPeerSet()}
	h.config.Protocol.ThroughputImportance = 1 // with no latency importance, nobody gets full transactions
	require.NoError(t, h.peers.RegisterPeer(p, nil))

	var txs types.Transactions
	for nonce := uint64(0); nonce <= softLimitItems; nonce++ {
		txs = append(txs, types.NewTx(&types.SetCodeTx{Nonce: nonce, AuthList: make([]types.SetCodeAuthorization, 10)}))
	}
	h.BroadcastTxs(txs)

	for _, batch := range []types.Transactions{txs[:softLimitItems], txs[softLimitItems:]} {
		msg, err := remote.ReadMsg()
		require.NoError(t, err)
		require.EqualValues(t, NewEvmTxHashesMsg, msg.Code)
		var hashes []common.Hash
		require.NoError(t, msg.Decode(&hashes))
		require.Len(t, hashes, len(batch))
		for i, tx := range batch {
			require.Equal(t, tx.Hash(), hashes[i])
		}
	}
}
