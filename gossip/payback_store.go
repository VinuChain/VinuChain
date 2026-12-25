package gossip

import (
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
)

// PaybackStore is a wrapper around gossip.Store
type PaybackStore struct {
	store *Store
}

// NewPaybackStore creates a new PaybackStore
func NewPaybackStore(s *Store) *PaybackStore {
	return &PaybackStore{s}
}

// GetLatestBlockIndex returns the latest block index
func (ps *PaybackStore) GetLatestBlockIndex() uint64 {
	return uint64(ps.store.GetLatestBlockIndex())
}

// GetHistoryEpochState returns the state of the epoch with index i
func (ps *PaybackStore) GetHistoryEpochState(i idx.Epoch) *iblockproc.EpochState {
	return ps.store.GetHistoryEpochState(i)
}

// GetRules returns the rules
func (ps *PaybackStore) GetRules() opera.Rules {
	return ps.store.GetRules()
}

// GetCurrentEpoch returns the current epoch
func (ps *PaybackStore) GetCurrentEpoch() idx.Epoch {
	return ps.store.GetEpoch()
}

// GetBlock returns the block
func (ps *PaybackStore) GetBlock(i idx.Block) *inter.Block {
	return ps.store.GetBlock(i)
}
