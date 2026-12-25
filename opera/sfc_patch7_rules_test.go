package opera

import (
	"bytes"
	"testing"

	"github.com/ethereum/go-ethereum/rlp"
	"github.com/stretchr/testify/require"
)

// TestSfcV2Patch7_RLPRoundtrip pins the bitfield encoding so a future refactor
// cannot silently change the on-the-wire layout of the SfcV2Patch7 flag. The
// flag rides bit 1<<20 in the Upgrades bitmap.
func TestSfcV2Patch7_RLPRoundtrip(t *testing.T) {
	u := Upgrades{SfcV2Patch7: true}
	var buf bytes.Buffer
	require.NoError(t, rlp.Encode(&buf, &u), "encode must succeed")

	var decoded Upgrades
	require.NoError(t, rlp.DecodeBytes(buf.Bytes(), &decoded),
		"decode must succeed against the same bytes")
	require.True(t, decoded.SfcV2Patch7, "SfcV2Patch7 must round-trip as true")
	require.False(t, decoded.SfcV2Patch6, "SfcV2Patch6 must not spuriously appear after decode")
	require.False(t, decoded.SfcV2Patch5, "SfcV2Patch5 must not spuriously appear after decode")
	require.False(t, decoded.PaybackV2, "PaybackV2 must not spuriously appear after decode")
	require.False(t, decoded.PaybackV2Patch, "PaybackV2Patch must not spuriously appear after decode")
	require.False(t, decoded.VinuLatestEVM, "VinuLatestEVM must not spuriously appear after decode")
	require.False(t, decoded.Berlin, "no other flag must spuriously appear after decode")
	require.False(t, decoded.SfcV2, "no other flag must spuriously appear after decode")
}

// TestSfcV2Patch7_BitfieldDoesNotClashWithOtherFlags confirms the new bit
// (1<<20) is disjoint from every previously assigned bit.
func TestSfcV2Patch7_BitfieldDoesNotClashWithOtherFlags(t *testing.T) {
	flags := map[string]uint64{
		"Berlin":                  berlinBit,
		"London":                  londonBit,
		"Llr":                     llrBit,
		"Podgorica":               podgoricaBit,
		"SfcV2":                   sfcV2Bit,
		"Elemont":                 elemontBit,
		"SfcV2Patch":              sfcV2PatchBit,
		"SfcV2Patch2":             sfcV2Patch2Bit,
		"SfcV2Patch3":             sfcV2Patch3Bit,
		"SfcV2Patch4":             sfcV2Patch4Bit,
		"ElemontPubkeyValidation": elemontPubkeyValidationBit,
		"SfcV2Patch5":             sfcV2Patch5Bit,
		"PaybackV2":               paybackV2Bit,
		"PaybackV2Patch":          paybackV2PatchBit,
		"SfcV2Patch6":             sfcV2Patch6Bit,
		"Shanghai":                shanghaiBit,
		"Cancun":                  cancunBit,
		"Prague":                  pragueBit,
		"VinuBLS12381":            vinuBLS12381Bit,
		"VinuLatestEVM":           vinuLatestEVMBit,
		"SfcV2Patch7":             sfcV2Patch7Bit,
	}
	seen := map[uint64]string{}
	for name, bit := range flags {
		if other, dup := seen[bit]; dup {
			t.Fatalf("bit %#x reused by %s and %s — RLP bitmap collision", bit, name, other)
		}
		seen[bit] = name
	}
	require.Equal(t, uint64(1<<20), uint64(sfcV2Patch7Bit), "sfcV2Patch7Bit must be 1<<20 (next free bit after vinuLatestEVMBit)")
}

// TestSfcV2Patch7_DefaultsFalseOnRealConstructors defends against an accidental
// flip on any network other than the testnet that needs the one-shot cursor
// correction. Mainnet ships the permanent fix via GetLatestContractBin() at its
// first SfcV2 activation, so it must leave SfcV2Patch7 unset.
func TestSfcV2Patch7_DefaultsFalseOnRealConstructors(t *testing.T) {
	cases := []struct {
		name string
		fn   func() Rules
	}{
		{"MainNetRules", MainNetRules},
		{"TestNetRules", TestNetRules},
		{"FakeNetRules", FakeNetRules},
		{"LegacyFakeNetRules", LegacyFakeNetRules},
		{"VinuChainMainNetRules", VinuChainMainNetRules},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			require.False(t, c.fn().Upgrades.SfcV2Patch7,
				"%s.Upgrades.SfcV2Patch7 must be false — only VinuChainTestNetRules needs the one-shot cursor correction", c.name)
		})
	}
}

// TestSfcV2Patch7_TestnetActivated pins that testnet (the network with the
// corrupted reward cursors) stages the SfcV2Patch7 reflash + backfill.
func TestSfcV2Patch7_TestnetActivated(t *testing.T) {
	require.True(t, VinuChainTestNetRules().Upgrades.SfcV2Patch7,
		"VinuChainTestNetRules.Upgrades.SfcV2Patch7 must be true to reflash Cycle-162 reward-cursor bytecode and run the one-shot cursor backfill")
}

// TestSfcV2Patch7_NotStagedOnMainnetOrStaging checks the lookup that startup
// staging uses. A missing network would make staging do nothing without an error.
func TestSfcV2Patch7_NotStagedOnMainnetOrStaging(t *testing.T) {
	for _, id := range []uint64{VinuChainMainNetworkID, VinuChainStagingNetworkID} {
		rules := MainNetRulesForNetwork(id)
		require.NotNil(t, rules, "network %d must have rules", id)
		require.False(t, rules.Upgrades.SfcV2Patch7, "network %d", id)
	}
}
