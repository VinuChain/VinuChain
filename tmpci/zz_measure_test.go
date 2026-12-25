package gossip

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/ethapi"
	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/gossip/txtrace"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/logger"
)

func TestZZMeasure(t *testing.T) {
	logger.SetTestMode(t)
	env := newTestEnv(2, 1)
	defer env.Close()
	call := func(to common.Address, gas uint64) *types.Transaction {
		opts := env.Pay(1)
		tx, err := opts.Signer(opts.From, types.NewTransaction(opts.Nonce.Uint64(), to, common.Big0, gas, opts.GasPrice, nil))
		require.NoError(t, err)
		return tx
	}
	contract := func(code string) common.Address {
		r, err := env.ApplyTxs(time.Second, env.Contract(1, common.Big0, code))
		require.NoError(t, err)
		return r[0].ContractAddress
	}
	loop := contract("0x600480600b6000396000f3" + "5b600056")
	// calls address 4 with the remaining gas, again and again
	calls := contract("0x601380600b6000396000f3" + "5b600060006000600060006004" + "5af1" + "50" + "6000" + "56")
	for _, kind := range []struct {
		name string
		txs  func() types.Transactions
	}{
		{"440 transfers and 10 computing calls", func() (l types.Transactions) {
			l = append(l, call(loop, 800000), call(loop, 800000), call(loop, 800000), call(loop, 800000), call(loop, 800000))
			for i := 0; i < 220; i++ {
				l = append(l, env.Transfer(1, 2, common.Big1))
			}
			return
		}},
		{"2 computing calls of 8M gas, 160 transfers", func() (l types.Transactions) {
			l = append(l, call(loop, 8000000))
			for i := 0; i < 80; i++ {
				l = append(l, env.Transfer(1, 2, common.Big1))
			}
			return
		}},
		{"2 transactions with many inner calls, 9M gas each", func() types.Transactions {
			return types.Transactions{call(calls, 9000000)}
		}},
	} {
		n := 0
		require.NoError(t, env.EmitUntil(func() bool { n++; return n > 4 }))
		events := []types.Transactions{kind.txs(), kind.txs()}
		first, from := idx.Event(0), env.store.GetLatestBlockIndex()
		env.callback.buildEvent = func(e *inter.MutableEventPayload) {
			if first == 0 {
				first = e.Seq()
			}
			if i := int(e.Seq() - first); i < len(events) {
				e.SetTxs(events[i])
			}
		}
		var blocks []*evmcore.EvmBlock
		last := events[1][len(events[1])-1].Hash()
		done := false
		require.NoError(t, env.EmitUntil(func() bool {
			for ; !done && from <= env.store.GetLatestBlockIndex(); from++ {
				b, err := env.EthAPI.BlockByNumber(context.Background(), rpc.BlockNumber(from))
				require.NoError(t, err)
				if k := len(b.Transactions); k != 0 {
					blocks = append(blocks, b)
					done = b.Transactions[k-1].Hash() == last
				}
			}
			return done
		}))
		env.callback.buildEvent = nil
		b := blocks[len(blocks)-1]
		api := ethapi.NewPublicTxTraceAPI(env.EthAPI)
		number := rpc.BlockNumberOrHashWithNumber(rpc.BlockNumber(b.NumberU64()))
		best := func(f func(context.Context) (int, error)) (res string) {
			min := time.Hour
			for i := 0; i < 5; i++ {
				env.store.txtraceStore = txtrace.NewStore(memorydb.New())
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				start := time.Now()
				n, err := f(ctx)
				d := time.Since(start)
				cancel()
				if d < min {
					min = d
				}
				res = fmt.Sprintf("%d ms (%d traces, err %v)", min.Milliseconds(), n, err)
			}
			return
		}
		fmt.Printf("MEASURE %s | %s | %d txs, %d gas | trace_block %s | trace_transaction last %s | first %s\n", os.Getenv("SIDE"), kind.name, len(b.Transactions), b.GasUsed,
			best(func(ctx context.Context) (int, error) {
				r, err := api.Block(ctx, number)
				if err != nil {
					return 0, err
				}
				return len(*r), nil
			}),
			best(func(ctx context.Context) (int, error) {
				r, err := api.Transaction(ctx, b.Transactions[len(b.Transactions)-1].Hash())
				if err != nil {
					return 0, err
				}
				return len(*r), nil
			}),
			best(func(ctx context.Context) (int, error) {
				r, err := api.Transaction(ctx, b.Transactions[0].Hash())
				if err != nil {
					return 0, err
				}
				return len(*r), nil
			}))
	}
}
