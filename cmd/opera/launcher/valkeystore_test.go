package launcher

import (
	"bytes"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
	"github.com/Fantom-foundation/go-opera/valkeystore"
	"github.com/Fantom-foundation/go-opera/valkeystore/encryption"
)

// recordingKeystore remembers the plain keys that pass through it, so a test
// can check that they are cleared afterwards.
type recordingKeystore struct {
	valkeystore.RawKeystoreI
	addErr, getErr error
	added          []byte
	returned       *encryption.PrivateKey
	returnedWords  []big.Word
}

func (r *recordingKeystore) Add(pubkey validatorpk.PubKey, key []byte, auth string) error {
	r.added = key
	if r.addErr != nil {
		return r.addErr
	}
	return r.RawKeystoreI.Add(pubkey, key, auth)
}

func (r *recordingKeystore) Get(pubkey validatorpk.PubKey, auth string) (*encryption.PrivateKey, error) {
	if r.getErr != nil {
		return nil, r.getErr
	}
	key, err := r.RawKeystoreI.Get(pubkey, auth)
	if err == nil {
		r.returned = key
		r.returnedWords = key.Decoded.(*ecdsa.PrivateKey).D.Bits()
	}
	return key, err
}

func requireZeroWords(t *testing.T, words []big.Word) {
	t.Helper()
	require.NotEmpty(t, words)
	for i, word := range words {
		require.True(t, word == 0, "word %d of the scalar is not cleared", i)
	}
}

func TestStoreValidatorKey(t *testing.T) {
	errKeystore := errors.New("keystore failure")
	for name, tt := range map[string]struct {
		addErr, getErr error
		wantErr        string
	}{
		"stored":           {},
		"cannot store":     {addErr: errKeystore, wantErr: "failed to create account: keystore failure"},
		"cannot read back": {getErr: errKeystore, wantErr: "failed to decrypt the account: keystore failure"},
	} {
		t.Run(name, func(t *testing.T) {
			// a throwaway key derived from a public string, never a real key
			raw := crypto.Keccak256([]byte("launcher unit test"))
			key, err := crypto.ToECDSA(raw)
			require.NoError(t, err)
			words := key.D.Bits()
			files := valkeystore.NewFileKeystore(t.TempDir(), encryption.New(keystore.LightScryptN, keystore.LightScryptP))
			ks := &recordingKeystore{RawKeystoreI: files, addErr: tt.addErr, getErr: tt.getErr}

			pubkey, err := storeValidatorKey(ks, key, "password")

			require.Equal(t, 32, len(ks.added))
			require.True(t, bytes.Equal(make([]byte, 32), ks.added), "raw key bytes are not cleared")
			requireZeroWords(t, words)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				require.ErrorIs(t, err, errKeystore)
				require.True(t, pubkey.Empty())
				return
			}
			require.NoError(t, err)
			require.Equal(t, crypto.FromECDSAPub(&key.PublicKey), pubkey.Raw)
			require.Equal(t, validatorpk.Types.Secp256k1, pubkey.Type)
			require.True(t, bytes.Equal(make([]byte, 32), ks.returned.Bytes), "read-back key bytes are not cleared")
			require.True(t, ks.returned.Decoded == nil, "read-back key is still referenced")
			requireZeroWords(t, ks.returnedWords)

			// the key file must hold the real key, not the cleared copy
			stored, err := files.Get(pubkey, "password")
			require.NoError(t, err)
			require.True(t, bytes.Equal(raw, stored.Bytes), "the stored key differs")
		})
	}
}

func TestStoreValidatorAccount(t *testing.T) {
	// a throwaway key derived from a public string, never a real key
	key, err := crypto.ToECDSA(crypto.Keccak256([]byte("launcher unit test")))
	require.NoError(t, err)
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	am := accounts.NewManager(&accounts.Config{}, ks)
	defer func() { _ = am.Close() }()

	acct, err := storeValidatorAccount(am, key, "password")
	require.NoError(t, err)
	require.Equal(t, crypto.PubkeyToAddress(key.PublicKey), acct.Address)

	digest := crypto.Keccak256([]byte("message"))
	_, err = ks.SignHash(acct, digest)
	require.ErrorIs(t, err, keystore.ErrLocked, "the account must be locked again")
	sig, err := ks.SignHashWithPassphrase(acct, "password", digest)
	require.NoError(t, err)
	require.True(t, crypto.VerifySignature(crypto.FromECDSAPub(&key.PublicKey), digest, sig[:64]))
}

func TestImportAccountKey(t *testing.T) {
	// a throwaway key derived from a public string, never a real key
	seed := crypto.Keccak256([]byte("launcher unit test"))
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)

	for _, wantErr := range []error{nil, keystore.ErrAccountAlreadyExists} {
		key, err := crypto.ToECDSA(seed)
		require.NoError(t, err)
		words := key.D.Bits()

		acct, err := importAccountKey(ks, key, "password")
		require.ErrorIs(t, err, wantErr)
		require.Equal(t, crypto.PubkeyToAddress(key.PublicKey), acct.Address)
		requireZeroWords(t, words)

		// the key file must hold the real key, not the cleared copy
		digest := crypto.Keccak256([]byte("message"))
		sig, err := ks.SignHashWithPassphrase(acct, "password", digest)
		require.NoError(t, err)
		require.True(t, crypto.VerifySignature(crypto.FromECDSAPub(&key.PublicKey), digest, sig[:64]))
	}
}

func TestValidatorNew(t *testing.T) {
	datadir := t.TempDir()
	cli := exec(t, "--fakenet", "0/1", "--datadir", datadir, "validator", "new")
	cli.Cleanup = nil // keep the key file for the checks below; t.TempDir removes it
	cli.Expect(`
Your new validator key is locked with a password. Please give a password. Do not forget this password.
!! Unsupported terminal, password will be echoed.
Passphrase: {{.InputLine "foobar"}}
Repeat passphrase: {{.InputLine "foobar"}}

Your new key was generated
`)
	_, matches := cli.ExpectRegexp(`
Public key:                  (0x[0-9a-f]+)
Path of the secret key file: .*

- You can share your public key with anyone. Others need it to validate messages from you.
- You must NEVER share the secret key with anyone! The key controls access to your validator!
- You must BACKUP your key file! Without the key, it's impossible to operate the validator!
- You must REMEMBER your password! Without the password, it's impossible to decrypt the key!
`)
	cli.ExpectExit()
	require.Zero(t, cli.ExitStatus())
	require.Len(t, matches, 2)

	pubkey, err := validatorpk.FromString(matches[1])
	require.NoError(t, err)
	stored, err := valkeystore.NewDefaultFileRawKeystore(filepath.Join(datadir, "keystore", "validator")).Get(pubkey, "foobar")
	require.NoError(t, err)
	require.Equal(t, pubkey.Raw, crypto.FromECDSAPub(&stored.Decoded.(*ecdsa.PrivateKey).PublicKey))
}
