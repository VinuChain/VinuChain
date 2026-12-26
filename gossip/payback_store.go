package gossip

import (
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
)

// PaybackStore implements payback.Store on top of Store.
type PaybackStore struct {
	store *Store
}

func NewPaybackStore(s *Store) *PaybackStore {
	return &PaybackStore{s}
}

func (ps *PaybackStore) GetLatestBlockIndex() uint64 {
	return uint64(ps.store.GetLatestBlockIndex())
}

func (ps *PaybackStore) GetHistoryEpochState(i idx.Epoch) *iblockproc.EpochState {
	return ps.store.GetHistoryEpochState(i)
}

func (ps *PaybackStore) GetRules() opera.Rules {
	return ps.store.GetRules()
}

func (ps *PaybackStore) GetCurrentEpoch() idx.Epoch {
	return ps.store.GetEpoch()
}

func (ps *PaybackStore) GetBlock(i idx.Block) *inter.Block {
	return ps.store.GetBlock(i)
}
