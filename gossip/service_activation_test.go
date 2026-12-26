package gossip

import (
	"bytes"
	"context"
	"math/big"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/logger"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/contracts/sfc"
	"github.com/Fantom-foundation/go-opera/utils"
)

// newPreElemontTestEnv starts a chain whose stored rules have SfcV2, Podgorica and
// Elemont off, like a node that gets a new binary. The staging network ID makes startup
// stage the three upgrades, because opera.MainNetRulesForNetwork has rules for it.
func newPreElemontTestEnv() *testEnv {
	rules := opera.VinuChainMainNetRules()
	rules.NetworkID = opera.VinuChainStagingNetworkID
	rules.Name = "VinuChain Staging"
	rules.Upgrades.SfcV2 = false
	rules.Upgrades.Podgorica = false
	rules.Upgrades.Elemont = false
	return newTestEnvWithRules(2, 3, rules)
}

// newPreShanghaiTestEnv starts a testnet chain whose stored rules have every fork in
// evmForks off.
func newPreShanghaiTestEnv() *testEnv {
	rules := opera.VinuChainTestNetRules()
	for _, fork := range evmForks {
		*fork.flag(&rules.Upgrades) = false
	}
	return newTestEnvWithRules(2, 3, rules)
}

// evmForks are the forks that must activate in this order, one per epoch seal.
var evmForks = []struct {
	name string
	flag func(*opera.Upgrades) *bool
}{
	{"Shanghai", func(u *opera.Upgrades) *bool { return &u.Shanghai }},
	{"Cancun", func(u *opera.Upgrades) *bool { return &u.Cancun }},
	{"Prague", func(u *opera.Upgrades) *bool { return &u.Prague }},
	{"VinuBLS12381", func(u *opera.Upgrades) *bool { return &u.VinuBLS12381 }},
	{"VinuLatestEVM", func(u *opera.Upgrades) *bool { return &u.VinuLatestEVM }},
}

// requireEVMForks checks that only the first n of evmForks are on.
func requireEVMForks(t *testing.T, n int, rules *opera.Rules) {
	t.Helper()
	require.NotNil(t, rules)
	for i, fork := range evmForks {
		require.Equal(t, i < n, *fork.flag(&rules.Upgrades), "%s, with the first %d forks expected on", fork.name, n)
	}
}

func requireElemontForks(t *testing.T, rules *opera.Rules) {
	t.Helper()
	require.NotNil(t, rules)
	require.True(t, rules.Upgrades.SfcV2, "SfcV2")
	require.True(t, rules.Upgrades.Podgorica, "Podgorica")
	require.True(t, rules.Upgrades.Elemont, "Elemont")
}

// restartTestService runs the startup code again on the same store.
func restartTestService(t *testing.T, store *Store) {
	t.Helper()
	engine, vecClock := makeTestEngine(store)
	_, err := newService(DefaultConfig(cachescale.Identity), store, DefaultBlockProc(), engine, vecClock, func(evmcore.StateReader) TxPool {
		return &dummyTxPool{}
	})
	require.NoError(t, err)
}

// countLogs counts the log lines that have one of the messages, until the test ends.
func countLogs(t *testing.T, messages ...string) *atomic.Int64 {
	t.Helper()
	count := new(atomic.Int64)
	prevHandler := log.Root().GetHandler()
	t.Cleanup(func() { log.Root().SetHandler(prevHandler) })
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		if slices.Contains(messages, r.Msg) {
			count.Add(1)
		}
		return prevHandler.Log(r)
	}))
	return count
}

func sealTestEpoch(t *testing.T, env *testEnv) {
	t.Helper()
	for i := 0; i < 2; i++ {
		_, err := env.ApplyTxs(nextEpoch, env.Transfer(1, 2, utils.ToVC(1)))
		require.NoError(t, err)
	}
}

func requireSfcCode(t *testing.T, env *testEnv, want []byte) {
	t.Helper()
	code, err := env.CodeAt(context.TODO(), sfc.ContractAddress, nil)
	require.NoError(t, err)
	require.True(t, bytes.Equal(code, want), "the SFC has other bytecode (%d bytes) than expected (%d bytes)", len(code), len(want))
}

// TestSfcV2BytecodeSwapAfterRuntimeActivation checks that the epoch seal that activates
// the staged upgrades also installs the V2 SFC bytecode, exactly once.
func TestSfcV2BytecodeSwapAfterRuntimeActivation(t *testing.T) {
	logger.SetTestMode(t)
	swaps := countLogs(t, "Applying SFC V2 bytecode upgrade")

	env := newPreElemontTestEnv()
	defer env.Close()
	require.NotEqual(t, sfc.GetGenesisContractBin(), sfc.GetLatestContractBin(), "the two SFC versions must differ")
	requireSfcCode(t, env, sfc.GetGenesisContractBin())

	sealTestEpoch(t, env)

	requireSfcCode(t, env, sfc.GetLatestContractBin())
	require.Equal(t, int64(1), swaps.Load())
	es := env.store.GetEpochState()
	requireElemontForks(t, &es.Rules)
	require.True(t, types.FeeRefundActive.Load(), "receipts must include FeeRefund once Podgorica is active")
}

// TestRuntimeActivationSurvivesGovernanceUpdate checks that a governance rules update
// between staging and the epoch seal can't turn the staged upgrades off. The driver
// listener applies such an update to DirtyRules with opera.UpdateRules. The update also
// changes the block gas limit, to show that the seal uses the updated rules.
func TestRuntimeActivationSurvivesGovernanceUpdate(t *testing.T) {
	logger.SetTestMode(t)

	env := newPreElemontTestEnv()
	defer env.Close()

	bs, es := env.store.GetBlockEpochState()
	requireElemontForks(t, bs.DirtyRules)

	updated, err := opera.UpdateRules(*bs.DirtyRules, []byte(`{"Blocks":{"MaxBlockGas":21000000},"Upgrades":{"SfcV2":false,"Podgorica":false,"Elemont":false}}`))
	require.NoError(t, err)
	requireElemontForks(t, &updated)
	bs.DirtyRules = &updated
	env.store.SetBlockEpochState(bs, es)

	sealTestEpoch(t, env)

	requireSfcCode(t, env, sfc.GetLatestContractBin())
	es = env.store.GetEpochState()
	requireElemontForks(t, &es.Rules)
	require.Equal(t, uint64(21000000), es.Rules.Blocks.MaxBlockGas, "the seal must use the updated rules")
}

// TestRuntimeActivationSequencesEVMForks checks that a node that skipped several binaries
// activates one of evmForks per epoch seal. Each fork is staged once the one before it is
// active.
func TestRuntimeActivationSequencesEVMForks(t *testing.T) {
	logger.SetTestMode(t)

	env := newPreShanghaiTestEnv()
	defer env.Close()

	for i, fork := range evmForks {
		requireEVMForks(t, i+1, env.store.GetBlockState().DirtyRules)

		env.t = env.t.Add(nextEpoch)
		require.NoError(t, env.EmitUntil(func() bool {
			rules := env.store.GetRules()
			return *fork.flag(&rules.Upgrades)
		}))
		rules := env.store.GetRules()
		requireEVMForks(t, i+1, &rules)
	}

	cfg := env.store.GetRules().EvmChainConfig(env.store.GetUpgradeHeights())
	heights := []*big.Int{cfg.ShanghaiBlock, cfg.CancunBlock, cfg.PragueBlock, cfg.VinuBLSBlock, cfg.VinuLatestEVMBlock}
	for i, height := range heights {
		require.NotNil(t, height, evmForks[i].name)
		if i > 0 {
			require.Less(t, heights[i-1].Uint64(), height.Uint64(), evmForks[i].name)
		}
	}
}

// TestRuntimeActivationClearsPrematureEVMForks checks that startup unstages every fork
// whose predecessor is not active yet.
func TestRuntimeActivationClearsPrematureEVMForks(t *testing.T) {
	logger.SetTestMode(t)

	env := newPreShanghaiTestEnv()
	defer env.Close()

	bs, es := env.store.GetBlockEpochState()
	dirty := bs.DirtyRules.Copy()
	for _, fork := range evmForks {
		*fork.flag(&dirty.Upgrades) = true
	}
	bs.DirtyRules = &dirty
	env.store.SetBlockEpochState(bs, es)

	restartTestService(t, env.store)

	requireEVMForks(t, 1, env.store.GetBlockState().DirtyRules)
}

// TestCommitRestagesCancunAfterSealingBlockStateOverwrite checks that the commit of an
// epoch seal stages the next fork again if the block state write cleared DirtyRules.
func TestCommitRestagesCancunAfterSealingBlockStateOverwrite(t *testing.T) {
	logger.SetTestMode(t)

	env := newPreShanghaiTestEnv()
	defer env.Close()

	bs, es := env.store.GetBlockEpochState()
	es.Rules.Upgrades.Shanghai = true
	bs.DirtyRules = nil
	env.store.SetBlockEpochState(bs, es)

	env.commit(true)

	requireEVMForks(t, 2, env.store.GetBlockState().DirtyRules)
}

// TestRuntimeActivationIdempotentAcrossRestart checks that a restart before the epoch
// seal keeps the staged upgrades and doesn't stage them again.
func TestRuntimeActivationIdempotentAcrossRestart(t *testing.T) {
	logger.SetTestMode(t)
	staged := countLogs(t,
		"Staged SfcV2 upgrade from binary rules; will activate at next epoch seal",
		"Staged Podgorica upgrade from binary rules; will activate at next epoch seal",
		"Staged Elemont upgrade from binary rules; will activate at next epoch seal",
	)

	env := newPreElemontTestEnv()
	defer env.Close()
	require.Equal(t, int64(3), staged.Load())
	requireElemontForks(t, env.store.GetBlockState().DirtyRules)

	restartTestService(t, env.store)
	require.Equal(t, int64(3), staged.Load(), "a restart must not stage the upgrades again")
	requireElemontForks(t, env.store.GetBlockState().DirtyRules)
}

// TestSfcV2PatchesActivateOnTestnet turns off one patch in the stored testnet
// rules (for patch 10, also patch 9) and leaves every other upgrade on. Startup
// must stage that patch, and the next epoch seal must install its SFC bytecode.
func TestSfcV2PatchesActivateOnTestnet(t *testing.T) {
	for _, tc := range []struct {
		name string
		flag func(*opera.Upgrades) *bool
		bin  func() []byte
	}{
		{"patch 7", func(u *opera.Upgrades) *bool { return &u.SfcV2Patch7 }, sfc.GetPatch7ContractBin},
		{"patch 8", func(u *opera.Upgrades) *bool { return &u.SfcV2Patch8 }, sfc.GetPatch8ContractBin},
		{"patch 9", func(u *opera.Upgrades) *bool { return &u.SfcV2Patch9 }, sfc.GetPatch9ContractBin},
		{"patch 10", func(u *opera.Upgrades) *bool { return &u.SfcV2Patch10 }, sfc.GetPatch10ContractBin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger.SetTestMode(t)

			swaps := countLogs(t, "Re-applying SFC V2 bytecode upgrade ("+tc.name+")")

			rules := opera.VinuChainTestNetRules()
			*tc.flag(&rules.Upgrades) = false
			if tc.name == "patch 10" {
				// A new network starts with the patch 10 bytecode. Turn off patch 9 too:
				// the seal installs 9 before 10, so only patch 10 can bring it back.
				rules.Upgrades.SfcV2Patch9 = false

				patch9Swaps := countLogs(t, "Re-applying SFC V2 bytecode upgrade (patch 9)")
				t.Cleanup(func() {
					require.Equal(t, int64(1), patch9Swaps.Load(), "patch 9 must run before patch 10")
				})
			}
			env := newTestEnvWithRules(2, 3, rules)
			defer env.Close()

			bs := env.store.GetBlockState()
			require.NotNil(t, bs.DirtyRules, "startup must stage the missing upgrade")
			require.True(t, *tc.flag(&bs.DirtyRules.Upgrades), "startup must stage the patch")
			if tc.name == "patch 10" {
				require.True(t, bs.DirtyRules.Upgrades.SfcV2Patch9, "startup must stage patch 9 too")
			}

			patchBin := tc.bin()
			requireSfcCode(t, env, sfc.GetLatestContractBin())

			sealTestEpoch(t, env)

			require.Equal(t, int64(1), swaps.Load(), "the patch must be applied exactly once")
			requireSfcCode(t, env, patchBin)
			es := env.store.GetEpochState()
			require.True(t, *tc.flag(&es.Rules.Upgrades), "the stored rules must have the patch on after the seal")
		})
	}
}
