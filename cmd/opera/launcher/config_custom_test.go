package launcher

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/abft"
	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/stretchr/testify/require"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/gossip/emitter"
	"github.com/Fantom-foundation/go-opera/vecmt"
)

func TestConfigFile(t *testing.T) {
	cacheRatio := cachescale.Ratio{
		Base:   uint64(DefaultCacheSize*1 - ConstantCacheSize),
		Target: uint64(DefaultCacheSize*2 - ConstantCacheSize),
	}

	src := config{
		Node:          defaultNodeConfig(),
		Opera:         gossip.DefaultConfig(cacheRatio),
		Emitter:       emitter.DefaultConfig(),
		TxPool:        evmcore.DefaultTxPoolConfig,
		OperaStore:    gossip.DefaultStoreConfig(cacheRatio),
		Lachesis:      abft.DefaultConfig(),
		LachesisStore: abft.DefaultStoreConfig(cacheRatio),
		VectorClock:   vecmt.DefaultConfig(cacheRatio),
	}

	canonical := func(nn []*enode.Node) []*enode.Node {
		if len(nn) == 0 {
			return []*enode.Node{}
		}
		return nn
	}

	for name, val := range map[string][]*enode.Node{
		"Nil":     nil,
		"Empty":   {},
		"Default": asDefault,
		"UserDefined": {enode.MustParse(
			"enr:-HW4QIEFxJwyZzPQJPE2DbQpEu7FM1Gv99VqJ3CbLb22fm9_V9cfdZdSBpZCyrEb5UfMeC6k9WT0iaaeAjRcuzCfr4yAgmlkgnY0iXNlY3AyNTZrMaECps0D9hhmXEN5BMgVVe0xT5mpYU9zv4YxCdTApmfP-l0",
		)},
	} {
		t.Run(name+"BootstrapNodes", func(t *testing.T) {
			require := require.New(t)

			src.Node.P2P.BootstrapNodes = val
			src.Node.P2P.BootstrapNodesV5 = val

			stream, err := tomlSettings.Marshal(&src)
			require.NoError(err)

			var got config
			err = tomlSettings.NewDecoder(bytes.NewReader(stream)).Decode(&got)
			require.NoError(err)

			{ // toml workaround
				src.Node.P2P.BootstrapNodes = canonical(src.Node.P2P.BootstrapNodes)
				got.Node.P2P.BootstrapNodes = canonical(got.Node.P2P.BootstrapNodes)
				src.Node.P2P.BootstrapNodesV5 = canonical(src.Node.P2P.BootstrapNodesV5)
				got.Node.P2P.BootstrapNodesV5 = canonical(got.Node.P2P.BootstrapNodesV5)
			}

			require.Equal(src.Node.P2P.BootstrapNodes, got.Node.P2P.BootstrapNodes)
			require.Equal(src.Node.P2P.BootstrapNodesV5, got.Node.P2P.BootstrapNodesV5)
		})
	}
}

// The help shows the flag's value as the default mode, but the node applies the flag
// only when it is given. Giving the shown default must therefore change nothing.
func TestGCModeHelpShowsRealDefault(t *testing.T) {
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	GCModeFlag.Apply(flags)
	require.NoError(t, flags.Set(GCModeFlag.Name, GCModeFlag.Value))

	defaults := gossip.DefaultStoreConfig(cachescale.Identity)
	got, err := gossipStoreConfigWithFlags(cli.NewContext(nil, flags, nil), defaults)
	require.NoError(t, err)
	require.Equal(t, defaults, got)
}

// --tracenode=false must turn tracing off, and without the flag the config file decides.
func TestTraceNodeFlag(t *testing.T) {
	for _, tc := range []struct {
		flag     string
		inConfig bool
		want     bool
	}{
		{flag: "", inConfig: false, want: false},
		{flag: "", inConfig: true, want: true},
		{flag: "true", inConfig: false, want: true},
		{flag: "true", inConfig: true, want: true},
		{flag: "false", inConfig: false, want: false},
		{flag: "false", inConfig: true, want: false},
	} {
		flags := flag.NewFlagSet("", flag.ContinueOnError)
		TraceNodeFlag.Apply(flags)
		if tc.flag != "" {
			require.NoError(t, flags.Set(TraceNodeFlag.Name, tc.flag))
		}

		cfg := gossip.DefaultStoreConfig(cachescale.Identity)
		cfg.TraceTransactions = tc.inConfig
		got, err := gossipStoreConfigWithFlags(cli.NewContext(nil, flags, nil), cfg)
		require.NoError(t, err)
		require.Equal(t, tc.want, got.TraceTransactions, "flag %q, config %v", tc.flag, tc.inConfig)
	}
}

// The command line wins over a config file that turns tracing on.
func TestTraceNodeFlagOverridesConfigFile(t *testing.T) {
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.toml"), filepath.Join(dir, "out.toml")
	require.NoError(t, os.WriteFile(in, []byte("[OperaStore]\nTraceTransactions = true\n"), 0600))

	dump := exec(t, "--config", in, "--tracenode=false", "dumpconfig", out)
	dump.ExpectExit()
	require.Zero(t, dump.ExitStatus(), dump.StderrText())

	var got config
	require.NoError(t, loadAllConfigs(out, &got))
	require.False(t, got.OperaStore.TraceTransactions)
}

// dumpconfig must write a file that the node can read, and report a failed write.
func TestDumpConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.toml")
	dump := exec(t, "dumpconfig", file)
	dump.ExpectExit()
	require.Zero(t, dump.ExitStatus(), dump.StderrText())

	check := exec(t, "--config", file, "checkconfig")
	check.ExpectExit()
	require.Zero(t, check.ExitStatus(), check.StderrText())

	// On Linux, every write to /dev/full fails.
	if runtime.GOOS == "linux" {
		full := exec(t, "dumpconfig", "/dev/full")
		full.ExpectExit()
		require.Equal(t, 1, full.ExitStatus())
		require.Contains(t, full.StderrText(), "no space left on device")
	}
}
