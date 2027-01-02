package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

// The snapshot script excludes transform/, so it must fail before creating
// an archive whenever the plan is present or cannot be checked.
func TestTransformSnapshot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("snapshot script needs Linux tools")
	}
	for _, state := range []string{"clean", "leftovers", "pending", "dangling plan", "linked work", "dangling work", "non-directory", "inaccessible", "linked root"} {
		t.Run(state, func(t *testing.T) {
			data, out := t.TempDir(), t.TempDir()
			dir := filepath.Join(data, "chaindata")
			work := TransformDir(dir)
			plan := TransformPlan(dir)
			require.NoError(t, os.Mkdir(filepath.Join(data, "go-opera"), 0700))
			if state == "linked root" {
				require.NoError(t, os.Symlink(t.TempDir(), dir))
			} else {
				require.NoError(t, os.Mkdir(dir, 0700))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".opera.lock"), nil, 0600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "record"), []byte("data"), 0600))
			switch state {
			case "leftovers", "pending", "dangling plan", "inaccessible":
				require.NoError(t, os.Mkdir(work, 0700))
				require.NoError(t, os.WriteFile(filepath.Join(work, "plan.tmp"), nil, 0600))
				switch state {
				case "pending":
					require.NoError(t, os.WriteFile(plan, nil, 0600))
				case "dangling plan":
					require.NoError(t, os.Symlink("missing", plan))
				case "inaccessible":
					require.NoError(t, os.Chmod(work, 0000))
					t.Cleanup(func() { require.NoError(t, os.Chmod(work, 0700)) })
					if _, err := os.ReadDir(work); err == nil {
						t.Skip("directory is readable with elevated privileges")
					}
				}
			case "linked work":
				require.NoError(t, os.Symlink(t.TempDir(), work))
			case "dangling work":
				require.NoError(t, os.Symlink("missing", work))
			case "non-directory":
				require.NoError(t, os.WriteFile(work, nil, 0600))
			}
			cmd := exec.Command("bash", "../scripts/create-chaindata-snapshot.sh", "--datadir", data,
				"--output", out, "--network", "testnet", "--network-id", "206", "--binary-version", "test",
				"--block", "1", "--epoch", "1", "--source-host", "fixture", "--name", "snapshot")
			output, err := cmd.CombinedOutput()
			archive := filepath.Join(out, "snapshot.tar.gz")
			if state == "clean" || state == "leftovers" {
				require.NoError(t, err, "%s", output)
				list, err := exec.Command("tar", "-tzf", archive).CombinedOutput()
				require.NoError(t, err, "%s", list)
				require.Contains(t, string(list), "chaindata/record")
				require.NotContains(t, string(list), "chaindata/transform")
				require.NotContains(t, string(list), "chaindata/.opera.lock")
				return
			}
			require.Error(t, err, "%s", output)
			require.Contains(t, string(output), "transform")
			require.NoFileExists(t, archive)
			require.NoFileExists(t, filepath.Join(data, "SNAPSHOT_INFO.txt"))
		})
	}
}
