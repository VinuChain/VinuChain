package integration

import (
	"fmt"
	"os"
	"path"
)

// TransformDir returns the working folder of 'db transform'. It is a part of
// chaindata, so that the databases can be moved without a copy when chaindata
// has its own filesystem.
func TransformDir(chaindataDir string) string {
	return path.Join(chaindataDir, "transform")
}

// TransformOriginalsDir returns the folder that holds the original databases
// while 'db transform' replaces them. It exists only during that step.
func TransformOriginalsDir(chaindataDir string) string {
	return path.Join(TransformDir(chaindataDir), "originals")
}

// TransformRecoveryFile returns the file that says how to undo an interrupted
// 'db transform'.
func TransformRecoveryFile(chaindataDir string) string {
	return path.Join(TransformOriginalsDir(chaindataDir), "RECOVER.txt")
}

// CheckTransformFinished returns an error if 'db transform' was interrupted
// while it replaced databases.
func CheckTransformFinished(chaindataDir string) error {
	if _, err := os.Stat(TransformOriginalsDir(chaindataDir)); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	steps, err := os.ReadFile(TransformRecoveryFile(chaindataDir))
	if err != nil {
		steps = []byte("Look at the databases in " + TransformOriginalsDir(chaindataDir))
	}
	return fmt.Errorf("'db transform' was interrupted.\n%s", steps)
}
