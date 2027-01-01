package txtrace

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
)

var (
	traceCaller = common.Address{0xca}
	traceCallee = common.Address{0xbb}
)

const traceGas = 200000

// traceCall runs the code of traceCaller, with traceCallee beside it, and
// returns the traces.
func traceCall(t *testing.T, code, calleeCode []byte, setup ...func(*state.StateDB)) []ActionTrace {
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	statedb.SetCode(traceCaller, code)
	statedb.SetCode(traceCallee, calleeCode)
	for _, f := range setup {
		f(statedb)
	}

	tr := NewTraceStructLogger(nil)
	sender, to := common.Address{}, traceCaller
	tr.SetFrom(sender)
	tr.SetTo(&to)
	_, left, _ := runtime.Call(to, nil, &runtime.Config{
		State:     statedb,
		GasLimit:  traceGas,
		EVMConfig: vm.Config{Debug: true, Tracer: tr},
	})
	tr.SetGasUsed(traceGas - left)
	tr.ProcessTx()
	return *tr.FinishTrace()
}

// push returns PUSH instructions for the values, in the order given.
func push(values ...[]byte) (code []byte) {
	for _, v := range values {
		code = append(code, byte(vm.PUSH1)+byte(len(v)-1))
		code = append(code, v...)
	}
	return code
}

// call calls traceCallee with the given gas, value and input size.
func call(gas, value, inputSize []byte) []byte {
	zero := []byte{0}
	code := push(zero, zero, inputSize, zero, value, traceCallee.Bytes(), gas)
	return append(code, byte(vm.CALL), byte(vm.POP))
}

var (
	allGas   = []byte{0xff, 0xff, 0xff}
	stop     = []byte{byte(vm.STOP)}
	invalid  = []byte{0xfe}
	loop     = append([]byte{byte(vm.JUMPDEST)}, append(push([]byte{0}), byte(vm.JUMP))...)
	noInput  = []byte{0}
	noValue  = []byte{0}
	oneValue = []byte{1}
)

func concat(parts ...[]byte) (out []byte) {
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func requireFailed(t *testing.T, trace ActionTrace, message string) {
	require.Equal(t, message, trace.Error)
	require.Nil(t, trace.Result)
}

func requireSucceeded(t *testing.T, trace ActionTrace) {
	require.Empty(t, trace.Error)
	require.NotNil(t, trace.Result)
}

func TestTraceOfFailedInnerCalls(t *testing.T) {
	for _, test := range []struct {
		name       string
		gas, value []byte
		callee     []byte
		op         vm.OpCode
		message    string
	}{
		{"invalid opcode", allGas, noValue, invalid, vm.CALL, "invalid opcode: opcode 0xfe not defined"},
		{"out of gas", []byte{0x03, 0xe8}, noValue, loop, vm.CALL, "out of gas"},
		{"revert", allGas, noValue, concat(push([]byte{0}, []byte{0}), []byte{byte(vm.REVERT)}), vm.CALL, "Reverted"},
		{"insufficient balance", allGas, oneValue, stop, vm.CALL, "insufficient balance for transfer"},
		{"write in a static call", allGas, noValue, concat(push([]byte{1}, []byte{0}), []byte{byte(vm.SSTORE)}), vm.STATICCALL, "write protection"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code := call(test.gas, test.value, noInput)
			if test.op == vm.STATICCALL {
				code = callWith(vm.STATICCALL, test.gas)
			}
			traces := traceCall(t, concat(code, stop), test.callee)
			require.Len(t, traces, 2)
			requireSucceeded(t, traces[0])
			requireFailed(t, traces[1], test.message)
		})
	}
}

// callWith calls traceCallee with STATICCALL or DELEGATECALL, without input.
func callWith(op vm.OpCode, gas []byte) []byte {
	zero := []byte{0}
	return append(push(zero, zero, zero, zero, traceCallee.Bytes(), gas), byte(op), byte(vm.POP))
}

// A failed call shows the gas that it got, not the caller's.
func TestTraceOfFailedCallGas(t *testing.T) {
	traces := traceCall(t, concat(call([]byte{0x03, 0xe8}, noValue, noInput), stop), loop)
	require.Len(t, traces, 2)
	require.Equal(t, uint64(1000), uint64(traces[1].Action.Gas))

	// a call with value that the caller doesn't have isn't entered, and got
	// the stipend on top; the code ends without a STOP
	traces = traceCall(t, call([]byte{0x03, 0xe8}, oneValue, noInput), stop)
	require.Len(t, traces, 2)
	require.Equal(t, uint64(3300), uint64(traces[1].Action.Gas))
}

func TestTraceOfFailedPrecompile(t *testing.T) {
	zero := []byte{0}
	// blake2f rejects an empty input
	code := concat(push(zero, zero, zero, zero, zero, []byte{9}, allGas), []byte{byte(vm.CALL), byte(vm.POP)}, stop)
	traces := traceCall(t, code, stop)
	require.Len(t, traces, 2)
	requireFailed(t, traces[1], "invalid input length")
}

// The entries of a failed call keep their places, and so does the next call.
func TestTraceOfFailedCallPositions(t *testing.T) {
	// Called by traceCaller, traceCallee calls itself and fails. Called by
	// itself, it jumps to the end.
	head := concat([]byte{byte(vm.CALLER)}, push(traceCallee.Bytes()), []byte{byte(vm.EQ)})
	body := concat(callWith(vm.STATICCALL, []byte{0x27, 0x10}), invalid)
	// past head, PUSH1, JUMPI and body
	end := byte(len(head) + 3 + len(body))
	callee := concat(head, push([]byte{end}), []byte{byte(vm.JUMPI)}, body, []byte{byte(vm.JUMPDEST), byte(vm.STOP)})

	code := concat(call([]byte{0xff, 0xff}, noValue, noInput), call([]byte{0xff, 0xff}, noValue, noInput), stop)
	traces := traceCall(t, code, callee)
	require.Len(t, traces, 5)
	for i, want := range [][]uint32{{}, {0}, {0, 0}, {1}, {1, 0}} {
		require.Equal(t, want, traces[i].TraceAddress, "trace %d", i)
	}
	require.Equal(t, uint64(1), traces[1].Subtraces)
	requireFailed(t, traces[1], "invalid opcode: opcode 0xfe not defined")
	requireSucceeded(t, traces[2])
	require.Equal(t, traceCallee, *traces[2].Action.From)
}

// The calls below a DELEGATECALL are made by the contract that delegated.
func TestTraceOfCallBelowDelegateCall(t *testing.T) {
	other := common.Address{0x0c}
	library := concat(push([]byte{0}, []byte{0}, []byte{0}, []byte{0}, []byte{0}, other.Bytes(), []byte{0xff, 0xff}),
		[]byte{byte(vm.CALL), byte(vm.POP)}, stop)
	traces := traceCall(t, concat(callWith(vm.DELEGATECALL, allGas), stop), library)
	require.Len(t, traces, 3)
	require.Equal(t, traceCaller, *traces[2].Action.From)
}

// CALLCODE moves its value to the caller itself, which still has to have it.
func TestTraceOfCallCodeWithoutBalance(t *testing.T) {
	zero := []byte{0}
	code := concat(push(zero, zero, zero, zero, oneValue, traceCallee.Bytes(), allGas), []byte{byte(vm.CALLCODE), byte(vm.POP)}, stop)
	traces := traceCall(t, code, stop)
	require.Len(t, traces, 2)
	requireFailed(t, traces[1], "insufficient balance for transfer")
	require.Equal(t, big.NewInt(1), traces[1].Action.Value.ToInt())
}

// A SELFDESTRUCT in delegated code destroys the contract that delegated.
func TestTraceOfDelegatedSelfDestruct(t *testing.T) {
	library := concat(push([]byte{0}), []byte{byte(vm.SELFDESTRUCT)})
	traces := traceCall(t, concat(callWith(vm.DELEGATECALL, allGas), stop), library)
	require.Len(t, traces, 3)
	require.Equal(t, traceCaller, *traces[2].Action.From)
	require.Equal(t, traceCaller, *traces[2].Action.Address)
}

func TestTraceOfDepthLimit(t *testing.T) {
	// calls itself until the EVM doesn't enter the call
	zero := []byte{0}
	code := concat(push(zero, zero, zero, zero, zero), []byte{byte(vm.ADDRESS), byte(vm.GAS), byte(vm.CALL), byte(vm.STOP)})
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	statedb.SetCode(traceCaller, code)

	tr := NewTraceStructLogger(nil)
	sender, to := common.Address{}, traceCaller
	tr.SetFrom(sender)
	tr.SetTo(&to)
	// enough that the 63/64 rule leaves gas at the bottom
	_, _, err = runtime.Call(to, nil, &runtime.Config{
		State: statedb, GasLimit: 1 << 50, EVMConfig: vm.Config{Debug: true, Tracer: tr},
	})
	require.NoError(t, err)
	tr.ProcessTx()
	traces := *tr.FinishTrace()

	last := traces[len(traces)-1]
	require.Len(t, last.TraceAddress, 1025)
	requireFailed(t, last, vm.ErrDepth.Error())
	requireSucceeded(t, traces[len(traces)-2])
}

// Creates that the EVM doesn't enter, or whose code it can't store.
func TestTraceOfFailedCreateKinds(t *testing.T) {
	zero := []byte{0}
	create := func(op vm.OpCode, value, size []byte) []byte {
		args := [][]byte{size, zero, value}
		if op == vm.CREATE2 {
			args = append([][]byte{zero}, args...)
		}
		return concat(push(args...), []byte{byte(op), byte(vm.POP)}, stop)
	}
	t.Run("without the value", func(t *testing.T) {
		// all but a 64th of what is left after the pushes and the create's 32000
		for op, gas := range map[vm.OpCode]uint64{vm.CREATE: 165367, vm.CREATE2: 165364} {
			traces := traceCall(t, create(op, oneValue, zero), stop)
			require.Len(t, traces, 2, "%s", op)
			requireFailed(t, traces[1], "insufficient balance for transfer")
			require.Equal(t, big.NewInt(1), traces[1].Action.Value.ToInt(), "%s", op)
			require.Equal(t, gas, uint64(traces[1].Action.Gas), "%s", op)
		}
	})
	t.Run("address in use", func(t *testing.T) {
		// an account is at the address that CREATE takes next
		traces := traceCall(t, create(vm.CREATE, zero, zero), stop, func(db *state.StateDB) {
			db.SetNonce(crypto.CreateAddress(traceCaller, 0), 1)
		})
		require.Len(t, traces, 2)
		requireFailed(t, traces[1], "contract address collision")
		require.Equal(t, uint64(165367), uint64(traces[1].Action.Gas))
	})
	t.Run("no gas to store the code", func(t *testing.T) {
		// the constructor returns more code than the gas pays for: PUSH2 20000,
		// PUSH1 0, RETURN
		constructor := []byte{byte(vm.PUSH2), 0x4e, 0x20, byte(vm.PUSH1), 0, byte(vm.RETURN)}
		code := concat(push(constructor), []byte{byte(vm.PUSH1), 0, byte(vm.MSTORE)},
			push([]byte{byte(len(constructor))}, []byte{byte(32 - len(constructor))}, zero), []byte{byte(vm.CREATE), byte(vm.POP)}, stop)
		traces := traceCall(t, code, stop)
		require.Len(t, traces, 2)
		requireFailed(t, traces[1], vm.ErrCodeStoreOutOfGas.Error())
	})
}

// A SELFDESTRUCT below a transaction that then fails shows the balance it moved,
// and the error stays on the transaction.
func TestTraceOfSelfDestructThenFailure(t *testing.T) {
	code := concat(call(allGas, noValue, noInput), invalid)
	callee := concat(push([]byte{0}), []byte{byte(vm.SELFDESTRUCT)})
	traces := traceCall(t, code, callee, func(db *state.StateDB) {
		db.AddBalance(traceCallee, big.NewInt(5))
	})
	require.Len(t, traces, 3)
	requireFailed(t, traces[0], "invalid opcode: opcode 0xfe not defined")
	requireSucceeded(t, traces[1])
	require.Equal(t, big.NewInt(5), traces[2].Action.Balance.ToInt())
}

// Running out of gas at a CALL, before the call is made, fails the outer call.
func TestTraceOfOutOfGasAtACall(t *testing.T) {
	// the memory for 16 MiB of input costs more than the gas limit
	traces := traceCall(t, concat(call(allGas, noValue, []byte{0xff, 0xff, 0xff}), stop), stop)
	require.Len(t, traces, 1)
	requireFailed(t, traces[0], "out of gas")
}

func TestTraceOfAddressCollision(t *testing.T) {
	zero := []byte{0}
	// CREATE2 with no code and the same salt: the second one collides
	create := concat(push(zero, zero, zero, zero), []byte{byte(vm.CREATE2), byte(vm.POP)})
	traces := traceCall(t, concat(create, create, stop), stop)
	require.Len(t, traces, 3)
	requireSucceeded(t, traces[1])
	requireFailed(t, traces[2], "contract address collision")
	// what the first create left, less the pushes, 32000 and a 64th
	require.Equal(t, uint64(133850), uint64(traces[2].Action.Gas))
}

// The calls of a constructor that fails keep their sender.
func TestTraceOfFailedCreate(t *testing.T) {
	zero := []byte{0}
	constructor := concat(call(allGas, noValue, noInput), invalid)
	// copy the constructor, which follows this code, and run it
	size := []byte{byte(len(constructor))}
	create := func(offset byte) []byte {
		return concat(push(size, []byte{offset}, zero), []byte{byte(vm.CODECOPY)},
			push(size, zero, zero), []byte{byte(vm.CREATE), byte(vm.POP)}, stop)
	}
	code := concat(create(byte(len(create(0)))), constructor)

	traces := traceCall(t, code, stop)
	require.Len(t, traces, 3)
	requireSucceeded(t, traces[0])
	requireFailed(t, traces[1], "invalid opcode: opcode 0xfe not defined")
	require.NotNil(t, traces[2].Action.From)
	require.Equal(t, crypto.CreateAddress(traceCaller, 0), *traces[2].Action.From)
}

// A transaction that fails before it runs is shown as it was sent.
func TestTraceOfTransactionThatDidNotRun(t *testing.T) {
	sender, to := common.Address{1}, common.Address{2}
	for _, recipient := range []*common.Address{&to, nil} {
		tr := NewTraceStructLogger(nil)
		tr.SetFrom(sender)
		tr.SetTo(recipient)
		tr.SetValue(*big.NewInt(5))
		tr.SetInput([]byte{6, 7})
		tr.SetError(vm.ErrInsufficientBalance)
		tr.ProcessTx()
		traces := *tr.FinishTrace()

		require.Len(t, traces, 1)
		requireFailed(t, traces[0], "insufficient balance for transfer")
		require.Equal(t, big.NewInt(5), traces[0].Action.Value.ToInt())
		input := traces[0].Action.Input
		if recipient == nil {
			input = traces[0].Action.Init
		}
		require.Equal(t, []byte{6, 7}, []byte(*input))
	}
}
