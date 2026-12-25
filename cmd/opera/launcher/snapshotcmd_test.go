package launcher

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore/evmpruner"
	"github.com/Fantom-foundation/go-opera/internal/reexec"
)

// prune-state removes its own temporary files, but no others.
func TestPruneStateKeepsOtherFiles(t *testing.T) {
	datadir := t.TempDir()
	opera := func(args ...string) (string, error) {
		cmd := osexec.Command(reexec.Self())
		cmd.Args = append([]string{"opera-test", "--datadir", datadir, "--fakenet", "0/1"}, args...)
		cmd.Stdin = strings.NewReader("exit\n")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := opera("--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none", "console")
	require.NoError(t, err, out)

	tmp := filepath.Join(datadir, "tmp")
	other := filepath.Join(tmp, "gossip", "CURRENT")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0700))
	require.NoError(t, os.WriteFile(other, nil, 0600))
	for _, tt := range []struct {
		args string
		log  string
		ok   bool
	}{
		{"snapshot prune-state 1 2", "too many arguments", false},
		{"snapshot prune-state --prune.exact", "State pruning successful", true},
		{"snapshot prune-state", "State pruning successful", true},
	} {
		// left by an interrupted prune
		require.NoError(t, os.MkdirAll(filepath.Join(tmp, evmpruner.ExactSetName), 0700))

		out, err := opera(strings.Fields(tt.args)...)
		require.Equal(t, tt.ok, err == nil, out)
		require.Contains(t, out, tt.log)
		require.FileExists(t, other)
		entries, err := os.ReadDir(tmp)
		require.NoError(t, err)
		require.Len(t, entries, 1, "only the other folder is left")
	}

	require.NoError(t, os.RemoveAll(filepath.Dir(other)))
	out, err = opera("snapshot", "prune-state")
	require.NoError(t, err, out)
	require.NoDirExists(t, tmp)
}
