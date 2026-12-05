package basefee

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// testdata/base_fee_vectors.json holds both encodings of one base fee per mode, made by the
// program's own structs and its own 27-to-32-byte conversion (quote/testdata/goldengen codec).
type vector struct {
	Name       string `json:"name"`
	PodAligned string `json:"pod_aligned"`
	Borsh      string `json:"borsh"`
	Fields     struct {
		CliffFeeNumerator           uint64 `json:"cliff_fee_numerator"`
		BaseFeeMode                 uint8  `json:"base_fee_mode"`
		NumberOfPeriod              uint16 `json:"number_of_period"`
		PeriodFrequency             uint64 `json:"period_frequency"`
		ReductionFactor             uint64 `json:"reduction_factor"`
		FeeIncrementBps             uint16 `json:"fee_increment_bps"`
		MaxLimiterDuration          uint32 `json:"max_limiter_duration"`
		MaxFeeBps                   uint32 `json:"max_fee_bps"`
		ReferenceAmount             uint64 `json:"reference_amount"`
		SqrtPriceStepBps            uint32 `json:"sqrt_price_step_bps"`
		SchedulerExpirationDuration uint32 `json:"scheduler_expiration_duration"`
	} `json:"fields"`
}

func (v vector) want() BaseFee {
	f := v.Fields
	b := BaseFee{Mode: Mode(f.BaseFeeMode)}
	switch b.Mode {
	case TimeSchedulerLinear, TimeSchedulerExponential:
		b.TimeScheduler = &cp_amm.BorshFeeTimeScheduler{
			CliffFeeNumerator: f.CliffFeeNumerator, NumberOfPeriod: f.NumberOfPeriod,
			PeriodFrequency: f.PeriodFrequency, ReductionFactor: f.ReductionFactor, BaseFeeMode: f.BaseFeeMode,
		}
	case RateLimiter:
		b.RateLimiter = &cp_amm.BorshFeeRateLimiter{
			CliffFeeNumerator: f.CliffFeeNumerator, FeeIncrementBps: f.FeeIncrementBps,
			MaxLimiterDuration: f.MaxLimiterDuration, MaxFeeBps: f.MaxFeeBps,
			ReferenceAmount: f.ReferenceAmount, BaseFeeMode: f.BaseFeeMode,
		}
	default:
		b.MarketCapScheduler = &cp_amm.BorshFeeMarketCapScheduler{
			CliffFeeNumerator: f.CliffFeeNumerator, NumberOfPeriod: f.NumberOfPeriod,
			SqrtPriceStepBps: f.SqrtPriceStepBps, SchedulerExpirationDuration: f.SchedulerExpirationDuration,
			ReductionFactor: f.ReductionFactor, BaseFeeMode: f.BaseFeeMode,
		}
	}
	return b
}

func loadVectors(t *testing.T) []vector {
	t.Helper()
	raw, err := os.ReadFile("testdata/base_fee_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Vectors []vector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Vectors) != 5 {
		t.Fatalf("got %d vectors, want one per mode (5)", len(f.Vectors))
	}
	return f.Vectors
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCodecMatchesProgramVectors(t *testing.T) {
	for _, v := range loadVectors(t) {
		t.Run(v.Name, func(t *testing.T) {
			var info cp_amm.BaseFeeInfo
			copy(info.Data[:], unhex(t, v.PodAligned))
			var params cp_amm.BaseFeeParameters
			copy(params.Data[:], unhex(t, v.Borsh))

			fromPool, err := DecodePool(info)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fromPool, v.want()) {
				t.Fatalf("DecodePool = %+v, want %+v", fromPool, v.want())
			}
			fromParams, err := DecodeParameters(params)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fromParams, v.want()) {
				t.Fatalf("DecodeParameters = %+v, want %+v", fromParams, v.want())
			}
			enc, err := fromPool.Parameters()
			if err != nil {
				t.Fatal(err)
			}
			if enc != params {
				t.Fatalf("Parameters = %x, want %x", enc.Data, params.Data)
			}
		})
	}
}

func TestCodecRejectsBadInput(t *testing.T) {
	var info cp_amm.BaseFeeInfo
	info.Data[podModeOffset] = 5
	if _, err := DecodePool(info); !errors.Is(err, ErrInvalidBaseFee) {
		t.Errorf("DecodePool mode 5: err = %v", err)
	}
	var params cp_amm.BaseFeeParameters
	params.Data[borshModeOffset] = 5
	if _, err := DecodeParameters(params); !errors.Is(err, ErrInvalidBaseFee) {
		t.Errorf("DecodeParameters mode 5: err = %v", err)
	}
	bad := []BaseFee{
		{Mode: RateLimiter},
		{Mode: RateLimiter, TimeScheduler: &cp_amm.BorshFeeTimeScheduler{BaseFeeMode: 2}},
		{Mode: TimeSchedulerExponential, TimeScheduler: &cp_amm.BorshFeeTimeScheduler{BaseFeeMode: 0}},
	}
	for _, b := range bad {
		if _, err := b.Parameters(); !errors.Is(err, ErrInvalidBaseFee) {
			t.Errorf("Parameters(%+v): err = %v", b, err)
		}
	}
}
