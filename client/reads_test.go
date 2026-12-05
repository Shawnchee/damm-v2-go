package client

import (
	"math"
	"math/big"
	"testing"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// TestUnclaimedFee checks the port of Position::update_fee on hand-computed values.
func TestUnclaimedFee(t *testing.T) {
	le := func(x *big.Int) (out [32]uint8) {
		b := x.FillBytes(make([]byte, 32))
		for i := range b {
			out[i] = b[31-i]
		}
		return out
	}
	shl := func(v int64, n uint) *big.Int { return new(big.Int).Lsh(big.NewInt(v), n) }

	// Liquidity 3<<64 split over three buckets; fee per liquidity grew by 5<<64 (A) and 7<<64 (B).
	pos := &cp_amm.Position{
		UnlockedLiquidity:        bin.Uint128{Hi: 1},
		VestedLiquidity:          bin.Uint128{Hi: 1},
		PermanentLockedLiquidity: bin.Uint128{Hi: 1},
		FeeAPending:              10,
		FeeBPending:              20,
		FeeAPerTokenCheckpoint:   le(shl(1, 64)),
		FeeBPerTokenCheckpoint:   le(big.NewInt(0)),
	}
	pool := &cp_amm.Pool{FeeAPerLiquidity: le(shl(6, 64)), FeeBPerLiquidity: le(shl(7, 64))}
	got, err := unclaimedFee(pool, pos)
	if err != nil {
		t.Fatal(err)
	}
	// (3<<64)*(5<<64)>>128 = 15; (3<<64)*(7<<64)>>128 = 21.
	if got != (UnclaimFee{FeeA: 25, FeeB: 41}) {
		t.Fatalf("got %+v, want {25 41}", got)
	}

	// Pool counter below the checkpoint wraps mod 2^256, as U256::wrapping_sub does.
	pos = &cp_amm.Position{UnlockedLiquidity: bin.Uint128{Hi: 1}, FeeAPerTokenCheckpoint: le(big.NewInt(1))}
	pool = &cp_amm.Pool{}
	got, err = unclaimedFee(pool, pos)
	if err != nil {
		t.Fatal(err)
	}
	if got.FeeA != math.MaxUint64 || got.FeeB != 0 {
		t.Fatalf("wrapped: got %+v, want FeeA saturated, FeeB 0", got)
	}

	// No liquidity: only the stored pending fees.
	pos = &cp_amm.Position{FeeAPending: 4, FeeBPending: 5, FeeAPerTokenCheckpoint: le(big.NewInt(1))}
	if got, _ := unclaimedFee(&cp_amm.Pool{}, pos); got != (UnclaimFee{4, 5}) {
		t.Fatalf("no liquidity: got %+v", got)
	}
}

// TestDecodePositionsSkipsForeignAccounts: anyone can fund a position PDA address, so an
// account the program does not own is skipped, not an error.
func TestDecodePositionsSkipsForeignAccounts(t *testing.T) {
	data, err := bin.MarshalBorsh(&cp_amm.Position{NftMint: key(1)})
	if err != nil {
		t.Fatal(err)
	}
	found := []UserPosition{{Position: key(1)}, {Position: key(2)}, {Position: key(3)}}
	accs := []*rpc.Account{
		{Owner: cp_amm.ProgramID, Data: rpc.DataBytesOrJSONFromBytes(data)},
		{Owner: solana.SystemProgramID},
		nil,
	}
	got, err := decodePositions(found, accs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Position.Equals(key(1)) || !got[0].PositionState.NftMint.Equals(key(1)) {
		t.Fatalf("got %+v, want only the DAMM-owned position", got)
	}
	accs[1] = &rpc.Account{Owner: cp_amm.ProgramID, Data: rpc.DataBytesOrJSONFromBytes([]byte{1, 2, 3})}
	if _, err := decodePositions(found, accs); err == nil {
		t.Error("undecodable DAMM-owned account did not fail")
	}
}
