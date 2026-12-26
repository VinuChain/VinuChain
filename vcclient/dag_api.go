package vcclient

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/Fantom-foundation/go-opera/inter"
)

// GetEvent returns VinuChain event by hash or short ID.
func (ec *Client) GetEvent(ctx context.Context, h hash.Event) (e inter.EventI, err error) {
	var raw map[string]interface{}
	err = ec.c.CallContext(ctx, &raw, "dag_getEvent", h.Hex())
	if err != nil {
		return
	} else if len(raw) == 0 {
		err = ethereum.NotFound
		return
	}

	return unmarshalEvent(raw)
}

// unmarshalEvent decodes an event and rejects a zero epoch or sequence.
func unmarshalEvent(raw map[string]interface{}) (inter.EventI, error) {
	e := inter.RPCUnmarshalEvent(raw)
	if e.Epoch() == 0 {
		return nil, errors.New("invalid event from RPC: zero epoch")
	}
	if e.Seq() == 0 {
		return nil, errors.New("invalid event from RPC: zero sequence")
	}
	return e, nil
}

// GetEventPayload returns VinuChain event by hash or short ID.
func (ec *Client) GetEventPayload(ctx context.Context, h hash.Event, inclTx bool) (e inter.EventI, txs []common.Hash, err error) {
	var raw map[string]interface{}
	err = ec.c.CallContext(ctx, &raw, "dag_getEventPayload", h.Hex(), inclTx)
	if err != nil {
		return
	} else if len(raw) == 0 {
		err = ethereum.NotFound
		return
	}

	e, err = unmarshalEvent(raw)
	if err != nil {
		return nil, nil, err
	}

	if inclTx {
		vv, ok := raw["transactions"].([]interface{})
		if !ok {
			return nil, nil, errors.New("unexpected type for transactions field in response")
		}
		txs = make([]common.Hash, len(vv))
		for i, v := range vv {
			s, ok := v.(string)
			if !ok {
				return nil, nil, fmt.Errorf("unexpected type for transaction hash at index %d", i)
			}
			txs[i] = common.HexToHash(s)
		}
	}

	return
}

// GetHeads returns IDs of all the epoch events with no descendants.
// * When epoch is -2 the heads for latest epoch are returned.
// * When epoch is -1 the heads for latest sealed epoch are returned.
func (ec *Client) GetHeads(ctx context.Context, epoch *big.Int) (hash.Events, error) {
	var raw []interface{}
	err := ec.c.CallContext(ctx, &raw, "dag_getHeads", toBlockNumArg(epoch))
	if err != nil {
		return nil, err
	}

	return inter.HexToEventIDs(raw), nil
}

// GetEpochStats returns epoch statistics.
// * When epoch is -2 the statistics for latest epoch is returned.
// * When epoch is -1 the statistics for latest sealed epoch is returned.
func (ec *Client) GetEpochStats(ctx context.Context, epoch *big.Int) (map[string]interface{}, error) {
	var raw map[string]interface{}
	err := ec.c.CallContext(ctx, &raw, "dag_getEpochStats", toBlockNumArg(epoch))
	if err != nil {
		return nil, err
	} else if len(raw) == 0 {
		return nil, ethereum.NotFound
	}

	return raw, nil
}

func toBlockNumArg(number *big.Int) string {
	if number == nil {
		return "latest"
	}
	pending := big.NewInt(-1)
	if number.Cmp(pending) == 0 {
		return "pending"
	}
	return hexutil.EncodeBig(number)
}
