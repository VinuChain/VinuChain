package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"

	"github.com/Fantom-foundation/go-opera/integration/makefakegenesis"
	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
)

// ipcTestEndpoint returns the IPC endpoint a test should pass via --ipcpath
// and wait on. On Windows the node always opens a named pipe outside the
// datadir, under a name derived only from --ipcpath's base name -- the
// default "opera.ipc" collides across every test and every past run that
// leaked its child, so each test needs its own unique pipe name (PID plus
// test name) instead of relying on the default. Elsewhere --ipcpath is
// joined under datadir as before, which was already unique per test.
func ipcTestEndpoint(t *testing.T, datadir string) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf(`\\.\pipe\%s-%d`, strings.ReplaceAll(t.Name(), "/", "-"), os.Getpid())
	}
	return filepath.Join(datadir, "opera.ipc")
}

func TestFakeNetFlag_NonValidator(t *testing.T) {
	datadir := tmpdir(t)
	ipc := ipcTestEndpoint(t, datadir)

	// Start an opera console, make sure it's cleaned up and terminate the console
	cli := exec(t,
		"--datadir", datadir,
		"--ipcpath", ipc,
		"--fakenet", "0/3",
		"--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
		"console")
	// If anything below fails before ExpectExit's own cleanup runs, make sure
	// this child is still stopped -- otherwise it leaks holding the pipe name
	// into whichever test runs next (#111/#154). Kill() on an already-exited
	// process, and Cleanup() on an already-removed datadir, are both no-ops.
	defer cli.Kill()

	// Gather all the infos the welcome message needs to contain
	cli.SetTemplateFunc("goos", func() string { return runtime.GOOS })
	cli.SetTemplateFunc("goarch", func() string { return runtime.GOARCH })
	cli.SetTemplateFunc("gover", runtime.Version)
	cli.SetTemplateFunc("version", func() string { return params.VersionWithCommit("", "") })
	cli.SetTemplateFunc("niltime", genesisStart)
	cli.SetTemplateFunc("apis", func() string { return ipcAPIs })

	waitForEndpoint(t, ipc, 60*time.Second)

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

	wantMessages := []string{
		"Unlocked fake validator",
	}
	for _, m := range wantMessages {
		if strings.Contains(cli.StderrText(), m) {
			t.Errorf("stderr text contains %q", m)
		}
	}
}

func TestFakeNetFlag_Validator(t *testing.T) {
	datadir := tmpdir(t)
	ipc := ipcTestEndpoint(t, datadir)

	// Start an opera console, make sure it's cleaned up and terminate the console
	cli := exec(t,
		"--datadir", datadir,
		"--ipcpath", ipc,
		"--fakenet", "3/3",
		"--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
		"console")
	// See TestFakeNetFlag_NonValidator for why this is deferred unconditionally.
	defer cli.Kill()

	// Gather all the infos the welcome message needs to contain
	va := readFakeValidator("3/3")
	cli.Coinbase = "0x0000000000000000000000000000000000000000"
	cli.SetTemplateFunc("goos", func() string { return runtime.GOOS })
	cli.SetTemplateFunc("goarch", func() string { return runtime.GOARCH })
	cli.SetTemplateFunc("gover", runtime.Version)
	cli.SetTemplateFunc("version", func() string { return params.VersionWithCommit("", "") })
	cli.SetTemplateFunc("niltime", genesisStart)
	cli.SetTemplateFunc("apis", func() string { return ipcAPIs })

	waitForEndpoint(t, ipc, 60*time.Second)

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

	wantMessages := []string{
		"Unlocked validator key",
		"pubkey=" + va.String(),
	}
	for _, m := range wantMessages {
		if !strings.Contains(cli.StderrText(), m) {
			t.Errorf("stderr text does not contain %q", m)
		}
	}
}

func readFakeValidator(fakenet string) *validatorpk.PubKey {
	n, _, err := parseFakeGen(fakenet)
	if err != nil {
		panic(err)
	}

	if n < 1 {
		return nil
	}

	return &validatorpk.PubKey{
		Raw:  crypto.FromECDSAPub(&makefakegenesis.FakeKey(n).PublicKey),
		Type: validatorpk.Types.Secp256k1,
	}
}
