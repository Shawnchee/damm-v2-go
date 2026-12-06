//go:build integration

package client_test

import (
	"context"
	"math"
	"testing"

	"github.com/gagliardetto/solana-go"

	"github.com/MeteoraAg/damm-v2-go/basefee"
	"github.com/MeteoraAg/damm-v2-go/client"
	"github.com/MeteoraAg/damm-v2-go/internal/testvalidator"
	"github.com/MeteoraAg/damm-v2-go/quote"
)

// Mainnet rate-limiter pool in testdata/ratelimiter: SPL token A, wrapped SOL token B, OnlyB
// fees, timestamp activation. Its limiter window ended before the fixture was dumped.
var rateLimitedMarket = market{
	pool:     solana.MustPublicKeyFromBase58("4KZHM9qhtKBBFeNkjXviqHA7HDbfqgRquyTN2SgvNCsH"),
	mintA:    solana.MustPublicKeyFromBase58("CpAVM4LZC1ghe4dmntJHecW8i1itVNGwp4fj3s2Eq7rQ"),
	programA: solana.TokenProgramID,
}

// TestRateLimiter swaps on a cloned mainnet rate-limiter pool after its window, so it proves
// the post-window fee only; the in-window fee is checked offline against program vectors.
func TestRateLimiter(t *testing.T) {
	v := testvalidator.Start(t, "ratelimiter")
	c, err := client.NewDammClient(v.URL)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{v: v, c: c, trader: v.Payer}
	ctx := context.Background()
	m := rateLimitedMarket

	pool := e.readPoolAt(ctx, t, m.pool)
	bf, err := basefee.DecodePool(pool.PoolFees.BaseFee.BaseFeeInfo)
	if err != nil {
		t.Fatal(err)
	}
	slot, now := e.clock(ctx, t)
	if bf.Mode != basefee.RateLimiter || pool.ActivationType != activationTimestamp || pool.CollectFeeMode != collectOnlyB {
		t.Fatalf("fixture: base fee mode %d, activation type %d, collect mode %d; want a timestamp-activated OnlyB rate limiter",
			bf.Mode, pool.ActivationType, pool.CollectFeeMode)
	}
	end := pool.ActivationPoint + uint64(bf.RateLimiter.MaxLimiterDuration)
	if now <= end {
		t.Fatalf("clock %d is inside the limiter window ending %d; this test covers the post-window fee", now, end)
	}
	e.ensureATA(t, e.trader, m.mintA, m.programA)
	e.ensureATA(t, e.trader, solana.WrappedSol, solana.TokenProgramID)

	// The limiter only ever prices B to A; a size above its reference amount would cost more
	// inside the window. After it, both sizes pay the same rate.
	small, large := uint64(10_000_000), 4*bf.RateLimiter.ReferenceAmount
	qs := e.mustQuote(t, m, pool, false, quote.ExactIn, small, false, slot, now)
	ql := e.mustQuote(t, m, pool, false, quote.ExactIn, large, false, slot, now)
	rs, rl := float64(qs.TotalFee)/float64(small), float64(ql.TotalFee)/float64(large)
	t.Logf("fee rates: %d lamports %.6f, %d lamports %.6f", small, rs, large, rl)
	if math.Abs(rs-rl) > 1e-6 {
		t.Errorf("fee rate depends on size (%.6f vs %.6f) after the window", rs, rl)
	}

	for _, s := range []struct {
		name   string
		aToB   bool
		mode   quote.SwapMode
		amount uint64
	}{
		{"BToASmall", false, quote.ExactIn, small},
		{"BToALarge", false, quote.ExactIn, large},
		{"BToAExactOut", false, quote.ExactOut, 1_000_000},
		{"BToAPartialFill", false, quote.PartialFill, small},
		{"AToB", true, quote.ExactIn, 1_000_000},
		{"AToBExactOut", true, quote.ExactOut, 1_000},
		{"AToBPartialFill", true, quote.PartialFill, 1_000_000},
	} {
		t.Run(s.name, func(t *testing.T) {
			if l := e.swapOn(ctx, t, m, s.aToB, s.mode, s.amount, nil); l.RateLimited {
				t.Error("quote marks the swap rate limited after the window")
			}
		})
	}
}
