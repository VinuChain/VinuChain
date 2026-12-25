package payback

import (
	"crypto/ecdsa"
	"maps"
	"math/big"
	"testing"
	"time"

	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// The tests in this file check what a restarted node has in its new PaybackCache:
// nothing until sealed blocks are replayed into it, then the same values as a node
// that never restarted. With other values it could refund a different fee in a new
// block and split from its peers. See docs/payback-cache-restart-determinism.md.

// makeRefundTx builds a signed tx and a successful receipt carrying feeRefund
// wei, with the sender cached so tx.From() returns the signer address — exactly
// the shape WarmUpPaybackCache feeds into AddTransaction when replaying an
// already-sealed block. Returns the tx, receipt, and the sender address.
func makeRefundTx(t *testing.T, feeRefund *big.Int) (*types.Transaction, *types.Receipt, common.Address) {
	t.Helper()
	gasPrice := big.NewInt(1e9)
	gasUsed := uint64(21000)

	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	signer := types.HomesteadSigner{}
	tx, err := types.SignTx(
		types.NewTransaction(0, common.HexToAddress("0xBBBB"), big.NewInt(0), gasUsed, gasPrice, nil),
		signer, key,
	)
	if err != nil {
		t.Fatalf("SignTx: %v", err)
	}
	// Cache the sender so tx.From() works (mirrors the live tx.AsMessage path
	// and the explicit types.Sender call WarmUpPaybackCache performs).
	if _, err := types.Sender(signer, tx); err != nil {
		t.Fatalf("Sender: %v", err)
	}
	addr := crypto.PubkeyToAddress(key.PublicKey)
	receipt := &types.Receipt{
		Status:    types.ReceiptStatusSuccessful,
		GasUsed:   gasUsed,
		FeeRefund: new(big.Int).Set(feeRefund),
	}
	return tx, receipt, addr
}

// stakeRulesForWarmUp returns opera.Rules whose Economy.QuotaCacheAddress matches
// testQuotaContractAddress so that stake() txs sent to it are recorded into
// StakesMap by AddTransaction during the replay (mirrors the live rules a block
// processor uses).
func stakeRulesForWarmUp() opera.Rules {
	var rules opera.Rules
	rules.Economy.QuotaCacheAddress = testQuotaContractAddress
	return rules
}

// makeStakeTx builds a signed stake() tx (selector only) sent to the quota
// contract, with the sender cached, plus a successful receipt. AddTransaction
// records it into StakesMap[epoch] keyed by the sender with Amount = tx.Value().
// This is the exact shape WarmUpPaybackCache feeds into AddTransaction when
// replaying an already-sealed stake block. The signing key is returned so the
// caller can sign a second stake() tx from the SAME address (e.g. staking again
// in a later epoch).
func makeStakeTx(t *testing.T, stakeAmount *big.Int) (*types.Transaction, *types.Receipt, common.Address, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tx, receipt := signStakeTx(t, key, 0, stakeAmount)
	return tx, receipt, crypto.PubkeyToAddress(key.PublicKey), key
}

// signStakeTx signs a stake() tx with the given key and nonce, caching the
// sender, and returns it with a successful receipt.
func signStakeTx(t *testing.T, key *ecdsa.PrivateKey, nonce uint64, stakeAmount *big.Int) (*types.Transaction, *types.Receipt) {
	t.Helper()
	gasPrice := big.NewInt(1e9)
	gasUsed := uint64(50000)
	signer := types.HomesteadSigner{}
	tx, err := types.SignTx(
		types.NewTransaction(nonce, testQuotaContractAddress, new(big.Int).Set(stakeAmount), gasUsed, gasPrice, stakeSelector),
		signer, key,
	)
	if err != nil {
		t.Fatalf("SignTx: %v", err)
	}
	if _, err := types.Sender(signer, tx); err != nil {
		t.Fatalf("Sender: %v", err)
	}
	return tx, &types.Receipt{
		Status:  types.ReceiptStatusSuccessful,
		GasUsed: gasUsed,
	}
}

// TestWarmUpReconstructsStakesMapForPreviousEpoch checks that replaying epochs E-1
// and E rebuilds the stakes of both. calculateFullDurationLocked takes a different
// branch when an address has stakes in both epochs. A third cache replays only
// epoch E and must end without stakes for E-1, which shows that the replayed epochs
// make the difference.
func TestWarmUpReconstructsStakesMapForPreviousEpoch(t *testing.T) {
	const prevEpoch = idx.Epoch(4)
	const curEpoch = idx.Epoch(5)
	rules := stakeRulesForWarmUp()
	blockTime := time.Now()

	// One staking address stakes in E-1 and again in E (the dangerous case),
	// plus a second address that stakes only in E.
	stakeE1Tx, stakeE1Rcpt, stakerBoth, bothKey := makeStakeTx(t, big.NewInt(1000))
	stakeEOnlyTx, stakeEOnlyRcpt, stakerEOnly, _ := makeStakeTx(t, big.NewInt(500))

	// Re-stake by the SAME address (stakerBoth) in epoch E, signed with the same
	// key so tx.From() resolves to stakerBoth and AddTransaction records it into
	// StakesMap[E] under the same address.
	stakeE2ndTx, stakeE2ndRcpt := signStakeTx(t, bothKey, 1, big.NewInt(2000))

	// Build the already-sealed block sequence:
	//   epoch E-1: [stakeE1Tx]  (stakerBoth stakes)
	//   epoch E:   [stakeEOnlyTx] (stakerEOnly stakes), [stakeE2ndTx] (stakerBoth re-stakes)

	type sealedBlock struct {
		epoch idx.Epoch
		txs   []*types.Transaction
		rcpts []*types.Receipt
	}
	blocks := []sealedBlock{
		{epoch: prevEpoch, txs: []*types.Transaction{stakeE1Tx}, rcpts: []*types.Receipt{stakeE1Rcpt}},
		{epoch: curEpoch, txs: []*types.Transaction{stakeEOnlyTx, stakeE2ndTx}, rcpts: []*types.Receipt{stakeEOnlyRcpt, stakeE2ndRcpt}},
	}

	replayAll := func(pc *PaybackCache) {
		for _, blk := range blocks {
			pc.PrepareForBlock(blk.epoch, rules, blockTime)
			for i := range blk.txs {
				if err := pc.AddTransaction(blk.txs[i], blk.rcpts[i]); err != nil {
					t.Fatalf("AddTransaction: %v", err)
				}
			}
			pc.FinishBlock()
		}
	}

	// Never-restarted node: records stakes as blocks are sealed across E-1 and E.
	warm, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	replayAll(warm)

	// Restarted node: empty cache, then warm-up replays the SAME blocks
	// (including epoch E-1's stake block).
	restarted, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	replayAll(restarted)

	// Replaying only epoch E must leave E-1 without stakes.
	eOnly, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	for _, blk := range blocks {
		if blk.epoch != curEpoch {
			continue
		}
		eOnly.PrepareForBlock(blk.epoch, rules, blockTime)
		for i := range blk.txs {
			if err := eOnly.AddTransaction(blk.txs[i], blk.rcpts[i]); err != nil {
				t.Fatalf("AddTransaction (E-only leg): %v", err)
			}
		}
		eOnly.FinishBlock()
	}
	if got := eOnly.SnapshotStakesByEpoch(prevEpoch); len(got) != 0 {
		t.Fatalf("epoch-E-only replay unexpectedly populated StakesMap[E-1] (%v)", got)
	}
	if got := eOnly.SnapshotStakesByEpoch(curEpoch); len(got) == 0 {
		t.Fatal("epoch-E-only replay must still populate StakesMap[E]")
	}

	// The never-restarted node MUST hold StakesMap for BOTH E-1 and E
	// (cleanupOldEpochsLocked preserves epoch >= E-2). Assert non-vacuously.
	warmPrev := warm.SnapshotStakesByEpoch(prevEpoch)
	warmCur := warm.SnapshotStakesByEpoch(curEpoch)
	if len(warmPrev) == 0 {
		t.Fatal("never-restarted cache must hold StakesMap[E-1]; test would be vacuous otherwise")
	}
	if _, ok := warmPrev[stakerBoth]; !ok {
		t.Fatalf("never-restarted cache StakesMap[E-1] must contain stakerBoth %s", stakerBoth.Hex())
	}

	// The restarted-then-warmed cache must reconstruct BOTH epochs identically.
	gotPrev := restarted.SnapshotStakesByEpoch(prevEpoch)
	gotCur := restarted.SnapshotStakesByEpoch(curEpoch)

	if !maps.Equal(warmPrev, gotPrev) {
		t.Fatalf("StakesMap[E-1] mismatch: never-restarted=%v warmed=%v", warmPrev, gotPrev)
	}
	if !maps.Equal(warmCur, gotCur) {
		t.Fatalf("StakesMap[E] mismatch: never-restarted=%v warmed=%v", warmCur, gotCur)
	}

	// Sanity: stakerEOnly appears only in E, stakerBoth appears in both.
	if _, ok := gotCur[stakerEOnly]; !ok {
		t.Fatalf("warmed StakesMap[E] must contain stakerEOnly %s", stakerEOnly.Hex())
	}
	if _, ok := gotPrev[stakerBoth]; !ok {
		t.Fatalf("warmed StakesMap[E-1] must contain stakerBoth %s", stakerBoth.Hex())
	}
	if _, ok := gotCur[stakerBoth]; !ok {
		t.Fatalf("warmed StakesMap[E] must contain stakerBoth %s (re-staked in E)", stakerBoth.Hex())
	}
}

// TestForwardSealingConvergesAfterMidEpochRestart checks that a restarted cache,
// after replaying the sealed blocks of the epoch, has the same quotaUsed for the
// next block as a cache that never restarted.
func TestForwardSealingConvergesAfterMidEpochRestart(t *testing.T) {
	const epoch = idx.Epoch(5)
	rules := opera.Rules{}
	blockTime := time.Now()

	// Two already-sealed blocks earlier in the epoch, each consuming quota for a
	// different sender. PaybackUsedMap is keyed per address, so the two caches must
	// agree for each address.
	tx1, rcpt1, addr1 := makeRefundTx(t, big.NewInt(300))
	tx2, rcpt2, addr2 := makeRefundTx(t, big.NewInt(200))
	txs := []*types.Transaction{tx1, tx2}
	rcpts := []*types.Receipt{rcpt1, rcpt2}

	// replay mirrors the current-epoch part of WarmUpPaybackCache: one
	// PrepareForBlock/AddTransaction/FinishBlock cycle per already-sealed block.
	replay := func(pc *PaybackCache) {
		for i := range txs {
			pc.PrepareForBlock(epoch, rules, blockTime)
			if err := pc.AddTransaction(txs[i], rcpts[i]); err != nil {
				t.Fatalf("AddTransaction: %v", err)
			}
			pc.FinishBlock()
		}
	}

	// The node that never restarted.
	warm, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	replay(warm)

	// The restarted node starts empty, then replays the same blocks.
	restarted, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	restarted.PrepareForBlock(epoch, rules, blockTime)
	restarted.mu.RLock()
	preWarm := restarted.getQuotaUsedLocked(addr1)
	restarted.mu.RUnlock()
	restarted.FinishBlock()
	if preWarm.Sign() != 0 {
		t.Fatalf("fresh cache must be empty before warm-up, got %s", preWarm)
	}
	replay(restarted)

	// Both caches must agree on the next block.
	warm.PrepareForBlock(epoch, rules, blockTime)
	restarted.PrepareForBlock(epoch, rules, blockTime)
	defer warm.FinishBlock()
	defer restarted.FinishBlock()

	for _, a := range []common.Address{addr1, addr2} {
		warm.mu.RLock()
		warmUsed := warm.getQuotaUsedLocked(a)
		warm.mu.RUnlock()
		restarted.mu.RLock()
		restartedUsed := restarted.getQuotaUsedLocked(a)
		restarted.mu.RUnlock()
		if warmUsed.Cmp(restartedUsed) != 0 {
			t.Fatalf("quotaUsed mismatch for %s: never-restarted=%s warmed=%s",
				a.Hex(), warmUsed, restartedUsed)
		}
	}

	// Assert the accumulation is the expected non-zero value, so a regression
	// that silently warms to zero (which would also "converge" but to the wrong
	// value) is caught.
	warm.mu.RLock()
	got1 := warm.getQuotaUsedLocked(addr1)
	got2 := warm.getQuotaUsedLocked(addr2)
	warm.mu.RUnlock()
	if got1.Cmp(big.NewInt(300)) != 0 {
		t.Fatalf("warm cache quotaUsed for addr1 want 300, got %s", got1)
	}
	if got2.Cmp(big.NewInt(200)) != 0 {
		t.Fatalf("warm cache quotaUsed for addr2 want 200, got %s", got2)
	}
}

// TestPaybackCacheIsVolatileWithinEpoch shows why the warm-up is needed: a new
// cache does not have the quota already used in the epoch.
func TestPaybackCacheIsVolatileWithinEpoch(t *testing.T) {
	const epoch = idx.Epoch(5)
	rules := opera.Rules{}
	blockTime := time.Now()
	addr := common.HexToAddress("0xA11CE")

	warm, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	warm.PrepareForBlock(epoch, rules, blockTime)
	warm.mu.Lock()
	warm.PaybackUsedMap[addr] = big.NewInt(300)
	warm.mu.Unlock()
	warm.FinishBlock()

	warm.PrepareForBlock(epoch, rules, blockTime)
	warm.mu.Lock()
	warm.PaybackUsedMap[addr].Add(warm.PaybackUsedMap[addr], big.NewInt(200))
	warm.mu.Unlock()
	warm.mu.RLock()
	warmQuotaUsed := warm.getQuotaUsedLocked(addr)
	warm.mu.RUnlock()
	warm.FinishBlock()

	if warmQuotaUsed.Cmp(big.NewInt(500)) != 0 {
		t.Fatalf("warm cache quotaUsed: want 500, got %s", warmQuotaUsed)
	}

	fresh, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	fresh.PrepareForBlock(epoch, rules, blockTime)
	fresh.mu.RLock()
	freshQuotaUsed := fresh.getQuotaUsedLocked(addr)
	fresh.mu.RUnlock()
	fresh.FinishBlock()

	if freshQuotaUsed.Sign() != 0 {
		t.Fatalf("fresh cache quotaUsed: want 0, got %s", freshQuotaUsed)
	}

	if warmQuotaUsed.Cmp(freshQuotaUsed) == 0 {
		t.Fatal("expected warm and fresh caches to diverge mid-epoch")
	}
}

// TestPaybackUsedMapResetsAtEpochBoundary proves that the PaybackUsedMap of warm
// and fresh caches converges at epoch boundaries: after a restart that lands on or
// immediately after an epoch boundary, quotaUsed does not diverge.
func TestPaybackUsedMapResetsAtEpochBoundary(t *testing.T) {
	rules := opera.Rules{}
	blockTime := time.Now()
	addr := common.HexToAddress("0xB0B")

	warm, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	warm.PrepareForBlock(idx.Epoch(7), rules, blockTime)
	warm.mu.Lock()
	warm.PaybackUsedMap[addr] = big.NewInt(900)
	warm.mu.Unlock()
	warm.FinishBlock()

	// Cross into epoch 8 — cleanup resets PaybackUsedMap.
	warm.PrepareForBlock(idx.Epoch(8), rules, blockTime)
	warm.mu.RLock()
	warmQuotaUsed := warm.getQuotaUsedLocked(addr)
	warm.mu.RUnlock()
	warm.FinishBlock()

	fresh, err := NewPaybackCache(&stubStore{}, 0)
	if err != nil {
		t.Fatalf("NewPaybackCache: %v", err)
	}
	fresh.PrepareForBlock(idx.Epoch(8), rules, blockTime)
	fresh.mu.RLock()
	freshQuotaUsed := fresh.getQuotaUsedLocked(addr)
	fresh.mu.RUnlock()
	fresh.FinishBlock()

	if warmQuotaUsed.Sign() != 0 {
		t.Fatalf("warm cache after epoch boundary: want 0, got %s", warmQuotaUsed)
	}
	if freshQuotaUsed.Sign() != 0 {
		t.Fatalf("fresh cache in new epoch: want 0, got %s", freshQuotaUsed)
	}
	if warmQuotaUsed.Cmp(freshQuotaUsed) != 0 {
		t.Fatalf("warm (%s) != fresh (%s) across epoch boundary", warmQuotaUsed, freshQuotaUsed)
	}
}
