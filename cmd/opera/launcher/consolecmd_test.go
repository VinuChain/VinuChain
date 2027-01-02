package launcher

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/params"

	"github.com/Fantom-foundation/go-opera/integration/makefakegenesis"
)

const (
	ipcAPIs  = "abft:1.0 admin:1.0 dag:1.0 debug:1.0 net:1.0 personal:1.0 rpc:1.0 trace:1.0 txpool:1.0 vc:1.0 web3:1.0"
	httpAPIs = "abft:1.0 dag:1.0 rpc:1.0 vc:1.0 web3:1.0"
)

// Tests that a node embedded within a console can be started up properly and
// then terminated by closing the input stream.
func TestConsoleWelcome(t *testing.T) {
	// Start an opera console, make sure it's cleaned up and terminate the console
	cli := exec(t,
		"--fakenet", "0/1", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
		"console")

	// Gather all the infos the welcome message needs to contain
	cli.SetTemplateFunc("goos", func() string { return runtime.GOOS })
	cli.SetTemplateFunc("goarch", func() string { return runtime.GOARCH })
	cli.SetTemplateFunc("gover", runtime.Version)
	cli.SetTemplateFunc("version", func() string { return params.VersionWithCommit("", "") })
	cli.SetTemplateFunc("niltime", genesisStart)
	cli.SetTemplateFunc("apis", func() string { return ipcAPIs })

	// Verify the actual welcome message to the required template
	cli.Expect(`
Welcome to the VinuChain JavaScript console!

instance: go-opera/v{{version}}/{{goos}}-{{goarch}}/{{gover}}
coinbase: {{.Coinbase}}
at block: 1 ({{niltime}})
 datadir: {{.Datadir}}
 modules: {{apis}}

To exit, press ctrl-d
> {{.InputLine "exit"}}
`)
	cli.ExpectExit()
}

// Tests that a console can be attached to a running node via various means.
func TestIPCAttachWelcome(t *testing.T) {
	// Configure the instance for IPC attachement
	var ipc string
	if runtime.GOOS == "windows" {
		// Same fault #154 fixed in fake_test.go: a hardcoded name here would
		// collide across every run and every past run that leaked its child.
		ipc = ipcTestEndpoint(t, "")
	} else {
		ws := tmpdir(t)
		defer os.RemoveAll(ws) //nolint:errcheck
		ipc = filepath.Join(ws, "opera.ipc")
	}
	cli := exec(t,
		"--fakenet", "0/1", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
		"--ipcpath", ipc)
	// See TestFakeNetFlag_NonValidator (fake_test.go) for why this is
	// deferred unconditionally, not only on the normal-exit path below.
	defer cli.Kill()

	waitForEndpoint(t, ipc, 60*time.Second)
	testAttachWelcome(t, cli, "ipc:"+ipc, ipcAPIs)

	cli.Kill()
	cli.WaitExit()
}

func TestHTTPAttachWelcome(t *testing.T) {
	port := strconv.Itoa(freePort(t))
	cli := exec(t,
		"--fakenet", "0/1", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
		"--http", "--http.port", port)

	endpoint := "http://127.0.0.1:" + port
	waitForEndpoint(t, endpoint, 60*time.Second)
	testAttachWelcome(t, cli, "http://localhost:"+port, httpAPIs)

	cli.Kill()
	cli.WaitExit()
}

func TestWSAttachWelcome(t *testing.T) {
	port := strconv.Itoa(freePort(t))

	cli := exec(t,
		"--fakenet", "0/1", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
		"--ws", "--ws.port", port)

	endpoint := "ws://127.0.0.1:" + port
	waitForEndpoint(t, endpoint, 60*time.Second)
	testAttachWelcome(t, cli, "ws://localhost:"+port, httpAPIs)

	cli.Kill()
	cli.WaitExit()
}

func testAttachWelcome(t *testing.T, cli *testcli, endpoint, apis string) {
	// Attach to a running opera node and terminate immediately
	attach := exec(t, "attach", endpoint)

	// Gather all the infos the welcome message needs to contain
	attach.SetTemplateFunc("goos", func() string { return runtime.GOOS })
	attach.SetTemplateFunc("goarch", func() string { return runtime.GOARCH })
	attach.SetTemplateFunc("gover", runtime.Version)
	attach.SetTemplateFunc("version", func() string { return params.VersionWithCommit("", "") })
	attach.SetTemplateFunc("niltime", genesisStart)
	attach.SetTemplateFunc("ipc", func() bool { return strings.HasPrefix(endpoint, "ipc") })
	attach.SetTemplateFunc("datadir", func() string { return cli.Datadir })
	attach.SetTemplateFunc("coinbase", func() string { return cli.Coinbase })
	attach.SetTemplateFunc("apis", func() string { return apis })

	// Verify the actual welcome message to the required template
	attach.Expect(`
Welcome to the VinuChain JavaScript console!

instance: go-opera/v{{version}}/{{goos}}-{{goarch}}/{{gover}}
coinbase: {{coinbase}}
at block: 1 ({{niltime}}){{if ipc}}
 datadir: {{datadir}}{{end}}
 modules: {{apis}}

To exit, press ctrl-d
> {{.InputLine "exit" }}
`)
	attach.ExpectExit()
}

// freePort asks the OS for an available port by binding to :0, reading the
// assigned port, and closing the listener before returning.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to find free port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func genesisStart() string {
	return time.Unix(makefakegenesis.FakeGenesisTime.Unix(), 0).Format("Mon Jan 02 2006 15:04:05 GMT-0700 (MST)")
}
