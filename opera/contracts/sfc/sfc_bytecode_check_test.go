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

// TestLatestContractBinMatchesPatch10 pins the bytecode that a network gets when it
// first turns on SfcV2.
func TestLatestContractBinMatchesPatch10(t *testing.T) {
	require.Equal(t, GetPatch10ContractBin(), GetLatestContractBin())
}
