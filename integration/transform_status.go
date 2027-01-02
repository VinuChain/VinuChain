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

const chaindataLock = ".opera.lock"

// LockChaindata excludes other database users until the caller releases it.
// A lock inside chaindata follows directory links, junctions and mounts without
// requiring write access to their parents. Genesis recovery keeps it in place.
func LockChaindata(chaindataDir string) (unlock func(), err error) {
	if chaindataDir == "inmemory" || chaindataDir == "" {
		return func() {}, nil
	}
	dir, err := filepath.Abs(chaindataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, chaindataLock)
	// On Windows Flock truncates an existing file. Never use a link, a
	// directory or a nonempty file as the lock.
	info, err := os.Lstat(name)
	if err == nil && (!info.Mode().IsRegular() || info.Size() != 0) {
		return nil, fmt.Errorf("expected an empty regular lock file at %s", name)
	}
	var lock fileutil.Releaser
	if err == nil || os.IsNotExist(err) {
		lock, _, err = fileutil.Flock(name)
	}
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
		case "transform-probe":
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() && info.Size() == 0 {
				continue
			}
		case "plan.tmp":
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
