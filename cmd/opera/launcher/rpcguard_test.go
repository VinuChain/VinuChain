package launcher

import (
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

// startHTTPNode starts a node with the given HTTP modules, and returns clients
// for its HTTP and IPC servers.
func startHTTPNode(t *testing.T, modules string) (http, ipc *rpc.Client) {
	port := strconv.Itoa(freePort(t))
	ipcPath := filepath.Join(t.TempDir(), "opera.ipc")
	if runtime.GOOS == "windows" {
		ipcPath = `\\.\pipe\opera-` + port + ".ipc"
	}
	cli := exec(t,
		"--fakenet", "0/1", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
		"--http", "--http.port", port, "--http.api", modules, "--ipcpath", ipcPath)
	t.Cleanup(func() {
		cli.Kill()
		cli.WaitExit()
	})
	connect := func(endpoint string) *rpc.Client {
		waitForEndpoint(t, endpoint, 60*time.Second)
		client, err := rpc.Dial(endpoint)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		return client
	}
	return connect("http://127.0.0.1:" + port), connect(ipcPath)
}

// The guards depend on the order in which the node registers its services.
func TestRPCGuardsOfNode(t *testing.T) {
	http, ipc := startHTTPNode(t, "admin,debug,personal,eth")

	require.ErrorContains(t, http.Call(nil, "admin_nodeInfo"), "does not exist")
	require.NoError(t, ipc.Call(nil, "admin_nodeInfo"))
	require.NoError(t, http.Call(nil, "eth_blockNumber"))
	for _, client := range []*rpc.Client{http, ipc} {
		file := filepath.Join(t.TempDir(), "profile")
		require.ErrorContains(t, client.Call(nil, "debug_writeMemProfile", file), "is disabled on a node")
		require.NoFileExists(t, file)
		require.ErrorContains(t, client.Call(nil, "debug_chaindbProperty", ""), "is disabled on a node")
		require.ErrorContains(t, client.Call(nil, "debug_chaindbCompact"), "is disabled on a node")
		require.ErrorContains(t, client.Call(nil, "personal_newAccount", "password"), "is disabled on a node")
	}
	require.ErrorContains(t, ipc.Call(nil, "admin_startHTTP", "127.0.0.1", 0), "can't start an RPC server")
}

// Without configured modules, HTTP offers all modules but the private ones.
func TestDefaultModulesOfNode(t *testing.T) {
	http, ipc := startHTTPNode(t, "")
	modules := func(client *rpc.Client) (names []string) {
		supported, err := client.SupportedModules()
		require.NoError(t, err)
		for name := range supported {
			names = append(names, name)
		}
		slices.Sort(names)
		return names
	}
	public := slices.DeleteFunc(modules(ipc), func(name string) bool {
		return name == "admin" || name == "debug" || name == "personal"
	})
	require.Equal(t, public, modules(http))
}
