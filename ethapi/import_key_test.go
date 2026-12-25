package ethapi

import (
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
)

func TestImportKeyClearsKey(t *testing.T) {
	// a throwaway key derived from a public string, never a real key
	seed := crypto.Keccak256([]byte("ethapi unit test"))
	want, err := crypto.ToECDSA(seed)
	require.NoError(t, err)
	addr := crypto.PubkeyToAddress(want.PublicKey)

	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	withKeystore := accounts.NewManager(&accounts.Config{}, ks)
	defer func() { _ = withKeystore.Close() }()
	withoutKeystore := accounts.NewManager(&accounts.Config{})
	defer func() { _ = withoutKeystore.Close() }()

	for _, tt := range []struct {
		name    string
		am      *accounts.Manager
		want    common.Address
		wantErr string
	}{
		{name: "imported", am: withKeystore, want: addr},
		{name: "no keystore", am: withoutKeystore, wantErr: "local keystore not used"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			key, err := crypto.ToECDSA(seed)
			require.NoError(t, err)
			words := key.D.Bits() //nolint:staticcheck // SA1019: the test checks that these words are cleared
			require.NotEmpty(t, words)

			got, err := (&PrivateAccountAPI{am: tt.am}).importKey(key, "password")
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.want, got)
			for i := range words {
				require.True(t, words[i] == 0, "word %d of the key is not cleared", i)
			}
		})
	}

	// the stored key is still the right one
	digest := crypto.Keccak256([]byte("message"))
	sig, err := ks.SignHashWithPassphrase(accounts.Account{Address: addr}, "password", digest)
	require.NoError(t, err)
	require.True(t, crypto.VerifySignature(crypto.FromECDSAPub(&want.PublicKey), digest, sig[:64]))
}

func TestImportRawKey(t *testing.T) {
	seed := crypto.Keccak256([]byte("ethapi raw key test"))
	key, err := crypto.ToECDSA(seed)
	require.NoError(t, err)
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	am := accounts.NewManager(&accounts.Config{}, ks)
	defer func() { _ = am.Close() }()

	got, err := (&PrivateAccountAPI{am: am, b: &stubBackend{}}).ImportRawKey(hexutil.Encode(seed)[2:], "password")
	require.NoError(t, err)
	require.Equal(t, crypto.PubkeyToAddress(key.PublicKey), got)
	require.True(t, ks.HasAddress(got))
}
