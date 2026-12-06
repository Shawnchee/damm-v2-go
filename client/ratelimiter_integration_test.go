//go:build integration

package client_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"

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

// TestRateLimiterInWindow swaps on the same cloned pool with only its activation time moved to
// just before now, so the validator's clock is inside the limiter window. No mainnet pool is
// still in its window, and the program rejects the rate limiter for new pools. In-window
// pricing is release 0.2.5 behaviour; the unreleased program source removes it.
func TestRateLimiterInWindow(t *testing.T) {
	v := testvalidator.Start(t, activeLimiterAccounts(t, rateLimitedMarket.pool))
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
	end := pool.ActivationPoint + uint64(bf.RateLimiter.MaxLimiterDuration)
	if now < pool.ActivationPoint || now > end {
		t.Fatalf("clock %d is outside the limiter window [%d, %d]", now, pool.ActivationPoint, end)
	}
	e.ensureATA(t, e.trader, m.mintA, m.programA)
	e.ensureATA(t, e.trader, solana.WrappedSol, solana.TokenProgramID)

	// Inside the window, B to A above the reference amount pays a higher rate.
	small, large := uint64(10_000_000), 4*bf.RateLimiter.ReferenceAmount
	qs := e.mustQuote(t, m, pool, false, quote.ExactIn, small, false, slot, now)
	ql := e.mustQuote(t, m, pool, false, quote.ExactIn, large, false, slot, now)
	rs, rl := float64(qs.TotalFee)/float64(small), float64(ql.TotalFee)/float64(large)
	t.Logf("fee rates: %d lamports %.6f, %d lamports %.6f", small, rs, large, rl)
	if rl <= rs {
		t.Errorf("fee rate %.6f above the reference amount is not higher than %.6f below it", rl, rs)
	}

	// Without the instructions sysvar the program rejects a rate-limited swap.
	ixs, err := e.c.Swap(ctx, client.SwapParams{
		Pool: m.pool, Owner: e.trader.PublicKey(), SwapMode: quote.ExactIn,
		Amount: small, Limit: qs.MinimumAmountOut, RateLimited: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Send(ctx, ixs, e.trader); err == nil || !strings.Contains(err.Error(), "FailToValidateSingleSwapInstruction") {
		t.Fatalf("swap without the sysvar: got %v, want FailToValidateSingleSwapInstruction", err)
	}

	for _, s := range []struct {
		name    string
		aToB    bool
		mode    quote.SwapMode
		amount  uint64
		limited bool
	}{
		{"BToASmall", false, quote.ExactIn, small, true},
		{"BToALarge", false, quote.ExactIn, large, true},
		{"BToAExactOut", false, quote.ExactOut, 1_000_000, true},
		{"BToAPartialFill", false, quote.PartialFill, small, true},
		{"AToB", true, quote.ExactIn, 1_000_000, false},
	} {
		t.Run(s.name, func(t *testing.T) {
			if l := e.swapOn(ctx, t, m, s.aToB, s.mode, s.amount, nil); l.RateLimited != s.limited {
				t.Errorf("RateLimited = %v, want %v", l.RateLimited, s.limited)
			}
		})
	}
}

// activeLimiterAccounts copies testdata/ratelimiter to a temp folder with the pool's
// activation point set to a minute ago, and returns the folder.
func activeLimiterAccounts(t *testing.T, poolKey solana.PublicKey) string {
	t.Helper()
	src := filepath.Join("..", "internal", "testvalidator", "testdata", "ratelimiter")
	dst := t.TempDir()
	files, err := filepath.Glob(filepath.Join(src, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no account dumps in %s: %v", src, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(f) == poolKey.String()+".json" {
			b = withActivationPoint(t, b, uint64(time.Now().Unix())-60)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(f)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// withActivationPoint rewrites a pool account dump with a new activation point. It replaces
// the base64 data as text, since re-encoding the JSON would turn rentEpoch into a float.
func withActivationPoint(t *testing.T, dump []byte, point uint64) []byte {
	t.Helper()
	var j struct {
		Account struct{ Data []string }
	}
	if err := json.Unmarshal(dump, &j); err != nil || len(j.Account.Data) == 0 {
		t.Fatalf("parse pool dump: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(j.Account.Data[0])
	if err != nil {
		t.Fatal(err)
	}
	var pool cp_amm.Pool
	if err := pool.UnmarshalWithDecoder(bin.NewBorshDecoder(raw)); err != nil {
		t.Fatal(err)
	}
	encode := func() []byte {
		var buf bytes.Buffer
		if err := pool.MarshalWithEncoder(bin.NewBorshEncoder(&buf)); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	// The codec must round-trip the dump exactly, so the patch changes nothing else.
	if !bytes.Equal(encode(), raw) {
		t.Fatal("re-encoded pool differs from the dump")
	}
	pool.ActivationPoint = point
	patched := encode()
	return []byte(strings.Replace(string(dump), j.Account.Data[0], base64.StdEncoding.EncodeToString(patched), 1))
}
