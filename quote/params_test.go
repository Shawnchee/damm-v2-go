package quote

import (
	"errors"
	"reflect"
	"testing"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// loadScenario returns the pool of one vector scenario.
func loadScenario(t *testing.T, name string) *cp_amm.Pool {
	t.Helper()
	for _, sc := range loadVectorFile(t).Scenarios {
		if sc.Name == name {
			return decodePool(t, sc.Pool)
		}
	}
	t.Fatalf("no scenario %q", name)
	return nil
}

func validParams(t *testing.T) GetQuoteParams {
	t.Helper()
	pool := loadScenario(t, "sol_usdc_only_b")
	return GetQuoteParams{Pool: pool, AToB: true, Amount: 1_000_000_000, CurrentTimestamp: pool.ActivationPoint + 1000}
}

func TestGetQuoteSlippage(t *testing.T) {
	base := validParams(t)

	in := base
	in.SlippageBps = 100 // 1%
	got, err := GetQuote(in)
	if err != nil {
		t.Fatal(err)
	}
	// Floor of 99% of the output; the input bound stays exact.
	if want := got.AmountOut * 9900 / 10000; got.MinimumAmountOut != want {
		t.Errorf("MinimumAmountOut = %d, want %d", got.MinimumAmountOut, want)
	}
	if got.MaximumAmountIn != got.AmountIn {
		t.Errorf("exact-in MaximumAmountIn = %d, want AmountIn %d", got.MaximumAmountIn, got.AmountIn)
	}

	out := base
	out.SwapMode = ExactOut
	out.Amount = 1_000_000
	out.SlippageBps = 100
	if got, err = GetQuote(out); err != nil {
		t.Fatal(err)
	}
	if want := got.AmountIn * 10100 / 10000; got.MaximumAmountIn != want {
		t.Errorf("MaximumAmountIn = %d, want %d", got.MaximumAmountIn, want)
	}
	if got.MinimumAmountOut != out.Amount {
		t.Errorf("exact-out MinimumAmountOut = %d, want %d", got.MinimumAmountOut, out.Amount)
	}

	all := base
	all.SlippageBps = 10_000
	if got, err = GetQuote(all); err != nil || got.MinimumAmountOut != 0 {
		t.Errorf("10000 bps: MinimumAmountOut = %d, err = %v; want 0, nil", got.MinimumAmountOut, err)
	}
}

func TestGetQuoteRejects(t *testing.T) {
	valid := validParams(t)
	if _, err := GetQuote(valid); err != nil {
		t.Fatalf("valid params: %v", err)
	}
	edited := func(f func(p *cp_amm.Pool)) *cp_amm.Pool {
		p := *valid.Pool
		f(&p)
		return &p
	}
	token2022A := edited(func(p *cp_amm.Pool) { p.TokenAFlag = 1 })
	token2022B := edited(func(p *cp_amm.Pool) { p.TokenBFlag = 1 })

	cases := []struct {
		name string
		edit func(p *GetQuoteParams)
		want error
	}{
		{"nil pool", func(p *GetQuoteParams) { p.Pool = nil }, ErrInvalidParams},
		{"unknown swap mode", func(p *GetQuoteParams) { p.SwapMode = 3 }, ErrInvalidParams},
		{"slippage over 100%", func(p *GetQuoteParams) { p.SlippageBps = 10_001 }, ErrInvalidParams},
		{"token A transfer fee", func(p *GetQuoteParams) { p.TokenATransferFee = &TransferFee{BasisPoints: 100, MaximumFee: 1} }, ErrUnsupported},
		{"token B transfer fee", func(p *GetQuoteParams) { p.TokenBTransferFee = &TransferFee{BasisPoints: 1, MaximumFee: 1 << 40} }, ErrUnsupported},
		{"Token-2022 A, no fee given", func(p *GetQuoteParams) { p.Pool = token2022A }, ErrInvalidParams},
		{"Token-2022 B, no fee given", func(p *GetQuoteParams) { p.Pool = token2022B }, ErrInvalidParams},
		{"unknown activation type", func(p *GetQuoteParams) { p.Pool = edited(func(p *cp_amm.Pool) { p.ActivationType = 2 }) }, ErrInvalidPool},
		{"unknown collect fee mode", func(p *GetQuoteParams) { p.Pool = edited(func(p *cp_amm.Pool) { p.CollectFeeMode = 3 }) }, ErrInvalidPool},
		{"unknown layout version", func(p *GetQuoteParams) { p.Pool = edited(func(p *cp_amm.Pool) { p.LayoutVersion = 2 }) }, ErrInvalidPool},
		{"slot clock on a timestamp pool", func(p *GetQuoteParams) {
			p.CurrentSlot, p.CurrentTimestamp = p.CurrentTimestamp, 0
		}, ErrPoolDisabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := valid
			c.edit(&p)
			if _, err := GetQuote(p); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}

	// A zero fee is no fee, as on chain; a Token-2022 mint with a zero fee quotes normally.
	zero := valid
	zero.Pool = edited(func(p *cp_amm.Pool) { p.TokenAFlag, p.TokenBFlag = 1, 1 })
	zero.TokenATransferFee = &TransferFee{BasisPoints: 0, MaximumFee: 100}
	zero.TokenBTransferFee = &TransferFee{BasisPoints: 100, MaximumFee: 0}
	got, err := GetQuote(zero)
	if err != nil {
		t.Fatalf("zero transfer fees: %v", err)
	}
	want, _ := GetQuote(valid)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("zero transfer fees: got %+v, want %+v", got, want)
	}
}

func TestGetQuoteRateLimited(t *testing.T) {
	pool := loadScenario(t, "rate_limiter") // max_limiter_duration 600, timestamp activation
	at := func(aToB bool, offset uint64) bool {
		t.Helper()
		got, err := GetQuote(GetQuoteParams{Pool: pool, AToB: aToB, Amount: 1_000_000, CurrentTimestamp: pool.ActivationPoint + offset})
		if err != nil {
			t.Fatal(err)
		}
		return got.RateLimited
	}
	if !at(false, 0) || !at(false, 600) {
		t.Error("B to A inside the window: RateLimited = false, want true")
	}
	if at(true, 0) {
		t.Error("A to B: RateLimited = true, want false")
	}
	if at(false, 601) {
		t.Error("after the window: RateLimited = true, want false")
	}
	if got, err := GetQuote(validParams(t)); err != nil || got.RateLimited {
		t.Errorf("time scheduler pool: RateLimited = %v, err = %v; want false, nil", got.RateLimited, err)
	}
}
