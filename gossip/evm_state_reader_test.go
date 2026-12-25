package gossip

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/opera"
)

func TestMaxGasLimitForVinuChainMainnetCapsSingleTransactionGas(t *testing.T) {
	cap := maxGasLimitForRules(opera.VinuChainMainNetRules())

	// Stays below Ethereum's Fusaka per-transaction cap (1<<24).
	require.Equal(t, uint64(9_980_000), cap)
}

func TestMaxGasLimitForRulesReturnsZeroWhenEmptyEventExceedsMaxEventGas(t *testing.T) {
	rules := opera.VinuChainMainNetRules()
	rules.Economy.Gas.MaxEventGas = rules.Economy.Gas.EventGas

	require.Zero(t, maxGasLimitForRules(rules))
}
