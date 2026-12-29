package launcher

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
	"github.com/Fantom-foundation/go-opera/opera/genesis/gpos"
	"github.com/stretchr/testify/require"
)

// newNetwork runs network new. It returns the prefix of the data directories and
// the address of the last validator.
func newNetwork(t *testing.T, validators int) (string, string) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(password, []byte("foobar\n"), 0600))
	datadir := filepath.Join(dir, "node")

	cli := exec(t, "--validator.password", password,
		"network", "new", "--datadir", datadir, "--password", password, strconv.Itoa(validators))
	_, match := cli.ExpectRegexp(`(?s).*Account address:\s+(0x[0-9a-fA-F]{40})\n.*Node \S+ created \(validator ` + strconv.Itoa(validators) + `\)\n`)
	cli.ExpectExit()
	require.Zero(t, cli.ExitStatus())

	// a pool that still runs would read from the closed databases
	require.Equal(t, validators, strings.Count(cli.StderrText(), "Transaction pool stopped"))
	return datadir, match[1]
}

// network new must not use a node's databases after it closed them. CI runs this
// test with the race detector.
func TestNetworkNewClosesNode(t *testing.T) {
	newNetwork(t, 1)
}

// network new must create nodes that all start from the same state.
func TestNetworkNew(t *testing.T) {
	const validators = 3
	datadir, address := newNetwork(t, validators)

	// start the first and the last node, and read from their state
	script := `var b = vc.getBlock("latest"); "state " + b.number + " " + b.stateRoot + " " + vc.getBalance("` + address + `").toString(10)`
	state := func(i int) string {
		node := exec(t, "--datadir", datadir+strconv.Itoa(i), "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
			"--ipcdisable", "--exec", script, "console")
		_, match := node.ExpectRegexp(`"(state \d+ 0x[0-9a-f]{64} \d+)"\s*`)
		node.ExpectExit()
		require.Zero(t, node.ExitStatus())
		return match[1]
	}
	first := state(1)
	require.NotRegexp(t, regexp.MustCompile(` 0$`), first, "the validator must have a balance")
	require.Equal(t, first, state(validators), "all nodes must have the same state")
}

// saveValidators must replace the old content and write no newline at the end.
func TestSaveValidators(t *testing.T) {
	file := filepath.Join(t.TempDir(), "validators")
	require.NoError(t, os.WriteFile(file, []byte(strings.Repeat("old", 10)), 0600))
	validators := []gpos.Validator{
		{PubKey: validatorpk.PubKey{Type: 0xc0, Raw: []byte{1}}},
		{PubKey: validatorpk.PubKey{Type: 0xc0, Raw: []byte{2}}},
	}
	require.NoError(t, saveValidators(file, validators))
	content, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "0xc001\n0xc002", string(content))
}
