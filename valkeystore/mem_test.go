package valkeystore

import (
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
)

func TestMemKeystoreAdd(t *testing.T) {
	require := require.New(t)
	keystore := NewMemKeystore()

	key, err := keystore.Get(pubkey1, "auth1")
	require.EqualError(err, ErrNotFound.Error())
	require.Nil(key)

	err = keystore.Add(pubkey1, key1, "auth1")
	require.NoError(err)

	testGet(t, keystore, pubkey1, key1, "auth1")

	err = keystore.Add(pubkey2, key2, "auth2")
	require.NoError(err)

	testGet(t, keystore, pubkey1, key1, "auth1")
	testGet(t, keystore, pubkey2, key2, "auth2")

	err = keystore.Add(pubkey2, key2, "auth1")
	require.ErrorIs(err, ErrAlreadyExists)

	testGet(t, keystore, pubkey2, key2, "auth2")
}

func TestMemKeystoreUnlockAfterLock(t *testing.T) {
	pubkey, key := newSignerTestKey(t)
	ks := NewDefaultMemKeystore()
	require.NoError(t, ks.Add(pubkey, key.Bytes, "auth"))
	digest := crypto.Keccak256([]byte("message"))

	for i := 0; i < 2; i++ {
		require.NoError(t, ks.Unlock(pubkey, "auth"))
		sig, err := NewSigner(ks).Sign(pubkey, digest)
		require.NoError(t, err)
		require.True(t, crypto.VerifySignature(pubkey.Raw, digest, sig), "signature after unlock %d does not verify", i)
		ks.Lock(pubkey)
	}
}
