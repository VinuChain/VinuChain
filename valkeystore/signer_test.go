package valkeystore

import (
	"bytes"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
	"github.com/Fantom-foundation/go-opera/valkeystore/encryption"
)

// stubKeystore hands out one fixed key, so a test can inspect the exact copy
// that Sign received after Sign has returned.
type stubKeystore struct {
	KeystoreI
	key *encryption.PrivateKey
	err error
}

func (s stubKeystore) GetUnlocked(validatorpk.PubKey) (*encryption.PrivateKey, error) {
	return s.key, s.err
}

// newSignerTestKey derives a throwaway key from a public string. It must never
// be a real key.
func newSignerTestKey(t *testing.T) (validatorpk.PubKey, *encryption.PrivateKey) {
	t.Helper()
	ecKey, err := crypto.ToECDSA(crypto.Keccak256([]byte("valkeystore signer unit test")))
	require.NoError(t, err)
	pubkey := validatorpk.PubKey{
		Type: validatorpk.Types.Secp256k1,
		Raw:  crypto.FromECDSAPub(&ecKey.PublicKey),
	}
	return pubkey, &encryption.PrivateKey{
		Type:    pubkey.Type,
		Bytes:   crypto.FromECDSA(ecKey),
		Decoded: ecKey,
	}
}

// scalarWords returns the memory that holds the decoded scalar. Take it before
// the key is cleared: afterwards D no longer refers to these words.
func scalarWords(t *testing.T, key *encryption.PrivateKey) []big.Word {
	t.Helper()
	words := key.Decoded.(*ecdsa.PrivateKey).D.Bits()
	require.NotEmpty(t, words)
	return words
}

// requireCleared checks that no key material is left in key or in words, the
// memory of its decoded scalar. It avoids printing key bytes on failure.
func requireCleared(t *testing.T, key *encryption.PrivateKey, words []big.Word) {
	t.Helper()
	require.Equal(t, 32, len(key.Bytes))
	require.True(t, bytes.Equal(make([]byte, 32), key.Bytes), "raw key bytes are not cleared")
	require.True(t, key.Decoded == nil, "decoded key is still referenced")
	for i, word := range words {
		require.True(t, word == 0, "word %d of the decoded scalar is not cleared", i)
	}
}

func TestSignReturnsValidSignatureAndClearsKeyCopy(t *testing.T) {
	pubkey, key := newSignerTestKey(t)
	words := scalarWords(t, key)
	digest := crypto.Keccak256([]byte("message"))

	sig, err := NewSigner(stubKeystore{key: key}).Sign(pubkey, digest)
	require.NoError(t, err)
	require.Len(t, sig, 64)
	require.True(t, crypto.VerifySignature(pubkey.Raw, digest, sig), "signature does not verify")
	require.False(t, crypto.VerifySignature(pubkey.Raw, crypto.Keccak256([]byte("other")), sig))
	requireCleared(t, key, words)
}

func TestLockClearsCachedKey(t *testing.T) {
	pubkey, key := newSignerTestKey(t)
	ks := NewCachedKeystore(NewMemKeystore())
	require.NoError(t, ks.Add(pubkey, key.Bytes, "auth"))
	require.NoError(t, ks.Unlock(pubkey, "auth"))
	cached := ks.cache[ks.idxOf(pubkey)]
	words := scalarWords(t, cached)

	ks.Lock(pubkey)
	requireCleared(t, cached, words)
	require.False(t, ks.Unlocked(pubkey))
}

// Sign clears the key it gets from GetUnlocked, so every keystore must hand out
// a private copy. Otherwise the first signature would destroy the unlocked key.
func TestClearingKeyCopyLeavesUnlockedKeyUsable(t *testing.T) {
	for name, wrap := range map[string]func(*CachedKeystore) KeystoreI{
		"cached": func(c *CachedKeystore) KeystoreI { return c },
		"synced": func(c *CachedKeystore) KeystoreI { return NewSyncedKeystore(c) },
	} {
		t.Run(name, func(t *testing.T) {
			pubkey, key := newSignerTestKey(t)
			ks := wrap(NewCachedKeystore(NewMemKeystore()))
			require.NoError(t, ks.Add(pubkey, key.Bytes, "auth"))
			require.NoError(t, ks.Unlock(pubkey, "auth"))

			first, err := ks.GetUnlocked(pubkey)
			require.NoError(t, err)
			words := scalarWords(t, first)
			first.Zero()
			requireCleared(t, first, words)

			second, err := ks.GetUnlocked(pubkey)
			require.NoError(t, err)
			require.True(t, bytes.Equal(key.Bytes, second.Bytes), "raw key bytes of the unlocked key changed")
			require.True(t, key.Decoded.(*ecdsa.PrivateKey).Equal(second.Decoded.(*ecdsa.PrivateKey)), "decoded unlocked key changed")

			signer := NewSigner(ks)
			for i := byte(0); i < 3; i++ {
				digest := crypto.Keccak256([]byte{i})
				sig, err := signer.Sign(pubkey, digest)
				require.NoError(t, err)
				require.True(t, crypto.VerifySignature(pubkey.Raw, digest, sig), "signature %d does not verify", i)
			}
		})
	}
}

func TestSignErrors(t *testing.T) {
	digest := crypto.Keccak256([]byte("message"))

	t.Run("unsupported key type", func(t *testing.T) {
		pubkey, key := newSignerTestKey(t)
		pubkey.Type++
		sig, err := NewSigner(stubKeystore{key: key}).Sign(pubkey, digest)
		require.ErrorIs(t, err, encryption.ErrNotSupportedType)
		require.Nil(t, sig)
	})

	t.Run("keystore error", func(t *testing.T) {
		pubkey, _ := newSignerTestKey(t)
		errBackend := errors.New("backend failure")
		sig, err := NewSigner(stubKeystore{err: errBackend}).Sign(pubkey, digest)
		require.ErrorIs(t, err, errBackend)
		require.Nil(t, sig)
	})

	t.Run("locked key", func(t *testing.T) {
		pubkey, key := newSignerTestKey(t)
		ks := NewDefaultMemKeystore()
		require.NoError(t, ks.Add(pubkey, key.Bytes, "auth"))
		require.NoError(t, ks.Unlock(pubkey, "auth"))
		ks.Lock(pubkey)
		sig, err := NewSigner(ks).Sign(pubkey, digest)
		require.ErrorIs(t, err, ErrLocked)
		require.Nil(t, sig)
	})

	t.Run("decoded key of another type", func(t *testing.T) {
		pubkey, key := newSignerTestKey(t)
		key.Decoded = "not an ECDSA key"
		sig, err := NewSigner(stubKeystore{key: key}).Sign(pubkey, digest)
		require.EqualError(t, err, "decoded key is not *ecdsa.PrivateKey")
		require.Nil(t, sig)
		requireCleared(t, key, nil)
	})

	t.Run("invalid digest length", func(t *testing.T) {
		pubkey, key := newSignerTestKey(t)
		words := scalarWords(t, key)
		sig, err := NewSigner(stubKeystore{key: key}).Sign(pubkey, digest[:31])
		require.Error(t, err)
		require.Nil(t, sig)
		requireCleared(t, key, words)
	})
}
