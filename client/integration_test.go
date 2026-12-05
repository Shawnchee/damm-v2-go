//go:build integration

package client_test

import (
	"context"
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	associatedtokenaccount "github.com/gagliardetto/solana-go/programs/associated-token-account"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/programs/token"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/MeteoraAg/damm-v2-go/basefee"
	"github.com/MeteoraAg/damm-v2-go/client"
	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/internal/testvalidator"
	"github.com/MeteoraAg/damm-v2-go/quote"
)

// Test pool: token A is a new SPL mint, token B is wrapped SOL, both priced 1:1 in raw
// units over the full price range, 1% flat fee in both tokens (BothToken).
const (
	cliffFee      = 10_000_000 // 1% of 1e9
	minSqrtPrice  = 4295048016
	initLiquidity = 1_000_000_000 // shifted left 64: about 1e9 raw units of each token
)

var maxSqrtPrice, _ = new(big.Int).SetString("79226673521066979257578248091", 10)

// env is one validator with a pool and positions created through the client.
type env struct {
	v       *testvalidator.Validator
	c       *client.DammClient
	trader  solana.PrivateKey // genesis payer; pays for the pool and trades
	creator solana.PrivateKey // pool creator; holds the first position
	mintA   solana.PublicKey
	pool    solana.PublicKey
	// creatorNft and traderNft are the position NFT mints.
	creatorNft, traderNft solana.PublicKey
}

// TestClient runs every client method against the program on a local validator.
// Steps share one pool and run in order; each needs the ones before it.
func TestClient(t *testing.T) {
	v := testvalidator.Start(t)
	c, err := client.NewDammClient(v.URL)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{v: v, c: c, trader: v.Payer, creator: newFunded(t, v)}
	ctx := context.Background()
	var t22 market

	steps := []struct {
		name string
		run  func(*testing.T)
	}{
		{"CreateCustomPool", func(t *testing.T) { e.createPool(ctx, t) }},
		{"GetPool", func(t *testing.T) { e.getPool(ctx, t) }},
		{"GetPosition", func(t *testing.T) { e.getCreatorPosition(ctx, t) }},
		{"CreatePositionAndAddLiquidityInOneTx", func(t *testing.T) { e.createPositionAndAdd(ctx, t) }},
		{"AddLiquidity", func(t *testing.T) { e.addLiquidity(ctx, t, initLiquidity/4) }},
		{"AddLiquidityRejectsLowMax", func(t *testing.T) { e.addLiquidityLowMax(ctx, t) }},
		{"SwapAToBExactIn", func(t *testing.T) { e.swap(ctx, t, true, quote.ExactIn, 10_000_000, nil) }},
		{"SwapBToAExactIn", func(t *testing.T) { e.swap(ctx, t, false, quote.ExactIn, 10_000_000, nil) }},
		{"SwapAToBPartialFill", func(t *testing.T) { e.swap(ctx, t, true, quote.PartialFill, 5_000_000, nil) }},
		{"SwapBToAExactOut", func(t *testing.T) { e.swap(ctx, t, false, quote.ExactOut, 1_000_000, nil) }},
		{"SwapAToBExactOut", func(t *testing.T) { e.swap(ctx, t, true, quote.ExactOut, 2_000_000, nil) }},
		{"SwapWithReferral", func(t *testing.T) { e.swapWithReferral(ctx, t) }},
		{"GetUnclaimFeeAndClaimPositionFee", func(t *testing.T) { e.claim(ctx, t, e.trader, e.traderNft) }},
		{"ClaimCreatorPositionFee", func(t *testing.T) { e.claimCreator(ctx, t) }},
		{"RemoveLiquidity", func(t *testing.T) { e.removeLiquidity(ctx, t) }},
		{"RemoveLiquidityRejectsHighMin", func(t *testing.T) { e.removeLiquidityHighMin(ctx, t) }},
		{"GetPositionsByUser", func(t *testing.T) { e.getPositionsByUser(ctx, t) }},
		{"GetUserPositionByPool", func(t *testing.T) { e.getUserPositionByPool(ctx, t) }},
		{"OriginalReadsMatchClient", func(t *testing.T) { e.originalReads(ctx, t) }},
		{"PositionNftAccountOverride", func(t *testing.T) { e.positionNftAccountOverride(ctx, t) }},
		// The steps below use a second pool whose token A is a Token-2022 mint.
		{"CreateToken2022Pool", func(t *testing.T) { t22 = e.createToken2022Pool(ctx, t) }},
		{"SwapToken2022AToB", func(t *testing.T) { e.swapOn(ctx, t, t22, true, quote.ExactIn, 10_000_000, nil) }},
		{"SwapToken2022BToA", func(t *testing.T) { e.swapOn(ctx, t, t22, false, quote.ExactOut, 1_000_000, nil) }},
	}
	for _, s := range steps {
		if !t.Run(s.name, s.run) {
			t.Fatalf("%s failed; later steps depend on it", s.name)
		}
	}
}

// liquidity returns n << 64, so test liquidity values are whole numbers in the high word.
func liquidity(n uint64) bin.Uint128 { return bin.Uint128{Hi: n} }

func (e *env) createPool(ctx context.Context, t *testing.T) {
	e.mintA = e.newMint(t, solana.TokenProgramID, 6)
	e.mintTo(t, e.mintA, solana.TokenProgramID, e.trader.PublicKey(), 10_000_000_000)
	e.wrapSOL(t, e.trader, 3_000_000_000)

	nft := solana.NewWallet()
	ixs, err := e.c.CreateCustomPool(ctx, client.CreateCustomPoolParams{
		TokenAMint:      e.mintA,
		TokenBMint:      solana.WrappedSol,
		PositionNftMint: nft.PublicKey(),
		Creator:         e.creator.PublicKey(),
		Payer:           e.trader.PublicKey(),
		BaseFee: basefee.BaseFee{
			Mode:          basefee.TimeSchedulerLinear,
			TimeScheduler: &cp_amm.BorshFeeTimeScheduler{CliffFeeNumerator: cliffFee},
		},
		SqrtMinPrice:   bin.Uint128{Lo: minSqrtPrice},
		SqrtMaxPrice:   toUint128(maxSqrtPrice),
		SqrtPrice:      bin.Uint128{Hi: 1}, // price 1
		Liquidity:      liquidity(initLiquidity),
		ActivationType: 1, // timestamp
		CollectFeeMode: 0, // BothToken
	})
	if err != nil {
		t.Fatal(err)
	}
	aBefore, bBefore := e.traderBalances(t)
	e.send(t, ixs, e.trader, nft.PrivateKey)
	aAfter, bAfter := e.traderBalances(t)

	e.creatorNft = nft.PublicKey()
	if e.pool, err = client.CustomizablePoolAddress(e.mintA, solana.WrappedSol); err != nil {
		t.Fatal(err)
	}
	pool := e.readPool(ctx, t)
	checkEqual(t, "token A paid = vault A", aBefore-aAfter, e.balance(t, pool.TokenAVault))
	checkEqual(t, "token B paid = vault B", bBefore-bAfter, e.balance(t, pool.TokenBVault))
}

func (e *env) getPool(ctx context.Context, t *testing.T) {
	p := e.readPool(ctx, t)
	vaultA, _, _ := cp_amm.FindTokenAVaultPDA(e.mintA, e.pool)
	vaultB, _, _ := cp_amm.FindTokenBVaultPDA(solana.WrappedSol, e.pool)
	checkKey(t, "token A mint", p.TokenAMint, e.mintA)
	checkKey(t, "token B mint", p.TokenBMint, solana.WrappedSol)
	checkKey(t, "token A vault", p.TokenAVault, vaultA)
	checkKey(t, "token B vault", p.TokenBVault, vaultB)
	checkKey(t, "creator", p.Creator, e.creator.PublicKey())
	checkEqual(t, "collect fee mode", uint64(p.CollectFeeMode), 0)
	checkEqual(t, "activation type", uint64(p.ActivationType), 1)
	checkEqual(t, "token A reserve", p.TokenAAmount, e.balance(t, p.TokenAVault))
	checkEqual(t, "token B reserve", p.TokenBAmount, e.balance(t, p.TokenBVault))
	if p.SqrtPrice != (bin.Uint128{Hi: 1}) || p.SqrtMinPrice != (bin.Uint128{Lo: minSqrtPrice}) || p.SqrtMaxPrice != toUint128(maxSqrtPrice) {
		t.Errorf("sqrt prices = %v %v %v", p.SqrtMinPrice, p.SqrtPrice, p.SqrtMaxPrice)
	}
	if p.Liquidity != liquidity(initLiquidity) {
		t.Errorf("liquidity = %v, want %v", p.Liquidity, liquidity(initLiquidity))
	}
	bf, err := basefee.DecodePool(p.PoolFees.BaseFee.BaseFeeInfo)
	if err != nil {
		t.Fatal(err)
	}
	if bf.Mode != basefee.TimeSchedulerLinear || bf.TimeScheduler.CliffFeeNumerator != cliffFee {
		t.Errorf("base fee = %+v %+v", bf, bf.TimeScheduler)
	}
	checkEqual(t, "dynamic fee initialized", uint64(p.PoolFees.DynamicFee.Initialized), 0)
}

func (e *env) getCreatorPosition(ctx context.Context, t *testing.T) {
	position, nftAccount, err := client.PositionAddresses(e.creatorNft)
	if err != nil {
		t.Fatal(err)
	}
	pos, err := e.c.GetPosition(ctx, position)
	if err != nil {
		t.Fatal(err)
	}
	checkKey(t, "pool", pos.Pool, e.pool)
	checkKey(t, "nft mint", pos.NftMint, e.creatorNft)
	if pos.UnlockedLiquidity != liquidity(initLiquidity) {
		t.Errorf("unlocked liquidity = %v, want %v", pos.UnlockedLiquidity, liquidity(initLiquidity))
	}
	checkEqual(t, "creator holds the nft", e.balance(t, nftAccount), 1)
	if _, err := e.c.GetPosition(ctx, e.pool); err == nil {
		t.Error("GetPosition on a pool account succeeded")
	}
}

// createPositionAndAdd sends CreatePosition and AddLiquidity in one transaction.
func (e *env) createPositionAndAdd(ctx context.Context, t *testing.T) {
	nft := solana.NewWallet()
	e.traderNft = nft.PublicKey()
	create, err := e.c.CreatePosition(ctx, client.CreatePositionParams{
		Pool: e.pool, PositionNftMint: nft.PublicKey(), Owner: e.trader.PublicKey(), Payer: e.trader.PublicKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	add, addAmounts := e.addIxs(ctx, t, initLiquidity/2)
	ixs := append(create, add...)
	e.checkAdd(ctx, t, initLiquidity/2, 0, func() { e.send(t, ixs, e.trader, nft.PrivateKey) }, addAmounts)
}

func (e *env) addLiquidity(ctx context.Context, t *testing.T, n uint64) {
	before := e.position(ctx, t, e.traderNft)
	ixs, max := e.addIxs(ctx, t, n)
	e.checkAdd(ctx, t, n, before.UnlockedLiquidity.Hi, func() { e.send(t, ixs, e.trader) }, max)
}

// addIxs returns AddLiquidity instructions for n<<64 liquidity with a generous maximum.
func (e *env) addIxs(ctx context.Context, t *testing.T, n uint64) ([]solana.Instruction, uint64) {
	const max = 2_000_000_000
	ixs, err := e.c.AddLiquidity(ctx, client.AddLiquidityParams{
		Pool: e.pool, PositionNftMint: e.traderNft, Owner: e.trader.PublicKey(),
		LiquidityDelta: liquidity(n), MaxAmountA: max, MaxAmountB: max,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ixs, max
}

// checkAdd runs send and checks the trader paid what the vaults received, within max,
// and that pool and position liquidity grew by n<<64.
func (e *env) checkAdd(ctx context.Context, t *testing.T, n, posBefore uint64, send func(), max uint64) {
	poolBefore := e.readPool(ctx, t)
	aBefore, bBefore := e.traderBalances(t)
	vaBefore, vbBefore := e.balance(t, poolBefore.TokenAVault), e.balance(t, poolBefore.TokenBVault)
	send()
	aAfter, bAfter := e.traderBalances(t)
	pool := e.readPool(ctx, t)
	paidA, paidB := aBefore-aAfter, bBefore-bAfter
	checkEqual(t, "vault A received", e.balance(t, pool.TokenAVault)-vaBefore, paidA)
	checkEqual(t, "vault B received", e.balance(t, pool.TokenBVault)-vbBefore, paidB)
	if paidA == 0 || paidB == 0 || paidA > max || paidB > max {
		t.Errorf("paid %d A, %d B; want both in (0, %d]", paidA, paidB, max)
	}
	checkEqual(t, "pool liquidity grew (>>64)", pool.Liquidity.Hi-poolBefore.Liquidity.Hi, n)
	checkEqual(t, "position liquidity (>>64)", e.position(ctx, t, e.traderNft).UnlockedLiquidity.Hi, posBefore+n)
	t.Logf("added %d<<64 liquidity for %d A, %d B", n, paidA, paidB)
}

func (e *env) addLiquidityLowMax(ctx context.Context, t *testing.T) {
	ixs, err := e.c.AddLiquidity(ctx, client.AddLiquidityParams{
		Pool: e.pool, PositionNftMint: e.traderNft, Owner: e.trader.PublicKey(),
		LiquidityDelta: liquidity(1000), MaxAmountA: 999, MaxAmountB: 999, // costs about 1000 of each
	})
	if err != nil {
		t.Fatal(err)
	}
	e.expectProgramError(t, ixs, cp_amm.ExceededSlippageError, e.trader)
}

// market is a pool whose token B is wrapped SOL, with token A's mint and token program.
// transferFeeA is token A's transfer fee for the quote; nil means none.
type market struct {
	pool, mintA, programA solana.PublicKey
	transferFeeA          *quote.TransferFee
}

// mainMarket is the SPL token pool most steps use.
func (e *env) mainMarket() market {
	return market{pool: e.pool, mintA: e.mintA, programA: solana.TokenProgramID}
}

// Pool settings the swap checks read (state/pool.rs CollectFeeMode).
const (
	collectBothToken   = 0
	collectOnlyB       = 1
	collectCompounding = 2
)

// Activation types (utils/activation_handler.rs).
const (
	activationSlot      = 0
	activationTimestamp = 1
)

// mintedA is how much token A createMarket mints to the trader.
const mintedA = 10_000_000_000

// landed is a checked swap: the quote at the clock the program saw, that clock, and
// whether the clock change since sending moved the quote.
type landed struct {
	quote.QuoteResult
	slot, timestamp uint64
	moved           bool
}

// swap runs swapOn on the main pool.
func (e *env) swap(ctx context.Context, t *testing.T, aToB bool, mode quote.SwapMode, amount uint64, referral *solana.PublicKey) landed {
	return e.swapOn(ctx, t, e.mainMarket(), aToB, mode, amount, referral)
}

// swapOn quotes at the latest clock, swaps with that quote's limit, then quotes the
// pre-swap pool again at the landed transaction's slot and block time, which is what the
// program used, and checks every number on chain against that second quote.
// referral is a token account for the fee token, or nil.
func (e *env) swapOn(ctx context.Context, t *testing.T, m market, aToB bool, mode quote.SwapMode, amount uint64, referral *solana.PublicKey) landed {
	pool := e.readPoolAt(ctx, t, m.pool)
	slot, ts := e.clock(ctx, t)
	sent := e.mustQuote(t, m, pool, aToB, mode, amount, referral != nil, slot, ts)
	limit := sent.MinimumAmountOut
	if mode == quote.ExactOut {
		limit = sent.MaximumAmountIn
	}
	ixs, err := e.c.Swap(ctx, client.SwapParams{
		Pool: m.pool, Owner: e.trader.PublicKey(), AToB: aToB, SwapMode: mode,
		Amount: amount, Limit: limit, RateLimited: sent.RateLimited, ReferralTokenAccount: referral,
	})
	if err != nil {
		t.Fatal(err)
	}

	aBefore, bBefore := e.traderBalancesOn(t, m)
	vaBefore, vbBefore := e.balance(t, pool.TokenAVault), e.balance(t, pool.TokenBVault)
	var refBefore uint64
	if referral != nil {
		refBefore = e.balance(t, *referral)
	}
	sig := e.send(t, ixs, e.trader)
	slot, ts = e.landedClock(ctx, t, sig)
	q := e.mustQuote(t, m, pool, aToB, mode, amount, referral != nil, slot, ts)
	aAfter, bAfter := e.traderBalancesOn(t, m)
	va, vb := e.balance(t, pool.TokenAVault), e.balance(t, pool.TokenBVault)
	t.Logf("%s slot %d time %d: in %d, out %d, fee %d (lp %d, compounding %d, protocol %d, referral %d)",
		sig, slot, ts, q.AmountIn, q.AmountOut, q.TotalFee, q.ClaimingFee, q.CompoundingFee, q.ProtocolFee, q.ReferralFee)
	moved := sent.AmountIn != q.AmountIn || sent.AmountOut != q.AmountOut || sent.TotalFee != q.TotalFee
	if moved {
		t.Logf("clock moved the quote: sent in %d out %d fee %d", sent.AmountIn, sent.AmountOut, sent.TotalFee)
	}

	// state/fee.rs get_fee_mode: B to A in OnlyB and Compounding pools takes the fee from the
	// input; every other swap takes it from the output. The referral fee leaves that vault.
	feeOnInput := !aToB && pool.CollectFeeMode != collectBothToken
	feeOnA := !aToB && pool.CollectFeeMode == collectBothToken
	refIn, refOut := uint64(0), q.ReferralFee
	if feeOnInput {
		refIn, refOut = q.ReferralFee, 0
	}
	// Swap wraps Amount (or Limit for exact-out) of SOL, so the unspent part stays wrapped.
	wrapped := amount
	if mode == quote.ExactOut {
		wrapped = limit
	}
	if aToB {
		checkEqual(t, "A spent", aBefore-aAfter, q.AmountIn)
		checkEqual(t, "B received", bAfter-bBefore, q.AmountOut)
		checkEqual(t, "vault A in", va-vaBefore, q.AmountIn-refIn)
		checkEqual(t, "vault B out", vbBefore-vb, q.AmountOut+refOut)
	} else {
		checkEqual(t, "SOL spent", wrapped-(bAfter-bBefore), q.AmountIn)
		checkEqual(t, "A received", aAfter-aBefore, q.AmountOut)
		checkEqual(t, "vault B in", vb-vbBefore, q.AmountIn-refIn)
		checkEqual(t, "vault A out", vaBefore-va, q.AmountOut+refOut)
	}

	after := e.readPoolAt(ctx, t, m.pool)
	// state/pool.rs apply_swap_result: reserves move by the fee-excluded amounts, and the
	// compounding fee is added back to reserve B.
	resIn, resOut := q.AmountIn, q.AmountOut+q.TotalFee
	if feeOnInput {
		resIn, resOut = q.AmountIn-q.TotalFee, q.AmountOut
	}
	wantA, wantB := pool.TokenAAmount-resOut, pool.TokenBAmount+resIn
	if aToB {
		wantA, wantB = pool.TokenAAmount+resIn, pool.TokenBAmount-resOut
	}
	checkEqual(t, "reserve A", after.TokenAAmount, wantA)
	checkEqual(t, "reserve B", after.TokenBAmount, wantB+q.CompoundingFee)

	lp, protocol := feeDeltas(pool, after, feeOnA)
	checkEqual(t, "lp fee", lp, q.ClaimingFee+q.CompoundingFee)
	checkEqual(t, "protocol fee", protocol, q.ProtocolFee)
	checkEqual(t, "total fee", q.ClaimingFee+q.CompoundingFee+q.ProtocolFee+q.ReferralFee, q.TotalFee)
	if referral != nil {
		checkEqual(t, "referral fee received", e.balance(t, *referral)-refBefore, q.ReferralFee)
	} else {
		checkEqual(t, "referral fee", q.ReferralFee, 0)
	}
	if got := u128(after.SqrtPrice); got.Cmp(q.NextSqrtPrice) != 0 {
		t.Errorf("sqrt price = %s, quote %s", got, q.NextSqrtPrice)
	}
	// The program stamps the dynamic fee with its clock when the price crosses a bin.
	if d := after.PoolFees.DynamicFee; d.LastUpdateTimestamp != pool.PoolFees.DynamicFee.LastUpdateTimestamp {
		checkEqual(t, "dynamic fee timestamp = block time", d.LastUpdateTimestamp, ts)
	}
	return landed{QuoteResult: q, slot: slot, timestamp: ts, moved: moved}
}

// quoteOn quotes a swap on pool, read beforehand, at the given clock.
func (e *env) quoteOn(m market, pool *cp_amm.Pool, aToB bool, mode quote.SwapMode, amount uint64, referral bool, slot, ts uint64) (quote.QuoteResult, error) {
	return e.c.GetQuote(client.GetQuoteParams{
		Pool: pool, AToB: aToB, SwapMode: mode, Amount: amount, HasReferral: referral,
		CurrentSlot: slot, CurrentTimestamp: ts, TokenATransferFee: m.transferFeeA,
	})
}

// mustQuote is quoteOn that fails the test on an error.
func (e *env) mustQuote(t *testing.T, m market, pool *cp_amm.Pool, aToB bool, mode quote.SwapMode, amount uint64, referral bool, slot, ts uint64) quote.QuoteResult {
	t.Helper()
	q, err := e.quoteOn(m, pool, aToB, mode, amount, referral, slot, ts)
	if err != nil {
		t.Fatalf("quote at slot %d time %d: %v", slot, ts, err)
	}
	return q
}

// feeDeltas returns the growth of the pool's LP and protocol fee counters for token A or B.
func feeDeltas(before, after *cp_amm.Pool, onA bool) (lp, protocol uint64) {
	sub := func(a, b bin.Uint128) uint64 { return new(big.Int).Sub(u128(a), u128(b)).Uint64() }
	if onA {
		return sub(after.Metrics.TotalLpAFee, before.Metrics.TotalLpAFee), after.ProtocolAFee - before.ProtocolAFee
	}
	return sub(after.Metrics.TotalLpBFee, before.Metrics.TotalLpBFee), after.ProtocolBFee - before.ProtocolBFee
}

// swapWithReferral sells A for wrapped SOL, sending the referral fee to the creator's wSOL account.
func (e *env) swapWithReferral(ctx context.Context, t *testing.T) {
	ref := e.ensureATA(t, e.creator, solana.WrappedSol, solana.TokenProgramID)
	q := e.swap(ctx, t, true, quote.ExactIn, 10_000_000, &ref)
	if q.ReferralFee == 0 {
		t.Error("referral fee is 0")
	}
}

// claim checks GetUnclaimFee, then that ClaimPositionFee pays exactly that.
func (e *env) claim(ctx context.Context, t *testing.T, owner solana.PrivateKey, nft solana.PublicKey) {
	position, _, err := client.PositionAddresses(nft)
	if err != nil {
		t.Fatal(err)
	}
	fee, err := e.c.GetUnclaimFee(ctx, position)
	if err != nil {
		t.Fatal(err)
	}
	if fee.FeeA == 0 || fee.FeeB == 0 {
		t.Fatalf("unclaimed fee %+v, want both nonzero after swaps both ways", fee)
	}
	ix, err := e.c.ClaimPositionFee(ctx, client.ClaimPositionFeeParams{Pool: e.pool, PositionNftMint: nft, Owner: owner.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	ataA := ataFor(t, owner.PublicKey(), e.mintA, solana.TokenProgramID)
	ataB := ataFor(t, owner.PublicKey(), solana.WrappedSol, solana.TokenProgramID)
	aBefore, bBefore := e.balance(t, ataA), e.balance(t, ataB)
	e.send(t, []solana.Instruction{ix}, owner)
	checkEqual(t, "fee A received", e.balance(t, ataA)-aBefore, fee.FeeA)
	checkEqual(t, "fee B received", e.balance(t, ataB)-bBefore, fee.FeeB)
	left, err := e.c.GetUnclaimFee(ctx, position)
	if err != nil {
		t.Fatal(err)
	}
	if left != (client.UnclaimFee{}) {
		t.Errorf("unclaimed after claim = %+v, want 0", left)
	}
	t.Logf("claimed %d A, %d B", fee.FeeA, fee.FeeB)
}

// claimCreator creates the creator's token accounts, which ClaimPositionFee needs, then claims.
func (e *env) claimCreator(ctx context.Context, t *testing.T) {
	e.ensureATA(t, e.creator, e.mintA, solana.TokenProgramID)
	e.claim(ctx, t, e.creator, e.creatorNft)
}

func (e *env) removeLiquidity(ctx context.Context, t *testing.T) {
	before := e.position(ctx, t, e.traderNft)
	n := before.UnlockedLiquidity.Hi / 2
	poolBefore := e.readPool(ctx, t)
	const min = 1
	ixs, err := e.c.RemoveLiquidity(ctx, client.RemoveLiquidityParams{
		Pool: e.pool, PositionNftMint: e.traderNft, Owner: e.trader.PublicKey(),
		LiquidityDelta: liquidity(n), MinAmountA: min, MinAmountB: min,
	})
	if err != nil {
		t.Fatal(err)
	}
	aBefore, bBefore := e.traderBalances(t)
	vaBefore, vbBefore := e.balance(t, poolBefore.TokenAVault), e.balance(t, poolBefore.TokenBVault)
	e.send(t, ixs, e.trader)
	aAfter, bAfter := e.traderBalances(t)
	pool := e.readPool(ctx, t)
	gotA, gotB := aAfter-aBefore, bAfter-bBefore
	checkEqual(t, "vault A paid", vaBefore-e.balance(t, pool.TokenAVault), gotA)
	checkEqual(t, "vault B paid", vbBefore-e.balance(t, pool.TokenBVault), gotB)
	if gotA < min || gotB < min {
		t.Errorf("received %d A, %d B; want at least %d each", gotA, gotB, min)
	}
	checkEqual(t, "pool liquidity fell (>>64)", poolBefore.Liquidity.Hi-pool.Liquidity.Hi, n)
	checkEqual(t, "position liquidity (>>64)", e.position(ctx, t, e.traderNft).UnlockedLiquidity.Hi, before.UnlockedLiquidity.Hi-n)
	t.Logf("removed %d<<64 liquidity for %d A, %d B", n, gotA, gotB)
}

func (e *env) removeLiquidityHighMin(ctx context.Context, t *testing.T) {
	ixs, err := e.c.RemoveLiquidity(ctx, client.RemoveLiquidityParams{
		Pool: e.pool, PositionNftMint: e.traderNft, Owner: e.trader.PublicKey(),
		LiquidityDelta: liquidity(1), MinAmountA: math.MaxUint64, MinAmountB: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.expectProgramError(t, ixs, cp_amm.ExceededSlippageError, e.trader)
}

func (e *env) getPositionsByUser(ctx context.Context, t *testing.T) {
	// A Token-2022 NFT that is not a position must be skipped.
	other := e.newMint(t, solana.Token2022ProgramID, 0)
	e.mintTo(t, other, solana.Token2022ProgramID, e.trader.PublicKey(), 1)

	for _, c := range []struct {
		name  string
		owner solana.PublicKey
		nft   solana.PublicKey
	}{{"trader", e.trader.PublicKey(), e.traderNft}, {"creator", e.creator.PublicKey(), e.creatorNft}} {
		got, err := e.c.GetPositionsByUser(ctx, c.owner)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Fatalf("%s: %d positions, want 1", c.name, len(got))
		}
		position, nftAccount, _ := client.PositionAddresses(c.nft)
		checkKey(t, c.name+" position", got[0].Position, position)
		checkKey(t, c.name+" nft account", got[0].PositionNftAccount, nftAccount)
		checkKey(t, c.name+" nft mint", got[0].PositionState.NftMint, c.nft)
		checkKey(t, c.name+" pool", got[0].PositionState.Pool, e.pool)
	}
	none, err := e.c.GetPositionsByUser(ctx, solana.NewWallet().PublicKey())
	if err != nil || len(none) != 0 {
		t.Errorf("new wallet: %d positions, err %v; want 0, nil", len(none), err)
	}
}

func (e *env) getUserPositionByPool(ctx context.Context, t *testing.T) {
	got, err := e.c.GetUserPositionByPool(ctx, e.pool, e.trader.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].PositionState.NftMint.Equals(e.traderNft) {
		t.Fatalf("got %+v, want the trader's one position", got)
	}
	other, err := e.c.GetUserPositionByPool(ctx, solana.NewWallet().PublicKey(), e.trader.PublicKey())
	if err != nil || len(other) != 0 {
		t.Errorf("other pool: %d positions, err %v; want 0, nil", len(other), err)
	}
}

// createToken2022Pool creates a pool of a new Token-2022 mint and wrapped SOL, so every
// method must pick Token-2022 for token A.
func (e *env) createToken2022Pool(ctx context.Context, t *testing.T) market {
	m := e.createMarket(ctx, t, poolSetup{
		mintA:    e.newMint(t, solana.Token2022ProgramID, 6),
		programA: solana.Token2022ProgramID,
		baseFee:  flatFee(cliffFee),
	})
	p := e.readPoolAt(ctx, t, m.pool)
	checkEqual(t, "token A flag (1 = Token-2022)", uint64(p.TokenAFlag), 1)
	checkEqual(t, "token A reserve", p.TokenAAmount, e.balance(t, p.TokenAVault))
	return m
}

// poolSetup is the part of a test pool that varies. Zero values mean: a new SPL mint,
// the full price range at price 1, initLiquidity, BothToken, slot activation now.
type poolSetup struct {
	mintA, programA   solana.PublicKey
	baseFee           basefee.BaseFee
	dynamicFee        *cp_amm.DynamicFeeParameters
	collectFeeMode    uint8
	compoundingFeeBps uint16
	activationType    uint8
	activationDelay   uint64 // slots or seconds after the create transaction is built
	sqrtMin, sqrtMax  bin.Uint128
	liquidity         uint64 // shifted left 64
}

// createMarket mints token A to the trader, wraps SOL, and creates a pool of token A and
// wrapped SOL through the client with the trader as creator and payer.
func (e *env) createMarket(ctx context.Context, t *testing.T, s poolSetup) market {
	t.Helper()
	if s.programA.IsZero() {
		s.programA = solana.TokenProgramID
	}
	if s.mintA.IsZero() {
		s.mintA = e.newMint(t, s.programA, 6)
	}
	if s.sqrtMin.Hi == 0 && s.sqrtMin.Lo == 0 {
		s.sqrtMin, s.sqrtMax = bin.Uint128{Lo: minSqrtPrice}, toUint128(maxSqrtPrice)
	}
	if s.liquidity == 0 {
		s.liquidity = initLiquidity
	}
	e.mintTo(t, s.mintA, s.programA, e.trader.PublicKey(), mintedA)
	e.wrapSOL(t, e.trader, 2_000_000_000)
	var activationPoint *uint64
	if s.activationDelay > 0 {
		slot, ts := e.clock(ctx, t)
		point := slot + s.activationDelay
		if s.activationType == activationTimestamp {
			point = ts + s.activationDelay
		}
		activationPoint = &point
	}
	nft := solana.NewWallet()
	ixs, err := e.c.CreateCustomPool(ctx, client.CreateCustomPoolParams{
		TokenAMint: s.mintA, TokenBMint: solana.WrappedSol, PositionNftMint: nft.PublicKey(),
		Creator: e.trader.PublicKey(), Payer: e.trader.PublicKey(),
		BaseFee: s.baseFee, DynamicFee: s.dynamicFee, CompoundingFeeBps: s.compoundingFeeBps,
		SqrtMinPrice: s.sqrtMin, SqrtMaxPrice: s.sqrtMax, SqrtPrice: bin.Uint128{Hi: 1},
		Liquidity: liquidity(s.liquidity), ActivationType: s.activationType,
		CollectFeeMode: s.collectFeeMode, ActivationPoint: activationPoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.send(t, ixs, e.trader, nft.PrivateKey)
	pool, err := client.CustomizablePoolAddress(s.mintA, solana.WrappedSol)
	if err != nil {
		t.Fatal(err)
	}
	m := market{pool: pool, mintA: s.mintA, programA: s.programA}
	if s.programA.Equals(solana.Token2022ProgramID) {
		m.transferFeeA = &quote.TransferFee{} // no transfer fee extension
	}
	return m
}

// flatFee is a time scheduler with no periods: the cliff fee forever.
func flatFee(numerator uint64) basefee.BaseFee {
	return basefee.BaseFee{
		Mode:          basefee.TimeSchedulerLinear,
		TimeScheduler: &cp_amm.BorshFeeTimeScheduler{CliffFeeNumerator: numerator},
	}
}

// --- helpers ---

func (e *env) readPool(ctx context.Context, t *testing.T) *cp_amm.Pool {
	t.Helper()
	return e.readPoolAt(ctx, t, e.pool)
}

func (e *env) readPoolAt(ctx context.Context, t *testing.T, pool solana.PublicKey) *cp_amm.Pool {
	t.Helper()
	p, err := e.c.GetPool(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *env) position(ctx context.Context, t *testing.T, nft solana.PublicKey) *cp_amm.Position {
	t.Helper()
	position, _, err := client.PositionAddresses(nft)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.c.GetPosition(ctx, position)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// traderBalances returns the trader's token A and wrapped SOL balances.
func (e *env) traderBalances(t *testing.T) (uint64, uint64) {
	t.Helper()
	return e.traderBalancesOn(t, e.mainMarket())
}

// traderBalancesOn returns the trader's token A and wrapped SOL balances for a market.
func (e *env) traderBalancesOn(t *testing.T, m market) (uint64, uint64) {
	t.Helper()
	return e.balance(t, ataFor(t, e.trader.PublicKey(), m.mintA, m.programA)),
		e.balance(t, ataFor(t, e.trader.PublicKey(), solana.WrappedSol, solana.TokenProgramID))
}

// landedClock returns a confirmed transaction's slot and block time. The block time is
// the slot's Clock unix_timestamp, so this is the clock the program saw.
func (e *env) landedClock(ctx context.Context, t *testing.T, sig solana.Signature) (uint64, uint64) {
	t.Helper()
	var version uint64
	opts := &rpc.GetTransactionOpts{Commitment: rpc.CommitmentConfirmed, MaxSupportedTransactionVersion: &version}
	// The RPC can lag the confirmation it just reported, so retry briefly.
	for range 25 {
		tx, err := e.v.RPC.GetTransaction(ctx, sig, opts)
		if err == nil && tx.BlockTime != nil {
			return tx.Slot, uint64(*tx.BlockTime)
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("transaction %s: no slot and block time after 5 s", sig)
	return 0, 0
}

// clock returns the latest confirmed slot and its block time.
func (e *env) clock(ctx context.Context, t *testing.T) (uint64, uint64) {
	t.Helper()
	slot, err := e.v.RPC.GetSlot(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		t.Fatal(err)
	}
	bt, err := e.v.RPC.GetBlockTime(ctx, slot)
	if err != nil || bt == nil {
		t.Fatalf("block time of slot %d: %v", slot, err)
	}
	return slot, uint64(*bt)
}

// newMint creates a mint owned by tokenProgram with the trader as mint authority and no freeze authority.
func (e *env) newMint(t *testing.T, tokenProgram solana.PublicKey, decimals uint8) solana.PublicKey {
	t.Helper()
	mint := solana.NewWallet()
	rent, err := e.v.RPC.GetMinimumBalanceForRentExemption(context.Background(), token.MINT_SIZE, rpc.CommitmentConfirmed)
	if err != nil {
		t.Fatal(err)
	}
	create := system.NewCreateAccountInstruction(rent, token.MINT_SIZE, tokenProgram, e.trader.PublicKey(), mint.PublicKey()).Build()
	init := token.NewInitializeMint2InstructionBuilder().
		SetDecimals(decimals).SetMintAuthority(e.trader.PublicKey()).SetMintAccount(mint.PublicKey()).Build()
	e.send(t, []solana.Instruction{create, withProgram(t, init, tokenProgram)}, e.trader, mint.PrivateKey)
	return mint.PublicKey()
}

// mintTo mints amount to owner's associated token account, creating it.
func (e *env) mintTo(t *testing.T, mint, tokenProgram, owner solana.PublicKey, amount uint64) {
	t.Helper()
	ata := ataFor(t, owner, mint, tokenProgram)
	create := associatedtokenaccount.NewCreateIdempotentInstructionBuilder().
		SetPayer(e.trader.PublicKey()).SetWallet(owner).SetMint(mint).SetTokenProgram(tokenProgram).Build()
	mintTo := token.NewMintToInstruction(amount, mint, ata, e.trader.PublicKey(), nil).Build()
	e.send(t, []solana.Instruction{create, withProgram(t, mintTo, tokenProgram)}, e.trader)
}

// withProgram re-targets an SPL Token instruction at tokenProgram; Token-2022 uses the same encoding.
func withProgram(t *testing.T, ix solana.Instruction, tokenProgram solana.PublicKey) solana.Instruction {
	t.Helper()
	data, err := ix.Data()
	if err != nil {
		t.Fatal(err)
	}
	return solana.NewInstruction(tokenProgram, ix.Accounts(), data)
}

// wrapSOL moves lamports into owner's wrapped SOL account, creating it.
func (e *env) wrapSOL(t *testing.T, owner solana.PrivateKey, lamports uint64) {
	t.Helper()
	ata := e.ensureATA(t, owner, solana.WrappedSol, solana.TokenProgramID)
	e.send(t, []solana.Instruction{
		system.NewTransferInstruction(lamports, owner.PublicKey(), ata).Build(),
		token.NewSyncNativeInstruction(ata).Build(),
	}, owner)
}

// ensureATA creates owner's associated token account for mint if missing and returns it.
func (e *env) ensureATA(t *testing.T, owner solana.PrivateKey, mint, tokenProgram solana.PublicKey) solana.PublicKey {
	t.Helper()
	ix := associatedtokenaccount.NewCreateIdempotentInstructionBuilder().
		SetPayer(owner.PublicKey()).SetWallet(owner.PublicKey()).SetMint(mint).SetTokenProgram(tokenProgram).Build()
	e.send(t, []solana.Instruction{ix}, owner)
	return ataFor(t, owner.PublicKey(), mint, tokenProgram)
}

// expectProgramError sends ixs and fails unless the program rejects them with code.
func (e *env) expectProgramError(t *testing.T, ixs []solana.Instruction, code cp_amm.CpAmmError, signers ...solana.PrivateKey) {
	t.Helper()
	_, err := e.v.Send(context.Background(), ixs, signers...)
	want := "0x" + strconv.FormatUint(uint64(code), 16)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want program error %s", err, want)
	}
}

func (e *env) send(t *testing.T, ixs []solana.Instruction, signers ...solana.PrivateKey) solana.Signature {
	t.Helper()
	sig, err := e.v.Send(context.Background(), ixs, signers...)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func ataFor(t *testing.T, owner, mint, tokenProgram solana.PublicKey) solana.PublicKey {
	t.Helper()
	a, _, err := solana.FindAssociatedTokenAddressWithProgram(owner, mint, tokenProgram)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// balance returns a token account's raw amount.
func (e *env) balance(t *testing.T, account solana.PublicKey) uint64 {
	t.Helper()
	res, err := e.v.RPC.GetTokenAccountBalance(context.Background(), account, rpc.CommitmentConfirmed)
	if err != nil {
		t.Fatalf("token balance of %s: %v", account, err)
	}
	n, err := strconv.ParseUint(res.Value.Amount, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// newFunded returns a new keypair holding 2 SOL from the genesis payer.
func newFunded(t *testing.T, v *testvalidator.Validator) solana.PrivateKey {
	t.Helper()
	w := solana.NewWallet()
	ix := system.NewTransferInstruction(2_000_000_000, v.Payer.PublicKey(), w.PublicKey()).Build()
	if _, err := v.Send(context.Background(), []solana.Instruction{ix}, v.Payer); err != nil {
		t.Fatalf("fund %s: %v", w.PublicKey(), err)
	}
	return w.PrivateKey
}

func checkEqual(t *testing.T, what string, got, want uint64) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %d, want %d", what, got, want)
	}
}

func checkKey(t *testing.T, what string, got, want solana.PublicKey) {
	t.Helper()
	if !got.Equals(want) {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

func u128(x bin.Uint128) *big.Int {
	v := new(big.Int).SetUint64(x.Hi)
	return v.Lsh(v, 64).Or(v, new(big.Int).SetUint64(x.Lo))
}

func toUint128(x *big.Int) bin.Uint128 {
	lo := new(big.Int).And(x, new(big.Int).SetUint64(math.MaxUint64))
	return bin.Uint128{Lo: lo.Uint64(), Hi: new(big.Int).Rsh(x, 64).Uint64()}
}
