package launcher

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// network new must create nodes that all start from the same state.
func TestNetworkNew(t *testing.T) {
	const validators = 3

	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(password, []byte("foobar\n"), 0600))
	datadir := func(i int) string { return filepath.Join(dir, "node") + strconv.Itoa(i) }

	cli := exec(t, "--validator.password", password,
		"network", "new", "--datadir", filepath.Join(dir, "node"), "--password", password, strconv.Itoa(validators))
	_, address := cli.ExpectRegexp(`(?s)Account address:\s+(0x[0-9a-fA-F]{40})\n.*Node \S+ created \(validator ` + strconv.Itoa(validators) + `\)\n`)
	cli.ExpectExit()
	require.Zero(t, cli.ExitStatus())

	// a pool that still runs would read from the closed databases
	require.Equal(t, validators, strings.Count(cli.StderrText(), "Transaction pool stopped"))

	// start the first and the last node, and read from their state
	script := `var b = eth.getBlock("latest"); "state " + b.number + " " + b.stateRoot + " " + eth.getBalance("` + address[1] + `").toString(10)`
	state := func(i int) string {
		node := exec(t, "--datadir", datadir(i), "--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none",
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
