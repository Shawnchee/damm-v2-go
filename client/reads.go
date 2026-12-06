package client

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"slices"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// UserPosition is a position whose NFT a user holds.
type UserPosition struct {
	// PositionNftAccount is the token account holding the position NFT.
	PositionNftAccount solana.PublicKey
	// Position is the position account's address.
	Position solana.PublicKey
	// PositionState is the decoded position account.
	PositionState *cp_amm.Position
}

// GetPositionsByUser returns every position whose NFT user holds, largest total liquidity
// first. It lists user's Token-2022 accounts holding exactly one token, derives the
// position for each mint, and reads those positions; mints with no DAMM-owned position are skipped.
func (c *DammClient) GetPositionsByUser(ctx context.Context, user solana.PublicKey) ([]UserPosition, error) {
	res, err := c.rpc.GetTokenAccountsByOwner(ctx, user,
		&rpc.GetTokenAccountsConfig{ProgramId: &solana.Token2022ProgramID},
		&rpc.GetTokenAccountsOpts{Commitment: commitment, Encoding: solana.EncodingBase64})
	if err != nil {
		return nil, fmt.Errorf("damm client: token accounts of %s: %w", user, err)
	}
	var found []UserPosition
	var addresses []solana.PublicKey
	for _, ta := range res.Value {
		mint, amount, ok := tokenAccountMintAmount(ta.Account.Data.GetBinary())
		if !ok || amount != 1 {
			continue
		}
		position, _, err := cp_amm.FindPositionPDA(mint)
		if err != nil {
			return nil, fmt.Errorf("damm client: derive position: %w", err)
		}
		found = append(found, UserPosition{PositionNftAccount: ta.Pubkey, Position: position})
		addresses = append(addresses, position)
	}

	out := make([]UserPosition, 0, len(found))
	// getMultipleAccounts takes at most 100 addresses per call.
	for start := 0; start < len(addresses); start += 100 {
		chunk := addresses[start:min(start+100, len(addresses))]
		accs, err := c.rpc.GetMultipleAccountsWithOpts(ctx, chunk, &rpc.GetMultipleAccountsOpts{Commitment: commitment})
		if err != nil {
			return nil, fmt.Errorf("damm client: read positions: %w", err)
		}
		if len(accs.Value) != len(chunk) {
			return nil, fmt.Errorf("damm client: read positions: got %d accounts for %d addresses", len(accs.Value), len(chunk))
		}
		got, err := decodePositions(found[start:start+len(chunk)], accs.Value)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	slices.SortStableFunc(out, func(a, b UserPosition) int {
		return totalLiquidity(b.PositionState).Cmp(totalLiquidity(a.PositionState))
	})
	return out, nil
}

// decodePositions decodes accs[i] into found[i]. An address with no account, or one the
// program does not own, is not a position (anyone can fund a PDA address), so it is skipped.
func decodePositions(found []UserPosition, accs []*rpc.Account) ([]UserPosition, error) {
	var out []UserPosition
	for i, acc := range accs {
		if acc == nil || !acc.Owner.Equals(cp_amm.ProgramID) {
			continue
		}
		up := found[i]
		up.PositionState = new(cp_amm.Position)
		if err := decodeOwned(acc, up.PositionState); err != nil {
			return nil, fmt.Errorf("damm client: position %s: %w", up.Position, err)
		}
		out = append(out, up)
	}
	return out, nil
}

// GetUserPositionByPool returns the positions in pool whose NFT user holds, as GetPositionsByUser does.
func (c *DammClient) GetUserPositionByPool(ctx context.Context, pool, user solana.PublicKey) ([]UserPosition, error) {
	all, err := c.GetPositionsByUser(ctx, user)
	if err != nil {
		return nil, err
	}
	out := make([]UserPosition, 0, len(all))
	for _, p := range all {
		if p.PositionState.Pool.Equals(pool) {
			out = append(out, p)
		}
	}
	return out, nil
}

// UnclaimFee is a position's claimable fees, in token units.
type UnclaimFee struct {
	FeeA uint64
	FeeB uint64
}

// GetUnclaimFee returns the fees ClaimPositionFee would pay a position now. It reads the
// position and its pool.
func (c *DammClient) GetUnclaimFee(ctx context.Context, position solana.PublicKey) (UnclaimFee, error) {
	pos, err := c.GetPosition(ctx, position)
	if err != nil {
		return UnclaimFee{}, err
	}
	pool, err := c.GetPool(ctx, pos.Pool)
	if err != nil {
		return UnclaimFee{}, err
	}
	return unclaimedFee(pool, pos)
}

var (
	two128 = new(big.Int).Lsh(big.NewInt(1), 128)
	two256 = new(big.Int).Lsh(big.NewInt(1), 256)
)

// unclaimedFee ports Position::update_fee (state/position.rs): pending fee plus
// liquidity * (pool fee per liquidity - checkpoint) >> 128, each capped at u64 max.
func unclaimedFee(pool *cp_amm.Pool, pos *cp_amm.Position) (UnclaimFee, error) {
	liq := totalLiquidity(pos)
	if liq.Cmp(two128) >= 0 {
		return UnclaimFee{}, fmt.Errorf("damm client: position liquidity overflows u128")
	}
	if liq.Sign() == 0 {
		return UnclaimFee{FeeA: pos.FeeAPending, FeeB: pos.FeeBPending}, nil
	}
	return UnclaimFee{
		FeeA: saturatingAdd(pos.FeeAPending, newFee(liq, pool.FeeAPerLiquidity, pos.FeeAPerTokenCheckpoint)),
		FeeB: saturatingAdd(pos.FeeBPending, newFee(liq, pool.FeeBPerLiquidity, pos.FeeBPerTokenCheckpoint)),
	}, nil
}

// newFee is calculate_position_fee_or_reward on a wrapping U256 difference.
func newFee(liq *big.Int, stored, checkpoint [32]uint8) uint64 {
	d := new(big.Int).Sub(leU256(stored), leU256(checkpoint))
	d.Mod(d, two256)
	f := d.Mul(d, liq)
	f.Rsh(f, 128)
	if !f.IsUint64() {
		return math.MaxUint64
	}
	return f.Uint64()
}

// leU256 reads a little-endian 256-bit unsigned integer.
func leU256(b [32]uint8) *big.Int {
	be := make([]byte, 32)
	for i := range b {
		be[31-i] = b[i]
	}
	return new(big.Int).SetBytes(be)
}

func saturatingAdd(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

// totalLiquidity is unlocked + vested + permanently locked liquidity.
func totalLiquidity(p *cp_amm.Position) *big.Int {
	t := u128(p.UnlockedLiquidity)
	t.Add(t, u128(p.VestedLiquidity))
	return t.Add(t, u128(p.PermanentLockedLiquidity))
}

func u128(x bin.Uint128) *big.Int {
	v := new(big.Int).SetUint64(x.Hi)
	v.Lsh(v, 64)
	return v.Or(v, new(big.Int).SetUint64(x.Lo))
}

// tokenAccountMintAmount reads the mint and amount of a token account (same offsets in SPL Token and Token-2022).
func tokenAccountMintAmount(data []byte) (solana.PublicKey, uint64, bool) {
	if len(data) < 72 {
		return solana.PublicKey{}, 0, false
	}
	return solana.PublicKeyFromBytes(data[0:32]), binary.LittleEndian.Uint64(data[64:72]), true
}
