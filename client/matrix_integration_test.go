//go:build integration

package client_test

import (
	"context"
	"encoding/binary"
	"errors"
	"math/big"
	"testing"
	"time"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/programs/token"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/MeteoraAg/damm-v2-go/basefee"
	"github.com/MeteoraAg/damm-v2-go/client"
	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/internal/testvalidator"
	"github.com/MeteoraAg/damm-v2-go/quote"
)

// TestSwapMatrix checks swap == quote on chain for each fee setup a new pool can have:
// OnlyB and Compounding fee collection, the four base fee schedulers at several points,
// the dynamic fee, a partial fill clipped by the price range, and a transfer-fee mint.
// Each setup has its own pool, so a failure does not stop the others.
//
// Fee settings, periods, price ranges and swap amounts are ours unless a source is named;
// each passes the program's validate at 0.2.5.
func TestSwapMatrix(t *testing.T) {
	v := testvalidator.Start(t)
	c, err := client.NewDammClient(v.URL)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{v: v, c: c, trader: v.Payer}
	ctx := context.Background()
	for _, s := range []struct {
		name string
		run  func(context.Context, *testing.T)
	}{
		{"BothToken", func(ctx context.Context, t *testing.T) { e.collectModeSwaps(ctx, t, collectBothToken, 0) }},
		{"OnlyB", func(ctx context.Context, t *testing.T) { e.collectModeSwaps(ctx, t, collectOnlyB, 0) }},
		{"Compounding", func(ctx context.Context, t *testing.T) { e.collectModeSwaps(ctx, t, collectCompounding, 5000) }},
		{"LandedClockSlot", func(ctx context.Context, t *testing.T) { e.landedClockMatters(ctx, t, activationSlot) }},
		{"LandedClockTimestamp", func(ctx context.Context, t *testing.T) { e.landedClockMatters(ctx, t, activationTimestamp) }},
		{"TimeSchedulerLinear", e.timeSchedulerLinear},
		{"TimeSchedulerExponential", e.timeSchedulerExponential},
		{"MarketCapSchedulerLinear", e.marketCapSchedulerLinear},
		{"MarketCapSchedulerExponential", e.marketCapSchedulerExponential},
		{"DynamicFee", e.dynamicFee},
		{"PartialFillClipsAtPriceRange", func(ctx context.Context, t *testing.T) { e.narrowRange(ctx, t, collectBothToken) }},
		{"PartialFillClipsWithFeeOnInput", func(ctx context.Context, t *testing.T) { e.narrowRange(ctx, t, collectOnlyB) }},
		{"TransferFeeMintIsUnsupported", e.transferFeeMint},
	} {
		t.Run(s.name, func(t *testing.T) { s.run(ctx, t) })
	}
}

// collectModeSwaps runs every swap mode both ways, then a referral swap both ways, on a
// 1% flat-fee pool with the given collect fee mode. Outside BothToken all fees land in token B.
func (e *env) collectModeSwaps(ctx context.Context, t *testing.T, mode uint8, compoundingBps uint16) {
	m := e.createMarket(ctx, t, poolSetup{baseFee: flatFee(cliffFee), collectFeeMode: mode, compoundingFeeBps: compoundingBps})
	p := e.readPoolAt(ctx, t, m.pool)
	checkEqual(t, "collect fee mode", uint64(p.CollectFeeMode), uint64(mode))
	checkEqual(t, "compounding fee bps", uint64(p.PoolFees.CompoundingFeeBps), uint64(compoundingBps))

	var compounding uint64
	for _, aToB := range []bool{true, false} {
		for _, s := range []struct {
			mode   quote.SwapMode
			amount uint64
		}{{quote.ExactIn, 10_000_000}, {quote.PartialFill, 5_000_000}, {quote.ExactOut, 2_000_000}} {
			compounding += e.swapOn(ctx, t, m, aToB, s.mode, s.amount, nil).CompoundingFee
		}
	}
	// The referral fee is paid in the fee token: token A only for BothToken B to A.
	referrer := newFunded(t, e.v)
	refB := e.ensureATA(t, referrer, solana.WrappedSol, solana.TokenProgramID)
	refA := e.ensureATA(t, referrer, m.mintA, m.programA)
	for _, aToB := range []bool{true, false} {
		ref := refB
		if mode == collectBothToken && !aToB {
			ref = refA
		}
		if q := e.swapOn(ctx, t, m, aToB, quote.ExactIn, 10_000_000, &ref); q.ReferralFee == 0 {
			t.Errorf("aToB=%v: referral fee is 0", aToB)
		}
	}
	if mode == collectBothToken {
		return
	}

	after := e.readPoolAt(ctx, t, m.pool)
	if after.ProtocolAFee != 0 || after.Metrics.TotalLpAFee != (bin.Uint128{}) {
		t.Errorf("token A fees: protocol %d, lp %v; want 0", after.ProtocolAFee, after.Metrics.TotalLpAFee)
	}
	if (mode == collectCompounding) != (compounding > 0) {
		t.Errorf("compounding fee total %d in mode %d", compounding, mode)
	}
}

// landedClockMatters uses a linear time scheduler whose fee drops every slot or second,
// so the clock usually moves between the first quote and landing. A test that compared
// the chain with the first quote would fail here.
func (e *env) landedClockMatters(ctx context.Context, t *testing.T, activationType uint8) {
	m := e.createMarket(ctx, t, poolSetup{
		baseFee: basefee.BaseFee{Mode: basefee.TimeSchedulerLinear, TimeScheduler: &cp_amm.BorshFeeTimeScheduler{
			CliffFeeNumerator: schedulerCliff, NumberOfPeriod: 150, PeriodFrequency: 1,
			ReductionFactor: 500_000, BaseFeeMode: uint8(basefee.TimeSchedulerLinear),
		}},
		activationType: activationType,
	})
	moved := 0
	for i := range 5 {
		if e.swapOn(ctx, t, m, i%2 == 0, quote.ExactIn, 10_000_000, nil).moved {
			moved++
		}
	}
	t.Logf("%d of 5 quotes moved between sending and landing", moved)
	// Slots tick every 400 ms, so a swap always lands a slot or more later. Seconds may not tick.
	if activationType == activationSlot && moved == 0 {
		t.Error("no quote moved; the landed clock was not tested")
	}
}

// Time scheduler test settings (ours, within base_fee/fee_time_scheduler.rs validate):
// 10% cliff, 3 periods, ending at 1% (linear) or 3.43% (exponential).
const (
	schedulerCliff   = 100_000_000
	schedulerPeriods = 3
)

// timeSchedulerLinear checks a slot-activated linear time scheduler before activation,
// in period 0, mid-schedule and after the last period.
func (e *env) timeSchedulerLinear(ctx context.Context, t *testing.T) {
	const freq = 20 // slots
	m := e.createMarket(ctx, t, poolSetup{
		baseFee: basefee.BaseFee{Mode: basefee.TimeSchedulerLinear, TimeScheduler: &cp_amm.BorshFeeTimeScheduler{
			CliffFeeNumerator: schedulerCliff, NumberOfPeriod: schedulerPeriods, PeriodFrequency: freq,
			ReductionFactor: 30_000_000, BaseFeeMode: uint8(basefee.TimeSchedulerLinear),
		}},
		activationType: activationSlot, activationDelay: 40,
	})
	act := e.readPoolAt(ctx, t, m.pool).ActivationPoint
	e.expectSwapRejected(ctx, t, m, quote.ErrPoolDisabled, cp_amm.PoolDisabledError)
	e.scheduleSwaps(ctx, t, m, activationSlot, act, freq, []quote.SwapMode{quote.ExactIn, quote.ExactOut, quote.PartialFill})
}

// timeSchedulerExponential checks a timestamp-activated exponential time scheduler in
// period 0, mid-schedule and after the last period.
func (e *env) timeSchedulerExponential(ctx context.Context, t *testing.T) {
	const freq = 6 // seconds
	m := e.createMarket(ctx, t, poolSetup{
		baseFee: basefee.BaseFee{Mode: basefee.TimeSchedulerExponential, TimeScheduler: &cp_amm.BorshFeeTimeScheduler{
			CliffFeeNumerator: schedulerCliff, NumberOfPeriod: schedulerPeriods, PeriodFrequency: freq,
			ReductionFactor: 3000, BaseFeeMode: uint8(basefee.TimeSchedulerExponential), // 30% less each period
		}},
		activationType: activationTimestamp, activationDelay: 10,
	})
	act := e.readPoolAt(ctx, t, m.pool).ActivationPoint
	e.scheduleSwaps(ctx, t, m, activationTimestamp, act, freq, []quote.SwapMode{quote.PartialFill, quote.ExactIn, quote.ExactOut})
}

// scheduleSwaps swaps at the start of period 0, of period 1, and after the schedule ends,
// alternating direction, and checks each landed in that window and paid a lower fee rate.
func (e *env) scheduleSwaps(ctx context.Context, t *testing.T, m market, activationType uint8, act, freq uint64, modes []quote.SwapMode) {
	windows := []struct {
		name     string
		from     uint64
		min, max uint64 // allowed periods
	}{
		{"period 0", act, 0, 0},
		{"mid-schedule", act + freq, 1, schedulerPeriods - 1},
		{"after the end", act + schedulerPeriods*freq + 1, schedulerPeriods, ^uint64(0)},
	}
	prevRate := 2.0
	for i, w := range windows {
		e.waitUntil(ctx, t, activationType, w.from)
		aToB := i%2 == 0
		amount := uint64(10_000_000)
		if modes[i] == quote.ExactOut {
			amount = 2_000_000
		}
		l := e.swapOn(ctx, t, m, aToB, modes[i], amount, nil)
		point := l.slot
		if activationType == activationTimestamp {
			point = l.timestamp
		}
		if period := (point - act) / freq; period < w.min || period > w.max {
			t.Fatalf("%s: swap landed in period %d, want %d..%d; the validator was too slow", w.name, period, w.min, w.max)
		}
		rate := outputFeeRate(l.QuoteResult)
		t.Logf("%s: point %d, fee rate %.4f", w.name, point, rate)
		if rate >= prevRate {
			t.Errorf("%s: fee rate %.4f, want below %.4f", w.name, rate, prevRate)
		}
		prevRate = rate
	}
}

// Market cap scheduler test settings (ours, within base_fee/fee_market_cap_scheduler.rs
// validate): 5% cliff, one period per 1% rise in sqrt price, 4 periods.
const (
	marketCapCliff   = 50_000_000
	marketCapPeriods = 4
	marketCapStepBps = 100
)

// marketCapSchedulerLinear checks a linear market cap scheduler at the starting price,
// mid-schedule, past the last period, and back below the starting price.
func (e *env) marketCapSchedulerLinear(ctx context.Context, t *testing.T) {
	m := e.createMarket(ctx, t, poolSetup{
		baseFee: basefee.BaseFee{Mode: basefee.MarketCapSchedulerLinear, MarketCapScheduler: &cp_amm.BorshFeeMarketCapScheduler{
			CliffFeeNumerator: marketCapCliff, NumberOfPeriod: marketCapPeriods, SqrtPriceStepBps: marketCapStepBps,
			SchedulerExpirationDuration: 3600, ReductionFactor: 10_000_000, BaseFeeMode: uint8(basefee.MarketCapSchedulerLinear),
		}},
		activationType: activationTimestamp,
	})
	// B to A raises the price, so each swap starts a period or more further on.
	steps := []struct {
		aToB       bool
		mode       quote.SwapMode
		amount     uint64
		minPeriod  uint64
		maxPeriod  uint64
		periodName string
	}{
		{false, quote.ExactIn, 20_000_000, 0, 0, "start"},
		{false, quote.ExactOut, 10_000_000, 1, marketCapPeriods - 1, "mid"},
		{false, quote.PartialFill, 60_000_000, 1, marketCapPeriods - 1, "mid"},
		{true, quote.ExactIn, 200_000_000, marketCapPeriods, marketCapPeriods, "past the end"},
		{true, quote.ExactIn, 10_000_000, 0, 0, "below start"},
	}
	var rates []float64
	for _, s := range steps {
		p := marketCapPeriod(e.readPoolAt(ctx, t, m.pool))
		if p < s.minPeriod || p > s.maxPeriod {
			t.Fatalf("%s: period %d before the swap, want %d..%d", s.periodName, p, s.minPeriod, s.maxPeriod)
		}
		l := e.swapOn(ctx, t, m, s.aToB, s.mode, s.amount, nil)
		rates = append(rates, outputFeeRate(l.QuoteResult))
		t.Logf("%s: period %d, fee rate %.4f", s.periodName, p, rates[len(rates)-1])
	}
	if !(rates[0] > rates[1] && rates[1] > rates[2] && rates[2] > rates[3] && rates[4] > rates[3]) {
		t.Errorf("fee rates %.4f: want falling as the price rises, then back up below the start", rates)
	}
}

// marketCapSchedulerExponential checks an exponential market cap scheduler at the
// starting price, mid-schedule, and after it expires, when the minimum fee applies.
func (e *env) marketCapSchedulerExponential(ctx context.Context, t *testing.T) {
	const expiry = 60 // slots
	m := e.createMarket(ctx, t, poolSetup{
		baseFee: basefee.BaseFee{Mode: basefee.MarketCapSchedulerExponential, MarketCapScheduler: &cp_amm.BorshFeeMarketCapScheduler{
			CliffFeeNumerator: marketCapCliff, NumberOfPeriod: marketCapPeriods, SqrtPriceStepBps: marketCapStepBps,
			SchedulerExpirationDuration: expiry, ReductionFactor: 2000, BaseFeeMode: uint8(basefee.MarketCapSchedulerExponential),
		}},
		activationType: activationSlot,
	})
	pool := e.readPoolAt(ctx, t, m.pool)
	start := e.swapOn(ctx, t, m, false, quote.ExactIn, 20_000_000, nil)
	if p := marketCapPeriod(e.readPoolAt(ctx, t, m.pool)); p < 1 || p >= marketCapPeriods {
		t.Fatalf("period %d after the first swap, want mid-schedule", p)
	}
	mid := e.swapOn(ctx, t, m, false, quote.ExactIn, 20_000_000, nil)
	if mid.slot > pool.ActivationPoint+expiry {
		t.Fatalf("mid swap landed at slot %d, after expiry %d", mid.slot, pool.ActivationPoint+expiry)
	}
	e.waitUntil(ctx, t, activationSlot, pool.ActivationPoint+expiry+1)
	// Selling A lowers the price toward the start, but after expiry the fee is the minimum.
	end := e.swapOn(ctx, t, m, true, quote.ExactIn, 10_000_000, nil)
	t.Logf("fee rates: start %.4f, mid %.4f, expired %.4f", outputFeeRate(start.QuoteResult), outputFeeRate(mid.QuoteResult), outputFeeRate(end.QuoteResult))
	if !(outputFeeRate(start.QuoteResult) > outputFeeRate(mid.QuoteResult) && outputFeeRate(mid.QuoteResult) > outputFeeRate(end.QuoteResult)) {
		t.Error("fee rates do not fall start > mid > expired")
	}
}

// marketCapPeriod mirrors get_base_fee_numerator in base_fee/fee_market_cap_scheduler.rs
// before expiry: whole sqrt price steps above the starting price, capped.
func marketCapPeriod(p *cp_amm.Pool) uint64 {
	cur, init := u128(p.SqrtPrice), u128(p.PoolFees.InitSqrtPrice)
	if cur.Cmp(init) <= 0 {
		return 0
	}
	n := new(big.Int).Sub(cur, init)
	n.Mul(n, big.NewInt(10_000)).Div(n, init).Div(n, big.NewInt(marketCapStepBps))
	if n.Cmp(big.NewInt(marketCapPeriods)) > 0 {
		return marketCapPeriods
	}
	return n.Uint64()
}

// dynamicFee builds volatility with three quick buys, then swaps after the filter period,
// when the program moves the references.
func (e *env) dynamicFee(ctx context.Context, t *testing.T) {
	// Filter, decay and reduction are the TypeScript SDK defaults (constants.ts); bin step is
	// the only value dynamic_fee validate allows; max volatility and fee control are ours.
	const filter, reduction = 10, 5000
	m := e.createMarket(ctx, t, poolSetup{
		baseFee: flatFee(cliffFee),
		dynamicFee: &cp_amm.DynamicFeeParameters{
			BinStep: 1, BinStepU128: bin.Uint128{Lo: 1844674407370955},
			FilterPeriod: filter, DecayPeriod: 120, ReductionFactor: reduction,
			MaxVolatilityAccumulator: 14_460_000, VariableFeeControl: 100_000,
		},
		activationType: activationTimestamp,
	})
	var rates []float64
	var volatility []*big.Int
	var times []uint64
	for range 3 {
		l := e.swapOn(ctx, t, m, false, quote.ExactIn, 10_000_000, nil)
		rates = append(rates, outputFeeRate(l.QuoteResult))
		times = append(times, l.timestamp)
		volatility = append(volatility, u128(e.readPoolAt(ctx, t, m.pool).PoolFees.DynamicFee.VolatilityAccumulator))
	}
	t.Logf("fee rates %.5f, volatility %v, times %v", rates, volatility, times)
	if times[2]-times[0] >= filter {
		t.Fatalf("buys took %d s, not inside the %d s filter period; the validator was too slow", times[2]-times[0], filter)
	}
	if !(rates[0] < rates[1] && rates[1] < rates[2]) || volatility[0].Cmp(volatility[1]) >= 0 || volatility[1].Cmp(volatility[2]) >= 0 {
		t.Error("volatility and fee did not rise with each consecutive buy")
	}
	e.checkOriginalPoolRead(ctx, t, m.pool)

	before := e.readPoolAt(ctx, t, m.pool)
	e.waitUntil(ctx, t, activationTimestamp, before.PoolFees.DynamicFee.LastUpdateTimestamp+filter)
	e.swapOn(ctx, t, m, true, quote.ExactOut, 5_000_000, nil)
	// state/fee.rs update_references: after the filter period the reference price resets
	// and the reference volatility keeps reduction_factor of the accumulator.
	d := e.readPoolAt(ctx, t, m.pool).PoolFees.DynamicFee
	if u128(d.SqrtPriceReference).Cmp(u128(before.SqrtPrice)) != 0 {
		t.Errorf("sqrt price reference = %s, want the pre-swap price %s", u128(d.SqrtPriceReference), u128(before.SqrtPrice))
	}
	want := new(big.Int).Mul(u128(before.PoolFees.DynamicFee.VolatilityAccumulator), big.NewInt(reduction))
	if want.Div(want, big.NewInt(10_000)); u128(d.VolatilityReference).Cmp(want) != 0 {
		t.Errorf("volatility reference = %s, want %s", u128(d.VolatilityReference), want)
	}
	e.swapOn(ctx, t, m, true, quote.PartialFill, 5_000_000, nil)
}

// narrowRange uses a pool priced 0.99 to 1.01. A partial fill stops at each end of the
// range, and an exact-out swap past it fails in both the quote and the program, either way.
// With OnlyB, B to A takes the fee from the input, which the program regrosses after a clip
// (state/pool.rs get_swap_result_from_partial_input); that path also runs with a referral.
func (e *env) narrowRange(ctx context.Context, t *testing.T, mode uint8) {
	one := new(big.Int).Lsh(big.NewInt(1), 64)
	step := new(big.Int).Div(one, big.NewInt(200)) // sqrt price +-0.5%, price about +-1%
	sqrtMin, sqrtMax := new(big.Int).Sub(one, step), new(big.Int).Add(one, step)
	m := e.createMarket(ctx, t, poolSetup{
		baseFee: flatFee(cliffFee), sqrtMin: toUint128(sqrtMin), sqrtMax: toUint128(sqrtMax),
		liquidity: 100_000_000_000, collectFeeMode: mode,
	})
	clip := func(aToB bool, amount uint64, end *big.Int, referral *solana.PublicKey) {
		l := e.swapOn(ctx, t, m, aToB, quote.PartialFill, amount, referral)
		if l.AmountIn >= amount || l.NextSqrtPrice.Cmp(end) != 0 {
			t.Errorf("aToB=%v: took %d of %d, sqrt price %s; want less, at %s", aToB, l.AmountIn, amount, l.NextSqrtPrice, end)
		}
	}
	pastRange := func(aToB bool, amount, limit uint64) {
		ixs := e.swapIxs(ctx, t, m, aToB, quote.ExactOut, amount, limit)
		e.expectQuoteError(ctx, t, m, aToB, quote.ExactOut, amount, quote.ErrPriceRangeViolation)
		e.expectProgramError(t, ixs, cp_amm.PriceRangeViolationError, e.trader)
	}
	clip(false, 2_000_000_000, sqrtMax, nil)
	pastRange(false, 1_000_000, 10_000_000_000) // already at the top
	pastRange(true, 2_000_000_000, e.balance(t, ataFor(t, e.trader.PublicKey(), m.mintA, m.programA)))
	clip(true, 5_000_000_000, sqrtMin, nil)
	if mode == collectOnlyB {
		ref := e.ensureATA(t, newFunded(t, e.v), solana.WrappedSol, solana.TokenProgramID)
		clip(false, 2_000_000_000, sqrtMax, &ref)
	}
}

// transferFeeMint creates a pool whose token A has a 1% transfer fee, which the program
// allows without a token badge (utils/token.rs is_permissionless_supported_mint). The
// quote does not compute transfer fees, so it must refuse.
func (e *env) transferFeeMint(ctx context.Context, t *testing.T) {
	set := quote.TransferFee{BasisPoints: 100, MaximumFee: 1_000_000_000}
	mint := e.newTransferFeeMint(t, set)
	m := e.createMarket(ctx, t, poolSetup{mintA: mint, programA: solana.Token2022ProgramID, baseFee: flatFee(cliffFee)})
	p := e.readPoolAt(ctx, t, m.pool)
	// The trader paid the vault's reserve plus the transfer fee.
	paid := mintedA - e.balance(t, ataFor(t, e.trader.PublicKey(), mint, solana.Token2022ProgramID))
	checkEqual(t, "vault A = reserve", e.balance(t, p.TokenAVault), p.TokenAAmount)
	if paid <= p.TokenAAmount {
		t.Errorf("paid %d for a %d reserve; want a transfer fee on top", paid, p.TokenAAmount)
	}

	// The caller must read the fee from the mint; the quote cannot see it.
	fee := e.transferFeeOf(ctx, t, mint)
	if fee != set {
		t.Fatalf("mint transfer fee %+v, want %+v", fee, set)
	}
	m.transferFeeA = &fee
	e.expectQuoteError(ctx, t, m, true, quote.ExactIn, 10_000_000, quote.ErrUnsupported)
	e.expectQuoteError(ctx, t, m, false, quote.ExactOut, 1_000_000, quote.ErrUnsupported)
	m.transferFeeA = nil
	e.expectQuoteError(ctx, t, m, true, quote.ExactIn, 10_000_000, quote.ErrInvalidParams)
}

// --- matrix helpers ---

// outputFeeRate is the fee's share of the output before fees. Only for swaps that take
// the fee from the output.
func outputFeeRate(q quote.QuoteResult) float64 {
	return float64(q.TotalFee) / float64(q.AmountOut+q.TotalFee)
}

// waitUntil polls until the chain's slot (activation type 0) or block time (1) reaches point.
func (e *env) waitUntil(ctx context.Context, t *testing.T, activationType uint8, point uint64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		slot, ts := e.clock(ctx, t)
		cur := slot
		if activationType == activationTimestamp {
			cur = ts
		}
		if cur >= point {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("clock did not reach %d", point)
}

// swapIxs builds a swap without quoting, for swaps the program must reject.
func (e *env) swapIxs(ctx context.Context, t *testing.T, m market, aToB bool, mode quote.SwapMode, amount, limit uint64) []solana.Instruction {
	t.Helper()
	ixs, err := e.c.Swap(ctx, client.SwapParams{Pool: m.pool, Owner: e.trader.PublicKey(), AToB: aToB, SwapMode: mode, Amount: amount, Limit: limit})
	if err != nil {
		t.Fatal(err)
	}
	return ixs
}

// expectQuoteError fails unless quoting the swap at the current clock returns want.
func (e *env) expectQuoteError(ctx context.Context, t *testing.T, m market, aToB bool, mode quote.SwapMode, amount uint64, want error) {
	t.Helper()
	slot, ts := e.clock(ctx, t)
	if _, err := e.quoteOn(m, e.readPoolAt(ctx, t, m.pool), aToB, mode, amount, false, slot, ts); !errors.Is(err, want) {
		t.Errorf("quote err = %v, want %v", err, want)
	}
}

// expectSwapRejected checks an A to B swap fails with the same reason in the quote and the program.
func (e *env) expectSwapRejected(ctx context.Context, t *testing.T, m market, want error, code cp_amm.CpAmmError) {
	t.Helper()
	e.expectQuoteError(ctx, t, m, true, quote.ExactIn, 10_000_000, want)
	e.expectProgramError(t, e.swapIxs(ctx, t, m, true, quote.ExactIn, 10_000_000, 0), code, e.trader)
}

// newTransferFeeMint creates a Token-2022 mint with a transfer fee and no fee authorities.
func (e *env) newTransferFeeMint(t *testing.T, fee quote.TransferFee) solana.PublicKey {
	t.Helper()
	// Mint 82 bytes, padded to 165, account type 1, then the TransferFeeConfig TLV (4 + 108).
	const size = 278
	mint := solana.NewWallet()
	rent, err := e.v.RPC.GetMinimumBalanceForRentExemption(context.Background(), size, rpc.CommitmentConfirmed)
	if err != nil {
		t.Fatal(err)
	}
	create := system.NewCreateAccountInstruction(rent, size, solana.Token2022ProgramID, e.trader.PublicKey(), mint.PublicKey()).Build()
	// TransferFeeExtension (26), InitializeTransferFeeConfig (0), no config or withdraw authority.
	data := []byte{26, 0, 0, 0}
	data = binary.LittleEndian.AppendUint16(data, fee.BasisPoints)
	data = binary.LittleEndian.AppendUint64(data, fee.MaximumFee)
	initFee := solana.NewInstruction(solana.Token2022ProgramID, solana.AccountMetaSlice{solana.Meta(mint.PublicKey()).WRITE()}, data)
	initMint := token.NewInitializeMint2InstructionBuilder().
		SetDecimals(6).SetMintAuthority(e.trader.PublicKey()).SetMintAccount(mint.PublicKey()).Build()
	e.send(t, []solana.Instruction{create, initFee, withProgram(t, initMint, solana.Token2022ProgramID)}, e.trader, mint.PrivateKey)
	return mint.PublicKey()
}

// transferFeeOf reads a Token-2022 mint's transfer fee for the current epoch from its
// TransferFeeConfig extension (TLV type 1 after the 165-byte base and account type byte).
func (e *env) transferFeeOf(ctx context.Context, t *testing.T, mint solana.PublicKey) quote.TransferFee {
	t.Helper()
	acc, err := e.v.RPC.GetAccountInfoWithOpts(ctx, mint, &rpc.GetAccountInfoOpts{Commitment: rpc.CommitmentConfirmed})
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := e.v.RPC.GetEpochInfo(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		t.Fatal(err)
	}
	d := acc.Value.Data.GetBinary()
	le := binary.LittleEndian
	for i := 166; i+4 <= len(d); {
		typ, n := le.Uint16(d[i:]), int(le.Uint16(d[i+2:]))
		if typ == 1 && n == 108 {
			// Two authorities and the withheld amount, then the older and newer fees:
			// epoch u64, maximum fee u64, basis points u16.
			fee := d[i+4+72:]
			if epoch.Epoch >= le.Uint64(fee[18:]) {
				fee = fee[18:]
			}
			return quote.TransferFee{MaximumFee: le.Uint64(fee[8:]), BasisPoints: le.Uint16(fee[16:])}
		}
		i += 4 + n
	}
	t.Fatalf("mint %s has no transfer fee extension", mint)
	return quote.TransferFee{}
}
