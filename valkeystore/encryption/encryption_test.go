package encryption

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
)

// newTestKey derives a throwaway key from a public string. It must never be a
// real key. It also returns the memory that holds the decoded scalar.
func newTestKey(t *testing.T, seed string) (validatorpk.PubKey, *PrivateKey, []big.Word) {
	t.Helper()
	ecKey, err := crypto.ToECDSA(crypto.Keccak256([]byte(seed)))
	require.NoError(t, err)
	words := ecKey.D.Bits()
	require.NotEmpty(t, words)
	pubkey := validatorpk.PubKey{
		Type: validatorpk.Types.Secp256k1,
		Raw:  crypto.FromECDSAPub(&ecKey.PublicKey),
	}
	return pubkey, &PrivateKey{Type: pubkey.Type, Bytes: crypto.FromECDSA(ecKey), Decoded: ecKey}, words
}

// requireCleared avoids printing key bytes on failure.
func requireCleared(t *testing.T, key *PrivateKey, words []big.Word) {
	t.Helper()
	require.Equal(t, 32, len(key.Bytes))
	require.True(t, bytes.Equal(make([]byte, 32), key.Bytes), "raw key bytes are not cleared")
	require.True(t, key.Decoded == nil, "decoded key is still referenced")
	for i, word := range words {
		require.True(t, word == 0, "word %d of the decoded scalar is not cleared", i)
	}
}

func TestPrivateKeyZero(t *testing.T) {
	_, key, words := newTestKey(t, "encryption unit test")
	key.Zero()
	requireCleared(t, key, words)

	require.NotPanics(t, func() {
		(*PrivateKey)(nil).Zero()
		(&PrivateKey{}).Zero()
		(&PrivateKey{Decoded: (*ecdsa.PrivateKey)(nil)}).Zero()
		(&PrivateKey{Decoded: new(ecdsa.PrivateKey)}).Zero()
	})
}

func TestCheckPubkey(t *testing.T) {
	pubkey, key, words := newTestKey(t, "encryption unit test")
	raw := append([]byte{}, key.Bytes...)
	require.NoError(t, checkPubkey(key, pubkey))
	require.True(t, bytes.Equal(raw, key.Bytes), "the requested key must stay usable")
	require.NotNil(t, key.Decoded)

	other, _, _ := newTestKey(t, "another key")
	require.ErrorContains(t, checkPubkey(key, other), "key content mismatch")
	requireCleared(t, key, words)

	_, key, _ = newTestKey(t, "encryption unit test")
	key.Decoded = "not an ECDSA key"
	require.EqualError(t, checkPubkey(key, pubkey), "decoded key is not *ecdsa.PrivateKey")
	requireCleared(t, key, nil)
}

func TestReadKeyRejectsOtherKey(t *testing.T) {
	ks := New(keystore.LightScryptN, keystore.LightScryptP)
	pubkey, key, _ := newTestKey(t, "encryption unit test")
	other, _, _ := newTestKey(t, "another key")
	file := filepath.Join(t.TempDir(), "key")
	require.NoError(t, ks.StoreKey(file, pubkey, key.Bytes, "auth"))

	got, err := ks.ReadKey(pubkey, file, "auth")
	require.NoError(t, err)
	require.True(t, bytes.Equal(key.Bytes, got.Bytes), "the key read back differs")

	got, err = ks.ReadKey(other, file, "auth")
	require.ErrorContains(t, err, "key content mismatch")
	require.True(t, got == nil, "a rejected key must not be returned")
}

func TestDecodeKeyClearsInput(t *testing.T) {
	_, key, _ := newTestKey(t, "encryption unit test")

	input := append([]byte{}, key.Bytes...)
	got, err := decodeKey(key.Type, input)
	require.NoError(t, err)
	require.True(t, bytes.Equal(make([]byte, 32), input), "input is not cleared after success")
	require.Equal(t, key.Type, got.Type)
	require.True(t, bytes.Equal(key.Bytes, got.Bytes), "the decoded key's bytes differ")
	require.True(t, key.Decoded.(*ecdsa.PrivateKey).Equal(got.Decoded.(*ecdsa.PrivateKey)), "the decoded key differs")

	input = append([]byte{}, key.Bytes[:31]...) // too short for a key
	got, err = decodeKey(key.Type, input)
	require.Error(t, err)
	require.True(t, got == nil)
	require.True(t, bytes.Equal(make([]byte, 31), input), "input is not cleared after a failure")
}

func TestMigrateAccountToValidatorKey(t *testing.T) {
	pubkey, key, _ := newTestKey(t, "encryption unit test")
	crypted, err := keystore.EncryptDataV3(key.Bytes, []byte("auth"), keystore.LightScryptN, keystore.LightScryptP)
	require.NoError(t, err)
	account, err := json.Marshal(encryptedAccountKeyJSONV3{Crypto: crypted, Version: 3})
	require.NoError(t, err)
	dir := t.TempDir()
	accountFile, validatorFile := filepath.Join(dir, "account"), filepath.Join(dir, "validator", "key")
	require.NoError(t, os.WriteFile(accountFile, account, 0600))

	require.NoError(t, MigrateAccountToValidatorKey(accountFile, validatorFile, pubkey))
	got, err := New(keystore.LightScryptN, keystore.LightScryptP).ReadKey(pubkey, validatorFile, "auth")
	require.NoError(t, err)
	require.True(t, bytes.Equal(key.Bytes, got.Bytes), "the migrated key differs")

	// An existing validator key must never be overwritten.
	existing := []byte("existing key")
	require.NoError(t, os.WriteFile(validatorFile, existing, 0600))
	require.ErrorIs(t, MigrateAccountToValidatorKey(accountFile, validatorFile, pubkey), ErrKeyAlreadyExists)
	content, err := os.ReadFile(validatorFile)
	require.NoError(t, err)
	require.Equal(t, existing, content)
}
