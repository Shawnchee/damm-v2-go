//go:build integration

package client_test

import (
	"context"
	"testing"
	"time"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/token"
	"github.com/gagliardetto/solana-go/rpc"
	"lukechampine.com/uint128"

	"github.com/MeteoraAg/damm-v2-go/basefee"
	"github.com/MeteoraAg/damm-v2-go/client"
	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/instructions"
	"github.com/MeteoraAg/damm-v2-go/quote"
)

// anchorConstraintRaw is Anchor's ErrorCode::ConstraintRaw, a failed `constraint =`.
const anchorConstraintRaw cp_amm.CpAmmError = 2003

// originalReads checks the original instructions.GetPool, GetPosition, GetPositionsByUser
// and GetUserPositionByPool against the client on the accounts the test created.
func (e *env) originalReads(ctx context.Context, t *testing.T) {
	e.checkOriginalPoolRead(ctx, t, e.pool) // waits for finality
	for _, nft := range []solana.PublicKey{e.creatorNft, e.traderNft} {
		position, _, err := client.PositionAddresses(nft)
		if err != nil {
			t.Fatal(err)
		}
		old, err := instructions.GetPosition(ctx, position, e.v.RPC)
		if err != nil {
			t.Fatal(err)
		}
		p := e.position(ctx, t, nft)
		checkKey(t, "position pool", old.Pool, p.Pool)
		checkKey(t, "position nft mint", old.NftMint, p.NftMint)
		checkBytes(t, "fee A checkpoint", old.FeeAPerTokenCheckpoint, p.FeeAPerTokenCheckpoint)
		checkBytes(t, "fee B checkpoint", old.FeeBPerTokenCheckpoint, p.FeeBPerTokenCheckpoint)
		checkEqual(t, "fee A pending", old.FeeAPending, p.FeeAPending)
		checkEqual(t, "fee B pending", old.FeeBPending, p.FeeBPending)
		checkBig(t, "unlocked liquidity", old.UnlockedLiquidity, p.UnlockedLiquidity)
		checkBig(t, "vested liquidity", old.VestedLiquidity, p.VestedLiquidity)
		checkBig(t, "permanent locked liquidity", old.PermanentLockedLiquidity, p.PermanentLockedLiquidity)
		checkEqual(t, "claimed A", old.Metrics.TotalClaimedAFee, p.Metrics.TotalClaimedAFee)
		checkEqual(t, "claimed B", old.Metrics.TotalClaimedBFee, p.Metrics.TotalClaimedBFee)
	}

	for _, owner := range []solana.PublicKey{e.trader.PublicKey(), e.creator.PublicKey()} {
		old, err := instructions.GetPositionsByUser(ctx, e.v.RPC, owner)
		if err != nil {
			t.Fatal(err)
		}
		got, err := e.c.GetPositionsByUser(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		if len(old) != len(got) {
			t.Fatalf("%s: original found %d positions, client %d", owner, len(old), len(got))
		}
		for i := range got {
			checkKey(t, "position", old[i].Position, got[i].Position)
			checkKey(t, "nft account", old[i].PositionNftAccount, got[i].PositionNftAccount)
			checkKey(t, "nft mint", old[i].PositionState.NftMint, got[i].PositionState.NftMint)
		}
		byPool, err := instructions.GetUserPositionByPool(ctx, e.v.RPC, e.pool, owner)
		if err != nil || len(byPool) != 1 {
			t.Errorf("%s: GetUserPositionByPool found %d, err %v; want 1", owner, len(byPool), err)
		}
	}
}

// checkOriginalPoolRead compares every pool field the original decoder still reads with
// the same meaning against the generated decoder.
func (e *env) checkOriginalPoolRead(ctx context.Context, t *testing.T, pool solana.PublicKey) {
	t.Helper()
	e.waitFinalized(ctx, t)
	old, err := instructions.GetPool(ctx, pool, e.v.RPC)
	if err != nil {
		t.Fatal(err)
	}
	p := e.readPoolAt(ctx, t, pool)
	bf, err := basefee.DecodePool(p.PoolFees.BaseFee.BaseFeeInfo)
	if err != nil {
		t.Fatal(err)
	}
	var cliff uint64
	switch {
	case bf.TimeScheduler != nil:
		cliff = bf.TimeScheduler.CliffFeeNumerator
	case bf.MarketCapScheduler != nil:
		cliff = bf.MarketCapScheduler.CliffFeeNumerator
	}
	checkEqual(t, "cliff fee", old.PoolFees.BaseFee.CliffFeeNumerator, cliff)
	checkEqual(t, "protocol fee percent", uint64(old.PoolFees.ProtocolFeePercent), uint64(p.PoolFees.ProtocolFeePercent))
	checkEqual(t, "referral fee percent", uint64(old.PoolFees.ReferralFeePercent), uint64(p.PoolFees.ReferralFeePercent))

	od, d := old.PoolFees.DynamicFee, p.PoolFees.DynamicFee
	checkEqual(t, "dynamic initialized", uint64(od.Initialized), uint64(d.Initialized))
	checkEqual(t, "max volatility", uint64(od.MaxVolatilityAccumulator), uint64(d.MaxVolatilityAccumulator))
	checkEqual(t, "variable fee control", uint64(od.VariableFeeControl), uint64(d.VariableFeeControl))
	checkEqual(t, "bin step", uint64(od.BinStep), uint64(d.BinStep))
	checkEqual(t, "filter period", uint64(od.FilterPeriod), uint64(d.FilterPeriod))
	checkEqual(t, "decay period", uint64(od.DecayPeriod), uint64(d.DecayPeriod))
	checkEqual(t, "reduction factor", uint64(od.ReductionFactor), uint64(d.ReductionFactor))
	checkEqual(t, "last update", od.LastUpdateTimestamp, d.LastUpdateTimestamp)
	checkBig(t, "bin step u128", od.BinStepU128, d.BinStepU128)
	checkBig(t, "sqrt price reference", od.SqrtPriceReference, d.SqrtPriceReference)
	checkBig(t, "volatility accumulator", od.VolatilityAccumulator, d.VolatilityAccumulator)
	checkBig(t, "volatility reference", od.VolatilityReference, d.VolatilityReference)

	checkKey(t, "token A mint", old.TokenAMint, p.TokenAMint)
	checkKey(t, "token B mint", old.TokenBMint, p.TokenBMint)
	checkKey(t, "token A vault", old.TokenAVault, p.TokenAVault)
	checkKey(t, "token B vault", old.TokenBVault, p.TokenBVault)
	checkKey(t, "whitelisted vault", old.WhitelistedVault, p.WhitelistedVault)
	checkBig(t, "liquidity", old.Liquidity, p.Liquidity)
	checkEqual(t, "protocol A fee", old.ProtocolAFee, p.ProtocolAFee)
	checkEqual(t, "protocol B fee", old.ProtocolBFee, p.ProtocolBFee)
	checkBig(t, "sqrt min price", old.SqrtMinPrice, p.SqrtMinPrice)
	checkBig(t, "sqrt max price", old.SqrtMaxPrice, p.SqrtMaxPrice)
	checkBig(t, "sqrt price", old.SqrtPrice, p.SqrtPrice)
	checkEqual(t, "activation point", old.ActivationPoint, p.ActivationPoint)
	checkEqual(t, "activation type", uint64(old.ActivationType), uint64(p.ActivationType))
	checkEqual(t, "pool status", uint64(old.PoolStatus), uint64(p.PoolStatus))
	checkEqual(t, "token A flag", uint64(old.TokenAFlag), uint64(p.TokenAFlag))
	checkEqual(t, "token B flag", uint64(old.TokenBFlag), uint64(p.TokenBFlag))
	checkEqual(t, "collect fee mode", uint64(old.CollectFeeMode), uint64(p.CollectFeeMode))
	checkEqual(t, "pool type", uint64(old.PoolType), uint64(p.PoolType))
	checkBytes(t, "fee A per liquidity", old.FeeAPerLiquidity, p.FeeAPerLiquidity)
	checkBytes(t, "fee B per liquidity", old.FeeBPerLiquidity, p.FeeBPerLiquidity)
	checkBig(t, "permanent lock liquidity", old.PermanentLockLiquidity, p.PermanentLockLiquidity)
	checkBig(t, "total lp A fee", old.Metrics.TotalLpAFee, p.Metrics.TotalLpAFee)
	checkBig(t, "total lp B fee", old.Metrics.TotalLpBFee, p.Metrics.TotalLpBFee)
	checkEqual(t, "total protocol A fee", old.Metrics.TotalProtocolAFee, p.Metrics.TotalProtocolAFee)
	checkEqual(t, "total protocol B fee", old.Metrics.TotalProtocolBFee, p.Metrics.TotalProtocolBFee)
	checkEqual(t, "total position", old.Metrics.TotalPosition, p.Metrics.TotalPosition)
}

// positionNftAccountOverride moves the creator's position NFT to another wallet's token
// account, which then adds liquidity, claims fees and removes liquidity by passing that
// account as PositionNftAccount.
func (e *env) positionNftAccountOverride(ctx context.Context, t *testing.T) {
	holder := newFunded(t, e.v)
	held := e.ensureATA(t, holder, e.creatorNft, solana.Token2022ProgramID)
	position, derived, err := client.PositionAddresses(e.creatorNft)
	if err != nil {
		t.Fatal(err)
	}
	move := token.NewTransferCheckedInstruction(1, 0, derived, e.creatorNft, held, e.creator.PublicKey(), nil).Build()
	e.send(t, []solana.Instruction{withProgram(t, move, solana.Token2022ProgramID)}, e.creator)
	checkEqual(t, "holder has the nft", e.balance(t, held), 1)
	e.mintTo(t, e.mintA, solana.TokenProgramID, holder.PublicKey(), 1_000_000_000)
	e.wrapSOL(t, holder, 1_000_000_000)

	add := client.AddLiquidityParams{
		Pool: e.pool, PositionNftMint: e.creatorNft, Owner: holder.PublicKey(),
		LiquidityDelta: liquidity(1000), MaxAmountA: 1_000_000_000, MaxAmountB: 1_000_000_000,
	}
	// Without the override the client points at the creator's emptied account.
	ixs, err := e.c.AddLiquidity(ctx, add)
	if err != nil {
		t.Fatal(err)
	}
	e.expectProgramError(t, ixs, anchorConstraintRaw, holder)

	before := e.position(ctx, t, e.creatorNft).UnlockedLiquidity.Hi
	add.PositionNftAccount = &held
	if ixs, err = e.c.AddLiquidity(ctx, add); err != nil {
		t.Fatal(err)
	}
	e.send(t, ixs, holder)
	checkEqual(t, "liquidity after add (>>64)", e.position(ctx, t, e.creatorNft).UnlockedLiquidity.Hi, before+1000)

	e.swap(ctx, t, true, quote.ExactIn, 10_000_000, nil)
	e.swap(ctx, t, false, quote.ExactIn, 10_000_000, nil)
	fee, err := e.c.GetUnclaimFee(ctx, position)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := e.c.ClaimPositionFee(ctx, client.ClaimPositionFeeParams{
		Pool: e.pool, PositionNftMint: e.creatorNft, PositionNftAccount: &held, Owner: holder.PublicKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ataA := ataFor(t, holder.PublicKey(), e.mintA, solana.TokenProgramID)
	ataB := ataFor(t, holder.PublicKey(), solana.WrappedSol, solana.TokenProgramID)
	aBefore, bBefore := e.balance(t, ataA), e.balance(t, ataB)
	e.send(t, []solana.Instruction{claim}, holder)
	checkEqual(t, "fee A received", e.balance(t, ataA)-aBefore, fee.FeeA)
	checkEqual(t, "fee B received", e.balance(t, ataB)-bBefore, fee.FeeB)
	if fee.FeeA == 0 || fee.FeeB == 0 {
		t.Errorf("claimed %+v, want both nonzero", fee)
	}

	remove, err := e.c.RemoveLiquidity(ctx, client.RemoveLiquidityParams{
		Pool: e.pool, PositionNftMint: e.creatorNft, PositionNftAccount: &held, Owner: holder.PublicKey(),
		LiquidityDelta: liquidity(1000),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.send(t, remove, holder)
	checkEqual(t, "liquidity after remove (>>64)", e.position(ctx, t, e.creatorNft).UnlockedLiquidity.Hi, before)
}

// waitFinalized waits until the latest confirmed slot is finalized. The original reads
// pass no commitment, so the node answers at its default, finalized.
func (e *env) waitFinalized(ctx context.Context, t *testing.T) {
	t.Helper()
	target, err := e.v.RPC.GetSlot(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if s, err := e.v.RPC.GetSlot(ctx, rpc.CommitmentFinalized); err == nil && s >= target {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("slot %d not finalized", target)
}

// checkBytes compares two 32-byte fields.
func checkBytes(t *testing.T, what string, got, want [32]uint8) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %x, want %x", what, got, want)
	}
}

// checkBig compares an original-type uint128 with a generated one.
func checkBig(t *testing.T, what string, got uint128.Uint128, want bin.Uint128) {
	t.Helper()
	if g, w := got.Big(), u128(want); g.Cmp(w) != 0 {
		t.Errorf("%s = %s, want %s", what, g, w)
	}
}
