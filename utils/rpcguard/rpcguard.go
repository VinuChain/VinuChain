// Package rpcguard keeps the calls that manage a node off its HTTP and
// WebSocket servers.
package rpcguard

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/rpc"
)

var errNotExternal = errors.New("debug method not available over external RPC")

// publicModules are the modules that a server offers if none are configured,
// apart from admin.
var publicModules = []string{"abft", "dag", "eth", "net", "trace", "txpool", "vc", "web3"}

// RemoveAdmin removes the admin module from the HTTP and WebSocket modules.
func RemoveAdmin(cfg *node.Config) {
	cfg.HTTPModules = withoutAdmin("HTTP", cfg.HTTPModules)
	cfg.WSModules = withoutAdmin("WebSocket", cfg.WSModules)
}

func withoutAdmin(server string, modules []string) []string {
	if len(modules) == 0 {
		// The server would offer a part of admin
		return slices.Clone(publicModules)
	}
	kept := slices.DeleteFunc(slices.Clone(modules), func(module string) bool { return module == "admin" })
	if len(kept) == len(modules) {
		return modules
	}
	log.Warn("The admin module is only available over IPC", "server", server)
	if len(kept) == 0 {
		return []string{"web3"}
	}
	return kept
}

// ProtectDebug makes the debug calls that manage the process or the database
// return an error if the HTTP or WebSocket server offers the debug module. All
// servers of a node share their services, so this includes IPC.
func ProtectDebug(stack *node.Node) {
	cfg := stack.Config()
	if cfg.HTTPHost != "" && slices.Contains(cfg.HTTPModules, "debug") ||
		cfg.WSHost != "" && slices.Contains(cfg.WSModules, "debug") {
		// Replaces the methods with the same names
		stack.RegisterAPIs([]rpc.API{{Namespace: "debug", Version: "1.0", Service: blockedDebugAPI{}}})
	}
}

var errNoNewServer = errors.New("can't start an RPC server on a running node: restart it with --http or --ws")

// RefuseNewServers makes the admin calls that start an HTTP or WebSocket server
// return an error. Such a server would offer the calls that RemoveAdmin and
// ProtectDebug keep off the servers that start with the node.
func RefuseNewServers(stack *node.Node) {
	// Replaces the methods with the same names
	stack.RegisterAPIs([]rpc.API{{Namespace: "admin", Version: "1.0", Service: blockedAdminAPI{}}})
}

type blockedAdminAPI struct{}

func (blockedAdminAPI) StartHTTP(_, _, _, _, _ param) error { return errNoNewServer }
func (blockedAdminAPI) StartRPC(_, _, _, _, _ param) error  { return errNoNewServer }
func (blockedAdminAPI) StartWS(_, _, _, _ param) error      { return errNoNewServer }

// param accepts any argument, or none.
type param = *json.RawMessage

// blockedDebugAPI has the names of all methods of the go-vinu debug handler,
// and of the database methods of ethapi.PrivateDebugAPI.
type blockedDebugAPI struct{}

func (blockedDebugAPI) Verbosity(_ param) error               { return errNotExternal }
func (blockedDebugAPI) Vmodule(_ param) error                 { return errNotExternal }
func (blockedDebugAPI) BacktraceAt(_ param) error             { return errNotExternal }
func (blockedDebugAPI) MemStats() error                       { return errNotExternal }
func (blockedDebugAPI) GcStats() error                        { return errNotExternal }
func (blockedDebugAPI) CpuProfile(_, _ param) error           { return errNotExternal }
func (blockedDebugAPI) StartCPUProfile(_ param) error         { return errNotExternal }
func (blockedDebugAPI) StopCPUProfile() error                 { return errNotExternal }
func (blockedDebugAPI) GoTrace(_, _ param) error              { return errNotExternal }
func (blockedDebugAPI) StartGoTrace(_ param) error            { return errNotExternal }
func (blockedDebugAPI) StopGoTrace() error                    { return errNotExternal }
func (blockedDebugAPI) BlockProfile(_, _ param) error         { return errNotExternal }
func (blockedDebugAPI) SetBlockProfileRate(_ param) error     { return errNotExternal }
func (blockedDebugAPI) WriteBlockProfile(_ param) error       { return errNotExternal }
func (blockedDebugAPI) MutexProfile(_, _ param) error         { return errNotExternal }
func (blockedDebugAPI) SetMutexProfileFraction(_ param) error { return errNotExternal }
func (blockedDebugAPI) WriteMutexProfile(_ param) error       { return errNotExternal }
func (blockedDebugAPI) WriteMemProfile(_ param) error         { return errNotExternal }
func (blockedDebugAPI) Stacks() error                         { return errNotExternal }
func (blockedDebugAPI) FreeOSMemory() error                   { return errNotExternal }
func (blockedDebugAPI) SetGCPercent(_ param) error            { return errNotExternal }
func (blockedDebugAPI) ChaindbProperty(_ param) error         { return errNotExternal }
func (blockedDebugAPI) ChaindbCompact() error                 { return errNotExternal }
