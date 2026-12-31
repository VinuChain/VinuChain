package gossip

import (
	"fmt"
	"math"
	"math/big"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/misc"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"

	"github.com/Fantom-foundation/go-opera/ethapi"
	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/contracts/evmwriter"
)

// upgradeDistance is how many blocks before or after a recorded upgrade nodes may
// have run another release than the rules of a block suggest. On mainnet, that is
// about three epochs.
const upgradeDistance = 5000

// BlockReplay returns what a replay of the block needs to run its transactions
// as OperaEVMProcessor did.
func (b *EthAPIBackend) BlockReplay(evmBlock *evmcore.EvmBlock) (*ethapi.BlockReplay, error) {
	store, n := b.svc.store, idx.Block(evmBlock.NumberU64())
	block := store.GetBlock(n)
	if block == nil {
		return nil, fmt.Errorf("block %d not found", n)
	}
	// The genesis transactions ran on a state that no block holds, so the block
	// they made can't be replayed. No epoch is recorded for it.
	if genesis := store.GetGenesisBlockIndex(); genesis != nil && n <= *genesis && store.FindBlockEpoch(n) == 0 {
		return nil, ethapi.ErrGenesisBlock
	}
	var before opera.Upgrades
	for _, upgrade := range store.GetUpgradeHeights() {
		if upgrade.Height == n+1 && contractUpgrades(upgrade.Upgrades) != contractUpgrades(before) {
			return nil, fmt.Errorf("block %d activated a contract upgrade between two transactions, which a replay can't repeat", n)
		}
		before = upgrade.Upgrades
	}
	epoch := store.FindBlockEpoch(n)
	es := store.GetHistoryEpochState(epoch)
	if es == nil {
		return nil, fmt.Errorf("the rules of epoch %d are not available", epoch)
	}
	txs, err := b.replayTxs(evmBlock, block)
	if err != nil {
		return nil, err
	}

	// the contract at this address follows the rules of the block that is being
	// processed, so a replay gets its own
	writer := &evmwriter.PreCompiledContract{}
	writer.SetPaybackProxyAddr(es.Rules.Economy.QuotaCacheAddress)
	writer.SetElemont(es.Rules.Upgrades.Elemont)
	vmConfig := opera.DefaultVMConfig
	vmConfig.StatePrecompiles = map[common.Address]vm.PrecompiledStateContract{evmwriter.ContractAddress: writer}

	conditions, err := b.replayConditions(evmBlock, es.Rules)
	if err != nil {
		return nil, err
	}
	return &ethapi.BlockReplay{Txs: txs, VMConfig: vmConfig, Conditions: conditions}, nil
}

// contractUpgrades returns only the upgrades for which BlockProcessor changes a
// contract, or uses another one, in the middle of the block that activates them.
// All other upgrades start with the next block.
func contractUpgrades(u opera.Upgrades) opera.Upgrades {
	return opera.Upgrades{
		SfcV2:          u.SfcV2,
		SfcV2Patch:     u.SfcV2Patch,
		SfcV2Patch2:    u.SfcV2Patch2,
		SfcV2Patch3:    u.SfcV2Patch3,
		SfcV2Patch4:    u.SfcV2Patch4,
		SfcV2Patch5:    u.SfcV2Patch5,
		SfcV2Patch6:    u.SfcV2Patch6,
		SfcV2Patch7:    u.SfcV2Patch7,
		SfcV2Patch8:    u.SfcV2Patch8,
		SfcV2Patch9:    u.SfcV2Patch9,
		SfcV2Patch10:   u.SfcV2Patch10,
		PaybackV2:      u.PaybackV2,
		PaybackV2Patch: u.PaybackV2Patch,
	}
}

// replayTxs returns the block's transactions with the skipped ones. A block
// imported as a full record (genesis file or LLR sync) no longer lists them, so
// their stake reads can't be repeated, which can end in a state mismatch.
func (b *EthAPIBackend) replayTxs(evmBlock *evmcore.EvmBlock, block *inter.Block) ([]ethapi.ReplayTx, error) {
	all := evmBlock.Transactions
	if len(block.SkippedTxs) != 0 {
		// the same order as in GetBlockTxs
		all = make(types.Transactions, 0, len(evmBlock.Transactions)+len(block.SkippedTxs))
		for _, hashes := range [][]common.Hash{block.InternalTxs, block.Txs} {
			for _, h := range hashes {
				tx := b.svc.store.evm.GetTx(h)
				if tx == nil {
					return nil, fmt.Errorf("tx %s not found", h)
				}
				all = append(all, tx)
			}
		}
		for _, id := range block.Events {
			event := b.svc.store.GetEventPayload(id)
			if event == nil {
				return nil, fmt.Errorf("event %s not found", id.String())
			}
			all = append(all, event.Txs()...)
		}
	}
	res := make([]ethapi.ReplayTx, len(all))
	for i, tx := range all {
		res[i].Tx = tx
	}
	for _, i := range block.SkippedTxs {
		if int(i) >= len(res) {
			return nil, fmt.Errorf("skipped tx %d not found", i)
		}
		res[i].Skipped = true
	}
	return res, nil
}

// replayConditions returns the distinct ways a release could have processed the
// block: the one the current rules suggest, and, close to a recorded upgrade,
// every other one a release near that upgrade could have used instead, because
// the block doesn't say which release ran it. Away from an upgrade there is
// only one combination, so a block there never needs more than one replay;
// only close to an upgrade can it need more than one.
//
// v2.0.0-rc.1 used the minimum gas price as the base fee and other stake reads.
// Releases with the Elemont upgrade have the current stake reads, and since
// v2.0.3-elemont the base fee depends on the block before; v1.0.0-elemont to
// v2.0.2-elemont had the current stake reads and the minimum gas price. Nodes
// ran a newer release's stake reads before the upgrade became active, and some
// ran v2.0.2-elemont's combination on either side of the boundary.
func (b *EthAPIBackend) replayConditions(evmBlock *evmcore.EvmBlock, rules opera.Rules) ([]ethapi.ReplayConditions, error) {
	conditions := func(baseFee *big.Int, reads func(opera.Rules) func(common.Address, *vm.EVM)) ethapi.ReplayConditions {
		header := evmBlock.Header()
		header.GasLimit = math.MaxUint64
		header.BaseFee, header.BaseFeeFloor = baseFee, evmcore.BaseFeeFloorFor(rules)
		return ethapi.ReplayConditions{
			Context:       evmcore.NewEVMBlockContext(header, b.state, nil),
			NewStakeReads: func() func(common.Address, *vm.EVM) { return reads(rules) },
		}
	}
	minFee := evmcore.BaseFeeFloorFor(rules)
	computed, err := b.processingBaseFee(evmBlock, rules)
	if err != nil {
		return nil, err
	}
	otherFee := minFee != nil && minFee.Cmp(computed) != 0

	n := idx.Block(evmBlock.NumberU64())
	if rules.Upgrades.Elemont {
		res := []ethapi.ReplayConditions{conditions(computed, b.svc.paybackCache.BlockStakeReads)}
		if otherFee && b.closeToUpgrade(n, func(_, _ opera.Upgrades) bool { return true }) {
			// v2.0.2-elemont: the new stake reads, still with the flat fee.
			res = append(res, conditions(minFee, b.svc.paybackCache.BlockStakeReads))
		}
		return res, nil
	}
	res := []ethapi.ReplayConditions{conditions(minFee, b.svc.paybackCache.OldBlockStakeReads)}
	if (otherFee || rules.Upgrades.Podgorica) &&
		b.closeToUpgrade(n, func(before, after opera.Upgrades) bool { return !before.Elemont && after.Elemont }) {
		// a release with the current stake reads, already deployed before the
		// chain's own rules record the upgrade.
		res = append(res, conditions(computed, b.svc.paybackCache.BlockStakeReads))
		if otherFee && rules.Upgrades.Podgorica {
			// v2.0.2-elemont again, this time on the other side of the boundary:
			// the chain's rules don't yet say Elemont, but the node already made
			// the new stake reads and still used the flat fee. When the computed
			// fee already equals the flat one, this would be the same conditions
			// as the candidate just added, and without Podgorica there are no
			// stake reads, so the same as the first one.
			res = append(res, conditions(minFee, b.svc.paybackCache.BlockStakeReads))
		}
	}
	return res, nil
}

// closeToUpgrade returns whether the block is close to a recorded upgrade that
// matches.
func (b *EthAPIBackend) closeToUpgrade(n idx.Block, match func(before, after opera.Upgrades) bool) bool {
	heights := b.svc.store.GetUpgradeHeights()
	for i := 1; i < len(heights); i++ { // the first ones are the rules of the genesis
		h := heights[i].Height
		if n < h+upgradeDistance && h < n+upgradeDistance && match(heights[i-1].Upgrades, heights[i].Upgrades) {
			return true
		}
	}
	return false
}

// processingBaseFee returns the base fee that OperaEVMProcessor computes for the
// block. The header of a stored block doesn't have it.
func (b *EthAPIBackend) processingBaseFee(evmBlock *evmcore.EvmBlock, rules opera.Rules) (*big.Int, error) {
	if !rules.Upgrades.London {
		return nil, nil
	}
	minFee := new(big.Int).Set(rules.Economy.MinGasPrice)
	parentNum := idx.Block(evmBlock.NumberU64() - 1)
	// GetHeader silently falls back to empty rules, and so to a nil BaseFee, when
	// the parent's own epoch's rules are gone from history (they're pruned after
	// enough epochs pass); that looks exactly like a real pre-London parent, and
	// either way a plain nil would make this candidate the only one tried. Tell
	// the two apart first, so a missing history doesn't get silently treated as
	// London never having activated.
	// the same epoch that GetHeader takes the rules from
	parentBlock := b.svc.store.GetBlock(parentNum)
	if parentBlock == nil {
		return nil, fmt.Errorf("parent of block %d not found", evmBlock.NumberU64())
	}
	parentEpoch := parentBlock.Atropos.Epoch()
	if b.svc.store.GetHistoryEpochState(parentEpoch) == nil {
		return nil, fmt.Errorf("the rules of epoch %d, the parent of block %d, are not available", parentEpoch, evmBlock.NumberU64())
	}
	parent := b.state.GetHeader(evmBlock.ParentHash, uint64(parentNum))
	if parent == nil {
		return nil, fmt.Errorf("parent of block %d not found", evmBlock.NumberU64())
	}
	// CalcBaseFee doesn't read the fee of a parent from before London
	if parent.BaseFee == nil && b.ChainConfig().IsLondon(parent.Number) {
		return nil, fmt.Errorf("parent of block %d has no base fee", evmBlock.NumberU64())
	}
	header := parent.EthHeader()
	header.GasLimit = rules.Blocks.MaxBlockGas
	if baseFee := misc.CalcBaseFee(b.ChainConfig(), header); baseFee.Cmp(minFee) > 0 {
		return baseFee, nil
	}
	return minFee, nil
}
