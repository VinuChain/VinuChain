package opera

import (
	"reflect"
	"testing"

	"github.com/ethereum/go-ethereum/rlp"
	"github.com/stretchr/testify/require"
)

// upgradeBits names every field of Upgrades. A flag's index is its bit in the
// stored rules, so entries must never move: append new flags at the end.
var upgradeBits = []string{
	"Berlin",
	"London",
	"Llr",
	"Podgorica",
	"SfcV2",
	"Elemont",
	"SfcV2Patch",
	"SfcV2Patch2",
	"SfcV2Patch3",
	"SfcV2Patch4",
	"ElemontPubkeyValidation",
	"SfcV2Patch5",
	"PaybackV2",
	"PaybackV2Patch",
	"SfcV2Patch6",
	"Shanghai",
	"Cancun",
	"Prague",
	"VinuBLS12381",
	"VinuLatestEVM",
	"SfcV2Patch7",
	"SfcV2Patch8",
	"SfcV2Patch9",
	"SfcV2Patch10",
}

func upgradesWith(names ...string) Upgrades {
	var u Upgrades
	for _, name := range names {
		reflect.ValueOf(&u).Elem().FieldByName(name).SetBool(true)
	}
	return u
}

// TestUpgradesRLP checks each flag alone, then all of them together. It compares
// with fixed bits, because a round trip alone passes when the encoder and the
// decoder change together.
func TestUpgradesRLP(t *testing.T) {
	require.Len(t, upgradeBits, reflect.TypeOf(Upgrades{}).NumField(), "add the new flag to upgradeBits")

	// The checks below build their expected bytes with the rlp library. This one
	// is a literal, so it also fails if the library's output changes.
	prague, err := rlp.EncodeToBytes(upgradesWith("Prague"))
	require.NoError(t, err)
	require.Equal(t, []byte{0xc4, 0x83, 0x02, 0x00, 0x00}, prague)

	check := func(t *testing.T, u Upgrades, bitmap uint64) {
		want, err := rlp.EncodeToBytes(struct{ V uint64 }{bitmap})
		require.NoError(t, err)

		got, err := rlp.EncodeToBytes(&u)
		require.NoError(t, err)
		require.Equal(t, want, got)

		var decoded Upgrades
		require.NoError(t, rlp.DecodeBytes(want, &decoded))
		require.Equal(t, u, decoded)
	}
	for bit, name := range upgradeBits {
		t.Run(name, func(t *testing.T) {
			check(t, upgradesWith(name), 1<<bit)
		})
	}
	t.Run("all", func(t *testing.T) {
		check(t, upgradesWith(upgradeBits...), 1<<len(upgradeBits)-1)
	})
}

func TestNetworkRulesRLP(t *testing.T) {
	for name, rules := range map[string]Rules{
		"MainNetRules":          MainNetRules(),
		"TestNetRules":          TestNetRules(),
		"FakeNetRules":          FakeNetRules(),
		"LegacyFakeNetRules":    LegacyFakeNetRules(),
		"VinuChainTestNetRules": VinuChainTestNetRules(),
		"VinuChainMainNetRules": VinuChainMainNetRules(),
	} {
		t.Run(name, func(t *testing.T) {
			b, err := rlp.EncodeToBytes(rules)
			require.NoError(t, err)

			var decoded Rules
			require.NoError(t, rlp.DecodeBytes(b, &decoded))
			require.Equal(t, rules.String(), decoded.String())
			require.Equal(t, rules.Upgrades, decoded.Upgrades)
		})
	}
}

// TestDefaultUpgrades checks which upgrades each network's rules turn on. The
// fakenets may turn on other flags for tests, so for them it checks only the EVM
// forks and SFC patches 7 to 10.
// TestVinuChainMainNetRulesUpgradeFlags lists the mainnet flags one by one.
func TestDefaultUpgrades(t *testing.T) {
	require.Equal(t, Upgrades{}, MainNetRules().Upgrades)
	require.Equal(t, Upgrades{}, TestNetRules().Upgrades)
	require.Equal(t, upgradesWith(upgradeBits...), VinuChainTestNetRules().Upgrades, "testnet turns every upgrade on")

	for name, u := range map[string]Upgrades{
		"FakeNetRules":       FakeNetRules().Upgrades,
		"LegacyFakeNetRules": LegacyFakeNetRules().Upgrades,
	} {
		require.True(t, u.Shanghai && u.Cancun && u.Prague && u.VinuBLS12381 && u.VinuLatestEVM, name)
		require.False(t, u.SfcV2Patch7 || u.SfcV2Patch8 || u.SfcV2Patch9 || u.SfcV2Patch10, name)
	}

	// Startup staging uses this lookup. If a network were missing, staging
	// would do nothing and report no error.
	for _, id := range []uint64{VinuChainMainNetworkID, VinuChainStagingNetworkID} {
		rules := MainNetRulesForNetwork(id)
		require.NotNil(t, rules, "network %d must have rules", id)
		require.Equal(t, VinuChainMainNetRules().Upgrades, rules.Upgrades, "network %d", id)
	}
}
