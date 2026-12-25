package launcher

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNetworkNewWithTwoValidators(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	require.NoError(t, os.WriteFile(password, []byte("foobar\n"), 0600))

	cli := exec(t, "--validator.password", password,
		"network", "new", "--datadir", filepath.Join(dir, "node"), "--password", password, "2")
	cli.ExpectRegexp(`(?s)Node \S+ created \(validator 1\)\n.*Node \S+ created \(validator 2\)\n`)
	cli.ExpectExit()
	require.Zero(t, cli.ExitStatus())

	applied := regexp.MustCompile(`Applied genesis state .*genesis=(0x[0-9a-f]{64})`).FindAllStringSubmatch(cli.StderrText(), -1)
	require.Len(t, applied, 2, "both nodes must apply a genesis")
	require.Equal(t, applied[0][1], applied[1][1], "both nodes must apply the same genesis")

	// a pool that still runs would read from the closed databases
	require.Equal(t, 2, strings.Count(cli.StderrText(), "Transaction pool stopped"))
}
