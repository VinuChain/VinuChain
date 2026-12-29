package payback

import (
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
)

// Store is the chain data that PaybackCache reads. It is an interface because
// importing gossip here would be an import cycle. gossip.PaybackStore implements it.
type Store interface {
	GetLatestBlockIndex() uint64
	GetHistoryEpochState(i idx.Epoch) *iblockproc.EpochState
	GetRules() opera.Rules
	GetCurrentEpoch() idx.Epoch
	GetBlock(i idx.Block) *inter.Block
}
