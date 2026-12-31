package txtrace

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/stretchr/testify/require"
)

var (
	traceCaller = common.Address{0xca}
	traceCallee = common.Address{0xbb}
)

// traceCall runs the code of traceCaller, with traceCallee beside it, and
// returns the traces.
func traceCall(t *testing.T, code, calleeCode []byte) []ActionTrace {
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	statedb.SetCode(traceCaller, code)
	statedb.SetCode(traceCallee, calleeCode)

	tr := NewTraceStructLogger(nil)
	sender, to := common.Address{}, traceCaller
	tr.SetFrom(sender)
	tr.SetTo(&to)
	_, left, _ := runtime.Call(to, nil, &runtime.Config{
		State:     statedb,
		GasLimit:  200000,
		EVMConfig: vm.Config{Debug: true, Tracer: tr},
	})
	tr.SetGasUsed(200000 - left)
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
		message    string
	}{
		{"invalid opcode", allGas, noValue, invalid, "invalid opcode: opcode 0xfe not defined"},
		{"out of gas", []byte{0x03, 0xe8}, noValue, loop, "out of gas"},
		{"revert", allGas, noValue, concat(push([]byte{0}, []byte{0}), []byte{byte(vm.REVERT)}), "Reverted"},
		{"insufficient balance", allGas, oneValue, stop, "insufficient balance for transfer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			traces := traceCall(t, concat(call(test.gas, test.value, noInput), stop), test.callee)
			require.Len(t, traces, 2)
			requireSucceeded(t, traces[0])
			requireFailed(t, traces[1], test.message)
		})
	}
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
	require.NotEqual(t, common.Address{}, *traces[2].Action.From)
	require.NotEqual(t, traceCaller, *traces[2].Action.From)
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
