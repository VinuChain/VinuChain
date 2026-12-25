package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ethereum/go-ethereum/log"
	"github.com/prometheus/tsdb/fileutil"
)

// TransformDir returns the working folder of 'db transform'. It is a part of
// chaindata, so that the databases can be moved without a copy when chaindata
// has its own filesystem.
func TransformDir(chaindataDir string) string {
	return filepath.Join(chaindataDir, "transform")
}

// TransformPlan returns the file that 'db transform' has while it replaces
// databases. Without it, the working folder has nothing that is still needed.
func TransformPlan(chaindataDir string) string {
	return filepath.Join(TransformDir(chaindataDir), "plan.json")
}

// LockChaindata keeps 'db transform' and the start of a node apart. The lock is
// next to chaindata, because an empty chaindata means a first start. It ends with
// the process.
func LockChaindata(chaindataDir string) (unlock func(), err error) {
	if chaindataDir == "inmemory" || chaindataDir == "" {
		return func() {}, nil
	}
	name := filepath.Join(filepath.Dir(chaindataDir), "chaindata.lock")
	lock, _, err := fileutil.Flock(name)
	if err != nil {
		return nil, fmt.Errorf("failed to lock %s. Another opera process uses the databases: %w", name, err)
	}
	return func() { _ = lock.Release() }, nil
}

// CheckTransformFinished returns an error if 'db transform' was interrupted
// while it replaced databases.
func CheckTransformFinished(chaindataDir string) error {
	if info, err := os.Lstat(TransformDir(chaindataDir)); err == nil && !info.IsDir() {
		return nil
	}
	if _, err := os.Lstat(TransformPlan(chaindataDir)); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return errors.New("'opera db transform' was interrupted while it replaced databases. Run it again to finish. " +
		"Don't delete " + TransformDir(chaindataDir) + ", because it can have the only copy of a database")
}

// CheckTransform returns an error if 'db transform' runs or was interrupted, so
// that the databases can't be used.
func CheckTransform(chaindataDir string) error {
	unlock, err := LockChaindata(chaindataDir)
	if err != nil {
		return err
	}
	defer unlock()
	return CheckTransformFinished(chaindataDir)
}

func warnTransformLeftover(chaindataDir string) {
	dir := TransformDir(chaindataDir)
	if info, err := os.Lstat(dir); err == nil && info.IsDir() {
		log.Warn("An interrupted 'opera db transform' left a folder that isn't needed. Delete it to free the space", "path", dir)
	}
}

// FreeDiskSpace returns how many bytes are free on the filesystem of the folder.
func FreeDiskSpace(dir string) (uint64, error) {
	return getFreeDiskSpace(dir)
}
