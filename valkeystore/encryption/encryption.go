package encryption

import (
	"crypto/ecdsa"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"

	"os"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
)

var (
	ErrNotSupportedType = errors.New("not supported key type")
)

type PrivateKey struct {
	Type    uint8
	Bytes   []byte
	Decoded interface{}
}

// Zero overwrites the key material so it doesn't persist on the Go heap waiting
// for GC. The scalar's words are overwritten one by one because setting a
// big.Int to 0 only shortens its slice.
func (key *PrivateKey) Zero() {
	if key == nil {
		return
	}
	for i := range key.Bytes {
		key.Bytes[i] = 0
	}
	if ecKey, ok := key.Decoded.(*ecdsa.PrivateKey); ok && ecKey != nil && ecKey.D != nil {
		words := ecKey.D.Bits()
		for i := range words {
			words[i] = 0
		}
		ecKey.D.SetInt64(0)
	}
	key.Decoded = nil
}

type EncryptedKeyJSON struct {
	Type      uint8               `json:"type"`
	PublicKey string              `json:"pubkey"`
	Crypto    keystore.CryptoJSON `json:"crypto"`
}

type Keystore struct {
	scryptN int
	scryptP int
}

func New(scryptN int, scryptP int) *Keystore {
	return &Keystore{
		scryptN: scryptN,
		scryptP: scryptP,
	}
}

func (ks Keystore) ReadKey(wantPubkey validatorpk.PubKey, filename, auth string) (*PrivateKey, error) {
	// Load the key from the keystore and decrypt its contents
	keyjson, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	key, err := DecryptKey(keyjson, auth)
	if err != nil {
		return nil, err
	}
	if err := checkPubkey(key, wantPubkey); err != nil {
		return nil, err
	}
	return key, nil
}

// checkPubkey makes sure we're really operating on the requested key (no swap
// attacks). It clears the key if it is not the requested one.
func checkPubkey(key *PrivateKey, wantPubkey validatorpk.PubKey) error {
	keySecp256k1, ok := key.Decoded.(*ecdsa.PrivateKey)
	if !ok {
		key.Zero()
		return fmt.Errorf("decoded key is not *ecdsa.PrivateKey")
	}
	gotPubkey := crypto.FromECDSAPub(&keySecp256k1.PublicKey)
	if subtle.ConstantTimeCompare(wantPubkey.Raw, gotPubkey) != 1 {
		key.Zero()
		return fmt.Errorf("key content mismatch: file contains a different key than the one requested")
	}
	return nil
}

func (ks Keystore) StoreKey(filename string, pubkey validatorpk.PubKey, key []byte, auth string) error {
	keyjson, err := ks.EncryptKey(pubkey, key, auth)
	if err != nil {
		return err
	}
	// Write into temporary file
	tmpName, err := writeTemporaryKeyFile(filename, keyjson)
	if err != nil {
		return err
	}
	return os.Rename(tmpName, filename)
}

// EncryptKey encrypts a key using the specified scrypt parameters into a json
// blob that can be decrypted later on.
func (ks Keystore) EncryptKey(pubkey validatorpk.PubKey, key []byte, auth string) ([]byte, error) {
	if pubkey.Type != validatorpk.Types.Secp256k1 {
		return nil, ErrNotSupportedType
	}
	cryptoStruct, err := keystore.EncryptDataV3(key, []byte(auth), ks.scryptN, ks.scryptP)
	if err != nil {
		return nil, err
	}
	encryptedKeyJSON := EncryptedKeyJSON{
		Type:      pubkey.Type,
		PublicKey: common.Bytes2Hex(pubkey.Raw),
		Crypto:    cryptoStruct,
	}
	return json.Marshal(encryptedKeyJSON)
}

// DecryptKey decrypts a key from a json blob, returning the private key itself.
func DecryptKey(keyjson []byte, auth string) (*PrivateKey, error) {
	// Parse the json into a simple map to fetch the key version
	m := make(map[string]interface{})
	if err := json.Unmarshal(keyjson, &m); err != nil {
		return nil, err
	}
	var (
		keyBytes []byte
		err      error
	)
	k := new(EncryptedKeyJSON)
	if err := json.Unmarshal(keyjson, k); err != nil {
		return nil, err
	}
	if k.Type != validatorpk.Types.Secp256k1 {
		return nil, ErrNotSupportedType
	}
	keyBytes, err = decryptKey_secp256k1(k, auth)
	// Handle any decryption errors and return the key
	if err != nil {
		return nil, err
	}
	return decodeKey(k.Type, keyBytes)
}

// decodeKey turns decrypted bytes into a key. It always clears keyBytes.
func decodeKey(keyType uint8, keyBytes []byte) (*PrivateKey, error) {
	defer func() {
		for i := range keyBytes {
			keyBytes[i] = 0
		}
	}()
	decoded, err := crypto.ToECDSA(keyBytes)
	if err != nil {
		return nil, err
	}

	keyCopy := make([]byte, len(keyBytes))
	copy(keyCopy, keyBytes)
	return &PrivateKey{
		Type:    keyType,
		Bytes:   keyCopy,
		Decoded: decoded,
	}, nil
}

func decryptKey_secp256k1(keyProtected *EncryptedKeyJSON, auth string) (keyBytes []byte, err error) {
	plainText, err := keystore.DecryptDataV3(keyProtected.Crypto, auth)
	if err != nil {
		return nil, err
	}
	return plainText, err
}
