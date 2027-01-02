package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLockChaindataJunction(t *testing.T) {
	for _, location := range []string{"chaindata", "parent"} {
		t.Run(location, func(t *testing.T) {
			physical := t.TempDir()
			junction := filepath.Join(t.TempDir(), "linked")
			cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
				`$ErrorActionPreference='Stop'; New-Item -ItemType Junction -Path $env:OPERA_TEST_LINK -Target $env:OPERA_TEST_TARGET | Out-Null`)
			cmd.Env = append(os.Environ(), "OPERA_TEST_LINK="+junction, "OPERA_TEST_TARGET="+physical)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)
			t.Cleanup(func() { require.NoError(t, os.Remove(junction)) })
			dir, alias := physical, junction
			if location == "parent" {
				dir = filepath.Join(physical, "chaindata")
				alias = filepath.Join(junction, "chaindata")
			}
			require.NoError(t, CheckTransform(alias))
			require.NoError(t, CheckTransform(alias))
			checkGenesisRestart(t, dir, alias, location == "chaindata")
		})
	}
}
