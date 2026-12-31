package sfc

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPatchDigests checks that the startup check accepts the bytecode of every patch,
// and rejects it if one byte is different.
func TestPatchDigests(t *testing.T) {
	require.Len(t, patchDigests, 8)
	seen := make(map[string]bool)
	for i, p := range patchDigests {
		require.Equal(t, i+3, p.patch)
		require.False(t, seen[p.sha256], "duplicate bytecode for patch %d", p.patch)
		seen[p.sha256] = true

		code := bytes.Clone(p.code())
		require.NoError(t, checkDigest(code, p.sha256), "patch %d", p.patch)

		code[len(code)/2]++
		require.Error(t, checkDigest(code, p.sha256), "patch %d", p.patch)
	}
}

// TestLatestContractBinIsPinned checks that the bytecode a network gets when it turns
// on SfcV2 is the newest one in the table.
func TestLatestContractBinIsPinned(t *testing.T) {
	newest := patchDigests[len(patchDigests)-1]
	require.NoError(t, checkDigest(GetLatestContractBin(), newest.sha256))
}
