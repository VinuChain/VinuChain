package launcher

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore/evmpruner"
	"github.com/Fantom-foundation/go-opera/inter"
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

// --prune.genesis logs that it is excluding the genesis state only when
// asked to keep it (false); the true default must not log it. If the `!`
// before ctx.BoolT at the call site were lost, both sides of this would flip.
func TestPruneStateLogsGenesisKeepOnlyWhenAsked(t *testing.T) {
	const excluding = "Excluding genesis state from pruning"
	for _, tt := range []struct {
		args     []string
		logsKeep bool
	}{
		{[]string{"snapshot", "prune-state", "--prune.genesis=false"}, true},
		{[]string{"snapshot", "prune-state"}, false},
	} {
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

		out, err = opera(tt.args...)
		require.NoError(t, err, out)
		if tt.logsKeep {
			require.Contains(t, out, excluding)
		} else {
			require.NotContains(t, out, excluding)
		}
	}
}

// --prune.genesis=false must not silently keep pruning when the genesis
// state it was asked to keep can no longer be found.
func TestGenesisKeepRootRequiresTheState(t *testing.T) {
	block := &inter.Block{Root: hash.Hash{0xaa}}
	has := func(from hash.Hash) bool { return from == block.Root }

	root, err := genesisKeepRoot(false, block, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash{}, root, "not asked to keep it")

	root, err = genesisKeepRoot(true, block, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash(block.Root), root)

	_, err = genesisKeepRoot(true, nil, has)
	require.Error(t, err, "no genesis block to keep")

	missing := &inter.Block{Root: hash.Hash{0xbb}}
	_, err = genesisKeepRoot(true, missing, has)
	require.Error(t, err, "the state isn't there to keep")
}

// os.Remove on a symbolic link just unlinks the link, even when its target
// still holds files, so it must be skipped instead of silently losing them.
func TestRemoveTmpDirIfEmptyAndRealSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.Mkdir(target, 0700))
	kept := filepath.Join(target, "kept")
	require.NoError(t, os.WriteFile(kept, []byte("data"), 0600))

	link := filepath.Join(dir, "tmp")
	require.NoError(t, os.Symlink(target, link))

	removeTmpDirIfEmptyAndReal(link)

	require.FileExists(t, kept, "the symlink's target is untouched")
	_, err := os.Lstat(link)
	require.NoError(t, err, "the symlink itself is left alone too")
}

func TestRemoveTmpDirIfEmptyAndRealRemovesARealEmptyDir(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp")
	require.NoError(t, os.Mkdir(tmp, 0700))

	removeTmpDirIfEmptyAndReal(tmp)

	require.NoDirExists(t, tmp)
}
