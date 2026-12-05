package quote

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"testing"

	bin "github.com/gagliardetto/binary"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// testdata/swap_quote_vectors.json holds results computed by the program crate's own swap
// path (release 0.2.5) on two mainnet pools and on copies with other fee settings.
// testdata/goldengen regenerates it, checks every result against the program repo's
// rust-sdk, and lists in "notes" the cases where only the program fails.
type vectorFile struct {
	Scenarios []struct {
		Name  string       `json:"name"`
		Pool  string       `json:"pool"`
		Cases []vectorCase `json:"cases"`
	} `json:"scenarios"`
}

type vectorCase struct {
	Name             string `json:"name"`
	SwapMode         uint8  `json:"swap_mode"`
	AToB             bool   `json:"a_to_b"`
	Amount           uint64 `json:"amount"`
	HasReferral      bool   `json:"has_referral"`
	CurrentSlot      uint64 `json:"current_slot"`
	CurrentTimestamp uint64 `json:"current_timestamp"`
	Error            string `json:"error"`
	Expected         *struct {
		IncludedFeeInputAmount uint64 `json:"included_fee_input_amount"`
		ExcludedFeeInputAmount uint64 `json:"excluded_fee_input_amount"`
		AmountLeft             uint64 `json:"amount_left"`
		OutputAmount           uint64 `json:"output_amount"`
		NextSqrtPrice          string `json:"next_sqrt_price"`
		ClaimingFee            uint64 `json:"claiming_fee"`
		CompoundingFee         uint64 `json:"compounding_fee"`
		ProtocolFee            uint64 `json:"protocol_fee"`
		ReferralFee            uint64 `json:"referral_fee"`
	} `json:"expected"`
}

var errorsByName = map[string]error{
	"AmountIsZero":        ErrAmountIsZero,
	"PoolDisabled":        ErrPoolDisabled,
	"PriceRangeViolation": ErrPriceRangeViolation,
	"MathOverflow":        ErrMathOverflow,
	"TypeCastFailed":      ErrMathOverflow,
	"Panic":               ErrMathOverflow,
	"UndeterminedError":   ErrUndetermined,
	"InvalidPoolVersion":  ErrInvalidPool,
	"InvalidBaseFeeMode":  ErrInvalidPool,
}

func decodePool(t *testing.T, s string) *cp_amm.Pool {
	t.Helper()
	raw, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	var p cp_amm.Pool
	if err := bin.NewBorshDecoder(raw).Decode(&p); err != nil {
		t.Fatalf("decode pool: %v", err)
	}
	return &p
}

func loadVectorFile(t *testing.T) vectorFile {
	t.Helper()
	raw, err := os.ReadFile("testdata/swap_quote_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var f vectorFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestGetQuoteMatchesProgramVectors(t *testing.T) {
	f := loadVectorFile(t)
	n := 0
	for _, sc := range f.Scenarios {
		pool := decodePool(t, sc.Pool)
		for _, c := range sc.Cases {
			n++
			t.Run(sc.Name+"/"+c.Name, func(t *testing.T) {
				params := GetQuoteParams{
					Pool:             pool,
					AToB:             c.AToB,
					SwapMode:         SwapMode(c.SwapMode),
					Amount:           c.Amount,
					HasReferral:      c.HasReferral,
					CurrentSlot:      c.CurrentSlot,
					CurrentTimestamp: c.CurrentTimestamp,
				}
				got, err := quoteSwap(params)
				if c.Error != "" {
					want, ok := errorsByName[c.Error]
					if !ok {
						t.Fatalf("no Go error for program error %s", c.Error)
					}
					if !errors.Is(err, want) {
						t.Fatalf("err = %v, want %v", err, want)
					}
					return
				}
				if err != nil {
					t.Fatalf("quoteSwap: %v", err)
				}
				e := c.Expected
				wantPrice, _ := new(big.Int).SetString(e.NextSqrtPrice, 10)
				check := func(field string, got, want uint64) {
					if got != want {
						t.Errorf("%s = %d, want %d", field, got, want)
					}
				}
				check("included_fee_input_amount", got.includedFeeInputAmount, e.IncludedFeeInputAmount)
				check("excluded_fee_input_amount", got.excludedFeeInputAmount, e.ExcludedFeeInputAmount)
				check("amount_left", got.amountLeft, e.AmountLeft)
				check("output_amount", got.outputAmount, e.OutputAmount)
				check("claiming_fee", got.fees.claiming, e.ClaimingFee)
				check("compounding_fee", got.fees.compounding, e.CompoundingFee)
				check("protocol_fee", got.fees.protocol, e.ProtocolFee)
				check("referral_fee", got.fees.referral, e.ReferralFee)
				if got.nextSqrtPrice.Cmp(wantPrice) != 0 {
					t.Errorf("next_sqrt_price = %s, want %s", got.nextSqrtPrice, wantPrice)
				}

				// The public result is the same numbers, with zero slippage.
				pub, err := GetQuote(params)
				if err != nil {
					t.Fatalf("GetQuote: %v", err)
				}
				check("AmountIn", pub.AmountIn, e.IncludedFeeInputAmount)
				check("AmountOut", pub.AmountOut, e.OutputAmount)
				check("MinimumAmountOut", pub.MinimumAmountOut, e.OutputAmount)
				check("MaximumAmountIn", pub.MaximumAmountIn, e.IncludedFeeInputAmount)
				check("TotalFee", pub.TotalFee, e.ClaimingFee+e.CompoundingFee+e.ProtocolFee+e.ReferralFee)
				check("ClaimingFee", pub.ClaimingFee, e.ClaimingFee)
				check("CompoundingFee", pub.CompoundingFee, e.CompoundingFee)
				check("ProtocolFee", pub.ProtocolFee, e.ProtocolFee)
				check("ReferralFee", pub.ReferralFee, e.ReferralFee)
				if pub.NextSqrtPrice.Cmp(wantPrice) != 0 {
					t.Errorf("NextSqrtPrice = %s, want %s", pub.NextSqrtPrice, wantPrice)
				}
			})
		}
	}
	if n < 900 {
		t.Fatalf("only %d vectors loaded", n)
	}
}
