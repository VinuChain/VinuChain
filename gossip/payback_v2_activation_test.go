package gossip

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPaybackV2ActivationSwitchesQuotaCacheAddress pins, in the source of
// sealEpochIfNeeded, how PaybackV2 and its patch switch the quota contract address:
// once each, from one source, never to the zero address, and within the same seal.
func TestPaybackV2ActivationSwitchesQuotaCacheAddress(t *testing.T) {
	src, err := os.ReadFile("block_processor.go")
	require.NoError(t, err)
	s := string(src)

	require.Contains(t, s, "Upgrades.PaybackV2 && !prevUpg.PaybackV2",
		"sealEpochIfNeeded must gate PaybackV2 activation on the !prevUpg edge so it fires exactly once at transition")
	require.Contains(t, s, "Upgrades.PaybackV2Patch && !prevUpg.PaybackV2Patch",
		"sealEpochIfNeeded must gate PaybackV2Patch on its own !prevUpg edge so already-active testnet can rebind once")
	require.Contains(t, s, "opera.PaybackV2ContractAddress(bp.es.Rules.NetworkID)",
		"activation must read the new address from opera.PaybackV2ContractAddress to keep a single source of truth")
	require.Contains(t, s, "opera.PaybackV2AddressIsSentinel(newAddr)",
		"activation must refuse to swap to the zero sentinel — this is the defence-in-depth guard for a binary that lost its deployed address")
	require.Contains(t, s, "bp.es.Rules.Economy.QuotaCacheAddress = newAddr",
		"activation must overwrite Economy.QuotaCacheAddress in place so the payback cache picks it up at the next resolve")
	require.Contains(t, s, "failed: V2 contract address is the zero sentinel",
		"sentinel-detection log line must fingerprint the failure cause for operators")
}

// TestPaybackV2StagingFromHardcodedRules pins the binary-rules-vs-stored-rules
// staging logic in service.go. service.go's job at startup is to detect new
// flags introduced by the running binary that are not yet in the persisted
// pending rules, and stage them so the next epoch seal activates them.
// PaybackV2 must follow the same staging shape as every previous upgrade.
func TestPaybackV2StagingFromHardcodedRules(t *testing.T) {
	src, err := os.ReadFile("service.go")
	require.NoError(t, err)
	s := string(src)

	require.Contains(t, s, "hardcoded.Upgrades.PaybackV2 && !pending.Upgrades.PaybackV2",
		"service.go must stage PaybackV2 from binary rules into pending DirtyRules so the next epoch seal activates it")
	require.Contains(t, s, "Staged PaybackV2 upgrade from binary rules",
		"staging log line must follow the existing pattern so log-greppers can find the activation event")
	require.Contains(t, s, "hardcoded.Upgrades.PaybackV2Patch && !pending.Upgrades.PaybackV2Patch",
		"service.go must stage PaybackV2Patch from binary rules into pending DirtyRules so the next epoch seal rebinds active testnet")
	require.Contains(t, s, "Staged PaybackV2Patch upgrade from binary rules",
		"patch staging log line must follow the existing pattern so log-greppers can find the repair event")
}

// TestPaybackV2ActivationRefreshesEvmProcessorRules checks that the source still has the
// evmProcessor.SetRules call that must follow a change of QuotaCacheAddress. Without it,
// the remaining transactions in the activation block see the OLD address:
//   - receipts encode FeeRefund against the OLD QuotaContract
//   - stakeFor txs targeting the NEW V2 contract are NOT recorded in
//     PaybackCache.StakesMap (txtype=TxTypeNone)
//   - EvmWriter.SetPaybackProxyAddr keeps the OLD address as the protected
//     system contract for the activation block, leaving the NEW address
//     unprotected against swapCode/setStorage for one block
func TestPaybackV2ActivationRefreshesEvmProcessorRules(t *testing.T) {
	src, err := os.ReadFile("block_processor.go")
	require.NoError(t, err)
	s := string(src)
	require.Contains(t, s, "bp.evmProcessor.SetRules(bp.es.Rules)",
		"activation branch MUST call evmProcessor.SetRules(bp.es.Rules) right after the QuotaCacheAddress swap so the same-block evmProcessor sees the new address")
	require.Contains(t, s, "if bp.evmProcessor != nil {",
		"the SetRules call MUST be nil-guarded — endBlock-without-initProcessors is a valid intermediate state during recovery paths")
}
