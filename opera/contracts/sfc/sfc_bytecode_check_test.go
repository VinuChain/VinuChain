package sfc

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPatchDigests checks that the startup check accepts the bytecode of every patch,
// and rejects it if one byte is different.
func TestPatchDigests(t *testing.T) {
	for _, p := range patchDigests {
		code := bytes.Clone(p.code())
		require.NoError(t, checkDigest(code, p.sha256), "patch %d", p.patch)

		code[len(code)/2]++
		require.Error(t, checkDigest(code, p.sha256), "patch %d", p.patch)
	}
}

// TestLatestContractBinIsPinned checks that the bytecode for networks that turn on
// SfcV2, or start with it on, is the newest one in the table.
func TestLatestContractBinIsPinned(t *testing.T) {
	newest := patchDigests[len(patchDigests)-1]
	require.NoError(t, checkDigest(GetLatestContractBin(), newest.sha256))
}
