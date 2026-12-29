package opera

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// TestPaybackV2_MainnetActivatedWithNonSentinelAddress pins the 2026-08-21
// mainnet rollout: QuotaContractV2 was deployed at
// 0x5D989A2d65d049e2198D91d8ddc31C918f2544AB (deployer nonce 0, owner
// 0xf9c82B1117e8BeA97843042521B8FBC93044f347) and both the mainnet and the
// staging address slots were baked, so VinuChainMainNetRules() may enable
// PaybackV2. The pair is asserted together deliberately: the flag without a
// real address is precisely the shape EnforcePaybackV2StartupCheck() panics on,
// and staging inherits the flag from mainnet.
func TestPaybackV2_MainnetActivatedWithNonSentinelAddress(t *testing.T) {
	require.True(t, VinuChainMainNetRules().Upgrades.PaybackV2,
		"mainnet rules enable PaybackV2 for the 2026-08-29 full-parity release")
	require.False(t, VinuChainMainNetRules().Upgrades.PaybackV2Patch,
		"mainnet crosses the PaybackV2 edge once with the correct address, so it never needs the rebind patch")

	mainnetAddr, err := PaybackV2ContractAddress(VinuChainMainNetworkID)
	require.NoError(t, err)
	require.Equal(t,
		common.HexToAddress("0x5D989A2d65d049e2198D91d8ddc31C918f2544AB"), mainnetAddr,
		"mainnet V2 address must be the deployed QuotaContractV2, not a predicted or edited value")

	stagingAddr, err := PaybackV2ContractAddress(VinuChainStagingNetworkID)
	require.NoError(t, err)
	require.False(t, PaybackV2AddressIsSentinel(stagingAddr),
		"staging inherits PaybackV2 from mainnet rules, so its slot must also be non-sentinel")
}

// TestPaybackV2_TestnetActivatedWithCorrectedPatch pins the source state after
// the 2026-05-16 corrected PaybackV2 deployment. The original PaybackV2 flag
// remains true, and PaybackV2Patch provides the new one-shot edge that rebinds
// already-active testnet nodes to the corrected contract.
func TestPaybackV2_TestnetActivatedWithCorrectedPatch(t *testing.T) {
	rules := VinuChainTestNetRules()
	require.True(t, rules.Upgrades.PaybackV2,
		"VinuChainTestNetRules.Upgrades.PaybackV2 remains true")
	require.True(t, rules.Upgrades.PaybackV2Patch,
		"VinuChainTestNetRules.Upgrades.PaybackV2Patch must stage the corrected-contract rebind on already-active testnet")

	addr, err := PaybackV2ContractAddress(VinuChainTestNetworkID)
	require.NoError(t, err)
	require.False(t, PaybackV2AddressIsSentinel(addr),
		"paybackV2TestnetAddress must be the corrected non-sentinel QuotaContractV2 deployment")
}
