package payback

import (
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
)

// This interface is used by the QuotaService to get information about the chain
// It can be implemented by wraped gossip.Store with additional methods
type Store interface {
	// GetLatestBlockIndex() returns the latest block index
	GetLatestBlockIndex() uint64
	GetHistoryEpochState(i idx.Epoch) *iblockproc.EpochState
	GetRules() opera.Rules
	GetCurrentEpoch() idx.Epoch
	GetBlock(i idx.Block) *inter.Block
}
