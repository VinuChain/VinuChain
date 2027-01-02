package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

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

// LockChaindata excludes other database users until the caller releases it.
// Keep the lock beside the physical directory. An empty chaindata means a
// first start, and restarting genesis processing can remove that directory.
func LockChaindata(chaindataDir string) (unlock func(), err error) {
	if chaindataDir == "inmemory" || chaindataDir == "" {
		return func() {}, nil
	}
	dir, err := filepath.Abs(chaindataDir)
	if err != nil {
		return nil, err
	}
	// A new node may not have a directory yet. An existing link, including
	// one with a missing target, must never fall back to a different lock.
	if _, err := os.Lstat(dir); err == nil {
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	name := dir + ".lock"
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return nil, err
	}
	lock, _, err := fileutil.Flock(name)
	if err != nil {
		const sharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION on Windows
		if errors.Is(err, syscall.EWOULDBLOCK) || (runtime.GOOS == "windows" && errors.Is(err, sharingViolation)) {
			return nil, fmt.Errorf("failed to lock %s. Another opera process uses the databases: %w", name, err)
		}
		return nil, fmt.Errorf("failed to lock %s: %w", name, err)
	}
	return func() { _ = lock.Release() }, nil
}

// TransformPending checks for a saved plan without treating a linked or
// inaccessible working directory as a completed transform.
func TransformPending(chaindataDir string) (bool, error) {
	dir := TransformDir(chaindataDir)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s must be a real directory. Preserve it and check for an interrupted transform", dir)
	}
	info, err = os.Lstat(TransformPlan(chaindataDir))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("expected a regular transform plan in %s", dir)
	}
	return true, nil
}

// CheckTransformFinished returns an error if 'db transform' was interrupted
// while it replaced databases.
func CheckTransformFinished(chaindataDir string) error {
	if pending, err := TransformPending(chaindataDir); err != nil || !pending {
		return err
	}
	return errors.New("'opera db transform' was interrupted while it replaced databases. Run it again to finish the saved plan. " +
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

// CheckTransformLeftover is shared by cleanup and the node's startup warning.
// Only known working files without a pending plan may be removed.
func CheckTransformLeftover(chaindataDir string) error {
	if err := CheckTransformFinished(chaindataDir); err != nil {
		return err
	}
	dir := TransformDir(chaindataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "copies", "originals":
			if entry.IsDir() {
				continue
			}
		case "plan.tmp", "transform-probe":
			if entry.Type().IsRegular() {
				continue
			}
		}
		return fmt.Errorf("%s isn't from 'db transform'. Keep it and check its contents", filepath.Join(dir, entry.Name()))
	}
	return nil
}

func warnTransformLeftover(chaindataDir string) {
	if CheckTransformLeftover(chaindataDir) == nil {
		log.Warn("An interrupted 'opera db transform' left a folder that isn't needed. Check its contents before removing it", "path", TransformDir(chaindataDir))
	}
}

// FreeDiskSpace returns how many bytes are free on the filesystem of the folder.
func FreeDiskSpace(dir string) (uint64, error) {
	return getFreeDiskSpace(dir)
}
