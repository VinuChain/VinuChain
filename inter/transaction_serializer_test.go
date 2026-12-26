package inter

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/utils/cser"
)

// marshalTxCSER serializes a single transaction to raw CSER bytes.
func marshalTxCSER(t *testing.T, tx *types.Transaction) []byte {
	t.Helper()
	raw, err := cser.MarshalBinaryAdapter(func(w *cser.Writer) error {
		return TransactionMarshalCSER(w, tx)
	})
	require.NoError(t, err)
	return raw
}

// unmarshalTxCSER deserializes a single transaction from raw CSER bytes.
func unmarshalTxCSER(t *testing.T, raw []byte) (*types.Transaction, error) {
	t.Helper()
	var tx *types.Transaction
	err := cser.UnmarshalBinaryAdapter(raw, func(r *cser.Reader) error {
		var innerErr error
		tx, innerErr = TransactionUnmarshalCSER(r)
		return innerErr
	})
	return tx, err
}

// TestTransactionUnmarshalCSER_RoundTrip checks that every supported transaction type
// and a contract creation are the same after encoding and decoding.
func TestTransactionUnmarshalCSER_RoundTrip(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		tx := types.NewTx(&types.LegacyTx{
			Nonce:    42,
			GasPrice: big.NewInt(1e9),
			Gas:      21000,
			To:       &common.Address{0xab},
			Value:    big.NewInt(1e18),
			Data:     []byte{0xde, 0xad},
			V:        big.NewInt(27),
			R:        big.NewInt(1),
			S:        big.NewInt(1),
		})
		roundTripTx(t, tx)
	})

	t.Run("accesslist", func(t *testing.T) {
		tx := types.NewTx(&types.AccessListTx{
			ChainID:  big.NewInt(207),
			Nonce:    1,
			GasPrice: big.NewInt(1e9),
			Gas:      50000,
			To:       &common.Address{0xcd},
			Value:    big.NewInt(0),
			Data:     nil,
			AccessList: types.AccessList{
				{
					Address:     common.Address{0x01},
					StorageKeys: []common.Hash{{0x01}, {0x02}},
				},
			},
			V: big.NewInt(0),
			R: big.NewInt(2),
			S: big.NewInt(3),
		})
		roundTripTx(t, tx)
	})

	t.Run("dynamicfee", func(t *testing.T) {
		tx := types.NewTx(&types.DynamicFeeTx{
			ChainID:   big.NewInt(207),
			Nonce:     5,
			GasTipCap: big.NewInt(1e9),
			GasFeeCap: big.NewInt(2e9),
			Gas:       21000,
			To:        &common.Address{0xef},
			Value:     big.NewInt(500),
			Data:      nil,
			AccessList: types.AccessList{
				{Address: common.Address{0x02}, StorageKeys: nil},
			},
			V: big.NewInt(0),
			R: big.NewInt(4),
			S: big.NewInt(5),
		})
		roundTripTx(t, tx)
	})

	t.Run("setcode", func(t *testing.T) {
		tx := types.NewTx(&types.SetCodeTx{
			ChainID:   big.NewInt(207),
			Nonce:     6,
			GasTipCap: big.NewInt(1e9),
			GasFeeCap: big.NewInt(2e9),
			Gas:       80_000,
			To:        common.Address{0xee},
			Value:     big.NewInt(0),
			Data:      []byte{0x01, 0x02},
			AccessList: types.AccessList{
				{Address: common.Address{0x03}, StorageKeys: []common.Hash{{0x04}}},
			},
			AuthList: []types.SetCodeAuthorization{
				{
					ChainID: big.NewInt(207),
					Address: common.Address{0x05},
					Nonce:   9,
					V:       1,
					R:       big.NewInt(10),
					S:       big.NewInt(11),
				},
			},
			V: big.NewInt(0),
			R: big.NewInt(12),
			S: big.NewInt(13),
		})
		roundTripTx(t, tx)
	})

	t.Run("contract_creation", func(t *testing.T) {
		tx := types.NewTx(&types.LegacyTx{
			Nonce:    0,
			GasPrice: big.NewInt(1e9),
			Gas:      500000,
			To:       nil,
			Value:    big.NewInt(0),
			Data:     []byte{0x60, 0x80},
			V:        big.NewInt(28),
			R:        big.NewInt(6),
			S:        big.NewInt(7),
		})
		roundTripTx(t, tx)
	})

	t.Run("accesslist_multiple_entries", func(t *testing.T) {
		al := make(types.AccessList, 5)
		for i := range al {
			al[i] = types.AccessTuple{
				Address:     common.Address{byte(i + 1)},
				StorageKeys: []common.Hash{{byte(i)}, {byte(i + 1)}},
			}
		}
		tx := types.NewTx(&types.AccessListTx{
			ChainID:    big.NewInt(207),
			Nonce:      2,
			GasPrice:   big.NewInt(1e9),
			Gas:        100000,
			To:         &common.Address{0xff},
			Value:      big.NewInt(0),
			Data:       nil,
			AccessList: al,
			V:          big.NewInt(1),
			R:          big.NewInt(7),
			S:          big.NewInt(8),
		})
		roundTripTx(t, tx)
	})
}

// TestTransactionUnmarshalCSER_AccessListCap checks that the decoder returns
// ErrTooLargeAlloc when the access list length is one over the cap.
func TestTransactionUnmarshalCSER_AccessListCap(t *testing.T) {
	raw, err := cser.MarshalBinaryAdapter(func(w *cser.Writer) error {
		w.BitsW.Write(6, 0) // not a legacy tx
		w.U8(types.AccessListTxType)
		w.U64(0)                       // nonce
		w.U64(21000)                   // gas limit
		w.BigInt(big.NewInt(1))        // gas price
		w.BigInt(big.NewInt(0))        // amount
		w.Bool(false)                  // no recipient
		w.SliceBytes(nil)              // data
		w.BigInt(big.NewInt(1))        // v
		w.FixedBytes(make([]byte, 64)) // r and s
		w.BigInt(big.NewInt(207))      // chain ID
		w.U32(ProtocolMaxMsgSize/accessListEntrySize + 1)
		return nil
	})
	require.NoError(t, err)

	_, err = unmarshalTxCSER(t, raw)
	require.ErrorIs(t, err, cser.ErrTooLargeAlloc)
}

// TestTransactionUnmarshalCSER_UnknownType verifies that an unknown tx type
// returns ErrUnknownTxType rather than panicking.
func TestTransactionUnmarshalCSER_UnknownType(t *testing.T) {
	// Construct a CSER-encoded byte sequence that looks like a non-legacy tx
	// with an unsupported type byte (0x05).
	raw, err := cser.MarshalBinaryAdapter(func(w *cser.Writer) error {
		// Write the 6-bit zero marker that indicates a non-legacy tx.
		w.BitsW.Write(6, 0)
		// Write an unsupported tx type (not 0x01 AccessList or 0x02 DynamicFee).
		w.U8(0x05)
		// Write minimum plausible fields to avoid data-exhaustion panic before
		// the type check: nonce, gasLimit, gasPrice bigint.
		w.U64(0)
		w.U64(21000)
		w.SliceBytes([]byte{1}) // gasPrice = 1
		w.SliceBytes([]byte{})  // value = 0
		w.Bool(false)           // no To
		w.SliceBytes([]byte{})  // data = empty
		w.SliceBytes([]byte{1}) // v = 1
		// R and S as 32-byte fixed (zero sig)
		var sig [64]byte
		w.FixedBytes(sig[:])
		return nil
	})
	require.NoError(t, err)

	_, err = unmarshalTxCSER(t, raw)
	require.ErrorIs(t, err, ErrUnknownTxType)
}

func TestTransactionUnmarshalCSER_RejectsOverUint256SetCodeAuthScalar(t *testing.T) {
	tooBig := new(big.Int).Lsh(big.NewInt(1), 256)
	tx := types.NewTx(&types.SetCodeTx{
		ChainID:   big.NewInt(207),
		GasTipCap: big.NewInt(1),
		GasFeeCap: big.NewInt(1),
		Gas:       80_000,
		To:        common.Address{0xee},
		Value:     big.NewInt(0),
		AuthList: []types.SetCodeAuthorization{
			{
				ChainID: tooBig,
				Address: common.Address{0x05},
				R:       big.NewInt(10),
				S:       big.NewInt(11),
			},
		},
		V: big.NewInt(0),
		R: big.NewInt(12),
		S: big.NewInt(13),
	})

	_, err := unmarshalTxCSER(t, marshalTxCSER(t, tx))
	require.ErrorIs(t, err, types.ErrAuthorizationValueOverflow)
}

func roundTripTx(t *testing.T, tx *types.Transaction) {
	t.Helper()
	raw := marshalTxCSER(t, tx)
	got, err := unmarshalTxCSER(t, raw)
	require.NoError(t, err)
	require.Equal(t, tx.Hash(), got.Hash(), "hash mismatch")
	require.Equal(t, tx.Type(), got.Type(), "type mismatch")
	require.Equal(t, tx.Nonce(), got.Nonce(), "nonce mismatch")
	require.Equal(t, tx.Gas(), got.Gas(), "gas mismatch")
	require.Equal(t, tx.Value().String(), got.Value().String(), "value mismatch")
	require.Equal(t, len(tx.AccessList()), len(got.AccessList()), "access list length mismatch")
	require.Equal(t, len(tx.SetCodeAuthorizations()), len(got.SetCodeAuthorizations()), "authorization list length mismatch")
	for i, want := range tx.SetCodeAuthorizations() {
		have := got.SetCodeAuthorizations()[i]
		require.Equal(t, want.ChainID.String(), have.ChainID.String(), "authorization %d chain ID mismatch", i)
		require.Equal(t, want.Address, have.Address, "authorization %d address mismatch", i)
		require.Equal(t, want.Nonce, have.Nonce, "authorization %d nonce mismatch", i)
		require.Equal(t, want.V, have.V, "authorization %d y-parity mismatch", i)
		require.Equal(t, want.R.String(), have.R.String(), "authorization %d r mismatch", i)
		require.Equal(t, want.S.String(), have.S.String(), "authorization %d s mismatch", i)
	}
}
