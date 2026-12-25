package rpcguard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

// debugCalls are all calls of the go-vinu debug handler, with valid arguments.
func debugCalls(file string) map[string][]interface{} {
	return map[string][]interface{}{
		"verbosity": {3}, "vmodule": {""}, "backtraceAt": {""},
		"memStats": nil, "gcStats": nil, "stacks": nil, "freeOSMemory": nil, "setGCPercent": {100},
		"cpuProfile": {file, 0}, "startCPUProfile": {file}, "stopCPUProfile": nil,
		"goTrace": {file, 0}, "startGoTrace": {file}, "stopGoTrace": nil,
		"blockProfile": {file, 0}, "setBlockProfileRate": {0}, "writeBlockProfile": {file},
		"mutexProfile": {file, 0}, "setMutexProfileFraction": {0}, "writeMutexProfile": {file},
		"writeMemProfile": {file},
	}
}

func startNode(t *testing.T, modules ...string) *node.Node {
	cfg := &node.Config{
		HTTPHost: "127.0.0.1", HTTPModules: modules,
		WSHost: "127.0.0.1", WSModules: modules,
	}
	cfg.P2P.NoDiscovery = true
	RemoveAdmin(cfg)
	stack, err := node.New(cfg)
	require.NoError(t, err)
	RefuseNewServers(stack)
	ProtectDebug(stack)
	require.NoError(t, stack.Start())
	t.Cleanup(func() { _ = stack.Close() })
	return stack
}

func TestExternalServers(t *testing.T) {
	stack := startNode(t, "web3", "debug", "admin")
	file := filepath.Join(t.TempDir(), "profile")

	for _, url := range []string{stack.HTTPEndpoint(), stack.WSEndpoint()} {
		client, err := rpc.Dial(url)
		require.NoError(t, err)
		defer client.Close()

		modules, err := client.SupportedModules()
		require.NoError(t, err)
		require.NotContains(t, modules, "admin")
		require.Contains(t, modules, "debug")
		require.ErrorContains(t, client.Call(nil, "admin_datadir"), "does not exist")

		for method, args := range debugCalls(file) {
			require.EqualError(t, client.Call(nil, "debug_"+method, args...), errNotExternal.Error(), method)
		}
		require.NoFileExists(t, file)
	}
}

// IPC and the console use the same services as an attached client. They keep
// all calls if the external servers don't offer debug.
func TestInternalServers(t *testing.T) {
	stack := startNode(t, "web3")
	client, err := stack.Attach()
	require.NoError(t, err)
	defer client.Close()

	file := filepath.Join(t.TempDir(), "profile")
	require.NoError(t, client.Call(nil, "debug_writeMemProfile", file))
	_, err = os.Stat(file)
	require.NoError(t, err)
	require.NoError(t, client.Call(nil, "admin_datadir"))
}

func TestRemoveAdmin(t *testing.T) {
	for _, test := range []struct{ modules, want []string }{
		{[]string{"eth", "admin", "trace"}, []string{"eth", "trace"}},
		{[]string{"eth", "debug"}, []string{"eth", "debug"}},
		{[]string{"admin"}, []string{"web3"}},
		{nil, publicModules},
	} {
		cfg := &node.Config{HTTPModules: test.modules, WSModules: test.modules}
		RemoveAdmin(cfg)
		require.Equal(t, test.want, cfg.HTTPModules)
		require.Equal(t, test.want, cfg.WSModules)
	}
}

// A server that starts later must not get around the guards.
func TestNoNewServers(t *testing.T) {
	cfg := &node.Config{}
	cfg.P2P.NoDiscovery = true
	RemoveAdmin(cfg)
	stack, err := node.New(cfg)
	require.NoError(t, err)
	defer func() { _ = stack.Close() }()
	RefuseNewServers(stack)
	require.NoError(t, stack.Start())
	client, err := stack.Attach()
	require.NoError(t, err)
	defer client.Close()

	modules := "admin,debug,personal"
	for method, args := range map[string][]interface{}{
		"admin_startHTTP": {"127.0.0.1", 0, "", modules, "*"},
		"admin_startRPC":  {"127.0.0.1", 0, "", modules, "*"},
		"admin_startWS":   {"127.0.0.1", 0, "*", modules},
	} {
		require.EqualError(t, client.Call(nil, method, args...), errNoNewServer.Error(), method)
		require.EqualError(t, client.Call(nil, method), errNoNewServer.Error(), method)
	}
	for _, method := range []string{"admin_stopHTTP", "admin_stopWS", "admin_datadir"} {
		require.NoError(t, client.Call(nil, method), method)
	}
}
