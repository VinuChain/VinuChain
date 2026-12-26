package launcher

import (
	"encoding/hex"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore/evmpruner"
	"github.com/Fantom-foundation/go-opera/integration/makefakegenesis"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/internal/reexec"
)

// prune-state keeps the head state, and the genesis state only when asked
// (--prune.genesis=false), in both set modes; the states in between go. It
// removes its own temporary files, but no others. A run that is refused, for
// its arguments or for a genesis state that isn't there, removes nothing.
func TestPruneStateKeepsOtherFiles(t *testing.T) {
	const (
		excludingGenesis = "Excluding genesis state from pruning"
		exactLog         = "Initializing LevelDB storage of in-use-keys"
		bloomLog         = "Initializing bloom filter of in-use-keys"
		success          = "State pruning successful"
	)
	datadir := t.TempDir()
	command := func(args ...string) *osexec.Cmd {
		cmd := osexec.Command(reexec.Self())
		cmd.Args = append([]string{"opera-test", "--datadir", datadir, "--fakenet", "1/1"}, args...)
		cmd.Stdin = strings.NewReader("exit\n")
		return cmd
	}
	opera := func(args ...string) (string, int) {
		cmd := command(args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			require.IsType(t, &osexec.ExitError{}, err, string(out))
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
	traverse := func(root ...string) (string, int) {
		return opera(append([]string{"snapshot", "traverse-state"}, root...)...)
	}
	present := func(root string) {
		out, code := traverse(root)
		require.Zero(t, code, out)
	}
	pruned := func(root string) {
		out, code := traverse(root)
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "Failed to open trie")
	}
	headComplete := func() {
		out, code := traverse()
		require.Zero(t, code, out)
	}

	key := makefakegenesis.FakeKey(1)
	from := crypto.PubkeyToAddress(key.PublicKey)
	// session runs a validator node, sends the transactions one block after
	// another, and returns the state roots of the genesis block, of the block
	// before the first transaction and of the block of each transaction.
	session := func(txs int) []string {
		script := fmt.Sprintf(`
			// the node may already hold this key, under fakePassword
			try { personal.importRawKey("%[1]s", "%[3]s") } catch (e) {}
			function root(n) { console.log("STATEROOT " + vc.getBlock(n).stateRoot) }
			function send() {
				var hash = personal.sendTransaction({from: "%[2]s", to: "0x00000000000000000000000000000000000000aa", value: 1}, "%[3]s")
				for (var i = 0; i < 120; i++) {
					var receipt = vc.getTransactionReceipt(hash)
					if (receipt) { root(receipt.blockNumber); return }
					admin.sleep(1)
				}
				throw new Error("no receipt")
			}
			root(1)
			root("latest")
			for (var n = 0; n < %[4]d; n++) { send() }
		`, hex.EncodeToString(crypto.FromECDSA(key)), from.Hex(), fakePassword, txs)
		// --gcmode archive writes the state of every block to the database.
		cmd := command("--gcmode", "archive", "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
			"console", "--exec", script)
		// GORACE=exitcode=0 applies only to this setup console. It suppresses
		// race-related exit failures for this child, including #111.
		// CombinedOutput captures its diagnostics. Remove the override when the
		// go-vinu fix for #111 lands.
		cmd.Env = append(os.Environ(), "GORACE=exitcode=0")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		var roots []string
		for _, m := range regexp.MustCompile(`STATEROOT (0x[0-9a-f]{64})`).FindAllStringSubmatch(string(out), -1) {
			roots = append(roots, m[1])
		}
		require.Len(t, roots, txs+2, string(out))
		return roots
	}

	roots := session(2)
	genesis, historical := roots[0], roots[2]
	require.NotEqual(t, genesis, historical)
	require.NotEqual(t, historical, roots[3], "the head state must differ from the historical one")
	require.NotEqual(t, genesis, roots[3])
	present(genesis)
	present(historical)
	headComplete()

	tmp := filepath.Join(datadir, "tmp")
	other := filepath.Join(tmp, "gossip", "CURRENT")
	otherContent := []byte("not this command's file")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0700))
	require.NoError(t, os.WriteFile(other, otherContent, 0600))
	unrelatedSurvives := func() {
		content, err := os.ReadFile(other)
		require.NoError(t, err)
		require.Equal(t, otherContent, content, "an unrelated file in tmp must survive byte for byte")
	}
	staging := filepath.Join(tmp, evmpruner.ExactSetName)
	bloomFile := filepath.Join(tmp, "statebloom."+common.Hash{1}.Hex()+".bf.gz")
	// interrupted leaves what an interrupted prune leaves in tmp: a set with
	// this package's ownership marker, and a filter file of an older version.
	interrupted := func() {
		_, closer, err := evmpruner.NewLevelDBSet(staging)
		require.NoError(t, err)
		require.NoError(t, closer.Close())
		require.NoError(t, os.WriteFile(bloomFile, nil, 0600))
	}
	untouched := func() {
		require.DirExists(t, staging, "a refused run must not remove anything")
		require.FileExists(t, bloomFile, "a refused run must not remove anything")
		unrelatedSurvives()
	}

	interrupted()
	out, code := opera("snapshot", "prune-state", "1", "2")
	require.Equal(t, 1, code, out)
	require.Contains(t, out, "too many arguments")
	untouched()
	present(historical)

	// The rows that keep the genesis state come first: the others remove it.
	for _, tt := range []struct {
		args  []string
		keeps bool
		exact bool
	}{
		{[]string{"--prune.exact", "--prune.genesis=false"}, true, true},
		{[]string{"--prune.genesis=false"}, true, false},
		{[]string{"--prune.exact"}, false, true},
		{nil, false, false},
	} {
		interrupted()
		out, code := opera(append([]string{"snapshot", "prune-state"}, tt.args...)...)
		require.Zero(t, code, out)
		require.Contains(t, out, success)
		if tt.keeps {
			require.Contains(t, out, excludingGenesis)
			present(genesis)
		} else {
			require.NotContains(t, out, excludingGenesis)
			pruned(genesis)
		}
		if tt.exact {
			require.Contains(t, out, exactLog)
			require.NotContains(t, out, bloomLog)
		} else {
			require.Contains(t, out, bloomLog)
			require.NotContains(t, out, exactLog)
		}
		pruned(historical)
		headComplete()
		unrelatedSurvives()
		entries, err := os.ReadDir(tmp)
		require.NoError(t, err)
		require.Len(t, entries, 1, "only the gossip folder is left")
	}

	// The genesis state is gone now. Make a new stale state, then ask to keep
	// the genesis state.
	stale := session(1)[1]
	interrupted()
	out, code = opera("snapshot", "prune-state", "--prune.genesis=false")
	require.Equal(t, 1, code, out)
	require.Contains(t, out, "the genesis state isn't available to keep; leave out --prune.genesis=false to continue")
	require.NotContains(t, out, "Deleting old states")
	untouched()
	present(stale)
	headComplete()

	out, code = opera("snapshot", "prune-state")
	require.Zero(t, code, out)
	pruned(stale)

	require.NoError(t, os.RemoveAll(filepath.Dir(other)))
	out, code = opera("snapshot", "prune-state")
	require.Zero(t, code, out)
	require.NoDirExists(t, tmp)
}

// --prune.genesis=false must not silently keep pruning when the genesis
// state it was asked to keep can no longer be found, nor when there's no
// genesis block index recorded at all, nor when the recorded index happens
// to be 0 and Store.GetBlock's own "fake genesis block for compatibility"
// sentinel (a zero root) stands in for the real block. With keepGenesis
// false, none of that may even be looked up: a store with no genesis index
// recorded must still prune by default without panicking.
func TestGenesisKeepRootRequiresTheState(t *testing.T) {
	index := idx.Block(5)
	block := &inter.Block{Root: hash.Hash{0xaa}}
	getBlock := func(n idx.Block) *inter.Block {
		if n == index {
			return block
		}
		return nil
	}
	// like Store.HasStateDB, which opens the zero root as an empty state
	has := func(from hash.Hash) bool { return from == block.Root || from == hash.Hash{} }

	root, err := genesisKeepRoot(false, &index, getBlock, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash{}, root, "not asked to keep it")

	root, err = genesisKeepRoot(false, nil, getBlock, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash{}, root, "not asked to keep it, so a missing index must not even be looked up")

	root, err = genesisKeepRoot(true, &index, getBlock, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash(block.Root), root)

	_, err = genesisKeepRoot(true, nil, getBlock, has)
	require.Error(t, err, "no genesis block index recorded")

	missingIndex := idx.Block(9)
	_, err = genesisKeepRoot(true, &missingIndex, getBlock, has)
	require.Error(t, err, "the index doesn't resolve to a block")

	zero := idx.Block(0)
	zeroRootGetBlock := func(n idx.Block) *inter.Block {
		require.Equal(t, zero, n)
		return &inter.Block{} // Store.GetBlock(0)'s own zero-root sentinel
	}
	_, err = genesisKeepRoot(true, &zero, zeroRootGetBlock, has)
	require.Error(t, err, "a zero root is never a real genesis state to preserve")

	missing := &inter.Block{Root: hash.Hash{0xbb}}
	missingBlockIndex := idx.Block(7)
	_, err = genesisKeepRoot(true, &missingBlockIndex, func(idx.Block) *inter.Block { return missing }, has)
	require.Error(t, err, "the state isn't there to keep")
}

// removeTmpDirIfEmptyAndReal must skip a symbolic link entirely, never call
// os.Remove on one: that call would only unlink the link itself, leaving its
// target and target's files exactly where they are, just unreachable by that
// path, which is not what the function is for.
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
