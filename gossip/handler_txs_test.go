package gossip

import (
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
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
// announcers, unlike one that is rejected. Otherwise a peer could delay it with a batch that is too large.
func TestHandleTxs_FetchesDroppedTxAgain(t *testing.T) {
	env := newTestEnv(1, 3)
	defer env.Close()
	h := env.handler
	h.txpool = rejectingPool{h.txpool, []error{evmcore.ErrUnderpriced, evmcore.ErrTooManyAuthorizations}}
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
	next := func() []interface{} {
		select {
		case ids := <-requests:
			return ids
		case <-time.After(10 * time.Second):
			t.Fatal("nothing was requested")
			return nil
		}
	}
	ids := []interface{}{rejected.Hash(), dropped.Hash()}
	require.NoError(t, h.txFetcher.NotifyAnnounces("other", ids, time.Now(), request))
	require.Equal(t, ids, next())

	h.handleTxs(p, types.Transactions{rejected, dropped})
	require.Equal(t, []interface{}{dropped.Hash()}, next())
}
